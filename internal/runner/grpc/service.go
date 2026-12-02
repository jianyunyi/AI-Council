package grpc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aicouncil/aicouncil/internal/approval"
	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/runner/command"
	runnercontext "github.com/aicouncil/aicouncil/internal/runner/context"
	"github.com/aicouncil/aicouncil/internal/runner/files"
	"github.com/aicouncil/aicouncil/internal/runner/idempotency"
	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

type Service struct {
	runnerv1.UnimplementedWorkspaceRunnerServer
	root              string
	guard             *pathguard.Guard
	signer            *approval.Signer
	db                *gorm.DB
	executor          *command.Executor
	idem              *idempotency.Store
	collector         *runnercontext.Collector
	newTransaction    func(*pathguard.Guard) transaction
	registry          *WorkspaceRegistry
	trustedSingleUser bool
	allowCommands     bool
	instanceLock      *runnerInstanceLock
	lifecycle         sync.RWMutex
	closed            bool
}

type workspaceRuntime struct {
	root           string
	guard          *pathguard.Guard
	executor       *command.Executor
	collector      *runnercontext.Collector
	newTransaction func() transaction
}

type transaction interface {
	Apply(context.Context, []schema.Patch) ([]files.Snapshot, error)
	Restore() error
}

func NewService(root string) (*Service, error) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		return nil, err
	}
	return NewServiceWithDB(root, db)
}
func NewServiceWithDB(root string, db *gorm.DB) (*Service, error) {
	instanceLock, err := acquireRunnerInstanceLock(db)
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = instanceLock.Close()
		}
	}()
	registry, err := NewWorkspaceRegistry(root, db)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ready {
			_ = registry.Close()
		}
	}()
	guard, err := pathguard.NewFromRoot(registry.handle, registry.root, 16<<20)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ready {
			_ = guard.Close()
		}
	}()
	idem := idempotency.New()
	if db != nil {
		idem = idempotency.NewWithDB(db)
		// Clear any execution left "running" by a previous crashed process so the
		// idempotency key returns runner_interrupted instead of blocking forever.
		if err := idem.RecoverInterrupted(); err != nil {
			return nil, err
		}
	}
	ready = true
	return &Service{root: guard.Root(), guard: guard, db: db, executor: command.NewExecutor(guard), idem: idem, collector: runnercontext.NewCollector(runnercontext.Limits{}), newTransaction: func(g *pathguard.Guard) transaction { return files.NewTransaction(g) }, registry: registry, instanceLock: instanceLock}, nil
}

// Close releases pinned directory handles and the cross-process instance guard.
// A process must keep
// its RunnerService and backing database alive until this method is called.
func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	err := errors.Join(s.registry.Close(), s.guard.Close())
	if s.instanceLock == nil {
		return err
	}
	err = errors.Join(err, s.instanceLock.Close())
	s.instanceLock = nil
	return err
}

func (s *Service) beginCall() (func(), error) {
	s.lifecycle.RLock()
	if s.closed {
		s.lifecycle.RUnlock()
		return nil, status.Error(codes.Unavailable, "Runner is closed")
	}
	return s.lifecycle.RUnlock, nil
}

// WithSigner installs the shared approval signing key. When nil, ExecuteApprovedPlan
// fails closed: an unsigned deployment must not execute approved plans.
func (s *Service) WithSigner(signer *approval.Signer) *Service { s.signer = signer; return s }

// WithTrustedSingleUser permits workspace context and patches for trusted local
// use. File operations use pinned capabilities. Commands remain unconfined:
// cmd.Dir is a pathname and arbitrary programs can access outside the workspace.
// This flag is a user-trust exception, not an OS sandbox. Shared mode stays closed.
func (s *Service) WithTrustedSingleUser(enabled bool) *Service {
	s.trustedSingleUser = enabled
	return s
}

// WithCommandExecutionEnabled opts into arbitrary commands only when trusted
// local single-user mode is also enabled. Neither option defaults to enabled.
func (s *Service) WithCommandExecutionEnabled(enabled bool) *Service {
	s.allowCommands = enabled
	return s
}

