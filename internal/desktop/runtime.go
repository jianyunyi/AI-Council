package desktop

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sync"
	"time"
)

const (
	defaultPollInterval = 100 * time.Millisecond
	defaultStopTimeout  = 5 * time.Second
)

type RuntimeState string

const (
	StateStopped  RuntimeState = "stopped"
	StateStarting RuntimeState = "starting"
	StateReady    RuntimeState = "ready"
	StateStopping RuntimeState = "stopping"
	StateFailed   RuntimeState = "failed"
)

type RuntimeStatus struct {
	State             RuntimeState
	CouncilURL        string
	RunnerURL         string
	RunnerGRPCAddress string
	LastError         string
}

// WebRuntime contains the ephemeral local connection data needed by the
// embedded WebView. It is intentionally separate from RuntimeStatus so normal
// diagnostics cannot accidentally serialize the session token.
type WebRuntime struct {
	APIBase      string `json:"api_base"`
	SessionToken string `json:"session_token"`
}

// HealthChecker probes a child service readiness URL.
type HealthChecker interface {
	Check(context.Context, string) error
}

type HealthCheckFunc func(context.Context, string) error

func (check HealthCheckFunc) Check(ctx context.Context, url string) error {
	return check(ctx, url)
}

// ShutdownRequest is an authenticated request to a process-local service.
// The token is deliberately absent from RuntimeStatus and logs.
type ShutdownRequest struct {
	URL   string
	Token string
}

type ShutdownRequestFunc func(context.Context, ShutdownRequest) error

type RuntimeOptions struct {
	Config          Config
	WorkspaceRoot   string
	Starter         CommandStarter
	HealthChecker   HealthChecker
	HealthCheck     HealthCheckFunc
	ShutdownRequest ShutdownRequestFunc
	PollInterval    time.Duration
	StopTimeout     time.Duration
	TLSCert         string
	TLSKey          string
	RBACRole        string
	RBACSubject     string
	Environment     map[string]string
}

type Runtime struct {
	mu     sync.Mutex
	stopMu sync.Mutex

	options      RuntimeOptions
	starter      CommandStarter
	checker      HealthChecker
	shutdown     ShutdownRequestFunc
	status       RuntimeStatus
	children     []*managedProcess
	stopWatch    chan struct{}
	sessionToken string
}

type managedProcess struct {
	name    string
	process Process
	done    chan struct{}
}

func NewRuntime(options RuntimeOptions) *Runtime {
	starter := options.Starter
	if starter == nil {
		starter = ExecCommandStarter{}
	}
	checker := options.HealthChecker
	if checker == nil && options.HealthCheck != nil {
		checker = options.HealthCheck
	}
	if checker == nil {
		checker = HealthCheckFunc(defaultHealthCheck)
	}
	shutdown := options.ShutdownRequest
	if shutdown == nil {
		shutdown = defaultShutdownRequest
	}
	if options.PollInterval <= 0 {
		options.PollInterval = defaultPollInterval
	}
	if options.StopTimeout <= 0 {
		options.StopTimeout = defaultStopTimeout
	}
	return &Runtime{
		options:  options,
		starter:  starter,
		checker:  checker,
		shutdown: shutdown,
		status:   RuntimeStatus{State: StateStopped},
	}
}

func (r *Runtime) runnerArguments(httpAddress, grpcAddress string) []string {
	args := []string{
		"--trusted-single-user",
		"--listen", httpAddress,
		"--grpc-listen", grpcAddress,
		"--workspace-root", r.options.WorkspaceRoot,
		"--db", filepath.Join(r.options.Config.DataDir, "runner.db"),
		"--tls-cert", r.options.TLSCert,
		"--tls-key", r.options.TLSKey,
	}
	if r.options.Config.AllowCommandExecution {
		args = append(args, "--allow-command-execution")
	}
	return args
}

