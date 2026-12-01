package updater

import (
	"context"
	"sync"
	"time"
)

// AvailabilityCheckInterval bounds how often the read-only probe reaches the
// network. Ten minutes is short enough that a fresh release shows up while an
// operator is still looking at the page, and long enough that a dashboard left
// open does not hammer GitHub.
const AvailabilityCheckInterval = 10 * time.Minute

var availabilityCache struct {
	mu   sync.Mutex
	info *UpdateInfo
	at   time.Time
}

// CheckAvailability answers one question — "is a newer release published?" — and
// nothing else. It reads the public manifest and never downloads, verifies or
// swaps a binary, so a container deployment may call it: CheckUpdate refuses in
// a container precisely because it leads to PerformSelfUpdate, and refusing the
// whole question left the dashboard reporting "up to date" while newer releases
// were already published.
func CheckAvailability(ctx context.Context) (*UpdateInfo, error) {
	availabilityCache.mu.Lock()
	if availabilityCache.info != nil && time.Since(availabilityCache.at) < AvailabilityCheckInterval {
		cached := *availabilityCache.info
		availabilityCache.mu.Unlock()
		return &cached, nil
	}
	availabilityCache.mu.Unlock()

	info, err := checkManifest(ctx, DefaultUpdateURL)
	if err != nil {
		return nil, err
	}
	// The manifest answers "what is published", never "what can be installed
	// from here"; the install path stays whatever SelfUpdateMode says.
	info.Source = "manifest"
	copyOfInfo := *info
	availabilityCache.mu.Lock()
	availabilityCache.info = &copyOfInfo
	availabilityCache.at = time.Now()
	availabilityCache.mu.Unlock()
	return info, nil
}

// resetAvailabilityCache is the test hook that keeps one case's manifest from
// answering the next one.
func resetAvailabilityCache() {
	availabilityCache.mu.Lock()
	availabilityCache.info = nil
	availabilityCache.at = time.Time{}
	availabilityCache.mu.Unlock()
}

// CurrentStatus is the payload /api/version serves: what THIS deployment is and
// what is published, never a guess that a check happened.
//
// In a binary deployment the background cycle fills the cache and that answer is
// used unchanged. In a container the cycle never runs, so GetCachedInfo would
// fabricate `latest = current, hasUpdate = false` with a fresh timestamp; the
// availability probe replaces that with the real published version.
func CurrentStatus(ctx context.Context) *UpdateInfo {
	base := GetCachedInfo()
	info := *base // never mutate the shared cache entry
	info.SelfUpdate = SelfUpdateMode()
	info.BuildCommit = BuildCommit
	info.BuildTime = BuildTime
	info.ImageRef, info.ImageDigest = imageIdentity()

	if !InContainer() {
		return &info
	}
	available, err := CheckAvailability(ctx)
	if err != nil {
		info.Error = err.Error()
		return &info
	}
	info.LatestVersion = available.LatestVersion
	info.HasUpdate = available.HasUpdate
	info.ReleaseNotes = available.ReleaseNotes
	info.DownloadURL = available.DownloadURL
	info.Source = available.Source
	info.CheckedAt = available.CheckedAt
	info.SHA256 = available.SHA256
	return &info
}

// imageIdentity reads the two deployment values the stack may pass.
func imageIdentity() (ref, digest string) {
	dep := DeploymentInfo()
	return dep["imageRef"], dep["imageDigest"]
}
