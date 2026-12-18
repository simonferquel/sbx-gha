package provisioner

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"sync"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

const testJITConfig = "jit-secret-value"

var (
	errNetwork = &url.Error{Op: "Get", URL: "https://sandbox.invalid/v0", Err: errors.New("connection reset by peer")}
	errGone    = &sandbox.Error{StatusCode: 404, Code: sandbox.ErrorCodeNotFound, Message: "no such sandbox"}
	errDenied  = &sandbox.Error{StatusCode: 403, Code: sandbox.ErrorCodePermissionDenied, Message: "denied"}
)

func exitedWith(code int) pollResult {
	return pollResult{state: processState{Exited: true, ExitCode: &code}}
}

func running() pollResult { return pollResult{} }

func failing(err error) pollResult { return pollResult{err: err} }

type pollResult struct {
	state processState
	err   error
}

type fakeAPI struct {
	mu        sync.Mutex
	specs     []sandboxSpec
	createErr error
	sandbox   *fakeSandbox
	listed    []listedSandbox
	listErr   error
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{sandbox: &fakeSandbox{id: "sb-1", process: &fakeProcess{}}}
}

func (a *fakeAPI) Create(_ context.Context, spec sandboxSpec) (sandboxHandle, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.specs = append(a.specs, spec)
	if a.createErr != nil {
		return nil, a.createErr
	}
	return a.sandbox, nil
}

func (a *fakeAPI) List(context.Context) ([]listedSandbox, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.listed, a.listErr
}

type fakeSandbox struct {
	id      string
	process *fakeProcess

	mu            sync.Mutex
	startErr      error
	started       []processSpec
	renewals      []time.Duration
	renewResults  []error
	deleteResults []error
	deleteCalls   int
	deleteCtxErrs []error
}

func (s *fakeSandbox) ID() string { return s.id }

func (s *fakeSandbox) StartProcess(_ context.Context, spec processSpec) (processHandle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, spec)
	if s.startErr != nil {
		return nil, s.startErr
	}
	return s.process, nil
}

func (s *fakeSandbox) RenewTimeout(_ context.Context, timeout time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renewals = append(s.renewals, timeout)
	if len(s.renewResults) == 0 {
		return nil
	}
	result := s.renewResults[0]
	s.renewResults = s.renewResults[1:]
	return result
}

func (s *fakeSandbox) Delete(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteCalls++
	s.deleteCtxErrs = append(s.deleteCtxErrs, ctx.Err())
	if len(s.deleteResults) == 0 {
		return nil
	}
	result := s.deleteResults[0]
	s.deleteResults = s.deleteResults[1:]
	return result
}

// fakeProcess answers its script in order, then reports a running process.
type fakeProcess struct {
	mu        sync.Mutex
	script    []pollResult
	polls     []time.Time
	output    processOutput
	outputErr error
	outputs   int
	onPoll    func()
}

func (p *fakeProcess) Poll(ctx context.Context) (processState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.polls = append(p.polls, time.Now())
	if p.onPoll != nil {
		p.onPoll()
	}
	if ctx.Err() != nil {
		return processState{}, ctx.Err()
	}
	if len(p.script) == 0 {
		return processState{}, nil
	}
	next := p.script[0]
	p.script = p.script[1:]
	return next.state, next.err
}

func (p *fakeProcess) Output(context.Context) (processOutput, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.outputs++
	return p.output, p.outputErr
}

func (p *fakeProcess) pollTimes() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]time.Time(nil), p.polls...)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newLogger() (*slog.Logger, *syncBuffer) {
	logs := &syncBuffer{}
	return slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})), logs
}

func testRequest() scaler.StartRequest {
	return scaler.StartRequest{
		Name:      "runner-1",
		JITConfig: testJITConfig,
		Pool: config.Pool{
			Name:       "linux",
			Kits:       []config.Kit{{Ref: "docker.io/sbx/shell:latest"}},
			JobTimeout: 2 * time.Hour,
		},
	}
}
