package providers

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"time"
)

// DeepAI Code's client identity headers.
//
// The desktop app (DeepAI-Code 0.3.58, apps/server/dist/binCli-*.mjs) builds
// these once per process: `DEEPAI_LANE_HEADERS` pins X-DeepAI-Code-Theos to the
// lane version it speaks and draws X-DeepAI-Code-Instance as 16 random bytes.
// A single constant here gave every gateway on every host the same instance
// fingerprint, which is both a needless cross-install collision and a needlessly
// stable one, so it is drawn once per process like the app does.
//
// X-DeepAI-Code-Machine is deliberately absent. The app hashes the host's SMBIOS
// UUID and the lane answers `machine_required` when it cannot read one; it is a
// machine identity, not a constant, and a fabricated value shared by every
// install is not an identity at all. A proxy is not the machine the app would
// name, so the honest request is the one without the header: upstream refuses
// the metered models (`machine_required`, ModelScoped in the rule table) and
// keeps serving the free catalogue. An operator whose real machine is bound can
// still supply one through the connection's stored headers, which override
// these (MergeHeaderOverrides).
const deepAILaneVersion = "5"

// deepAIInstance is the process identity, drawn once. Calling the generator
// per header set would hand out a new fingerprint on every call, which is the
// beacon this exists to avoid.
var deepAIInstance = deepAIInstanceID()

// deepAILaneHeaders returns the identity set for the keyed DeepAI Code lane.
func deepAILaneHeaders() map[string]string {
	return map[string]string{
		"X-DeepAI-Code-Theos":    deepAILaneVersion,
		"User-Agent":             "DeepAI-Code",
		"X-DeepAI-Code-Instance": deepAIInstance,
	}
}

func deepAIInstanceID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(raw[:])
}
