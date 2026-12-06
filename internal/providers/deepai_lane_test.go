package providers

import (
	"regexp"
	"testing"
)

var deepAIInstancePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// The keyed lane's identity set must look like the app's: a fixed lane version,
// the app's user agent, and a per-process random instance id. The machine header
// is absent on purpose: a constant shared by every install is not a machine
// identity, and upstream is allowed to refuse the metered models for it.
func TestDeepAILaneHeaders(t *testing.T) {
	cfg, ok := KnownProviders["deepai"]
	if !ok {
		t.Fatal("deepai is not registered")
	}

	headers := cfg.StaticHeaders
	if got := headers["X-DeepAI-Code-Theos"]; got != deepAILaneVersion {
		t.Errorf("X-DeepAI-Code-Theos = %q, want %q", got, deepAILaneVersion)
	}
	if got := headers["User-Agent"]; got != "DeepAI-Code" {
		t.Errorf("User-Agent = %q, want DeepAI-Code", got)
	}
	if got := headers["X-DeepAI-Code-Instance"]; !deepAIInstancePattern.MatchString(got) {
		t.Errorf("X-DeepAI-Code-Instance = %q, want 32 lowercase hex characters", got)
	}
	if got, ok := headers["X-DeepAI-Code-Machine"]; ok {
		t.Errorf("X-DeepAI-Code-Machine = %q, want the header absent", got)
	}
}

// One identity per process: a fresh value per header set would be a beacon.
func TestDeepAIInstanceIsStablePerProcess(t *testing.T) {
	first := deepAILaneHeaders()["X-DeepAI-Code-Instance"]
	second := deepAILaneHeaders()["X-DeepAI-Code-Instance"]
	if first != second {
		t.Errorf("instance id changed between calls: %q != %q", first, second)
	}
	if first != deepAIInstance {
		t.Errorf("instance id %q is not the process identity %q", first, deepAIInstance)
	}
}
