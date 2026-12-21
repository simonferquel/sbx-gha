package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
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

// localOptions are the options of a provisioner for the local deployment.
func localOptions(installation string) Options {
	return Options{WithoutSandboxDeadline: true, MarkersInEnvironment: true, Installation: installation}
}

func TestStartWithoutSandboxDeadlineCreatesTheSandboxOnALocalDaemonThroughTheRealSDK(t *testing.T) {
	server := &fakeServer{features: localFeatures}
	client := localClient(t, server.handler(t))

	_, err := New(client, localOptions("inst-1")).Start(context.Background(), testRequest())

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
		"environment":  map[string]any{"SBX_GHA_POOL": "linux", "SBX_GHA_RUNNER": "runner-1", "SBX_GHA_INSTALLATION": "inst-1"},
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

	if _, err := New(client, localOptions("")).Start(context.Background(), testRequest()); err != nil {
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

	_, err := New(client, Options{MarkersInEnvironment: true}).Start(context.Background(), testRequest())

	if err == nil || !strings.Contains(err.Error(), sandbox.ErrNotSupported.Error()) || !strings.Contains(err.Error(), "on_timeout") {
		t.Fatalf("Start error = %v, want the SDK refusal of on_timeout", err)
	}
	if slices.Contains(server.paths(), "POST /v0/sandboxes") {
		t.Errorf("a create was sent: %v", server.paths())
	}
}

// localDaemonWithSandboxes serves the sandboxes of the table the way the local daemon does: the list leaves
// the environment out, the get returns it, and every sandbox has one running runner process.
type localDaemonWithSandboxes struct {
	t            *testing.T
	environments map[string]map[string]string
	server       *fakeServer
}

func (d *localDaemonWithSandboxes) handler() http.HandlerFunc {
	record := d.server.handler(d.t)
	return func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v0/sandboxes")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v0/features":
			record(w, r)
		case r.Method == http.MethodGet && path == "":
			d.record(r)
			var items []string
			for name := range d.environments {
				items = append(items, d.sandboxJSON(name, false))
			}
			_, _ = fmt.Fprintf(w, `{"sandboxes":[%s],"total_count":%d,"_info":"A page."}`, strings.Join(items, ","), len(items))
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/processes"):
			d.record(r)
			_, _ = fmt.Fprint(w, `{"processes":[{"id":"p1","label":"","pid":42,"status":"running","tag":"sbx-gha-runner","last_stream_sequence":"0","_info":"A process."}],"total_count":1,"_info":"A page."}`)
		case r.Method == http.MethodGet:
			d.record(r)
			_, _ = fmt.Fprint(w, d.sandboxJSON(strings.TrimPrefix(path, "/"), true))
		default:
			d.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}
}

func (d *localDaemonWithSandboxes) record(r *http.Request) {
	d.server.mu.Lock()
	defer d.server.mu.Unlock()
	d.server.requests = append(d.server.requests, recordedRequest{method: r.Method, path: r.URL.Path})
}

func (d *localDaemonWithSandboxes) sandboxJSON(name string, withEnvironment bool) string {
	environment := ""
	if withEnvironment {
		encoded, _ := json.Marshal(d.environments[name])
		environment = `,"environment":` + string(encoded)
	}
	return fmt.Sprintf(`{"id":%q,"status":"running","etag":"e1","display_name":%q,"created_at":"2026-12-21T10:00:00Z"%s,"_info":"A sandbox."}`, name, name, environment)
}

func runnerEnvironment(pool, runner, installation string) map[string]string {
	return map[string]string{
		"PATH": "/usr/bin", "HOME": "/home/agent",
		"SBX_GHA_POOL": pool, "SBX_GHA_RUNNER": runner, "SBX_GHA_INSTALLATION": installation,
	}
}

func TestExistingReadsTheMarkersFromTheEnvironmentOfASandboxOnALocalDaemon(t *testing.T) {
	const own, other = "linux-0123abcd", "linux-4567ef01"
	tests := []struct {
		name        string
		environment map[string]string
		wantFound   bool
	}{
		{"markers that match, among other variables", runnerEnvironment("linux", own, "inst-1"), true},
		{"another pool", runnerEnvironment("windows", own, "inst-1"), false},
		{"another runner name", runnerEnvironment("linux", other, "inst-1"), false},
		{"another installation", runnerEnvironment("linux", own, "inst-2"), false},
		{"no pool marker", map[string]string{"SBX_GHA_RUNNER": own, "SBX_GHA_INSTALLATION": "inst-1"}, false},
		{"no runner marker", map[string]string{"SBX_GHA_POOL": "linux", "SBX_GHA_INSTALLATION": "inst-1"}, false},
		{"no installation marker", map[string]string{"SBX_GHA_POOL": "linux", "SBX_GHA_RUNNER": own}, false},
		{"no markers", map[string]string{"PATH": "/usr/bin"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			daemon := &localDaemonWithSandboxes{t: t, environments: map[string]map[string]string{own: tt.environment}, server: &fakeServer{features: localFeatures}}
			client := localClient(t, daemon.handler())

			found, err := New(client, localOptions("inst-1")).Existing(context.Background(), existingPool(), nil)

			if err != nil {
				t.Fatalf("Existing: %v", err)
			}
			if got := len(found) == 1; got != tt.wantFound {
				t.Fatalf("found %d runners, want found = %v", len(found), tt.wantFound)
			}
			if tt.wantFound && (found[0].Name != own || !found[0].ProcessRunning) {
				t.Errorf("found %+v, want the running runner %s", found[0], own)
			}
			if !tt.wantFound && slices.Contains(daemon.server.paths(), "GET /v0/sandboxes/"+own+"/processes") {
				t.Errorf("looked up the process of a sandbox that is not the runner of this pool and installation: %v", daemon.server.paths())
			}
		})
	}
}

func TestMarkersFromEnvironmentIgnoresOtherVariables(t *testing.T) {
	got := markersFromEnvironment(runnerEnvironment("linux", "linux-0123abcd", "inst-1"))

	want := map[string]string{poolLabel: "linux", runnerLabel: "linux-0123abcd", installationLabel: "inst-1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("markers = %v, want %v", got, want)
	}
}
