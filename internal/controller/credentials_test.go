package controller

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/simonferquel/sbx-gha/internal/config"
)

func envFrom(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestLoadCredentialsNamesEveryMissingVariable(t *testing.T) {
	_, err := LoadCredentials(&config.Config{}, envFrom(nil))

	if err == nil {
		t.Fatal("LoadCredentials() = nil, want an error")
	}
	for _, name := range []string{EnvDockerUsername, EnvDockerPAT, EnvGitHubToken} {
		if want := "environment variable " + name + " is not set"; !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestLoadCredentialsReadsPersonalAccessToken(t *testing.T) {
	env := envFrom(map[string]string{EnvDockerUsername: "me", EnvDockerPAT: "dckr", EnvGitHubToken: "ghp"})

	creds, err := LoadCredentials(&config.Config{}, env)

	if err != nil {
		t.Fatalf("LoadCredentials() = %v", err)
	}
	if creds.DockerUsername != "me" || creds.DockerPAT != "dckr" || creds.GitHubToken != "ghp" {
		t.Errorf("LoadCredentials() = %+v, want the three variables", creds)
	}
}

func TestLoadCredentialsWithAppNeedsNoGitHubTokenButReadsKey(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyFile, []byte("pem-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{GitHub: config.GitHub{App: &config.GitHubApp{PrivateKeyFile: keyFile}}}
	env := envFrom(map[string]string{EnvDockerUsername: "me", EnvDockerPAT: "dckr"})

	creds, err := LoadCredentials(cfg, env)

	if err != nil {
		t.Fatalf("LoadCredentials() = %v", err)
	}
	if creds.GitHubAppPrivateKey != "pem-content" || creds.GitHubToken != "" {
		t.Errorf("LoadCredentials() = %+v, want the key from the file and no token", creds)
	}
}

func TestLoadCredentialsFailsOnUnreadablePrivateKey(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.pem")
	cfg := &config.Config{GitHub: config.GitHub{App: &config.GitHubApp{PrivateKeyFile: missing}}}
	env := envFrom(map[string]string{EnvDockerUsername: "me", EnvDockerPAT: "dckr"})

	_, err := LoadCredentials(cfg, env)

	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("LoadCredentials() = %v, want an error naming %s", err, missing)
	}
}

func TestLoadCredentialsTreatsBlankVariableAsMissing(t *testing.T) {
	env := envFrom(map[string]string{EnvDockerUsername: "me", EnvDockerPAT: " \t\n", EnvGitHubToken: "ghp"})

	_, err := LoadCredentials(&config.Config{}, env)

	if err == nil || !strings.Contains(err.Error(), "environment variable "+EnvDockerPAT+" is not set") {
		t.Fatalf("LoadCredentials() = %v, want %s reported as not set", err, EnvDockerPAT)
	}
}

func TestLoadCredentialsForLocalSandboxesNeedsNoDockerVariables(t *testing.T) {
	cfg := &config.Config{Sandboxes: config.Sandboxes{Deployment: config.DeploymentLocal}}

	creds, err := LoadCredentials(cfg, envFrom(map[string]string{EnvGitHubToken: "ghp"}))

	if err != nil {
		t.Fatalf("LoadCredentials() = %v", err)
	}
	if creds.GitHubToken != "ghp" {
		t.Errorf("GitHubToken = %q, want ghp", creds.GitHubToken)
	}
}

func TestLoadCredentialsForLocalSandboxesIgnoresDockerVariables(t *testing.T) {
	cfg := &config.Config{Sandboxes: config.Sandboxes{Deployment: config.DeploymentLocal}}
	env := envFrom(map[string]string{EnvDockerUsername: "me", EnvDockerPAT: "dckr", EnvGitHubToken: "ghp"})

	creds, err := LoadCredentials(cfg, env)

	if err != nil {
		t.Fatalf("LoadCredentials() = %v", err)
	}
	if creds.DockerUsername != "" || creds.DockerPAT != "" {
		t.Errorf("LoadCredentials() = %+v, want the Docker variables left unread", creds)
	}
}

func TestLoadCredentialsForLocalSandboxesStillNeedsTheGitHubToken(t *testing.T) {
	cfg := &config.Config{Sandboxes: config.Sandboxes{Deployment: config.DeploymentLocal}}

	_, err := LoadCredentials(cfg, envFrom(nil))

	if err == nil || !strings.Contains(err.Error(), EnvGitHubToken) || strings.Contains(err.Error(), "DOCKER") {
		t.Fatalf("LoadCredentials() = %v, want only %s reported as missing", err, EnvGitHubToken)
	}
}
