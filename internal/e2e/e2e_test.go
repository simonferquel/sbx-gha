//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/actions/scaleset"
	sandbox "github.com/docker/sandbox-sdk/go"

	"github.com/simonferquel/sbx-gha/internal/config"
)

// These tests run the controller binary against the private repository e2eRepository and the Docker cloud
// sandbox service. The only things they create, and the only things they delete, are the resources of one pool
// named after the run: its scale set, its runners, its sandboxes and the workflow runs dispatched for it.
// testBudget, shutdownTimeout and cleanupTimeout add up to less than the 14 minutes of go test -timeout in the workflow:
// when go test times out it panics and runs no t.Cleanup.
const (
	runnerKit          = "docker.io/simonferquel/sbx-gha:runner-latest"
	testBudget         = 10 * time.Minute
	poolStartTimeout   = 90 * time.Second
	jobTimeLimit       = 8 * time.Minute
	settleTime         = 60 * time.Second
	shutdownTimeout    = 60 * time.Second
	cleanupTimeout     = 120 * time.Second
	runLookupTimeout   = 90 * time.Second
	runPollInterval    = 10 * time.Second
	sandboxPollPeriod  = 3 * time.Second
	defaultRunnerGroup = 1
)

type credentials struct {
	dockerUsername, dockerPAT, githubToken string
}

// sandboxDeployment is where the run's sandboxes live: SBX_GHA_E2E_SANDBOXES is cloud (the default) or local,
// and SBX_GHA_E2E_SANDBOXD_SOCKET names the socket of the local daemon when it is not at its default location.
type sandboxDeployment struct {
	local  bool
	socket string
}

func deploymentFromEnv(t *testing.T) sandboxDeployment {
	t.Helper()
	deployment := sandboxDeployment{socket: os.Getenv("SBX_GHA_E2E_SANDBOXD_SOCKET")}
	switch value := os.Getenv("SBX_GHA_E2E_SANDBOXES"); value {
	case "", config.DeploymentCloud:
	case config.DeploymentLocal:
		deployment.local = true
	default:
		t.Fatalf("SBX_GHA_E2E_SANDBOXES must be cloud or local, got %q", value)
	}
	if deployment.socket != "" && !deployment.local {
		t.Fatal("SBX_GHA_E2E_SANDBOXD_SOCKET is only used with SBX_GHA_E2E_SANDBOXES=local")
	}
	return deployment
}

func (d sandboxDeployment) client(t *testing.T, creds credentials) *sandbox.Client {
	t.Helper()
	if !d.local {
		client, err := sandbox.NewCloudClient(sandbox.PATAuth(creds.dockerUsername, creds.dockerPAT))
		if err != nil {
			t.Fatalf("NewCloudClient: %v", err)
		}
		return client
	}
	var options []sandbox.LocalOption
	if d.socket != "" {
		options = append(options, sandbox.WithLocalSocketPath(d.socket))
	}
	client, err := sandbox.NewLocalClient(options...)
	if err != nil {
		t.Fatalf("NewLocalClient: %v", err)
	}
	return client
}

// jobWorkflow is the workflow the test dispatches. A local sandbox of sbx 0.57.0 has no Docker engine, so
// it gets the job without the steps that need one.
func (d sandboxDeployment) jobWorkflow() string {
	if d.local {
		return "job-local.yml"
	}
	return "job.yml"
}

// actionSteps are the steps of the job workflow that use actions and run when the job is dispatched with them.
func (d sandboxDeployment) actionSteps() []string {
	if d.local {
		return actionStepsWithoutDocker
	}
	return append(slices.Clone(actionStepsWithoutDocker), "Run a container action")
}

// poolPrefix keeps the pools, scale sets and runner names of a cloud run and of a local run of the same CI run apart.
func (d sandboxDeployment) poolPrefix() string {
	if d.local {
		return "e2e-local-"
	}
	return "e2e-"
}

// configSection is the sandboxes section of the controller configuration.
func (d sandboxDeployment) configSection() string {
	if !d.local {
		return ""
	}
	section := "sandboxes:\n  deployment: local\n"
	if d.socket != "" {
		section += "  socket: " + d.socket + "\n"
	}
	return section
}

