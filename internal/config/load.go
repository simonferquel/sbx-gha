package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"go.yaml.in/yaml/v3"
)

// Load reads the configuration file at path, applies the defaults and validates it.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read configuration: %w", err)
	}
	cfg, err := decode(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s is invalid:\n%w", path, err)
	}
	return cfg, nil
}

// explicitFields records which defaulted fields the file sets, so that an explicit zero is validated instead of replaced.
type explicitFields struct {
	Controller struct {
		MaxConcurrentCreates *int `yaml:"maxConcurrentCreates"`
	} `yaml:"controller"`
	Pools []struct {
		JobTimeout yaml.Node `yaml:"jobTimeout"`
	} `yaml:"pools"`
}

func decode(data []byte) (*Config, error) {
	var cfg Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var explicit explicitFields
	if err := yaml.Unmarshal(data, &explicit); err != nil {
		return nil, err
	}
	applyDefaults(&cfg, explicit)
	return &cfg, nil
}

func applyDefaults(cfg *Config, explicit explicitFields) {
	if explicit.Controller.MaxConcurrentCreates == nil {
		cfg.Controller.MaxConcurrentCreates = DefaultMaxConcurrentCreates
	}
	for i := range cfg.Pools {
		if explicit.Pools[i].JobTimeout.IsZero() {
			cfg.Pools[i].JobTimeout = DefaultJobTimeout
		}
	}
}
