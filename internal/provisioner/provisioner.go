// Package provisioner runs each runner in a Docker cloud sandbox created with the sandbox SDK.
package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	sandbox "github.com/docker/sandbox-sdk/go"

	"github.com/simonferquel/sbx-gha/internal/scaler"
)

const (
	defaultRunnerCommand = "/home/agent/actions-runner/run.sh"
	defaultRunnerDir     = "/home/agent/actions-runner"

	// The 2500 requests per minute allowed per account are shared by three costs. A waiting runner
	// costs one request per interval: 6 per minute at the default. Creating a sandbox polls its
	// operation every poll interval of the SDK client (1 second by default) for the 5 seconds or so
	// of the creation, so 10 creations in parallel cost about 600 requests per minute. Deleting
	// polls the same way for about a second.
	defaultWaitInterval = 10 * time.Second

	jitConfigVariable = "ACTIONS_RUNNER_INPUT_JITCONFIG"
	runnerProcessTag  = "sbx-gha-runner"
	poolLabel         = "sbx-gha-pool"
	runnerLabel       = "sbx-gha-runner"
	installationLabel = "sbx-gha-installation"

	poolVariable         = "SBX_GHA_POOL"
	runnerVariable       = "SBX_GHA_RUNNER"
	installationVariable = "SBX_GHA_INSTALLATION"

	// Accepted by the service as an idempotency key: at most 128 of letters, digits and ._:-.
	idempotencyKeyPrefix = "sbx-gha-create-"

	cleanupTimeout = 30 * time.Second
)

// Options tunes a Provisioner. The zero value is usable.
type Options struct {
	// RunnerCommand starts the runner in the sandbox. It defaults to the run script of the runner kit.
	RunnerCommand []string
	// RunnerDir is the working directory of the runner command.
	RunnerDir string
	// WaitInterval is the time between two checks of a runner process. It defaults to 10 seconds.
	WaitInterval time.Duration
	// Installation is an opaque identifier of the GitHub target the runners belong to. When it is not empty,
	// sandboxes are labelled with it and Existing only returns sandboxes that carry it, so that two
	// controllers of different GitHub targets sharing a Docker account never take each other's runners.
	Installation string
	// WithoutSandboxDeadline says the deployment cannot delete a sandbox after a time limit, as the local
	// daemon: the sandboxes are created without one, and the deadline the provisioner enforces on every
	// runner is the only time limit.
	WithoutSandboxDeadline bool
	// MarkersInEnvironment says the deployment refuses labels, as the local daemon: the markers that identify
	// the sandboxes of a runner are then environment variables of the sandbox instead.
	MarkersInEnvironment bool
	// Logger receives the logs. When nil, logs are discarded.
	Logger *slog.Logger
}

// Provisioner implements scaler.Provisioner on Docker cloud sandboxes.
type Provisioner struct {
	api    sandboxAPI
	opts   Options
	logger *slog.Logger
}

var _ scaler.Provisioner = (*Provisioner)(nil)

// New returns a Provisioner creating its sandboxes through client. The SDK waits for the creation and
// the deletion of a sandbox by polling at the poll interval of the client, 1 second by default: the
// caller should build the client with a longer one (sandbox.WithClientPollInterval) to spare the
// request budget of the account.
func New(client *sandbox.Client, opts Options) *Provisioner {
	return newProvisioner(sdkAPI{client: client, markersInEnvironment: opts.MarkersInEnvironment}, opts)
}

