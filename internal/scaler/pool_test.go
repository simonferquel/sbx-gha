package scaler

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/actions/scaleset"

	"github.com/simonferquel/sbx-gha/internal/config"
)

func TestScaleStartsRunnersForAssignedJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))

		h.mustScale(assigned(3))

		names := h.started()
		if len(names) != 3 {
			t.Fatalf("started %d runners, want 3", len(names))
		}
		namePattern := regexp.MustCompile(`^linux-[0-9a-f]{8}$`)
		for _, name := range names {
			if !namePattern.MatchString(name) {
				t.Errorf("runner name %q does not match %s", name, namePattern)
			}
		}
		slices.Sort(names)
		if len(slices.Compact(names)) != 3 {
			t.Errorf("runner names are not distinct: %v", names)
		}
	})
}

func TestScaleCapsRunnersAtMaxRunners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 2))

		h.mustScale(assigned(5))

		if got := len(h.started()); got != 2 {
			t.Errorf("started %d runners, want 2 (maxRunners)", got)
		}
	})
}

func TestScaleKeepsMinRunnersWithoutJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(2, 5))

		h.mustScale(assigned(0))
		if got := len(h.started()); got != 2 {
			t.Fatalf("started %d runners with no job, want 2 (minRunners)", got)
		}

		h.mustScale(assigned(1))
		if got := len(h.started()); got != 3 {
			t.Errorf("started %d runners with one job, want 3 (minRunners + 1)", got)
		}
	})
}

func TestScaleAcquiresAvailableJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		msg := assigned(0)
		msg.JobAvailableMessages = []*scaleset.JobAvailable{
			{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 11}},
			{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 12}},
		}

		h.mustScale(msg)
		h.mustScale(assigned(0))

		if got, want := h.jobs.calls(), [][]int64{{11, 12}}; !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("AcquireJobs calls = %v, want %v", got, want)
		}
	})
}

func TestScaleReturnsAcquireError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		acquireErr := errors.New("session expired")
		h.jobs.err = acquireErr
		msg := assigned(2)
		msg.JobAvailableMessages = []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 11}}}

		err := h.scale(msg)

		if !errors.Is(err, acquireErr) {
			t.Errorf("Scale error = %v, want it to wrap %v", err, acquireErr)
		}
		if got := h.started(); len(got) != 0 {
			t.Errorf("started %v after a failed acquisition, want nothing", got)
		}
	})
}

func TestScaleReturnsWhileStartIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		gate := make(chan struct{})
		h.prov.gate = gate

		h.mustScale(assigned(1))

		names := h.started()
		if len(names) != 1 {
			t.Fatalf("started %d runners, want 1 in flight", len(names))
		}
		if h.prov.instance(names[0]) != nil {
			t.Fatal("the start completed although it is blocked")
		}
		close(gate)
		synctest.Wait()
		if h.prov.instance(names[0]) == nil {
			t.Error("the start did not complete once released")
		}
	})
}

func TestStartLimiterBoundsConcurrentStartsAcrossPools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 1))
		limiter := NewStartLimiter(1)
		first := h.newPool(config.Pool{Name: "a", MaxRunners: 1}, limiter, 0)
		second := h.newPool(config.Pool{Name: "b", MaxRunners: 1}, limiter, 0)
		gate := make(chan struct{})
		h.prov.gate = gate

		for _, pool := range []*Pool{first, second} {
			if err := pool.Scale(t.Context(), assigned(1)); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if got := len(h.started()); got != 1 {
			t.Fatalf("%d starts in flight with a limit of 1, want 1", got)
		}

		close(gate)
		synctest.Wait()

		if got := len(h.started()); got != 2 {
			t.Errorf("%d starts after release, want 2", got)
		}
		if got := h.prov.maxConcurrentStarts(); got != 1 {
			t.Errorf("up to %d starts ran concurrently, want 1", got)
		}
	})
}

