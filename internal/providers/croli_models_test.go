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

	got, err := FetchCroliModels(context.Background(), http.DefaultClient, ts.URL, "bridge-key")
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

	got, err := FetchCroliModels(context.Background(), http.DefaultClient, ts.URL, "k")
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
	if _, err := FetchCroliModels(context.Background(), http.DefaultClient, ts.URL+"/v1/chat/completions", "k"); err == nil {
		t.Fatal("expected the 401 to surface")
	}
	if len(paths) != 1 || paths[0] != CroliModelsPath {
		t.Fatalf("paths = %v, want [%s]", paths, CroliModelsPath)
	}

	if _, err := FetchCroliModels(context.Background(), http.DefaultClient, "", "k"); err == nil {
		t.Error("an empty origin must be refused, not dialled")
	}
}
