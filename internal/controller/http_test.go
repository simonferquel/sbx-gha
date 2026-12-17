package controller

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"

	"github.com/simonferquel/sbx-gha/internal/metrics"
)

// pipeListener serves connections made through net.Pipe, which synctest can follow, unlike sockets.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) isClosed() bool {
	select {
	case <-l.closed:
		return true
	default:
		return false
	}
}

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

// serveOnPipe makes the controller serve its HTTP endpoints on a pipe listener and returns a getter of its paths.
func (h *harness) serveOnPipe() (*pipeListener, func(path string) (status int, body string)) {
	listener := newPipeListener()
	h.httpServer = listener
	h.metrics = metrics.New("test", "abc")
	client := &http.Client{Transport: &http.Transport{DialContext: listener.dial, DisableKeepAlives: true}}
	return listener, func(path string) (int, string) {
		resp, err := client.Get("http://controller" + path)
		if err != nil {
			return 0, err.Error()
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
}

func notListening(body string) []string {
	return strings.Fields(body)
}

func TestReadyzNamesPoolsUntilTheirListenersRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 0), testPool("b", 0))
		h.lookup = func(pool string, attempt int) error {
			if pool == "b" && attempt <= 2 {
				return errors.New("github unavailable")
			}
			return nil
		}
		_, get := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()

		status, body := get("/readyz")
		if status != http.StatusServiceUnavailable || !slices.Equal(notListening(body), []string{"b"}) {
			t.Fatalf("before b listens: /readyz = %d %q, want 503 naming only b", status, body)
		}

		time.Sleep(3 * time.Second)
		synctest.Wait()
		if status, body := get("/readyz"); status != http.StatusOK {
			t.Errorf("once every pool listens: /readyz = %d %q, want 200", status, body)
		}
	})
}

func TestReadyzFailsWhileAListenerRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 0))
		h.listen = func(_ string, call int, ctx context.Context, _ listener.Scaler) error {
			if call == 1 {
				return errors.New("session expired")
			}
			<-ctx.Done()
			return ctx.Err()
		}
		_, get := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()

		status, body := get("/readyz")
		if status != http.StatusServiceUnavailable || !slices.Equal(notListening(body), []string{"a"}) {
			t.Fatalf("while restarting: /readyz = %d %q, want 503 naming a", status, body)
		}
		_, exposition := get("/metrics")
		for _, line := range []string{`sbx_gha_pool_listening{pool="a"} 0`, `sbx_gha_listener_restarts_total{pool="a"} 1`} {
			if !strings.Contains(exposition, line+"\n") {
				t.Errorf("while restarting: /metrics lacks %q", line)
			}
		}

		time.Sleep(initialBackoff)
		synctest.Wait()
		if status, body := get("/readyz"); status != http.StatusOK {
			t.Fatalf("after the restart: /readyz = %d %q, want 200", status, body)
		}
		_, exposition = get("/metrics")
		if !strings.Contains(exposition, `sbx_gha_pool_listening{pool="a"} 1`+"\n") {
			t.Error("after the restart: /metrics does not report the pool as listening")
		}
	})
}

func TestHealthzAnswersOKWhileNoPoolListens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 0))
		h.lookup = func(string, int) error { return errors.New("github unavailable") }
		_, get := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()

		if status, body := get("/healthz"); status != http.StatusOK || body != "ok\n" {
			t.Errorf("/healthz = %d %q, want 200 ok", status, body)
		}
	})
}

func TestMetricsReportThePoolsRunners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 1))
		h.listen = func(_ string, _ int, ctx context.Context, sc listener.Scaler) error {
			msg := &scaleset.RunnerScaleSetMessage{Statistics: &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 1}}
			if err := sc.Scale(ctx, msg); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}
		_, get := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()

		status, exposition := get("/metrics")

		if status != http.StatusOK {
			t.Fatalf("/metrics status = %d, want 200", status)
		}
		for _, line := range []string{
			`sbx_gha_pool_runners{pool="a",state="idle"} 2`,
			`sbx_gha_pool_assigned_jobs{pool="a"} 1`,
			`sbx_gha_pool_runners_min{pool="a"} 1`,
			`sbx_gha_pool_runners_max{pool="a"} 3`,
			`sbx_gha_runner_starts_total{pool="a",result="success"} 2`,
			`sbx_gha_build_info{commit="abc",version="test"} 1`,
		} {
			if !strings.Contains(exposition, line+"\n") {
				t.Errorf("/metrics lacks %q", line)
			}
		}
	})
}

func TestUnknownPathAnswersNotFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 0))
		_, get := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()

		if status, _ := get("/nope"); status != http.StatusNotFound {
			t.Errorf("GET /nope = %d, want 404", status)
		}
	})
}

func TestEndpointsAnswerOnlyGet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 0))
		listener, _ := h.serveOnPipe()
		stop := h.start()
		defer stop()
		synctest.Wait()
		client := &http.Client{Transport: &http.Transport{DialContext: listener.dial, DisableKeepAlives: true}}

		resp, err := client.Post("http://controller/metrics", "text/plain", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST /metrics = %d, want 405", resp.StatusCode)
		}
	})
}

func TestShutdownClosesTheHTTPServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 0))
		listener, get := h.serveOnPipe()
		stop := h.start()
		synctest.Wait()
		if status, _ := get("/healthz"); status != http.StatusOK {
			t.Fatalf("/healthz = %d before shutdown, want 200", status)
		}

		stop()

		if !listener.isClosed() {
			t.Error("the HTTP listener is still open after Run returned")
		}
		if status, _ := get("/healthz"); status != 0 {
			t.Errorf("/healthz = %d after shutdown, want a connection error", status)
		}
	})
}

func TestShutdownKeepsHealthzAnsweringUntilThePoolsAreDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(2, testPool("a", 0))
		h.closeDelay = 5 * time.Second
		_, get := h.serveOnPipe()
		stop := h.start()
		synctest.Wait()
		done := make(chan struct{})
		go func() { stop(); close(done) }()
		synctest.Wait()

		if status, body := get("/healthz"); status != http.StatusOK || body != "ok\n" {
			t.Errorf("during shutdown: /healthz = %d %q, want 200 ok", status, body)
		}
		status, body := get("/readyz")
		if status != http.StatusServiceUnavailable || !slices.Equal(notListening(body), []string{"a"}) {
			t.Errorf("during shutdown: /readyz = %d %q, want 503 naming a", status, body)
		}
		<-done
	})
}

func TestListenerGetsTheLoggerOnlyAtDebugLevel(t *testing.T) {
	for _, tt := range []struct {
		level      slog.Level
		wantLogger bool
	}{{slog.LevelInfo, false}, {slog.LevelWarn, false}, {slog.LevelDebug, true}} {
		t.Run(tt.level.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(2, testPool("a", 0))
				h.logLevel = tt.level
				stop := h.start()
				defer stop()
				synctest.Wait()

				h.mu.Lock()
				got := h.calls["a"][0].cfg.Logger != nil
				h.mu.Unlock()

				if got != tt.wantLogger {
					t.Errorf("listener has a logger = %v, want %v", got, tt.wantLogger)
				}
			})
		})
	}
}
