package controller

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/metrics"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

type fakeSession struct {
	mu       sync.Mutex
	closed   bool
	closeErr error
	acquired int
	slowness time.Duration
}

func (s *fakeSession) GetMessage(context.Context, int, int) (*scaleset.RunnerScaleSetMessage, error) {
	return nil, errors.New("not used")
}
func (s *fakeSession) DeleteMessage(context.Context, int) error { return nil }
func (s *fakeSession) AcquireJobs(context.Context, []int64) ([]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acquired++
	return nil, nil
}

func (s *fakeSession) acquisitions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acquired
}
func (s *fakeSession) Session() scaleset.RunnerScaleSetSession {
	return scaleset.RunnerScaleSetSession{}
}

// Close fails like a request would when its context is already done.
func (s *fakeSession) Close(ctx context.Context) error {
	time.Sleep(s.slowness)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		s.closeErr = err
		return err
	}
	s.closed = true
	return nil
}

func (s *fakeSession) closeError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeErr
}

func (s *fakeSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

type fakeInstance struct {
	h             *harness
	mu            sync.Mutex
	waitCancelled bool
	deleted       bool
}

func (i *fakeInstance) Wait(ctx context.Context) error {
	if i.h.waitBlocker != nil {
		<-i.h.waitBlocker
		return nil
	}
	<-ctx.Done()
	i.mu.Lock()
	i.waitCancelled = true
	i.mu.Unlock()
	return ctx.Err()
}

func (i *fakeInstance) JobStarted(context.Context) error { return nil }

func (i *fakeInstance) Delete(context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.deleted = true
	return nil
}

type listenCall struct {
	at      time.Time
	cfg     listener.Config
	session *fakeSession
	scaler  listener.Scaler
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

// harness fakes every service of the controller and records how it is used.
type harness struct {
	cfg  *config.Config
	logs syncBuffer

	// Behaviours, set before start.
	lookup      func(pool string, attempt int) error
	listen      func(pool string, call int, ctx context.Context, sc listener.Scaler) error
	startGate   chan struct{}
	waitBlocker chan struct{}
	secrets     []string
	closeDelay  time.Duration
	logLevel    slog.Level
	httpServer  net.Listener
	metrics     *metrics.Registry

	mu             sync.Mutex
	poolByID       map[int]string
	lookups        map[string]int
	calls          map[string][]listenCall
	sessions       map[string][]*fakeSession
	instances      []*fakeInstance
	runnerNames    []string
	removedRunners []int64
	startsInFlight int
	maxInFlight    int

	sandboxes sandboxFakes
}

func newHarness(maxConcurrentCreates int, pools ...config.Pool) *harness {
	h := &harness{
		cfg: &config.Config{
			Controller: config.Controller{MaxConcurrentCreates: maxConcurrentCreates},
			Pools:      pools,
		},
		poolByID: map[int]string{},
		lookups:  map[string]int{},
		calls:    map[string][]listenCall{},
		sessions: map[string][]*fakeSession{},
	}
	for i, pool := range pools {
		h.poolByID[i+1] = pool.Name
	}
	return h
}

func testPool(name string, minRunners int) config.Pool {
	return config.Pool{Name: name, MinRunners: minRunners, MaxRunners: 3, JobTimeout: time.Hour}
}

func (h *harness) idOf(name string) int {
	for id, pool := range h.poolByID {
		if pool == name {
			return id
		}
	}
	return 0
}

func (h *harness) GetRunnerScaleSet(_ context.Context, _ int, name string) (*scaleset.RunnerScaleSet, error) {
	h.mu.Lock()
	h.lookups[name]++
	attempt := h.lookups[name]
	h.mu.Unlock()
	if h.lookup != nil {
		if err := h.lookup(name, attempt); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (h *harness) CreateRunnerScaleSet(_ context.Context, set *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error) {
	return &scaleset.RunnerScaleSet{ID: h.idOf(set.Name), Name: set.Name}, nil
}

func (h *harness) UpdateRunnerScaleSet(context.Context, int, *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error) {
	return nil, errors.New("not used")
}

func (h *harness) GenerateJitRunnerConfig(_ context.Context, setting *scaleset.RunnerScaleSetJitRunnerSetting, _ int) (*scaleset.RunnerScaleSetJitRunnerConfig, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runnerNames = append(h.runnerNames, setting.Name)
	return &scaleset.RunnerScaleSetJitRunnerConfig{
		Runner:           &scaleset.RunnerReference{ID: len(h.runnerNames), Name: setting.Name},
		EncodedJITConfig: "jit",
	}, nil
}

func (h *harness) RemoveRunner(_ context.Context, runnerID int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removedRunners = append(h.removedRunners, runnerID)
	return h.sandboxes.removalError(runnerID)
}

func (h *harness) Start(ctx context.Context, _ scaler.StartRequest) (scaler.Instance, error) {
	h.mu.Lock()
	h.startsInFlight++
	h.maxInFlight = max(h.maxInFlight, h.startsInFlight)
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.startsInFlight--
		h.mu.Unlock()
	}()

	if h.startGate != nil {
		select {
		case <-h.startGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	instance := &fakeInstance{h: h}
	h.mu.Lock()
	h.instances = append(h.instances, instance)
	h.mu.Unlock()
	return instance, nil
}

func (h *harness) openSession(_ context.Context, scaleSetID int) (Session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	session := &fakeSession{slowness: h.closeDelay}
	pool := h.poolByID[scaleSetID]
	h.sessions[pool] = append(h.sessions[pool], session)
	return session, nil
}

func (h *harness) listenOn(ctx context.Context, session Session, cfg listener.Config, sc listener.Scaler) error {
	h.mu.Lock()
	pool := h.poolByID[cfg.ScaleSetID]
	h.calls[pool] = append(h.calls[pool], listenCall{at: time.Now(), cfg: cfg, session: session.(*fakeSession), scaler: sc})
	call := len(h.calls[pool])
	h.mu.Unlock()

	if h.listen != nil {
		return h.listen(pool, call, ctx, sc)
	}
	<-ctx.Done()
	return ctx.Err()
}

// start runs the controller and returns a function that cancels it and waits for Run to return.
func (h *harness) start() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	logger := slog.New(NewRedactingHandler(slog.NewTextHandler(&h.logs, &slog.HandlerOptions{Level: h.logLevel}), NewRedactor(h.secrets...)))
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, h.cfg, Dependencies{
			ScaleSets:     h,
			Runners:       h,
			RunnersByName: h,
			Finder:        h,
			Provisioner:   provisionerFunc(h.Start),
			OpenSession:   h.openSession,
			Listen:        h.listenOn,
			Logger:        logger,
			HTTPListener:  h.httpServer,
			Metrics:       h.metrics,
		})
	}()
	return func() {
		cancel()
		<-done
	}
}

type provisionerFunc func(ctx context.Context, req scaler.StartRequest) (scaler.Instance, error)

func (f provisionerFunc) Start(ctx context.Context, req scaler.StartRequest) (scaler.Instance, error) {
	return f(ctx, req)
}

func scaleOnceThenBlock(_ string, _ int, ctx context.Context, sc listener.Scaler) error {
	if err := sc.Scale(ctx, nil); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func (h *harness) callTimes(pool string) []time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	var times []time.Time
	for _, call := range h.calls[pool] {
		times = append(times, call.at)
	}
	return times
}

func (h *harness) sessionsOf(pool string) []*fakeSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*fakeSession(nil), h.sessions[pool]...)
}

