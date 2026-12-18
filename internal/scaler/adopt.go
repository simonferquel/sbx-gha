package scaler

import (
	"errors"
	"fmt"
	"time"
)

// ErrListing is wrapped by the error of a provisioner that could not list the existing environments at all,
// as opposed to one that could not examine some of them.
var ErrListing = errors.New("list the existing runner environments")

// ExistingRunner is a runner environment left by an earlier controller, found again by the provisioner.
type ExistingRunner struct {
	// Name is the runner name, which is also the name of its environment.
	Name string
	// EnvironmentID identifies the environment in the provider's own terms; it is meant for logs.
	EnvironmentID string
	CreatedAt     time.Time
	// ProcessRunning reports whether the runner process is still running.
	ProcessRunning bool
	// Instance always supports Delete. Wait and JobStarted are only meaningful when the process was found.
	Instance Instance
}

// Adopt registers a runner started by an earlier controller as idle, and watches it like a runner the pool started.
// Idle is safe even when the runner is running a job: removing an idle runner asks GitHub first, and GitHub refuses
// while a job runs, which marks the runner busy.
func (p *Pool) Adopt(name string, runnerID int64, instance Instance) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrShutdown
	}
	if _, known := p.runners[name]; known {
		return fmt.Errorf("runner %q is already known to the pool", name)
	}
	r := &runner{name: name, id: runnerID, state: runnerIdle, instance: instance}
	p.runners[name] = r
	p.logger.Info("runner adopted", "runner", name, "runnerID", runnerID)
	p.wg.Add(1)
	go p.watch(r)
	return nil
}

// Knows reports whether the pool tracks a runner of that name in any state, including one whose start is in flight.
func (p *Pool) Knows(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, known := p.runners[name]
	return known
}
