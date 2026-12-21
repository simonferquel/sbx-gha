package config

import (
	"strings"
	"testing"
	"time"
)

func validConfig() *Config {
	return &Config{
		GitHub:     GitHub{URL: "https://github.com/my-org"},
		Controller: Controller{MaxConcurrentCreates: DefaultMaxConcurrentCreates},
		Sandboxes:  Sandboxes{Deployment: DeploymentCloud},
		Pools: []Pool{{
			Name:       "sbx-go",
			Kits:       []Kit{{Ref: "docker.io/my-org/runner:1"}},
			MaxRunners: 5,
			JobTimeout: DefaultJobTimeout,
		}},
	}
}

func TestValidateAcceptsValidConfig(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

func TestValidateAcceptsEverySandboxSize(t *testing.T) {
	for _, size := range append([]string{""}, sandboxSizes...) {
		cfg := validConfig()
		cfg.Pools[0].Size = size
		if err := cfg.Validate(); err != nil {
			t.Errorf("size %q: Validate() = %v, want nil", size, err)
		}
	}
}

func TestValidateReportsProblemAtPath(t *testing.T) {
	kits := func(n int) []Kit {
		out := make([]Kit, n)
		for i := range out {
			out[i] = Kit{Ref: "docker.io/my-org/kit-" + string(rune('a'+i))}
		}
		return out
	}
	tests := []struct {
		name     string
		mutate   func(*Config)
		wantPath string
	}{
		{"missing url", func(c *Config) { c.GitHub.URL = "" }, "github.url"},
		{"http url", func(c *Config) { c.GitHub.URL = "http://github.com/my-org" }, "github.url"},
		{"relative url", func(c *Config) { c.GitHub.URL = "github.com/my-org" }, "github.url"},
		{"url with credentials", func(c *Config) { c.GitHub.URL = "https://user:token@github.com/my-org" }, "github.url"},
		{"url without path", func(c *Config) { c.GitHub.URL = "https://github.com/" }, "github.url"},
		{"app without client id", func(c *Config) { c.GitHub.App = &GitHubApp{InstallationID: 1, PrivateKeyFile: "k"} }, "github.app.clientID"},
		{"app without installation id", func(c *Config) { c.GitHub.App = &GitHubApp{ClientID: "i", PrivateKeyFile: "k"} }, "github.app.installationID"},
		{"app without private key file", func(c *Config) { c.GitHub.App = &GitHubApp{ClientID: "i", InstallationID: 1} }, "github.app.privateKeyFile"},
		{"zero concurrent creates", func(c *Config) { c.Controller.MaxConcurrentCreates = 0 }, "controller.maxConcurrentCreates"},
		{"listen address without port", func(c *Config) { c.Controller.ListenAddress = "localhost" }, "controller.listenAddress"},
		{"listen address that is only a port", func(c *Config) { c.Controller.ListenAddress = "9090" }, "controller.listenAddress"},
		{"listen address with port zero", func(c *Config) { c.Controller.ListenAddress = ":0" }, "controller.listenAddress"},
		{"listen address with port out of range", func(c *Config) { c.Controller.ListenAddress = ":65536" }, "controller.listenAddress"},
		{"listen address with a service name", func(c *Config) { c.Controller.ListenAddress = ":http" }, "controller.listenAddress"},
		{"listen address with an unbracketed IPv6 host", func(c *Config) { c.Controller.ListenAddress = "::1:9090" }, "controller.listenAddress"},
		{"empty deployment", func(c *Config) { c.Sandboxes.Deployment = "" }, "sandboxes.deployment"},
		{"unknown deployment", func(c *Config) { c.Sandboxes.Deployment = "remote" }, "sandboxes.deployment"},
		{"socket with the cloud deployment", func(c *Config) { c.Sandboxes.Socket = "/run/sandboxd.sock" }, "sandboxes.socket"},
		{"local pool name with an underscore", func(c *Config) { c.Sandboxes.Deployment = DeploymentLocal; c.Pools[0].Name = "sbx_go" }, "pools[0].name"},
		{"local pool name starting with a hyphen", func(c *Config) { c.Sandboxes.Deployment = DeploymentLocal; c.Pools[0].Name = "-go" }, "pools[0].name"},
		{"local pool name with a dot", func(c *Config) { c.Sandboxes.Deployment = DeploymentLocal; c.Pools[0].Name = "sbx.go" }, "pools[0].name"},
		{"no pools", func(c *Config) { c.Pools = nil }, "pools"},
		{"empty pool name", func(c *Config) { c.Pools[0].Name = "" }, "pools[0].name"},
		{"pool name with whitespace", func(c *Config) { c.Pools[0].Name = "sbx go" }, "pools[0].name"},
		{"pool name over the length limit", func(c *Config) { c.Pools[0].Name = strings.Repeat("a", MaxPoolNameLength+1) }, "pools[0].name"},
		{"duplicate pool names", func(c *Config) { c.Pools = append(c.Pools, c.Pools[0]) }, "pools[1].name"},
		{"empty label", func(c *Config) { c.Pools[0].Labels = []string{"linux", ""} }, "pools[0].labels[1]"},
		{"label with whitespace", func(c *Config) { c.Pools[0].Labels = []string{"big box"} }, "pools[0].labels[0]"},
		{"no kits", func(c *Config) { c.Pools[0].Kits = nil }, "pools[0].kits"},
		{"seventeen kits", func(c *Config) { c.Pools[0].Kits = kits(17) }, "pools[0].kits"},
		{"empty kit reference", func(c *Config) { c.Pools[0].Kits = []Kit{{}} }, "pools[0].kits[0].ref"},
		{"duplicate kit references", func(c *Config) { c.Pools[0].Kits = []Kit{{Ref: "a"}, {Ref: "a"}} }, "pools[0].kits[1].ref"},
		{"unknown size", func(c *Config) { c.Pools[0].Size = "gigantic" }, "pools[0].size"},
		{"negative min runners", func(c *Config) { c.Pools[0].MinRunners = -1 }, "pools[0].minRunners"},
		{"zero max runners", func(c *Config) { c.Pools[0].MaxRunners = 0 }, "pools[0].maxRunners"},
		{"max runners below min runners", func(c *Config) { c.Pools[0].MinRunners = 6 }, "pools[0].maxRunners"},
		{"zero job timeout", func(c *Config) { c.Pools[0].JobTimeout = 0 }, "pools[0].jobTimeout"},
		{"negative job timeout", func(c *Config) { c.Pools[0].JobTimeout = -time.Hour }, "pools[0].jobTimeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			tt.mutate(cfg)

			err := cfg.Validate()

			if err == nil || !strings.Contains(err.Error(), tt.wantPath+": ") {
				t.Fatalf("Validate() = %v, want a problem at %s", err, tt.wantPath)
			}
		})
	}
}

