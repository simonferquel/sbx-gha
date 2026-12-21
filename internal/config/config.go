// Package config loads and validates the sbx-gha configuration file.
//
// The reference page docs/configuration.md is generated from the doc comments
// and struct tags in this file: run make docs after changing them.
package config

import (
	"fmt"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	// DefaultMaxConcurrentCreates is the value of controller.maxConcurrentCreates when it is absent.
	DefaultMaxConcurrentCreates = 10
	// DefaultJobTimeout is the value of a pool's jobTimeout when it is absent.
	DefaultJobTimeout = 6 * time.Hour
	// MaxPoolNameLength keeps runner names within 63 characters: a runner is named after its pool, a dash and
	// 8 hexadecimal characters. It also keeps the name far below the 256 bytes of a sandbox label value.
	MaxPoolNameLength = 54
	// MaxKitsPerPool is the largest number of kits a pool can declare.
	MaxKitsPerPool = 16

	// DeploymentCloud runs the runners on the Docker cloud sandbox service.
	DeploymentCloud = "cloud"
	// DeploymentLocal runs the runners on the sandbox daemon of the machine the controller runs on.
	DeploymentLocal = "local"
)

// sandboxSizes are the size presets defined by the Size type in
// github.com/docker/sandbox-sdk (go/spec.go).
var sandboxSizes = []string{"micro", "small", "medium", "large", "xl", "xxl"}

// The whole configuration file.
type Config struct {
	// Where the runners register and how the controller authenticates.
	GitHub GitHub `yaml:"github" doc:"required"`
	// Settings of the controller process.
	Controller Controller `yaml:"controller"`
	// Where the runner sandboxes run.
	Sandboxes Sandboxes `yaml:"sandboxes"`
	// The runner pools. At least one is required.
	Pools []Pool `yaml:"pools" doc:"required"`
}

// The GitHub account the runners serve.
type GitHub struct {
	// Organization, repository or enterprise URL, for example https://github.com/my-org.
	// It must be an absolute https URL with a path.
	URL string `yaml:"url" doc:"required"`
	// Authenticates as a GitHub App. When absent, a personal access token is used, read from SBX_GHA_GITHUB_TOKEN.
	App *GitHubApp `yaml:"app"`
}

// The identity of the GitHub App installation. It contains no secret: only the path of the private key file.
type GitHubApp struct {
	// Client ID of the GitHub App.
	ClientID string `yaml:"clientID" doc:"required"`
	// ID of the installation of the App on the account named by the URL.
	InstallationID int64 `yaml:"installationID" doc:"required"`
	// Path of the PEM file holding the App private key. The file is not read when the configuration is validated.
	PrivateKeyFile string `yaml:"privateKeyFile" doc:"required"`
}

// Settings of the controller process.
type Controller struct {
	// Bounds the number of sandboxes being created at the same time, across all pools. It must be at least 1.
	MaxConcurrentCreates int `yaml:"maxConcurrentCreates" doc:"default=10"`
	// Host and port the controller serves /healthz, /readyz and /metrics on, for example 127.0.0.1:9090 or :9090. When absent, no HTTP server is started. The endpoints use neither TLS nor authentication: bind a loopback address or a private network.
	ListenAddress string `yaml:"listenAddress"`
}

// Where the runner sandboxes run. One deployment serves every pool.
type Sandboxes struct {
	// Where the sandboxes run: cloud, the Docker cloud sandbox service, or local, the sandbox daemon of the machine the controller runs on. See the local sandboxes section of docs/operations.md before choosing local.
	Deployment string `yaml:"deployment" doc:"default=cloud"`
	// Unix socket of the sandbox daemon, or its named pipe on Windows. Only valid with the local deployment. When absent, the daemon's default location is used; the command sbx daemon status --json shows where it is.
	Socket string `yaml:"socket"`
}

// Local reports whether the sandboxes run on the local daemon. An empty deployment is the default, cloud.
func (s Sandboxes) Local() bool { return s.Deployment == DeploymentLocal }

// A set of runners built from the same kits. Jobs select it through runs-on.
type Pool struct {
	// Identifies the pool and is the name to use in runs-on. It must be unique, contain no whitespace and be at most 54 characters long. With the local deployment it may also contain only letters, digits and hyphens, and must start with a letter or digit.
	Name string `yaml:"name" doc:"required"`
	// Extra labels carried by the runners of the pool. They must not be empty or contain whitespace.
	Labels []string `yaml:"labels"`
	// Sandbox kits installed in each runner sandbox, from 1 to 16, with distinct references.
	Kits []Kit `yaml:"kits" doc:"required"`
	// Sandbox size preset: micro, small, medium, large, xl or xxl. When absent, the sandbox service default applies.
	Size string `yaml:"size"`
	// Number of runners kept ready when no job is queued. It must be at least 0.
	MinRunners int `yaml:"minRunners" doc:"default=0"`
	// Largest number of runners the pool can have at the same time. It must be at least 1 and at least minRunners.
	MaxRunners int `yaml:"maxRunners" doc:"required"`
	// Longest a runner may live to run its job, in Go duration syntax such as 90m or 2h. It must be positive. The controller deletes the sandbox of a runner older than this, counted from the creation of the sandbox or, once the runner has taken a job, from the start of the job; an idle warm runner is therefore replaced after it.
	JobTimeout time.Duration `yaml:"jobTimeout" doc:"default=6h"`
}

// A sandbox kit to install. It is written either as a reference alone
// (docker.io/my-org/toolchain:1.27) or as a mapping with the reference and its arguments.
type Kit struct {
	// OCI reference of the kit.
	Ref string `yaml:"ref" doc:"required"`
	// Arguments passed to the kit, by name.
	Args map[string]string `yaml:"args"`
}

// UnmarshalYAML accepts both the short and the long form of a kit.
func (k *Kit) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		k.Ref = node.Value
		return nil
	case yaml.MappingNode:
		return k.unmarshalMapping(node)
	default:
		return &yaml.TypeError{Errors: []string{
			fmt.Sprintf("line %d: a kit is a reference or a mapping with ref and args", node.Line),
		}}
	}
}

// unmarshalMapping checks the keys itself because Node.Decode does not honour the strict mode of the outer decoder.
func (k *Kit) unmarshalMapping(node *yaml.Node) error {
	var unknown []string
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Value != "ref" && key.Value != "args" {
			unknown = append(unknown, fmt.Sprintf("line %d: field %s not found in type config.Kit", key.Line, key.Value))
		}
	}
	if len(unknown) > 0 {
		return &yaml.TypeError{Errors: unknown}
	}
	type kitFields Kit
	return node.Decode((*kitFields)(k))
}
