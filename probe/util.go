package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"
)

const (
	namePrefix = "probe-"
	apiHost    = "public-api.docker.com"
	maxTimeout = 20 * time.Minute
)

func runID() string {
	if id := os.Getenv("GITHUB_RUN_ID"); id != "" {
		return id
	}
	return "local"
}

func kitRepo() string {
	if r := os.Getenv("PROBE_KIT_REPO"); r != "" {
		return r
	}
	return "docker.io/simonferquel/sbx-gha"
}

func kitRef(tag string) string { return "oci://" + kitRepo() + ":probe-" + tag }

func outDir() string {
	dir := os.Getenv("PROBE_OUT")
	if dir == "" {
		dir = "out"
	}
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

func nowMs() int64 { return time.Now().UnixMilli() }

// Report collects observations; Set is safe for concurrent use.
type Report struct {
	mu   sync.Mutex
	name string
	data map[string]any
}

func newReport(name string) *Report { return &Report{name: name, data: map[string]any{}} }

func (r *Report) Set(key string, value any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data[key] = value
}

func (r *Report) Logf(format string, args ...any) {
	fmt.Printf("[%s] "+format+"\n", append([]any{r.name}, args...)...)
}

func (r *Report) Write() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, err := json.MarshalIndent(r.data, "", "  ")
	if err != nil {
		return err
	}
	if token := os.Getenv("DOCKERHUB_TOKEN"); token != "" && bytes.Contains(raw, []byte(token)) {
		return errors.New("refusing to write report: it contains the token")
	}
	path := filepath.Join(outDir(), r.name+".json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return err
	}
	fmt.Printf("----- %s.json -----\n%s\n", r.name, raw)
	return nil
}

func describeErr(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *sandbox.Error
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("api error: %s %s -> HTTP %d code=%s reason=%q field=%q state=%q operation=%q aspect=%q header=%q message=%q info=%q request_id=%s",
			apiErr.Method, apiErr.Path, apiErr.StatusCode, apiErr.Code, apiErr.Details.Reason, apiErr.Details.Field,
			apiErr.Details.State, apiErr.Details.Operation, apiErr.Details.Aspect, apiErr.Details.Header,
			apiErr.Message, apiErr.Info, apiErr.RequestID)
	}
	var opErr *sandbox.OperationError
	if errors.As(err, &opErr) {
		failure := ""
		if f := opErr.State.Failure; f != nil {
			failure = fmt.Sprintf(" reason=%q message=%q", f.Reason, f.Message)
		}
		return fmt.Sprintf("operation failed: kind=%s status=%s%s", opErr.State.Kind, opErr.State.Status, failure)
	}
	return err.Error()
}

// recorder is an http.RoundTripper that records response metadata of the sandboxes API.
// It never logs requests or headers; it stores only paths, statuses, JSON key paths,
// rate-limit headers and whether a canary string occurs in a body.
type recorder struct {
	base     http.RoundTripper
	mu       sync.Mutex
	canaries []string
	entries  map[string]*wireEntry
}

type wireEntry struct {
	Count         int               `json:"count"`
	Statuses      map[int]int       `json:"statuses"`
	KeyPaths      map[string]bool   `json:"key_paths,omitempty"`
	CanaryHits    int               `json:"canary_hits"`
	LimitHeaders  map[string]string `json:"limit_headers,omitempty"`
	SampleErrBody string            `json:"sample_error_body,omitempty"`
}

var idSegment = regexp.MustCompile(`^[0-9a-fA-F-]{8,}$|^[a-z]+_[0-9a-zA-Z]{6,}$|^[0-9]+$`)

func newRecorder() *recorder {
	return &recorder{base: http.DefaultTransport, entries: map[string]*wireEntry{}}
}

func (r *recorder) AddCanary(c string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.canaries = append(r.canaries, c)
}

func normalizePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		if idSegment.MatchString(part) {
			parts[i] = "{id}"
		}
	}
	return strings.Join(parts, "/")
}

