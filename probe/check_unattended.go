package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"
)

const (
	unattendedTag   = "probe-unattended"
	checkAfter      = 11 * time.Minute
	defaultProcSecs = 780
)

type unattendedBox struct {
	Suffix    string `json:"suffix"`
	Name      string `json:"name"`
	ID        string `json:"id"`
	ProcessID string `json:"process_id,omitempty"`
}

type unattendedState struct {
	StartedMs   int64           `json:"started_ms"`
	ProcSeconds int             `json:"proc_seconds"`
	Canary      string          `json:"canary"`
	Boxes       []unattendedBox `json:"boxes"`
}

func statePath() string { return filepath.Join(outDir(), "unattended-state.json") }

func procScript(seconds int) string {
	return fmt.Sprintf(`end=$(( $(date +%%s) + %d )); echo "start $(date +%%s%%3N) user=$(id -un) canary_len=${#PROBE_CANARY}"; i=0
while [ "$(date +%%s)" -lt "$end" ]; do i=$((i+1)); echo "tick $i $(date +%%s%%3N)"; sleep 1; done
echo "exit-at $(date +%%s%%3N)"; exit 7`, seconds)
}

func checkUnattendedStart(ctx context.Context, rep *Report) error {
	rec := newRecorder()
	c, err := newClient(rec)
	if err != nil {
		return err
	}
	seconds := defaultProcSecs
	if v, err := strconv.Atoi(os.Getenv("PROBE_PROC_SECONDS")); err == nil && v > 0 {
		seconds = v
	}
	raw := make([]byte, 6)
	_, _ = rand.Read(raw)
	state := unattendedState{StartedMs: nowMs(), ProcSeconds: seconds, Canary: "probe-canary-" + hex.EncodeToString(raw)}

	variants := []struct {
		suffix string
		extra  []sandbox.SpecOption
		proc   bool
	}{
		{"unatt-idle", nil, false},
		{"unatt-proc", nil, true},
		{"unatt-proclr", []sandbox.SpecOption{sandbox.WithSpecKit("oci://docker.io/sbx/shell:latest"), sandbox.WithSpecKit(kitRef("longrun"))}, true},
	}
	boxes := map[string]any{}
	for _, v := range variants {
		entry := map[string]any{}
		box, timing, err := createBox(ctx, c, v.suffix, probeSpecOptions(sandbox.SizeMicro, maxTimeout, v.extra...))
		entry["create"] = timing
		if err != nil {
			entry["error"] = describeErr(err)
			boxes[v.suffix] = entry
			continue
		}
		entry["info"] = boxInfo(box)
		ub := unattendedBox{Suffix: v.suffix, Name: box.DisplayName(), ID: box.ID()}
		if v.proc {
			cmd := box.Command("bash", "-c", procScript(seconds))
			cmd.Env = []string{"PROBE_CANARY=" + state.Canary}
			rec.AddCanary(state.Canary)
			p, err := cmd.Start(ctx, sandbox.WithProcessTag(unattendedTag), sandbox.WithProcessLabel("probe-label"))
			if err != nil {
				entry["start_error"] = describeErr(err)
			} else {
				ub.ProcessID = p.ID()
				pi := p.Info()
				entry["process_at_start"] = map[string]any{"id": pi.ID, "pid": pi.PID, "status": pi.Status, "tag": pi.Tag, "label": pi.Label, "receipt_kind": pi.ReceiptKind}
			}
		}
		state.Boxes = append(state.Boxes, ub)
		boxes[v.suffix] = entry
	}
	rep.Set("boxes", boxes)
	rep.Set("wire", rec.Snapshot())
	rep.Set("state", state)
	raw, err = json.Marshal(state)
	if err != nil {
		return err
	}
	return os.WriteFile(statePath(), raw, 0o644)
}

func loadState() (unattendedState, error) {
	var state unattendedState
	raw, err := os.ReadFile(statePath())
	if err != nil {
		return state, err
	}
	return state, json.Unmarshal(raw, &state)
}

func lastLines(data []byte, n int) []string {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func parseMarker(data []byte, marker string) int64 {
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, marker+" "); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				v, _ := strconv.ParseInt(fields[len(fields)-1], 10, 64)
				return v
			}
		}
	}
	return 0
}

const environScan = `for p in /proc/[0-9]*; do if tr '\0' '\n' < "$p/environ" 2>/dev/null | grep -q '^PROBE_CANARY='; then echo "environ-hit $p $(tr '\0' ' ' < "$p/cmdline" | cut -c1-60)"; fi; done
echo "ps-eww-hits: $(ps eww -eo pid,user,args 2>/dev/null | grep -c '[P]ROBE_CANARY')"
echo "sandbox-env-canary: $(env | grep -c '[P]ROBE_CANARY')"
echo "procs:"; ps -eo pid,user,etimes,args --sort=pid | cut -c1-110 | head -30`

