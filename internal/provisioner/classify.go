package provisioner

import (
	"errors"
	"io"
	"net"
	"net/url"

	sandbox "github.com/docker/sandbox-sdk/go"
)

type errorClass int

const (
	// transientError is expected to pass by itself: the call is retried.
	transientError errorClass = iota
	// goneError means the sandbox or the process in it does not exist anymore, or the sandbox is stopped
	// or being deleted and so has no runner: the pool deletes it next.
	goneError
	// permanentError is not expected to pass: a retry is useless unless the cause is fixed elsewhere.
	permanentError
)

var transientAPIErrors = []error{
	sandbox.ErrUnavailable,
	sandbox.ErrRateLimited,
	sandbox.ErrResourceExhausted,
	sandbox.ErrInternal,
	sandbox.ErrUpstreamError,
	sandbox.ErrDeadlineExceeded,
}

// classify sorts the error of an SDK call. Anything that is neither a network failure nor an
// API error known to be temporary is permanent, such as a refused credential or an undecodable answer.
func classify(err error) errorClass {
	if isMissing(err) || errors.Is(err, sandbox.ErrSandboxNotRunning) {
		return goneError
	}
	for _, transient := range transientAPIErrors {
		if errors.Is(err, transient) {
			return transientError
		}
	}
	var apiErr *sandbox.Error
	if errors.As(err, &apiErr) {
		return permanentError
	}
	var urlErr *url.Error
	var netErr net.Error
	if errors.As(err, &urlErr) || errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return transientError
	}
	return permanentError
}