func credentialsOrSkip(t *testing.T, deployment sandboxDeployment) credentials {
	t.Helper()
	creds := credentials{
		dockerUsername: os.Getenv("SBX_GHA_DOCKER_USERNAME"),
		dockerPAT:      os.Getenv("SBX_GHA_DOCKER_PAT"),
		githubToken:    os.Getenv("SBX_GHA_GITHUB_TOKEN"),
	}
	if deployment.local {
		if creds.githubToken == "" {
			t.Skip("SBX_GHA_GITHUB_TOKEN must be set")
		}
		return creds
	}
	if creds.dockerUsername == "" || creds.dockerPAT == "" || creds.githubToken == "" {
		t.Skip("SBX_GHA_DOCKER_USERNAME, SBX_GHA_DOCKER_PAT and SBX_GHA_GITHUB_TOKEN must all be set")
	}
	return creds
}

// runID identifies the run: the CI run and attempt, SBX_GHA_E2E_RUN_ID for a manual cleanup, or the time.
func runID(t *testing.T, cleaning bool) string {
	t.Helper()
	if id := os.Getenv("GITHUB_RUN_ID"); id != "" {
		return id + "-" + os.Getenv("GITHUB_RUN_ATTEMPT")
	}
	if id := os.Getenv("SBX_GHA_E2E_RUN_ID"); id != "" {
		return id
	}
	if cleaning {
		t.Skip("neither GITHUB_RUN_ID nor SBX_GHA_E2E_RUN_ID is set: there is no run to clean up")
	}
	return fmt.Sprintf("local-%d", time.Now().Unix())
}

type harness struct {
	t          *testing.T
	creds      credentials
	deployment sandboxDeployment
	pool       string
	github     *githubAPI
	sandboxes  *poolSandboxes
}

func newHarness(t *testing.T, cleaning bool) *harness {
	t.Helper()
	deployment := deploymentFromEnv(t)
	creds := credentialsOrSkip(t, deployment)
	pool := deployment.poolPrefix() + runID(t, cleaning)
	if len(pool) > config.MaxPoolNameLength {
		t.Fatalf("pool name %q is longer than %d characters", pool, config.MaxPoolNameLength)
	}
	t.Logf("pool: %s", pool)
	return &harness{t: t, creds: creds, deployment: deployment, pool: pool, github: newGitHubAPI(creds.githubToken, deployment.jobWorkflow()), sandboxes: newPoolSandboxes(deployment.client(t, creds), pool, deployment.local)}
}

func (h *harness) in(t *testing.T) *harness {
	scoped := *h
	scoped.t = t
	return &scoped
}

func (h *harness) runnerNamePattern() *regexp.Regexp {
	return regexp.MustCompile("^" + regexp.QuoteMeta(h.pool) + "-[0-9a-f]{8}$")
}

func (h *harness) markerPrefix() string { return h.pool + "-" }

// cleanup removes what the run created. Every step runs, whatever the others returned.
func (h *harness) cleanup(ctx context.Context) error {
	return errors.Join(h.cancelRuns(ctx), h.deleteSandboxes(ctx), h.removeRunners(ctx), h.deleteScaleSet(ctx))
}

func (h *harness) cancelRuns(ctx context.Context) error {
	runs, err := h.github.listRuns(ctx)
	if err != nil {
		return fmt.Errorf("cleanup: listing workflow runs: %w", err)
	}
	var failures []error
	for _, run := range runs {
		if run.Status == "completed" || !strings.HasPrefix(run.Title, h.markerPrefix()) {
			continue
		}
		h.t.Logf("cleanup: cancelling workflow run %d (%s)", run.ID, run.Title)
		if err := h.github.cancelRun(ctx, run.ID); err != nil {
			failures = append(failures, fmt.Errorf("cleanup: %w", err))
		}
	}
	return errors.Join(failures...)
}

func (h *harness) deleteSandboxes(ctx context.Context) error {
	deleted, err := h.sandboxes.deleteAll(ctx)
	for _, name := range deleted {
		h.t.Logf("cleanup: deleted sandbox %s", name)
	}
	if err != nil {
		return fmt.Errorf("cleanup: %w", err)
	}
	return nil
}

func (h *harness) removeRunners(ctx context.Context) error {
	runners, err := h.github.listRunners(ctx)
	if err != nil {
		return fmt.Errorf("cleanup: listing runners: %w", err)
	}
	pattern := h.runnerNamePattern()
	var failures []error
	for _, runner := range runners {
		if !pattern.MatchString(runner.Name) {
			continue
		}
		h.t.Logf("cleanup: removing runner %s", runner.Name)
		if err := h.github.deleteRunner(ctx, runner.ID); err != nil {
			failures = append(failures, fmt.Errorf("cleanup: %w", err))
		}
	}
	return errors.Join(failures...)
}

