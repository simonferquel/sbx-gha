package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/simonferquel/sbx-gha/internal/controller"
)

const patConfig = "github:\n  url: https://github.com/my-org\npools:\n  - name: a\n    kits: [k]\n    maxRunners: 1\n"

func clearCredentials(t *testing.T) {
	t.Helper()
	for _, name := range []string{"SBX_GHA_DOCKER_USERNAME", "SBX_GHA_DOCKER_PAT", "SBX_GHA_GITHUB_TOKEN"} {
		t.Setenv(name, "")
	}
}

func TestRunControllerRequiresConfigFlag(t *testing.T) {
	code, _, stderr := runCommand(t, "run")

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	for _, want := range []string{"--config", "Usage:"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q does not contain %q", stderr, want)
		}
	}
}

func TestRunControllerRejectsInvalidConfig(t *testing.T) {
	path := writeFile(t, "github:\n  url: http://github.com/my-org\npools: []\n")

	code, _, stderr := runCommand(t, "run", "--config", path)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	for _, want := range []string{"github.url: ", "pools: "} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q does not contain %q", stderr, want)
		}
	}
}

func TestRunControllerNamesMissingEnvironmentVariables(t *testing.T) {
	clearCredentials(t)

	code, _, stderr := runCommand(t, "run", "--config", writeFile(t, patConfig))

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	for _, want := range []string{"SBX_GHA_DOCKER_USERNAME", "SBX_GHA_DOCKER_PAT", "SBX_GHA_GITHUB_TOKEN"} {
		if !strings.Contains(stderr, want+" is not set") {
			t.Errorf("stderr %q does not report %s as missing", stderr, want)
		}
	}
}

func TestRunControllerReportsBadPrivateKeyWithoutItsContent(t *testing.T) {
	const (
		dockerPAT = "docker-pat-marker"
		keyMarker = "private-key-marker"
	)
	keyFile := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyFile, []byte("-----BEGIN RSA PRIVATE KEY-----\n"+keyMarker+"\n-----END RSA PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clearCredentials(t)
	t.Setenv("SBX_GHA_DOCKER_USERNAME", "me")
	t.Setenv("SBX_GHA_DOCKER_PAT", dockerPAT)
	config := "github:\n  url: https://github.com/my-org\n  app:\n    clientID: Iv1\n    installationID: 1\n    privateKeyFile: " + keyFile + "\npools:\n  - name: a\n    kits: [k]\n    maxRunners: 1\n"

	code, _, stderr := runCommand(t, "run", "--config", writeFile(t, config))

	if code != 1 {
		t.Errorf("exit code = %d, want 1 (stderr: %q)", code, stderr)
	}
	for _, secret := range []string{dockerPAT, keyMarker} {
		if strings.Contains(stderr, secret) {
			t.Errorf("stderr %q contains %q", stderr, secret)
		}
	}
}

func TestCancelOnSignalCancelsOnFirstSignalAndExitsOnSecond(t *testing.T) {
	signals := make(chan os.Signal, 2)
	cancelled := make(chan struct{})
	exitCode := make(chan int, 1)
	var stderr strings.Builder
	go cancelOnSignal(func() { close(cancelled) }, signals, &stderr, func(code int) {
		select {
		case <-cancelled:
		default:
			t.Error("the process exited before the cancel")
		}
		exitCode <- code
	})

	signals <- syscall.SIGTERM
	<-cancelled
	if len(exitCode) != 0 {
		t.Fatal("the first signal exited the process, want a graceful stop")
	}
	signals <- os.Interrupt

	if code := <-exitCode; code == 0 {
		t.Error("exit code = 0, want a failure")
	}
}

func TestRunControllerRejectsBadLogFlags(t *testing.T) {
	for _, tt := range []struct {
		flag, value, want string
	}{
		{"--log-format", "yaml", "--log-format must be text or json"},
		{"--log-level", "verbose", "--log-level must be debug, info, warn or error"},
	} {
		t.Run(tt.flag, func(t *testing.T) {
			code, _, stderr := runCommand(t, "run", "--config", writeFile(t, patConfig), tt.flag, tt.value)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if !strings.Contains(stderr, tt.want) || !strings.Contains(stderr, "Usage:") {
				t.Errorf("stderr %q lacks %q and the usage", stderr, tt.want)
			}
		})
	}
}

func TestRunControllerAcceptsEveryLogFlagValue(t *testing.T) {
	clearCredentials(t)
	for _, args := range [][]string{
		{"--log-format", "text"}, {"--log-format", "json"},
		{"--log-level", "debug"}, {"--log-level", "info"}, {"--log-level", "warn"}, {"--log-level", "error"},
	} {
		code, _, stderr := runCommand(t, append([]string{"run", "--config", writeFile(t, patConfig)}, args...)...)

		if code != 1 || !strings.Contains(stderr, "SBX_GHA_GITHUB_TOKEN is not set") {
			t.Errorf("%v: exit code = %d, stderr %q, want the run to get as far as the credentials", args, code, stderr)
		}
	}
}

func TestNewLoggerWritesJSONLines(t *testing.T) {
	var out bytes.Buffer
	logger := newLogger(&out, "json", slog.LevelInfo, controller.NewRedactor())

	logger.Info("pool started", "pool", "linux")
	logger.Warn("slow", "pool", "linux")

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), out.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("line %q is not JSON: %v", lines[0], err)
	}
	if record["level"] != "INFO" || record["msg"] != "pool started" || record["pool"] != "linux" {
		t.Errorf("record = %v, want level INFO, msg and pool", record)
	}
}