func (s *Service) RegisterWorkspace(ctx context.Context, req *runnerv1.RegisterWorkspaceRequest) (*runnerv1.RegisterWorkspaceResponse, error) {
	finish, err := s.beginCall()
	if err != nil {
		return nil, err
	}
	defer finish()
	root, err := s.registry.Register(req.GetWorkspaceId(), req.GetRelativePath())
	if err != nil {
		if errors.Is(err, ErrWorkspacePathOutsideRoot) || errors.Is(err, ErrWorkspaceIDRebound) || errors.Is(err, ErrWorkspacePathAlreadyRegistered) {
			return nil, status.Error(codes.InvalidArgument, "workspace registration rejected")
		}
		return nil, status.Error(codes.Unavailable, "workspace registration temporarily unavailable")
	}
	if !s.trustedSingleUser {
		return &runnerv1.RegisterWorkspaceResponse{Root: root, Dirty: true}, nil
	}
	runtime, err := s.runtimeForWorkspace(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	lock, err := acquireWorkspaceExecutionLock(ctx, runtime.guard)
	if err != nil {
		return nil, workspaceLockStatus(err)
	}
	defer lock.Close()
	stateRoot, isGit, dirty := workspaceState(ctx, runtime.guard)
	resp := &runnerv1.RegisterWorkspaceResponse{Root: stateRoot, IsGit: isGit, Dirty: dirty}
	resp.DetectedStacks = detectedStacks(runtime.guard)
	return resp, nil
}

func (s *Service) DescribeWorkspace(ctx context.Context, req *runnerv1.DescribeWorkspaceRequest) (*runnerv1.DescribeWorkspaceResponse, error) {
	finish, err := s.beginCall()
	if err != nil {
		return nil, err
	}
	defer finish()
	runtime, err := s.runtimeForWorkspace(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if !s.trustedSingleUser {
		return &runnerv1.DescribeWorkspaceResponse{Root: runtime.root, Dirty: true}, nil
	}
	lock, err := acquireWorkspaceExecutionLock(ctx, runtime.guard)
	if err != nil {
		return nil, workspaceLockStatus(err)
	}
	defer lock.Close()
	root, isGit, dirty := workspaceState(ctx, runtime.guard)
	resp := &runnerv1.DescribeWorkspaceResponse{Root: root, IsGit: isGit, Dirty: dirty}
	resp.DetectedStacks = detectedStacks(runtime.guard)
	return resp, nil
}

func detectedStacks(guard *pathguard.Guard) []string {
	var stacks []string
	if file, err := guard.OpenRead("go.mod"); err == nil {
		_ = file.Close()
		stacks = append(stacks, "go")
	}
	if file, err := guard.OpenRead("package.json"); err == nil {
		_ = file.Close()
		stacks = append(stacks, "node")
	}
	return stacks
}

func (s *Service) ReadWorkspaceContext(ctx context.Context, req *runnerv1.ReadWorkspaceContextRequest) (*runnerv1.ReadWorkspaceContextResponse, error) {
	finish, err := s.beginCall()
	if err != nil {
		return nil, err
	}
	defer finish()
	if !s.trustedSingleUser {
		return nil, status.Error(codes.FailedPrecondition, "workspace context reads remain disabled in shared mode; --trusted-single-user is a local user-trust exception, not a sandbox")
	}
	runtime, err := s.runtimeForWorkspace(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	lock, err := acquireWorkspaceExecutionLock(ctx, runtime.guard)
	if err != nil {
		return nil, workspaceLockStatus(err)
	}
	defer lock.Close()
	snapshot, err := runtime.collector.CollectRoot(ctx, runtime.guard.Handle())
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, status.Error(codes.Canceled, err.Error())
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, status.Error(codes.DeadlineExceeded, err.Error())
		}
		return nil, status.Errorf(codes.Internal, "collect workspace context: %v", err)
	}
	root, isGit, dirty := workspaceState(ctx, runtime.guard)
	resp := &runnerv1.ReadWorkspaceContextResponse{Root: root, IsGit: isGit, Dirty: dirty}
	for _, file := range snapshot.Files {
		resp.Files = append(resp.Files, &runnerv1.WorkspaceFile{Path: file.Path, Content: file.Content})
	}
	return resp, nil
}

func workspaceState(_ context.Context, guard *pathguard.Guard) (string, bool, bool) {
	// Even `git status` may execute repository-controlled fsmonitor hooks or
	// clean/process filters. Registration and context reads must never execute
	// workspace code. Lstat also avoids following a repository's .git symlink.
	_, err := guard.Handle().Lstat(".git")
	isGit := err == nil
	// The RPC currently has no "unknown" dirty state. Conservatively flag Git
	// workspaces as dirty instead of claiming a clean tree without a safe check.
	return guard.Root(), isGit, isGit
}

func (s *Service) runtimeForWorkspace(id string) (*workspaceRuntime, error) {
	guard, err := s.registry.ResolveGuard(id)
	if err != nil {
		if errors.Is(err, ErrWorkspaceNotRegistered) {
			return nil, status.Error(codes.NotFound, "workspace not registered")
		}
		if errors.Is(err, ErrWorkspacePathOutsideRoot) || errors.Is(err, ErrWorkspacePathAlreadyRegistered) {
			return nil, status.Error(codes.PermissionDenied, "workspace path is no longer safe")
		}
		return nil, status.Error(codes.Unavailable, "workspace registry or filesystem is temporarily unavailable")
	}
	return &workspaceRuntime{root: guard.Root(), guard: guard, executor: command.NewExecutor(guard), collector: s.collector, newTransaction: func() transaction { return s.newTransaction(guard) }}, nil
}
func (s *Service) GetExecution(_ context.Context, req *runnerv1.GetExecutionRequest) (*runnerv1.ExecuteApprovedPlanResponse, error) {
	finish, err := s.beginCall()
	if err != nil {
		return nil, err
	}
	defer finish()
	if v, ok := s.idem.Get(req.RequestId); ok {
		return v, nil
	}
	return nil, status.Error(codes.NotFound, "execution not found")
}
func (s *Service) ExecuteApprovedPlan(ctx context.Context, req *runnerv1.ExecuteApprovedPlanRequest) (*runnerv1.ExecuteApprovedPlanResponse, error) {
	finish, err := s.beginCall()
	if err != nil {
		return nil, err
	}
	defer finish()
	if req.GetRequestId() == "" {
		return nil, status.Error(codes.InvalidArgument, "request_id is required")
	}
	plan := schema.ExecutionPlan{Version: int(req.PlanVersion), Acceptance: req.Acceptance}
	if plan.Acceptance == nil {
		plan.Acceptance = []string{}
	}
	for _, p := range req.Patches {
		plan.Patches = append(plan.Patches, schema.Patch{Path: p.Path, UnifiedDiff: p.UnifiedDiff, BeforeHash: p.BeforeHash})
	}
	for _, c := range req.Commands {
		plan.Commands = append(plan.Commands, schema.Command{Executable: c.Executable, Args: c.Args, WorkDir: c.WorkDir, TimeoutSeconds: int(c.TimeoutSeconds), Purpose: c.Purpose})
	}
	for _, c := range req.VerificationCommands {
		plan.VerificationCommands = append(plan.VerificationCommands, schema.Command{Executable: c.Executable, Args: c.Args, WorkDir: c.WorkDir, TimeoutSeconds: int(c.TimeoutSeconds), Purpose: c.Purpose})
	}
	if plan.Patches == nil {
		plan.Patches = []schema.Patch{}
	}
	if plan.Commands == nil {
		plan.Commands = []schema.Command{}
	}
	if s.signer == nil {
		return nil, status.Error(codes.FailedPrecondition, "approval signing key is not configured")
	}
	if req.ExpiresAt <= 0 || strings.TrimSpace(req.Nonce) == "" {
		return nil, status.Error(codes.PermissionDenied, "approval expiry and nonce required")
	}
	if err := s.signer.Verify(req.ApprovalHash, req.RunId, req.WorkspaceId, int(req.PlanVersion), plan, req.ExpiresAt, req.Nonce); err != nil {
		return nil, status.Error(codes.PermissionDenied, "approval signature invalid")
	}
	// Authenticate the exact signed request even when returning an old result.
	// Expired credentials may retrieve their own saved result, never execute anew.
	if saved, err := s.idem.GetApproved(req.RequestId, req.ApprovalHash); err != nil {
		return nil, executionStoreError(err)
	} else if saved != nil {
		return saved, nil
	}
	if !s.trustedSingleUser && (len(req.Patches) > 0 || len(req.Commands) > 0 || len(req.VerificationCommands) > 0) {
		return nil, status.Error(codes.FailedPrecondition, "workspace patches and commands remain disabled in shared mode; --trusted-single-user is a local user-trust exception, not a sandbox")
	}
	if !(s.trustedSingleUser && s.allowCommands) && (len(req.Commands) > 0 || len(req.VerificationCommands) > 0) {
		return &runnerv1.ExecuteApprovedPlanResponse{RequestId: req.RequestId, Status: "FAILED", ErrorCode: "command_execution_disabled"}, nil
	}
	if time.Now().Unix() > req.ExpiresAt {
		return nil, status.Error(codes.PermissionDenied, "approval expired")
	}
	runtime, err := s.runtimeForWorkspace(req.WorkspaceId)
	if err != nil {
		return nil, err
	}
	lock, err := acquireWorkspaceExecutionLock(ctx, runtime.guard)
	if err != nil {
		return nil, workspaceLockStatus(err)
	}
	defer lock.Close()
	saved, release, err := s.idem.Claim(req.RequestId, req.ApprovalHash, req.Nonce)
	if err != nil {
		return nil, executionStoreError(err)
	}
	if saved != nil {
		return saved, nil
	}
	defer release()
	response := &runnerv1.ExecuteApprovedPlanResponse{RequestId: req.RequestId, Status: "SUCCEEDED"}
	transaction := runtime.newTransaction()
	if closer, ok := transaction.(interface{ Close() error }); ok {
		defer closer.Close()
	}
	patchesApplied := len(plan.Patches) > 0
	if patchesApplied {
		if _, err := transaction.Apply(ctx, plan.Patches); err != nil {
			response.Status = "FAILED"
			response.ErrorCode = "patch_failed"
			var rollbackErr *files.RollbackError
			if errors.As(err, &rollbackErr) {
				response.ErrorCode = "rollback_failed:patch_failed"
			}
			if err := s.idem.Complete(req.RequestId, response); err != nil {
				return nil, executionStoreError(err)
			}
			return response, nil
		}
	}
	runCommands := func(commands []schema.Command, kind string) bool {
		for _, c := range commands {
			result, runErr := runtime.executor.Run(ctx, command.Spec{Executable: c.Executable, Args: c.Args, WorkDir: c.WorkDir, Timeout: time.Duration(c.TimeoutSeconds) * time.Second, OutputLimit: 1 << 20})
			step := &runnerv1.StepResult{Kind: kind, Name: c.Executable, ExitCode: int32(result.ExitCode), Stdout: result.Stdout, Stderr: result.Stderr, DurationMs: result.Duration.Milliseconds(), Status: "SUCCEEDED"}
			if runErr != nil || result.TimedOut || result.ExitCode != 0 {
				step.Status = "FAILED"
				response.Status = "FAILED"
				response.ErrorCode = fmt.Sprintf("%s_failed:%s", kind, c.Executable)
				response.Steps = append(response.Steps, step)
				if patchesApplied {
					if err := transaction.Restore(); err != nil {
						response.ErrorCode = fmt.Sprintf("rollback_failed:%s", response.ErrorCode)
					}
				}
				return false
			}
			response.Steps = append(response.Steps, step)
		}
		return true
	}
	if runCommands(plan.Commands, "command") {
		runCommands(plan.VerificationCommands, "verification")
	}
	if err := s.idem.Complete(req.RequestId, response); err != nil {
		return nil, executionStoreError(err)
	}
	return response, nil
}

func executionStoreError(err error) error {
	switch {
	case errors.Is(err, idempotency.ErrInProgress):
		return status.Error(codes.Aborted, "execution already in progress")
	case errors.Is(err, idempotency.ErrRequestMismatch):
		return status.Error(codes.PermissionDenied, "request id is bound to another or legacy approval")
	case errors.Is(err, idempotency.ErrNonceUsed):
		return status.Error(codes.PermissionDenied, "approval nonce already used")
	default:
		return status.Error(codes.Internal, "execution state could not be persisted or read")
	}
}

func workspaceLockStatus(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "workspace operation canceled while waiting for its execution fence")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "workspace execution fence deadline exceeded")
	default:
		return status.Error(codes.Unavailable, "workspace execution fence is unavailable")
	}
}
