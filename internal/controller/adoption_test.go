package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

type fakeSandbox struct {
	runner    scaler.ExistingRunner
	instance  *fakeInstance
	forPool   string
	createdAt time.Time
}

// sandboxFakes holds the sandboxes the fake listing returns and the registrations the fake GitHub knows.
type sandboxFakes struct {
	mu             sync.Mutex
	sandboxes      []*fakeSandbox
	registrations  map[string]scaleset.RunnerReference
	listFailures   int
	listCalls      int
	removalErrors  map[int]error
	lookupFailures int
}

func (f *sandboxFakes) failRemoval(runnerID int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removalErrors = map[int]error{runnerID: err}
}

func (f *sandboxFakes) removalError(runnerID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.removalErrors[int(runnerID)]
}

// addSandbox registers a sandbox of a pool, created age ago, whose runner process runs or not.
func (h *harness) addSandbox(pool, name string, age time.Duration, processRunning bool) *fakeSandbox {
	h.sandboxes.mu.Lock()
	defer h.sandboxes.mu.Unlock()
	instance := &fakeInstance{h: h}
	sb := &fakeSandbox{
		forPool:   pool,
		createdAt: time.Now().Add(-age),
		instance:  instance,
		runner:    scaler.ExistingRunner{Name: name, EnvironmentID: "sb-" + name, ProcessRunning: processRunning, Instance: instance},
	}
	h.sandboxes.sandboxes = append(h.sandboxes.sandboxes, sb)
	return sb
}

// register records a registration that does not report its scale set.
func (h *harness) register(name string, id int) { h.registerIn(name, id, 0) }

func (h *harness) registerIn(name string, id, scaleSetID int) {
	h.sandboxes.mu.Lock()
	defer h.sandboxes.mu.Unlock()
	if h.sandboxes.registrations == nil {
		h.sandboxes.registrations = map[string]scaleset.RunnerReference{}
	}
	h.sandboxes.registrations[name] = scaleset.RunnerReference{ID: id, Name: name, RunnerScaleSetID: scaleSetID}
}

func (h *harness) Existing(_ context.Context, pool config.Pool, skip func(string) bool) ([]scaler.ExistingRunner, error) {
	h.sandboxes.mu.Lock()
	defer h.sandboxes.mu.Unlock()
	h.sandboxes.listCalls++
	if h.sandboxes.listCalls <= h.sandboxes.listFailures {
		return nil, fmt.Errorf("%w: the sandbox service is unavailable", scaler.ErrListing)
	}
	var found []scaler.ExistingRunner
	for _, sb := range h.sandboxes.sandboxes {
		sb.instance.mu.Lock()
		deleted := sb.instance.deleted
		sb.instance.mu.Unlock()
		if sb.forPool != pool.Name || deleted || (skip != nil && skip(sb.runner.Name)) {
			continue
		}
		runner := sb.runner
		runner.CreatedAt = sb.createdAt
		found = append(found, runner)
	}
	return found, nil
}

func (h *harness) GetRunnerByName(_ context.Context, name string) (*scaleset.RunnerReference, error) {
	h.sandboxes.mu.Lock()
	defer h.sandboxes.mu.Unlock()
	if h.sandboxes.lookupFailures > 0 {
		h.sandboxes.lookupFailures--
		return nil, errors.New("GitHub is unavailable")
	}
	if registration, ok := h.sandboxes.registrations[name]; ok {
		return &registration, nil
	}
	return nil, nil
}

func (sb *fakeSandbox) isDeleted() bool {
	sb.instance.mu.Lock()
	defer sb.instance.mu.Unlock()
	return sb.instance.deleted
}

func (h *harness) removedIDs() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.removedRunners)
}

func (h *harness) existingListCalls() int {
	h.sandboxes.mu.Lock()
	defer h.sandboxes.mu.Unlock()
	return h.sandboxes.listCalls
}

