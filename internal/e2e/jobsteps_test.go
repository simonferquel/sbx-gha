package e2e

import (
	"strings"
	"testing"
)

func TestCheckSteps(t *testing.T) {
	required := []string{"Check out the repository", "Run Go"}
	tests := []struct {
		name      string
		steps     []JobStep
		wantError []string
	}{
		{
			name: "all required steps succeeded and others are ignored",
			steps: []JobStep{
				{Name: "Set up job", Conclusion: "success"},
				{Name: "Check out the repository", Conclusion: "success"},
				{Name: "Run Go", Conclusion: "success"},
				{Name: "Unrelated", Conclusion: "skipped"},
			},
		},
		{
			name: "a required step was skipped",
			steps: []JobStep{
				{Name: "Check out the repository", Conclusion: "success"},
				{Name: "Run Go", Conclusion: "skipped"},
			},
			wantError: []string{`"Run Go"`, `"skipped"`},
		},
		{
			name:      "a required step is missing",
			steps:     []JobStep{{Name: "Check out the repository", Conclusion: "success"}},
			wantError: []string{`"Run Go"`, "missing"},
		},
		{
			name: "a required step failed",
			steps: []JobStep{
				{Name: "Check out the repository", Conclusion: "failure"},
				{Name: "Run Go", Conclusion: "success"},
			},
			wantError: []string{`"Check out the repository"`, `"failure"`},
		},
		{
			name: "a required step has no conclusion",
			steps: []JobStep{
				{Name: "Check out the repository", Conclusion: "success"},
				{Name: "Run Go"},
			},
			wantError: []string{`"Run Go"`, `""`},
		},
		{
			name:      "every problem is reported",
			steps:     []JobStep{{Name: "Run Go", Conclusion: "skipped"}},
			wantError: []string{`"Check out the repository"`, "missing", `"Run Go"`, `"skipped"`},
		},
		{
			name:      "no steps at all",
			wantError: []string{`"Check out the repository"`, `"Run Go"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckSteps(tt.steps, required)
			if len(tt.wantError) == 0 {
				if err != nil {
					t.Fatalf("CheckSteps() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("CheckSteps() = nil, want an error mentioning %q", tt.wantError)
			}
			for _, want := range tt.wantError {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("CheckSteps() = %q, want it to contain %q", err, want)
				}
			}
		})
	}
}