func TestNewLoggerWritesTextByDefaultFormat(t *testing.T) {
	var out bytes.Buffer

	newLogger(&out, "text", slog.LevelInfo, controller.NewRedactor()).Info("pool started")

	if !strings.Contains(out.String(), `level=INFO msg="pool started"`) {
		t.Errorf("output %q is not in the text format", out.String())
	}
}

func TestNewLoggerRedactsSecretsInEveryFormat(t *testing.T) {
	const secret = "ghp_secretvalue"
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			logger := newLogger(&out, format, slog.LevelDebug, controller.NewRedactor(secret))

			logger.Info("token "+secret, "header", "Bearer "+secret, slog.Group("nested", "value", secret))
			logger.With("bound", secret).Debug("with")

			if strings.Contains(out.String(), secret) {
				t.Errorf("output contains the secret: %q", out.String())
			}
			if !strings.Contains(out.String(), "[redacted]") {
				t.Errorf("output %q has no redaction marker", out.String())
			}
		})
	}
}

func TestNewLoggerHonoursTheLevel(t *testing.T) {
	var out bytes.Buffer
	logger := newLogger(&out, "text", slog.LevelWarn, controller.NewRedactor())

	logger.Debug("debug line")
	logger.Info("info line")
	logger.Warn("warn line")

	if got := out.String(); strings.Contains(got, "debug line") || strings.Contains(got, "info line") || !strings.Contains(got, "warn line") {
		t.Errorf("output %q, want only the warn line", got)
	}
}

func TestListenHTTPWithEmptyAddressStartsNothing(t *testing.T) {
	listener, err := listenHTTP("")

	if listener != nil || err != nil {
		t.Errorf("listenHTTP(\"\") = %v, %v, want nil, nil", listener, err)
	}
}

func TestRunControllerReportsBindFailureWithoutSecrets(t *testing.T) {
	const token = "github-token-marker"
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })
	t.Setenv("SBX_GHA_DOCKER_USERNAME", "me")
	t.Setenv("SBX_GHA_DOCKER_PAT", "docker-pat-marker")
	t.Setenv("SBX_GHA_GITHUB_TOKEN", token)
	config := "controller:\n  listenAddress: " + taken.Addr().String() + "\n" + patConfig

	code, _, stderr := runCommand(t, "run", "--config", writeFile(t, config))

	if code != 1 {
		t.Errorf("exit code = %d, want 1 (stderr: %q)", code, stderr)
	}
	if !strings.Contains(stderr, "start the HTTP server") || !strings.Contains(stderr, taken.Addr().String()) {
		t.Errorf("stderr %q does not report the bind failure on %s", stderr, taken.Addr())
	}
	for _, secret := range []string{token, "docker-pat-marker"} {
		if strings.Contains(stderr, secret) {
			t.Errorf("stderr %q contains %q", stderr, secret)
		}
	}
}

func TestRunControllerOnLocalSandboxesNeedsNoDockerCredentialsAndReportsAnUnusableDaemon(t *testing.T) {
	clearCredentials(t)
	t.Setenv("SBX_GHA_GITHUB_TOKEN", "ghp")
	socket := filepath.Join(t.TempDir(), "missing.sock")
	config := "sandboxes:\n  deployment: local\n  socket: " + socket + "\n" + patConfig

	code, _, stderr := runCommand(t, "run", "--config", writeFile(t, config))

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	for _, want := range []string{socket, "sbx login", "sbx policy init"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q does not contain %q", stderr, want)
		}
	}
	if strings.Contains(stderr, "SBX_GHA_DOCKER") {
		t.Errorf("stderr %q asks for Docker credentials", stderr)
	}
}
