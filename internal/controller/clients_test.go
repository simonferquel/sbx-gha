package controller

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/simonferquel/sbx-gha/internal/config"
)

func TestInstallationIDIgnoresCaseAndTrailingSlash(t *testing.T) {
	want := installationID("https://github.com/my-org")
	for _, spelling := range []string{"https://github.com/my-org/", "HTTPS://GitHub.com/My-Org", " https://github.com/my-org// "} {
		if got := installationID(spelling); got != want {
			t.Errorf("installationID(%q) = %q, want %q", spelling, got, want)
		}
	}
}

func TestInstallationIDDistinguishesGitHubTargets(t *testing.T) {
	first := installationID("https://github.com/my-org/repo-a")
	if len(first) != 16 {
		t.Fatalf("installationID = %q, want 16 hexadecimal characters", first)
	}
	for _, other := range []string{"https://github.com/my-org/repo-b", "https://github.com/my-org", "https://ghe.example.com/my-org/repo-a"} {
		if installationID(other) == first {
			t.Errorf("installationID(%q) collides with the first target", other)
		}
	}
}

func TestProvisionerOptionsIdentifyTheGitHubTargetOfTheConfiguration(t *testing.T) {
	cfg := &config.Config{GitHub: config.GitHub{URL: "https://github.com/my-org/repo-a"}}

	options := provisionerOptions(cfg, nil)

	if options.Installation == "" || options.Installation != installationID(cfg.GitHub.URL) {
		t.Fatalf("Installation = %q, want %q", options.Installation, installationID(cfg.GitHub.URL))
	}
}

const localDaemonFeatures = `{"etag":"rev-1","actions":{"feature.get":{"served":true},"sandbox.list":{"served":true},` +
	`"sandbox.create":{"served":true,"inputs":["storage.host_path","bindings.credentials","bindings.volumes"]}},"_info":"Features of this deployment."}`

// serveLocalDaemon answers on a Unix socket like the local daemon, and returns the socket and the requests it received.
func serveLocalDaemon(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (socket string, requests func() []http.Header) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sbx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket = filepath.Join(dir, "d.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []http.Header
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v0/features" {
			_, _ = w.Write([]byte(localDaemonFeatures))
			return
		}
		handler(w, r)
	}))
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return socket, func() []http.Header {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func localConfig(socket string) *config.Config {
	return &config.Config{
		GitHub:    config.GitHub{URL: "https://github.com/my-org/repo-a"},
		Sandboxes: config.Sandboxes{Deployment: config.DeploymentLocal, Socket: socket},
	}
}

func TestConnectToALocalDaemonUsesItsSocketWithoutCredentials(t *testing.T) {
	socket, requests := serveLocalDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v0/sandboxes" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"sandboxes":[],"total_count":0,"_info":"A page."}`))
	})

	deps, err := Connect(localConfig(socket), Credentials{GitHubToken: "ghp"}, BuildInfo{}, nil)

	if err != nil {
		t.Fatalf("Connect() = %v", err)
	}
	if deps.Provisioner == nil {
		t.Error("Connect() returned no provisioner")
	}
	seen := requests()
	if len(seen) != 2 {
		t.Fatalf("the daemon saw %d requests, want the features and one list", len(seen))
	}
	for _, header := range seen {
		if header.Get("Authorization") != "" {
			t.Errorf("a request carries Authorization %q", header.Get("Authorization"))
		}
	}
}

func TestConnectToALocalDaemonWithoutLoginNamesTheSocketAndWhatToCheck(t *testing.T) {
	socket, _ := serveLocalDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"no sbx login"}}`))
	})

	_, err := Connect(localConfig(socket), Credentials{GitHubToken: "ghp"}, BuildInfo{}, nil)

	if err == nil {
		t.Fatal("Connect() = nil, want an error")
	}
	for _, want := range []string{socket, "no sbx login", "Runtime backend", "sbx login", "sbx policy init", "sbx daemon status --json"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestConnectToAMissingLocalDaemonNamesTheSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "missing.sock")

	_, err := Connect(localConfig(socket), Credentials{GitHubToken: "ghp"}, BuildInfo{}, nil)

	if err == nil || !strings.Contains(err.Error(), socket) || !strings.Contains(err.Error(), "sbx login") {
		t.Fatalf("Connect() = %v, want an error naming %s and what to check", err, socket)
	}
}

func TestProvisionerOptionsAdaptToLocalSandboxesOnly(t *testing.T) {
	for _, tt := range []struct {
		deployment string
		want       bool
	}{{"", false}, {config.DeploymentCloud, false}, {config.DeploymentLocal, true}} {
		cfg := &config.Config{Sandboxes: config.Sandboxes{Deployment: tt.deployment}}

		options := provisionerOptions(cfg, nil)
		if options.WithoutSandboxDeadline != tt.want || options.MarkersInEnvironment != tt.want {
			t.Errorf("deployment %q: WithoutSandboxDeadline = %v, MarkersInEnvironment = %v, want both %v",
				tt.deployment, options.WithoutSandboxDeadline, options.MarkersInEnvironment, tt.want)
		}
	}
}

func TestNewSandboxClientForTheCloudNeedsNoSocket(t *testing.T) {
	cfg := &config.Config{Sandboxes: config.Sandboxes{Deployment: config.DeploymentCloud}}

	if _, err := newSandboxClient(cfg, Credentials{DockerUsername: "me", DockerPAT: "dckr"}); err != nil {
		t.Fatalf("newSandboxClient() = %v", err)
	}
}
