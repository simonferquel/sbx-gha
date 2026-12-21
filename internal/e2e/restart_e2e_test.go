//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// adoptionFailures are the controller lines that say a runner will not be adopted.
var adoptionFailures = []string{
	"deleted a runner left by an earlier controller",
	"runner has a job, keeping its sandbox",
	"the registration of a runner belongs to another scale set, leaving it and its sandbox alone",
	"some existing runners could not be examined, the orphan cleanup takes care of them",
	"removing the runner registration failed",
	"deleting the runner sandbox failed",
}

func refusesToAdopt(event Event, runner string) bool {
	if !slices.Contains(adoptionFailures, event.Message) {
		return false
	}
	named, hasRunner := event.Attrs["runner"]
	return !hasRunner || named == runner
}

// restartSettings keeps one warm runner and serves the HTTP endpoints on a free loopback port.
func restartSettings(t *testing.T) (settings controllerSettings, address string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("looking for a free port: %v", err)
	}
	address = listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("releasing the port: %v", err)
	}
	return controllerSettings{minRunners: 1, listenAddress: address}, address
}

func awaitPoolStarted(ctx context.Context, ctl *controllerProcess, pool string) (Event, error) {
	started, err := ctl.waitForEvent(ctx, 0, poolStartTimeout,
		func(e Event) bool { return e.Message == "pool started" && e.Attrs["pool"] == pool },
		func(e Event) bool { return e.Message == "pool listener stopped, restarting" })
	if errors.Is(err, errAborted) {
		return started, fmt.Errorf("the pool did not start, the listener stopped: %s", started.Attrs["error"])
	}
	if err != nil {
		return started, fmt.Errorf("the pool did not start: %w", err)
	}
	return started, nil
}

func httpGet(ctx context.Context, url string) (status int, body string, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return 0, "", urlErrorWithoutURL(err)
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	return response.StatusCode, string(content), err
}

// waitReady polls /readyz until it answers 200, the controller exits or the timeout elapses.
func waitReady(ctx context.Context, ctl *controllerProcess, address string, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last string
	for {
		status, body, err := httpGet(waitCtx, "http://"+address+"/readyz")
		switch {
		case err != nil:
			last = err.Error()
		case status == http.StatusOK:
			return nil
		default:
			last = fmt.Sprintf("%d %s", status, strings.TrimSpace(body))
		}
		if !ctl.alive() {
			return fmt.Errorf("the controller exited, last answer of /readyz: %s", last)
		}
		if !pause(waitCtx, time.Second) {
			return fmt.Errorf("/readyz did not answer 200 within %v, last answer: %s", timeout, last)
		}
	}
}

func scrape(ctx context.Context, address string) (Samples, error) {
	status, body, err := httpGet(ctx, "http://"+address+"/metrics")
	if err != nil {
		return nil, fmt.Errorf("GET /metrics: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET /metrics: status %d", status)
	}
	return ParseExposition(body)
}

type series struct {
	name   string
	labels map[string]string
	want   float64
}

func poolSeries(name, pool string, want float64, labelPairs ...string) series {
	labels := map[string]string{"pool": pool}
	for i := 0; i < len(labelPairs); i += 2 {
		labels[labelPairs[i]] = labelPairs[i+1]
	}
	return series{name: name, labels: labels, want: want}
}

func checkMetrics(ctx context.Context, t *testing.T, address string, expected ...series) {
	t.Helper()
	samples, err := scrape(ctx, address)
	if err != nil {
		t.Errorf("%v", err)
		return
	}
	for _, e := range expected {
		got, found := samples.Value(e.name, e.labels)
		if !found || got != e.want {
			t.Errorf("metric %s%v = %v (present: %v), want %v", e.name, e.labels, got, found, e.want)
		}
	}
}

// waitRunnerIdle waits until GitHub lists the runner as online and not running a job.
func (h *harness) waitRunnerIdle(ctx context.Context, name string, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := "not registered"
	for {
		runners, err := h.github.listRunners(waitCtx)
		if err == nil {
			last = "not registered"
			for _, runner := range runners {
				if runner.Name == name {
					last = fmt.Sprintf("status %s, busy %v", runner.Status, runner.Busy)
					if runner.Status == "online" && !runner.Busy {
						return nil
					}
				}
			}
		}
		if !pause(waitCtx, 5*time.Second) {
			return fmt.Errorf("runner %s is not online and idle on GitHub after %v: %s", name, timeout, last)
		}
	}
}

