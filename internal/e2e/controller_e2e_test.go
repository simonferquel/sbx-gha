//go:build e2e

package e2e

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"time"
)

// eventLog collects the parsed lines of the controller log.
type eventLog struct {
	mu     sync.Mutex
	events []Event
}

func (l *eventLog) add(event Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *eventLog) since(offset int) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Event(nil), l.events[offset:]...)
}

func (l *eventLog) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events)
}

// controllerProcess is a running `sbx-gha run`. Its output goes to the test log and its events to the log
// of events. It is safe to call stop and kill more than once.
type controllerProcess struct {
	cmd    *exec.Cmd
	events *eventLog
	exited chan struct{}
	exit   error
}

func startController(t *testing.T, binary, configPath string) *controllerProcess {
	t.Helper()
	cmd := exec.Command(binary, "run", "--config", configPath)
	cmd.Env = os.Environ()
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	process := &controllerProcess{cmd: cmd, events: &eventLog{}, exited: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the controller: %v", err)
	}

	var readers sync.WaitGroup
	for _, stream := range []io.Reader{stderr, stdout} {
		readers.Add(1)
		go func() {
			defer readers.Done()
			process.relay(t, stream)
		}()
	}
	go func() {
		readers.Wait()
		process.exit = cmd.Wait()
		close(process.exited)
	}()
	t.Cleanup(func() {
		process.kill()
		<-process.exited
	})
	return process
}

func (p *controllerProcess) relay(t *testing.T, stream io.Reader) {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		t.Logf("controller: %s", line)
		if event, ok := ParseLine(line); ok {
			p.events.add(event)
		}
	}
}

func (p *controllerProcess) alive() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

func (p *controllerProcess) kill() {
	if p.alive() {
		_ = p.cmd.Process.Kill()
	}
}

// stop sends SIGTERM and returns the exit error of the process, nil for exit code 0.
func (p *controllerProcess) stop(timeout time.Duration) error {
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("sending SIGTERM: %w", err)
	}
	select {
	case <-p.exited:
		return p.exit
	case <-time.After(timeout):
		return fmt.Errorf("the controller did not exit within %v of SIGTERM", timeout)
	}
}

var errAborted = errors.New("aborted")

// waitForEvent polls the log of events from offset on until want matches. It fails when abort matches, when
// the process exits, when the timeout elapses or when the context ends.
func (p *controllerProcess) waitForEvent(ctx context.Context, offset int, timeout time.Duration, want, abort func(Event) bool) (Event, error) {
	deadline := time.After(timeout)
	for {
		for _, event := range p.events.since(offset) {
			if want(event) {
				return event, nil
			}
			if abort != nil && abort(event) {
				return event, errAborted
			}
		}
		select {
		case <-p.exited:
			return Event{}, fmt.Errorf("the controller exited: %w", cmp.Or(p.exit, errors.New("exit code 0")))
		case <-deadline:
			return Event{}, fmt.Errorf("no matching controller event within %v", timeout)
		case <-ctx.Done():
			return Event{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
