package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"
	sandbox "github.com/docker/sandbox-sdk/go"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/provisioner"
)

// sandboxPollInterval is the wait between polls of a sandbox operation. It keeps the request rate
// of the whole fleet far below the 2500 requests per minute the sandbox service allows per account.
const sandboxPollInterval = 2 * time.Second

// BuildInfo identifies the running binary to GitHub.
type BuildInfo struct {
	Version string
	Commit  string
}

// Connect builds the clients of GitHub and of the sandbox service. It does not contact either service.
func Connect(cfg *config.Config, creds Credentials, build BuildInfo, logger *slog.Logger) (Dependencies, error) {
	github, err := newGitHubClient(cfg, creds, build)
	if err != nil {
		return Dependencies{}, fmt.Errorf("create the GitHub client: %w", err)
	}
	sandboxes, err := sandbox.NewCloudClient(sandbox.PATAuth(creds.DockerUsername, creds.DockerPAT), sandbox.WithClientPollInterval(sandboxPollInterval))
	if err != nil {
		return Dependencies{}, fmt.Errorf("create the sandbox client: %w", err)
	}

	owner, err := os.Hostname()
	if err != nil || owner == "" {
		owner = "sbx-gha"
	}
	sandboxProvisioner := provisioner.New(sandboxes, provisionerOptions(cfg, logger))
	return Dependencies{
		ScaleSets:     github,
		Runners:       github,
		RunnersByName: github,
		Provisioner:   sandboxProvisioner,
		Finder:        sandboxProvisioner,
		OpenSession: func(ctx context.Context, scaleSetID int) (Session, error) {
			return github.MessageSessionClient(ctx, scaleSetID, owner)
		},
		Listen: func(ctx context.Context, session Session, cfg listener.Config, scaler listener.Scaler) error {
			l, err := listener.New(session, cfg)
			if err != nil {
				return err
			}
			return l.Run(ctx, scaler)
		},
		Logger: logger,
	}, nil
}

func provisionerOptions(cfg *config.Config, logger *slog.Logger) provisioner.Options {
	return provisioner.Options{Installation: installationID(cfg.GitHub.URL), Logger: logger}
}

// installationID identifies a GitHub target in the labels of the sandboxes. Two spellings of one URL give the same identifier.
func installationID(githubURL string) string {
	normalised := strings.TrimRight(strings.ToLower(strings.TrimSpace(githubURL)), "/")
	sum := sha256.Sum256([]byte(normalised))
	return hex.EncodeToString(sum[:])[:16]
}

func newGitHubClient(cfg *config.Config, creds Credentials, build BuildInfo) (*scaleset.Client, error) {
	info := scaleset.SystemInfo{System: "sbx-gha", Version: build.Version, CommitSHA: build.Commit, Subsystem: "controller"}
	if app := cfg.GitHub.App; app != nil {
		return scaleset.NewClientWithGitHubApp(scaleset.ClientWithGitHubAppConfig{
			GitHubConfigURL: cfg.GitHub.URL,
			GitHubAppAuth: scaleset.GitHubAppAuth{
				ClientID:       app.ClientID,
				InstallationID: app.InstallationID,
				PrivateKey:     creds.GitHubAppPrivateKey,
			},
			SystemInfo: info,
		})
	}
	return scaleset.NewClientWithPersonalAccessToken(scaleset.NewClientWithPersonalAccessTokenConfig{
		GitHubConfigURL:     cfg.GitHub.URL,
		PersonalAccessToken: creds.GitHubToken,
		SystemInfo:          info,
	})
}

var (
	_ RunnerFinder = (*provisioner.Provisioner)(nil)
	_ RunnerLookup = (*scaleset.Client)(nil)
)