func collectKeys(prefix string, v any, depth int, out map[string]bool) {
	if depth > 4 {
		return
	}
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			out[path] = true
			collectKeys(path, child, depth+1, out)
		}
	case []any:
		for _, child := range t {
			collectKeys(prefix+"[]", child, depth+1, out)
		}
	}
}

var limitHeader = regexp.MustCompile(`(?i)ratelimit|retry-after|quota|limit`)

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err != nil || req.URL.Host != apiHost {
		return resp, err
	}
	key := req.Method + " " + normalizePath(req.URL.Path)
	r.mu.Lock()
	entry := r.entries[key]
	if entry == nil {
		entry = &wireEntry{Statuses: map[int]int{}, KeyPaths: map[string]bool{}}
		r.entries[key] = entry
	}
	entry.Count++
	entry.Statuses[resp.StatusCode]++
	for name, values := range resp.Header {
		if limitHeader.MatchString(name) {
			if entry.LimitHeaders == nil {
				entry.LimitHeaders = map[string]string{}
			}
			entry.LimitHeaders[name] = strings.Join(values, ",")
		}
	}
	canaries := append([]string(nil), r.canaries...)
	r.mu.Unlock()

	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || resp.Body == nil {
		return resp, nil
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if readErr != nil {
		return resp, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range canaries {
		if bytes.Contains(body, []byte(c)) {
			entry.CanaryHits++
		}
	}
	var decoded any
	if json.Unmarshal(body, &decoded) == nil {
		collectKeys("", decoded, 0, entry.KeyPaths)
	}
	if resp.StatusCode >= 400 && entry.SampleErrBody == "" && len(body) < 2000 {
		entry.SampleErrBody = string(body)
	}
	return resp, nil
}

func (r *recorder) Snapshot() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]any{}
	for key, entry := range r.entries {
		paths := make([]string, 0, len(entry.KeyPaths))
		for p := range entry.KeyPaths {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		out[key] = map[string]any{
			"count": entry.Count, "statuses": entry.Statuses, "key_paths": paths,
			"canary_hits": entry.CanaryHits, "limit_headers": entry.LimitHeaders,
			"sample_error_body": entry.SampleErrBody,
		}
	}
	return out
}

func newClient(rec *recorder, opts ...sandbox.ClientOption) (*sandbox.Client, error) {
	username, token := os.Getenv("DOCKERHUB_USERNAME"), os.Getenv("DOCKERHUB_TOKEN")
	if username == "" || token == "" {
		return nil, errors.New("DOCKERHUB_USERNAME and DOCKERHUB_TOKEN must both be set")
	}
	cloudOpts := []sandbox.CloudOption{sandbox.WithCloudHTTPClient(&http.Client{Transport: rec})}
	all := append([]sandbox.ClientOption{sandbox.WithClientPollInterval(500 * time.Millisecond)}, opts...)
	for _, o := range all {
		cloudOpts = append(cloudOpts, o)
	}
	return sandbox.NewCloudClient(sandbox.PATAuth(username, token), cloudOpts...)
}

func probeName(suffix string) string { return fmt.Sprintf("%s%s-%s", namePrefix, runID(), suffix) }

// probeSpecOptions are the spec options every probe sandbox carries.
func probeSpecOptions(size sandbox.Size, timeout time.Duration, extra ...sandbox.SpecOption) []sandbox.SpecOption {
	if timeout <= 0 || timeout > maxTimeout {
		timeout = 15 * time.Minute
	}
	opts := []sandbox.SpecOption{
		sandbox.WithSpecSize(size),
		sandbox.WithSpecTimeout(timeout),
		sandbox.WithSpecOnTimeout(sandbox.OnTimeoutDelete),
		sandbox.WithSpecLabels(map[string]string{"sbx-gha-probe": "true", "sbx-gha-run": runID()}),
		sandbox.WithoutSpecAutomaticBinding(),
	}
	return append(opts, extra...)
}

func createOptions(name string, specOpts []sandbox.SpecOption) []sandbox.CreateOption {
	if !strings.HasPrefix(name, namePrefix) {
		panic("refusing to create a sandbox whose name lacks the probe- prefix: " + name)
	}
	opts := []sandbox.CreateOption{sandbox.WithCreateDisplayName(name)}
	for _, o := range specOpts {
		opts = append(opts, o)
	}
	return opts
}

