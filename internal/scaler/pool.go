package scaler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"

	"github.com/simonferquel/sbx-gha/internal/config"
)

const (
	initialStartBackoff = time.Second
	maxStartBackoff     = time.Minute
	defaultStartTimeout = 10 * time.Minute
)

// ErrShutdown is returned by Scale once the pool is shut down, so that the listener stops without acknowledging the message.
var ErrShutdown = errors.New("pool is shut down")

// PoolConfig holds what a Pool depends on.
type PoolConfig struct {
	Pool        config.Pool
	ScaleSetID  int
	GitHub      RunnerClient
	Jobs        JobAcquirer
	Provisioner Provisioner
	// Limiter bounds concurrent starts across pools. When nil, a limiter with the default size is used.
	Limiter *StartLimiter
	// StartTimeout bounds one runner start, from the JIT config request to the return of Provisioner.Start.
	// A start that exceeds it counts as failed. When zero, 10 minutes apply.
	StartTimeout time.Duration
	// Logger receives the pool's logs. When nil, logs are discarded.
	Logger *slog.Logger
	// Observer is told about runner starts and exits. When nil, the events are ignored.
	Observer Observer
}

type runnerState int

const (
	runnerStarting runnerState = iota
	runnerIdle
	runnerBusy
	runnerRemoving
)

type runner struct {
	name     string
	id       int64
	state    runnerState
	everBusy bool
	// finished is set once GitHub reports the job completed: the runner is about to exit and no longer counts as live.
	finished bool
	// jobReported and jobPending track the one Instance.JobStarted call of the runner:
	// pending until the instance exists and the call is made.
	jobReported bool
	jobPending  bool
	instance    Instance
}

// Pool scales the runners of one pool. It implements listener.Scaler.
type Pool struct {
	cfg    PoolConfig
	logger *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu          sync.Mutex
	closed      bool
	runners     map[string]*runner
	assigned    int
	backoff     time.Duration
	nextStartAt time.Time
	retryTimer  *time.Timer
}

var _ listener.Scaler = (*Pool)(nil)

// NewPool returns a pool with no runner. Runners are started by Scale.
func NewPool(cfg PoolConfig) *Pool {
	if cfg.Limiter == nil {
		cfg.Limiter = NewStartLimiter(config.DefaultMaxConcurrentCreates)
	}
	if cfg.StartTimeout == 0 {
		cfg.StartTimeout = defaultStartTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Observer == nil {
		cfg.Observer = noObserver{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Pool{
		cfg:     cfg,
		logger:  cfg.Logger.With("pool", cfg.Pool.Name),
		ctx:     ctx,
		cancel:  cancel,
		runners: make(map[string]*runner),
	}
}

// Scale acquires the announced jobs, then starts or removes runners to match the assigned jobs.
// It never waits for a runner to start.
func (p *Pool) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage) error {
	if p.ctx.Err() != nil {
		return ErrShutdown
	}
	if err := p.acquireJobs(ctx, msg); err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrShutdown
	}
	if msg != nil {
		for _, started := range msg.JobStartedMessages {
			p.markNamedRunnerBusyLocked(started.RunnerName)
		}
		for _, completed := range msg.JobCompletedMessages {
			p.markFinishedLocked(completed.RunnerName)
		}
		if msg.Statistics != nil {
			p.assigned = msg.Statistics.TotalAssignedJobs
		}
	}
	p.evaluateLocked()
	return nil
}

// Shutdown stops starting runners and watching them, and waits for the pool's goroutines to return.
// It leaves instances, runners and the scale set in place.
func (p *Pool) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	if p.retryTimer != nil {
		p.retryTimer.Stop()
		p.retryTimer = nil
	}
	p.mu.Unlock()
	p.cancel()

	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Pool) acquireJobs(ctx context.Context, msg *scaleset.RunnerScaleSetMessage) error {
	if msg == nil || len(msg.JobAvailableMessages) == 0 {
		return nil
	}
	requestIDs := make([]int64, len(msg.JobAvailableMessages))
	for i, job := range msg.JobAvailableMessages {
		requestIDs[i] = job.RunnerRequestID
	}
	if _, err := p.cfg.Jobs.AcquireJobs(ctx, requestIDs); err != nil {
		return fmt.Errorf("acquire jobs: %w", err)
	}
	return nil
}