func (h *harness) firstScaler(pool string) listener.Scaler {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[pool][0].scaler
}

func gaps(times []time.Time) []time.Duration {
	var out []time.Duration
	for i := 1; i < len(times); i++ {
		out = append(out, times[i].Sub(times[i-1]))
	}
	return out
}

func seconds(values ...int) []time.Duration {
	out := make([]time.Duration, len(values))
	for i, v := range values {
		out[i] = time.Duration(v) * time.Second
	}
	return out
}

func equalDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRunGivesEachPoolItsListenerAndSharesOneStartLimiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		longName := strings.Repeat("a", config.MaxPoolNameLength)
		h := newHarness(1, testPool(longName, 1), testPool("b", 1))
		h.listen = scaleOnceThenBlock
		h.startGate = make(chan struct{})

		stop := h.start()
		synctest.Wait()

		if h.maxInFlight != 1 {
			t.Fatalf("%d runner starts in flight with maxConcurrentCreates 1, want 1", h.maxInFlight)
		}
		h.startGate <- struct{}{}
		synctest.Wait()
		h.startGate <- struct{}{}
		synctest.Wait()
		stop()

		if h.maxInFlight != 1 {
			t.Errorf("at most %d runner starts were in flight, want 1", h.maxInFlight)
		}
		if len(h.instances) != 2 {
			t.Errorf("%d runners started, want one per pool", len(h.instances))
		}
		for _, name := range h.runnerNames {
			if len(name) > 63 {
				t.Errorf("runner name %q has %d characters, want at most 63", name, len(name))
			}
		}
		first, second := h.calls[longName], h.calls["b"]
		if len(first) != 1 || len(second) != 1 {
			t.Fatalf("listener calls = %d and %d, want one per pool", len(first), len(second))
		}
		if first[0].session == second[0].session || first[0].scaler == second[0].scaler {
			t.Error("pools share a session or a scaler, want one each")
		}
		if first[0].cfg.ScaleSetID != 1 || second[0].cfg.ScaleSetID != 2 || first[0].cfg.MaxRunners != 3 {
			t.Errorf("listener configs = %+v and %+v, want each pool's scale set and max runners", first[0].cfg, second[0].cfg)
		}
	})
}