func TestRunAdoptsExistingRunnersBeforeTheFirstListen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.addSandbox("linux", "linux-0000aaaa", time.Hour, true)
		h.register("linux-0000aaaa", 41)
		knownAtListen := false
		h.listen = func(_ string, _ int, ctx context.Context, sc listener.Scaler) error {
			knownAtListen = sc.(*scaler.Pool).Knows("linux-0000aaaa")
			<-ctx.Done()
			return ctx.Err()
		}
		stop := h.start()
		defer stop()

		synctest.Wait()

		if !knownAtListen {
			t.Fatal("the existing runner was not adopted before the listener started")
		}
	})
}

func TestRunDeletesExistingRunnersThatAreDeadOrUnregistered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		healthy := h.addSandbox("linux", "linux-0000aaaa", time.Hour, true)
		h.register("linux-0000aaaa", 41)
		dead := h.addSandbox("linux", "linux-0000bbbb", time.Hour, false)
		h.register("linux-0000bbbb", 42)
		unregistered := h.addSandbox("linux", "linux-0000cccc", time.Hour, true)
		var adopted []string
		h.listen = func(_ string, _ int, ctx context.Context, sc listener.Scaler) error {
			for _, name := range []string{"linux-0000aaaa", "linux-0000bbbb", "linux-0000cccc"} {
				if sc.(*scaler.Pool).Knows(name) {
					adopted = append(adopted, name)
				}
			}
			<-ctx.Done()
			return ctx.Err()
		}
		stop := h.start()
		defer stop()

		synctest.Wait()

		if !slices.Equal(adopted, []string{"linux-0000aaaa"}) {
			t.Errorf("adopted %v, want only the healthy runner", adopted)
		}
		if healthy.isDeleted() {
			t.Error("the healthy runner was deleted")
		}
		if !dead.isDeleted() || !unregistered.isDeleted() {
			t.Errorf("deleted: dead=%v unregistered=%v, want both", dead.isDeleted(), unregistered.isDeleted())
		}
		if got := h.removedIDs(); !slices.Equal(got, []int64{42}) {
			t.Errorf("removed registrations %v, want only the one of the dead runner", got)
		}
	})
}

func TestRunDoesNotListenBeforeAdoptionSucceeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.sandboxes.listFailures = 2
		listenedAfterListings := 0
		h.listen = func(_ string, _ int, ctx context.Context, _ listener.Scaler) error {
			listenedAfterListings = h.existingListCalls()
			<-ctx.Done()
			return ctx.Err()
		}
		begin := time.Now()
		stop := h.start()
		defer stop()

		time.Sleep(10 * time.Second)
		synctest.Wait()

		if listenedAfterListings != 3 {
			t.Fatalf("the listener started after %d listings, want it after the third, the first to succeed", listenedAfterListings)
		}
		if got := h.callTimes("linux"); len(got) != 1 || got[0].Sub(begin) != 3*time.Second {
			t.Fatalf("listen calls at %v after the start, want one after the backoffs of 1s and 2s", got)
		}
	})
}

func countLines(logs, substring string) int {
	return strings.Count(logs, substring)
}

func TestOrphanCleanupDeletesOnlyOldUnknownSandboxes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0), testPool("mac", 0))
		known := h.addSandbox("linux", "linux-0000cccc", 3*time.Hour, true)
		h.register("linux-0000cccc", 53)
		otherPool := h.addSandbox("mac", "mac-0000dddd", 3*time.Hour, true)
		h.register("mac-0000dddd", 54)
		stop := h.start()
		defer stop()
		synctest.Wait()
		old := h.addSandbox("linux", "linux-0000aaaa", 16*time.Minute, true)
		h.register("linux-0000aaaa", 51)
		young := h.addSandbox("linux", "linux-0000bbbb", 5*time.Minute, true)
		h.register("linux-0000bbbb", 52)

		time.Sleep(orphanCleanupInterval + time.Second)
		synctest.Wait()

		if !old.isDeleted() {
			t.Error("the 16-minute-old unknown sandbox was not deleted")
		}
		if young.isDeleted() {
			t.Error("a sandbox younger than the start timeout and its margin was deleted")
		}
		if known.isDeleted() || otherPool.isDeleted() {
			t.Errorf("a sandbox the pool knows or one of another pool was deleted: known=%v other=%v", known.isDeleted(), otherPool.isDeleted())
		}
		if got := h.removedIDs(); !slices.Equal(got, []int64{51}) {
			t.Errorf("removed registrations %v, want only the orphan's", got)
		}
		if got := countLines(h.logs.String(), "deleted orphan sandbox"); got != 1 {
			t.Errorf("%d orphan log lines, want 1:\n%s", got, h.logs.String())
		}
	})
}

