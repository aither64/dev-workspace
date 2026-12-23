package sessionview

import (
	"math"
	"regexp"
)

var startupHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// StartupAnchor identifies a managed IRC peer's typed session_created prefix.
// The containing session view is independently bound to the exact writer.
type StartupAnchor struct {
	Sequence      uint64 `json:"seq"`
	End           uint64 `json:"end"`
	SHA256        string `json:"sha256"`
	ContextSHA256 string `json:"context_sha256"`
}

func (a StartupAnchor) Valid() bool {
	return a.Sequence == 1 && a.End > 0 && a.End <= math.MaxInt64 && startupHash.MatchString(a.SHA256) && startupHash.MatchString(a.ContextSHA256)
}