func checkUnattendedCheck(ctx context.Context, rep *Report) error {
	state, err := loadState()
	if err != nil {
		return err
	}
	rec := newRecorder()
	rec.AddCanary(state.Canary)
	c, err := newClient(rec, sandbox.WithClientPollInterval(250*time.Millisecond))
	if err != nil {
		return err
	}
	checkAt := time.UnixMilli(state.StartedMs).Add(checkAfter)
	rep.Set("waited_until", checkAt.UTC().Format(time.RFC3339))
	select {
	case <-time.After(time.Until(checkAt)):
	case <-ctx.Done():
		return ctx.Err()
	}
	rep.Set("check_started_after_s", (nowMs()-state.StartedMs)/1000)

	results := map[string]any{}
	var procBoxes []unattendedBox
	for _, ub := range state.Boxes {
		entry := map[string]any{}
		byID, err := c.Sandboxes.Get(ctx, ub.ID)
		if err != nil {
			entry["get_error"] = describeErr(err)
			results[ub.Suffix] = entry
			continue
		}
		entry["status_by_id"] = byID.Status()
		entry["info"] = boxInfo(byID)
		byName, err := c.Sandboxes.GetByDisplayName(ctx, ub.Name)
		if err != nil {
			entry["get_by_name_error"] = describeErr(err)
		} else {
			entry["get_by_name_same_id"] = byName.ID() == ub.ID
		}
		entry["exec_true"] = sh(ctx, byID, "", "true")
		if ub.ProcessID == "" {
			results[ub.Suffix] = entry
			continue
		}
		procBoxes = append(procBoxes, ub)

		var byTag []map[string]any
		for p, err := range byID.Processes(ctx, sandbox.ListProcessesOptions{Tag: unattendedTag}) {
			if err != nil {
				entry["list_by_tag_error"] = describeErr(err)
				break
			}
			i := p.Info()
			byTag = append(byTag, map[string]any{"id": i.ID, "pid": i.PID, "status": i.Status, "tag": i.Tag, "label": i.Label, "last_seq": i.LastStreamSequence, "created_at": i.CreatedAt, "same_as_started": i.ID == ub.ProcessID})
		}
		entry["list_by_tag"] = byTag

		p, err := byID.Process(ctx, ub.ProcessID)
		if err != nil {
			entry["process_get_error"] = describeErr(err)
			results[ub.Suffix] = entry
			continue
		}
		i := p.Info()
		entry["process_by_id"] = map[string]any{"status": i.Status, "exit_code": i.ExitCode, "pid": i.PID, "last_seq": i.LastStreamSequence, "receipt_kind": i.ReceiptKind}

		out, err := p.ReadOutput(ctx, 0)
		entry["read_output_from_0"] = map[string]any{"error": describeErr(err), "bytes": len(out.Combined()), "position": out.Position, "exited": out.Exited, "head": strings.Split(strings.TrimSpace(string(out.Combined())), "\n")[:min(2, len(strings.Split(strings.TrimSpace(string(out.Combined())), "\n")))], "tail": lastLines(out.Combined(), 2)}
		from := uint64(0)
		if out.Position > 5 {
			from = out.Position - 5
		}
		followCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		reader := p.FollowOutput(followCtx, from, sandbox.OutputStreamStdout)
		followed := []string{}
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			followed = append(followed, scanner.Text())
		}
		_ = reader.Close()
		cancel()
		entry["follow_output_from"] = map[string]any{"from_seq": from, "lines": followed}

		l1 := nowMs()
		skewProbe := sh(ctx, byID, "", "date +%s%3N")
		l2 := nowMs()
		if sbxMs, perr := strconv.ParseInt(strings.TrimSpace(skewProbe.Out), 10, 64); perr == nil {
			entry["clock_skew_ms"] = sbxMs - (l1+l2)/2
			entry["clock_skew_bound_ms"] = (l2 - l1) / 2
		}
		entry["env_scan_same_user"] = sh(ctx, byID, "", environScan)
		entry["env_scan_root"] = sh(ctx, byID, "0", environScan)
		results[ub.Suffix] = entry
	}
	rep.Set("at_check", results)
	rep.Set("wire_before_wait", rec.Snapshot())

	waits := map[string]any{}
	for _, ub := range procBoxes {
		entry := map[string]any{}
		box, err := c.Sandboxes.Get(ctx, ub.ID)
		if err != nil {
			entry["error"] = describeErr(err)
			waits[ub.Suffix] = entry
			continue
		}
		p, err := box.Process(ctx, ub.ProcessID)
		if err != nil {
			entry["error"] = describeErr(err)
			waits[ub.Suffix] = entry
			continue
		}
		exit, err := p.Wait(ctx)
		returnedMs := nowMs()
		entry["wait_error"] = describeErr(err)
		entry["exit"] = exit
		out, _ := p.ReadOutput(ctx, 0)
		entry["exit_line_tail"] = lastLines(out.Combined(), 2)
		exitAtSandbox := parseMarker(out.Combined(), "exit-at")
		entry["wait_returned_minus_exit_at_ms_uncorrected"] = returnedMs - exitAtSandbox
		if skew, ok := results[ub.Suffix].(map[string]any)["clock_skew_ms"].(int64); ok {
			entry["wait_latency_ms_skew_corrected"] = returnedMs - (exitAtSandbox - skew)
		}
		second := time.Now()
		_, err = p.Wait(ctx)
		entry["second_wait_ms"] = time.Since(second).Milliseconds()
		entry["second_wait_error"] = describeErr(err)
		info := box.Info()
		entry["status_after_exit"] = info.Status
		waits[ub.Suffix] = entry
	}
	rep.Set("waits", waits)

	select {
	case <-time.After(90 * time.Second):
	case <-ctx.Done():
	}
	finals := map[string]any{}
	for _, ub := range state.Boxes {
		box, err := c.Sandboxes.Get(ctx, ub.ID)
		if err != nil {
			finals[ub.Suffix] = describeErr(err)
			continue
		}
		finals[ub.Suffix] = map[string]any{"status": box.Status(), "exec_true": sh(ctx, box, "", "uptime; true")}
	}
	rep.Set("final_90s_after_exit", finals)
	rep.Set("wire", rec.Snapshot())
	_ = io.Discard
	return nil
}