func TestRunnerExitDeletesInstanceAndStartsReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(1, 5))
		h.mustScale(assigned(0))
		name := h.started()[0]
		h.mustScale(jobStarted(name))

		h.prov.instance(name).exit()
		synctest.Wait()

		if got := h.deleted(); !slices.Equal(got, []string{name}) {
			t.Errorf("deleted instances = %v, want [%s]", got, name)
		}
		if got := len(h.started()); got != 2 {
			t.Errorf("started %d runners, want 2 (a replacement keeping minRunners)", got)
		}
	})
}

func TestRunnerExitWithoutJobRemovesRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(1))
		name := h.started()[0]

		h.prov.instance(name).exit()
		synctest.Wait()

		if got := h.removed(); !slices.Equal(got, []string{name}) {
			t.Errorf("removed registrations = %v, want [%s]", got, name)
		}
		if got := h.deleted(); !slices.Equal(got, []string{name}) {
			t.Errorf("deleted instances = %v, want [%s]", got, name)
		}
	})
}

func TestRunnerExitAfterJobStartedKeepsRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(1))
		name := h.started()[0]
		h.mustScale(jobStarted(name))

		h.prov.instance(name).exit()
		synctest.Wait()

		if got := h.deleted(); !slices.Equal(got, []string{name}) {
			t.Fatalf("deleted instances = %v, want [%s]", got, name)
		}
		if got := h.removed(); len(got) != 0 {
			t.Errorf("removed registrations %v after the job started, want none", got)
		}
	})
}

func TestStartFailureRemovesRunnerAndBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.prov.fail = func(call int) error {
			if call <= 2 {
				return errors.New("no capacity")
			}
			return nil
		}

		h.mustScale(assigned(1))
		if got, want := h.removed(), h.started(); !slices.Equal(got, want) || len(got) != 1 {
			t.Fatalf("removed registrations = %v, want the failed runner %v", got, want)
		}

		expectStartsAfter := func(wait time.Duration, want int) {
			t.Helper()
			time.Sleep(wait)
			synctest.Wait()
			if got := len(h.started()); got != want {
				t.Fatalf("%d starts, want %d", got, want)
			}
		}
		expectStartsAfter(999*time.Millisecond, 1)
		expectStartsAfter(time.Millisecond, 2)
		expectStartsAfter(1999*time.Millisecond, 2)
		expectStartsAfter(time.Millisecond, 3)
	})
}

func TestSuccessfulStartResetsBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.prov.fail = func(call int) error {
			if call == 1 || call == 3 {
				return errors.New("no capacity")
			}
			return nil
		}
		h.mustScale(assigned(1))
		time.Sleep(time.Second)
		synctest.Wait()
		if got := len(h.started()); got != 2 {
			t.Fatalf("%d starts after the first backoff, want 2", got)
		}

		h.prov.instance(h.started()[1]).exit()
		synctest.Wait()
		if got := len(h.started()); got != 3 {
			t.Fatalf("%d starts after the exit, want 3", got)
		}

		time.Sleep(999 * time.Millisecond)
		synctest.Wait()
		if got := len(h.started()); got != 3 {
			t.Fatalf("%d starts before the reset backoff elapsed, want 3", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if got := len(h.started()); got != 4 {
			t.Errorf("%d starts after 1s, want 4: the backoff was not reset by the success", got)
		}
	})
}

func TestExcessIdleRunnerRemovedBeforeDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(2))

		h.mustScale(assigned(1))

		events := h.events.all()
		if len(events) != 2 || !strings.HasPrefix(events[0], "remove:") || !strings.HasPrefix(events[1], "delete:") {
			t.Fatalf("events = %v, want a removal followed by a delete", events)
		}
		if strings.TrimPrefix(events[0], "remove:") != strings.TrimPrefix(events[1], "delete:") {
			t.Errorf("events = %v, want the same runner removed and deleted", events)
		}
	})
}

func TestExcessRunnerKeptWhenJobStillRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.gh.removeErr = func(int) error {
			return fmt.Errorf("request failed: %w", scaleset.JobStillRunningError)
		}
		h.mustScale(assigned(2))

		h.mustScale(assigned(1))
		h.mustScale(nil)
		h.mustScale(nil)

		removed := h.removed()
		if len(removed) != 2 || removed[0] == removed[1] {
			t.Fatalf("removal attempts = %v, want one per runner: a runner with a job must be marked busy", removed)
		}
		if got := h.deleted(); len(got) != 0 {
			t.Errorf("deleted instances %v although GitHub reported a running job", got)
		}

		h.prov.instance(removed[0]).exit()
		synctest.Wait()
		if got := h.removed(); len(got) != 2 {
			t.Errorf("removal attempts after the exit = %v, want the registration of a busy runner kept", got)
		}
	})
}

func TestStartingRunnersNeverRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.prov.gate = make(chan struct{})
		h.mustScale(assigned(3))

		h.mustScale(assigned(0))

		if got := h.removed(); len(got) != 0 {
			t.Errorf("removed %v while all runners were starting, want none", got)
		}
		if got := h.deleted(); len(got) != 0 {
			t.Errorf("deleted %v while all runners were starting, want none", got)
		}
	})
}

func TestBusyRunnersNeverRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(3))
		names := h.started()
		h.mustScale(jobStarted(names[0]))
		h.mustScale(jobStarted(names[1]))

		h.mustScale(assigned(0))

		if got := h.removed(); !slices.Equal(got, []string{names[2]}) {
			t.Errorf("removed = %v, want only the idle runner %s", got, names[2])
		}
	})
}

func TestNilMessageKeepsLastStatistics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(2))

		h.mustScale(nil)
		h.mustScale(&scaleset.RunnerScaleSetMessage{MessageID: 4})

		if got := h.removed(); len(got) != 0 {
			t.Errorf("removed %v on messages without statistics, want none", got)
		}
		if got := len(h.started()); got != 2 {
			t.Errorf("started %d runners, want 2", got)
		}
	})
}

func TestNilMessageRetriesFailedRemoval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.gh.removeErr = func(call int) error {
			if call == 1 {
				return errors.New("github unavailable")
			}
			return nil
		}
		h.mustScale(assigned(2))
		h.mustScale(assigned(1))
		if got := h.deleted(); len(got) != 0 {
			t.Fatalf("deleted %v after a failed removal, want nothing", got)
		}

		h.mustScale(nil)

		if got := len(h.removed()); got != 2 {
			t.Errorf("%d removal attempts, want 2: a nil message must re-evaluate", got)
		}
		if got := len(h.deleted()); got != 1 {
			t.Errorf("%d deleted instances, want 1", got)
		}
	})
}

func TestRedeliveredMessageDoesNotOverStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		gate := make(chan struct{})
		h.prov.gate = gate
		msg := assigned(2)
		msg.JobAvailableMessages = []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 11}}}

		h.mustScale(msg)
		h.mustScale(msg)
		h.mustScale(nil)
		if got := len(h.started()); got != 2 {
			t.Fatalf("%d starts while blocked, want 2", got)
		}

		close(gate)
		synctest.Wait()
		h.mustScale(msg)

		if got := len(h.started()); got != 2 {
			t.Errorf("%d starts after redelivery, want 2", got)
		}
		if got := len(h.jobs.calls()); got != 3 {
			t.Errorf("%d acquisitions, want one per delivery of the message (3)", got)
		}
	})
}

