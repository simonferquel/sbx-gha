package provisioner

import (
	"context"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"

	"github.com/simonferquel/sbx-gha/internal/config"
)

// The interfaces below are the only part of the SDK the provisioner uses. The SDK specs and options
// are opaque, so they are described by plain structs that tests can inspect.

type sandboxSpec struct {
	DisplayName string
	Kits        []config.Kit
	Size        sandbox.Size
	Labels      map[string]string
	// Environment is set instead of Labels by the deployments that refuse labels.
	Environment    map[string]string
	Timeout        time.Duration
	OnTimeout      sandbox.OnTimeout
	IdempotencyKey string
	// WithoutDefaultSecrets keeps the secrets the account marks as default out of the sandbox.
	WithoutDefaultSecrets bool
}

type processSpec struct {
	Args []string
	Dir  string
	Env  []string
	Tag  string
}

type processState struct {
	Exited   bool
	ExitCode *int
}

type processOutput struct {
	Tail     []byte
	ExitCode *int
}

type sandboxAPI interface {
	Create(ctx context.Context, spec sandboxSpec) (sandboxHandle, error)
	// List returns every sandbox of the account. The service cannot filter by name prefix or by label,
	// and the entries carry no markers until they are refreshed.
	List(ctx context.Context) ([]listedSandbox, error)
}

// listedSandbox is a sandbox found by List.
type listedSandbox interface {
	sandboxHandle
	DisplayName() string
	CreatedAt() time.Time
	// Refresh loads what List leaves out, the markers in particular.
	Refresh(ctx context.Context) error
	// Markers returns the values that identify the runner sandboxes of a provisioner, under the names of
	// the labels, whether the deployment keeps them as labels or in the environment.
	Markers() map[string]string
	// FindProcess returns the process started with the tag and whether it is running, or a nil handle when there is none.
	FindProcess(ctx context.Context, tag string) (process processHandle, running bool, err error)
}

type sandboxHandle interface {
	ID() string
	StartProcess(ctx context.Context, spec processSpec) (processHandle, error)
	RenewTimeout(ctx context.Context, timeout time.Duration) error
	Delete(ctx context.Context) error
}

type processHandle interface {
	Poll(ctx context.Context) (processState, error)
	Output(ctx context.Context) (processOutput, error)
}

// outputWindow is how many stream sequence numbers before the last one are read when fetching the tail
// of the output: it bounds the read whether a sequence number counts a chunk or a byte.
const outputWindow = 64

type sdkAPI struct {
	client               *sandbox.Client
	markersInEnvironment bool
}

func (a sdkAPI) Create(ctx context.Context, spec sandboxSpec) (sandboxHandle, error) {
	options := []sandbox.CreateOption{
		sandbox.WithCreateDisplayName(spec.DisplayName),
		sandbox.WithIdempotencyKey(spec.IdempotencyKey),
		sandbox.WithSpecSize(spec.Size),
	}
	if len(spec.Labels) > 0 {
		options = append(options, sandbox.WithSpecLabels(spec.Labels))
	}
	if len(spec.Environment) > 0 {
		options = append(options, sandbox.WithSpecEnvironment(spec.Environment))
	}
	if spec.Timeout > 0 {
		options = append(options, sandbox.WithSpecTimeout(spec.Timeout))
	}
	if spec.OnTimeout != "" {
		options = append(options, sandbox.WithSpecOnTimeout(spec.OnTimeout))
	}
	if spec.WithoutDefaultSecrets {
		options = append(options, sandbox.WithoutSpecAutomaticBinding())
	}
	for _, kit := range spec.Kits {
		options = append(options, sandbox.WithSpecKitArgs(kit.Ref, kit.Args))
	}
	created, err := a.client.Sandboxes.Create(ctx, options...)
	if err != nil {
		return nil, err
	}
	return sdkSandbox{Sandbox: created}, nil
}

type sdkSandbox struct {
	*sandbox.Sandbox
	markersInEnvironment bool
}

func (s sdkSandbox) StartProcess(ctx context.Context, spec processSpec) (processHandle, error) {
	cmd := s.Command(spec.Args[0], spec.Args[1:]...)
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env
	started, err := cmd.Start(ctx, sandbox.WithProcessTag(spec.Tag))
	if err != nil {
		return nil, err
	}
	return sdkProcess{started}, nil
}

func (s sdkSandbox) Delete(ctx context.Context) error { return s.Sandbox.Delete(ctx) }

type sdkProcess struct{ *sandbox.Process }

func (p sdkProcess) Poll(ctx context.Context) (processState, error) {
	if err := p.Refresh(ctx); err != nil {
		return processState{}, err
	}
	info := p.Info()
	return processState{Exited: info.Status == sandbox.ProcessStatusExited, ExitCode: info.ExitCode}, nil
}

func (p sdkProcess) Output(ctx context.Context) (processOutput, error) {
	from := uint64(0)
	if last := p.Info().LastStreamSequence; last > outputWindow {
		from = last - outputWindow
	}
	read, err := p.ReadOutput(ctx, from)
	result := processOutput{Tail: read.Combined()}
	if read.Exited != nil {
		result.ExitCode = &read.Exited.ExitCode
	}
	return result, err
}

func (a sdkAPI) List(ctx context.Context) ([]listedSandbox, error) {
	var listed []listedSandbox
	for found, err := range a.client.Sandboxes.List(ctx, sandbox.ListSandboxesOptions{}) {
		if err != nil {
			return nil, err
		}
		listed = append(listed, sdkSandbox{Sandbox: found, markersInEnvironment: a.markersInEnvironment})
	}
	return listed, nil
}

func (s sdkSandbox) CreatedAt() time.Time { return s.Info().CreatedAt }

func (s sdkSandbox) Markers() map[string]string {
	if s.markersInEnvironment {
		return markersFromEnvironment(s.Info().Environment)
	}
	return s.Info().Labels
}

func (s sdkSandbox) FindProcess(ctx context.Context, tag string) (processHandle, bool, error) {
	var found *sandbox.Process
	for candidate, err := range s.Processes(ctx, sandbox.ListProcessesOptions{Tag: tag}) {
		if err != nil {
			return nil, false, err
		}
		if found == nil || candidate.Status() == sandbox.ProcessStatusRunning {
			found = candidate
		}
		if found.Status() == sandbox.ProcessStatusRunning {
			break
		}
	}
	if found == nil {
		return nil, false, nil
	}
	return sdkProcess{found}, found.Status() == sandbox.ProcessStatusRunning, nil
}
