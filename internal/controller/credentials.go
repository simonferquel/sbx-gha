package controller

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/simonferquel/sbx-gha/internal/config"
)

// Environment variables the controller reads its credentials from.
const (
	EnvDockerUsername = "SBX_GHA_DOCKER_USERNAME"
	EnvDockerPAT      = "SBX_GHA_DOCKER_PAT"
	EnvGitHubToken    = "SBX_GHA_GITHUB_TOKEN"
)

// Credentials holds the secrets the controller authenticates with.
type Credentials struct {
	DockerUsername string
	DockerPAT      string
	// GitHubToken is the personal access token, set when the configuration has no GitHub App.
	GitHubToken string
	// GitHubAppPrivateKey is the PEM content of the GitHub App key, set when the configuration has a GitHub App.
	GitHubAppPrivateKey string
}

// Secrets returns the values that must never appear in logs or errors.
func (c Credentials) Secrets() []string {
	return []string{c.DockerPAT, c.GitHubToken, c.GitHubAppPrivateKey}
}

// LoadCredentials reads the credentials the configuration needs from the environment, and the GitHub App key from its file.
// The Docker credentials are needed, and read, only by the cloud deployment: the local daemon uses its own login.
// A variable that is empty or only whitespace counts as missing. The returned error names every missing variable and never contains a credential.
func LoadCredentials(cfg *config.Config, getenv func(string) string) (Credentials, error) {
	var creds Credentials
	var required []string
	if !cfg.Sandboxes.Local() {
		creds.DockerUsername = getenv(EnvDockerUsername)
		creds.DockerPAT = getenv(EnvDockerPAT)
		required = append(required, EnvDockerUsername, EnvDockerPAT)
	}
	if cfg.GitHub.App == nil {
		creds.GitHubToken = getenv(EnvGitHubToken)
		required = append(required, EnvGitHubToken)
	}

	var problems []error
	for _, name := range required {
		if strings.TrimSpace(getenv(name)) == "" {
			problems = append(problems, fmt.Errorf("environment variable %s is not set", name))
		}
	}
	if cfg.GitHub.App != nil {
		key, err := os.ReadFile(cfg.GitHub.App.PrivateKeyFile)
		if err != nil {
			problems = append(problems, fmt.Errorf("read github.app.privateKeyFile: %w", err))
		}
		creds.GitHubAppPrivateKey = string(key)
	}
	if len(problems) > 0 {
		return Credentials{}, errors.Join(problems...)
	}
	return creds, nil
}
