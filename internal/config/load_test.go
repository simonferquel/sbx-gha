package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const minimalYAML = `
github:
  url: https://github.com/my-org
pools:
  - name: sbx-go
    kits: [docker.io/my-org/runner:1]
    maxRunners: 5
`

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadString(t *testing.T, content string) (*Config, error) {
	t.Helper()
	return Load(writeConfig(t, content))
}

func TestLoadAppliesDefaults(t *testing.T) {
	cfg, err := loadString(t, minimalYAML)
	if err != nil {
		t.Fatal(err)
	}

	if got := cfg.Controller.MaxConcurrentCreates; got != DefaultMaxConcurrentCreates {
		t.Errorf("maxConcurrentCreates = %d, want %d", got, DefaultMaxConcurrentCreates)
	}
	if got := cfg.Pools[0].JobTimeout; got != 6*time.Hour {
		t.Errorf("jobTimeout = %v, want 6h", got)
	}
}

func TestLoadDefaultsToCloudSandboxes(t *testing.T) {
	cfg, err := loadString(t, minimalYAML)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Sandboxes.Deployment != DeploymentCloud || cfg.Sandboxes.Local() {
		t.Errorf("sandboxes = %+v, want the cloud deployment", cfg.Sandboxes)
	}
}

func TestLoadReadsLocalSandboxes(t *testing.T) {
	content := "sandboxes:\n  deployment: local\n  socket: /run/sandboxd.sock\n" + minimalYAML

	cfg, err := loadString(t, content)
	if err != nil {
		t.Fatal(err)
	}

	if !cfg.Sandboxes.Local() || cfg.Sandboxes.Socket != "/run/sandboxd.sock" {
		t.Errorf("sandboxes = %+v, want local with the socket", cfg.Sandboxes)
	}
}

func TestLoadRefusesAnEmptyDeploymentAsItDoesAnExplicitZero(t *testing.T) {
	_, err := loadString(t, "sandboxes:\n  deployment: \"\"\n"+minimalYAML)

	if err == nil || !strings.Contains(err.Error(), "sandboxes.deployment: ") {
		t.Fatalf("Load() = %v, want a problem at sandboxes.deployment", err)
	}
}

func TestLoadTreatsExplicitNullAsAbsent(t *testing.T) {
	content := strings.Replace(minimalYAML, "pools:", "controller:\n  maxConcurrentCreates:\npools:", 1) + "    jobTimeout:\n"

	cfg, err := loadString(t, content)
	if err != nil {
		t.Fatal(err)
	}

	if got := cfg.Controller.MaxConcurrentCreates; got != DefaultMaxConcurrentCreates {
		t.Errorf("maxConcurrentCreates = %d, want %d", got, DefaultMaxConcurrentCreates)
	}
	if got := cfg.Pools[0].JobTimeout; got != DefaultJobTimeout {
		t.Errorf("jobTimeout = %v, want %v", got, DefaultJobTimeout)
	}
}

func TestLoadRejectsMultipleDocuments(t *testing.T) {
	_, err := loadString(t, minimalYAML+"---\n"+minimalYAML)

	if err == nil || !strings.Contains(err.Error(), "more than one YAML document") {
		t.Fatalf("Load() = %v, want a multiple documents error", err)
	}
}

func TestLoadKeepsExplicitValues(t *testing.T) {
	cfg, err := loadString(t, strings.Replace(minimalYAML, "pools:", "controller:\n  maxConcurrentCreates: 3\npools:", 1)+"    jobTimeout: 90m\n")
	if err != nil {
		t.Fatal(err)
	}

	if got := cfg.Controller.MaxConcurrentCreates; got != 3 {
		t.Errorf("maxConcurrentCreates = %d, want 3", got)
	}
	if got := cfg.Pools[0].JobTimeout; got != 90*time.Minute {
		t.Errorf("jobTimeout = %v, want 1h30m", got)
	}
}

func TestLoadRejectsExplicitZeroForDefaultedFields(t *testing.T) {
	content := strings.Replace(minimalYAML, "pools:", "controller:\n  maxConcurrentCreates: 0\npools:", 1) + "    jobTimeout: 0s\n"

	_, err := loadString(t, content)

	if err == nil {
		t.Fatal("Load() = nil, want problems")
	}
	for _, path := range []string{"controller.maxConcurrentCreates", "pools[0].jobTimeout"} {
		if !strings.Contains(err.Error(), path+": ") {
			t.Errorf("error %q does not report %s", err, path)
		}
	}
}

func TestLoadDecodesBothKitForms(t *testing.T) {
	cfg, err := loadString(t, `
github:
  url: https://github.com/my-org
pools:
  - name: sbx-go
    kits:
      - docker.io/my-org/runner:1
      - ref: docker.io/my-org/go-toolchain:1.27
        args: {version: "1.27"}
    maxRunners: 5
`)
	if err != nil {
		t.Fatal(err)
	}

	kits := cfg.Pools[0].Kits
	if len(kits) != 2 {
		t.Fatalf("got %d kits, want 2", len(kits))
	}
	if kits[0].Ref != "docker.io/my-org/runner:1" || kits[0].Args != nil {
		t.Errorf("short form decoded as %+v", kits[0])
	}
	if kits[1].Ref != "docker.io/my-org/go-toolchain:1.27" || kits[1].Args["version"] != "1.27" {
		t.Errorf("long form decoded as %+v", kits[1])
	}
}

func TestLoadDecodesApp(t *testing.T) {
	cfg, err := loadString(t, strings.Replace(minimalYAML, "pools:", `  app:
    clientID: Iv23abc
    installationID: 123456
    privateKeyFile: /secrets/app.pem
pools:`, 1))
	if err != nil {
		t.Fatal(err)
	}

	want := GitHubApp{ClientID: "Iv23abc", InstallationID: 123456, PrivateKeyFile: "/secrets/app.pem"}
	if cfg.GitHub.App == nil || *cfg.GitHub.App != want {
		t.Errorf("app = %+v, want %+v", cfg.GitHub.App, want)
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"top level", minimalYAML + "extra: 1\n", "extra"},
		{"pool", minimalYAML + "    sizee: small\n", "sizee"},
		{"long form kit", strings.Replace(minimalYAML, "[docker.io/my-org/runner:1]", "[{ref: a, argz: {}}]", 1), "argz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadString(t, tt.content)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Load() = %v, want an error naming %q", err, tt.want)
			}
		})
	}
}

func TestLoadRejectsKitThatIsNeitherReferenceNorMapping(t *testing.T) {
	_, err := loadString(t, strings.Replace(minimalYAML, "[docker.io/my-org/runner:1]", "[[a]]", 1))

	if err == nil || !strings.Contains(err.Error(), "a kit is a reference or a mapping") {
		t.Fatalf("Load() = %v, want a kit shape error", err)
	}
}

func TestLoadReportsEmptyFileAsValidationProblems(t *testing.T) {
	_, err := loadString(t, "")

	if err == nil || !strings.Contains(err.Error(), "github.url: ") {
		t.Fatalf("Load() = %v, want validation problems", err)
	}
}

func TestLoadReportsMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))

	if err == nil || !strings.Contains(err.Error(), "missing.yaml") {
		t.Fatalf("Load() = %v, want an error naming the file", err)
	}
}

func TestExampleConfigIsValid(t *testing.T) {
	cfg, err := Load("../../examples/config.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.Pools) != 2 || cfg.GitHub.App != nil || cfg.Pools[0].Kits[1].Args["version"] != "1.27" {
		t.Errorf("example decoded as %+v, want two pools, no app and a kit with arguments", cfg)
	}
}
