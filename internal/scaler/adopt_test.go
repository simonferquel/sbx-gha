package scaler

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/actions/scaleset"
)

const adoptedRunnerID = 100

func adoptRunner(t *testing.T, h *harness, name string) *fakeInstance {
	t.Helper()
	instance := &fakeInstance{name: name, events: h.events, exited: make(chan struct{})}
	h.gh.names[adoptedRunnerID] = name
	if err := h.pool.Adopt(name, adoptedRunnerID, instance); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	return instance
}

func TestAdoptedIdleRunnerCountsTowardTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(1, 3))
		adoptRunner(t, h, "linux-0000aaaa")

		h.mustScale(assigned(0))

		if got := h.started(); len(got) != 0 {
			t.Fatalf("started %v, want no new runner next to the adopted one", got)
		}
	})
}

func TestJobStartedMessageMarksAdoptedRunnerBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 3))
		adoptRunner(t, h, "linux-0000aaaa")

		h.mustScale(jobStarted("linux-0000aaaa"))
		h.mustScale(assigned(0))

		if got := h.jobReports(); !slices.Equal(got, []string{"linux-0000aaaa"}) {
			t.Fatalf("job reports = %v, want the adopted runner", got)
		}
		if got := h.removed(); len(got) != 0 {
			t.Fatalf("removed %v, want the busy adopted runner kept", got)
		}
	})
}

func TestAdoptedRunnerExitIsCleanedUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 3))
		instance := adoptRunner(t, h, "linux-0000aaaa")

		instance.exit()
		synctest.Wait()

		if got := h.deleted(); !slices.Equal(got, []string{"linux-0000aaaa"}) {
			t.Fatalf("deleted %v, want the adopted runner", got)
		}
		if got := h.removed(); !slices.Equal(got, []string{"linux-0000aaaa"}) {
			t.Fatalf("removed registrations %v, want the adopted runner", got)
		}
		if h.pool.Knows("linux-0000aaaa") {
			t.Fatal("pool still knows the runner after its exit")
		}
	})
}

func TestAdoptedIdleRunnerCanBeScaledDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 3))
		adoptRunner(t, h, "linux-0000aaaa")

		h.mustScale(assigned(0))

		if got := h.events.all(); !slices.Equal(got, []string{"remove:linux-0000aaaa", "delete:linux-0000aaaa"}) {
			t.Fatalf("events = %v, want registration removal then deletion", got)
		}
	})
}

func TestAdoptIsRefusedAfterShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 3))
		if err := h.pool.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		err := h.pool.Adopt("linux-0000aaaa", adoptedRunnerID, &fakeInstance{events: h.events, exited: make(chan struct{})})

		if !errors.Is(err, ErrShutdown) {
			t.Fatalf("Adopt error = %v, want ErrShutdown", err)
		}
		if h.pool.Knows("linux-0000aaaa") {
			t.Fatal("pool knows a runner whose adoption was refused")
		}
	})
}

func TestAdoptIsRefusedForAKnownName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 3))
		first := adoptRunner(t, h, "linux-0000aaaa")

		err := h.pool.Adopt("linux-0000aaaa", 101, &fakeInstance{name: "other", events: h.events, exited: make(chan struct{})})
		first.exit()
		synctest.Wait()

		if err == nil {
			t.Fatal("Adopt accepted a name the pool already has")
		}
		if got := h.deleted(); !slices.Equal(got, []string{"linux-0000aaaa"}) {
			t.Fatalf("deleted %v, want only the first instance", got)
		}
	})
}

func TestKnowsRunnerWhileItsStartIsInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t, linuxPool(0, 3))
		h.prov.gate = gate

		h.mustScale(assigned(1))

		names := h.started()
		if len(names) != 1 {
			t.Fatalf("started %v, want one start in flight", names)
		}
		if !h.pool.Knows(names[0]) {
			t.Fatal("pool does not know the runner whose start is in flight")
		}
		if h.pool.Knows("linux-ffffffff") {
			t.Fatal("pool knows a runner it never had")
		}
		close(gate)
		synctest.Wait()
	})
}

func TestAdoptedRunnerThatIsRunningAJobSurvivesScaleDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, linuxPool(0, 3))
		h.gh.removeErr = func(int) error { return scaleset.JobStillRunningError }
		adoptRunner(t, h, "linux-0000aaaa")

		h.mustScale(assigned(0))

		if got := h.removed(); !slices.Equal(got, []string{"linux-0000aaaa"}) {
			t.Fatalf("removal attempts %v, want GitHub to have been asked once", got)
		}
		if got := h.deleted(); len(got) != 0 {
			t.Fatalf("deleted %v, want the runner that GitHub says has a job kept", got)
		}
		if got := h.jobReports(); !slices.Equal(got, []string{"linux-0000aaaa"}) {
			t.Fatalf("job reports = %v, want the runner marked busy", got)
		}
		if !h.pool.Knows("linux-0000aaaa") {
			t.Fatal("pool forgot the runner")
		}
	})
}
