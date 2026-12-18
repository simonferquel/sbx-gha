package e2e

import (
	"math"
	"testing"
)

func TestParseExposition(t *testing.T) {
	text := `# HELP sbx_gha_pool_runners Runners.
# TYPE sbx_gha_pool_runners gauge
sbx_gha_pool_runners{pool="p",state="idle"} 1
go_goroutines 12
quoted{path="a\"b\\c"} 2
tricky{label="a,b}c",other="x"} 3
bucket{le="+Inf"} 1.5e-05
stamped{a="b"} 4 1700000000000

`
	samples, err := ParseExposition(text)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		labels map[string]string
		want   float64
	}{
		{"sbx_gha_pool_runners", map[string]string{"pool": "p", "state": "idle"}, 1},
		{"go_goroutines", map[string]string{}, 12},
		{"quoted", map[string]string{"path": `a"b\c`}, 2},
		{"tricky", map[string]string{"label": "a,b}c", "other": "x"}, 3},
		{"bucket", map[string]string{"le": "+Inf"}, 1.5e-05},
		{"stamped", map[string]string{"a": "b"}, 4},
	}
	for _, tt := range tests {
		got, ok := samples.Value(tt.name, tt.labels)
		if !ok || math.Abs(got-tt.want) > 1e-12 {
			t.Errorf("%s%v = %v, %v; want %v", tt.name, tt.labels, got, ok, tt.want)
		}
	}
}

func TestParseExpositionRejectsMalformedLines(t *testing.T) {
	for name, text := range map[string]string{
		"unterminated quote": `m{a="b} 1`,
		"no value":           `m{a="b"}`,
		"bare name":          `m`,
		"bad number":         `m{a="b"} x`,
		"bad escape":         `m{a="\t"} 1`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseExposition(text); err == nil {
				t.Errorf("ParseExposition(%q) succeeded, want an error", text)
			}
		})
	}
}

func TestSamplesValue(t *testing.T) {
	samples := Samples{{Name: "m", Labels: map[string]string{"a": "b"}, Value: 7}}
	tests := []struct {
		name   string
		metric string
		labels map[string]string
		found  bool
	}{
		{"exact label set", "m", map[string]string{"a": "b"}, true},
		{"missing label", "m", map[string]string{"a": "b", "c": "d"}, false},
		{"extra label in series", "m", map[string]string{}, false},
		{"different value", "m", map[string]string{"a": "x"}, false},
		{"unknown name", "n", map[string]string{"a": "b"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value, found := samples.Value(tt.metric, tt.labels)
			if found != tt.found || (found && value != 7) {
				t.Errorf("Value = %v, %v; want found=%v", value, found, tt.found)
			}
		})
	}
}
