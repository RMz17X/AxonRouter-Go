package handlerutil

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSetSelfListenerAddrNormalisesWildcardHosts(t *testing.T) {
	cases := []struct {
		name string
		addr string
		want string
	}{
		{name: "port only", addr: ":8080", want: "http://127.0.0.1:8080"},
		{name: "wildcard ipv4", addr: "0.0.0.0:3177", want: "http://127.0.0.1:3177"},
		{name: "wildcard ipv6", addr: "[::]:8080", want: "http://127.0.0.1:8080"},
		{name: "bare ipv6 wildcard", addr: ":::8080", want: "http://127.0.0.1:8080"},
		{name: "explicit loopback kept", addr: "127.0.0.1:9000", want: "http://127.0.0.1:9000"},
		{name: "explicit host kept", addr: "192.168.1.10:9000", want: "http://192.168.1.10:9000"},
		{name: "blank ignored", addr: "  ", want: ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			prev, _ := selfListenerBase.Load().(string)
			t.Cleanup(func() {
				if prev == "" {
					selfListenerBase.Store("")
				} else {
					selfListenerBase.Store(prev)
				}
			})
			SetSelfListenerAddr(tt.addr)
			got, _ := selfListenerBase.Load().(string)
			if got != tt.want {
				t.Fatalf("SetSelfListenerAddr(%q) recorded %q, want %q", tt.addr, got, tt.want)
			}
		})
	}
}

func TestSelfOriginPrefersTheLocalListener(t *testing.T) {
	prev, _ := selfListenerBase.Load().(string)
	t.Cleanup(func() {
		if prev == "" {
			selfListenerBase.Store("")
		} else {
			selfListenerBase.Store(prev)
		}
	})

	SetSelfListenerAddr(":8080")
	r := httptest.NewRequest(http.MethodPost, "https://axon.example.com/v1/chat/completions", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	if got := SelfOrigin(r); got != "http://127.0.0.1:8080" {
		t.Fatalf("SelfOrigin with a recorded listener = %q, want the local listener", got)
	}

	// Without a recorded listener (tests, non-ProvideServer callers) the
	// request origin is the fallback, forwarded proto included.
	selfListenerBase.Store("")
	if got := SelfOrigin(r); got != "https://axon.example.com" {
		t.Fatalf("SelfOrigin without a listener = %q, want the request origin", got)
	}
}
