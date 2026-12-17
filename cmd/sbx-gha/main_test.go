package main

import (
	"bytes"
	"strings"
	"testing"
)

func runCommand(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRunVersionPrintsBuildInformation(t *testing.T) {
	previousVersion, previousCommit := version, commit
	t.Cleanup(func() { version, commit = previousVersion, previousCommit })
	version, commit = "1.2.3", "abc1234"

	code, stdout, stderr := runCommand(t, "version")

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, stderr)
	}
	for _, want := range []string{"1.2.3", "abc1234"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout %q does not contain %q", stdout, want)
		}
	}
}

func TestRunUnknownCommandFailsWithUsage(t *testing.T) {
	code, stdout, stderr := runCommand(t, "frobnicate")

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	for _, want := range []string{`unknown command "frobnicate"`, "Usage:"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q does not contain %q", stderr, want)
		}
	}
}

func TestRunWithoutCommandFailsWithUsage(t *testing.T) {
	code, _, stderr := runCommand(t)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "Usage:") {
		t.Errorf("stderr %q does not contain the usage", stderr)
	}
}

func TestRunHelpPrintsUsageAndSucceeds(t *testing.T) {
	code, _, stderr := runCommand(t, "-help")

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if !strings.Contains(stderr, "Usage:") {
		t.Errorf("stderr %q does not contain the usage", stderr)
	}
}

func TestRunVersionRejectsExtraArguments(t *testing.T) {
	code, stdout, stderr := runCommand(t, "version", "extra")

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	for _, want := range []string{"version takes no arguments", "Usage:"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q does not contain %q", stderr, want)
		}
	}
}

func TestRunUnknownFlagFailsWithUsage(t *testing.T) {
	code, stdout, stderr := runCommand(t, "-bogus", "version")

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "-bogus") {
		t.Errorf("stderr %q does not mention the flag", stderr)
	}
}
