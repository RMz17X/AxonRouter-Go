package updater

import (
	"os"
	"strings"
)

// Build identity, stamped at link time (-X .../updater.BuildCommit=…). The
// version string alone cannot tell two builds apart: v1.10.98 rebuilt with a
// fix and v1.10.98 from the registry report the same thing, which is exactly the
// ambiguity an operator hits when asking "is production on the build I released?".
var (
	BuildCommit = "unknown"
	BuildTime   = "unknown"
)

// Environment variable names the deployment may carry. The image digest cannot
// be discovered from inside the process — a container cannot read its own image
// reference — so the stack that creates the container is asked to pass it.
const (
	ImageRefEnv    = "AXONROUTER_IMAGE"
	ImageDigestEnv = "AXONROUTER_IMAGE_DIGEST"
)

// Self-update modes reported to the dashboard.
const (
	SelfUpdateDisabledInContainer = "disabled-in-container"
	SelfUpdateBinary              = "binary"
)

// SelfUpdateMode says which update path this process has. A container reports
// disabled-in-container: its binary is part of an image, so updates arrive as a
// new image and a recreate, never as a binary swap.
func SelfUpdateMode() string {
	if InContainer() {
		return SelfUpdateDisabledInContainer
	}
	return SelfUpdateBinary
}

// DeploymentInfo is what this build and this deployment are, as opposed to which
// version is published: commit, build time, the image the operator pinned, and
// the digest when the stack passes one.
func DeploymentInfo() map[string]string {
	digest := strings.TrimSpace(os.Getenv(ImageDigestEnv))
	if digest == "" {
		digest = "unknown"
	}
	ref := strings.TrimSpace(os.Getenv(ImageRefEnv))
	if ref == "" {
		ref = "unknown"
	}
	return map[string]string{
		"buildCommit": BuildCommit,
		"buildTime":   BuildTime,
		"selfUpdate":  SelfUpdateMode(),
		"imageRef":    ref,
		"imageDigest": digest,
	}
}