func (h *harness) scaleSetClient() (*scaleset.Client, error) {
	return scaleset.NewClientWithPersonalAccessToken(scaleset.NewClientWithPersonalAccessTokenConfig{
		GitHubConfigURL:     e2eRepoURL,
		PersonalAccessToken: h.creds.githubToken,
		SystemInfo:          scaleset.SystemInfo{System: "sbx-gha", Subsystem: "e2e-test"},
	})
}

func (h *harness) deleteScaleSet(ctx context.Context) error {
	client, err := h.scaleSetClient()
	if err != nil {
		return fmt.Errorf("cleanup: scale set client: %w", err)
	}
	found, err := client.GetRunnerScaleSet(ctx, defaultRunnerGroup, h.pool)
	if err != nil {
		return fmt.Errorf("cleanup: looking up scale set %s: %w", h.pool, err)
	}
	if found == nil {
		return nil
	}
	h.t.Logf("cleanup: deleting scale set %s (%d)", h.pool, found.ID)
	if err := client.DeleteRunnerScaleSet(ctx, found.ID); err != nil {
		return fmt.Errorf("cleanup: deleting scale set %s: %w", h.pool, err)
	}
	return nil
}

func (h *harness) runCleanup() {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	if err := h.cleanup(ctx); err != nil {
		h.t.Errorf("%v", err)
		return
	}
	if left := h.leftovers(ctx); len(left) > 0 {
		h.t.Errorf("cleanup left resources of the pool: %s", strings.Join(left, "; "))
	}
}

// leftovers describes what is still there of the pool: sandboxes, runner registrations and the scale set.
// The service can take a moment to report a deleted sandbox, so the sandboxes are read until they are gone.
func (h *harness) leftovers(ctx context.Context) []string {
	var left []string
	for {
		names, err := h.sandboxes.names(ctx)
		if err != nil {
			left = append(left, fmt.Sprintf("sandboxes could not be listed: %v", err))
			break
		}
		if len(names) == 0 {
			break
		}
		if !pause(ctx, sandboxPollPeriod) {
			left = append(left, fmt.Sprintf("sandboxes %v", names))
			break
		}
	}
	runners, err := h.github.listRunners(ctx)
	if err != nil {
		left = append(left, fmt.Sprintf("runners could not be listed: %v", err))
	}
	pattern := h.runnerNamePattern()
	for _, runner := range runners {
		if pattern.MatchString(runner.Name) {
			left = append(left, "runner "+runner.Name)
		}
	}
	client, err := h.scaleSetClient()
	if err != nil {
		return append(left, fmt.Sprintf("scale set client: %v", err))
	}
	found, err := client.GetRunnerScaleSet(ctx, defaultRunnerGroup, h.pool)
	if err != nil {
		return append(left, fmt.Sprintf("scale set could not be looked up: %v", err))
	}
	if found != nil {
		left = append(left, fmt.Sprintf("scale set %s (%d)", h.pool, found.ID))
	}
	return left
}

func controllerBinary(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("SBX_GHA_E2E_BINARY"); path != "" {
		return path
	}
	path := filepath.Join(t.TempDir(), "sbx-gha")
	build := exec.Command("go", "build", "-o", path, "github.com/simonferquel/sbx-gha/cmd/sbx-gha")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the controller: %v\n%s", err, output)
	}
	return path
}

// controllerSettings are the parts of the configuration that differ between scenarios.
type controllerSettings struct {
	minRunners    int
	listenAddress string
}

func writeConfig(t *testing.T, deployment sandboxDeployment, pool string, settings controllerSettings) string {
	t.Helper()
	controllerSection := ""
	if settings.listenAddress != "" {
		controllerSection = fmt.Sprintf("controller:\n  listenAddress: %s\n", settings.listenAddress)
	}
	content := fmt.Sprintf(`github:
  url: %s
%s%spools:
  - name: %s
    kits:
      - %s
    size: small
    minRunners: %d
    maxRunners: 2
    jobTimeout: 10m
`, e2eRepoURL, controllerSection, deployment.configSection(), pool, runnerKit, settings.minRunners)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing the configuration: %v", err)
	}
	return path
}

