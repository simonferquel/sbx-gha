package provisioner

import (
	"context"
	"errors"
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
	refreshed bool
	refreshes int
	findCalls int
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
	s.refreshes++
	if s.refreshOK != nil {
		return s.refreshOK
	}
	s.refreshed = true
	return nil
}

func (s *fakeListedSandbox) Markers() map[string]string {
	if !s.refreshed {
		return nil
	}
	return s.labelsAfter
}

func (s *fakeListedSandbox) FindProcess(_ context.Context, tag string) (processHandle, bool, error) {
	s.findCalls++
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
	return existingConfigured(t, Options{}, nil, listed...)
}

func existingConfigured(t *testing.T, opts Options, skip func(string) bool, listed ...*fakeListedSandbox) ([]scaler.ExistingRunner, error) {
	t.Helper()
	api := newFakeAPI()
	for _, l := range listed {
		api.listed = append(api.listed, l)
	}
	opts.WaitInterval = time.Second
	return newProvisioner(api, opts).Existing(context.Background(), existingPool(), skip)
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

	found, err := newProvisioner(api, Options{}).Existing(context.Background(), existingPool(), nil)

	if !errors.Is(err, scaler.ErrListing) || len(found) != 0 {
		t.Fatalf("Existing = %v, %v, want an error wrapping scaler.ErrListing", found, err)
	}
}

func TestExistingFailureOnACandidateIsNotAListingFailure(t *testing.T) {
	broken := runnerSandbox("linux-1111aaaa", "linux")
	broken.refreshOK = errDenied

	_, err := existingWith(t, broken)

	if err == nil || errors.Is(err, scaler.ErrListing) {
		t.Fatalf("error = %v, want a candidate error that is not a listing failure", err)
	}
}

func TestExistingWithAnInstallationRequiresTheMatchingLabel(t *testing.T) {
	matching := runnerSandbox("linux-1111aaaa", "linux")
	matching.labelsAfter[installationLabel] = "inst-1"
	missing := runnerSandbox("linux-2222bbbb", "linux")
	other := runnerSandbox("linux-3333cccc", "linux")
	other.labelsAfter[installationLabel] = "inst-2"
	everything := []*fakeListedSandbox{matching, missing, other}

	found, err := existingConfigured(t, Options{Installation: "inst-1"}, nil, everything...)

	if err != nil {
		t.Fatalf("Existing: %v", err)
	}
	if got := runnerNames(found); !slices.Equal(got, []string{"linux-1111aaaa"}) {
		t.Fatalf("found %v, want only the sandbox of this installation", got)
	}
	for _, s := range everything {
		if s.deleteCalls != 0 {
			t.Errorf("sandbox %s was deleted by the listing", s.name)
		}
	}
}

func TestExistingWithoutAnInstallationIgnoresTheInstallationLabel(t *testing.T) {
	labelled := runnerSandbox("linux-1111aaaa", "linux")
	labelled.labelsAfter[installationLabel] = "inst-2"
	unlabelled := runnerSandbox("linux-2222bbbb", "linux")

	found, err := existingWith(t, labelled, unlabelled)

	if err != nil || len(found) != 2 {
		t.Fatalf("Existing = %v, %v", runnerNames(found), err)
	}
}

func TestExistingMakesNoRequestForASkippedName(t *testing.T) {
	skipped := runnerSandbox("linux-1111aaaa", "linux")
	kept := runnerSandbox("linux-2222bbbb", "linux")

	found, err := existingConfigured(t, Options{}, func(name string) bool { return name == "linux-1111aaaa" }, skipped, kept)

	if err != nil {
		t.Fatalf("Existing: %v", err)
	}
	if got := runnerNames(found); !slices.Equal(got, []string{"linux-2222bbbb"}) {
		t.Fatalf("found %v", got)
	}
	if skipped.refreshes != 0 || skipped.findCalls != 0 {
		t.Fatalf("the skipped sandbox was refreshed %d times and had its process looked up %d times", skipped.refreshes, skipped.findCalls)
	}
	if kept.refreshes != 1 || kept.findCalls != 1 {
		t.Fatalf("the other sandbox was refreshed %d times and had its process looked up %d times, want once each", kept.refreshes, kept.findCalls)
	}
}

