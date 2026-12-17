package main

import (
	"context"
	"strings"

	sandbox "github.com/docker/sandbox-sdk/go"
)

func listNames(ctx context.Context, c *sandbox.Client, opts sandbox.ListSandboxesOptions) map[string]any {
	names := []string{}
	var firstErr error
	for box, err := range c.Sandboxes.List(ctx, opts) {
		if err != nil {
			firstErr = err
			break
		}
		names = append(names, box.DisplayName())
	}
	return map[string]any{"names": names, "error": describeErr(firstErr)}
}

// checkListing uses the sandboxes left alive by unattended-start (suffixes unatt-idle, unatt-proc, unatt-proclr).
func checkListing(ctx context.Context, rep *Report) error {
	state, err := loadState()
	if err != nil {
		return err
	}
	rec := newRecorder()
	c, err := newClient(rec)
	if err != nil {
		return err
	}
	base := probeName("unatt")
	rep.Set("filter_exact_full_name", listNames(ctx, c, sandbox.ListSandboxesOptions{DisplayName: base + "-proc"}))
	rep.Set("filter_prefix_of_all_three", listNames(ctx, c, sandbox.ListSandboxesOptions{DisplayName: base}))
	rep.Set("filter_prefix_probe_dash", listNames(ctx, c, sandbox.ListSandboxesOptions{DisplayName: namePrefix}))
	rep.Set("filter_wildcard_star", listNames(ctx, c, sandbox.ListSandboxesOptions{DisplayName: base + "*"}))
	rep.Set("filter_uppercase_exact", listNames(ctx, c, sandbox.ListSandboxesOptions{DisplayName: toUpper(base + "-proc")}))
	rep.Set("filter_status_running", listNames(ctx, c, sandbox.ListSandboxesOptions{Status: sandbox.SandboxStatusRunning}))
	rep.Set("unfiltered", listNames(ctx, c, sandbox.ListSandboxesOptions{}))

	var kitName string
	if len(state.Boxes) > 0 {
		if box, err := c.Sandboxes.Get(ctx, state.Boxes[len(state.Boxes)-1].ID); err == nil {
			for _, k := range box.Info().Kits {
				rep.Set("kit_seen_on_last_box_"+string(k.Kind), map[string]any{"name": k.Name, "ref": k.Ref})
				if k.Kind == sandbox.KitKindMixin {
					rep.Set("mixin_kit_name", k.Name)
					kitName = k.Name
				}
			}
		}
	}
	rep.Set("filter_kit_name_mixin", listNames(ctx, c, sandbox.ListSandboxesOptions{KitName: kitName}))
	rep.Set("filter_kit_name_shell", listNames(ctx, c, sandbox.ListSandboxesOptions{KitName: "shell"}))
	rep.Set("filter_kit_name_nonexistent", listNames(ctx, c, sandbox.ListSandboxesOptions{KitName: "no-such-kit"}))
	rep.Set("filter_kit_name_longrun", listNames(ctx, c, sandbox.ListSandboxesOptions{KitName: "longrun"}))

	partials := []map[string]any{}
	for box, err := range c.Sandboxes.List(ctx, sandbox.ListSandboxesOptions{DisplayName: base + "-proc"}) {
		if err != nil {
			rep.Set("partial_error", describeErr(err))
			break
		}
		entry := map[string]any{"name": box.DisplayName()}
		before := box.Info()
		entry["before_refresh"] = map[string]any{"partial": before.Partial, "labels": before.Labels, "kits": len(before.Kits), "status": before.Status, "environment": before.Environment}
		entry["refresh_error"] = describeErr(box.Refresh(ctx))
		after := box.Info()
		entry["after_refresh"] = map[string]any{"partial": after.Partial, "labels": after.Labels, "kits": len(after.Kits), "status": after.Status}
		partials = append(partials, entry)
	}
	rep.Set("list_handles_labels", partials)
	rep.Set("wire", rec.Snapshot())
	return nil
}

func toUpper(s string) string { return strings.ToUpper(s) }
