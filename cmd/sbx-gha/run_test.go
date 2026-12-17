package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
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