func newProvisioner(api sandboxAPI, opts Options) *Provisioner {
	if len(opts.RunnerCommand) == 0 {
		opts.RunnerCommand = []string{defaultRunnerCommand}
	}
	if opts.RunnerDir == "" {
		opts.RunnerDir = defaultRunnerDir
	}
	if opts.WaitInterval <= 0 {
		opts.WaitInterval = defaultWaitInterval
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Provisioner{api: api, opts: opts, logger: opts.Logger}
}

// Start creates the sandbox of a runner and starts the runner process in it. The sandbox is deleted
// when the process cannot be started.
func (p *Provisioner) Start(ctx context.Context, req scaler.StartRequest) (scaler.Instance, error) {
	spec, err := specFor(req)
	if err != nil {
		return nil, err
	}
	if p.opts.WithoutSandboxDeadline {
		spec.Timeout, spec.OnTimeout = 0, ""
	}
	if p.opts.Installation != "" {
		spec.Labels[installationLabel] = p.opts.Installation
	}
	if p.opts.MarkersInEnvironment {
		spec.Environment = environmentFromMarkers(spec.Labels)
		spec.Labels = nil
	}
	redact := redactor(req.JITConfig)
	startedAt := time.Now()
	created, err := p.api.Create(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("create sandbox for runner %s: %s", req.Name, redact.describe(err))
	}
	logger := p.logger.With("runner", req.Name, "sandbox", created.ID())
	process, err := created.StartProcess(ctx, processSpec{
		Args: p.opts.RunnerCommand,
		Dir:  p.opts.RunnerDir,
		Env:  []string{jitConfigVariable + "=" + req.JITConfig},
		Tag:  runnerProcessTag,
	})
	if err != nil {
		p.discard(ctx, created, redact, logger)
		return nil, fmt.Errorf("start runner process in sandbox %s: %s", created.ID(), redact.describeWithoutMessage(err))
	}
	logger.Info("runner started")
	inst := newInstance(created, process, req.Pool.JobTimeout, startedAt)
	inst.withoutSandboxDeadline = p.opts.WithoutSandboxDeadline
	inst.interval = p.opts.WaitInterval
	inst.jitter = jitterWithin(0.2)
	inst.redact = redact
	inst.logger = logger
	return inst, nil
}

func (p *Provisioner) discard(ctx context.Context, created sandboxHandle, redact redactor, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := created.Delete(ctx); err != nil && !isMissing(err) {
		logger.Warn("delete sandbox after a failed runner start", "error", redact.describe(err))
	}
}

// markerVariables maps each marker, named after its label, to the environment variable that carries it.
var markerVariables = map[string]string{
	poolLabel:         poolVariable,
	runnerLabel:       runnerVariable,
	installationLabel: installationVariable,
}

func environmentFromMarkers(markers map[string]string) map[string]string {
	environment := make(map[string]string, len(markers))
	for label, value := range markers {
		environment[markerVariables[label]] = value
	}
	return environment
}

// markersFromEnvironment returns the markers an environment carries, named after their labels. The
// environment of a sandbox holds more than the markers, such as the variables of its image and kits.
func markersFromEnvironment(environment map[string]string) map[string]string {
	markers := map[string]string{}
	for label, variable := range markerVariables {
		if value, ok := environment[variable]; ok {
			markers[label] = value
		}
	}
	return markers
}

func specFor(req scaler.StartRequest) (sandboxSpec, error) {
	size, err := sizeFor(req.Pool.Size)
	if err != nil {
		return sandboxSpec{}, err
	}
	return sandboxSpec{
		DisplayName:    req.Name,
		Kits:           req.Pool.Kits,
		Size:           size,
		Labels:         map[string]string{poolLabel: req.Pool.Name, runnerLabel: req.Name},
		Timeout:        req.Pool.JobTimeout,
		OnTimeout:      sandbox.OnTimeoutDelete,
		IdempotencyKey: idempotencyKeyFor(req.Name),
		// The sandbox runs workflow code, which must not be able to read the secrets of the account.
		WithoutDefaultSecrets: true,
	}, nil
}

// sizeFor maps a size preset name of the configuration to the SDK constant. An empty name leaves the
// choice to the sandbox service.
func sizeFor(name string) (sandbox.Size, error) {
	if name == "" {
		return 0, nil
	}
	for size := sandbox.SizeMicro; size <= sandbox.SizeXXL; size++ {
		if size.String() == name {
			return size, nil
		}
	}
	return 0, fmt.Errorf("unknown sandbox size %q", name)
}

// idempotencyKeyFor is derived from the runner name only, so that a retried create returns the sandbox
// of the first attempt. The hash keeps the key within the characters the service accepts.
func idempotencyKeyFor(runnerName string) string {
	sum := sha256.Sum256([]byte(runnerName))
	return idempotencyKeyPrefix + hex.EncodeToString(sum[:])
}

func isMissing(err error) bool {
	return errors.Is(err, sandbox.ErrNotFound) || errors.Is(err, sandbox.ErrGone)
}

// redactor hides the JIT config from text that may echo the environment of the runner process.
type redactor string

func (r redactor) text(s string) string {
	if r == "" {
		return s
	}
	return strings.ReplaceAll(s, string(r), "[REDACTED]")
}

// describe adds the field an API error refused, which the message of the SDK leaves out: a field name is not a secret.
func (r redactor) describe(err error) string {
	description := r.text(err.Error())
	var apiErr *sandbox.Error
	if errors.As(err, &apiErr) && apiErr.Details.Field != "" {
		description += " (field " + apiErr.Details.Field + ")"
	}
	return description
}

// describeWithoutMessage drops the message of an API error, which may quote the request that was refused.
func (r redactor) describeWithoutMessage(err error) string {
	var apiErr *sandbox.Error
	if !errors.As(err, &apiErr) {
		return r.describe(err)
	}
	description := fmt.Sprintf("HTTP %d %s", apiErr.StatusCode, apiErr.Code)
	if apiErr.Details.Reason != "" {
		description += " (reason " + apiErr.Details.Reason + ")"
	}
	if apiErr.Details.Field != "" {
		description += " (field " + apiErr.Details.Field + ")"
	}
	if apiErr.RequestID != "" {
		description += " (request " + apiErr.RequestID + ")"
	}
	return description
}
