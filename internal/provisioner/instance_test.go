package provisioner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"
)

const testInterval = 10 * time.Second

func startedInstance(t *testing.T, api *fakeAPI, opts Options) (*instance, *syncBuffer) {
	t.Helper()
	logger, logs := newLogger()
	opts.Logger = logger
	if opts.WaitInterval == 0 {
		opts.WaitInterval = testInterval
	}
	started := mustStart(t, api, opts, testRequest())
	started.jitter = func(d time.Duration) time.Duration { return d }
	return started, logs
}

func TestWaitPollsAtTheConfiguredInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{running(), running(), exitedWith(0)}
		inst, _ := startedInstance(t, api, Options{WaitInterval: 7 * time.Second})
		begin := time.Now()

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		polls := api.sandbox.process.pollTimes()
		if len(polls) != 3 {
			t.Fatalf("polls = %d, want 3", len(polls))
		}
		for n, at := range polls {
			if want := begin.Add(time.Duration(n+1) * 7 * time.Second); !at.Equal(want) {
				t.Errorf("poll %d at +%v, want +%v", n, at.Sub(begin), want.Sub(begin))
			}
		}
	})
}

func TestDefaultJitterStaysWithinBounds(t *testing.T) {
	jitter := jitterWithin(0.2)
	distinct := map[time.Duration]bool{}
	for range 200 {
		got := jitter(testInterval)
		if got < 8*time.Second || got > 12*time.Second {
			t.Fatalf("jittered interval %v outside 8s..12s", got)
		}
		distinct[got] = true
	}
	if len(distinct) < 2 {
		t.Error("jitter always returns the same interval")
	}
}

func TestStartUsesTheDefaultJitterAndInterval(t *testing.T) {
	inst := mustStart(t, newFakeAPI(), Options{}, testRequest())
	if inst.interval != 10*time.Second {
		t.Errorf("interval = %v, want 10s", inst.interval)
	}
	if got := inst.jitter(inst.interval); got < 8*time.Second || got > 12*time.Second {
		t.Errorf("jittered interval = %v", got)
	}
}

func TestWaitRetriesTransientErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{
			failing(&sandbox.Error{StatusCode: 503, Code: sandbox.ErrorCodeUnavailable}),
			failing(&sandbox.Error{StatusCode: 429, Code: sandbox.ErrorCodeResourceExhausted, Details: sandbox.ErrorDetails{Reason: "RATE_LIMITED"}}),
			failing(errNetwork),
			exitedWith(0),
		}
		inst, logs := startedInstance(t, api, Options{})

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		if polls := len(api.sandbox.process.pollTimes()); polls != 4 {
			t.Errorf("polls = %d, want 4", polls)
		}
		if !strings.Contains(logs.String(), "HTTP 503") {
			t.Errorf("transient error not logged: %s", logs.String())
		}
	})
}

func TestWaitReturnsNilAndLogsTheExitCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{exitedWith(0)}
		inst, logs := startedInstance(t, api, Options{})

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		if !strings.Contains(logs.String(), "exit_code=0") {
			t.Errorf("exit code not logged: %s", logs.String())
		}
		if api.sandbox.process.outputs != 0 {
			t.Errorf("output read for a successful runner")
		}
	})
}

func TestWaitReturnsAnErrorWhenTheSandboxIsGone(t *testing.T) {
	for name, gone := range map[string]error{
		"not found": errGone,
		"gone":      &sandbox.Error{StatusCode: 410, Code: sandbox.ErrorCodeGone},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := newFakeAPI()
				api.sandbox.process.script = []pollResult{running(), failing(gone)}
				inst, _ := startedInstance(t, api, Options{})

				err := inst.Wait(context.Background())

				if err == nil || !strings.Contains(err.Error(), "sb-1") {
					t.Errorf("err = %v, want an error naming the sandbox", err)
				}
			})
		})
	}
}

