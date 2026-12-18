package scaler

import (
	"errors"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/simonferquel/sbx-gha/internal/config"
)

type recordingObserver struct {
	mu       sync.Mutex
	started  []time.Duration
	failed   int
	exitedBy []bool
}

func (o *recordingObserver) RunnerStarted(took time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.started = append(o.started, took)
}

func (o *recordingObserver) RunnerStartFailed() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.failed++
}

func (o *recordingObserver) RunnerExited(tookJob bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.exitedBy = append(o.exitedBy, tookJob)
}

func newObservedHarness(t *testing.T, pool config.Pool, observer Observer) *harness {
	t.Helper()
	h := newHarness(t, pool)
	h.pool = NewPool(PoolConfig{
		Pool:        pool,
		ScaleSetID:  9,
		GitHub:      h.gh,
		Jobs:        h.jobs,
		Provisioner: h.prov,
		Logger:      slog.New(slog.DiscardHandler),
		Observer:    observer,
	})
	t.Cleanup(func() { _ = h.pool.Shutdown(t.Context()) })
	return h
}

func TestStatsCountsRunnersThroughStartJobAndExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		gate := make(chan struct{})
		h.prov.gate = gate

		h.mustScale(assigned(1))
		if got, want := h.pool.Stats(), (PoolStats{Starting: 1, AssignedJobs: 1}); got != want {
			t.Fatalf("while starting: Stats() = %+v, want %+v", got, want)
		}

		close(gate)
		synctest.Wait()
		if got, want := h.pool.Stats(), (PoolStats{Idle: 1, AssignedJobs: 1}); got != want {
			t.Fatalf("once started: Stats() = %+v, want %+v", got, want)
		}

		name := h.started()[0]
		h.mustScale(jobStarted(name))
		if got, want := h.pool.Stats(), (PoolStats{Busy: 1, AssignedJobs: 1}); got != want {
			t.Fatalf("with a job: Stats() = %+v, want %+v", got, want)
		}

		h.prov.instance(name).exit()
		synctest.Wait()
		if got, want := h.pool.Stats(), (PoolStats{}); got != want {
			t.Fatalf("after the exit: Stats() = %+v, want %+v", got, want)
		}
	})
}

func TestStatsCountsRunnersBeingRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		gate := make(chan struct{})
		h.gh.firstRemovalGate = gate
		h.mustScale(assigned(2))

		h.mustScale(assigned(1))

		if got, want := h.pool.Stats(), (PoolStats{Idle: 1, Removing: 1, AssignedJobs: 1}); got != want {
			t.Fatalf("Stats() = %+v, want %+v", got, want)
		}
		close(gate)
	})
}

func TestObserverHearsEachSuccessfulStartOnceWithItsDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		observer := &recordingObserver{}
		h := newObservedHarness(t, linuxPool(0, 5), observer)
		gate := make(chan struct{})
		h.prov.gate = gate
		h.mustScale(assigned(1))

		time.Sleep(30 * time.Second)
		close(gate)
		synctest.Wait()

		if len(observer.started) != 1 || observer.started[0] != 30*time.Second {
			t.Errorf("RunnerStarted calls = %v, want one of 30s", observer.started)
		}
		if observer.failed != 0 || len(observer.exitedBy) != 0 {
			t.Errorf("unexpected failures %d or exits %v", observer.failed, observer.exitedBy)
		}
	})
}

func TestObserverHearsEachFailedStartOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		observer := &recordingObserver{}
		h := newObservedHarness(t, linuxPool(0, 5), observer)
		h.prov.fail = func(call int) error { return errors.New("no capacity") }

		h.mustScale(assigned(1))

		if observer.failed != 1 || len(observer.started) != 0 {
			t.Errorf("failures = %d, successes = %v, want 1 and none", observer.failed, observer.started)
		}
	})
}

func TestObserverDoesNotCountAStartInterruptedByShutdownAsFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		observer := &recordingObserver{}
		h := newObservedHarness(t, linuxPool(0, 5), observer)
		h.prov.gate = make(chan struct{})
		h.mustScale(assigned(1))

		_ = h.pool.Shutdown(t.Context())

		if observer.failed != 0 || len(observer.started) != 0 {
			t.Errorf("failures = %d, successes = %v, want none", observer.failed, observer.started)
		}
	})
}

func TestObserverHearsRunnerExitsWithWhetherTheyTookAJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		observer := &recordingObserver{}
		h := newObservedHarness(t, linuxPool(0, 5), observer)
		h.mustScale(assigned(2))
		names := h.started()
		h.mustScale(jobStarted(names[0]))

		h.prov.instance(names[0]).exit()
		synctest.Wait()
		h.prov.instance(names[1]).exit()
		synctest.Wait()

		if len(observer.exitedBy) != 2 || !observer.exitedBy[0] || observer.exitedBy[1] {
			t.Errorf("RunnerExited calls = %v, want [true false]", observer.exitedBy)
		}
	})
}

func TestNilObserverIsAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newObservedHarness(t, linuxPool(0, 5), nil)
		h.prov.fail = func(call int) error {
			if call == 1 {
				return errors.New("no capacity")
			}
			return nil
		}
		h.mustScale(assigned(1))
		time.Sleep(time.Second)
		synctest.Wait()
		h.prov.instance(h.started()[1]).exit()
		synctest.Wait()
	})
}

func TestRegisterStartedRefusesARunnerOfAClosedPool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		if !h.pool.registerStarted(&runner{name: "linux-1", state: runnerStarting}, 1, &fakeInstance{exited: make(chan struct{}), events: h.events}) {
			t.Fatal("registerStarted refused a runner of an open pool")
		}
		_ = h.pool.Shutdown(t.Context())

		if h.pool.registerStarted(&runner{name: "linux-2", state: runnerStarting}, 2, nil) {
			t.Error("registerStarted accepted a runner of a closed pool, so its start would be counted as a success")
		}
	})
}