// warmRunnerLeftByController starts a controller with one warm runner and stops it, leaving the runner behind.
func warmRunnerLeftByController(ctx context.Context, t *testing.T, h *harness, binary, configPath, address string) (runnerName, scaleSetID string) {
	t.Helper()
	first := startController(t, binary, configPath)
	started, err := awaitPoolStarted(ctx, first, h.pool)
	if err != nil {
		t.Fatal(err)
	}
	warm, err := first.waitForEvent(ctx, 0, poolStartTimeout, Event.RunnerStarted, nil)
	if err != nil {
		t.Fatalf("the first controller started no warm runner: %v", err)
	}
	runnerName = warm.Attrs["runner"]
	if !h.runnerNamePattern().MatchString(runnerName) {
		t.Fatalf("the warm runner %q does not belong to the pool", runnerName)
	}
	if err := h.waitRunnerIdle(ctx, runnerName, poolStartTimeout); err != nil {
		t.Fatal(err)
	}
	if err := waitReady(ctx, first, address, poolStartTimeout); err != nil {
		t.Fatal(err)
	}
	checkMetrics(ctx, t, address,
		poolSeries("sbx_gha_pool_runners", h.pool, 1, "state", "idle"),
		poolSeries("sbx_gha_pool_listening", h.pool, 1))
	if names := startedRunners(first.events.since(0)); !slices.Equal(names, []string{runnerName}) {
		t.Fatalf("the first controller started runners %v, want only %s", names, runnerName)
	}

	if err := first.stop(shutdownTimeout); err != nil {
		t.Fatalf("shutting down the first controller: %v", err)
	}
	exists, err := h.sandboxes.exists(ctx, runnerName)
	if err != nil {
		t.Fatalf("looking up the sandbox of %s: %v", runnerName, err)
	}
	if !exists {
		t.Fatalf("the sandbox of %s was deleted when the first controller stopped", runnerName)
	}
	t.Logf("the first controller stopped and left runner %s with its sandbox", runnerName)
	return runnerName, started.Attrs["scaleSetID"]
}

// adoptWarmRunner starts the second controller and requires it to adopt the runner and start no other.
func adoptWarmRunner(ctx context.Context, t *testing.T, h *harness, binary, configPath, address, warm, scaleSetID string) *controllerProcess {
	t.Helper()
	second := startController(t, binary, configPath)
	startedAt := time.Now()
	started, err := awaitPoolStarted(ctx, second, h.pool)
	if err != nil {
		t.Fatal(err)
	}
	if started.Attrs["scaleSetID"] != scaleSetID {
		t.Fatalf("the second controller uses scale set %s, the first used %s", started.Attrs["scaleSetID"], scaleSetID)
	}
	adopted, err := second.waitForEvent(ctx, 0, poolStartTimeout,
		func(e Event) bool { return e.Message == "runner adopted" && e.Attrs["runner"] == warm },
		func(e Event) bool { return refusesToAdopt(e, warm) })
	if errors.Is(err, errAborted) {
		t.Fatalf("the second controller did not adopt %s: %q reason=%q error=%q runner=%q",
			warm, adopted.Message, adopted.Attrs["reason"], adopted.Attrs["error"], adopted.Attrs["runner"])
	}
	if err != nil {
		t.Fatalf("the second controller did not adopt %s: %v", warm, err)
	}
	if err := waitReady(ctx, second, address, poolStartTimeout); err != nil {
		t.Fatal(err)
	}
	t.Logf("the second controller was ready and had adopted %s %v after it started", warm, time.Since(startedAt).Round(time.Second))
	for _, event := range second.events.since(0) {
		if event.Message == "pool listener stopped, restarting" {
			t.Logf("observation: the listener of the second controller restarted before it was ready: %s", event.Attrs["error"])
		}
	}

	if !pause(ctx, settleTime) {
		t.Fatalf("the test ran out of time while the second controller settled: %v", ctx.Err())
	}
	if adoptions := countEvents(second.events.since(0), func(e Event) bool { return e.Message == "runner adopted" }); adoptions != 1 {
		t.Errorf("the second controller adopted %d runners, want 1", adoptions)
	}
	if names := startedRunners(second.events.since(0)); len(names) > 0 {
		t.Errorf("the second controller started runners %v while the adopted runner was idle", names)
	}
	checkMetrics(ctx, t, address,
		poolSeries("sbx_gha_pool_runners", h.pool, 1, "state", "idle"),
		poolSeries("sbx_gha_pool_runners", h.pool, 0, "state", "starting"),
		poolSeries("sbx_gha_pool_listening", h.pool, 1),
		poolSeries("sbx_gha_runner_starts_total", h.pool, 0, "result", "success"))
	checkHealthAndBuildInfo(ctx, t, address)
	return second
}