func (r *Runtime) Start(ctx context.Context) error {
	r.mu.Lock()
	if r.status.State != StateStopped {
		state := r.status.State
		r.mu.Unlock()
		return fmt.Errorf("desktop runtime cannot start while %s", state)
	}
	r.status = RuntimeStatus{State: StateStarting}
	r.stopWatch = make(chan struct{})
	r.mu.Unlock()

	runnerHTTP, err := reserveLoopbackAddress()
	if err != nil {
		return r.failStart("allocate runner HTTP address")
	}
	runnerGRPC, err := reserveLoopbackAddress()
	if err != nil {
		return r.failStart("allocate runner gRPC address")
	}
	councilHTTP, err := reserveLoopbackAddress()
	if err != nil {
		return r.failStart("allocate council HTTP address")
	}
	token, err := NewSessionToken()
	if err != nil {
		return r.failStart("create session token")
	}
	// Per-start approval signing key shared by Council and Runner. Approvals do
	// not survive a restart (their nonce/signature live in memory), so an
	// ephemeral key per Start is consistent and never touches disk.
	signingKeyBytes := make([]byte, 32)
	if _, err := rand.Read(signingKeyBytes); err != nil {
		return r.failStart("create approval signing key")
	}
	signingKey := hex.EncodeToString(signingKeyBytes)
	runnerLog, err := newRotatingLogWriter(filepath.Join(r.options.Config.LogDir, "runner.log"), 0)
	if err != nil {
		return r.failStart("create runner log")
	}
	councilLog, err := newRotatingLogWriter(filepath.Join(r.options.Config.LogDir, "council.log"), 0)
	if err != nil {
		return r.failStart("create council log")
	}

	runnerArgs := r.runnerArguments(runnerHTTP, runnerGRPC)
	councilArgs := []string{
		"--listen", councilHTTP,
		"--db", filepath.Join(r.options.Config.DataDir, "council.db"),
		"--runner", runnerGRPC,
		"--tls-cert", r.options.TLSCert,
		"--tls-key", r.options.TLSKey,
		"--rbac-role", r.options.RBACRole,
		"--rbac-bootstrap-subject", r.options.RBACSubject,
	}
	if r.options.TLSCert != "" && r.options.TLSKey != "" {
		councilArgs = append(councilArgs, "--runner-tls")
	}
	if r.options.RBACRole != "" && r.options.RBACSubject != "" {
		councilArgs = append(councilArgs, "--rbac-bootstrap-token", token)
	}

	startContext := context.WithoutCancel(ctx)
	councilEnvironment := cloneEnvironment(r.options.Environment)
	if councilEnvironment == nil {
		councilEnvironment = map[string]string{}
	}
	if r.options.WorkspaceRoot != "" {
		councilEnvironment["RUNNER_WORKSPACE_ROOT"] = r.options.WorkspaceRoot
	}
	// Tokens and the approval signing key travel through the child environment,
	// never argv, so they never appear in process listings. Council and Runner
	// share one session token and one signing key. The RBAC bootstrap token
	// stays a flag: it is a first-run-only credential, not a long-lived one.
	councilEnvironment["COUNCIL_TOKEN"] = token
	councilEnvironment["RUNNER_TOKEN"] = token
	councilEnvironment["AICOUNCIL_APPROVAL_SIGNING_KEY"] = signingKey
	runnerEnvironment := map[string]string{
		"RUNNER_TOKEN":                   token,
		"AICOUNCIL_APPROVAL_SIGNING_KEY": signingKey,
	}
	runner, err := r.startChild(startContext, "runner", ProcessSpec{
		Name:   r.options.Config.RunnerBinary,
		Args:   runnerArgs,
		Env:    runnerEnvironment,
		Stdout: runnerLog,
		Stderr: runnerLog,
	})
	if err != nil {
		return r.failStart("start runner")
	}
	council, err := r.startChild(startContext, "council", ProcessSpec{
		Name:   r.options.Config.CouncilBinary,
		Args:   councilArgs,
		Env:    councilEnvironment,
		Stdout: councilLog,
		Stderr: councilLog,
	})
	if err != nil {
		r.setChildren([]*managedProcess{runner})
		_ = r.Stop(context.Background())
		r.mu.Lock()
		r.status.State = StateFailed
		r.status.LastError = "start council"
		r.mu.Unlock()
		return errors.New("start council")
	}

	r.mu.Lock()
	r.children = []*managedProcess{runner, council}
	r.status.CouncilURL = serviceURL(councilHTTP, r.options.TLSCert, r.options.TLSKey)
	r.status.RunnerURL = "http://" + runnerHTTP
	r.status.RunnerGRPCAddress = runnerGRPC
	r.sessionToken = token
	stopWatch := r.stopWatch
	r.mu.Unlock()

	go func() {
		select {
		case <-ctx.Done():
			_ = r.Stop(context.Background())
		case <-stopWatch:
		}
	}()
	return nil
}