func TestWaitEndsAtOnceWhenTheSandboxIsNotRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{
			failing(&sandbox.Error{StatusCode: 409, Code: sandbox.ErrorCodeConflict, Details: sandbox.ErrorDetails{Reason: "SANDBOX_NOT_RUNNING"}}),
			running(),
		}
		inst, _ := startedInstance(t, api, Options{})

		err := inst.Wait(context.Background())

		if err == nil || len(api.sandbox.process.pollTimes()) != 1 {
			t.Errorf("err = %v after %d polls, want an error at the first", err, len(api.sandbox.process.pollTimes()))
		}
	})
}

func TestWaitEndsAtTheFifthConsecutivePermanentError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{failing(errDenied), failing(errDenied), failing(errDenied), failing(errDenied), failing(errDenied), running()}
		inst, _ := startedInstance(t, api, Options{})

		err := inst.Wait(context.Background())

		if err == nil || !strings.Contains(err.Error(), "cannot be known") {
			t.Fatalf("err = %v, want the state of the runner to be unknown", err)
		}
		if polls := len(api.sandbox.process.pollTimes()); polls != 5 {
			t.Errorf("polls = %d, want 5", polls)
		}
	})
}

func TestWaitKeepsGoingWhenASuccessOrATransientErrorBreaksAPermanentStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{
			failing(errDenied), failing(errDenied), failing(errDenied), failing(errDenied), running(),
			failing(errDenied), failing(errDenied), failing(errDenied), failing(errDenied), failing(errNetwork),
			failing(errDenied), failing(errDenied), failing(errDenied), failing(errDenied), exitedWith(0),
		}
		inst, _ := startedInstance(t, api, Options{})

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		if polls := len(api.sandbox.process.pollTimes()); polls != 15 {
			t.Errorf("polls = %d, want 15", polls)
		}
	})
}

func TestWaitNeverEndsOnTransientErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transient := []error{
			&sandbox.Error{StatusCode: 503, Code: sandbox.ErrorCodeUnavailable},
			&sandbox.Error{StatusCode: 429, Code: sandbox.ErrorCodeResourceExhausted},
			&sandbox.Error{StatusCode: 429, Code: sandbox.ErrorCodeConflict, Details: sandbox.ErrorDetails{Reason: "RATE_LIMITED"}},
			&sandbox.Error{StatusCode: 500, Code: sandbox.ErrorCodeInternal},
			&sandbox.Error{StatusCode: 502, Code: sandbox.ErrorCodeUpstreamError},
			&sandbox.Error{StatusCode: 504, Code: sandbox.ErrorCodeDeadlineExceeded},
			errNetwork,
		}
		api := newFakeAPI()
		for range 3 {
			for _, err := range transient {
				api.sandbox.process.script = append(api.sandbox.process.script, failing(err))
			}
		}
		api.sandbox.process.script = append(api.sandbox.process.script, exitedWith(0))
		inst, _ := startedInstance(t, api, Options{})

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		if polls := len(api.sandbox.process.pollTimes()); polls != 3*len(transient)+1 {
			t.Errorf("polls = %d, want %d", polls, 3*len(transient)+1)
		}
	})
}

func TestWaitLogsTheFirstFailureOfAStreakThenEveryTenth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		for range 25 {
			api.sandbox.process.script = append(api.sandbox.process.script, failing(errNetwork))
		}
		api.sandbox.process.script = append(api.sandbox.process.script, exitedWith(0), failing(errNetwork), exitedWith(0))
		inst, logs := startedInstance(t, api, Options{})

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		if got := strings.Count(logs.String(), "retrying"); got != 3 {
			t.Errorf("%d retry lines, want 3 (failures 1, 11 and 21): %s", got, logs.String())
		}
		for _, want := range []string{"consecutive_failures=1 ", "consecutive_failures=11 ", "consecutive_failures=21 "} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("logs lack %q", want)
			}
		}
	})
}

func TestWaitReturnsTheContextErrorWhenCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inst, _ := startedInstance(t, newFakeAPI(), Options{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- inst.Wait(ctx) }()
		synctest.Wait()

		cancel()

		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}

func TestWaitReturnsTheContextErrorWhenCancelledDuringAPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{failing(errGone)}
		api.sandbox.process.onPoll = cancel
		inst, _ := startedInstance(t, api, Options{})

		if err := inst.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}

