package main

import (
	"context"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"
)

func describeComposition(comp sandbox.KitComposition) map[string]any {
	kits := []map[string]any{}
	for _, k := range comp.Kits {
		kits = append(kits, map[string]any{"ref": k.Ref, "digest": k.Digest, "kind": k.Kind, "name": k.Name, "version": k.Version})
	}
	caps := []map[string]any{}
	for _, c := range comp.Capabilities {
		caps = append(caps, map[string]any{"type": c.Type, "declared_by": c.DeclaredBy, "optional": c.Optional, "support": c.Support, "instance": c.Instance, "binding": c.Binding})
	}
	warnings := []map[string]any{}
	for _, w := range comp.Warnings {
		warnings = append(warnings, map[string]any{"code": w.Code, "kit_ref": w.KitRef, "message": w.Message})
	}
	return map[string]any{"kits": kits, "capabilities": caps, "warnings": warnings, "commands": comp.Commands}
}

func resolve(ctx context.Context, c *sandbox.Client, label string, rep *Report, opts ...sandbox.SpecOption) {
	comp, err := c.Kits.Resolve(ctx, sandbox.NewSpec(opts...))
	if err != nil {
		rep.Set("resolve."+label, map[string]any{"error": describeErr(err)})
		return
	}
	rep.Set("resolve."+label, describeComposition(comp))
}

func checkBasics(ctx context.Context, rep *Report) error {
	rec := newRecorder()
	c, err := newClient(rec)
	if err != nil {
		return err
	}
	start := time.Now()
	features, err := c.Features.Get(ctx)
	rep.Set("features_ms", time.Since(start).Milliseconds())
	if err != nil {
		rep.Set("features_error", describeErr(err))
	} else {
		actions := map[string]any{}
		for key, a := range features.Actions {
			actions[key] = map[string]any{
				"served": a.Served, "authority": a.Authority, "inputs": a.Inputs, "pagination": a.Pagination,
				"secret_types": a.SecretTypes, "oauth_service_types": a.OAuthServiceTypes, "limits": a.Limits,
				"revisions": a.Revisions, "replay": a.Replay, "streaming": a.Streaming, "resume": a.Resume,
				"filtering": a.Filtering, "ordering": a.Ordering,
			}
		}
		rep.Set("features", actions)
		rep.Set("features_etag", features.ETag)
	}

	resolve(ctx, c, "default_empty_spec", rep)
	comp, err := c.Kits.Resolve(ctx, sandbox.NewSpec())
	if err == nil {
		for _, k := range comp.Kits {
			if k.Kind == sandbox.KitKindWorkload {
				resolve(ctx, c, "default_workload_explicit_ref", rep, sandbox.WithSpecKit(k.Ref))
			}
		}
	}
	resolve(ctx, c, "longrun_mixin_on_default", rep, sandbox.WithSpecKit(kitRef("longrun")))

	for _, listing := range []struct{ key string }{{"sandboxes"}, {"secrets"}, {"volumes"}} {
		_ = listing
	}
	count := 0
	for _, err := range c.Sandboxes.List(ctx, sandbox.ListSandboxesOptions{}) {
		if err != nil {
			rep.Set("account_sandbox_list_error", describeErr(err))
			break
		}
		count++
	}
	rep.Set("account_sandbox_count_visible", count)
	rep.Set("wire", rec.Snapshot())
	return nil
}
