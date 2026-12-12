package providers

import "testing"

// The taxonomy is the one place that answers "what kind of credential does
// this connection carry?". These tests pin the mapping: a legacy spelling
// must land on the same kind as the canonical one, and an unknown spelling
// must not be read as "free" (a wrong label on an unknown provider is less
// misleading than calling an unknown credential free).

func TestAuthTypeNormalizeCanonicalKinds(t *testing.T) {
	tests := []struct {
		name   string
		stored string
		want   string
	}{
		{name: "oauth stays oauth", stored: AuthTypeOAuth, want: AuthTypeOAuth},
		{name: "sessions stays sessions", stored: AuthTypeSessions, want: AuthTypeSessions},
		{name: "apikey stays apikey", stored: AuthTypeAPIKey, want: AuthTypeAPIKey},
		{name: "free stays free", stored: AuthTypeFree, want: AuthTypeFree},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeAuthType(tt.stored); got != tt.want {
				t.Fatalf("NormalizeAuthType(%q) = %q, want %q", tt.stored, got, tt.want)
			}
		})
	}
}

func TestAuthTypeNormalizeLegacySpellings(t *testing.T) {
	tests := []struct {
		name   string
		stored string
		want   string
	}{
		{name: "oauth", stored: "oauth", want: AuthTypeOAuth},
		{name: "oauth2", stored: "oauth2", want: AuthTypeOAuth},
		{name: "access_token", stored: "access_token", want: AuthTypeOAuth},
		{name: "accesstoken", stored: "accesstoken", want: AuthTypeOAuth},
		{name: "refresh_token", stored: "refresh_token", want: AuthTypeOAuth},
		{name: "token_oauth", stored: "token_oauth", want: AuthTypeOAuth},

		{name: "sessions", stored: "sessions", want: AuthTypeSessions},
		{name: "session", stored: "session", want: AuthTypeSessions},
		{name: "cookie", stored: "cookie", want: AuthTypeSessions},
		{name: "token", stored: "token", want: AuthTypeSessions},
		{name: "session_token", stored: "session_token", want: AuthTypeSessions},
		{name: "sessioncookie", stored: "sessioncookie", want: AuthTypeSessions},
		{name: "sessiocookie", stored: "sessiocookie", want: AuthTypeSessions},
		{name: "webcookie", stored: "webcookie", want: AuthTypeSessions},
		{name: "web_cookie", stored: "web_cookie", want: AuthTypeSessions},
		{name: "browser", stored: "browser", want: AuthTypeSessions},

		{name: "apikey", stored: "apikey", want: AuthTypeAPIKey},
		{name: "api_key", stored: "api_key", want: AuthTypeAPIKey},
		{name: "key", stored: "key", want: AuthTypeAPIKey},
		{name: "bearer", stored: "bearer", want: AuthTypeAPIKey},
		{name: "api", stored: "api", want: AuthTypeAPIKey},
		{name: "compatible", stored: "compatible", want: AuthTypeAPIKey},
		{name: "custom", stored: "custom", want: AuthTypeAPIKey},

		{name: "none", stored: "none", want: AuthTypeFree},
		{name: "free", stored: "free", want: AuthTypeFree},
		{name: "empty", stored: "empty", want: AuthTypeFree},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeAuthType(tt.stored); got != tt.want {
				t.Fatalf("NormalizeAuthType(%q) = %q, want %q", tt.stored, got, tt.want)
			}
		})
	}
}

func TestAuthTypeNormalizeEmptyIsFree(t *testing.T) {
	for _, stored := range []string{"", "  "} {
		t.Run("stored="+stored, func(t *testing.T) {
			if got := NormalizeAuthType(stored); got != AuthTypeFree {
				t.Fatalf("NormalizeAuthType(%q) = %q, want %q", stored, got, AuthTypeFree)
			}
		})
	}
}

func TestAuthTypeNormalizeUnknownIsAPIKey(t *testing.T) {
	for _, stored := range []string{"weird", "xyz"} {
		t.Run(stored, func(t *testing.T) {
			if got := NormalizeAuthType(stored); got != AuthTypeAPIKey {
				t.Fatalf("NormalizeAuthType(%q) = %q, want %q", stored, got, AuthTypeAPIKey)
			}
		})
	}
}

func TestAuthTypeNormalizeIsCaseInsensitive(t *testing.T) {
	tests := []struct {
		stored string
		want   string
	}{
		{stored: "OAuth", want: AuthTypeOAuth},
		{stored: "API_KEY", want: AuthTypeAPIKey},
		{stored: "Cookie", want: AuthTypeSessions},
		{stored: "Session", want: AuthTypeSessions},
	}
	for _, tt := range tests {
		t.Run(tt.stored, func(t *testing.T) {
			if got := NormalizeAuthType(tt.stored); got != tt.want {
				t.Fatalf("NormalizeAuthType(%q) = %q, want %q", tt.stored, got, tt.want)
			}
		})
	}
}

func TestAuthTypeNormalizeSeparatorVariants(t *testing.T) {
	for _, stored := range []string{"api-key", "api key", "API-Key"} {
		t.Run(stored, func(t *testing.T) {
			if got := NormalizeAuthType(stored); got != AuthTypeAPIKey {
				t.Fatalf("NormalizeAuthType(%q) = %q, want %q", stored, got, AuthTypeAPIKey)
			}
		})
	}
}

func TestAuthTypeLabel(t *testing.T) {
	tests := []struct {
		kind string
		want string
	}{
		{kind: AuthTypeOAuth, want: "OAuth"},
		{kind: AuthTypeSessions, want: "Session"},
		{kind: AuthTypeAPIKey, want: "API Key"},
		{kind: AuthTypeFree, want: "Free"},
	}
	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			if got := AuthTypeLabel(tt.kind); got != tt.want {
				t.Fatalf("AuthTypeLabel(%q) = %q, want %q", tt.kind, got, tt.want)
			}
		})
	}
}

func TestAuthTypeLabelFor(t *testing.T) {
	tests := []struct {
		stored string
		want   string
	}{
		{stored: "cookie", want: "Session"},
		{stored: "apikey", want: "API Key"},
		{stored: "", want: "Free"},
	}
	for _, tt := range tests {
		t.Run("stored="+tt.stored, func(t *testing.T) {
			if got := AuthTypeLabelFor(tt.stored); got != tt.want {
				t.Fatalf("AuthTypeLabelFor(%q) = %q, want %q", tt.stored, got, tt.want)
			}
		})
	}
}

func TestAuthTypeIsSession(t *testing.T) {
	tests := []struct {
		stored string
		want   bool
	}{
		{stored: "cookie", want: true},
		{stored: "token", want: true},
		{stored: "sessions", want: true},
		{stored: "session_token", want: true},
		{stored: "browser", want: true},
		{stored: "web_cookie", want: true},
		{stored: "oauth", want: false},
		{stored: "apikey", want: false},
		{stored: "free", want: false},
		{stored: "", want: false},
	}
	for _, tt := range tests {
		t.Run("stored="+tt.stored, func(t *testing.T) {
			if got := IsSessionAuthType(tt.stored); got != tt.want {
				t.Fatalf("IsSessionAuthType(%q) = %v, want %v", tt.stored, got, tt.want)
			}
		})
	}
}
