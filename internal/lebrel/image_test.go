package lebrel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"
)

// The size word is the only thing the upstream understands: a pixel size is
// not rejected, it is silently served at the default. The mapping here is
// what keeps a caller who asked for landscape from getting a portrait.
func TestNormalizeImageSize(t *testing.T) {
	tests := []struct {
		name string
		size string
		want string
	}{
		{name: "square word", size: "square", want: "square"},
		{name: "portrait word", size: "portrait", want: "portrait"},
		{name: "landscape word", size: "landscape", want: "landscape"},
		{name: "openai square", size: "1024x1024", want: "square"},
		{name: "openai landscape", size: "1792x1024", want: "landscape"},
		{name: "openai portrait", size: "1024x1792", want: "portrait"},
		{name: "ratio square", size: "1:1", want: "square"},
		{name: "ratio landscape", size: "16:9", want: "landscape"},
		{name: "ratio portrait", size: "9:16", want: "portrait"},
		{name: "made-up wide", size: "900x400", want: "landscape"},
		{name: "made-up tall", size: "400x900", want: "portrait"},
		{name: "unknown falls back to the upstream default", size: "huge", want: "portrait"},
		{name: "empty falls back to the upstream default", size: "", want: "portrait"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeImageSize(tt.size); got != tt.want {
				t.Errorf("NormalizeImageSize(%q) = %q, want %q", tt.size, got, tt.want)
			}
		})
	}
}

// imageUpstream is a fake of the free picture endpoint.
//
// It asserts the wire contract on every call — the path, the session cookie and
// the two request fields — because a picture request that reaches the upstream
// without them is refused for a reason the gateway would report as the
// account's fault.
type imageUpstream struct {
	t       *testing.T
	status  int
	body    string
	gotPath string
	gotBody map[string]any
	gotAuth string
}

func newImageUpstream(t *testing.T, status int, body string) (*imageUpstream, *httptest.Server) {
	t.Helper()
	upstream := &imageUpstream{t: t, status: status, body: body}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.gotPath = r.URL.Path
		upstream.gotAuth = r.Header.Get("Cookie")
		raw, _ := io.ReadAll(r.Body)
		upstream.gotBody = map[string]any{}
		_ = json.Unmarshal(raw, &upstream.gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(upstream.status)
		_, _ = w.Write([]byte(upstream.body))
	}))
	t.Cleanup(srv.Close)
	return upstream, srv
}

func TestGenerateImageReady(t *testing.T) {
	upstream, srv := newImageUpstream(t, http.StatusOK,
		`{"picture":{"status":"ready","image":"data:image/webp;base64,AAAA","seed":42,"width":1216,"height":832}}`)
	client := NewClient(WithBaseURL(srv.URL))

	result, err := client.GenerateImage(context.Background(), map[string]string{
		SessionCookieName: "the-session",
	}, "a cat", "1024x1792", 7)
	if err != nil {
		t.Fatalf("GenerateImage() error = %v", err)
	}
	if upstream.gotPath != ImagePath {
		t.Errorf("path = %q, want %q", upstream.gotPath, ImagePath)
	}
	if !strings.Contains(upstream.gotAuth, "the-session") {
		t.Errorf("cookie = %q, want the session cookie", upstream.gotAuth)
	}
	if upstream.gotBody["prompt"] != "a cat" {
		t.Errorf("prompt = %v, want %q", upstream.gotBody["prompt"], "a cat")
	}
	if upstream.gotBody["size"] != "portrait" {
		t.Errorf("size = %v, want portrait (the upstream's vocabulary)", upstream.gotBody["size"])
	}
	if seed, _ := upstream.gotBody["seed"].(float64); int(seed) != 7 {
		t.Errorf("seed = %v, want 7", upstream.gotBody["seed"])
	}
	if result.B64 != "AAAA" || result.Mime != "image/webp" {
		t.Errorf("result = %+v, want the base64 payload and its media type", result)
	}
	if result.Width != 1216 || result.Height != 832 || result.Seed != 42 {
		t.Errorf("result dimensions/seed = %d/%d/%d, want 1216/832/42", result.Width, result.Height, result.Seed)
	}
}

// The upstream may omit the pixel dimensions; the size's nominal figures fill
// in, so a client that asked for portrait is told portrait.
func TestGenerateImageFallsBackToNominalDimensions(t *testing.T) {
	_, srv := newImageUpstream(t, http.StatusOK,
		`{"picture":{"status":"ready","image":"data:image/webp;base64,AAAA"}}`)
	client := NewClient(WithBaseURL(srv.URL))

	result, err := client.GenerateImage(context.Background(), map[string]string{SessionCookieName: "s"}, "a cat", "landscape", 0)
	if err != nil {
		t.Fatalf("GenerateImage() error = %v", err)
	}
	if result.Width != 1216 || result.Height != 832 {
		t.Errorf("dimensions = %dx%d, want 1216x832 for landscape", result.Width, result.Height)
	}
}

