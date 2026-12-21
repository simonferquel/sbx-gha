package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Validate reports every problem of the configuration, one per line, each naming the YAML path it applies to.
func (c *Config) Validate() error {
	var p problems
	c.GitHub.validate(&p)
	if c.Controller.MaxConcurrentCreates < 1 {
		p.add("controller.maxConcurrentCreates", "must be at least 1")
	}
	if c.Controller.ListenAddress != "" && !isListenAddress(c.Controller.ListenAddress) {
		p.add("controller.listenAddress", "must be host:port with a port from 1 to 65535, got %q", c.Controller.ListenAddress)
	}
	c.Sandboxes.validate(&p)
	if len(c.Pools) == 0 {
		p.add("pools", "at least one pool is required")
	}
	firstPoolWithName := map[string]int{}
	for i, pool := range c.Pools {
		path := fmt.Sprintf("pools[%d]", i)
		if first, seen := firstPoolWithName[pool.Name]; seen && pool.Name != "" {
			p.add(path+".name", "duplicates pools[%d].name %q", first, pool.Name)
		} else {
			firstPoolWithName[pool.Name] = i
		}
		pool.validate(path, &p)
		if c.Sandboxes.Local() && pool.Name != "" && !localPoolName.MatchString(pool.Name) {
			p.add(path+".name", "must contain only letters, digits and hyphens and start with a letter or digit when sandboxes.deployment is local, got %q", pool.Name)
		}
	}
	return errors.Join(p...)
}

// localPoolName is what the local daemon accepts as a hostname, which is what a runner name becomes.
var localPoolName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)

func (s Sandboxes) validate(p *problems) {
	switch s.Deployment {
	case DeploymentCloud:
		if s.Socket != "" {
			p.add("sandboxes.socket", "is only used with deployment %s", DeploymentLocal)
		}
	case DeploymentLocal:
	default:
		p.add("sandboxes.deployment", "must be %s or %s, got %q", DeploymentCloud, DeploymentLocal, s.Deployment)
	}
}

func isListenAddress(address string) bool {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	number, err := strconv.Atoi(port)
	return err == nil && number >= 1 && number <= 65535
}

type problems []error

func (p *problems) add(path, format string, args ...any) {
	*p = append(*p, fmt.Errorf("%s: %s", path, fmt.Sprintf(format, args...)))
}

func (g GitHub) validate(p *problems) {
	if err := validateURL(g.URL); err != nil {
		p.add("github.url", "%v", err)
	}
	if g.App == nil {
		return
	}
	if g.App.ClientID == "" {
		p.add("github.app.clientID", "is required")
	}
	if g.App.InstallationID < 1 {
		p.add("github.app.installationID", "must be at least 1")
	}
	if g.App.PrivateKeyFile == "" {
		p.add("github.app.privateKeyFile", "is required")
	}
}

func validateURL(raw string) error {
	if raw == "" {
		return errors.New("is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("is not a valid URL: %w", err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return errors.New("must be an absolute https URL")
	}
	if u.User != nil {
		return errors.New("must not contain credentials")
	}
	if strings.Trim(u.Path, "/") == "" {
		return errors.New("must have a path, such as the organization or repository name")
	}
	return nil
}

func (pool Pool) validate(path string, p *problems) {
	validateToken(path+".name", pool.Name, p)
	if len(pool.Name) > MaxPoolNameLength {
		p.add(path+".name", "must be at most %d characters, got %d", MaxPoolNameLength, len(pool.Name))
	}
	for i, label := range pool.Labels {
		validateToken(fmt.Sprintf("%s.labels[%d]", path, i), label, p)
	}
	pool.validateKits(path, p)
	if pool.Size != "" && !slices.Contains(sandboxSizes, pool.Size) {
		p.add(path+".size", "unknown size %q, expected one of %s", pool.Size, strings.Join(sandboxSizes, ", "))
	}
	if pool.MinRunners < 0 {
		p.add(path+".minRunners", "must be at least 0")
	}
	switch {
	case pool.MaxRunners < 1:
		p.add(path+".maxRunners", "must be at least 1")
	case pool.MaxRunners < pool.MinRunners:
		p.add(path+".maxRunners", "must be at least minRunners (%d)", pool.MinRunners)
	}
	if pool.JobTimeout <= 0 {
		p.add(path+".jobTimeout", "must be positive")
	}
}

func (pool Pool) validateKits(path string, p *problems) {
	if len(pool.Kits) < 1 || len(pool.Kits) > MaxKitsPerPool {
		p.add(path+".kits", "must have between 1 and %d entries, has %d", MaxKitsPerPool, len(pool.Kits))
	}
	firstKitWithRef := map[string]int{}
	for i, kit := range pool.Kits {
		kitPath := fmt.Sprintf("%s.kits[%d].ref", path, i)
		if kit.Ref == "" {
			p.add(kitPath, "is required")
		} else if first, seen := firstKitWithRef[kit.Ref]; seen {
			p.add(kitPath, "duplicates kits[%d].ref %q", first, kit.Ref)
		} else {
			firstKitWithRef[kit.Ref] = i
		}
	}
}

func validateToken(path, value string, p *problems) {
	switch {
	case value == "":
		p.add(path, "must not be empty")
	case strings.ContainsFunc(value, unicode.IsSpace):
		p.add(path, "must not contain whitespace, got %q", value)
	}
}
