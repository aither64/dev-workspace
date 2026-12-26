package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

const snajpagentSendFrontierHeader = "X-Workspace-Send-Frontier"

type snajpagentFrontierSelection struct {
	HostProvider, Provider, Model, Effort, ConfigDigest string
	AuthorityRevision, CatalogRevision                  string
	Selectable                                          bool
	NativeDirect                                        bool `json:",omitempty"`
	PrimaryDaybreak                                     bool `json:",omitempty"`
}

func snajpagentSendFrontier(key [32]byte, grant *snajpagentHistoryGrant, owner ownerlaunch.Owner, pinned snajpagentPinnedHistory,
	selection snajpagentFrontierSelection, state sessionview.State, stopOperation string, bindingRevision uint64) string {
	snapshot := pinned.snapshot
	bound := history.Watermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256}
	identity := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
	mode := snajpagentGoalMarkerMatches(state, state.GoalPolicy.Present(), selection.Selectable)
	if snapshot.Owner != owner || snapshot.Directory.Inode == 0 || snapshot.Journal.Inode == 0 ||
		snapshot.Directory == snapshot.Journal || bound != pinned.bound ||
		!mode || !snajpagentDirectIdle(state, sessionview.DirectWatermark(bound), identity) ||
		!validSnajpagentFrontierSelection(selection) ||
		state.Provider != selection.Provider || state.Model != selection.Model || state.Effort != selection.Effort {
		return ""
	}
	var policy *sessionview.ManagedGoalPolicy
	if state.GoalPolicy.Present() {
		policy = &state.GoalPolicy
	}
	data, err := json.Marshal(struct {
		Grant, Policy, Receipt, Epoch string
		StopOperation                 string
		BindingRevision               uint64
		Scope                         SnajpagentReceiptScope
		Owner                         ownerlaunch.Owner
		Directory, Journal            ownerlaunch.JournalFileID
		Bound                         history.Watermark
		Selection                     snajpagentFrontierSelection
		GoalPolicy                    *sessionview.ManagedGoalPolicy `json:",omitempty"`
	}{
		Grant: grant.scope, Policy: grant.policyRevision, Receipt: grant.audience.receiptSHA256,
		Epoch: grant.audience.deletionEpoch, StopOperation: stopOperation, Scope: grant.audience.receipt, Owner: owner,
		Directory: snapshot.Directory, Journal: snapshot.Journal, Bound: bound, Selection: selection, BindingRevision: bindingRevision, GoalPolicy: policy,
	})
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("dev-workspace/snajpagent/send-frontier-v2\x00"))
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

func validSnajpagentFrontierSelection(selection snajpagentFrontierSelection) bool {
	if !codexproviders.ValidID(selection.HostProvider) || !messageDigestPattern.MatchString(selection.ConfigDigest) {
		return false
	}
	if selection.NativeDirect {
		return !selection.Selectable && selection.HostProvider == "openai" && selection.Provider == string(providerconfig.Subscription) &&
			selection.AuthorityRevision == "" && selection.CatalogRevision == ""
	}
	if selection.PrimaryDaybreak {
		return false
	}
	if selection.Selectable {
		return selection.AuthorityRevision == "" && selection.CatalogRevision == "" ||
			messageDigestPattern.MatchString(selection.AuthorityRevision) &&
				messageDigestPattern.MatchString(selection.CatalogRevision)
	}
	return selection.Provider == string(providerconfig.Gateway) && selection.HostProvider != "openai" &&
		selection.AuthorityRevision == "" && selection.CatalogRevision == ""
}

func admittedTeamDirect(lead sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) bool {
	worker := lead.Spec.Worker
	if validSnajpagentFixedDirectSelection(worker, selection) {
		return true
	}
	if !worker.FixedPrimarySelection || !worker.NativeTeamFallback || worker.NativeDirect ||
		worker.Member != "lead" || !selection.NativeDirect || selection.PrimaryDaybreak ||
		worker.ConfigDigest != selection.ConfigDigest || !validSnajpagentFrontierSelection(selection) {
		return false
	}
	qualified, err := supervisor.ReadTeamProviderMarker(lead.Spec.Descriptor.AppStorePath)
	return err == nil && qualified
}

func validSnajpagentFixedDirectSelection(worker supervisor.WorkerRequest, selection snajpagentFrontierSelection) bool {
	return worker.NativeDirect && selection.NativeDirect && worker.PrimaryDaybreak == selection.PrimaryDaybreak &&
		worker.ConfigDigest == selection.ConfigDigest && validSnajpagentFrontierSelection(selection)
}

// A selectable Solo owner can have the base, original-effort or workspace
// menu. The bound launch supplies both the source revision and config digest.
func (installed *SnajpagentNewServices) selectableSubscription(worker supervisor.WorkerRequest, selection snajpagentFrontierSelection) bool {
	if !worker.AllowPrimarySelection || !selection.Selectable || !validSnajpagentFrontierSelection(selection) ||
		selection.ConfigDigest != worker.ConfigDigest || selection.CatalogRevision != worker.ConfigDigest ||
		selection.Provider != string(providerconfig.Subscription) || selection.HostProvider != "openai" {
		return false
	}
	for _, menu := range append([]*providerconfig.LaunchMenu{installed.SelectionMenu, installed.OriginalEffortFallbackMenu}, installed.WorkspaceModels...) {
		if menu != nil && menu.AuthorityRevision == selection.AuthorityRevision && len(menu.Profiles) == 2 &&
			menu.Profiles[1].HostProvider == selection.HostProvider && menu.Profiles[1].Native == providerconfig.Subscription &&
			snajpagentProfileAllowsModel(menu.Profiles[1], selection.Model, selection.Effort) {
			return true
		}
	}
	return false
}
