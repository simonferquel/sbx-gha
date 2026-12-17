package main

import (
	"context"
	"errors"
	"strings"

	sandbox "github.com/docker/sandbox-sdk/go"
)

// checkCleanup deletes every sandbox whose display name starts with probe-; it never touches others.
func checkCleanup(ctx context.Context, rep *Report) error {
	c, err := newClient(newRecorder())
	if err != nil {
		return err
	}
	var targets []*sandbox.Sandbox
	total := 0
	for box, err := range c.Sandboxes.List(ctx, sandbox.ListSandboxesOptions{}) {
		if err != nil {
			return err
		}
		total++
		if strings.HasPrefix(box.DisplayName(), namePrefix) {
			targets = append(targets, box)
		}
	}
	deleted, failed := 0, []string{}
	for _, box := range targets {
		if err := box.Delete(ctx); err != nil {
			failed = append(failed, box.DisplayName()+": "+describeErr(err))
			continue
		}
		deleted++
	}
	rep.Set("account_sandboxes_total", total)
	rep.Set("probe_found", len(targets))
	rep.Set("probe_deleted", deleted)
	rep.Set("probe_failed", failed)
	rep.Logf("found=%d deleted=%d failed=%d (account total %d)", len(targets), deleted, len(failed), total)
	if len(failed) > 0 {
		return errors.New("some probe sandboxes could not be deleted")
	}
	return nil
}