// actionStepsWithoutDocker are the steps that use actions and need no Docker engine.
var actionStepsWithoutDocker = []string{
	"Check out the repository",
	"Show the checkout",
	"Set up Go",
	"Run Go",
	"Cache a directory",
	"Write the probe files",
	"Post Cache a directory",
	"Upload an artifact",
}

type finishedJob struct {
	run         workflowRun
	runnerName  string
	completedAt time.Time
	steps       []JobStep
}

// runJobs dispatches one job per marker at the same time and waits for all of them to complete successfully.
// With withActions the jobs also run the steps that use actions.
func (h *harness) runJobs(ctx context.Context, withActions bool, markers ...string) ([]finishedJob, error) {
	for _, marker := range markers {
		if err := h.github.dispatch(ctx, h.pool, marker, withActions); err != nil {
			return nil, err
		}
		h.t.Logf("dispatched a job with marker %s", marker)
	}
	finished := make([]finishedJob, 0, len(markers))
	waitCtx, cancel := context.WithTimeout(ctx, jobTimeLimit)
	defer cancel()
	for _, marker := range markers {
		run, err := h.awaitRun(waitCtx, marker)
		if err != nil {
			return nil, err
		}
		completedAt := time.Now()
		jobs, err := h.github.jobs(ctx, run.ID)
		if err != nil {
			return nil, err
		}
		if withActions {
			h.logSteps(jobs)
		}
		if run.Conclusion != "success" {
			h.logFailedJobs(ctx, run, jobs)
			return nil, fmt.Errorf("workflow run %d (%s) concluded %q", run.ID, marker, run.Conclusion)
		}
		if len(jobs) != 1 {
			return nil, fmt.Errorf("workflow run %d has %d jobs, want 1", run.ID, len(jobs))
		}
		finished = append(finished, finishedJob{run: run, runnerName: jobs[0].RunnerName, completedAt: completedAt, steps: jobs[0].Steps})
		h.t.Logf("workflow run %d (%s) succeeded on runner %s", run.ID, marker, jobs[0].RunnerName)
	}
	return finished, nil
}

func (h *harness) logSteps(jobs []workflowJob) {
	for _, job := range jobs {
		for _, step := range job.Steps {
			h.t.Logf("job %s: step %q: %s", job.Name, step.Name, step.Conclusion)
		}
	}
}

func (h *harness) awaitRun(ctx context.Context, marker string) (workflowRun, error) {
	lookup, cancel := context.WithTimeout(ctx, runLookupTimeout)
	defer cancel()
	var run workflowRun
	for {
		found, ok, err := h.github.findRun(lookup, marker)
		if err != nil {
			return workflowRun{}, err
		}
		if ok {
			run = found
			break
		}
		if !pause(lookup, 5*time.Second) {
			return workflowRun{}, fmt.Errorf("no workflow run with marker %s appeared", marker)
		}
	}
	lastStatus := ""
	for {
		current, err := h.github.run(ctx, run.ID)
		if err != nil {
			return workflowRun{}, err
		}
		if current.Status != lastStatus {
			h.t.Logf("workflow run %d (%s): %s", run.ID, marker, current.Status)
			lastStatus = current.Status
		}
		if current.Status == "completed" {
			return current, nil
		}
		if !pause(ctx, runPollInterval) {
			return workflowRun{}, fmt.Errorf("workflow run %d (%s) did not complete within %v: last status %s", run.ID, marker, jobTimeLimit, current.Status)
		}
	}
}

func (h *harness) logFailedJobs(ctx context.Context, run workflowRun, jobs []workflowJob) {
	for _, job := range jobs {
		if job.Conclusion == "success" {
			continue
		}
		tail, err := h.github.jobLogTail(ctx, job.ID, 60)
		if err != nil {
			h.t.Logf("job %q of run %d: status %s, conclusion %q, no log: %v", job.Name, run.ID, job.Status, job.Conclusion, err)
			continue
		}
		h.t.Logf("job %q of run %d: status %s, conclusion %q, log tail:\n%s", job.Name, run.ID, job.Status, job.Conclusion, tail)
	}
}

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

func startedRunners(events []Event) []string {
	var names []string
	for _, event := range events {
		if event.RunnerStarted() {
			names = append(names, event.Attrs["runner"])
		}
	}
	return names
}

