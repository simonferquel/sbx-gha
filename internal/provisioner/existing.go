package provisioner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

// Existing finds the runner environments of a pool left by an earlier controller. A sandbox is reported
// only when its name is the one of a runner of the pool and, once refreshed, it carries both labels
// of this provisioner with the pool name and its own display name: the account holds sandboxes that have
// nothing to do with sbx-gha, and the name only narrows the candidates.
//
// A failure on one candidate does not hide the others: the runners found are returned together with
// the joined errors, and a candidate whose state is unknown is left out.
func (p *Provisioner) Existing(ctx context.Context, pool config.Pool) ([]scaler.ExistingRunner, error) {
	listed, err := p.api.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sandboxes: %w", err)
	}
	namePattern := regexp.MustCompile("^" + regexp.QuoteMeta(pool.Name) + "-[0-9a-f]{8}$")
	var found []scaler.ExistingRunner
	var errs []error
	for _, candidate := range listed {
		if !namePattern.MatchString(candidate.DisplayName()) {
			continue
		}
		runner, ok, err := p.existingRunner(ctx, pool, candidate)
		if err != nil {
			errs = append(errs, fmt.Errorf("sandbox %s (%s): %w", candidate.ID(), candidate.DisplayName(), err))
			continue
		}
		if ok {
			found = append(found, runner)
		}
	}
	return found, errors.Join(errs...)
}

func (p *Provisioner) existingRunner(ctx context.Context, pool config.Pool, candidate listedSandbox) (scaler.ExistingRunner, bool, error) {
	if err := candidate.Refresh(ctx); err != nil {
		if isMissing(err) {
			return scaler.ExistingRunner{}, false, nil
		}
		return scaler.ExistingRunner{}, false, fmt.Errorf("refresh: %w", err)
	}
	name := candidate.DisplayName()
	labels := candidate.Labels()
	if labels[poolLabel] != pool.Name || labels[runnerLabel] != name {
		return scaler.ExistingRunner{}, false, nil
	}

	process, running, err := candidate.FindProcess(ctx, runnerProcessTag)
	if err != nil && classify(err) != goneError {
		return scaler.ExistingRunner{}, false, fmt.Errorf("find the runner process: %w", err)
	}
	if err != nil {
		process, running = nil, false
	}

	logger := p.logger.With("runner", name, "sandbox", candidate.ID())
	return scaler.ExistingRunner{
		Name:           name,
		EnvironmentID:  candidate.ID(),
		CreatedAt:      candidate.CreatedAt(),
		ProcessRunning: running,
		Instance:       p.adoptedInstance(candidate, process, pool.JobTimeout, logger),
	}, true, nil
}

// adoptedInstance counts the time limit from now: when the job of the runner started is unknown.
func (p *Provisioner) adoptedInstance(sb sandboxHandle, process processHandle, jobTimeout time.Duration, logger *slog.Logger) scaler.Instance {
	if process == nil {
		return &instance{sandbox: sb, logger: logger, redact: redactor("")}
	}
	inst := newInstance(sb, withoutOutput{process}, jobTimeout, time.Now())
	inst.interval = p.opts.WaitInterval
	inst.jitter = jitterWithin(0.2)
	inst.redact = redactor("")
	inst.logger = logger
	return inst
}

// withoutOutput hides the output of a process whose JIT config is unknown, and so cannot be redacted.
type withoutOutput struct{ processHandle }

func (w withoutOutput) Output(ctx context.Context) (processOutput, error) {
	output, err := w.processHandle.Output(ctx)
	return processOutput{ExitCode: output.ExitCode}, err
}
