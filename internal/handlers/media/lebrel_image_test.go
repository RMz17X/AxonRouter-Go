package media

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
	"axonrouter/proxy/internal/handlers/chat"
	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/proxy/executor"
)

// The native Lebrel picture lane, end to end over the real handler.
//
// The lane resolves a connection, hands the turn to the executor's picture
// rotation and answers in the OpenAI images shape. A native connection (one
// carrying session accounts) is served by the gateway's own pool; a bridge
// connection is not, and the generic forward keeps serving it.
//
// The upstream is a fake: no test in this repository calls lebrel.ai.

// setupLebrelImageEnv provisions a throwaway PostgreSQL schema with the real
// core schema. It skips the test when no scratch database is configured.
func setupLebrelImageEnv(t *testing.T) *db.Repo {
	t.Helper()
	chat.SetUsageWritesSynchronousForTest(true)
	t.Cleanup(func() { chat.SetUsageWritesSynchronousForTest(false) })
	handle, _, cleanup, err := dbtest.NewSchemaHandle("media")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skipf("skipping database-backed test: %v", err)
		}
		t.Fatalf("provision test database: %v", err)
	}
	t.Cleanup(cleanup)
	if err := db.EnsureCoreSchema(handle); err != nil {
		t.Fatalf("ensure core schema: %v", err)
	}
	return db.NewRepo(handle)
}

// seedLebrelImageConnection stores one active lebrel connection whose
// provider-specific data carries the native account pool.
func seedLebrelImageConnection(t *testing.T, repo *db.Repo, id string, accounts []any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"providerSpecificData": map[string]any{
			executor.LebrelAccountsKey: accounts,
		},
	})
	if err != nil {
		t.Fatalf("encode connection data: %v", err)
	}
	priority := 1
	if err := repo.CreateProviderConnectionFull(id, "lebrel", "apikey", "Lebrel Images", &priority, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}

// A native connection answers /v1/images/generations from the gateway's own
// pool, in the OpenAI images shape.
func TestHandleImagesServesTheNativeLebrelPicture(t *testing.T) {
	repo := setupLebrelImageEnv(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != lebrel.ImagePath {
			t.Errorf("upstream path = %q, want %q", r.URL.Path, lebrel.ImagePath)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"picture":{"status":"ready","image":"data:image/webp;base64,QUJD","seed":5,"width":1024,"height":1024}}`))
	}))
	defer upstream.Close()
	executor.SetLebrelNativeBaseURLForTest(upstream.URL)
	t.Cleanup(func() { executor.SetLebrelNativeBaseURLForTest("") })

	seedLebrelImageConnection(t, repo, "conn-lebrel-image", []any{
		map[string]any{
			"email": "a@example.com",
			"cookies": map[string]any{
				lebrel.SessionCookieName: "tok-a",
			},
		},
	})
	handler := NewMediaHandler(repo, nil, chat.NewChatHandler(repo))

	body := []byte(`{"model":"lebrel/picture","prompt":"a red fox","size":"1024x1024","n":1}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var answer struct {
		Created int64 `json:"created"`
		Data    []struct {
			B64    string `json:"b64_json"`
			Mime   string `json:"mime_type"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
			Seed   int    `json:"seed"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	if len(answer.Data) != 1 {
		t.Fatalf("data holds %d entries, want 1: %s", len(answer.Data), rec.Body.String())
	}
	if answer.Data[0].B64 != "QUJD" {
		t.Errorf("b64_json = %q, want the upstream's payload", answer.Data[0].B64)
	}
	if answer.Data[0].Mime != "image/webp" {
		t.Errorf("mime_type = %q, want image/webp", answer.Data[0].Mime)
	}
	if answer.Data[0].Width != 1024 || answer.Data[0].Height != 1024 {
		t.Errorf("dimensions = %dx%d, want 1024x1024", answer.Data[0].Width, answer.Data[0].Height)
	}
	if answer.Created == 0 {
		t.Error("created = 0, want the request instant")
	}
}

// A bridge connection carries no accounts: the native lane must not claim it,
// and the generic forward keeps serving it exactly as before.
func TestHandleImagesLeavesTheLebrelBridgeConnectionAlone(t *testing.T) {
	repo := setupLebrelImageEnv(t)
	// The bridge answers the OpenAI-compatible route.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"QlJJS0I=","mime_type":"image/png"}]}`))
	}))
	defer upstream.Close()

	data, err := json.Marshal(map[string]any{
		"apiKey":  "bridge-key",
		"baseUrl": upstream.URL + "/v1",
	})
	if err != nil {
		t.Fatalf("encode connection data: %v", err)
	}
	priority := 1
	if err := repo.CreateProviderConnectionFull("conn-lebrel-bridge", "lebrel", "apikey", "Lebrel Bridge", &priority, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	handler := NewMediaHandler(repo, nil, chat.NewChatHandler(repo))

	body := []byte(`{"model":"lebrel/picture","prompt":"a red fox","n":1}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "QlJJS0I=") {
		t.Errorf("body = %s, want the bridge's own answer", rec.Body.String())
	}
}

// The upstream refusing the picture is a property of the request, so the
// client is told the upstream's code rather than a generic failure.
func TestHandleImagesReportsTheLebrelRefusal(t *testing.T) {
	repo := setupLebrelImageEnv(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"picture":{"status":"refused"}}`))
	}))
	defer upstream.Close()
	executor.SetLebrelNativeBaseURLForTest(upstream.URL)
	t.Cleanup(func() { executor.SetLebrelNativeBaseURLForTest("") })

	seedLebrelImageConnection(t, repo, "conn-lebrel-refused", []any{
		map[string]any{
			"email": "a@example.com",
			"cookies": map[string]any{
				lebrel.SessionCookieName: "tok-a",
			},
		},
	})
	handler := NewMediaHandler(repo, nil, chat.NewChatHandler(repo))

	body := []byte(`{"model":"lebrel/picture","prompt":"a red fox","n":1}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "picture_refused") {
		t.Errorf("body = %s, want the picture_refused code", rec.Body.String())
	}
}

// The upstream's free endpoint generates from a prompt; it has no image input.
func TestHandleImagesRefusesLebrelImageEdits(t *testing.T) {
	repo := setupLebrelImageEnv(t)
	seedLebrelImageConnection(t, repo, "conn-lebrel-edits", []any{
		map[string]any{
			"email": "a@example.com",
			"cookies": map[string]any{
				lebrel.SessionCookieName: "tok-a",
			},
		},
	})
	handler := NewMediaHandler(repo, nil, chat.NewChatHandler(repo))

	body := []byte(`{"model":"lebrel/picture","prompt":"a red fox","image":"https://example.com/a.png"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImageEdits(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "image_edits_unsupported") {
		t.Errorf("body = %s, want the image_edits_unsupported code", rec.Body.String())
	}
}
