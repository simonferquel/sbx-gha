//go:build cloud

package provisioner_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/provisioner"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

// These tests run against the real sandbox service with the account of DOCKERHUB_USERNAME and
// DOCKERHUB_TOKEN, which has many other sandboxes. They only create, and only delete, sandboxes whose
// display name starts with testSandboxPrefix and whose pool label is testPoolName.
const (
	testSandboxPrefix = "sbx-gha-test-"
	testPoolName      = "cloud-test"
	shellKit          = "docker.io/sbx/shell:latest"
	longRunner        = "sleep 600"
)

func cloudClient(t *testing.T) *sandbox.Client {
	t.Helper()
	username, token := os.Getenv("DOCKERHUB_USERNAME"), os.Getenv("DOCKERHUB_TOKEN")
	if username == "" || token == "" {
		t.Skip("DOCKERHUB_USERNAME and DOCKERHUB_TOKEN are not set")
	}
	client, err := sandbox.NewCloudClient(sandbox.PATAuth(username, token))
	if err != nil {
		t.Fatalf("NewCloudClient: %v", err)
	}
	return client
}

var runLabel = sync.OnceValue(func() string {
	if id := os.Getenv("GITHUB_RUN_ID"); id != "" {
		return id + "-" + os.Getenv("GITHUB_RUN_ATTEMPT")
	}
	return fmt.Sprintf("local-%d", time.Now().Unix())
})

// sweptPrefix is the display name prefix of the sandboxes a cleanup may delete: those of the CI run
// that executes it, and anywhere else those of any test run.
func sweptPrefix() string {
	if os.Getenv("GITHUB_RUN_ID") != "" {
		return testSandboxPrefix + runLabel() + "-"
	}
	return testSandboxPrefix
}

