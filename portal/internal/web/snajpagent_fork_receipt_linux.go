//go:build linux

package web

import (
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const snajpagentWholeForkReceiptSchema = 10

// The accepted receipt owns the original seed bytes. Worker and continuation
// records carry only the comparable reference for their own role.
type snajpagentWholeForkRequest struct {
	SourceSlug                  string                    `json:"sourceSlug"`
	SourceReceiptID             string                    `json:"sourceReceiptId"`
	SourceReceiptSHA256         string                    `json:"sourceReceiptSha256"`
	SourceDeletionHistorySHA256 string                    `json:"sourceDeletionHistorySha256"`
	SourceSessionIncarnation    string                    `json:"sourceSessionIncarnation"`
	SourceBindingRevision       uint64                    `json:"sourceBindingRevision"`
	SourceBindingSHA256         string                    `json:"sourceBindingSha256"`
	SourceRosterSHA256          string                    `json:"sourceRosterSha256,omitempty"`
	SourceApp                   string                    `json:"sourceApp"`
	SourceSensitive             bool                      `json:"sourceSensitive"`
	DestinationApp              string                    `json:"destinationApp"`
	Roles                       []snajpagentWholeForkRole `json:"roles"`
}

type snajpagentWholeForkRole struct {
	SourceOwner           ownerlaunch.Owner          `json:"sourceOwner"`
	SourceIncarnation     string                     `json:"sourceIncarnation"`
	SourceWorkerSHA256    string                     `json:"sourceWorkerSha256"`
	SourceSettingsSHA256  string                     `json:"sourceSettingsSha256"`
	SourceInitialSequence uint64                     `json:"sourceInitialSequence,omitempty"`
	SourceInitialRequest  string                     `json:"sourceInitialRequest,omitempty"`
	SourceStartup         *sessionview.StartupAnchor `json:"sourceStartup,omitempty"`
	Ref                   ownerlaunch.ForkRoleRef    `json:"ref"`
	Seed                  ownerlaunch.ForkRoleSeed   `json:"seed"`
}

func (f *snajpagentWholeForkRequest) role(address string) *snajpagentWholeForkRole {
	if f != nil {
		for i := range f.Roles {
			if f.Roles[i].Ref.Address == address {
				return &f.Roles[i]
			}
		}
	}
	return nil
}

func (f snajpagentWholeForkRequest) valid(request snajpagentNewRequest, identity snajpagentCreationIdentity) bool {
	addresses := []string{"lead"}
	if request.Team != nil {
		addresses = request.Team.addresses()
	}
	if !session.ValidSlug(f.SourceSlug) || f.SourceSlug == request.Slug || f.SourceSensitive && !request.Sensitive ||
		!messageDigestPattern.MatchString(f.SourceReceiptID) || !messageDigestPattern.MatchString(f.SourceReceiptSHA256) ||
		!messageDigestPattern.MatchString(f.SourceDeletionHistorySHA256) || !messageDigestPattern.MatchString(f.SourceSessionIncarnation) ||
		f.SourceBindingRevision < 3 || !messageDigestPattern.MatchString(f.SourceBindingSHA256) ||
		(request.Team != nil) != messageDigestPattern.MatchString(f.SourceRosterSHA256) ||
		request.Team == nil && (f.SourceRosterSHA256 != "" || f.SourceBindingRevision != 3) ||
		!filepath.IsAbs(f.SourceApp) || filepath.Clean(f.SourceApp) != f.SourceApp ||
		!filepath.IsAbs(f.DestinationApp) || filepath.Clean(f.DestinationApp) != f.DestinationApp ||
		len(f.Roles) != len(addresses) {
		return false
	}
	operation := f.Roles[0].Ref.Operation
	seenNative := map[string]bool{operation: true}
	seenIncarnation := make(map[string]bool, len(f.Roles))
	for i, role := range f.Roles {
		if !role.valid(addresses[i], operation) || seenNative[role.Ref.Source] || seenNative[role.Ref.Child] ||
			seenIncarnation[role.SourceIncarnation] || role.Seed.Goals != "" && !identity.GoalPolicyV1 {
			return false
		}
		seenNative[role.Ref.Source], seenNative[role.Ref.Child] = true, true
		seenIncarnation[role.SourceIncarnation] = true
	}
	return true
}

func (role snajpagentWholeForkRole) valid(address, operation string) bool {
	ref, err := role.Seed.Ref()
	owner := role.SourceOwner
	if err != nil || ref != role.Ref || ref.Address != address || ref.Operation != operation ||
		owner.SessionID != ref.Source || !snajpagentNativeID.MatchString(owner.InstanceID) || owner.PID <= 0 ||
		owner.StartTicks == 0 || !queueClientMessageIDPattern.MatchString(owner.BootID) ||
		!messageDigestPattern.MatchString(role.SourceIncarnation) || !messageDigestPattern.MatchString(role.SourceWorkerSHA256) ||
		!messageDigestPattern.MatchString(role.SourceSettingsSHA256) {
		return false
	}
	if role.SourceStartup != nil {
		return address != "lead" && role.SourceInitialSequence == 0 && role.SourceInitialRequest == "" &&
			role.SourceStartup.Matches(sessionview.DirectWatermark(ref.Watermark))
	}
	return role.SourceInitialSequence > 0 && role.SourceInitialSequence <= ref.Watermark.Sequence &&
		snajpagentNativeID.MatchString(role.SourceInitialRequest)
}
