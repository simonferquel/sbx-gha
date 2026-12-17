package provisioner

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"
)

const (
	tailLines = 20
	tailBytes = 4 << 10
)

type instance struct {
	sandbox    sandboxHandle
	process    processHandle
	jobTimeout time.Duration
	interval   time.Duration
	jitter     func(time.Duration) time.Duration
	redact     redactor
	logger     *slog.Logger
}

// jitterWithin spreads durations uniformly by up to the given fraction either way, so that runners
// started together do not poll together.
func jitterWithin(fraction float64) func(time.Duration) time.Duration {
	return func(d time.Duration) time.Duration {
		return time.Duration(float64(d) * (1 + fraction*(2*rand.Float64()-1)))
	}
}

// Wait implements scaler.Instance. It checks the process every interval and retries any error that
// does not mean that the sandbox or the process is gone.
func (i *instance) Wait(ctx context.Context) error {
	for {
		if err := sleep(ctx, i.jitter(i.interval)); err != nil {
			return err
		}
		state, err := i.process.Poll(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil && isGone(err):
			return fmt.Errorf("sandbox %s is gone: %s", i.sandboxID(), i.redact.describe(err))
		case err != nil:
			i.logger.Warn("checking the runner process failed, retrying", "error", i.redact.describe(err))
		case state.Exited:
			i.reportExit(ctx, state.ExitCode)
			return nil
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

// JobStarted implements scaler.Instance by restarting the time limit of the sandbox, which counts
// from its creation otherwise.
func (i *instance) JobStarted(ctx context.Context) error {
	if err := i.sandbox.RenewTimeout(ctx, i.jobTimeout); err != nil {
		return fmt.Errorf("restart the time limit of sandbox %s: %s", i.sandboxID(), i.redact.describe(err))
	}
	return nil
}

// Delete implements scaler.Instance. A sandbox that no longer exists is deleted.
func (i *instance) Delete(ctx context.Context) error {
	if err := i.sandbox.Delete(ctx); err != nil && !isGone(err) {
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