func checkHealthAndBuildInfo(ctx context.Context, t *testing.T, address string) {
	t.Helper()
	if status, _, err := httpGet(ctx, "http://"+address+"/healthz"); err != nil || status != http.StatusOK {
		t.Errorf("GET /healthz: status %d, error %v, want 200", status, err)
	}
	samples, err := scrape(ctx, address)
	if err != nil {
		t.Errorf("%v", err)
		return
	}
	if !slices.ContainsFunc(samples, func(s Sample) bool { return s.Name == "sbx_gha_build_info" && s.Value == 1 }) {
		t.Errorf("/metrics has no series sbx_gha_build_info with value 1")
	}
}

func countEvents(events []Event, match func(Event) bool) int {
	count := 0
	for _, event := range events {
		if match(event) {
			count++
		}
	}
	return count
}

// runRestartScenario proves that a second controller adopts the runner its predecessor left, that the runner
// takes a job, and that the second controller then keeps one replacement warm runner.
func runRestartScenario(ctx context.Context, t *testing.T, h *harness, binary string) {
	settings, address := restartSettings(t)
	configPath := writeConfig(t, h.deployment, h.pool, settings)

	warm, scaleSetID := warmRunnerLeftByController(ctx, t, h, binary, configPath, address)
	second := adoptWarmRunner(ctx, t, h, binary, configPath, address, warm, scaleSetID)

	jobs, err := h.runJobs(ctx, false, h.pool+"-restart")
	if err != nil {
		t.Fatal(err)
	}
	if jobs[0].runnerName != warm {
		t.Fatalf("the job ran on runner %s, not on the adopted runner %s", jobs[0].runnerName, warm)
	}

	if _, err := second.waitForEvent(ctx, 0, settleTime, func(e Event) bool {
		return e.Message == "runner exited" && e.Attrs["runner"] == warm && e.Attrs["tookJob"] == "true"
	}, nil); err != nil {
		t.Errorf("the adopted runner %s: no exit after its job: %v", warm, err)
	}
	if err := h.waitSandboxGone(ctx, warm, settleTime); err != nil {
		t.Error(err)
	}
	replacement, err := second.waitForEvent(ctx, 0, settleTime, Event.RunnerStarted, nil)
	if err != nil {
		t.Fatalf("the second controller started no replacement runner: %v", err)
	}
	if !pause(ctx, time.Until(jobs[0].completedAt.Add(settleTime))) {
		t.Fatalf("the test ran out of time before the final check: %v", ctx.Err())
	}
	replacementName := replacement.Attrs["runner"]
	if names := startedRunners(second.events.since(0)); !slices.Equal(names, []string{replacementName}) || replacementName == warm {
		t.Errorf("the second controller started runners %v, want exactly one replacement for %s", names, warm)
	}
	names, err := h.sandboxes.names(ctx)
	if err != nil {
		t.Fatalf("listing the sandboxes of the pool: %v", err)
	}
	if !slices.Equal(names, []string{replacementName}) {
		t.Errorf("sandboxes of the pool are %v, want only the replacement %s", names, replacementName)
	}
	checkMetrics(ctx, t, address,
		poolSeries("sbx_gha_runner_exits_total", h.pool, 1, "took_job", "true"),
		poolSeries("sbx_gha_pool_runners", h.pool, 1, "state", "idle"),
		poolSeries("sbx_gha_runner_starts_total", h.pool, 1, "result", "success"))

	if err := second.stop(shutdownTimeout); err != nil {
		t.Errorf("shutting down the second controller: %v", err)
	}
}
