package provisioner

import (
	"fmt"
	"testing"

	sandbox "github.com/docker/sandbox-sdk/go"
)

func TestClassifySortsTheRefusalsOfALocalDaemon(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want errorClass
	}{
		{"the SDK refusing an input the deployment lacks", fmt.Errorf("%w: input on_timeout of sandbox.create", sandbox.ErrNotSupported), permanentError},
		{"the daemon refusing a timeout", &sandbox.Error{StatusCode: 400, Code: sandbox.ErrorCodeUnsupported, Details: sandbox.ErrorDetails{Field: "timeout_seconds"}}, permanentError},
		{"the daemon refusing a size larger than the host", &sandbox.Error{StatusCode: 400, Code: sandbox.ErrorCodeInvalidArgument, Details: sandbox.ErrorDetails{Field: "resources"}}, permanentError},
		{"the daemon without a login", &sandbox.Error{StatusCode: 401, Code: sandbox.ErrorCodeUnauthenticated}, permanentError},
		{"the daemon out of exec capacity", &sandbox.Error{StatusCode: 429, Code: sandbox.ErrorCodeResourceExhausted}, transientError},
		{"the daemon without the Runtime backend", &sandbox.Error{StatusCode: 503, Code: sandbox.ErrorCodeUnavailable}, transientError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classify(tt.err); got != tt.want {
				t.Errorf("classify(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