func (r *Runtime) WaitReady(ctx context.Context) error {
	for {
		status := r.Status()
		switch status.State {
		case StateStopped:
			return errors.New("desktop runtime is not running")
		case StateStopping:
			return errors.New("desktop runtime is stopping")
		case StateFailed:
			if status.LastError == "" {
				return errors.New("desktop runtime failed")
			}
			return errors.New(status.LastError)
		case StateReady:
			return nil
		}

		runnerErr := r.checker.Check(ctx, status.RunnerURL+"/healthz")
		councilErr := r.checker.Check(ctx, status.CouncilURL+"/healthz")
		if runnerErr == nil && councilErr == nil {
			r.mu.Lock()
			if r.status.State == StateStarting {
				r.status.State = StateReady
			}
			ready := r.status.State == StateReady
			r.mu.Unlock()
			if ready {
				return nil
			}
			continue
		}

		timer := time.NewTimer(r.options.PollInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (r *Runtime) Status() RuntimeStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *Runtime) WebRuntime() (WebRuntime, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status.State != StateStarting && r.status.State != StateReady {
		return WebRuntime{}, errors.New("desktop runtime is not running")
	}
	if r.status.CouncilURL == "" || r.sessionToken == "" {
		return WebRuntime{}, errors.New("desktop runtime connection is unavailable")
	}
	return WebRuntime{APIBase: r.status.CouncilURL + "/api/v1", SessionToken: r.sessionToken}, nil
}

func (r *Runtime) Stop(ctx context.Context) error {
	r.stopMu.Lock()
	defer r.stopMu.Unlock()

	r.mu.Lock()
	if r.status.State == StateStopped {
		r.mu.Unlock()
		return nil
	}
	r.status.State = StateStopping
	children := append([]*managedProcess(nil), r.children...)
	councilURL := r.status.CouncilURL
	runnerURL := r.status.RunnerURL
	token := r.sessionToken
	if r.stopWatch != nil {
		close(r.stopWatch)
		r.stopWatch = nil
	}
	r.mu.Unlock()

	for i := len(children) - 1; i >= 0; i-- {
		request := ShutdownRequest{Token: token}
		switch children[i].name {
		case "council":
			request.URL = councilURL + "/shutdown"
		case "runner":
			request.URL = runnerURL + "/shutdown"
		}
		if request.URL != "" && request.Token != "" {
			_ = r.shutdown(ctx, request)
		}
	}

	for i := len(children) - 1; i >= 0; i-- {
		_ = children[i].process.Stop()
	}

	timer := time.NewTimer(r.options.StopTimeout)
	defer timer.Stop()
	for _, child := range children {
		select {
		case <-child.done:
		case <-ctx.Done():
			r.killRunning(children)
			r.markStopped()
			return ctx.Err()
		case <-timer.C:
			r.killRunning(children)
			r.markStopped()
			return nil
		}
	}

	r.markStopped()
	return nil
}

func (r *Runtime) startChild(ctx context.Context, logicalName string, spec ProcessSpec) (*managedProcess, error) {
	process, err := r.starter.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	child := &managedProcess{name: logicalName, process: process, done: make(chan struct{})}
	go func() {
		_ = process.Wait()
		close(child.done)
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.status.State == StateStarting || r.status.State == StateReady {
			r.status.State = StateFailed
			r.status.LastError = logicalName + " exited unexpectedly"
		}
	}()
	return child, nil
}

func (r *Runtime) failStart(message string) error {
	r.mu.Lock()
	r.status.State = StateFailed
	r.status.LastError = message
	r.mu.Unlock()
	return errors.New(message)
}

func (r *Runtime) setChildren(children []*managedProcess) {
	r.mu.Lock()
	r.children = children
	r.mu.Unlock()
}

func (r *Runtime) killRunning(children []*managedProcess) {
	for _, child := range children {
		select {
		case <-child.done:
		default:
			_ = child.process.Kill()
		}
	}
}

func (r *Runtime) markStopped() {
	r.mu.Lock()
	r.children = nil
	r.status.State = StateStopped
	r.status.LastError = ""
	r.sessionToken = ""
	r.mu.Unlock()
}

func reserveLoopbackAddress() (string, error) {
	listener, err := AllocateLoopbackPort()
	if err != nil {
		return "", err
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return "", err
	}
	return address, nil
}

func serviceURL(address, cert, key string) string {
	if cert != "" && key != "" {
		return "https://" + address
	}
	return "http://" + address
}

func cloneEnvironment(environment map[string]string) map[string]string {
	if len(environment) == 0 {
		return nil
	}
	clone := make(map[string]string, len(environment))
	for key, value := range environment {
		clone[key] = value
	}
	return clone
}

func defaultHealthCheck(ctx context.Context, url string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("health endpoint returned HTTP %d", response.StatusCode)
	}
	return nil
}

func defaultShutdownRequest(ctx context.Context, request ShutdownRequest) error {
	parsed, err := url.Parse(request.URL)
	if err != nil {
		return err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("unsupported local shutdown scheme %q", parsed.Scheme)
	}
	host := parsed.Hostname()
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("shutdown endpoint %q is not loopback", request.URL)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if parsed.Scheme == "https" {
		// The URL is allocated locally and the one-time session token
		// authenticates the peer. This permits a user-supplied self-signed cert.
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true} // #nosec G402
	}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, request.URL, nil)
	if err != nil {
		return err
	}
	httpRequest.Header.Set("Authorization", "Bearer "+request.Token)
	response, err := client.Do(httpRequest)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		return fmt.Errorf("shutdown endpoint returned HTTP %d", response.StatusCode)
	}
	return nil
}