func TestJITConfigNeverLoggedOrReturned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.gh.removeErr = func(int) error { return errors.New("github unavailable") }
		h.prov.fail = func(call int) error {
			if call == 2 {
				return errors.New("no capacity")
			}
			return nil
		}
		var returned []error

		h.jobs.err = errors.New("session expired")
		availableJob := assigned(1)
		availableJob.JobAvailableMessages = []*scaleset.JobAvailable{{JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: 11}}}
		returned = append(returned, h.scale(availableJob))
		h.jobs.err = nil

		returned = append(returned, h.scale(assigned(2)))
		time.Sleep(time.Second)
		synctest.Wait()
		for _, name := range h.started() {
			if instance := h.prov.instance(name); instance != nil {
				instance.exit()
			}
		}
		synctest.Wait()
		returned = append(returned, h.scale(assigned(0)))

		requests := h.prov.startRequests()
		if len(requests) == 0 || !strings.HasPrefix(requests[0].JITConfig, jitSecretPrefix) {
			t.Fatalf("the provisioner did not receive a JIT config: %+v", requests)
		}
		logs := h.logs.String()
		if !strings.Contains(logs, "runner start failed") || !strings.Contains(logs, "removing the runner registration failed") {
			t.Fatalf("the failure paths were not exercised, logs:\n%s", logs)
		}
		if strings.Contains(logs, jitSecretPrefix) {
			t.Errorf("a JIT config appears in the logs:\n%s", logs)
		}
		for _, err := range returned {
			if err != nil && strings.Contains(err.Error(), jitSecretPrefix) {
				t.Errorf("a JIT config appears in the returned error %q", err)
			}
		}
	})
}

func TestShutdownStopsStarting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.prov.fail = func(call int) error {
			if call == 1 {
				return errors.New("no capacity")
			}
			return nil
		}
		h.mustScale(assigned(1))
		if got := len(h.started()); got != 1 {
			t.Fatalf("%d starts before the shutdown, want 1", got)
		}

		if err := h.pool.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := len(h.started()); got != 1 {
			t.Errorf("%d starts: the backoff retry ran after the shutdown", got)
		}

		err := h.scale(assigned(3))
		if !errors.Is(err, ErrShutdown) {
			t.Errorf("Scale after the shutdown returned %v, want ErrShutdown", err)
		}
		if got := len(h.started()); got != 1 {
			t.Errorf("%d starts after Scale following the shutdown, want 1", got)
		}
	})
}

func TestShutdownInterruptsStartsInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.prov.gate = make(chan struct{})
		h.mustScale(assigned(2))

		if err := h.pool.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown with starts in flight: %v", err)
		}

		if got := h.removed(); len(got) != 0 {
			t.Errorf("removed %v for the interrupted starts, want none", got)
		}
		if got := len(h.started()); got != 2 {
			t.Errorf("%d starts, want 2", got)
		}
	})
}

func TestShutdownDeletesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(2))

		if err := h.pool.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		if events := h.events.all(); len(events) != 0 {
			t.Errorf("events after the shutdown = %v, want none: no instance deleted and no runner removed", events)
		}
		if got := len(h.started()); got != 2 {
			t.Errorf("%d starts, want 2", got)
		}
	})
}

func TestShutdownReturnsContextErrorOnTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		gate := make(chan struct{})
		h.prov.gate = gate
		h.prov.ignoreContext = true
		h.mustScale(assigned(1))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		err := h.pool.Shutdown(ctx)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Shutdown with a start that ignores cancellation returned %v, want the context error", err)
		}
		close(gate)
	})
}

func TestFinishedJobDoesNotChurnWhenStatisticsArriveBeforeTheExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(1, 3))
		h.mustScale(assigned(0))
		h.mustScale(assigned(1))
		busy := h.started()[0]
		h.mustScale(jobStarted(busy))

		h.mustScale(jobCompleted(busy, 0))
		if got := h.removed(); len(got) != 0 {
			t.Fatalf("removed %v when the job completed, want none: the finished runner is about to exit", got)
		}

		h.prov.instance(busy).exit()
		synctest.Wait()

		if got := len(h.started()); got != 2 {
			t.Errorf("%d starts, want 2: no replacement for a finished job", got)
		}
		if got := h.removed(); len(got) != 0 {
			t.Errorf("removed %v, want none", got)
		}
		if got := h.deleted(); !slices.Equal(got, []string{busy}) {
			t.Errorf("deleted = %v, want [%s]", got, busy)
		}
	})
}

