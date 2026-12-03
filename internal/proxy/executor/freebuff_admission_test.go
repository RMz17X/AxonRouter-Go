package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestPostFreebuffSessionUsesAdmissionEndpoint pins the 0.2.x contract: the
// admit call lands on /session/admission carrying the CLI's fingerprint
// headers, not on the legacy /session path.
func TestPostFreebuffSessionUsesAdmissionEndpoint(t *testing.T) {
	var gotPath string
	var gotHeaders http.Header
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"active","instanceId":"inst-adm","expiresAt":"2099-01-01T00:00:00Z"}`))
	}))
	defer ts.Close()

	sess, err := postFreebuffSession(context.Background(), ts.Client(), ts.URL, "tok", "deepseek/deepseek-v4-flash", nil)
	if err != nil {
		t.Fatalf("postFreebuffSession: %v", err)
	}
	if gotPath != freebuffAdmissionPath {
		t.Fatalf("path = %q, want %q", gotPath, freebuffAdmissionPath)
	}
	if sess.InstanceID != "inst-adm" {
		t.Errorf("instanceId = %q, want inst-adm", sess.InstanceID)
	}
	want := map[string]string{
		"x-freebuff-client-version":     "0.2.38",
		"x-freebuff-model":              "deepseek/deepseek-v4-flash",
		"x-freebuff-wallet-spend-limit": "session",
	}
	for k, v := range want {
		if got := gotHeaders.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	for _, absent := range []string{"x-freebuff-multi-session", "x-freebuff-purchase-continuity"} {
		if got := gotHeaders.Get(absent); got != "" {
			t.Errorf("%s = %q, want absent without an instance id", absent, got)
		}
	}
	if got := gotHeaders.Get("Authorization"); got != "Bearer tok" {
		t.Errorf("Authorization = %q", got)
	}
}

// TestPostFreebuffSessionFallsBackToLegacyPath covers an older server: only a
// 404/405 on the admission path is a reason to retry the legacy route.
func TestPostFreebuffSessionFallsBackToLegacyPath(t *testing.T) {
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == freebuffAdmissionPath {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"active","instanceId":"inst-legacy"}`))
	}))
	defer ts.Close()

	sess, err := postFreebuffSession(context.Background(), ts.Client(), ts.URL, "tok", "z-ai/glm-5.3-flash", nil)
	if err != nil {
		t.Fatalf("postFreebuffSession: %v", err)
	}
	if sess.InstanceID != "inst-legacy" {
		t.Errorf("instanceId = %q, want inst-legacy", sess.InstanceID)
	}
	if len(paths) != 2 || paths[0] != freebuffAdmissionPath || paths[1] != freebuffSessionPath {
		t.Fatalf("paths = %v, want [admission legacy]", paths)
	}
}

// TestPostFreebuffSessionDoesNotFallBackOnRefusal pins the other half: a 401 is
// the answer, not a missing endpoint. Retrying it on the legacy route would
// double the admission traffic for every dead token.
func TestPostFreebuffSessionDoesNotFallBackOnRefusal(t *testing.T) {
	var calls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized","message":"Invalid API key"}`))
	}))
	defer ts.Close()

	if _, err := postFreebuffSession(context.Background(), ts.Client(), ts.URL, "dead", "z-ai/glm-5.3-flash", nil); err == nil {
		t.Fatal("expected the 401 to surface")
	}
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want 1 (no legacy retry on a refusal)", calls)
	}
}

// TestParseFreebuffSessionModelLockedAccepted covers the branch that keeps a
// seat when the requested model already matches the live session.
func TestParseFreebuffSessionModelLockedAccepted(t *testing.T) {
	body := []byte(`{"status":"model_locked","currentModel":"z-ai/glm-5.2","requestedModel":"z-ai/glm-5.2","instanceId":"inst-1","expiresAt":"2099-01-01T00:00:00Z"}`)
	sess, err, known := parseFreebuffSession(http.StatusConflict, body, "z-ai/glm-5.2")
	if !known || err != nil {
		t.Fatalf("parseFreebuffSession() known=%v err=%v", known, err)
	}
	if sess.InstanceID != "inst-1" {
		t.Errorf("instanceId = %q", sess.InstanceID)
	}
}
