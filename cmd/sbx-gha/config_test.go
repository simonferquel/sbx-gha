package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunConfigValidateAcceptsValidFile(t *testing.T) {
	path := "../../examples/config.yaml"

	code, stdout, stderr := runCommand(t, "config", "validate", "--config", path)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, stderr)
	}
	if !strings.Contains(stdout, path) || !strings.Contains(stdout, "valid") {
		t.Errorf("stdout %q does not confirm the file is valid", stdout)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
}

func TestRunConfigValidateListsProblemsOfInvalidFile(t *testing.T) {
	path := writeFile(t, "github:\n  url: http://github.com/my-org\npools:\n  - name: a\n    kits: [k]\n    maxRunners: 0\n")

	code, stdout, stderr := runCommand(t, "config", "validate", "--config", path)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	for _, want := range []string{"github.url: ", "pools[0].maxRunners: "} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q does not contain %q", stderr, want)
		}
	}
}

func TestRunConfigValidateFailsOnUnreadableFile(t *testing.T) {
	code, _, stderr := runCommand(t, "config", "validate", "--config", filepath.Join(t.TempDir(), "missing.yaml"))

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr, "missing.yaml") {
		t.Errorf("stderr %q does not name the file", stderr)
	}
}

func TestRunConfigValidateRejectsBadArguments(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no subcommand", []string{"config"}},
		{"unknown subcommand", []string{"config", "lint"}},
		{"missing config flag", []string{"config", "validate"}},
		{"unknown flag", []string{"config", "validate", "--bogus"}},
		{"extra argument", []string{"config", "validate", "--config", "x.yaml", "extra"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCommand(t, tt.args...)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "Usage:") {
				t.Errorf("stderr %q does not contain the usage", stderr)
			}
		})
	}
}
