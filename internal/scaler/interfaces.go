// Package scaler keeps the number of runners of one pool matched to the jobs
// GitHub assigns to the pool's runner scale set.
package scaler

import (
	"context"

	"github.com/actions/scaleset"

	"github.com/simonferquel/sbx-gha/internal/config"
)

// StartRequest describes the runner environment to create.
type StartRequest struct {
	// Name is the runner name registered in the JIT config.
	Name string
	Pool config.Pool
	// JITConfig is the single-use registration. Implementations must keep it out of logs and errors.
	JITConfig string
}

// Provisioner creates the environment of one runner and starts the runner process in it.
type Provisioner interface {
	// Start returns once the runner process is started. The error must not contain the JIT config.
	Start(ctx context.Context, req StartRequest) (Instance, error)
}

// Instance is the environment of one started runner.
type Instance interface {
	// Wait blocks until the runner process has exited, and returns nil then. It returns a non-nil error
	// only when the environment is gone or its state can never be known again: implementations retry
	// transient failures themselves. It also returns when the environment disappears on its own, for
	// example when its time limit expires. The pool treats any return as the end of the runner.
	Wait(ctx context.Context) error
	// JobStarted tells the environment that its runner has taken a job. The pool calls it at most once,
	// so that an implementation can restart a time limit counted from the creation of the environment.
	JobStarted(ctx context.Context) error
	// Delete removes the environment. It is idempotent.
	Delete(ctx context.Context) error
}

// RunnerClient registers and removes the runners of a scale set. It is satisfied by *scaleset.Client.
type RunnerClient interface {
	GenerateJitRunnerConfig(ctx context.Context, setting *scaleset.RunnerScaleSetJitRunnerSetting, scaleSetID int) (*scaleset.RunnerScaleSetJitRunnerConfig, error)
	RemoveRunner(ctx context.Context, runnerID int64) error
}

// JobAcquirer claims jobs announced by the message session. It is satisfied by *scaleset.MessageSessionClient.
type JobAcquirer interface {
	AcquireJobs(ctx context.Context, requestIDs []int64) ([]int64, error)
}

// ScaleSetClient manages runner scale sets. It is satisfied by *scaleset.Client.
type ScaleSetClient interface {
	GetRunnerScaleSet(ctx context.Context, runnerGroupID int, name string) (*scaleset.RunnerScaleSet, error)
	CreateRunnerScaleSet(ctx context.Context, scaleSet *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error)
	UpdateRunnerScaleSet(ctx context.Context, scaleSetID int, scaleSet *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error)
}

var (
	_ RunnerClient   = (*scaleset.Client)(nil)
	_ ScaleSetClient = (*scaleset.Client)(nil)
	_ JobAcquirer    = (*scaleset.MessageSessionClient)(nil)
)
