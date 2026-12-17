package scaler

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/actions/scaleset"

	"github.com/simonferquel/sbx-gha/internal/config"
)

const jitSecretPrefix = "jit-secret-"

type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (e *eventLog) add(format string, args ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, fmt.Sprintf(format, args...))
}

func (e *eventLog) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.events...)
}

func (e *eventLog) withPrefix(prefix string) []string {
	var out []string
	for _, event := range e.all() {
		if name, ok := strings.CutPrefix(event, prefix); ok {
			out = append(out, name)
		}
	}
	return out
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type fakeGitHub struct {
	events *eventLog

	mu        sync.Mutex
	nextID    int64
	names     map[int64]string
	removeErr func(call int) error
	// firstRemovalGate, when set, blocks the first RemoveRunner call until it is closed.
	firstRemovalGate <-chan struct{}
	removals         int
}

func (g *fakeGitHub) GenerateJitRunnerConfig(_ context.Context, setting *scaleset.RunnerScaleSetJitRunnerSetting, _ int) (*scaleset.RunnerScaleSetJitRunnerConfig, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID++
	g.names[g.nextID] = setting.Name
	return &scaleset.RunnerScaleSetJitRunnerConfig{
		Runner:           &scaleset.RunnerReference{ID: int(g.nextID), Name: setting.Name},
		EncodedJITConfig: jitSecretPrefix + setting.Name,
	}, nil
}

func (g *fakeGitHub) RemoveRunner(ctx context.Context, runnerID int64) error {
	g.mu.Lock()
	g.removals++
	call := g.removals
	g.events.add("remove:%s", g.names[runnerID])
	removeErr, gate := g.removeErr, g.firstRemovalGate
	g.mu.Unlock()

	if call == 1 && gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if removeErr != nil {
		return removeErr(call)
	}
	return nil
}

type fakeAcquirer struct {
	mu       sync.Mutex
	requests [][]int64
	err      error
}

func (a *fakeAcquirer) AcquireJobs(_ context.Context, requestIDs []int64) ([]int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests = append(a.requests, requestIDs)
	return requestIDs, a.err
}

func (a *fakeAcquirer) calls() [][]int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([][]int64(nil), a.requests...)
}

type fakeProvisioner struct {
	events *eventLog
	// gate, when set before the first start, blocks every start until it is closed.
	gate <-chan struct{}
	// ignoreContext makes a blocked start deaf to cancellation, like a provisioner that hangs.
	ignoreContext bool
	// fail returns the error of the numbered start (1-based), or nil to let it succeed.
	fail func(call int) error
	// jobStartedErr is returned by JobStarted of the instances it creates.
	jobStartedErr error

	mu          sync.Mutex
	requests    []StartRequest
	instances   map[string]*fakeInstance
	inFlight    int
	maxInFlight int
}

func (p *fakeProvisioner) Start(ctx context.Context, req StartRequest) (Instance, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	call := len(p.requests)
	p.inFlight++
	p.maxInFlight = max(p.maxInFlight, p.inFlight)
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.inFlight--
		p.mu.Unlock()
	}()

	if p.gate != nil {
		select {
		case <-p.gate:
		case <-ctx.Done():
			if !p.ignoreContext {
				return nil, ctx.Err()
			}
			<-p.gate
		}
	}
	if p.fail != nil {
		if err := p.fail(call); err != nil {
			return nil, err
		}
	}

	instance := &fakeInstance{name: req.Name, events: p.events, exited: make(chan struct{}), jobStartedErr: p.jobStartedErr}
	p.mu.Lock()
	p.instances[req.Name] = instance
	p.mu.Unlock()
	return instance, nil
}

func (p *fakeProvisioner) startRequests() []StartRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]StartRequest(nil), p.requests...)
}

func (p *fakeProvisioner) startedNames() []string {
	var names []string
	for _, req := range p.startRequests() {
		names = append(names, req.Name)
	}
	return names
}