func TestOrphanCleanupLogsNothingWithoutOrphans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.addSandbox("linux", "linux-0000cccc", 3*time.Hour, true)
		h.register("linux-0000cccc", 53)
		stop := h.start()
		defer stop()

		time.Sleep(3 * orphanCleanupInterval)
		synctest.Wait()

		if calls := h.existingListCalls(); calls < 3 {
			t.Fatalf("the sandboxes were listed %d times, want a periodic listing", calls)
		}
		if strings.Contains(h.logs.String(), "orphan") {
			t.Fatalf("logs mention orphans although there is none:\n%s", h.logs.String())
		}
	})
}

func TestOrphanCleanupKeepsRunningWhileTheListenerRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.listen = func(string, int, context.Context, listener.Scaler) error { return errors.New("listener failed") }
		stop := h.start()
		defer stop()
		time.Sleep(6 * time.Minute)
		orphan := h.addSandbox("linux", "linux-0000aaaa", 20*time.Minute, true)

		time.Sleep(10 * time.Minute)
		synctest.Wait()

		if !orphan.isDeleted() {
			t.Fatal("the orphan was not deleted while the listener keeps restarting")
		}
		if calls := len(h.callTimes("linux")); calls < 3 {
			t.Fatalf("listener started %d times, the test did not exercise restarts", calls)
		}
	})
}

func TestOrphanCleanupKeepsTheSandboxOfARunnerThatHasAJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		stop := h.start()
		defer stop()
		synctest.Wait()
		busy := h.addSandbox("linux", "linux-0000aaaa", 20*time.Minute, true)
		h.register("linux-0000aaaa", 51)
		h.sandboxes.failRemoval(51, scaleset.JobStillRunningError)

		time.Sleep(orphanCleanupInterval + time.Second)
		synctest.Wait()

		if got := h.removedIDs(); !slices.Equal(got, []int64{51}) {
			t.Fatalf("removal attempts %v, want the orphan pass to have tried the orphan's registration", got)
		}
		if busy.isDeleted() {
			t.Fatal("the sandbox of a runner that GitHub says has a job was deleted")
		}
		if !strings.Contains(h.logs.String(), "runner has a job, keeping its sandbox") {
			t.Fatalf("the refusal of GitHub is not logged:\n%s", h.logs.String())
		}
	})
}

func TestOrphanCleanupKeepsTheSandboxWhenTheRegistrationCannotBeRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		stop := h.start()
		defer stop()
		synctest.Wait()
		orphan := h.addSandbox("linux", "linux-0000aaaa", 20*time.Minute, true)
		h.register("linux-0000aaaa", 51)
		h.sandboxes.failRemoval(51, errors.New("GitHub is unavailable"))

		time.Sleep(orphanCleanupInterval + time.Second)
		synctest.Wait()

		if got := h.removedIDs(); !slices.Equal(got, []int64{51}) {
			t.Fatalf("removal attempts %v, want the orphan pass to have tried the orphan's registration", got)
		}
		if orphan.isDeleted() {
			t.Fatal("the sandbox was deleted although its registration, which could not be found afterwards, was not removed")
		}
	})
}

