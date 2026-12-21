//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	sandbox "github.com/docker/sandbox-sdk/go"
)

// poolSandboxes lists the sandboxes the controller created for the pool of this run. The Docker account has
// many other sandboxes: one belongs to the run only when its display name is the pool name followed by
// a dash and 8 hexadecimal characters, and, once refreshed, it carries the label sbx-gha-pool=<pool>, or on a
// local daemon, which refuses labels, the environment variable SBX_GHA_POOL=<pool>.
type poolSandboxes struct {
	client *sandbox.Client
	pool   string
	name   *regexp.Regexp
	// markedByEnvironment is set for a local daemon.
	markedByEnvironment bool
}

func newPoolSandboxes(client *sandbox.Client, pool string, markedByEnvironment bool) *poolSandboxes {
	return &poolSandboxes{
		client: client, pool: pool, markedByEnvironment: markedByEnvironment,
		name: regexp.MustCompile("^" + regexp.QuoteMeta(pool) + "-[0-9a-f]{8}$"),
	}
}

func (s *poolSandboxes) owns(ctx context.Context, found *sandbox.Sandbox) (bool, error) {
	if !s.name.MatchString(found.DisplayName()) {
		return false, nil
	}
	if err := found.Refresh(ctx); errors.Is(err, sandbox.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if s.markedByEnvironment {
		return found.Info().Environment["SBX_GHA_POOL"] == s.pool, nil
	}
	return found.Info().Labels["sbx-gha-pool"] == s.pool, nil
}

func (s *poolSandboxes) list(ctx context.Context) ([]*sandbox.Sandbox, error) {
	var owned []*sandbox.Sandbox
	for found, err := range s.client.Sandboxes.List(ctx, sandbox.ListSandboxesOptions{}) {
		if err != nil {
			return nil, fmt.Errorf("listing sandboxes: %w", err)
		}
		ok, err := s.owns(ctx, found)
		if err != nil {
			return nil, fmt.Errorf("checking sandbox %s: %w", found.DisplayName(), err)
		}
		if ok {
			owned = append(owned, found)
		}
	}
	return owned, nil
}

func (s *poolSandboxes) names(ctx context.Context) ([]string, error) {
	owned, err := s.list(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(owned))
	for i, found := range owned {
		names[i] = found.DisplayName()
	}
	return names, nil
}

// exists reports whether a sandbox of the pool has that display name.
func (s *poolSandboxes) exists(ctx context.Context, displayName string) (bool, error) {
	if !s.name.MatchString(displayName) {
		return false, fmt.Errorf("%q is not a sandbox name of pool %s", displayName, s.pool)
	}
	found, err := s.client.Sandboxes.GetByDisplayName(ctx, displayName)
	if errors.Is(err, sandbox.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return s.owns(ctx, found)
}

// deleteAll deletes the sandboxes of the pool and returns the names it deleted.
func (s *poolSandboxes) deleteAll(ctx context.Context) ([]string, error) {
	owned, err := s.list(ctx)
	var deleted []string
	var failures []error
	for _, found := range owned {
		if err := found.Delete(ctx); err != nil {
			failures = append(failures, fmt.Errorf("deleting sandbox %s: %w", found.DisplayName(), err))
			continue
		}
		deleted = append(deleted, found.DisplayName())
	}
	return deleted, errors.Join(append(failures, err)...)
}
