package provisioner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

func startWith(t *testing.T, api *fakeAPI, opts Options, req scaler.StartRequest) (scaler.Instance, error) {
	t.Helper()
	return newProvisioner(api, opts).Start(context.Background(), req)
}

func mustStart(t *testing.T, api *fakeAPI, opts Options, req scaler.StartRequest) *instance {
	t.Helper()
	started, err := startWith(t, api, opts, req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return started.(*instance)
}

func TestStartBuildsSpecFromPool(t *testing.T) {
	api := newFakeAPI()
	req := testRequest()
	req.Pool.Size = "small"
	req.Pool.Kits = []config.Kit{
		{Ref: "docker.io/sbx/shell:latest", Args: map[string]string{"shell": "bash"}},
		{Ref: "docker.io/my-org/toolchain:1.27"},
	}

	mustStart(t, api, Options{}, req)

	spec := api.specs[0]
	if spec.DisplayName != "runner-1" {
		t.Errorf("display name = %q", spec.DisplayName)
	}
	if len(spec.Kits) != 2 || spec.Kits[0].Ref != "docker.io/sbx/shell:latest" || spec.Kits[0].Args["shell"] != "bash" || spec.Kits[1].Ref != "docker.io/my-org/toolchain:1.27" {
		t.Errorf("kits = %+v", spec.Kits)
	}
	if spec.Size != sandbox.SizeSmall {
		t.Errorf("size = %v", spec.Size)
	}
	if spec.Labels["sbx-gha-pool"] != "linux" || spec.Labels["sbx-gha-runner"] != "runner-1" || len(spec.Labels) != 2 {
		t.Errorf("labels = %v", spec.Labels)
	}
	if spec.Timeout != 2*time.Hour {
		t.Errorf("timeout = %v", spec.Timeout)
	}
	if spec.OnTimeout != sandbox.OnTimeoutDelete {
		t.Errorf("on timeout = %q", spec.OnTimeout)
	}
	if !spec.WithoutDefaultSecrets {
		t.Error("the default secrets of the account would be bound into the sandbox")
	}
}

func TestStartWithoutSandboxDeadlineCreatesTheSandboxWithoutTimeLimit(t *testing.T) {
	api := newFakeAPI()

	mustStart(t, api, Options{WithoutSandboxDeadline: true}, testRequest())

	if spec := api.specs[0]; spec.Timeout != 0 || spec.OnTimeout != "" {
		t.Errorf("timeout = %v, on timeout = %q, want neither", spec.Timeout, spec.OnTimeout)
	}
}

func TestStartWithMarkersInEnvironmentCarriesThemAsVariablesAndNoLabels(t *testing.T) {
	api := newFakeAPI()

	mustStart(t, api, Options{MarkersInEnvironment: true, Installation: "inst-1"}, testRequest())

	spec := api.specs[0]
	want := map[string]string{"SBX_GHA_POOL": "linux", "SBX_GHA_RUNNER": "runner-1", "SBX_GHA_INSTALLATION": "inst-1"}
	if !maps.Equal(spec.Environment, want) {
		t.Errorf("environment = %v, want %v", spec.Environment, want)
	}
	if len(spec.Labels) != 0 {
		t.Errorf("labels = %v, want none", spec.Labels)
	}
}

func TestStartByDefaultCarriesTheMarkersAsLabelsAndNoEnvironment(t *testing.T) {
	api := newFakeAPI()

	mustStart(t, api, Options{Installation: "inst-1"}, testRequest())

	spec := api.specs[0]
	if len(spec.Labels) != 3 || len(spec.Environment) != 0 {
		t.Errorf("labels = %v, environment = %v, want three labels and no environment", spec.Labels, spec.Environment)
	}
}

func TestStartLabelsTheSandboxWithTheInstallation(t *testing.T) {
	api := newFakeAPI()

	mustStart(t, api, Options{Installation: "inst-1"}, testRequest())

	if got := api.specs[0].Labels[installationLabel]; got != "inst-1" {
		t.Errorf("installation label = %q, want inst-1", got)
	}
}

func TestStartMapsEverySizePreset(t *testing.T) {
	want := map[string]sandbox.Size{
		"micro": sandbox.SizeMicro, "small": sandbox.SizeSmall, "medium": sandbox.SizeMedium,
		"large": sandbox.SizeLarge, "xl": sandbox.SizeXL, "xxl": sandbox.SizeXXL,
	}
	for name, size := range want {
		api := newFakeAPI()
		req := testRequest()
		req.Pool.Size = name
		mustStart(t, api, Options{}, req)
		if api.specs[0].Size != size {
			t.Errorf("size %q mapped to %v, want %v", name, api.specs[0].Size, size)
		}
	}
}

func TestStartOmitsSizeWhenEmpty(t *testing.T) {
	api := newFakeAPI()
	mustStart(t, api, Options{}, testRequest())
	if api.specs[0].Size != 0 {
		t.Errorf("size = %v, want none", api.specs[0].Size)
	}
}

func TestStartRejectsUnknownSizeBeforeCreating(t *testing.T) {
	api := newFakeAPI()
	req := testRequest()
	req.Pool.Size = "gigantic"
	if _, err := startWith(t, api, Options{}, req); err == nil || !strings.Contains(err.Error(), "gigantic") {
		t.Fatalf("err = %v, want an error naming the size", err)
	}
	if len(api.specs) != 0 {
		t.Errorf("sandbox created for an unknown size")
	}
}

func TestIdempotencyKeyIsStableForANameAndAcceptedByTheService(t *testing.T) {
	accepted := regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	api := newFakeAPI()
	names := []string{"runner-1", "runner-1", "other/runner ü"}
	for _, name := range names {
		req := testRequest()
		req.Name = name
		mustStart(t, api, Options{}, req)
	}
	keys := []string{api.specs[0].IdempotencyKey, api.specs[1].IdempotencyKey, api.specs[2].IdempotencyKey}
	if keys[0] != keys[1] {
		t.Errorf("same name gave keys %q and %q", keys[0], keys[1])
	}
	if keys[0] == keys[2] {
		t.Errorf("different names share the key %q", keys[0])
	}
	for _, key := range keys {
		if !accepted.MatchString(key) {
			t.Errorf("key %q would be refused by the service", key)
		}
	}
}

func TestStartPutsJITConfigOnlyInProcessEnvironment(t *testing.T) {
	api := newFakeAPI()
	mustStart(t, api, Options{}, testRequest())

	process := api.sandbox.started[0]
	if len(process.Env) != 1 || process.Env[0] != "ACTIONS_RUNNER_INPUT_JITCONFIG="+testJITConfig {
		t.Errorf("process env = %v", process.Env)
	}
	process.Env = nil
	if everywhereElse := fmt.Sprintf("%+v %+v", api.specs[0], process); strings.Contains(everywhereElse, testJITConfig) {
		t.Errorf("JIT config found outside the process environment: %s", everywhereElse)
	}
}

func TestStartRunsTheRunnerCommandTaggedInTheRunnerDirectory(t *testing.T) {
	defaults := newFakeAPI()
	mustStart(t, defaults, Options{}, testRequest())
	if got := defaults.sandbox.started[0]; strings.Join(got.Args, " ") != "/home/agent/actions-runner/run.sh" || got.Dir != "/home/agent/actions-runner" || got.Tag != "sbx-gha-runner" {
		t.Errorf("default process = %+v", got)
	}

	custom := newFakeAPI()
	mustStart(t, custom, Options{RunnerCommand: []string{"sh", "-c", "true"}, RunnerDir: "/tmp"}, testRequest())
	if got := custom.sandbox.started[0]; strings.Join(got.Args, " ") != "sh -c true" || got.Dir != "/tmp" {
		t.Errorf("custom process = %+v", got)
	}
}

func TestStartDeletesTheSandboxWhenTheProcessCannotStart(t *testing.T) {
	api := newFakeAPI()
	api.sandbox.startErr = errNetwork
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := newProvisioner(api, Options{}).Start(ctx, testRequest())

	if err == nil {
		t.Fatal("Start succeeded")
	}
	if api.sandbox.deleteCalls != 1 {
		t.Fatalf("delete calls = %d, want 1", api.sandbox.deleteCalls)
	}
	if api.sandbox.deleteCtxErrs[0] != nil {
		t.Errorf("sandbox deleted with a cancelled context: %v", api.sandbox.deleteCtxErrs[0])
	}
}

func TestStartReturnsTheCreateErrorWithoutDeleting(t *testing.T) {
	api := newFakeAPI()
	api.createErr = &sandbox.Error{StatusCode: 400, Code: sandbox.ErrorCodeInvalidArgument, Message: "Exactly one workload kit is required"}
	_, err := startWith(t, api, Options{}, testRequest())
	if err == nil || !strings.Contains(err.Error(), "Exactly one workload kit is required") {
		t.Errorf("err = %v, want the service message", err)
	}
	if api.sandbox.deleteCalls != 0 {
		t.Errorf("deleted a sandbox that was never created")
	}
}

func TestStartNamesTheFieldTheServiceRefused(t *testing.T) {
	api := newFakeAPI()
	api.createErr = &sandbox.Error{StatusCode: 400, Code: sandbox.ErrorCodeInvalidArgument, Message: "memory exceeds the host", Details: sandbox.ErrorDetails{Field: "resources"}}

	_, err := startWith(t, api, Options{}, testRequest())

	if err == nil || !strings.Contains(err.Error(), "memory exceeds the host") || !strings.Contains(err.Error(), "(field resources)") {
		t.Errorf("err = %v, want the service message and the field", err)
	}
}

func TestStartKeepsTheJITConfigOutOfErrorsAndLogs(t *testing.T) {
	echoed := "invalid environment " + testJITConfig
	tests := []struct {
		name        string
		arrange     func(*fakeAPI)
		wantInError string
	}{
		{
			name:        "create error echoing it",
			arrange:     func(a *fakeAPI) { a.createErr = errors.New(echoed) },
			wantInError: "invalid environment [REDACTED]",
		},
		{
			name: "process start API error echoing it",
			arrange: func(a *fakeAPI) {
				a.sandbox.startErr = &sandbox.Error{StatusCode: 400, Code: sandbox.ErrorCodeInvalidArgument, Message: echoed, RequestID: "req-7"}
			},
			wantInError: "HTTP 400 invalid_argument (request req-7)",
		},
		{
			name: "process start API error echoing it and naming a field",
			arrange: func(a *fakeAPI) {
				a.sandbox.startErr = &sandbox.Error{StatusCode: 400, Code: sandbox.ErrorCodeInvalidArgument, Message: echoed, Details: sandbox.ErrorDetails{Field: "env"}, RequestID: "req-8"}
			},
			wantInError: "HTTP 400 invalid_argument (field env) (request req-8)",
		},
		{
			name:        "process start plain error echoing it",
			arrange:     func(a *fakeAPI) { a.sandbox.startErr = errors.New(echoed) },
			wantInError: "invalid environment [REDACTED]",
		},
		{
			name: "cleanup error echoing it",
			arrange: func(a *fakeAPI) {
				a.sandbox.startErr = errNetwork
				a.sandbox.deleteResults = []error{errors.New(echoed)}
			},
			wantInError: "connection reset by peer",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeAPI()
			tt.arrange(api)
			logger, logs := newLogger()

			_, err := startWith(t, api, Options{Logger: logger}, testRequest())

			if err == nil || !strings.Contains(err.Error(), tt.wantInError) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantInError)
			}
			if strings.Contains(err.Error(), testJITConfig) {
				t.Errorf("error contains the JIT config: %v", err)
			}
			if strings.Contains(logs.String(), testJITConfig) {
				t.Errorf("logs contain the JIT config: %s", logs.String())
			}
		})
	}
}

func TestStartLogsAFailedCleanupWithoutTheJITConfig(t *testing.T) {
	api := newFakeAPI()
	api.sandbox.startErr = errNetwork
	api.sandbox.deleteResults = []error{errors.New("delete refused " + testJITConfig)}
	logger, logs := newLogger()

	_, _ = startWith(t, api, Options{Logger: logger}, testRequest())

	if !strings.Contains(logs.String(), "delete refused [REDACTED]") {
		t.Errorf("failed cleanup not logged: %s", logs.String())
	}
}