// An exhausted allowance is the account's condition, and the wall names the
// instant it clears.
func TestGenerateImageExhausted(t *testing.T) {
	_, srv := newImageUpstream(t, http.StatusOK,
		`{"picture":{"status":"limit"},"wall":{"kind":"day","thing":"picture","ways":[{"way":"wait","until":1765500000000}]}}`)
	client := NewClient(WithBaseURL(srv.URL))

	_, err := client.GenerateImage(context.Background(), map[string]string{SessionCookieName: "s"}, "a cat", "square", 0)
	if !errors.Is(err, ErrImagesExhausted) {
		t.Fatalf("error = %v, want ErrImagesExhausted", err)
	}
	var pictureErr *PictureError
	if !errors.As(err, &pictureErr) {
		t.Fatalf("error = %v, want a *PictureError", err)
	}
	if pictureErr.Code != "pictures_day_used" {
		t.Errorf("code = %q, want pictures_day_used", pictureErr.Code)
	}
	if pictureErr.RetryAt.UnixMilli() != 1765500000000 {
		t.Errorf("RetryAt = %v, want the wall's reset instant", pictureErr.RetryAt)
	}
}

// A refusal is about the request, not the account.
func TestGenerateImageRefused(t *testing.T) {
	_, srv := newImageUpstream(t, http.StatusOK, `{"picture":{"status":"refused"}}`)
	client := NewClient(WithBaseURL(srv.URL))

	_, err := client.GenerateImage(context.Background(), map[string]string{SessionCookieName: "s"}, "a cat", "square", 0)
	if !errors.Is(err, ErrImageRefused) {
		t.Fatalf("error = %v, want ErrImageRefused", err)
	}
}

// A veiled `locked` result is not the picture the caller asked for: the
// upstream wants payment for the full one, so it is not handed over as a
// success.
func TestGenerateImageLocked(t *testing.T) {
	_, srv := newImageUpstream(t, http.StatusOK,
		`{"picture":{"status":"locked","preview":"data:image/webp;base64,AAAA"}}`)
	client := NewClient(WithBaseURL(srv.URL))

	_, err := client.GenerateImage(context.Background(), map[string]string{SessionCookieName: "s"}, "a cat", "square", 0)
	var pictureErr *PictureError
	if !errors.As(err, &pictureErr) || pictureErr.Code != "picture_locked" {
		t.Fatalf("error = %v, want a picture_locked *PictureError", err)
	}
}

// A stale session comes back exactly like the chat lane reports it, so the
// executor's re-login path sees one error shape for both lanes.
func TestGenerateImageUnauthorized(t *testing.T) {
	_, srv := newImageUpstream(t, http.StatusUnauthorized,
		`{"error":{"code":"unauthorized","message":"A valid account session is required"}}`)
	client := NewClient(WithBaseURL(srv.URL))

	_, err := client.GenerateImage(context.Background(), map[string]string{SessionCookieName: "s"}, "a cat", "square", 0)
	if !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("error = %v, want ErrSessionExpired", err)
	}
}

// A prompt is required; the upstream's own refusal is a 400, and the client
// refuses it locally instead of spending a request on it.
func TestGenerateImageRequiresPrompt(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer srv.Close()
	client := NewClient(WithBaseURL(srv.URL))

	if _, err := client.GenerateImage(context.Background(), map[string]string{SessionCookieName: "s"}, "   ", "square", 0); err == nil {
		t.Fatal("GenerateImage() accepted an empty prompt")
	}
	if called {
		t.Fatal("the upstream was called for a request the client already refused")
	}
}

// The data URI is split, not decoded and re-encoded: the caller wants the
// base64 string, and a round trip doubles the picture's memory for no gain.
func TestDecodeImageDataURI(t *testing.T) {
	tests := []struct {
		name     string
		uri      string
		wantB64  string
		wantMime string
		wantErr  bool
	}{
		{name: "webp", uri: "data:image/webp;base64,AAAA", wantB64: "AAAA", wantMime: "image/webp"},
		{name: "png", uri: "data:image/png;base64,BBBB", wantB64: "BBBB", wantMime: "image/png"},
		{name: "no media type", uri: "data:;base64,CCCC", wantB64: "CCCC", wantMime: "image/webp"},
		{name: "not a data uri", uri: "https://example.com/a.webp", wantErr: true},
		{name: "not base64", uri: "data:image/webp,AAAA", wantErr: true},
		{name: "empty payload", uri: "data:image/webp;base64,", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b64, mime, err := decodeImageDataURI(tt.uri)
			if (err != nil) != tt.wantErr {
				t.Fatalf("decodeImageDataURI() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if b64 != tt.wantB64 || mime != tt.wantMime {
				t.Errorf("decodeImageDataURI() = %q/%q, want %q/%q", b64, mime, tt.wantB64, tt.wantMime)
			}
		})
	}
}
