package middleware

import (
	"net/http"

	"axonrouter/proxy/internal/auth"
	"axonrouter/proxy/internal/handlerutil"
)

// RequireLebrelSyncToken gates the Lebrel machine-sync endpoint.
//
// It is a separate gate from the dashboard's, and that separation is the
// whole point: the sync endpoint is called by a machine (Petanian's sync
// job), not by an operator with a dashboard session, and it is not reachable
// with an engine API key either. The only credential that opens it is the
// dedicated sync token (AXONROUTER_LEBREL_SYNC_TOKEN, header
// x-9r-sync-token).
//
// The token is UNSET by default, and an unset token disables the endpoint:
// auth.ValidLebrelSyncToken compares against the configured value and
// refuses when there is none, so a missing configuration means "no machine
// sync lane", not "an open write door". The endpoint therefore does not
// live in the dashboard group — the operator write sweep
// (handlers.RequireOperatorForWrites) governs that group, and a token
// exemption there would be a path-shaped hole. Mounted here instead, the
// sync route is reachable by exactly one credential and nothing else.
//
// The failure answer is the same flat 401 the dashboard gates use, so a
// probe cannot tell "wrong token" from "no such endpoint" from "the
// endpoint is disabled".
func RequireLebrelSyncToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !auth.ValidLebrelSyncToken(r.Header.Get(auth.LebrelSyncTokenHeader)) {
			handlerutil.WriteJSON(w, http.StatusUnauthorized, map[string]any{
				"error": "Unauthorized",
			})
			return
		}
		next(w, r)
	}
}
