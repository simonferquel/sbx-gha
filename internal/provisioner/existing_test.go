package provisioner

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

// fakeListedSandbox is a sandbox as List returns it: its labels are only known once it is refreshed.
type fakeListedSandbox struct {
	*fakeSandbox
	name      string
	createdAt time.Time
	labels    map[string]string
	refreshed bool
	refreshOK error
	// process is nil when the sandbox has no process with the runner tag.
	process     *fakeProcess
	running     bool
	findErr     error
	labelsAfter map[string]string
}

func (s *fakeListedSandbox) DisplayName() string  { return s.name }
func (s *fakeListedSandbox) CreatedAt() time.Time { return s.createdAt }
func (s *fakeListedSandbox) Refresh(context.Context) error {
	if s.refreshOK != nil {
		return s.refreshOK
	}
	s.refreshed = true
	return nil
}

func (s *fakeListedSandbox) Labels() map[string]string {
	if !s.refreshed {
		return nil
	}
	return s.labelsAfter
}

func (s *fakeListedSandbox) FindProcess(_ context.Context, tag string) (processHandle, bool, error) {
	if s.findErr != nil {
		return nil, false, s.findErr
	}
	if tag != runnerProcessTag || s.process == nil {
		return nil, false, nil
	}
	return s.process, s.running, nil
}

func runnerSandbox(name, pool string) *fakeListedSandbox {
	return &fakeListedSandbox{
		fakeSandbox: &fakeSandbox{id: "sb-" + name, process: &fakeProcess{}},
		name:        name,
		createdAt:   time.Now().Add(-time.Hour),
		labelsAfter: map[string]string{poolLabel: pool, runnerLabel: name},
		process:     &fakeProcess{},
		running:     true,
	}
}

func existingPool() config.Pool {
	return config.Pool{Name: "linux", JobTimeout: time.Hour}
}

func existingWith(t *testing.T, listed ...*fakeListedSandbox) ([]scaler.ExistingRunner, error) {
	t.Helper()
	api := newFakeAPI()
	for _, l := range listed {
		api.listed = append(api.listed, l)
	}
	return newProvisioner(api, Options{WaitInterval: time.Second}).Existing(context.Background(), existingPool())
}

func runnerNames(runners []scaler.ExistingRunner) []string {
	var names []string
	for _, r := range runners {
		names = append(names, r.Name)
	}
	return names
}

func TestExistingKeepsOnlyNamesOfThePoolWithBothLabels(t *testing.T) {
	good := runnerSandbox("linux-0123abcd", "linux")
	noRunnerLabel := runnerSandbox("linux-1111aaaa", "linux")
	delete(noRunnerLabel.labelsAfter, runnerLabel)
	otherRunnerLabel := runnerSandbox("linux-2222bbbb", "linux")
	otherRunnerLabel.labelsAfter[runnerLabel] = "linux-ffffffff"
	noPoolLabel := runnerSandbox("linux-3333cccc", "linux")
	delete(noPoolLabel.labelsAfter, poolLabel)
	otherPoolLabel := runnerSandbox("linux-4444dddd", "mac")
	otherPoolName := runnerSandbox("linux-gpu-5555eeee", "linux")
	longerName := runnerSandbox("linux-0123abcd-x", "linux")
	upperHex := runnerSandbox("linux-0123ABCD", "linux")
	prefixed := runnerSandbox("my-linux-0123abcd", "linux")
	unlabelled := runnerSandbox("linux-6666ffff", "linux")
	unlabelled.labelsAfter = nil
	everything := []*fakeListedSandbox{good, noRunnerLabel, otherRunnerLabel, noPoolLabel, otherPoolLabel, otherPoolName, longerName, upperHex, prefixed, unlabelled}

	found, err := existingWith(t, everything...)

	if err != nil {
		t.Fatalf("Existing: %v", err)
	}
	if got := runnerNames(found); !slices.Equal(got, []string{"linux-0123abcd"}) {
		t.Fatalf("found %v, want only the sandbox with the right name and both labels", got)
	}
	for _, s := range everything {
		if s.deleteCalls != 0 {
			t.Errorf("sandbox %s was deleted by the listing", s.name)
		}
	}
}

func TestExistingDoesNotRefreshSandboxesOfOtherNames(t *testing.T) {
	other := runnerSandbox("unrelated", "linux")

	if _, err := existingWith(t, other); err != nil {
		t.Fatalf("Existing: %v", err)
	}

	if other.refreshed {
		t.Fatal("a sandbox whose name is not a runner name was refreshed")
	}
}

func TestExistingReportsNameIDAndCreationTime(t *testing.T) {
	sb := runnerSandbox("linux-0123abcd", "linux")
	sb.createdAt = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	found, err := existingWith(t, sb)

	if err != nil || len(found) != 1 {
		t.Fatalf("Existing = %v, %v", found, err)
	}
	if found[0].EnvironmentID != "sb-linux-0123abcd" || !found[0].CreatedAt.Equal(sb.createdAt) {
		t.Fatalf("found %+v", found[0])
	}
}

func TestExistingSkipsASandboxDeletedBeforeItsRefresh(t *testing.T) {
	vanished := runnerSandbox("linux-1111aaaa", "linux")
	vanished.refreshOK = errGone
	kept := runnerSandbox("linux-2222bbbb", "linux")

	found, err := existingWith(t, vanished, kept)

	if err != nil {
		t.Fatalf("Existing: %v", err)
	}
	if got := runnerNames(found); !slices.Equal(got, []string{"linux-2222bbbb"}) {
		t.Fatalf("found %v", got)
	}
}