type createTiming struct {
	AcceptMs int64  `json:"accept_ms"`
	ReadyMs  int64  `json:"ready_ms"`
	Error    string `json:"error,omitempty"`
}

// createBox creates a probe sandbox and measures accept and ready times.
func createBox(ctx context.Context, c *sandbox.Client, suffix string, specOpts []sandbox.SpecOption) (*sandbox.Sandbox, createTiming, error) {
	var timing createTiming
	start := time.Now()
	op, err := c.Sandboxes.BeginCreate(ctx, createOptions(probeName(suffix), specOpts)...)
	timing.AcceptMs = time.Since(start).Milliseconds()
	if err != nil {
		timing.Error = describeErr(err)
		return nil, timing, err
	}
	box, err := op.Wait(ctx)
	timing.ReadyMs = time.Since(start).Milliseconds()
	if err != nil {
		timing.Error = describeErr(err)
		return nil, timing, err
	}
	return box, timing, nil
}

type execResult struct {
	Out   string `json:"out"`
	Exit  int    `json:"exit"`
	Error string `json:"error,omitempty"`
	Ms    int64  `json:"ms"`
}

const maxOut = 24000

// sh runs script with bash -c in the sandbox as user ("" = default user).
func sh(ctx context.Context, box *sandbox.Sandbox, user, script string, env ...string) execResult {
	cmd := box.Command("bash", "-c", script)
	cmd.User = user
	cmd.Env = env
	start := time.Now()
	out, err := cmd.CombinedOutput(ctx)
	res := execResult{Out: string(out), Ms: time.Since(start).Milliseconds()}
	if len(res.Out) > maxOut {
		res.Out = res.Out[:maxOut] + "\n[truncated]"
	}
	var exitErr *sandbox.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		res.Exit = exitErr.ExitCode
	default:
		res.Exit = -1
		res.Error = describeErr(err)
	}
	return res
}

func boxInfo(box *sandbox.Sandbox) map[string]any {
	info := box.Info()
	kits := []map[string]any{}
	for _, k := range info.Kits {
		kits = append(kits, map[string]any{"ref": k.Ref, "digest": k.Digest, "kind": k.Kind, "name": k.Name, "args": k.Args})
	}
	return map[string]any{
		"id": info.ID, "display_name": info.DisplayName, "status": info.Status, "image_ref": info.ImageRef,
		"kits": kits, "environment": info.Environment, "labels": info.Labels, "on_timeout": info.OnTimeout,
		"partial": info.Partial, "created_at": info.CreatedAt, "ports": info.Ports, "endpoint": info.Endpoint,
		"bindings": info.Bindings,
	}
}

func deleteTimed(ctx context.Context, box *sandbox.Sandbox) (int64, error) {
	start := time.Now()
	err := box.Delete(ctx)
	return time.Since(start).Milliseconds(), err
}

// scrubEnvValues keeps variable names and drops values, except for names that carry no credentials.
func scrubEnvValues(env string) string {
	var lines []string
	for _, line := range strings.Split(env, "\n") {
		name, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		switch strings.ToUpper(name) {
		case "PATH", "HOME", "USER", "SHELL", "BASH_ENV", "LANG", "PWD", "HOSTNAME", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "NO_PROXY", "NODE_OPTIONS":
			lines = append(lines, name+"="+value)
		default:
			if strings.Contains(strings.ToLower(name), "proxy") {
				lines = append(lines, name+"="+stripUserinfo(value))
			} else {
				lines = append(lines, name+"=<value hidden>")
			}
		}
	}
	return strings.Join(lines, "\n")
}

func stripUserinfo(value string) string {
	if scheme, rest, found := strings.Cut(value, "://"); found {
		if at := strings.LastIndex(rest, "@"); at >= 0 && !strings.Contains(rest[:at], "/") {
			rest = "***@" + rest[at+1:]
		}
		return scheme + "://" + rest
	}
	return value
}