// deleteIfTestSandbox deletes the sandbox only when it is the creation of a cloud test: the display
// name is checked by the caller, and the labels, which a listing does not return, are read here.
func deleteIfTestSandbox(ctx context.Context, found *sandbox.Sandbox) error {
	if err := found.Refresh(ctx); errors.Is(err, sandbox.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if found.Info().Labels["sbx-gha-pool"] != testPoolName {
		return fmt.Errorf("sandbox %s does not carry the label sbx-gha-pool=%s, it is not deleted", found.DisplayName(), testPoolName)
	}
	return found.Delete(ctx)
}

func fakeJITConfig(t *testing.T) string {
	t.Helper()
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	return "fake-jit-" + hex.EncodeToString(random)
}

func deleteByName(ctx context.Context, client *sandbox.Client, name string) error {
	found, err := client.Sandboxes.GetByDisplayName(ctx, name)
	if errors.Is(err, sandbox.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return deleteIfTestSandbox(ctx, found)
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

type cloudCase struct {
	t        *testing.T
	client   *sandbox.Client
	name     string
	jit      string
	provider *provisioner.Provisioner
	request  scaler.StartRequest
}

func newCloudCase(t *testing.T, caseName string, jobTimeout time.Duration, runnerShell string) *cloudCase {
	t.Helper()
	c := &cloudCase{t: t, client: cloudClient(t), name: testSandboxPrefix + runLabel() + "-" + caseName, jit: fakeJITConfig(t)}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
		defer cancel()
		if err := deleteByName(ctx, c.client, c.name); err != nil {
			t.Errorf("cleanup of %s: %v", c.name, err)
		}
	})
	c.provider = provisioner.New(c.client, provisioner.Options{
		RunnerCommand: []string{"sh", "-c", runnerShell},
		RunnerDir:     "/tmp",
		WaitInterval:  2 * time.Second,
		Logger:        slog.New(slog.NewTextHandler(testWriter{t}, nil)),
	})
	c.request = scaler.StartRequest{
		Name:      c.name,
		JITConfig: c.jit,
		Pool:      config.Pool{Name: testPoolName, Kits: []config.Kit{{Ref: shellKit}}, Size: "micro", JobTimeout: jobTimeout},
	}
	return c
}

func (c *cloudCase) start(ctx context.Context) scaler.Instance {
	c.t.Helper()
	instance, err := c.provider.Start(ctx, c.request)
	if err != nil {
		c.t.Fatalf("Start: %v", err)
	}
	return instance
}

func (c *cloudCase) sandbox(ctx context.Context) *sandbox.Sandbox {
	c.t.Helper()
	found, err := c.client.Sandboxes.GetByDisplayName(ctx, c.name)
	if err != nil {
		c.t.Fatalf("GetByDisplayName(%s): %v", c.name, err)
	}
	return found
}

func (c *cloudCase) exists(ctx context.Context) bool {
	c.t.Helper()
	_, err := c.client.Sandboxes.GetByDisplayName(ctx, c.name)
	if err != nil && !errors.Is(err, sandbox.ErrNotFound) {
		c.t.Fatalf("GetByDisplayName(%s): %v", c.name, err)
	}
	return err == nil
}

func waitAsync(ctx context.Context, instance scaler.Instance) <-chan error {
	done := make(chan error, 1)
	go func() { done <- instance.Wait(ctx) }()
	return done
}

func TestCloudRunnerLifecycle(t *testing.T) {
	c := newCloudCase(t, "lifecycle", 5*time.Minute, `echo jit-length=${#ACTIONS_RUNNER_INPUT_JITCONFIG}; sleep 5`)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	instance := c.start(ctx)

	created := c.sandbox(ctx)
	info := created.Info()
	if info.DisplayName != c.name {
		t.Errorf("display name = %q, want %q", info.DisplayName, c.name)
	}
	if info.Labels["sbx-gha-pool"] != testPoolName || info.Labels["sbx-gha-runner"] != c.name {
		t.Errorf("labels = %v", info.Labels)
	}
	if info.OnTimeout != sandbox.OnTimeoutDelete {
		t.Errorf("on timeout = %q, want delete", info.OnTimeout)
	}
	for key, value := range info.Environment {
		if strings.Contains(value, c.jit) {
			t.Errorf("the JIT config is in the sandbox environment variable %s", key)
		}
	}
	if err := instance.JobStarted(ctx); err != nil {
		t.Errorf("JobStarted: %v", err)
	}
	if err := instance.Wait(ctx); err != nil {
		t.Errorf("Wait: %v", err)
	}
	assertRunnerSawTheJITConfig(ctx, t, created, len(c.jit))
	if err := instance.Delete(ctx); err != nil {
		t.Errorf("Delete: %v", err)
	}
	if c.exists(ctx) {
		t.Error("the sandbox still exists after Delete")
	}
	if err := instance.Delete(ctx); err != nil {
		t.Errorf("second Delete: %v", err)
	}
}

func assertRunnerSawTheJITConfig(ctx context.Context, t *testing.T, created *sandbox.Sandbox, wantLength int) {
	t.Helper()
	for process, err := range created.Processes(ctx, sandbox.ListProcessesOptions{Tag: "sbx-gha-runner"}) {
		if err != nil {
			t.Fatalf("listing the runner process: %v", err)
		}
		output, err := process.ReadOutput(ctx, 0)
		if err != nil {
			t.Fatalf("reading the runner output: %v", err)
		}
		if want := fmt.Sprintf("jit-length=%d", wantLength); !strings.Contains(string(output.Combined()), want) {
			t.Errorf("runner output %q lacks %q: the JIT config did not reach the process environment", output.Combined(), want)
		}
		return
	}
	t.Error("no process tagged sbx-gha-runner")
}

func TestCloudWaitFailsWhenTheSandboxIsDeleted(t *testing.T) {
	c := newCloudCase(t, "deleted", 5*time.Minute, longRunner)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	instance := c.start(ctx)
	waited := waitAsync(ctx, instance)

	time.Sleep(5 * time.Second)
	if err := c.sandbox(ctx).Delete(ctx); err != nil {
		t.Fatalf("deleting the sandbox: %v", err)
	}

	select {
	case err := <-waited:
		if err == nil || ctx.Err() != nil {
			t.Errorf("Wait = %v, want an error because the sandbox is gone", err)
		}
	case <-ctx.Done():
		t.Fatal("Wait did not return after the sandbox was deleted")
	}
}

// The service deletes an unpolled sandbox within a few seconds of its deadline. The checkpoint lies after the
// original deadline and before the restarted one: with the restart, the sandbox must still exist there; without
// it, it is gone. Nothing polls the runner process meanwhile, because polling was observed to postpone the
// expiry of the time limit.
func TestCloudTimeLimitRestartsWhenTheJobStartsAndDeletesTheSandbox(t *testing.T) {
	const (
		jobTimeout   = time.Minute
		jobStartedAt = 40 * time.Second
		checkpoint   = 82 * time.Second
		expiryGrace  = 40 * time.Second
	)
	c := newCloudCase(t, "timelimit", jobTimeout, longRunner)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	begin := time.Now()
	instance := c.start(ctx)

	time.Sleep(time.Until(begin.Add(jobStartedAt)))
	if err := instance.JobStarted(ctx); err != nil {
		t.Fatalf("JobStarted: %v", err)
	}
	restarted := time.Now()
	time.Sleep(time.Until(begin.Add(checkpoint)))
	if !c.exists(ctx) {
		t.Fatalf("the sandbox was deleted %v after its creation, although its time limit was restarted at %v", time.Since(begin), restarted.Sub(begin))
	}

	for c.exists(ctx) {
		if time.Now().After(restarted.Add(jobTimeout + expiryGrace)) {
			t.Fatal("the sandbox was not deleted when its restarted time limit expired")
		}
		time.Sleep(2 * time.Second)
	}
}

// TestCloudCleanup deletes the sandboxes left by the tests above. The workflow runs it last. Leftovers of
// other runs are deleted by their own time limit.
func TestCloudCleanup(t *testing.T) {
	client := cloudClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	var candidates []*sandbox.Sandbox
	for found, err := range client.Sandboxes.List(ctx, sandbox.ListSandboxesOptions{}) {
		if err != nil {
			t.Fatalf("listing sandboxes: %v", err)
		}
		if strings.HasPrefix(found.DisplayName(), sweptPrefix()) {
			candidates = append(candidates, found)
		}
	}
	for _, candidate := range candidates {
		t.Logf("deleting leftover sandbox %s", candidate.DisplayName())
		if err := deleteIfTestSandbox(ctx, candidate); err != nil {
			t.Errorf("deleting %s: %v", candidate.DisplayName(), err)
		}
	}
}
