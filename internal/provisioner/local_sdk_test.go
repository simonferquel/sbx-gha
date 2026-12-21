package provisioner

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	sandbox "github.com/docker/sandbox-sdk/go"
)

// localFeatures is what a local sandboxd 0.57.0 serves for sandbox.create: no deadline input, so neither
// timeout_seconds nor on_timeout can be sent.
const localFeatures = `{"etag":"rev-1","actions":{` +
	`"feature.get":{"served":true},"operation.get":{"served":true},` +
	`"sandbox.create":{"served":true,"inputs":["storage.host_path","bindings.credentials","bindings.volumes"]},` +
	`"sandbox.get":{"served":true},"sandbox.list":{"served":true},"sandbox.delete":{"served":true},"sandbox.renew_timeout":{"served":true},` +
	`"process.start":{"served":true},"process.get":{"served":true},"process.list":{"served":true},"process.get_output":{"served":true}},` +
	`"_info":"Features of this deployment."}`

// localClient serves the handler on a Unix socket, as the local daemon does, and returns a client connected to it.
func localClient(t *testing.T, handler http.Handler) *sandbox.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "sbx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "d.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewUnstartedServer(handler)
	api.Listener = listener
	api.Start()
	t.Cleanup(api.Close)
	client, err := sandbox.NewLocalClient(sandbox.WithLocalSocketPath(socket))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestStartWithoutSandboxDeadlineCreatesTheSandboxOnALocalDaemonThroughTheRealSDK(t *testing.T) {
	server := &fakeServer{features: localFeatures}
	client := localClient(t, server.handler(t))

	_, err := New(client, Options{WithoutSandboxDeadline: true, Installation: "inst-1"}).Start(context.Background(), testRequest())

	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	create, ok := server.find("POST", "/v0/sandboxes")
	if !ok {
		t.Fatalf("no create request in %v", server.paths())
	}
	wantCreate := map[string]any{
		"display_name": "runner-1",
		"kits":         []any{map[string]any{"ref": "docker.io/sbx/shell:latest"}},
		"labels":       map[string]any{"sbx-gha-pool": "linux", "sbx-gha-runner": "runner-1", "sbx-gha-installation": "inst-1"},
	}
	if !reflect.DeepEqual(create.body, wantCreate) {
		t.Errorf("create body = %v\nwant %v", create.body, wantCreate)
	}
	if _, found := server.find("POST", "/v0/sandboxes/sbx1/processes"); !found {
		t.Errorf("no process start request in %v", server.paths())
	}
	for _, path := range server.paths() {
		if strings.Contains(path, "/v0/secrets") || strings.Contains(path, "/v0/kits") {
			t.Errorf("the default secrets were looked up for binding: %v", server.paths())
		}
	}
}

func TestStartWithoutSandboxDeadlineSendsNoCredentialToALocalDaemon(t *testing.T) {
	server := &fakeServer{features: localFeatures}
	client := localClient(t, server.handler(t))

	if _, err := New(client, Options{WithoutSandboxDeadline: true}).Start(context.Background(), testRequest()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	server.mu.Lock()
	defer server.mu.Unlock()
	for _, request := range server.requests {
		if got := request.header.Get("Authorization"); got != "" {
			t.Errorf("%s %s carries Authorization %q", request.method, request.path, got)
		}
	}
}

func TestStartWithADeadlineIsRefusedByTheSDKOnALocalDaemonBeforeAnyCreate(t *testing.T) {
	server := &fakeServer{features: localFeatures}
	client := localClient(t, server.handler(t))

	_, err := New(client, Options{}).Start(context.Background(), testRequest())

	if err == nil || !strings.Contains(err.Error(), sandbox.ErrNotSupported.Error()) || !strings.Contains(err.Error(), "on_timeout") {
		t.Fatalf("Start error = %v, want the SDK refusal of on_timeout", err)
	}
	if slices.Contains(server.paths(), "POST /v0/sandboxes") {
		t.Errorf("a create was sent: %v", server.paths())
	}
}
