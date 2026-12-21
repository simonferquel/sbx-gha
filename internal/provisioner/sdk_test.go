package provisioner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	sandbox "github.com/docker/sandbox-sdk/go"

	"github.com/simonferquel/sbx-gha/internal/config"
)

const serverFeatures = `{"etag":"rev-1","actions":{` +
	`"feature.get":{"served":true},"operation.get":{"served":true},` +
	`"sandbox.create":{"served":true,"inputs":["bindings.credentials","on_timeout"]},"sandbox.get":{"served":true},` +
	`"kit.resolve":{"served":true},"secret.list":{"served":true},` +
	`"process.start":{"served":true}},"_info":"Features of this deployment."}`

type recordedRequest struct {
	method, path string
	header       http.Header
	body         map[string]any
}

type fakeServer struct {
	// features is the document served on /v0/features. It defaults to the cloud one.
	features string

	mu       sync.Mutex
	requests []recordedRequest
}

func (s *fakeServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("%s %s: body is not JSON: %v", r.Method, r.URL.Path, err)
			}
		}
		s.mu.Lock()
		s.requests = append(s.requests, recordedRequest{r.Method, r.URL.Path, r.Header.Clone(), body})
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v0/features":
			features := s.features
			if features == "" {
				features = serverFeatures
			}
			_, _ = w.Write([]byte(features))
		case "POST /v0/sandboxes":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"sbx1","status":"running","etag":"e1","display_name":"runner-1","_info":"A sandbox."}`))
		case "GET /v0/sandboxes/sbx1":
			_, _ = w.Write([]byte(`{"id":"sbx1","status":"running","etag":"e1","display_name":"runner-1","_info":"A sandbox."}`))
		case "POST /v0/sandboxes/sbx1/processes":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"p1","pid":42,"status":"running","last_stream_sequence":"0","etag":"pe1","_info":"A process."}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}
}

func (s *fakeServer) find(method, path string) (recordedRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, request := range s.requests {
		if request.method == method && request.path == path {
			return request, true
		}
	}
	return recordedRequest{}, false
}

func (s *fakeServer) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var paths []string
	for _, request := range s.requests {
		paths = append(paths, request.method+" "+request.path)
	}
	return paths
}

func TestStartSendsTheRequestsOfTheSpecThroughTheRealSDK(t *testing.T) {
	server := &fakeServer{}
	api := httptest.NewTLSServer(server.handler(t))
	t.Cleanup(api.Close)
	client, err := sandbox.NewCloudClient(sandbox.TokenAuth(sandbox.StaticToken("test-token")),
		sandbox.WithCloudEndpoints(api.URL, ""), sandbox.WithCloudHTTPClient(api.Client()))
	if err != nil {
		t.Fatal(err)
	}
	req := testRequest()
	req.Pool.Size = "small"
	req.Pool.Kits = []config.Kit{
		{Ref: "docker.io/sbx/shell:latest", Args: map[string]string{"shell": "bash"}},
		{Ref: "docker.io/my-org/toolchain:1.27"},
	}

	_, err = New(client, Options{RunnerCommand: []string{"sh", "-c", "run-it"}, RunnerDir: "/work", Installation: "inst-1"}).Start(context.Background(), req)

	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	create, ok := server.find("POST", "/v0/sandboxes")
	if !ok {
		t.Fatalf("no create request in %v", server.paths())
	}
	wantCreate := map[string]any{
		"display_name":    "runner-1",
		"kits":            []any{map[string]any{"ref": "docker.io/sbx/shell:latest", "args": map[string]any{"shell": "bash"}}, map[string]any{"ref": "docker.io/my-org/toolchain:1.27"}},
		"resources":       map[string]any{"cpus": float64(2), "memory_mib": float64(4096)},
		"labels":          map[string]any{"sbx-gha-pool": "linux", "sbx-gha-runner": "runner-1", "sbx-gha-installation": "inst-1"},
		"timeout_seconds": float64(7200),
		"on_timeout":      "delete",
	}
	if !reflect.DeepEqual(create.body, wantCreate) {
		t.Errorf("create body = %v\nwant %v", create.body, wantCreate)
	}
	if got, want := create.header.Get("Idempotency-Key"), idempotencyKeyFor("runner-1"); got != want {
		t.Errorf("Idempotency-Key = %q, want %q", got, want)
	}
	for _, path := range server.paths() {
		if strings.Contains(path, "/v0/kits") || strings.Contains(path, "/v0/secrets") {
			t.Errorf("the account's default secrets were looked up for binding: %v", server.paths())
		}
	}

	start, ok := server.find("POST", "/v0/sandboxes/sbx1/processes")
	if !ok {
		t.Fatalf("no process start request in %v", server.paths())
	}
	wantStart := map[string]any{
		"cmd":         []any{"sh", "-c", "run-it"},
		"working_dir": "/work",
		"tag":         "sbx-gha-runner",
		"env":         map[string]any{"ACTIONS_RUNNER_INPUT_JITCONFIG": testJITConfig},
	}
	if !reflect.DeepEqual(start.body, wantStart) {
		t.Errorf("process start body = %v\nwant %v", start.body, wantStart)
	}
	if encoded, _ := json.Marshal(create.body); strings.Contains(string(encoded), testJITConfig) {
		t.Error("the JIT config is in the create request")
	}
}