func (p *Pool) markNamedRunnerBusyLocked(name string) {
	r, ok := p.runners[name]
	if !ok {
		p.logger.Debug("job started on an unknown runner", "runner", name)
		return
	}
	p.markBusyLocked(r)
}

func (p *Pool) markBusyLocked(r *runner) {
	r.state = runnerBusy
	r.everBusy = true
	if !r.jobReported {
		r.jobReported = true
		r.jobPending = true
	}
	p.reportJobLocked(r)
}

func (p *Pool) reportJobLocked(r *runner) {
	if p.closed || !r.jobPending || r.instance == nil {
		return
	}
	r.jobPending = false
	p.wg.Add(1)
	go p.reportJob(r)
}

func (p *Pool) reportJob(r *runner) {
	defer p.wg.Done()
	if err := r.instance.JobStarted(p.ctx); err != nil && p.ctx.Err() == nil {
		p.logger.Warn("telling the runner environment about its job failed", "runner", r.name, "error", err)
	}
}

func (p *Pool) markFinishedLocked(name string) {
	if r, ok := p.runners[name]; ok {
		r.everBusy = true
		r.finished = true
	}
}

func (p *Pool) targetLocked() int {
	return min(p.cfg.Pool.MaxRunners, p.cfg.Pool.MinRunners+p.assigned)
}

func (p *Pool) liveLocked() int {
	live := 0
	for _, r := range p.runners {
		if r.state != runnerRemoving && !r.finished {
			live++
		}
	}
	return live
}

func (p *Pool) evaluateLocked() {
	if p.closed {
		return
	}
	target, live := p.targetLocked(), p.liveLocked()
	switch {
	case live < target:
		p.startRunnersLocked(target - live)
	case live > target:
		p.removeIdleRunnersLocked(live - target)
	}
}

func (p *Pool) startRunnersLocked(count int) {
	if wait := time.Until(p.nextStartAt); wait > 0 {
		p.scheduleRetryLocked(wait)
		return
	}
	for range count {
		r := &runner{name: p.newRunnerNameLocked(), state: runnerStarting}
		p.runners[r.name] = r
		p.wg.Add(1)
		go p.start(r)
	}
}

func (p *Pool) scheduleRetryLocked(wait time.Duration) {
	if p.retryTimer != nil {
		return
	}
	p.retryTimer = time.AfterFunc(wait, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.retryTimer = nil
		p.evaluateLocked()
	})
}

func (p *Pool) removeIdleRunnersLocked(count int) {
	for _, r := range p.runners {
		if count == 0 {
			return
		}
		if r.state != runnerIdle || r.finished {
			continue
		}
		r.state = runnerRemoving
		count--
		p.wg.Add(1)
		go p.remove(r)
	}
}

func (p *Pool) newRunnerNameLocked() string {
	for {
		var suffix [4]byte
		_, _ = rand.Read(suffix[:])
		name := p.cfg.Pool.Name + "-" + hex.EncodeToString(suffix[:])
		if _, taken := p.runners[name]; !taken {
			return name
		}
	}
}

func (p *Pool) start(r *runner) {
	defer p.wg.Done()
	decidedAt := time.Now()
	runnerID, instance, err := p.create(r.name)
	if p.ctx.Err() != nil {
		return
	}
	if err != nil {
		p.cfg.Observer.RunnerStartFailed()
		p.logger.Warn("runner start failed", "runner", r.name, "error", err)
		if runnerID != 0 {
			p.removeRegistration(r.name, runnerID)
		}
		p.forgetFailedStart(r)
		return
	}
	if p.registerStarted(r, runnerID, instance) {
		p.cfg.Observer.RunnerStarted(time.Since(decidedAt))
	}
}

