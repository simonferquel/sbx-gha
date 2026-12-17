package controller

import "testing"

func TestInstallationIDIgnoresCaseAndTrailingSlash(t *testing.T) {
	want := installationID("https://github.com/my-org")
	for _, spelling := range []string{"https://github.com/my-org/", "HTTPS://GitHub.com/My-Org", " https://github.com/my-org// "} {
		if got := installationID(spelling); got != want {
			t.Errorf("installationID(%q) = %q, want %q", spelling, got, want)
		}
	}
}

func TestInstallationIDDistinguishesGitHubTargets(t *testing.T) {
	first := installationID("https://github.com/my-org/repo-a")
	if len(first) != 16 {
		t.Fatalf("installationID = %q, want 16 hexadecimal characters", first)
	}
	for _, other := range []string{"https://github.com/my-org/repo-b", "https://github.com/my-org", "https://ghe.example.com/my-org/repo-a"} {
		if installationID(other) == first {
			t.Errorf("installationID(%q) collides with the first target", other)
		}
	}
}
