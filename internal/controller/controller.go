// Package controller runs the pools of a configuration: one scale set, one message listener and one scaler.Pool each.
package controller

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/metrics"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

const (
	initialBackoff      = time.Second
	maxBackoff          = time.Minute
	stableListenerRun   = 5 * time.Minute
	poolShutdownTimeout = 30 * time.Second
	sessionCloseTimeout = 10 * time.Second
)

// Session is a message session of a scale set. It is satisfied by *scaleset.MessageSessionClient.
type Session interface {
	listener.Client
	// Close deletes the session on the service.
	Close(ctx context.Context) error
}

// RunnerFinder lists the runner environments of a pool that already exist. It is satisfied by *provisioner.Provisioner.
type RunnerFinder interface {
	Existing(ctx context.Context, pool config.Pool, skip func(name string) bool) ([]scaler.ExistingRunner, error)
}

// RunnerLookup finds the registration of a runner by name. It returns nil without an error when there is none.
// It is satisfied by *scaleset.Client.
type RunnerLookup interface {
	GetRunnerByName(ctx context.Context, name string) (*scaleset.RunnerReference, error)
}

// Dependencies are the services the controller talks to.
type Dependencies struct {
	ScaleSets     scaler.ScaleSetClient
	Runners       scaler.RunnerClient
	RunnersByName RunnerLookup
	Provisioner   scaler.Provisioner
	Finder        RunnerFinder
	// OpenSession creates a message session for a scale set.
	OpenSession func(ctx context.Context, scaleSetID int) (Session, error)
	// Listen delivers the messages of the session to the scaler until ctx is done or a failure occurs.
	Listen func(ctx context.Context, session Session, cfg listener.Config, scaler listener.Scaler) error
	Logger *slog.Logger

	// HTTPListener, when set, is where Run serves /healthz, /readyz and /metrics until it returns.
	HTTPListener net.Listener

	// Metrics receives the pools' metrics. When nil, they are collected in a registry nobody reads.
	Metrics *metrics.Registry
}

// Run serves every pool of the configuration until ctx is done, then shuts the pools down and closes the message sessions.
// A failing pool is retried with a backoff and does not affect the others. Shutdown leaves runners, sandboxes and scale sets in place.
func Run(ctx context.Context, cfg *config.Config, deps Dependencies) {
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	if deps.Metrics == nil {
		deps.Metrics = metrics.New("", "")
	}
	limiter := scaler.NewStartLimiter(cfg.Controller.MaxConcurrentCreates)

	supervisors := make([]*supervisor, len(cfg.Pools))
	var running sync.WaitGroup
	for i, pool := range cfg.Pools {
		supervisors[i] = &supervisor{
			pool:    pool,
			deps:    deps,
			limiter: limiter,
			logger:  deps.Logger.With("pool", pool.Name),
		}
		supervisors[i].metrics = deps.Metrics.AddPool(pool, supervisors[i])
		running.Go(func() { supervisors[i].run(ctx) })
	}

	stopHTTP := serveHTTP(deps.HTTPListener, supervisors, deps.Metrics, deps.Logger)

	<-ctx.Done()
	deps.Logger.Info("shutting down")
	running.Wait()
	shutdownPools(supervisors, deps.Logger)
	var closing sync.WaitGroup
	for _, s := range supervisors {
		closing.Go(s.closeSession)
	}
	closing.Wait()
	stopHTTP()
}

func shutdownPools(supervisors []*supervisor, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), poolShutdownTimeout)
	defer cancel()
	var shuttingDown sync.WaitGroup
	for _, s := range supervisors {
		if s.scalerPool == nil {
			continue
		}
		shuttingDown.Go(func() {
			if err := s.scalerPool.Shutdown(ctx); err != nil {
				s.logger.Warn("pool did not shut down in time", "error", err)
			}
		})
	}
	shuttingDown.Wait()
}

type supervisor struct {
	pool    config.Pool
	deps    Dependencies
	limiter *scaler.StartLimiter
	logger  *slog.Logger

	scaleSetID int
	scalerPool *scaler.Pool
	jobs       currentSession
	session    Session

	adopted bool
	// adoptionFailures counts the attempts that failed on some runner, as opposed to on the listing.
	adoptionFailures int
	orphans          sync.WaitGroup

	metrics   *metrics.PoolMetrics
	listening atomic.Bool
	livePool  atomic.Pointer[scaler.Pool]
}

func (s *supervisor) run(ctx context.Context) {
	defer s.orphans.Wait()
	delay := initialBackoff
	for {
		listened, err := s.serve(ctx)
		if ctx.Err() != nil {
			return
		}
		s.closeSession()
		if listened >= stableListenerRun {
			delay = initialBackoff
		}
		s.metrics.ListenerRestarted()
		s.logger.Warn("pool listener stopped, restarting", "error", err, "retryIn", delay)
		if !sleep(ctx, delay) {
			return
		}
		delay = min(2*delay, maxBackoff)
	}
}

// serve returns how long the listener ran, which is zero when it never started, and why it stopped.
func (s *supervisor) serve(ctx context.Context) (time.Duration, error) {
	if s.scalerPool == nil {
		if err := s.createPool(ctx); err != nil {
			return 0, err
		}
	}
	if !s.adopted {
		if err := s.adoptExisting(ctx); err != nil {
			return 0, err
		}
		s.adopted = true
		s.orphans.Go(func() { s.deleteOrphansPeriodically(ctx) })
	}
	session, err := s.deps.OpenSession(ctx, s.scaleSetID)
	if err != nil {
		return 0, err
	}
	s.session = session
	s.jobs.set(session)

	started := time.Now()
	s.listening.Store(true)
	err = s.deps.Listen(ctx, session, listener.Config{ScaleSetID: s.scaleSetID, MaxRunners: s.pool.MaxRunners, Logger: s.listenerLogger(ctx)}, s.scalerPool)
	s.listening.Store(false)
	if err == nil {
		err = errors.New("listener returned without error")
	}
	return time.Since(started), err
}

func (s *supervisor) createPool(ctx context.Context) error {
	id, err := scaler.EnsureScaleSet(ctx, s.deps.ScaleSets, s.pool)
	if err != nil {
		return err
	}
	s.scaleSetID = id
	s.scalerPool = scaler.NewPool(scaler.PoolConfig{
		Pool:        s.pool,
		ScaleSetID:  id,
		GitHub:      s.deps.Runners,
		Jobs:        &s.jobs,
		Provisioner: s.deps.Provisioner,
		Limiter:     s.limiter,
		Logger:      s.deps.Logger,
		Observer:    s.metrics,
	})
	s.livePool.Store(s.scalerPool)
	s.logger.Info("pool started", "scaleSetID", id, "minRunners", s.pool.MinRunners, "maxRunners", s.pool.MaxRunners)
	return nil
}

func (s *supervisor) closeSession() {
	if s.session == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionCloseTimeout)
	defer cancel()
	s.jobs.set(nil)
	if err := s.session.Close(ctx); err != nil {
		s.logger.Warn("close message session", "error", err)
	}
	s.session = nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// currentSession lets the long-lived pool acquire jobs through whichever message session is open.
type currentSession struct {
	mu      sync.Mutex
	session Session
}

var _ scaler.JobAcquirer = (*currentSession)(nil)

func (c *currentSession) set(session Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.session = session
}

func (c *currentSession) AcquireJobs(ctx context.Context, requestIDs []int64) ([]int64, error) {
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	if session == nil {
		return nil, errors.New("no message session is open")
	}
	return session.AcquireJobs(ctx, requestIDs)
}