func TestRunRetriesAdoptionWhenARegistrationLookupFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.addSandbox("linux", "linux-0000aaaa", time.Hour, true)
		h.register("linux-0000aaaa", 41)
		h.sandboxes.lookupFailures = 1
		listenedAfterListings := 0
		h.listen = func(_ string, _ int, ctx context.Context, sc listener.Scaler) error {
			listenedAfterListings = h.existingListCalls()
			if !sc.(*scaler.Pool).Knows("linux-0000aaaa") {
				t.Error("the runner is not adopted when the listener starts")
			}
			<-ctx.Done()
			return ctx.Err()
		}
		stop := h.start()
		defer stop()

		time.Sleep(10 * time.Second)
		synctest.Wait()

		if listenedAfterListings != 2 {
			t.Fatalf("the listener started after %d listings, want the retry to come first", listenedAfterListings)
		}
	})
}

func TestRunAdoptsOnlyOnceWhenTheListenerRestarts(t *testing.T) {
	delayFirstOrphanPass(t, time.Hour)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.listen = func(string, int, context.Context, listener.Scaler) error { return errors.New("listener failed") }
		stop := h.start()
		defer stop()

		time.Sleep(time.Minute)
		synctest.Wait()

		if restarts := len(h.callTimes("linux")); restarts < 4 {
			t.Fatalf("listener started %d times, the test did not exercise restarts", restarts)
		}
		if calls := h.existingListCalls(); calls != 1 {
			t.Fatalf("the sandboxes were listed %d times, want the one listing of the adoption", calls)
		}
	})
}

func delayFirstOrphanPass(t *testing.T, delay time.Duration) {
	t.Helper()
	previous := firstOrphanPassDelay
	firstOrphanPassDelay = func() time.Duration { return delay }
	t.Cleanup(func() { firstOrphanPassDelay = previous })
}

func TestAdoptionLeavesARegistrationOfAnotherScaleSetAndItsSandboxAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		foreign := h.addSandbox("linux", "linux-0000aaaa", time.Hour, true)
		h.registerIn("linux-0000aaaa", 41, h.idOf("linux")+1)
		deadForeign := h.addSandbox("linux", "linux-0000bbbb", time.Hour, false)
		h.registerIn("linux-0000bbbb", 42, h.idOf("linux")+1)
		own := h.addSandbox("linux", "linux-0000cccc", time.Hour, false)
		h.registerIn("linux-0000cccc", 43, h.idOf("linux"))
		stop := h.start()
		defer stop()

		synctest.Wait()

		if foreign.isDeleted() || deadForeign.isDeleted() {
			t.Error("the sandbox of a registration of another scale set was deleted")
		}
		if !own.isDeleted() {
			t.Error("the dead runner of this scale set was not deleted: the scale set check must not spare it")
		}
		if got := h.removedIDs(); !slices.Equal(got, []int64{43}) {
			t.Errorf("removed registrations %v, want only the one of this scale set", got)
		}
		if got := countLines(h.logs.String(), "belongs to another scale set"); got != 2 {
			t.Errorf("%d warnings about another scale set, want 2:\n%s", got, h.logs.String())
		}
	})
}

func TestOrphanCleanupLeavesARegistrationOfAnotherScaleSetAndItsSandboxAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		stop := h.start()
		defer stop()
		synctest.Wait()
		foreign := h.addSandbox("linux", "linux-0000aaaa", 20*time.Minute, true)
		h.registerIn("linux-0000aaaa", 41, h.idOf("linux")+1)

		time.Sleep(orphanCleanupInterval + time.Second)
		synctest.Wait()

		if foreign.isDeleted() || len(h.removedIDs()) != 0 {
			t.Fatalf("the sandbox or the registration of another scale set was touched: deleted=%v removed=%v", foreign.isDeleted(), h.removedIDs())
		}
		if !strings.Contains(h.logs.String(), "belongs to another scale set") {
			t.Fatalf("the pass that left it alone did not say so:\n%s", h.logs.String())
		}
	})
}