func TestWaitLogsTheTailOfTheOutputWhenTheRunnerFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output strings.Builder
		for n := 1; n <= 30; n++ {
			output.WriteString("line " + string(rune('A'+n%26)) + "-" + strings.Repeat("x", n) + "\n")
		}
		output.WriteString("registration " + testJITConfig + " rejected\n")
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{exitedWith(3)}
		api.sandbox.process.output = processOutput{Tail: []byte(output.String())}
		inst, logs := startedInstance(t, api, Options{})

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		logged := logs.String()
		for _, want := range []string{"level=WARN", "exit_code=3", "rejected", "[REDACTED]"} {
			if !strings.Contains(logged, want) {
				t.Errorf("logs lack %q: %s", want, logged)
			}
		}
		if strings.Contains(logged, "-"+strings.Repeat("x", 10)+`\n`) {
			t.Errorf("logs hold more than the last lines: %s", logged)
		}
		if strings.Contains(logged, testJITConfig) {
			t.Errorf("logs contain the JIT config: %s", logged)
		}
	})
}

func TestWaitTakesTheExitCodeFromTheOutputWhenTheProcessDoesNotReportIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		code := 2
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{{state: processState{Exited: true}}}
		api.sandbox.process.output = processOutput{Tail: []byte("boom\n"), ExitCode: &code}
		inst, logs := startedInstance(t, api, Options{})

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		if !strings.Contains(logs.String(), "exit_code=2") || !strings.Contains(logs.String(), "boom") {
			t.Errorf("exit code and tail not logged: %s", logs.String())
		}
	})
}

func TestWaitKeepsTheJITConfigOutOfErrorsAndLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		echoed := &sandbox.Error{StatusCode: 404, Code: sandbox.ErrorCodeNotFound, Message: "env " + testJITConfig}
		api := newFakeAPI()
		api.sandbox.process.script = []pollResult{failing(errors.New("transient " + testJITConfig)), failing(echoed)}
		inst, logs := startedInstance(t, api, Options{})

		err := inst.Wait(context.Background())

		if err == nil || !strings.Contains(err.Error(), "env [REDACTED]") {
			t.Fatalf("err = %v, want the redacted service message", err)
		}
		if strings.Contains(err.Error(), testJITConfig) || strings.Contains(logs.String(), testJITConfig) {
			t.Errorf("JIT config leaked: err=%v logs=%s", err, logs.String())
		}
		if !strings.Contains(logs.String(), "transient [REDACTED]") {
			t.Errorf("transient error not logged redacted: %s", logs.String())
		}
	})
}

func TestJobStartedRestartsTheTimeLimitWithTheJobTimeout(t *testing.T) {
	api := newFakeAPI()
	inst, _ := startedInstance(t, api, Options{})

	if err := inst.JobStarted(context.Background()); err != nil {
		t.Fatalf("JobStarted: %v", err)
	}

	if len(api.sandbox.renewals) != 1 || api.sandbox.renewals[0] != 2*time.Hour {
		t.Errorf("renewals = %v, want [2h]", api.sandbox.renewals)
	}
}

func TestJobStartedWithoutSandboxDeadlineRestartsOnlyTheLocalTimeLimit(t *testing.T) {
	api := newFakeAPI()
	inst, _ := startedInstance(t, api, Options{WithoutSandboxDeadline: true})
	inst.restartDeadline(time.Now().Add(-time.Hour))

	if err := inst.JobStarted(context.Background()); err != nil {
		t.Fatalf("JobStarted: %v", err)
	}

	if len(api.sandbox.renewals) != 0 {
		t.Errorf("renewals = %v, want none", api.sandbox.renewals)
	}
	if remaining, limited := inst.timeUntilDeadline(); !limited || remaining < 2*time.Hour-time.Minute {
		t.Errorf("time until the deadline = %v, want about 2h", remaining)
	}
}

func TestJobStartedReportsAFailureWithoutTheJITConfig(t *testing.T) {
	api := newFakeAPI()
	api.sandbox.renewResults = []error{errors.New("refused " + testJITConfig)}
	inst, _ := startedInstance(t, api, Options{})

	err := inst.JobStarted(context.Background())

	if err == nil || !strings.Contains(err.Error(), "refused [REDACTED]") || strings.Contains(err.Error(), testJITConfig) {
		t.Errorf("err = %v", err)
	}
}

