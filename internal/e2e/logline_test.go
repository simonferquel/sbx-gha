package e2e

import "testing"

func TestParseLine(t *testing.T) {
	tests := []struct {
		name        string
		line        string
		wantOK      bool
		wantMessage string
		wantAttrs   map[string]string
		wantStarted bool
	}{
		{
			name:        "pool started",
			line:        `time=2026-12-17T20:11:03.120Z level=INFO msg="pool started" pool=e2e-1-1 scaleSetID=42 minRunners=0 maxRunners=2`,
			wantOK:      true,
			wantMessage: "pool started",
			wantAttrs:   map[string]string{"pool": "e2e-1-1", "scaleSetID": "42", "maxRunners": "2"},
		},
		{
			name:        "runner started by the scaler",
			line:        `time=2026-12-17T20:11:30.000Z level=INFO msg="runner started" pool=e2e-1-1 runner=e2e-1-1-0a1b2c3d runnerID=7`,
			wantOK:      true,
			wantMessage: "runner started",
			wantAttrs:   map[string]string{"runner": "e2e-1-1-0a1b2c3d", "runnerID": "7"},
			wantStarted: true,
		},
		{
			name:        "runner started by the provisioner",
			line:        `time=2026-12-17T20:11:29.000Z level=INFO msg="runner started" runner=e2e-1-1-0a1b2c3d sandbox=abc123`,
			wantOK:      true,
			wantMessage: "runner started",
			wantAttrs:   map[string]string{"sandbox": "abc123"},
		},
		{
			name:        "quoted value with escapes and spaces",
			line:        `time=2026-12-17T20:11:03.120Z level=WARN msg="pool listener stopped, restarting" pool=p error="create scale set \"p\": 403 Forbidden: no access" retryIn=5s`,
			wantOK:      true,
			wantMessage: "pool listener stopped, restarting",
			wantAttrs:   map[string]string{"error": `create scale set "p": 403 Forbidden: no access`, "retryIn": "5s"},
		},
		{
			name:        "runner exited",
			line:        `time=2026-12-17T20:12:30.000Z level=INFO msg="runner exited" pool=p runner=p-00000001 tookJob=true`,
			wantOK:      true,
			wantMessage: "runner exited",
			wantAttrs:   map[string]string{"tookJob": "true"},
		},
		{name: "free text", line: "panic: something went wrong"},
		{name: "empty", line: ""},
		{name: "unterminated quote", line: `level=INFO msg="oops`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			event, ok := ParseLine(tc.line)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if event.Message != tc.wantMessage {
				t.Errorf("message = %q, want %q", event.Message, tc.wantMessage)
			}
			for key, want := range tc.wantAttrs {
				if got := event.Attrs[key]; got != want {
					t.Errorf("attribute %s = %q, want %q", key, got, want)
				}
			}
			if got := event.RunnerStarted(); got != tc.wantStarted {
				t.Errorf("RunnerStarted() = %v, want %v", got, tc.wantStarted)
			}
		})
	}
}
