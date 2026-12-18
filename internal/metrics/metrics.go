// Package metrics exposes the state of the controller in the Prometheus text format.
package metrics

import (
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

// PoolSource is what a pool reports at scrape time.
type PoolSource interface {
	Stats() scaler.PoolStats
	// Listening reports whether the pool has an open message session with its listener running.
	Listening() bool
}

// Registry holds the metrics of one controller process. It does not use the global Prometheus registry.
type Registry struct {
	registry      *prometheus.Registry
	pools         *poolCollector
	starts        *prometheus.CounterVec
	startDuration *prometheus.HistogramVec
	exits         *prometheus.CounterVec
	restarts      *prometheus.CounterVec
	orphans       *prometheus.CounterVec
}

// startDurationBuckets cover a start from a few seconds to the default start timeout of 10 minutes.
var startDurationBuckets = []float64{2, 5, 10, 15, 30, 45, 60, 90, 120, 180, 300, 600}

// New returns a registry with the Go and process collectors and the build information.
func New(version, commit string) *Registry {
	r := &Registry{
		registry: prometheus.NewRegistry(),
		pools:    newPoolCollector(),
		starts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sbx_gha_runner_starts_total",
			Help: "Runner starts, by result.",
		}, []string{"pool", "result"}),
		startDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "sbx_gha_runner_start_duration_seconds",
			Help:    "Time from the decision to start a runner until it is registered as started, for successful starts.",
			Buckets: startDurationBuckets,
		}, []string{"pool"}),
		exits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sbx_gha_runner_exits_total",
			Help: "Runners that exited, by whether they took a job.",
		}, []string{"pool", "took_job"}),
		restarts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sbx_gha_listener_restarts_total",
			Help: "Times the message listener of a pool stopped and was restarted.",
		}, []string{"pool"}),
		orphans: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sbx_gha_orphans_deleted_total",
			Help: "Sandboxes that no runner of the pool tracked and that the orphan cleanup deleted.",
		}, []string{"pool"}),
	}
	buildInfo := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "sbx_gha_build_info",
		Help:        "Version and commit of the controller, always 1.",
		ConstLabels: prometheus.Labels{"version": version, "commit": commit},
	})
	buildInfo.Set(1)
	r.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		buildInfo, r.pools, r.starts, r.startDuration, r.exits, r.restarts, r.orphans,
	)
	return r
}

// Handler serves the metrics in the Prometheus text format.
func (r *Registry) Handler() http.Handler {
	return promhttp.HandlerFor(r.registry, promhttp.HandlerOpts{})
}

// AddPool exposes a pool. The returned PoolMetrics is the observer to give to the pool's scaler.
func (r *Registry) AddPool(pool config.Pool, source PoolSource) *PoolMetrics {
	r.pools.add(pool, source)
	m := &PoolMetrics{
		startSucceeded: r.starts.WithLabelValues(pool.Name, "success"),
		startFailed:    r.starts.WithLabelValues(pool.Name, "failure"),
		startDuration:  r.startDuration.WithLabelValues(pool.Name),
		exitedWithJob:  r.exits.WithLabelValues(pool.Name, "true"),
		exitedWithout:  r.exits.WithLabelValues(pool.Name, "false"),
		restarts:       r.restarts.WithLabelValues(pool.Name),
		orphans:        r.orphans.WithLabelValues(pool.Name),
	}
	return m
}

// PoolMetrics counts the events of one pool. It implements scaler.Observer.
type PoolMetrics struct {
	startSucceeded, startFailed  prometheus.Counter
	startDuration                prometheus.Observer
	exitedWithJob, exitedWithout prometheus.Counter
	restarts                     prometheus.Counter
	orphans                      prometheus.Counter
}

var _ scaler.Observer = (*PoolMetrics)(nil)

func (m *PoolMetrics) RunnerStarted(took time.Duration) {
	m.startSucceeded.Inc()
	m.startDuration.Observe(took.Seconds())
}

func (m *PoolMetrics) RunnerStartFailed() { m.startFailed.Inc() }

func (m *PoolMetrics) RunnerExited(tookJob bool) {
	if tookJob {
		m.exitedWithJob.Inc()
		return
	}
	m.exitedWithout.Inc()
}

// ListenerRestarted counts the restart of the pool's message listener.
func (m *PoolMetrics) ListenerRestarted() { m.restarts.Inc() }

// OrphanDeleted counts a sandbox deleted by the orphan cleanup.
func (m *PoolMetrics) OrphanDeleted() { m.orphans.Inc() }

// poolCollector reads the pools when the metrics are scraped, so the gauges are never stale.
type poolCollector struct {
	runners, assigned, minRunners, maxRunners, listening *prometheus.Desc

	mu      sync.Mutex
	entries []poolEntry
}

type poolEntry struct {
	pool   config.Pool
	source PoolSource
}

func newPoolCollector() *poolCollector {
	desc := func(name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc("sbx_gha_"+name, help, append([]string{"pool"}, labels...), nil)
	}
	return &poolCollector{
		runners:    desc("pool_runners", "Runners of the pool, by state: starting, idle, busy or removing.", "state"),
		assigned:   desc("pool_assigned_jobs", "Jobs assigned to the pool, as last reported by GitHub."),
		minRunners: desc("pool_runners_min", "Configured minimum number of runners of the pool."),
		maxRunners: desc("pool_runners_max", "Configured maximum number of runners of the pool."),
		listening:  desc("pool_listening", "1 when the pool has an open message session with its listener running, else 0."),
	}
}

func (c *poolCollector) add(pool config.Pool, source PoolSource) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = append(c.entries, poolEntry{pool, source})
}

func (c *poolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.runners, c.assigned, c.minRunners, c.maxRunners, c.listening} {
		ch <- d
	}
}

func (c *poolCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	entries := append([]poolEntry(nil), c.entries...)
	c.mu.Unlock()
	gauge := func(d *prometheus.Desc, value float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, value, labels...)
	}
	for _, e := range entries {
		name := e.pool.Name
		stats := e.source.Stats()
		gauge(c.runners, float64(stats.Starting), name, "starting")
		gauge(c.runners, float64(stats.Idle), name, "idle")
		gauge(c.runners, float64(stats.Busy), name, "busy")
		gauge(c.runners, float64(stats.Removing), name, "removing")
		gauge(c.assigned, float64(stats.AssignedJobs), name)
		gauge(c.minRunners, float64(e.pool.MinRunners), name)
		gauge(c.maxRunners, float64(e.pool.MaxRunners), name)
		listening := 0.0
		if e.source.Listening() {
			listening = 1
		}
		gauge(c.listening, listening, name)
	}
}
