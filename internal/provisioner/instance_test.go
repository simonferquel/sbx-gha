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
		if !strings.Contains(logs.String(), "connection reset by peer") {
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

func TestJobStartedReportsAFailureWithoutTheJITConfig(t *testing.T) {
	api := newFakeAPI()
	api.sandbox.renewErr = errors.New("refused " + testJITConfig)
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