func TestDeleteIsIdempotentAndAcceptsAMissingSandbox(t *testing.T) {
	api := newFakeAPI()
	api.sandbox.deleteResults = []error{nil, errGone, &sandbox.Error{StatusCode: 410, Code: sandbox.ErrorCodeGone}}
	inst, _ := startedInstance(t, api, Options{})

	for call := 1; call <= 3; call++ {
		if err := inst.Delete(context.Background()); err != nil {
			t.Fatalf("Delete #%d: %v", call, err)
		}
	}

	if api.sandbox.deleteCalls != 3 {
		t.Errorf("delete calls = %d, want 3", api.sandbox.deleteCalls)
	}
}

func TestDeleteReportsOtherFailuresWithoutTheJITConfig(t *testing.T) {
	api := newFakeAPI()
	api.sandbox.deleteResults = []error{errors.New("denied " + testJITConfig)}
	inst, _ := startedInstance(t, api, Options{})

	err := inst.Delete(context.Background())

	if err == nil || !strings.Contains(err.Error(), "denied [REDACTED]") || strings.Contains(err.Error(), testJITConfig) {
		t.Errorf("err = %v", err)
	}
}

func TestJobStartedRetriesTransientErrorsWithADoublingBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		api.sandbox.renewResults = []error{errNetwork, &sandbox.Error{StatusCode: 503, Code: sandbox.ErrorCodeUnavailable}}
		inst, _ := startedInstance(t, api, Options{})
		begin := time.Now()

		if err := inst.JobStarted(context.Background()); err != nil {
			t.Fatalf("JobStarted: %v", err)
		}

		if len(api.sandbox.renewals) != 3 {
			t.Errorf("renewals = %d, want 3", len(api.sandbox.renewals))
		}
		if elapsed := time.Since(begin); elapsed != 3*time.Second {
			t.Errorf("elapsed = %v, want 1s + 2s of backoff", elapsed)
		}
	})
}

func TestJobStartedCapsTheBackoffAtThirtySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		for range 8 {
			api.sandbox.renewResults = append(api.sandbox.renewResults, errNetwork)
		}
		inst, _ := startedInstance(t, api, Options{})
		begin := time.Now()

		if err := inst.JobStarted(context.Background()); err != nil {
			t.Fatalf("JobStarted: %v", err)
		}

		if elapsed, want := time.Since(begin), (1+2+4+8+16+30+30+30)*time.Second; elapsed != want {
			t.Errorf("elapsed = %v, want %v", elapsed, want)
		}
	})
}

func TestJobStartedStopsAtOnceWhenTheSandboxIsGoneOrTheErrorIsPermanent(t *testing.T) {
	for name, failure := range map[string]error{"gone": errGone, "permanent": errDenied} {
		t.Run(name, func(t *testing.T) {
			api := newFakeAPI()
			api.sandbox.renewResults = []error{failure}
			inst, _ := startedInstance(t, api, Options{})

			if err := inst.JobStarted(context.Background()); err == nil {
				t.Error("JobStarted succeeded")
			}
			if len(api.sandbox.renewals) != 1 {
				t.Errorf("renewals = %d, want 1", len(api.sandbox.renewals))
			}
		})
	}
}

func TestJobStartedStopsWhenTheContextIsCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		for range 100 {
			api.sandbox.renewResults = append(api.sandbox.renewResults, errNetwork)
		}
		inst, _ := startedInstance(t, api, Options{})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		err := inst.JobStarted(ctx)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the context deadline", err)
		}
		if len(api.sandbox.renewals) < 2 {
			t.Errorf("renewals = %d, want retries before the deadline", len(api.sandbox.renewals))
		}
	})
}

func startedInstanceWithJobTimeout(t *testing.T, api *fakeAPI, jobTimeout time.Duration) (*instance, *syncBuffer) {
	t.Helper()
	logger, logs := newLogger()
	req := testRequest()
	req.Pool.JobTimeout = jobTimeout
	started := mustStart(t, api, Options{WaitInterval: testInterval, Logger: logger}, req)
	started.jitter = func(d time.Duration) time.Duration { return d }
	return started, logs
}