func TestRunRestartsOnlyTheFailingPoolWithDoublingBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 0), testPool("b", 0))
		h.listen = func(pool string, _ int, ctx context.Context, _ listener.Scaler) error {
			if pool == "a" {
				return errors.New("listener broke")
			}
			<-ctx.Done()
			return ctx.Err()
		}

		stop := h.start()
		time.Sleep(10 * time.Minute)
		stop()

		got := gaps(h.callTimes("a"))
		want := seconds(1, 2, 4, 8, 16, 32, 60, 60)
		if len(got) < len(want) || !equalDurations(got[:len(want)], want) {
			t.Errorf("gaps between restarts of pool a = %v, want to start with %v", got, want)
		}
		if n := len(h.calls["b"]); n != 1 {
			t.Errorf("pool b listened %d times, want 1", n)
		}
		for i, call := range h.calls["a"] {
			if call.scaler != h.calls["a"][0].scaler {
				t.Errorf("call %d of pool a got another scaler, want the pool to survive restarts", i)
			}
		}
		for i, session := range h.sessions["a"] {
			if !session.isClosed() {
				t.Errorf("session %d of pool a was left open", i)
			}
		}
	})
}

func TestRunResetsBackoffOnlyAfterFiveMinutesOfListening(t *testing.T) {
	tests := []struct {
		name          string
		listenedFor   time.Duration
		wantRestartIn time.Duration
	}{
		{"five minutes", 5 * time.Minute, time.Second},
		{"just under five minutes", 5*time.Minute - time.Second, 16 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(1, testPool("a", 0))
				h.listen = func(_ string, call int, ctx context.Context, _ listener.Scaler) error {
					switch {
					case call < 5:
						return errors.New("fails at once")
					case call == 5:
						time.Sleep(tt.listenedFor)
						return errors.New("fails after a while")
					}
					<-ctx.Done()
					return ctx.Err()
				}

				stop := h.start()
				time.Sleep(20 * time.Minute)
				stop()

				times := h.callTimes("a")
				if len(times) < 6 {
					t.Fatalf("%d listener calls, want at least 6", len(times))
				}
				if got := times[5].Sub(times[4]) - tt.listenedFor; got != tt.wantRestartIn {
					t.Errorf("restart came %v after the failure, want %v", got, tt.wantRestartIn)
				}
			})
		})
	}
}

func TestRunCancelShutsDownEveryPoolAndClosesSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 1), testPool("b", 1))
		h.listen = scaleOnceThenBlock

		stop := h.start()
		synctest.Wait()
		if len(h.instances) != 2 {
			t.Fatalf("%d runners started before cancel, want 2", len(h.instances))
		}
		stop()

		for i, instance := range h.instances {
			if !instance.waitCancelled {
				t.Errorf("runner %d was not told to stop watching: pool never shut down", i)
			}
			if instance.deleted {
				t.Errorf("runner %d was deleted, shutdown must leave it in place", i)
			}
		}
		if len(h.removedRunners) != 0 {
			t.Errorf("runners %v were removed, shutdown must leave them registered", h.removedRunners)
		}
		for pool, sessions := range h.sessions {
			for i, session := range sessions {
				if !session.isClosed() {
					t.Errorf("session %d of pool %s was left open (close error: %v)", i, pool, session.closeError())
				}
			}
		}
		if !strings.Contains(h.logs.String(), "shutting down") {
			t.Errorf("logs lack the shutdown line:\n%s", h.logs.String())
		}
	})
}

func TestRunGivesUpWaitingForPoolShutdownAfterThirtySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(1, testPool("a", 1))
		h.listen = scaleOnceThenBlock
		h.waitBlocker = make(chan struct{})

		stop := h.start()
		synctest.Wait()
		cancelledAt := time.Now()
		stop()

		if got := time.Since(cancelledAt); got != 30*time.Second {
			t.Errorf("Run returned %v after the cancel, want 30s", got)
		}
		if !strings.Contains(h.logs.String(), "pool did not shut down in time") {
			t.Errorf("logs lack the shutdown timeout warning:\n%s", h.logs.String())
		}
		close(h.waitBlocker)
	})
}