func TestFinishedJobDoesNotChurnWhenTheExitIsSeenFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(1, 3))
		h.mustScale(assigned(0))
		h.mustScale(assigned(1))
		busy := h.started()[0]
		h.mustScale(jobStarted(busy))

		h.prov.instance(busy).exit()
		synctest.Wait()
		if got := len(h.started()); got != 2 {
			t.Fatalf("%d starts after the exit, want 2: the finished job must not get a replacement", got)
		}

		h.mustScale(assigned(0))
		if got := h.removed(); len(got) != 0 {
			t.Errorf("removed %v once the statistics caught up, want none", got)
		}
	})
}

func TestWaitErrorEndsTheRunner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(1))
		name := h.started()[0]

		h.prov.instance(name).exitWith(errors.New("sandbox lost"))
		synctest.Wait()

		if got := h.deleted(); !slices.Equal(got, []string{name}) {
			t.Errorf("deleted = %v, want [%s]", got, name)
		}
		if got := h.removed(); !slices.Equal(got, []string{name}) {
			t.Errorf("removed = %v, want [%s]", got, name)
		}
		if got := len(h.started()); got != 2 {
			t.Errorf("%d starts, want 2 (a replacement)", got)
		}
		if logs := h.logs.String(); !strings.Contains(logs, "sandbox lost") {
			t.Errorf("the Wait error was not logged:\n%s", logs)
		}
	})
}

func TestStartTimeoutCountsAsFailedStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.prov.gate = make(chan struct{})
		pool := h.newPool(linuxPool(0, 5), NewStartLimiter(1), 5*time.Minute)

		if err := pool.Scale(t.Context(), assigned(1)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5*time.Minute - time.Millisecond)
		synctest.Wait()
		if got := h.removed(); len(got) != 0 {
			t.Fatalf("removed %v before the timeout, want none", got)
		}

		time.Sleep(time.Millisecond)
		synctest.Wait()
		if got, want := h.removed(), h.started(); !slices.Equal(got, want) {
			t.Fatalf("removed = %v, want the timed out runner %v", got, want)
		}
		if got := len(h.started()); got != 1 {
			t.Fatalf("%d starts right after the timeout, want 1: the backoff applies", got)
		}

		time.Sleep(time.Second)
		synctest.Wait()
		if got := len(h.started()); got != 2 {
			t.Errorf("%d starts after the backoff, want 2: the slot of the timed out start must be released", got)
		}
	})
}

func TestJobStartedWhileStartingKeepsRunnerBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		gate := make(chan struct{})
		h.prov.gate = gate
		h.mustScale(assigned(1))
		h.mustScale(jobStarted(h.started()[0]))

		close(gate)
		synctest.Wait()
		h.mustScale(assigned(0))

		if got := h.removed(); len(got) != 0 {
			t.Errorf("removed %v: a runner that took a job while starting must stay busy", got)
		}
	})
}

func TestRunnerNotFoundOnRemovalIsAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.gh.removeErr = func(int) error {
			return fmt.Errorf("request failed: %w", scaleset.RunnerNotFoundError)
		}
		h.mustScale(assigned(2))

		h.mustScale(assigned(1))

		if got := len(h.deleted()); got != 1 {
			t.Errorf("%d deleted instances, want 1: a registration already gone counts as removed", got)
		}
	})
}

func TestBackoffIsCappedAtOneMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.prov.fail = func(int) error { return errors.New("no capacity") }
		h.mustScale(assigned(1))

		starts := 1
		for _, delay := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
			delay *= time.Second
			time.Sleep(delay - time.Millisecond)
			synctest.Wait()
			if got := len(h.started()); got != starts {
				t.Fatalf("%d starts %v after the failure, want %d", got, delay-time.Millisecond, starts)
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
			starts++
			if got := len(h.started()); got != starts {
				t.Fatalf("%d starts %v after the failure, want %d", got, delay, starts)
			}
		}
	})
}

func TestRunnerExitDuringRemovalDeletesInstanceOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		gate := make(chan struct{})
		h.gh.firstRemovalGate = gate
		h.mustScale(assigned(2))
		h.mustScale(assigned(1))
		removing := h.removed()
		if len(removing) != 1 {
			t.Fatalf("removals in flight = %v, want 1", removing)
		}

		h.prov.instance(removing[0]).exit()
		synctest.Wait()
		close(gate)
		synctest.Wait()

		if got := h.deleted(); !slices.Equal(got, removing) {
			t.Errorf("deleted = %v, want %v exactly once", got, removing)
		}
	})
}

func TestJobStartedIsReportedToTheInstanceOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(1))
		name := h.started()[0]

		h.mustScale(jobStarted(name))
		h.mustScale(jobStarted(name))

		if got := h.jobReports(); !slices.Equal(got, []string{name}) {
			t.Errorf("job reports = %v, want [%s] exactly once", got, name)
		}
	})
}

func TestJobStartedBeforeTheStartCompletesIsReportedAfterIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		gate := make(chan struct{})
		h.prov.gate = gate
		h.mustScale(assigned(1))
		name := h.started()[0]
		h.mustScale(jobStarted(name))
		if got := h.jobReports(); len(got) != 0 {
			t.Fatalf("job reported %v before the instance exists", got)
		}

		close(gate)
		synctest.Wait()

		if got := h.jobReports(); !slices.Equal(got, []string{name}) {
			t.Errorf("job reports = %v, want [%s] once the start completed", got, name)
		}
	})
}

func TestJobReportFailureIsLoggedAndRunnerStaysBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.prov.jobStartedErr = errors.New("restart refused")
		h.mustScale(assigned(1))
		name := h.started()[0]

		h.mustScale(jobStarted(name))
		h.mustScale(assigned(0))

		logs := h.logs.String()
		if !strings.Contains(logs, "restart refused") || !strings.Contains(logs, name) {
			t.Errorf("the failure was not logged with the runner name:\n%s", logs)
		}
		if got := h.removed(); len(got) != 0 {
			t.Errorf("removed %v: a runner whose job report failed must stay busy", got)
		}
	})
}

func TestJobIsNotReportedForRunnersWithoutJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(3))
		names := h.started()
		h.mustScale(jobStarted(names[0]))

		h.prov.instance(names[1]).exit()
		h.mustScale(assigned(1))

		if got := h.jobReports(); !slices.Equal(got, []string{names[0]}) {
			t.Errorf("job reports = %v, want only [%s]", got, names[0])
		}
	})
}

func TestJobStillRunningDuringRemovalIsReportedToTheInstance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.gh.removeErr = func(int) error {
			return fmt.Errorf("request failed: %w", scaleset.JobStillRunningError)
		}
		h.mustScale(assigned(2))

		h.mustScale(assigned(1))
		h.mustScale(nil)

		removed := h.removed()
		if got := h.jobReports(); len(got) != len(removed) || !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(removed))) {
			t.Errorf("job reports = %v, want one for each runner found busy %v", got, removed)
		}
	})
}

func TestFinishedIdleRunnerIsNeverPickedForRemoval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 5))
		h.mustScale(assigned(3))
		names := h.started()
		h.mustScale(jobStarted(names[2]))

		h.mustScale(jobCompleted(names[0], 0))

		if got := h.removed(); !slices.Equal(got, []string{names[1]}) {
			t.Errorf("removed = %v, want only the idle runner %s, not the finished %s", got, names[1], names[0])
		}
	})
}
