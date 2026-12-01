package media

import "testing"

// The edits gate for the MiniMax H3-Image lane: the matrix account API this
// lane drives is text-to-image only, so an edits request must be refused at
// the gateway instead of forwarding the mavis credential to MiniMax's
// platform edits endpoint (which answers with a confusing 401 "login fail").
// The generations gate is unchanged.
func TestMiniMaxH3ImageEditsGate(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		endpoint string
		wantGate bool
	}{
		{"edits on the minimax lane is gated", "minimax-code-global", "MiniMax-H3-Image", "/v1/images/edits", true},
		{"edits via the alias is gated", "mmg", "MiniMax-H3-Image-Highspeed", "/images/edits", true},
		{"generations stays open", "minimax-code-global", "MiniMax-H3-Image", "/v1/images/generations", false},
		{"other models on edits are untouched", "minimax-code-global", "MiniMax-M3", "/v1/images/edits", false},
		{"other providers on edits are untouched", "codex", "MiniMax-H3-Image", "/v1/images/edits", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isMiniMaxH3ImageEditsRequest(tt.provider, tt.model, tt.endpoint); got != tt.wantGate {
				t.Errorf("isMiniMaxH3ImageEditsRequest(%q, %q, %q) = %v, want %v", tt.provider, tt.model, tt.endpoint, got, tt.wantGate)
			}
		})
	}
}
