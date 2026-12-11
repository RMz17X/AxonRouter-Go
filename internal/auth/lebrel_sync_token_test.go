package auth

import (
	"testing"
)

// The sync token is a credential of its own, and the endpoint it opens is
// disabled until the operator provisions one. These cases pin that: an
// unset token matches nothing at all, a wrong token matches nothing, and
// only the exact configured value matches.
//
// The unset case is the one that matters most. "The variable is not set"
// and "the caller sent an empty header" look alike to a naive comparison,
// and a comparison that treats them as equal turns a missing configuration
// into an open write door on the endpoint that writes provider
// credentials.
func TestValidLebrelSyncToken(t *testing.T) {
	const token = "the-sync-token-value"
	tests := []struct {
		name       string
		configured string
		provided   string
		want       bool
	}{
		{
			name:       "the unset token matches nothing, not even an empty header",
			configured: "",
			provided:   "",
			want:       false,
		},
		{
			name:       "an unset token refuses any presented value",
			configured: "",
			provided:   token,
			want:       false,
		},
		{
			name:       "a configured token refuses an absent header",
			configured: token,
			provided:   "",
			want:       false,
		},
		{
			name:       "a configured token refuses a wrong value",
			configured: token,
			provided:   "not-the-token",
			want:       false,
		},
		{
			name:       "a configured token refuses a value of the wrong length",
			configured: token,
			provided:   token + "x",
			want:       false,
		},
		{
			name:       "a configured token refuses a value that differs in one character",
			configured: token,
			provided:   "the-sync-token-valuE",
			want:       false,
		},
		{
			name:       "the configured token matches itself",
			configured: token,
			provided:   token,
			want:       true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.configured == "" {
				t.Setenv(LebrelSyncTokenEnv, "")
			} else {
				t.Setenv(LebrelSyncTokenEnv, tt.configured)
			}
			if got := ValidLebrelSyncToken(tt.provided); got != tt.want {
				t.Errorf("ValidLebrelSyncToken() = %v, want %v", got, tt.want)
			}
		})
	}
}

// A token file written by an editor usually carries a trailing newline, and
// an operator who pasted a token into a compose env file usually carries a
// trailing space. Both are the same token, and a gate that refused them
// would look like a broken endpoint rather than a formatting mistake.
func TestLebrelSyncTokenIsTrimmed(t *testing.T) {
	t.Setenv(LebrelSyncTokenEnv, "  the-token\n")
	if got := LebrelSyncToken(); got != "the-token" {
		t.Fatalf("LebrelSyncToken() = %q, want %q", got, "the-token")
	}
	if !ValidLebrelSyncToken("the-token") {
		t.Error("the trimmed token did not match the configured one")
	}
}

// The token is read from the environment on every call, so a gateway that
// is restarted with the variable set picks the credential up without a
// rebuild, and one that is started without it has no sync lane at all.
func TestLebrelSyncTokenReadsTheEnvironmentPerCall(t *testing.T) {
	t.Setenv(LebrelSyncTokenEnv, "")
	if got := LebrelSyncToken(); got != "" {
		t.Fatalf("LebrelSyncToken() = %q, want an empty string", got)
	}
	t.Setenv(LebrelSyncTokenEnv, "later-token")
	if got := LebrelSyncToken(); got != "later-token" {
		t.Fatalf("LebrelSyncToken() = %q, want %q", got, "later-token")
	}
}
