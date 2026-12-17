package main

import (
	"os"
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