func requireTimeLimitError(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "exceeded its time limit of 25s") || !strings.Contains(err.Error(), "sandbox sb-1") {
		t.Fatalf("err = %v, want the time limit error naming the sandbox", err)
	}
}

func TestWaitEndsExactlyAtTheTimeLimitOfARunnerThatNeverExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		inst, logs := startedInstanceWithJobTimeout(t, api, 25*time.Second)
		begin := time.Now()

		err := inst.Wait(context.Background())

		requireTimeLimitError(t, err)
		if elapsed := time.Since(begin); elapsed != 25*time.Second {
			t.Errorf("Wait returned after %v, want 25s", elapsed)
		}
		if polls := len(api.sandbox.process.pollTimes()); polls != 2 {
			t.Errorf("polls = %d, want 2 (at 10s and 20s)", polls)
		}
		if got := strings.Count(logs.String(), "runner exceeded its time limit"); got != 1 {
			t.Errorf("time limit warnings = %d, want 1: %s", got, logs.String())
		}
	})
}

func TestJobStartedMovesTheDeadlineToTheJobStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		inst, _ := startedInstanceWithJobTimeout(t, api, 25*time.Second)
		begin := time.Now()
		go func() {
			time.Sleep(15 * time.Second)
			_ = inst.JobStarted(context.Background())
		}()

		err := inst.Wait(context.Background())

		requireTimeLimitError(t, err)
		if elapsed := time.Since(begin); elapsed != 40*time.Second {
			t.Errorf("Wait returned after %v, want 40s (job start at 15s plus the limit)", elapsed)
		}
	})
}

func TestTheDeadlineMovesEvenWhenRestartingTheSandboxTimeLimitFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		api.sandbox.renewResults = []error{errDenied}
		inst, _ := startedInstanceWithJobTimeout(t, api, 25*time.Second)
		begin := time.Now()
		renewed := make(chan error, 1)
		go func() {
			time.Sleep(15 * time.Second)
			renewed <- inst.JobStarted(context.Background())
		}()

		err := inst.Wait(context.Background())

		if renewErr := <-renewed; renewErr == nil {
			t.Fatal("JobStarted succeeded, the test needs it to fail")
		}
		requireTimeLimitError(t, err)
		if elapsed := time.Since(begin); elapsed != 40*time.Second {
			t.Errorf("Wait returned after %v, want 40s", elapsed)
		}
	})
}

func TestTheDeadlineFiresWhileEveryPollFailsTransiently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		for range 20 {
			api.sandbox.process.script = append(api.sandbox.process.script, failing(errNetwork))
		}
		inst, _ := startedInstanceWithJobTimeout(t, api, 25*time.Second)
		begin := time.Now()

		err := inst.Wait(context.Background())

		requireTimeLimitError(t, err)
		if elapsed := time.Since(begin); elapsed != 25*time.Second {
			t.Errorf("Wait returned after %v, want 25s", elapsed)
		}
	})
}

func TestTheDeadlineFiresWhileEveryPollFailsPermanently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		for range 20 {
			api.sandbox.process.script = append(api.sandbox.process.script, failing(errDenied), running())
		}
		inst, _ := startedInstanceWithJobTimeout(t, api, 25*time.Second)

		requireTimeLimitError(t, inst.Wait(context.Background()))
	})
}

func TestWaitEnforcesNoDeadlineWithoutAJobTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newFakeAPI()
		for range 1000 {
			api.sandbox.process.script = append(api.sandbox.process.script, running())
		}
		api.sandbox.process.script = append(api.sandbox.process.script, exitedWith(0))
		inst, _ := startedInstanceWithJobTimeout(t, api, 0)
		begin := time.Now()

		if err := inst.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if err := inst.JobStarted(context.Background()); err != nil {
			t.Fatalf("JobStarted: %v", err)
		}

		if elapsed := time.Since(begin); elapsed != 1001*testInterval {
			t.Errorf("Wait returned after %v, want %v", elapsed, 1001*testInterval)
		}
	})
}
