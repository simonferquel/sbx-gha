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
	// MaxKitsPerPool is the largest number of kits a pool can declare.
	MaxKitsPerPool = 16
)

// sandboxSizes are the size presets defined by the Size type in
// github.com/docker/sandbox-sdk (go/spec.go).
var sandboxSizes = []string{"micro", "small", "medium", "large", "xl", "xxl"}

// Config is the whole configuration file.
type Config struct {
	// GitHub says where the runners register and how the controller authenticates.
	GitHub GitHub `yaml:"github" doc:"required"`
	// Controller tunes the controller process.
	Controller Controller `yaml:"controller"`
	// Pools declares the runner pools. At least one is required.
	Pools []Pool `yaml:"pools" doc:"required"`
}

// GitHub identifies the GitHub account the runners serve.
type GitHub struct {
	// URL is the organization, repository or enterprise URL, for example https://github.com/my-org.
	// It must be an absolute https URL with a path.
	URL string `yaml:"url" doc:"required"`
	// App authenticates as a GitHub App. When absent, a personal access token is used, which is meant for development.
	App *GitHubApp `yaml:"app"`
}

// GitHubApp holds the identity of the GitHub App installation. It contains no secret: only the path of the private key file.
type GitHubApp struct {
	// ClientID is the client ID of the GitHub App.
	ClientID string `yaml:"clientID" doc:"required"`
	// InstallationID is the ID of the installation of the App on the account named by the URL.
	InstallationID int64 `yaml:"installationID" doc:"required"`
	// PrivateKeyFile is the path of the PEM file holding the App private key. The file is not read when the configuration is validated.
	PrivateKeyFile string `yaml:"privateKeyFile" doc:"required"`
}

// Controller holds settings of the controller process.
type Controller struct {
	// MaxConcurrentCreates bounds the number of sandboxes being created at the same time, across all pools. It must be at least 1.
	MaxConcurrentCreates int `yaml:"maxConcurrentCreates" doc:"default=10"`
}

// Pool is a set of runners built from the same kits. Jobs select it through runs-on.
type Pool struct {
	// Name identifies the pool and is the name to use in runs-on. It must be unique and contain no whitespace.
	Name string `yaml:"name" doc:"required"`
	// Labels are extra labels carried by the runners of the pool. They must not be empty or contain whitespace.
	Labels []string `yaml:"labels"`
	// Kits are the sandbox kits installed in each runner sandbox, from 1 to 16, with distinct references.
	Kits []Kit `yaml:"kits" doc:"required"`
	// Size is the sandbox size preset: micro, small, medium, large, xl or xxl. When absent, the sandbox service default applies.
	Size string `yaml:"size"`
	// MinRunners is the number of runners kept ready when no job is queued. It must be at least 0.
	MinRunners int `yaml:"minRunners" doc:"default=0"`
	// MaxRunners is the largest number of runners the pool can have at the same time. It must be at least 1 and at least minRunners.
	MaxRunners int `yaml:"maxRunners" doc:"required"`
	// JobTimeout is the longest a runner may live to run its job, in Go duration syntax such as 90m or 2h. It must be positive.
	JobTimeout time.Duration `yaml:"jobTimeout" doc:"default=6h"`
}

// Kit is a sandbox kit to install. It is written either as a reference alone
// (docker.io/my-org/toolchain:1.27) or as a mapping with the reference and its arguments.
type Kit struct {
	// Ref is the OCI reference of the kit.
	Ref string `yaml:"ref" doc:"required"`
	// Args are the arguments passed to the kit, by name.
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
