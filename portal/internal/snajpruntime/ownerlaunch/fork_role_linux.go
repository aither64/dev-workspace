//go:build linux

package ownerlaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"
)

const forkRoleVersion = 3

var forkRoleAddress = regexp.MustCompile(`^[a-z][a-z0-9]{0,63}$`)

// ForkRoleRow is one inert message in the role's source order.
type ForkRoleRow struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// ForkRoleSeed is the private payload for one destination role. It belongs in
// the accepted Fork receipt and that role's private request payload.
type ForkRoleSeed struct {
	Child           string        `json:"child"`
	Source          string        `json:"source"`
	Watermark       ForkWatermark `json:"watermark"`
	Operation       string        `json:"operation"`
	Address         string        `json:"address"`
	Rows            []ForkRoleRow `json:"rows"`
	GoalSetRevision uint64        `json:"goal_set_revision,omitempty"`
	Goals           ForkGoals     `json:"goals,omitempty"`
}

// ForkRoleRef is the comparable commitment carried by worker records. Rows
// and goals do not belong in those records or the supervisor wire.
type ForkRoleRef struct {
	Child     string        `json:"child"`
	Source    string        `json:"source"`
	Watermark ForkWatermark `json:"watermark"`
	Operation string        `json:"operation"`
	Address   string        `json:"address"`
	Bytes     uint64        `json:"bytes"`
	SHA256    string        `json:"sha256"`
}

func (r ForkRoleRef) IsZero() bool { return r == (ForkRoleRef{}) }

func (r ForkRoleRef) Valid() bool {
	return r.validOrigin() && r.Bytes > 0 && r.Bytes <= ForkSeedLimit && lowerHex(r.SHA256, 64)
}

func (r ForkRoleRef) validOrigin() bool {
	w := r.Watermark
	return nativeID(r.Child) && nativeID(r.Source) && nativeID(r.Operation) &&
		r.Child != r.Source && r.Child != r.Operation && r.Source != r.Operation &&
		forkRoleAddress.MatchString(r.Address) && w.Sequence > 0 &&
		(r.Address != "lead" || w.Sequence >= 2) && w.Sequence <= math.MaxInt64 &&
		w.End >= 96 && w.End <= math.MaxInt64 && lowerHex(w.SHA256, 64)
}

type forkRolePayload struct {
	Version uint8 `json:"version"`
	ForkRoleSeed
}

func (s ForkRoleSeed) Ref() (ForkRoleRef, error) {
	_, ref, err := s.Encode()
	return ref, err
}

// Encode returns the exact version-3 payload without a trailing newline.
func (s ForkRoleSeed) Encode() ([]byte, ForkRoleRef, error) {
	ref := ForkRoleRef{Address: s.Address, Child: s.Child, Source: s.Source, Watermark: s.Watermark, Operation: s.Operation}
	if !ref.validOrigin() || s.Rows == nil || s.Address == "lead" && len(s.Rows) == 0 {
		return nil, ForkRoleRef{}, errors.New("managed role Fork has an invalid origin or row set")
	}
	if (s.GoalSetRevision == 0) != (s.Goals == "") || s.Goals != "" &&
		(s.Address != "lead" || s.GoalSetRevision > s.Watermark.Sequence || !s.Goals.valid()) {
		return nil, ForkRoleRef{}, errors.New("managed role Fork has invalid goals")
	}
	var textBytes int
	for _, row := range s.Rows {
		if (row.Role != "user" && row.Role != "assistant") || row.Text == "" || len(row.Text) > 16<<10 ||
			!utf8.ValidString(row.Text) || strings.ContainsRune(row.Text, 0) || len(row.Text) > ForkSeedLimit-textBytes {
			return nil, ForkRoleRef{}, errors.New("managed role Fork has invalid rows")
		}
		textBytes += len(row.Text)
	}
	body, err := json.Marshal(forkRolePayload{Version: forkRoleVersion, ForkRoleSeed: s})
	if err != nil || len(body) > ForkSeedLimit {
		return nil, ForkRoleRef{}, errors.New("managed role Fork payload exceeds its bound")
	}
	digest := sha256.Sum256(body)
	ref.Bytes, ref.SHA256 = uint64(len(body)), hex.EncodeToString(digest[:])
	return body, ref, nil
}

// VerifyForkRoleSeed checks the same private bytes the launcher will seal.
// Canonical encoding rejects added fields, alternate encodings and trailing LF.
func VerifyForkRoleSeed(body []byte, expected ForkRoleRef) (ForkRoleSeed, error) {
	if !expected.Valid() || uint64(len(body)) != expected.Bytes {
		return ForkRoleSeed{}, errors.New("managed role Fork payload size differs")
	}
	var seed forkRolePayload
	if err := json.Unmarshal(body, &seed); err != nil || seed.Version != forkRoleVersion {
		return ForkRoleSeed{}, errors.New("managed role Fork payload version or shape differs")
	}
	canonical, ref, err := seed.ForkRoleSeed.Encode()
	if err != nil || ref != expected || !bytes.Equal(canonical, body) {
		return ForkRoleSeed{}, errors.New("managed role Fork payload differs from the accepted ref")
	}
	return seed.ForkRoleSeed, nil
}