func TestExistingTakesAPoolNameWithRegexMetacharactersLiterally(t *testing.T) {
	literal := runnerSandbox("ci.x86+-1a2b3c4d", "ci.x86+")
	nearMiss := runnerSandbox("ciyx86-1a2b3c4d", "ci.x86+")
	api := newFakeAPI()
	api.listed = []listedSandbox{literal, nearMiss}

	found, err := newProvisioner(api, Options{}).Existing(context.Background(), config.Pool{Name: "ci.x86+"}, nil)

	if err != nil {
		t.Fatalf("Existing: %v", err)
	}
	if got := runnerNames(found); !slices.Equal(got, []string{"ci.x86+-1a2b3c4d"}) {
		t.Fatalf("found %v, want only the sandbox whose name is the pool name followed by a suffix", got)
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

func TestAdoptedInstanceCountsItsTimeLimit(t *testing.T) {
	tests := []struct {
		name      string
		createdAt func() time.Time
		wantAfter time.Duration
	}{
		{"from the adoption for a recent sandbox", func() time.Time { return time.Now().Add(-50 * time.Minute) }, time.Hour},
		{"from the adoption for a sandbox created at the instant of adoption", time.Now, time.Hour},
		{"from a job timeout after the creation for an old sandbox", func() time.Time { return time.Now().Add(-90 * time.Minute) }, 30 * time.Minute},
		{"from the adoption when the creation is unknown", func() time.Time { return time.Time{} }, time.Hour},
		{"at once for a sandbox older than two job timeouts", func() time.Time { return time.Now().Add(-3 * time.Hour) }, 0},
		{"at once for a sandbox of exactly two job timeouts", func() time.Time { return time.Now().Add(-2 * time.Hour) }, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sb := runnerSandbox("linux-1111aaaa", "linux")
				sb.createdAt = tt.createdAt()
				found, _ := existingWith(t, sb)
				start := time.Now()

				err := found[0].Instance.Wait(context.Background())

				if err == nil || !strings.Contains(err.Error(), "time limit") {
					t.Fatalf("Wait error = %v, want the time limit", err)
				}
				if elapsed := time.Since(start); elapsed != tt.wantAfter {
					t.Fatalf("Wait gave up after %v, want %v", elapsed, tt.wantAfter)
				}
				if polls := len(sb.process.pollTimes()); tt.wantAfter == 0 && polls != 0 {
					t.Fatalf("polled the process %d times, want the time limit to end the wait first", polls)
				}
			})
		})
	}
}

func TestAdoptedInstanceOverItsTimeLimitIsDeletedByThePool(t *testing.T) {
	sb := runnerSandbox("linux-1111aaaa", "linux")
	sb.createdAt = time.Now().Add(-5 * time.Hour)
	found, _ := existingWith(t, sb)

	err := found[0].Instance.Wait(context.Background())
	if err == nil {
		t.Fatal("Wait = nil, want the time limit")
	}
	if err := found[0].Instance.Delete(context.Background()); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if sb.deleteCalls != 1 {
		t.Fatalf("deleteCalls = %d, want 1", sb.deleteCalls)
	}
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

func TestAdoptedInstanceWithoutSandboxDeadlineRestartsItsTimeLimitWithoutRenewing(t *testing.T) {
	sb := runnerSandbox("linux-1111aaaa", "linux")
	found, _ := existingConfigured(t, Options{WithoutSandboxDeadline: true}, nil, sb)

	if err := found[0].Instance.JobStarted(context.Background()); err != nil {
		t.Fatalf("JobStarted: %v", err)
	}

	if len(sb.renewals) != 0 {
		t.Fatalf("renewals = %v, want none", sb.renewals)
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
		found, _ := newProvisioner(api, Options{WaitInterval: time.Second, Logger: logger}).Existing(context.Background(), existingPool(), nil)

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