func TestExistingReportsTheOtherCandidatesWhenOneRefreshFails(t *testing.T) {
	broken := runnerSandbox("linux-1111aaaa", "linux")
	broken.refreshOK = errDenied
	kept := runnerSandbox("linux-2222bbbb", "linux")

	found, err := existingWith(t, broken, kept)

	if err == nil || !strings.Contains(err.Error(), "linux-1111aaaa") {
		t.Fatalf("error = %v, want it to name the failed candidate", err)
	}
	if got := runnerNames(found); !slices.Equal(got, []string{"linux-2222bbbb"}) {
		t.Fatalf("found %v, want the healthy candidate despite the error", got)
	}
}

func TestExistingLeavesOutACandidateWhoseProcessCannotBeLookedUp(t *testing.T) {
	unknown := runnerSandbox("linux-1111aaaa", "linux")
	unknown.findErr = errNetwork

	found, err := existingWith(t, unknown)

	if err == nil {
		t.Fatal("the failed process lookup was not reported")
	}
	if len(found) != 0 {
		t.Fatalf("found %v: a runner whose process state is unknown must not be reported as not running", runnerNames(found))
	}
}

func TestExistingReportsWhetherTheRunnerProcessRuns(t *testing.T) {
	runningSandbox := runnerSandbox("linux-1111aaaa", "linux")
	exited := runnerSandbox("linux-2222bbbb", "linux")
	exited.running = false
	noProcess := runnerSandbox("linux-3333cccc", "linux")
	noProcess.process = nil
	stopped := runnerSandbox("linux-4444dddd", "linux")
	stopped.findErr = errGone

	found, err := existingWith(t, runningSandbox, exited, noProcess, stopped)

	if err != nil {
		t.Fatalf("Existing: %v", err)
	}
	got := map[string]bool{}
	for _, r := range found {
		got[r.Name] = r.ProcessRunning
	}
	want := map[string]bool{"linux-1111aaaa": true, "linux-2222bbbb": false, "linux-3333cccc": false, "linux-4444dddd": false}
	if len(got) != len(want) {
		t.Fatalf("found %v, want %v", got, want)
	}
	for name, running := range want {
		if got[name] != running {
			t.Errorf("%s: process running = %v, want %v", name, got[name], running)
		}
	}
}

func TestExistingInstanceWithoutProcessCanBeDeleted(t *testing.T) {
	noProcess := runnerSandbox("linux-1111aaaa", "linux")
	noProcess.process = nil

	found, _ := existingWith(t, noProcess)

	if err := found[0].Instance.Delete(context.Background()); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if noProcess.deleteCalls != 1 {
		t.Fatalf("delete calls = %d", noProcess.deleteCalls)
	}
}

func TestExistingFailsWhenTheListingFails(t *testing.T) {
	api := newFakeAPI()
	api.listErr = errNetwork

	found, err := newProvisioner(api, Options{}).Existing(context.Background(), existingPool())

	if err == nil || len(found) != 0 {
		t.Fatalf("Existing = %v, %v", found, err)
	}
}

func TestAdoptedInstanceWaitsForTheProcessToExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sb := runnerSandbox("linux-1111aaaa", "linux")
		sb.process.script = []pollResult{running(), running(), exitedWith(0)}
		found, _ := existingWith(t, sb)
		start := time.Now()

		err := found[0].Instance.Wait(context.Background())

		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if elapsed := time.Since(start); elapsed < 2*time.Second {
			t.Fatalf("Wait returned after %v, before the process exited", elapsed)
		}
		if len(sb.process.pollTimes()) != 3 {
			t.Fatalf("polls = %d", len(sb.process.pollTimes()))
		}
	})
}

func TestAdoptedInstanceCountsItsTimeLimitFromTheAdoption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sb := runnerSandbox("linux-1111aaaa", "linux")
		sb.createdAt = time.Now().Add(-50 * time.Minute)
		found, _ := existingWith(t, sb)
		start := time.Now()

		err := found[0].Instance.Wait(context.Background())

		if err == nil || !strings.Contains(err.Error(), "time limit") {
			t.Fatalf("Wait error = %v, want the time limit", err)
		}
		if elapsed := time.Since(start); elapsed != time.Hour {
			t.Fatalf("Wait gave up after %v, want the full job timeout of 1h from the adoption", elapsed)
		}
	})
}

func TestAdoptedInstanceRestartsItsTimeLimitWhenTheJobStarts(t *testing.T) {
	sb := runnerSandbox("linux-1111aaaa", "linux")
	found, _ := existingWith(t, sb)

	if err := found[0].Instance.JobStarted(context.Background()); err != nil {
		t.Fatalf("JobStarted: %v", err)
	}

	if !slices.Equal(sb.renewals, []time.Duration{time.Hour}) {
		t.Fatalf("renewals = %v", sb.renewals)
	}
}

func TestAdoptedInstanceNeverLogsTheOutputOfTheRunner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const marker = "might-quote-the-jit-config"
		sb := runnerSandbox("linux-1111aaaa", "linux")
		sb.process.script = []pollResult{exitedWith(1)}
		sb.process.output = processOutput{Tail: []byte(marker)}
		logger, logs := newLogger()
		api := newFakeAPI()
		api.listed = []listedSandbox{sb}
		found, _ := newProvisioner(api, Options{WaitInterval: time.Second, Logger: logger}).Existing(context.Background(), existingPool())

		if err := found[0].Instance.Wait(context.Background()); err != nil {
			t.Fatalf("Wait: %v", err)
		}

		if !strings.Contains(logs.String(), "exit_code=1") {
			t.Fatalf("logs = %q, want the exit code", logs.String())
		}
		if strings.Contains(logs.String(), marker) {
			t.Fatalf("logs = %q, must not contain the output of an adopted runner", logs.String())
		}
	})
}
