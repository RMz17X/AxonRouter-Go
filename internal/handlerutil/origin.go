package handlerutil

import (
	"net/http"
	"strings"
	"sync/atomic"
)

// selfListenerBase records the address the process's own HTTP listener
// serves, set once at server start. Dashboard features that call back into
// this same server (connection probes, scans, health checks, request replay)
// dial it directly: the request then never leaves the process's host, which
// keeps them working behind deployments where the public origin is not
// reachable from inside the container (a tunnel front like axon.hijitoko.com
// answered a self-call from the box itself with an instant transport error).
var selfListenerBase atomic.Value // string

// SetSelfListenerAddr records the address the HTTP server bound, e.g.
// ":8080" or "127.0.0.1:8080". A wildcard or empty host is normalised to
// the loopback interface, which a wildcard bind always serves.
func SetSelfListenerAddr(addr string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return
	}
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		host := addr[:i]
		if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
			addr = "127.0.0.1" + addr[i:]
		}
	}
	selfListenerBase.Store("http://" + addr)
}

// SelfOrigin is RequestOrigin for handlers that call back into this same
// server: the local listener when its address is known, the request origin
// otherwise (tests and callers that never went through ProvideServer).
func SelfOrigin(r *http.Request) string {
	if base, ok := selfListenerBase.Load().(string); ok && base != "" {
		return base
	}
	return RequestOrigin(r)
}

// RequestOrigin reconstructs the origin the request arrived on — scheme and
// host — for handlers that call back into this same server (combo health
// checks, request replay). AxonRouter's replay builds its dispatch URL from
// the request origin the same way; the forwarded proto wins when a tunnel or
// proxy fronts the gateway, then TLS, then plain HTTP.
func RequestOrigin(r *http.Request) string {
	scheme := "http"
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = strings.TrimSpace(strings.SplitN(proto, ",", 2)[0])
	} else if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
