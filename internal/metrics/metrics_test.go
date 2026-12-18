package metrics

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

type fakeSource struct {
	mu        sync.Mutex
	stats     scaler.PoolStats
	listening bool
}

func (f *fakeSource) Stats() scaler.PoolStats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stats
}

func (f *fakeSource) Listening() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listening
}

func (f *fakeSource) set(stats scaler.PoolStats, listening bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats, f.listening = stats, listening
}

func scrape(t *testing.T, r *Registry) string {
	t.Helper()
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status = %d, want 200", rec.Code)
	}
	return rec.Body.String()
}

func wantLines(t *testing.T, exposition string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains("\n"+exposition, "\n"+line+"\n") {
			t.Errorf("exposition has no line %q", line)
		}
	}
}

func newPoolRegistry(t *testing.T) (*Registry, *PoolMetrics, *fakeSource) {
	t.Helper()
	r := New("v1.2.3", "abc1234")
	source := &fakeSource{}
	pool := config.Pool{Name: "linux", MinRunners: 1, MaxRunners: 8}
	return r, r.AddPool(pool, source), source
}

func TestScrapeExposesEveryMetricWithItsLabels(t *testing.T) {
	r, observer, source := newPoolRegistry(t)
	source.set(scaler.PoolStats{Starting: 1, Idle: 2, Busy: 3, Removing: 4, AssignedJobs: 5}, true)
	observer.RunnerStarted(12 * time.Second)
	observer.RunnerStartFailed()
	observer.RunnerExited(true)
	observer.RunnerExited(false)
	observer.ListenerRestarted()
	observer.OrphanDeleted()

	got := scrape(t, r)

	wantLines(t, got,
		`sbx_gha_build_info{commit="abc1234",version="v1.2.3"} 1`,
		`sbx_gha_pool_runners{pool="linux",state="starting"} 1`,
		`sbx_gha_pool_runners{pool="linux",state="idle"} 2`,
		`sbx_gha_pool_runners{pool="linux",state="busy"} 3`,
		`sbx_gha_pool_runners{pool="linux",state="removing"} 4`,
		`sbx_gha_pool_assigned_jobs{pool="linux"} 5`,
		`sbx_gha_pool_runners_min{pool="linux"} 1`,
		`sbx_gha_pool_runners_max{pool="linux"} 8`,
		`sbx_gha_pool_listening{pool="linux"} 1`,
		`sbx_gha_runner_starts_total{pool="linux",result="success"} 1`,
		`sbx_gha_runner_starts_total{pool="linux",result="failure"} 1`,
		`sbx_gha_runner_exits_total{pool="linux",took_job="true"} 1`,
		`sbx_gha_runner_exits_total{pool="linux",took_job="false"} 1`,
		`sbx_gha_listener_restarts_total{pool="linux"} 1`,
		`sbx_gha_orphans_deleted_total{pool="linux"} 1`,
		`sbx_gha_runner_start_duration_seconds_count{pool="linux"} 1`,
	)
	if !strings.Contains(got, "go_goroutines ") || !strings.Contains(got, "process_start_time_seconds ") {
		t.Error("exposition lacks the Go or process collectors")
	}
}

func TestEverySeriesIsPresentBeforeAnyEvent(t *testing.T) {
	r, _, _ := newPoolRegistry(t)

	wantLines(t, scrape(t, r),
		`sbx_gha_runner_starts_total{pool="linux",result="success"} 0`,
		`sbx_gha_runner_starts_total{pool="linux",result="failure"} 0`,
		`sbx_gha_runner_exits_total{pool="linux",took_job="true"} 0`,
		`sbx_gha_runner_exits_total{pool="linux",took_job="false"} 0`,
		`sbx_gha_listener_restarts_total{pool="linux"} 0`,
		`sbx_gha_orphans_deleted_total{pool="linux"} 0`,
		`sbx_gha_runner_start_duration_seconds_count{pool="linux"} 0`,
		`sbx_gha_pool_listening{pool="linux"} 0`,
	)
}

func TestPoolGaugesFollowStatsAtScrapeTime(t *testing.T) {
	r, _, source := newPoolRegistry(t)
	source.set(scaler.PoolStats{Idle: 1}, false)
	wantLines(t, scrape(t, r), `sbx_gha_pool_runners{pool="linux",state="idle"} 1`, `sbx_gha_pool_listening{pool="linux"} 0`)

	source.set(scaler.PoolStats{Idle: 0, Busy: 2, AssignedJobs: 2}, true)

	wantLines(t, scrape(t, r),
		`sbx_gha_pool_runners{pool="linux",state="idle"} 0`,
		`sbx_gha_pool_runners{pool="linux",state="busy"} 2`,
		`sbx_gha_pool_assigned_jobs{pool="linux"} 2`,
		`sbx_gha_pool_listening{pool="linux"} 1`,
	)
}

func TestStartDurationHistogramRecordsSecondsInItsBuckets(t *testing.T) {
	r, observer, _ := newPoolRegistry(t)

	observer.RunnerStarted(1500 * time.Millisecond)
	observer.RunnerStarted(40 * time.Second)
	observer.RunnerStarted(11 * time.Minute)

	wantLines(t, scrape(t, r),
		`sbx_gha_runner_start_duration_seconds_bucket{pool="linux",le="2"} 1`,
		`sbx_gha_runner_start_duration_seconds_bucket{pool="linux",le="45"} 2`,
		`sbx_gha_runner_start_duration_seconds_bucket{pool="linux",le="600"} 2`,
		`sbx_gha_runner_start_duration_seconds_bucket{pool="linux",le="+Inf"} 3`,
		`sbx_gha_runner_start_duration_seconds_sum{pool="linux"} 701.5`,
		`sbx_gha_runner_start_duration_seconds_count{pool="linux"} 3`,
	)
}

func TestPoolsAreSeparateSeries(t *testing.T) {
	r, linux, _ := newPoolRegistry(t)
	windows := r.AddPool(config.Pool{Name: "windows", MaxRunners: 2}, &fakeSource{})

	linux.RunnerStartFailed()
	windows.RunnerStartFailed()
	windows.RunnerStartFailed()

	wantLines(t, scrape(t, r),
		`sbx_gha_runner_starts_total{pool="linux",result="failure"} 1`,
		`sbx_gha_runner_starts_total{pool="windows",result="failure"} 2`,
		`sbx_gha_pool_runners_max{pool="windows"} 2`,
	)
}

func TestExpositionLabelsAreBoundedByPoolAndTheDocumentedEnums(t *testing.T) {
	r, observer, source := newPoolRegistry(t)
	source.set(scaler.PoolStats{Busy: 1}, true)
	observer.RunnerStarted(time.Second)
	observer.RunnerExited(true)

	got := scrape(t, r)

	labelNames := regexp.MustCompile(`([a-z_]+)="`)
	allowed := map[string]bool{
		"pool": true, "state": true, "result": true, "took_job": true, "version": true, "commit": true, "le": true,
		"quantile": true, "goversion": true,
	}
	for _, match := range labelNames.FindAllStringSubmatch(got, -1) {
		if !allowed[match[1]] {
			t.Errorf("exposition carries the unexpected label %q", match[1])
		}
	}
	if strings.Contains(got, "linux-") {
		t.Error("exposition carries a value shaped like a runner name")
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "sbx_gha_pool") && !strings.Contains(line, `pool="linux"`) {
			t.Errorf("pool metric without the pool label: %s", line)
		}
	}
}
