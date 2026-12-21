package provisioner

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"
)

const (
	tailLines = 20
	tailBytes = 4 << 10

	maxPermanentErrors = 5
	logEveryNthFailure = 10
	renewBackoffStart  = time.Second
	renewBackoffMax    = 30 * time.Second
)

type instance struct {
	sandbox    sandboxHandle
	process    processHandle
	jobTimeout time.Duration
	interval   time.Duration
	jitter     func(time.Duration) time.Duration
	redact     redactor
	logger     *slog.Logger
	// withoutSandboxDeadline means the sandbox has no time limit of its own to renew.
	withoutSandboxDeadline bool

	mu       sync.Mutex
	deadline time.Time
}

func newInstance(sandbox sandboxHandle, process processHandle, jobTimeout time.Duration, from time.Time) *instance {
	i := &instance{sandbox: sandbox, process: process, jobTimeout: jobTimeout}
	i.restartDeadline(from)
	return i
}

// restartDeadline starts the time limit of the runner over from the given moment. No limit is
// enforced when the job timeout is not positive.
func (i *instance) restartDeadline(from time.Time) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.jobTimeout > 0 {
		i.deadline = from.Add(i.jobTimeout)
	}
}

func (i *instance) timeUntilDeadline() (time.Duration, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.deadline.IsZero() {
		return 0, false
	}
	return time.Until(i.deadline), true
}

// jitterWithin spreads durations uniformly by up to the given fraction either way, so that runners
// started together do not poll together.
func jitterWithin(fraction float64) func(time.Duration) time.Duration {
	return func(d time.Duration) time.Duration {
		return time.Duration(float64(d) * (1 + fraction*(2*rand.Float64()-1)))
	}
}

// Wait implements scaler.Instance. It checks the process every interval. Transient errors are retried
// without limit; an error that is not expected to pass ends the wait after maxPermanentErrors in a row,
// because the state of the runner can then not be known. The wait also ends, with an error, when the
// runner outlives its time limit: the service was observed to postpone the expiry of a sandbox whose
// process is polled, so the limit is enforced here.
func (i *instance) Wait(ctx context.Context) error {
	var failures, permanent int
	for {
		pause := i.jitter(i.interval)
		if remaining, limited := i.timeUntilDeadline(); limited {
			pause = min(pause, max(remaining, 0))
		}
		if err := sleep(ctx, pause); err != nil {
			return err
		}
		if remaining, limited := i.timeUntilDeadline(); limited && remaining <= 0 {
			i.logger.Warn("runner exceeded its time limit", "time_limit", i.jobTimeout)
			return fmt.Errorf("runner in sandbox %s exceeded its time limit of %s", i.sandboxID(), i.jobTimeout)
		}
		state, err := i.process.Poll(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			failures, permanent = 0, 0
			if state.Exited {
				i.reportExit(ctx, state.ExitCode)
				return nil
			}
			continue
		}
		failures++
		switch classify(err) {
		case goneError:
			return fmt.Errorf("sandbox %s is gone: %s", i.sandboxID(), i.redact.describe(err))
		case permanentError:
			permanent++
			if permanent >= maxPermanentErrors {
				return fmt.Errorf("the state of the runner in sandbox %s cannot be known: %d checks in a row failed, the last with: %s",
					i.sandboxID(), permanent, i.redact.describe(err))
			}
		default:
			permanent = 0
		}
		if failures%logEveryNthFailure == 1 {
			i.logger.Warn("checking the runner process failed, retrying", "consecutive_failures", failures, "error", i.redact.describe(err))
		}
	}
}

func (i *instance) sandboxID() string { return i.sandbox.ID() }

func (i *instance) reportExit(ctx context.Context, code *int) {
	var tail string
	if code == nil || *code != 0 {
		output, err := i.process.Output(ctx)
		if err != nil {
			i.logger.Warn("reading the output of the runner process failed", "error", i.redact.describe(err))
		}
		if code == nil {
			code = output.ExitCode
		}
		tail = i.redact.text(lastLines(output.Tail))
	}
	switch {
	case code == nil:
		i.logger.Warn("runner process exited with an unknown exit code", "output_tail", tail)
	case *code != 0:
		i.logger.Warn("runner process failed", "exit_code", *code, "output_tail", tail)
	default:
		i.logger.Info("runner process exited", "exit_code", 0)
	}
}

// JobStarted implements scaler.Instance by restarting the time limit of the runner, which counts
// from the creation of its sandbox otherwise, locally and in the service. A request lost to a transient error would let the sandbox be deleted in
// the middle of the job, so those are retried until the context ends. A deployment without a sandbox
// deadline has nothing to renew.
func (i *instance) JobStarted(ctx context.Context) error {
	i.restartDeadline(time.Now())
	if i.withoutSandboxDeadline {
		return nil
	}
	backoff := renewBackoffStart
	for {
		err := i.sandbox.RenewTimeout(ctx, i.jobTimeout)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if classify(err) != transientError {
			return fmt.Errorf("restart the time limit of sandbox %s: %s", i.sandboxID(), i.redact.describe(err))
		}
		i.logger.Warn("restarting the time limit failed, retrying", "retry_in", backoff, "error", i.redact.describe(err))
		if err := sleep(ctx, backoff); err != nil {
			return err
		}
		backoff = min(2*backoff, renewBackoffMax)
	}
}

// Delete implements scaler.Instance. A sandbox that no longer exists is deleted.
func (i *instance) Delete(ctx context.Context) error {
	if err := i.sandbox.Delete(ctx); err != nil && !isMissing(err) {
		return fmt.Errorf("delete sandbox %s: %s", i.sandboxID(), i.redact.describe(err))
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func lastLines(output []byte) string {
	output = bytes.TrimRight(output, "\n")
	if len(output) > tailBytes {
		output = output[len(output)-tailBytes:]
	}
	lines := bytes.Split(output, []byte("\n"))
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	return string(bytes.Join(lines, []byte("\n")))
}