// checkRunners requires the runners the controller started after offset to be exactly the runners that ran the jobs.
func checkRunners(t *testing.T, ctl *controllerProcess, offset int, jobs []finishedJob) {
	t.Helper()
	started := startedRunners(ctl.events.since(offset))
	var ran []string
	for _, job := range jobs {
		ran = append(ran, job.runnerName)
	}
	slices.Sort(started)
	slices.Sort(ran)
	if !slices.Equal(started, ran) {
		t.Errorf("the controller started runners %v, the jobs ran on %v", started, ran)
	}
	if len(jobs) > 1 && len(slices.Compact(slices.Clone(ran))) != len(ran) {
		t.Errorf("the jobs did not run on distinct runners: %v", ran)
	}
}

func (h *harness) checkRunnersGone(ctx context.Context, ctl *controllerProcess, offset int, jobs []finishedJob) {
	t := h.t
	t.Helper()
	for _, job := range jobs {
		if _, err := ctl.waitForEvent(ctx, offset, settleTime, func(e Event) bool {
			return e.Message == "runner exited" && e.Attrs["runner"] == job.runnerName && e.Attrs["tookJob"] == "true"
		}, nil); err != nil {
			t.Errorf("runner %s: no exit after its job: %v", job.runnerName, err)
		}
		if err := h.waitSandboxGone(ctx, job.runnerName, settleTime); err != nil {
			t.Error(err)
		}
	}
	last := slices.MaxFunc(jobs, func(a, b finishedJob) int { return a.completedAt.Compare(b.completedAt) })
	if !pause(ctx, time.Until(last.completedAt.Add(settleTime))) {
		t.Fatalf("the test ran out of time before the sandbox check: %v", ctx.Err())
	}
	names, err := h.sandboxes.names(ctx)
	if err != nil {
		t.Fatalf("listing the sandboxes of the pool: %v", err)
	}
	if len(names) > 0 {
		t.Errorf("sandboxes of the pool remain %v after the jobs completed: %v", settleTime, names)
	}
}

func (h *harness) waitSandboxGone(ctx context.Context, name string, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		exists, err := h.sandboxes.exists(waitCtx, name)
		if err == nil && !exists {
			return nil
		}
		if !pause(waitCtx, sandboxPollPeriod) {
			if err != nil {
				return fmt.Errorf("looking up sandbox %s did not succeed within %v of its job completing: %w", name, timeout, err)
			}
			return fmt.Errorf("the sandbox %s still exists %v after its job completed", name, timeout)
		}
	}
}

func TestEndToEnd(t *testing.T) {
	h := newHarness(t, false)
	binary := controllerBinary(t)
	configPath := writeConfig(t, h.deployment, h.pool, controllerSettings{})
	t.Cleanup(h.runCleanup)

	ctx, cancel := context.WithTimeout(t.Context(), testBudget)
	defer cancel()

	ctl := startController(t, binary, configPath)
	started, err := awaitPoolStarted(ctx, ctl, h.pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the pool started with scale set %s", started.Attrs["scaleSetID"])

	if !t.Run("one job", func(t *testing.T) {
		h := h.in(t)
		offset := ctl.events.len()
		jobs, err := h.runJobs(ctx, true, h.pool+"-single")
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckSteps(jobs[0].steps, h.deployment.actionSteps()); err != nil {
			t.Error(err)
		}
		checkRunners(t, ctl, offset, jobs)
		h.checkRunnersGone(ctx, ctl, offset, jobs)
		checkRunners(t, ctl, offset, jobs)
	}) {
		return
	}

	if !t.Run("two jobs at once", func(t *testing.T) {
		h := h.in(t)
		offset := ctl.events.len()
		jobs, err := h.runJobs(ctx, false, h.pool+"-pair-1", h.pool+"-pair-2")
		if err != nil {
			t.Fatal(err)
		}
		checkRunners(t, ctl, offset, jobs)
		h.checkRunnersGone(ctx, ctl, offset, jobs)
		checkRunners(t, ctl, offset, jobs)
	}) {
		return
	}

	if err := ctl.stop(shutdownTimeout); err != nil {
		t.Fatalf("shutting down the controller: %v", err)
	}

	t.Run("restart", func(t *testing.T) {
		runRestartScenario(ctx, t, h.in(t), binary)
	})
}

func TestEndToEndCleanup(t *testing.T) {
	h := newHarness(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), cleanupTimeout)
	defer cancel()
	if err := h.cleanup(ctx); err != nil {
		t.Errorf("%v", err)
	}
}