// create returns the runner ID even when the start fails, so that the registration can be removed.
func (p *Pool) create(name string) (int64, Instance, error) {
	if err := p.cfg.Limiter.acquire(p.ctx); err != nil {
		return 0, nil, err
	}
	defer p.cfg.Limiter.release()

	ctx, cancel := context.WithTimeout(p.ctx, p.cfg.StartTimeout)
	defer cancel()

	jit, err := p.cfg.GitHub.GenerateJitRunnerConfig(ctx, &scaleset.RunnerScaleSetJitRunnerSetting{Name: name}, p.cfg.ScaleSetID)
	if err != nil {
		return 0, nil, fmt.Errorf("generate JIT config: %w", err)
	}
	if jit == nil || jit.Runner == nil {
		return 0, nil, errors.New("generate JIT config: response has no runner")
	}
	runnerID := int64(jit.Runner.ID)

	instance, err := p.cfg.Provisioner.Start(ctx, StartRequest{Name: name, Pool: p.cfg.Pool, JITConfig: jit.EncodedJITConfig})
	if err != nil {
		return runnerID, nil, fmt.Errorf("start runner: %w", err)
	}
	return runnerID, instance, nil
}

func (p *Pool) forgetFailedStart(r *runner) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.runners, r.name)
	if p.backoff == 0 {
		p.backoff = initialStartBackoff
	}
	p.nextStartAt = time.Now().Add(p.backoff)
	p.backoff = min(2*p.backoff, maxStartBackoff)
	p.evaluateLocked()
}

// registerStarted reports whether the runner was registered, which it is not once the pool is closed.
func (p *Pool) registerStarted(r *runner, runnerID int64, instance Instance) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	r.id = runnerID
	r.instance = instance
	if r.state == runnerStarting {
		r.state = runnerIdle
	}
	p.reportJobLocked(r)
	p.backoff = 0
	p.nextStartAt = time.Time{}
	p.logger.Info("runner started", "runner", r.name, "runnerID", r.id)
	p.wg.Add(1)
	go p.watch(r)
	p.evaluateLocked()
	return true
}

func (p *Pool) watch(r *runner) {
	defer p.wg.Done()
	err := r.instance.Wait(p.ctx)
	if p.ctx.Err() != nil {
		return
	}
	if err != nil {
		p.logger.Warn("waiting for the runner failed", "runner", r.name, "error", err)
	}
	everBusy, claimed := p.claimExited(r)
	if !claimed {
		return
	}
	p.logger.Info("runner exited", "runner", r.name, "tookJob", everBusy)
	p.cfg.Observer.RunnerExited(everBusy)
	p.deleteInstance(r)
	if !everBusy {
		p.removeRegistration(r.name, r.id)
	}
}

func (p *Pool) remove(r *runner) {
	defer p.wg.Done()
	err := p.cfg.GitHub.RemoveRunner(p.ctx, r.id)
	if p.ctx.Err() != nil {
		return
	}
	switch {
	case err == nil || errors.Is(err, scaleset.RunnerNotFoundError):
		if p.claim(r) {
			p.logger.Info("idle runner removed", "runner", r.name)
			p.deleteInstance(r)
		}
	case errors.Is(err, scaleset.JobStillRunningError):
		p.logger.Info("runner has a job, keeping it", "runner", r.name)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.markBusyLocked(r)
	default:
		p.logger.Warn("removing idle runner failed", "runner", r.name, "error", err)
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.state == runnerRemoving {
			r.state = runnerIdle
		}
	}
}

// claim makes the caller the only one to clean the runner up, and starts a replacement when one is needed.
func (p *Pool) claim(r *runner) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runners[r.name] != r {
		return false
	}
	delete(p.runners, r.name)
	p.evaluateLocked()
	return true
}

// claimExited is claim for a runner whose process exited. A runner that took a job and exited
// before GitHub reported the job completed still counts in the assigned jobs: drop it until
// the next statistics arrive, so no replacement is started for a job that is over.
func (p *Pool) claimExited(r *runner) (everBusy, claimed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runners[r.name] != r {
		return false, false
	}
	delete(p.runners, r.name)
	if r.everBusy && !r.finished {
		p.assigned = max(0, p.assigned-1)
	}
	p.evaluateLocked()
	return r.everBusy, true
}

func (p *Pool) deleteInstance(r *runner) {
	if err := r.instance.Delete(p.ctx); err != nil {
		p.logger.Warn("deleting the runner instance failed", "runner", r.name, "error", err)
	}
}

func (p *Pool) removeRegistration(name string, runnerID int64) {
	err := p.cfg.GitHub.RemoveRunner(p.ctx, runnerID)
	if err != nil && !errors.Is(err, scaleset.RunnerNotFoundError) {
		p.logger.Warn("removing the runner registration failed", "runner", name, "runnerID", runnerID, "error", err)
	}
}
