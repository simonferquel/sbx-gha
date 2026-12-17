package main

import (
	"context"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"
)

const factsScript = `set -u
echo "## id"; id
echo "## nproc"; nproc
echo "## uname"; uname -srm
echo "## free -m"; free -m
echo "## df"; df -h / /home/agent /tmp 2>&1
echo "## cgroup"; cat /sys/fs/cgroup/cpu.max /sys/fs/cgroup/memory.max 2>&1
echo "## os-release"; grep -E '^(PRETTY_NAME|VERSION_ID)=' /etc/os-release
echo "## env names"; env | cut -d= -f1 | sort | tr '\n' ' '; echo
echo "## whoami/home"; whoami; echo "$HOME"
echo "## tools"; for t in bash curl git sudo docker node python3 dockerd; do printf '%s=' "$t"; command -v "$t" || echo none; done
`

func checkLifecycle(ctx context.Context, rep *Report) error {
	rec := newRecorder()
	c, err := newClient(rec)
	if err != nil {
		return err
	}

	samples := []map[string]any{}
	for i := 1; i <= 3; i++ {
		sample := map[string]any{"n": i}
		box, timing, err := createBox(ctx, c, "life-micro", probeSpecOptions(sandbox.SizeMicro, 10*time.Minute))
		sample["create"] = timing
		if err != nil {
			sample["error"] = describeErr(err)
			samples = append(samples, sample)
			continue
		}
		first := sh(ctx, box, "", "true")
		sample["first_exec_ms"] = first.Ms
		sample["info_after_create"] = boxInfo(box)
		if i == 1 {
			rep.Set("micro_facts", sh(ctx, box, "", factsScript))
			refreshErr := box.Refresh(ctx)
			rep.Set("micro_refresh_error", describeErr(refreshErr))
			rep.Set("micro_info_after_refresh", boxInfo(box))
		}
		deleteMs, err := deleteTimed(ctx, box)
		sample["delete_ms"] = deleteMs
		sample["delete_error"] = describeErr(err)
		samples = append(samples, sample)
		rep.Logf("micro sample %d: %v", i, sample["create"])
	}
	rep.Set("micro_samples", samples)

	sizes := map[string]any{}
	for _, size := range []sandbox.Size{sandbox.SizeSmall, sandbox.SizeMedium, sandbox.SizeLarge} {
		entry := map[string]any{"nominal_cpus": size.CPUs(), "nominal_memory_mib": size.MemoryMiB()}
		box, timing, err := createBox(ctx, c, "life-"+size.String(), probeSpecOptions(size, 10*time.Minute))
		entry["create"] = timing
		if err != nil {
			entry["refused"] = describeErr(err)
			sizes[size.String()] = entry
			continue
		}
		entry["facts"] = sh(ctx, box, "", factsScript)
		deleteMs, err := deleteTimed(ctx, box)
		entry["delete_ms"] = deleteMs
		entry["delete_error"] = describeErr(err)
		sizes[size.String()] = entry
		rep.Logf("size %s: %v", size, entry["create"])
	}
	rep.Set("sizes", sizes)
	rep.Set("wire", rec.Snapshot())
	return nil
}
