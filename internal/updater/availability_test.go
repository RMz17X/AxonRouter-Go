package updater

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCheckAvailabilityReadsTheManifestInAContainer(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{"latestVersion":"9.9.9","downloadUrl":"https://example.invalid/bin"}`))
	}))
	defer srv.Close()

	resetAvailabilityCache()
	prevURL := DefaultUpdateURL
	DefaultUpdateURL = srv.URL
	t.Cleanup(func() { DefaultUpdateURL = prevURL; resetAvailabilityCache() })

	// Pretend to be a container: the whole point is that this probe is allowed
	// there while CheckUpdate is not.
	t.Setenv(ContainerMarkerEnv, "1")

	info, err := CheckAvailability(context.Background())
	if err != nil {
		t.Fatalf("CheckAvailability: %v", err)
	}
	if info.LatestVersion != "9.9.9" || !info.HasUpdate {
		t.Fatalf("availability = %+v, want latest 9.9.9 with an update", info)
	}

	// Cached: a second call inside the window must not hit the network.
	if _, err := CheckAvailability(context.Background()); err != nil {
		t.Fatalf("second CheckAvailability: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("manifest fetched %d times, want 1 (cache)", got)
	}
}

func TestCurrentStatusDoesNotLieInAContainer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latestVersion":"9.9.9"}`))
	}))
	defer srv.Close()

	resetAvailabilityCache()
	prevURL := DefaultUpdateURL
	DefaultUpdateURL = srv.URL
	t.Cleanup(func() { DefaultUpdateURL = prevURL; resetAvailabilityCache() })

	t.Setenv(ContainerMarkerEnv, "1")
	t.Setenv(ImageRefEnv, "ghcr.io/rmz17x/axonrouter-go:latest")
	t.Setenv(ImageDigestEnv, "sha256:abc123")

	status := CurrentStatus(context.Background())
	if !status.HasUpdate || status.LatestVersion != "9.9.9" {
		t.Fatalf("container status = %+v, want hasUpdate with latest 9.9.9", status)
	}
	if status.SelfUpdate != SelfUpdateDisabledInContainer {
		t.Fatalf("selfUpdate = %q, want %q", status.SelfUpdate, SelfUpdateDisabledInContainer)
	}
	if status.ImageDigest != "sha256:abc123" || status.ImageRef != "ghcr.io/rmz17x/axonrouter-go:latest" {
		t.Fatalf("deployment identity lost: %+v", status)
	}
}

func TestCurrentStatusReportsTheUnreachableManifest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	resetAvailabilityCache()
	prevURL := DefaultUpdateURL
	DefaultUpdateURL = srv.URL
	t.Cleanup(func() { DefaultUpdateURL = prevURL; resetAvailabilityCache() })
	t.Setenv(ContainerMarkerEnv, "1")

	status := CurrentStatus(context.Background())
	if status.Error == "" {
		t.Fatal("a failed probe must say so instead of reporting 'up to date'")
	}
	if status.HasUpdate {
		t.Fatal("a failed probe must not claim an update either")
	}
}

func TestCurrentStatusLeavesBinaryDeploymentsAlone(t *testing.T) {
	t.Setenv(ContainerMarkerEnv, "")
	status := CurrentStatus(context.Background())
	if status.SelfUpdate != SelfUpdateBinary {
		t.Fatalf("selfUpdate = %q, want %q", status.SelfUpdate, SelfUpdateBinary)
	}
	if status.BuildCommit == "" {
		t.Fatal("build identity missing")
	}
}
