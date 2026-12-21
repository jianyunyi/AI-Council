package command

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
)

type Spec struct {
	Executable  string
	Args        []string
	WorkDir     string
	Timeout     time.Duration
	OutputLimit int64
}
type Result struct {
	ExitCode       int
	Stdout, Stderr string
	Duration       time.Duration
	TimedOut       bool
}
type Executor struct{ guard *pathguard.Guard }

const commandWaitDelay = 250 * time.Millisecond

func NewExecutor(guard *pathguard.Guard) *Executor { return &Executor{guard: guard} }

func (e *Executor) Run(ctx context.Context, spec Spec) (Result, error) {
	if spec.Timeout <= 0 {
		spec.Timeout = 60 * time.Second
	}
	if spec.OutputLimit <= 0 {
		spec.OutputLimit = 1 << 20
	}
	ctx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()
	workDir, err := e.guard.ResolveDirectory(spec.WorkDir)
	if err != nil {
		return Result{}, err
	}
	cmd := exec.CommandContext(ctx, spec.Executable, spec.Args...)
	configureProcessGroup(cmd)
	// A descendant can inherit stdout/stderr after the direct command exits.
	// Bound os/exec's pipe-drain wait; the platform hook below then cleans up
	// any remaining members of the command's process group.
	cmd.WaitDelay = commandWaitDelay
	// Commands are unconfined. cmd.Dir reopens a pathname and does not inherit
	// the file API's pinned capability; programs can access the entire host
	// authority of this process. Service permits this only for trusted local
	// single-user mode with an additional explicit command opt-in.
	cmd.Dir = workDir
	cmd.Env = safeEnvironment()
	stdout, stderr := &limitBuffer{limit: spec.OutputLimit}, &limitBuffer{limit: spec.OutputLimit}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	started := time.Now()
	err = cmd.Run()
	cleanupErr := cleanupProcessGroup(cmd)
	result := Result{Stdout: stdout.String(), Stderr: stderr.String(), Duration: time.Since(started), TimedOut: ctx.Err() == context.DeadlineExceeded}
	if cleanupErr != nil {
		return result, fmt.Errorf("terminate command process group: %w", cleanupErr)
	}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	} else {
		result.ExitCode = -1
	}
	if err != nil && !result.TimedOut && ctx.Err() != context.Canceled {
		return result, nil
	}
	return result, nil
}

type limitBuffer struct {
	bytes.Buffer
	limit     int64
	truncated bool
}

func (b *limitBuffer) Write(p []byte) (int, error) {
	remain := b.limit - int64(b.Len())
	if remain <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if int64(len(p)) > remain {
		_, _ = b.Buffer.Write(p[:remain])
		b.truncated = true
		return len(p), nil
	}
	return b.Buffer.Write(p)
}
func safeEnvironment() []string {
	out := make([]string, 0, 5)
	// Keep only process-discovery and temporary-directory variables. This is
	// enough for argv execution on Windows while avoiding arbitrary secret env.
	// HOME is required by Linux toolchains (go/npm caches); still no secrets.
	for _, key := range []string{"PATH", "PATHEXT", "SystemRoot", "ComSpec", "TEMP", "TMP", "HOME", "GOCACHE", "GOPATH", "GOMODCACHE"} {
		if value, ok := os.LookupEnv(key); ok {
			out = append(out, key+"="+value)
		}
	}
	return out
}