func (p *fakeProvisioner) instance(name string) *fakeInstance {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.instances[name]
}

func (p *fakeProvisioner) maxConcurrentStarts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxInFlight
}

type fakeInstance struct {
	name   string
	events *eventLog
	exited chan struct{}
	once   sync.Once
	// waitErr is what Wait returns once the instance has exited.
	waitErr       error
	jobStartedErr error
}

func (i *fakeInstance) JobStarted(context.Context) error {
	i.events.add("jobstarted:%s", i.name)
	return i.jobStartedErr
}

func (i *fakeInstance) Wait(ctx context.Context) error {
	select {
	case <-i.exited:
		return i.waitErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (i *fakeInstance) Delete(context.Context) error {
	i.events.add("delete:%s", i.name)
	return nil
}

func (i *fakeInstance) exitWith(err error) {
	i.waitErr = err
	i.exit()
}

func (i *fakeInstance) exit() {
	i.once.Do(func() { close(i.exited) })
}

type harness struct {
	t      *testing.T
	events *eventLog
	logs   *syncBuffer
	gh     *fakeGitHub
	jobs   *fakeAcquirer
	prov   *fakeProvisioner
	pool   *Pool
}

// newHarness builds a pool on fakes. It must be called inside a synctest bubble.
func newHarness(t *testing.T, pool config.Pool) *harness {
	t.Helper()
	events := &eventLog{}
	h := &harness{
		t:      t,
		events: events,
		logs:   &syncBuffer{},
		gh:     &fakeGitHub{events: events, names: map[int64]string{}},
		jobs:   &fakeAcquirer{},
		prov:   &fakeProvisioner{events: events, instances: map[string]*fakeInstance{}},
	}
	h.pool = h.newPool(pool, NewStartLimiter(10), 0)
	return h
}

func (h *harness) newPool(pool config.Pool, limiter *StartLimiter, startTimeout time.Duration) *Pool {
	p := NewPool(PoolConfig{
		Pool:         pool,
		ScaleSetID:   9,
		GitHub:       h.gh,
		Jobs:         h.jobs,
		Provisioner:  h.prov,
		Limiter:      limiter,
		StartTimeout: startTimeout,
		Logger:       slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	h.t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
	return p
}

// scale delivers a message and lets every goroutine of the pool settle.
func (h *harness) scale(msg *scaleset.RunnerScaleSetMessage) error {
	h.t.Helper()
	err := h.pool.Scale(h.t.Context(), msg)
	synctest.Wait()
	return err
}

func (h *harness) mustScale(msg *scaleset.RunnerScaleSetMessage) {
	h.t.Helper()
	if err := h.scale(msg); err != nil {
		h.t.Fatalf("Scale: %v", err)
	}
}

func (h *harness) started() []string { return h.prov.startedNames() }

func (h *harness) removed() []string { return h.events.withPrefix("remove:") }

func (h *harness) jobReports() []string { return h.events.withPrefix("jobstarted:") }

func (h *harness) deleted() []string { return h.events.withPrefix("delete:") }

func assigned(jobs int) *scaleset.RunnerScaleSetMessage {
	return &scaleset.RunnerScaleSetMessage{Statistics: &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: jobs}}
}

func jobStarted(runnerName string) *scaleset.RunnerScaleSetMessage {
	return &scaleset.RunnerScaleSetMessage{JobStartedMessages: []*scaleset.JobStarted{{RunnerName: runnerName}}}
}

func jobCompleted(runnerName string, jobs int) *scaleset.RunnerScaleSetMessage {
	msg := assigned(jobs)
	msg.JobCompletedMessages = []*scaleset.JobCompleted{{RunnerName: runnerName}}
	return msg
}

func linuxPool(minRunners, maxRunners int) config.Pool {
	return config.Pool{Name: "linux", MinRunners: minRunners, MaxRunners: maxRunners}
}
