package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigurationReferenceIsUpToDate(t *testing.T) {
	want, err := generate("../..")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../../" + outputFile)
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != string(want) {
		t.Fatalf("%s is out of date: run make docs", outputFile)
	}
}

func TestGenerateDocumentsEveryLevelOfTheFile(t *testing.T) {
	page, err := generate("../..")
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"## `github`", "## `github.app`", "## `controller`", "## `pools[]`", "## `pools[].kits[]`", "| `maxRunners` | integer | required |", "default `6h`"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("generated page does not contain %q", want)
		}
	}
}

func generateFrom(t *testing.T, typesSource string) error {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, filepath.Dir(typesFile))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, typesFile), []byte(typesSource), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := generate(root)
	return err
}

func TestGenerateReportsFieldsItCannotDescribe(t *testing.T) {
	tests := []struct {
		name   string
		fields string
		want   string
	}{
		{"field without tag", "Retries int", "Config.Retries has no yaml tag"},
		{"field with a tag that has no yaml key", "Retries int `doc:\"required\"`", "Config.Retries has no yaml tag"},
		{"embedded field", "Other `yaml:\"other\"`", "embedded field"},
		{"unsupported type", "Enabled bool `yaml:\"enabled\"`", "Config.Enabled: type bool is not supported"},
		{"unsupported type in a list", "Ratios []float64 `yaml:\"ratios\"`", "Config.Ratios: type float64 is not supported"},
		{"unsupported map", "Limits map[string]int `yaml:\"limits\"` ", "Config.Limits: type map[string]int is not supported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := generateFrom(t, "package config\n\n// Config is the root.\ntype Config struct {\n\t"+tt.fields+"\n}\n")

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("generate() error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestGenerateDescribesSupportedFields(t *testing.T) {
	err := generateFrom(t, "package config\n\n// Config is the root.\ntype Config struct {\n\tName string `yaml:\"name\"`\n}\n")

	if err != nil {
		t.Fatalf("generate() = %v, want nil", err)
	}
}