func TestRunKeepsServingOtherPoolsWhileScaleSetLookupFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(1, testPool("a", 0), testPool("b", 0))
		h.lookup = func(pool string, attempt int) error {
			if pool == "a" && attempt <= 2 {
				return errors.New("github is down")
			}
			return nil
		}

		stop := h.start()
		time.Sleep(time.Minute)
		stop()

		if got := h.callTimes("b"); len(got) != 1 {
			t.Errorf("pool b listener calls = %v, want exactly one", got)
		}
		a := h.callTimes("a")
		if len(a) != 1 {
			t.Fatalf("pool a listened %d times, want once after its lookup succeeded", len(a))
		}
		if h.lookups["a"] != 3 {
			t.Errorf("scale set of pool a looked up %d times, want 3", h.lookups["a"])
		}
		if got := a[0].Sub(h.callTimes("b")[0]); got != 3*time.Second {
			t.Errorf("pool a started %v after pool b, want 3s (1s and 2s of backoff)", got)
		}
	})
}

func TestRunKeepsSecretsOutOfLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const token = "ghp_super-secret-token"
		h := newHarness(1, testPool("a", 0), testPool("b", 0))
		h.secrets = []string{token}
		h.lookup = func(pool string, _ int) error {
			if pool == "b" {
				return errors.New("request to https://api.example/?token=" + token + " failed")
			}
			return nil
		}
		h.listen = func(string, int, context.Context, listener.Scaler) error {
			return errors.New("GET /messages Authorization: Bearer " + token)
		}

		stop := h.start()
		time.Sleep(10 * time.Second)
		stop()

		logs := h.logs.String()
		if strings.Contains(logs, token) {
			t.Fatalf("logs contain the secret:\n%s", logs)
		}
		if !strings.Contains(logs, "pool=a") || !strings.Contains(logs, "pool=b") || !strings.Contains(logs, redacted) {
			t.Errorf("logs lack the pools or the redaction marker:\n%s", logs)
		}
	})
}

func TestCurrentSessionForwardsJobsToTheLatestSessionOnly(t *testing.T) {
	var jobs currentSession
	first, second := &fakeSession{}, &fakeSession{}
	if _, err := jobs.AcquireJobs(context.Background(), []int64{1}); err == nil {
		t.Fatal("AcquireJobs without a session = nil error, want an error")
	}

	jobs.set(first)
	jobs.set(second)
	if _, err := jobs.AcquireJobs(context.Background(), []int64{1}); err != nil {
		t.Fatalf("AcquireJobs with a session = %v, want nil", err)
	}
	if first.acquisitions() != 0 || second.acquisitions() != 1 {
		t.Errorf("acquisitions = %d on the first session and %d on the second, want 0 and 1", first.acquisitions(), second.acquisitions())
	}

	jobs.set(nil)
	if _, err := jobs.AcquireJobs(context.Background(), []int64{1}); err == nil {
		t.Fatal("AcquireJobs after the session was dropped = nil error, want an error")
	}
}

func TestRunAcquiresJobsOnlyThroughTheOpenSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(1, testPool("a", 0))
		h.listen = func(_ string, call int, ctx context.Context, _ listener.Scaler) error {
			if call == 1 {
				return errors.New("listener broke")
			}
			<-ctx.Done()
			return ctx.Err()
		}
		stop := h.start()
		jobAvailable := &scaleset.RunnerScaleSetMessage{JobAvailableMessages: []*scaleset.JobAvailable{{}}}

		time.Sleep(500 * time.Millisecond)
		err := h.firstScaler("a").Scale(context.Background(), jobAvailable)
		if err == nil || !strings.Contains(err.Error(), "no message session is open") {
			t.Errorf("Scale during the restart delay = %v, want a refusal because no session is open", err)
		}

		time.Sleep(time.Second)
		if err := h.firstScaler("a").Scale(context.Background(), jobAvailable); err != nil {
			t.Errorf("Scale after the restart = %v, want nil", err)
		}
		sessions := h.sessionsOf("a")
		if len(sessions) != 2 || sessions[0].acquisitions() != 0 || sessions[1].acquisitions() != 1 {
			t.Errorf("sessions = %d, want 2 with the acquisition on the second only", len(sessions))
		}
		stop()
	})
}

func TestRunClosesSessionsOfAllPoolsAtTheSameTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(1, testPool("a", 0), testPool("b", 0), testPool("c", 0))
		h.closeDelay = 5 * time.Second
		stop := h.start()
		synctest.Wait()

		cancelledAt := time.Now()
		stop()

		if got := time.Since(cancelledAt); got != h.closeDelay {
			t.Errorf("closing three sessions took %v, want %v: one close time for all", got, h.closeDelay)
		}
	})
}
