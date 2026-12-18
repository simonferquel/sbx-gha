package controller

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/actions/scaleset"

	"github.com/simonferquel/sbx-gha/internal/scaler"
)

const (
	orphanCleanupInterval = 5 * time.Minute
	maxAdoptionAttempts   = 3
	// The pool's own starts in flight are protected by Knows. The age guards against a runner that another
	// controller is creating right now, and against a failed start of this pool that is still being cleaned up.
	// It exceeds the 10 minutes the scaler grants a start.
	orphanMinAge = 15 * time.Minute
)

// adoptExisting takes over the runners an earlier controller left. A runner whose process runs and which is
// registered on GitHub is adopted; anything else is deleted. It is safe to repeat after a failure.
//
// A failed listing is an error however often it repeats. A failure on some runners is an error for the first
// maxAdoptionAttempts-1 attempts only: the last attempt logs the runners it could not handle, which the orphan
// cleanup deals with, and succeeds, so that one runner that cannot be examined never keeps the pool from starting.
func (s *supervisor) adoptExisting(ctx context.Context) error {
	existing, err := s.deps.Finder.Existing(ctx, s.pool, s.scalerPool.Knows)
	if errors.Is(err, scaler.ErrListing) {
		return fmt.Errorf("adopt existing runners: %w", err)
	}
	errs := []error{err}
	for _, runner := range existing {
		registration, err := s.deps.RunnersByName.GetRunnerByName(ctx, runner.Name)
		if err != nil {
			errs = append(errs, fmt.Errorf("look up the registration of runner %s: %w", runner.Name, err))
			continue
		}
		if s.inAnotherScaleSet(runner, registration) {
			continue
		}
		if runner.ProcessRunning && registration != nil {
			if err := s.scalerPool.Adopt(runner.Name, int64(registration.ID), runner.Instance); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		reason := "runner process not running"
		if registration == nil {
			reason = "not registered on GitHub"
		}
		if s.discard(ctx, runner, registration) {
			s.logger.Info("deleted a runner left by an earlier controller", "runner", runner.Name, "sandbox", runner.EnvironmentID, "reason", reason)
		}
	}
	failures := errors.Join(errs...)
	if failures == nil {
		return nil
	}
	s.adoptionFailures++
	if s.adoptionFailures < maxAdoptionAttempts {
		return fmt.Errorf("adopt existing runners: %w", failures)
	}
	s.logger.Warn("some existing runners could not be examined, the orphan cleanup takes care of them", "attempts", s.adoptionFailures, "error", failures)
	return nil
}

// inAnotherScaleSet reports whether the registration found by name belongs to another scale set, which
// the lookup by name cannot rule out. Neither the registration nor the sandbox is touched then.
// A registration that does not report its scale set is taken for one of this pool.
func (s *supervisor) inAnotherScaleSet(runner scaler.ExistingRunner, registration *scaleset.RunnerReference) bool {
	if registration == nil || registration.RunnerScaleSetID == 0 || registration.RunnerScaleSetID == s.scaleSetID {
		return false
	}
	s.logger.Warn("the registration of a runner belongs to another scale set, leaving it and its sandbox alone",
		"runner", runner.Name, "sandbox", runner.EnvironmentID, "foundScaleSetID", registration.RunnerScaleSetID, "expectedScaleSetID", s.scaleSetID)
	return true
}

// firstOrphanPassDelay spreads the first passes of the pools. Tests replace it.
var firstOrphanPassDelay = func() time.Duration { return rand.N(orphanCleanupInterval) }

func (s *supervisor) deleteOrphansPeriodically(ctx context.Context) {
	if !sleep(ctx, firstOrphanPassDelay()) {
		return
	}
	for {
		s.deleteOrphans(ctx)
		if !sleep(ctx, orphanCleanupInterval) {
			return
		}
	}
}

// deleteOrphans deletes the sandboxes of the pool that the pool does not know and that are too old to be one of its starts in flight.
func (s *supervisor) deleteOrphans(ctx context.Context) {
	existing, err := s.deps.Finder.Existing(ctx, s.pool, s.scalerPool.Knows)
	if err != nil && ctx.Err() == nil {
		s.logger.Warn("listing the sandboxes of the pool for the orphan cleanup failed", "error", err)
	}
	for _, runner := range existing {
		age := time.Since(runner.CreatedAt)
		if age <= orphanMinAge {
			continue
		}
		registration, err := s.deps.RunnersByName.GetRunnerByName(ctx, runner.Name)
		if err != nil {
			if ctx.Err() == nil {
				s.logger.Warn("looking up the registration of an orphan failed", "runner", runner.Name, "error", err)
			}
			continue
		}
		if s.inAnotherScaleSet(runner, registration) {
			continue
		}
		if s.discard(ctx, runner, registration) {
			s.metrics.OrphanDeleted()
			s.logger.Info("deleted orphan sandbox", "runner", runner.Name, "sandbox", runner.EnvironmentID, "age", age.Round(time.Second))
		}
	}
}

// discard removes the registration of a runner, then deletes its environment, and reports whether it did.
// The registration goes first: it can no longer be found once the environment is gone, and GitHub refuses
// to remove the registration of a runner that has a job, which keeps that job's environment alive.
func (s *supervisor) discard(ctx context.Context, runner scaler.ExistingRunner, registration *scaleset.RunnerReference) bool {
	if registration != nil {
		err := s.deps.Runners.RemoveRunner(ctx, int64(registration.ID))
		if errors.Is(err, scaleset.JobStillRunningError) {
			s.logger.Info("runner has a job, keeping its sandbox", "runner", runner.Name, "sandbox", runner.EnvironmentID)
			return false
		}
		if err != nil && !errors.Is(err, scaleset.RunnerNotFoundError) {
			s.logWarning(ctx, "removing the runner registration failed", err, "runner", runner.Name)
			return false
		}
	}
	if err := runner.Instance.Delete(ctx); err != nil {
		s.logWarning(ctx, "deleting the runner sandbox failed", err, "runner", runner.Name, "sandbox", runner.EnvironmentID)
		return false
	}
	return true
}

func (s *supervisor) logWarning(ctx context.Context, msg string, err error, attrs ...any) {
	if ctx.Err() == nil {
		s.logger.Warn(msg, append(attrs, "error", err)...)
	}
}
