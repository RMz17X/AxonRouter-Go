package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchCroliModelsOpenAIShape(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != CroliModelsPath {
			t.Errorf("path = %q, want %q", r.URL.Path, CroliModelsPath)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer bridge-key" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"glm-5.3-flash"},{"id":"deepseek-v4.1-flash"}]}`))
	}))
	defer ts.Close()

	got, err := FetchCroliModels(context.Background(), ts.URL, "bridge-key", http.DefaultClient)
	if err != nil {
		t.Fatalf("FetchCroliModels: %v", err)
	}
	if len(got) != 2 || got[0] != "glm-5.3-flash" {
		t.Fatalf("models = %v", got)
	}
}

func TestFetchCroliModelsPlainShape(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"models":["m1","m2"]}`))
	}))
	defer ts.Close()

	got, err := FetchCroliModels(context.Background(), ts.URL, "k", http.DefaultClient)
	if err != nil {
		t.Fatalf("FetchCroliModels: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("models = %v", got)
	}
}

func TestFetchCroliModelsTrimsRouteAndRefuses(t *testing.T) {
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	defer ts.Close()

	// An operator may paste the chat route; discovery pins its own path.
	if _, err := FetchCroliModels(context.Background(), ts.URL+"/v1/chat/completions", "k", http.DefaultClient); err == nil {
		t.Fatal("expected the 401 to surface")
	}
	if len(paths) != 1 || paths[0] != CroliModelsPath {
		t.Fatalf("paths = %v, want [%s]", paths, CroliModelsPath)
	}

	if _, err := FetchCroliModels(context.Background(), "", "k", http.DefaultClient); err == nil {
		t.Error("an empty origin must be refused, not dialled")
	}
}

// A nil client must be refused, not dereferenced: the caller owns the
// transport (providers cannot build the SSRF-guarded one), so a missing
// client is a programming error that must surface as an error.
func TestFetchCroliModelsRefusesNilClient(t *testing.T) {
	if _, err := FetchCroliModels(context.Background(), "http://127.0.0.1:8088", "k", nil); err == nil {
		t.Error("a nil client must be refused, not dialled")
	}
}
