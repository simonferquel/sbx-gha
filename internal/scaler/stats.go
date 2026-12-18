package scaler

import "time"

// PoolStats is a snapshot of a pool. A runner whose job GitHub reported completed counts in its last state until it exits.
type PoolStats struct {
	Starting, Idle, Busy, Removing int
	// AssignedJobs is the last TotalAssignedJobs reported by GitHub, less the jobs of runners that exited before it was refreshed.
	AssignedJobs int
}

// Stats returns a snapshot of the pool.
func (p *Pool) Stats() PoolStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	stats := PoolStats{AssignedJobs: p.assigned}
	for _, r := range p.runners {
		switch r.state {
		case runnerStarting:
			stats.Starting++
		case runnerIdle:
			stats.Idle++
		case runnerBusy:
			stats.Busy++
		case runnerRemoving:
			stats.Removing++
		}
	}
	return stats
}

// Observer is told about the events of a pool. Its methods are called without the pool's lock held and must not block.
type Observer interface {
	// RunnerStarted is called when a runner is registered as started, with the time since the decision to start it.
	RunnerStarted(took time.Duration)
	// RunnerStartFailed is called when starting a runner fails. A start interrupted by the shutdown is not a failure.
	RunnerStartFailed()
	// RunnerExited is called when the process of a runner exits, whether or not the runner took a job.
	RunnerExited(tookJob bool)
}

type noObserver struct{}

func (noObserver) RunnerStarted(time.Duration) {}
func (noObserver) RunnerStartFailed()          {}
func (noObserver) RunnerExited(bool)           {}