func TestValidateAcceptsLocalDeployment(t *testing.T) {
	for _, socket := range []string{"", "/run/user/1000/sandboxd.sock"} {
		cfg := validConfig()
		cfg.Sandboxes = Sandboxes{Deployment: DeploymentLocal, Socket: socket}
		cfg.Pools[0].Name = "Sbx-go-1"
		if err := cfg.Validate(); err != nil {
			t.Errorf("socket %q: Validate() = %v, want nil", socket, err)
		}
	}
}

func TestValidateAcceptsUnderscoreInCloudPoolName(t *testing.T) {
	cfg := validConfig()
	cfg.Pools[0].Name = "sbx_go"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

func TestSandboxesLocalIsFalseForTheDefaultAndCloud(t *testing.T) {
	for _, deployment := range []string{"", DeploymentCloud} {
		if (Sandboxes{Deployment: deployment}).Local() {
			t.Errorf("deployment %q is local, want cloud", deployment)
		}
	}
	if !(Sandboxes{Deployment: DeploymentLocal}).Local() {
		t.Error("deployment local is not local")
	}
}

func TestValidateAcceptsListenAddresses(t *testing.T) {
	for _, address := range []string{"", ":9090", "127.0.0.1:9090", "[::1]:9090", "localhost:1", "0.0.0.0:65535"} {
		cfg := validConfig()
		cfg.Controller.ListenAddress = address
		if err := cfg.Validate(); err != nil {
			t.Errorf("listenAddress %q: Validate() = %v, want nil", address, err)
		}
	}
}

func TestValidateAcceptsBoundaries(t *testing.T) {
	cfg := validConfig()
	cfg.Pools[0].Name = strings.Repeat("a", MaxPoolNameLength)
	cfg.Pools[0].Kits = nil
	for i := range MaxKitsPerPool {
		cfg.Pools[0].Kits = append(cfg.Pools[0].Kits, Kit{Ref: "kit-" + string(rune('a'+i))})
	}
	cfg.Pools[0].MinRunners = 5
	cfg.Pools[0].MaxRunners = 5

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

func TestValidateReportsAllProblemsTogether(t *testing.T) {
	cfg := validConfig()
	cfg.GitHub.URL = "http://github.com/my-org"
	cfg.Pools = append(cfg.Pools, Pool{Name: "second", Kits: []Kit{{Ref: "a"}}, MaxRunners: 0, JobTimeout: time.Hour})
	cfg.Pools[0].Size = "gigantic"

	err := cfg.Validate()

	if err == nil {
		t.Fatal("Validate() = nil, want problems")
	}
	for _, path := range []string{"github.url", "pools[0].size", "pools[1].maxRunners"} {
		if !strings.Contains(err.Error(), path+": ") {
			t.Errorf("error %q does not report %s", err, path)
		}
	}
}