func TestRunGivesUpOnRunnersThatCannotBeExaminedAfterThreeAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		unexaminable := h.addSandbox("linux", "linux-0000aaaa", time.Hour, true)
		h.sandboxes.lookupFailures = 1000
		begin := time.Now()
		stop := h.start()
		defer stop()

		time.Sleep(10 * time.Second)
		synctest.Wait()

		if got := h.callTimes("linux"); len(got) != 1 || got[0].Sub(begin) != 3*time.Second {
			t.Fatalf("listen calls at %v after the start, want one after the third attempt (backoffs of 1s and 2s)", got)
		}
		if got := countLines(h.logs.String(), "some existing runners could not be examined"); got != 1 {
			t.Fatalf("%d warnings about the runners left unadopted, want 1:\n%s", got, h.logs.String())
		}
		if !strings.Contains(h.logs.String(), "linux-0000aaaa") {
			t.Fatalf("the warning does not name the runner:\n%s", h.logs.String())
		}
		if unexaminable.isDeleted() {
			t.Fatal("a runner that could not be examined was deleted")
		}
	})
}

func TestRunNeverGivesUpOnAFailingListing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.sandboxes.listFailures = 1000
		stop := h.start()
		defer stop()

		time.Sleep(10 * time.Minute)
		synctest.Wait()

		if got := h.callTimes("linux"); len(got) != 0 {
			t.Fatalf("the listener started at %v although the listing never succeeded", got)
		}
		if calls := h.existingListCalls(); calls < 10 {
			t.Fatalf("%d listings in 10 minutes, want the retries to go on", calls)
		}
	})
}

func TestReadyzStaysUnavailableWhileAdoptionKeepsFailing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.sandboxes.listFailures = 2
		_, get := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()

		status, body := get("/readyz")
		if status != http.StatusServiceUnavailable || !slices.Equal(notListening(body), []string{"linux"}) {
			t.Fatalf("during the adoption retries: /readyz = %d %q, want 503 naming the pool", status, body)
		}
		_, exposition := get("/metrics")
		if !strings.Contains(exposition, `sbx_gha_listener_restarts_total{pool="linux"} 1`+"\n") {
			t.Errorf("the failed adoption attempt did not count as a restart:\n%s", exposition)
		}

		time.Sleep(10 * time.Second)
		synctest.Wait()
		if status, body := get("/readyz"); status != http.StatusOK {
			t.Fatalf("once adopted and listening: /readyz = %d %q, want 200", status, body)
		}
	})
}

func TestAdoptedRunnersAreCountedAndTheirExitIsObserved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		h.addSandbox("linux", "linux-0000aaaa", time.Hour, true)
		h.register("linux-0000aaaa", 41)
		h.waitBlocker = make(chan struct{})
		_, get := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()

		_, exposition := get("/metrics")
		if !strings.Contains(exposition, `sbx_gha_pool_runners{pool="linux",state="idle"} 1`+"\n") {
			t.Errorf("the adopted runner is not counted as idle:\n%s", exposition)
		}

		close(h.waitBlocker)
		synctest.Wait()
		_, exposition = get("/metrics")
		if !strings.Contains(exposition, `sbx_gha_runner_exits_total{pool="linux",took_job="false"} 1`+"\n") {
			t.Errorf("the exit of the adopted runner was not observed:\n%s", exposition)
		}
	})
}

func TestOrphanDeletionsAreCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(4, testPool("linux", 0))
		_, get := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()
		h.addSandbox("linux", "linux-0000aaaa", 20*time.Minute, true)

		time.Sleep(orphanCleanupInterval + time.Second)
		synctest.Wait()

		_, exposition := get("/metrics")
		if !strings.Contains(exposition, `sbx_gha_orphans_deleted_total{pool="linux"} 1`+"\n") {
			t.Errorf("the orphan deletion was not counted:\n%s", exposition)
		}
	})
}
