//go:build linux

package teamruntime

import (
	"context"
	"path/filepath"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type SnajpagentPeerStartupIntent struct {
	Lead          SnajpagentTeamCaller
	Host          supervisor.WorkerHostRef
	Worker        supervisor.WorkerRequestRef
	ContextSHA256 string
}

type SnajpagentPeerStartupProof struct {
	Worker supervisor.WorkerReceipt
	Anchor sessionview.StartupAnchor
}

func SnajpagentPeerStartupKey(ref agentbackend.SessionRef, address string) inputdelivery.ManagedKey {
	return inputdelivery.ManagedKey{Kind: inputdelivery.ManagedPeerStartup, Session: ref, Member: address}
}

func NewSnajpagentPeerStartup(lead SnajpagentTeamCaller, host supervisor.Observation, member SnajpagentRosterMember,
	worker supervisor.WorkerRequestRef,
) (inputdelivery.ManagedAttempt, error) {
	detail := SnajpagentPeerStartupIntent{Lead: lead, Host: host.WorkerHost(), Worker: worker, ContextSHA256: member.HostContextSHA256}
	raw, err := snajpagentManagedDetail(detail)
	if err != nil {
		return inputdelivery.ManagedAttempt{}, err
	}
	row := inputdelivery.ManagedAttempt{Schema: 1, Key: SnajpagentPeerStartupKey(lead.Session, member.Selection.Address),
		Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedPeerStartup, Caller: "lead", Target: member.Selection.Address,
			Incarnation: member.Incarnation, BindingRevision: member.PriorBindingRevision + 1,
			Selection: inputdelivery.Digest(raw), Operation: member.AddID, Detail: raw}}
	return row, row.Validate(lead.Session.Workspace)
}

func (intent SnajpagentPeerStartupIntent) Validate(row inputdelivery.ManagedAttempt, member SnajpagentRosterMember) bool {
	return row.Key == SnajpagentPeerStartupKey(intent.Lead.Session, member.Selection.Address) &&
		row.Intent.Selection == inputdelivery.Digest(row.Intent.Detail) && validSnajpagentTeamCaller(intent.Lead) &&
		intent.Lead.Member == "lead" && row.Intent.Incarnation == member.Incarnation &&
		row.Intent.BindingRevision == member.PriorBindingRevision+1 && row.Intent.Operation == member.AddID &&
		intent.Worker.Member == member.Selection.Address && intent.Worker.RequestID == member.AddID &&
		intent.Worker.AddID == member.AddID && intent.Worker.MemberIncarnation == member.Incarnation &&
		lowerHexTeam(intent.Worker.Digest, 64) && lowerHexTeam(intent.ContextSHA256, 64) &&
		intent.ContextSHA256 == member.HostContextSHA256
}

func ReadSnajpagentPeerStartup(row inputdelivery.ManagedAttempt, member SnajpagentRosterMember,
) (SnajpagentPeerStartupIntent, SnajpagentPeerStartupProof, error) {
	var intent SnajpagentPeerStartupIntent
	var proof SnajpagentPeerStartupProof
	if row.Validate(row.Key.Session.Workspace) != nil || row.Retired ||
		!snajpagentDecodeManagedDetail(row.Intent.Detail, &intent) || !intent.Validate(row, member) {
		return intent, proof, ErrSnajpagentTeamHeld
	}
	if row.WorkerProof.State == "" {
		return intent, proof, nil
	}
	if !snajpagentDecodeManagedDetail(row.WorkerProof.Detail, &proof) ||
		proof.Worker.State != supervisor.WorkerReady || proof.Worker.RequestID != intent.Worker.RequestID ||
		proof.Worker.Owner.SessionID != row.WorkerProof.OwnerSession || proof.Worker.Owner.InstanceID != row.WorkerProof.OwnerInstance ||
		!proof.Anchor.Valid() || proof.Anchor.ContextSHA256 != intent.ContextSHA256 {
		return intent, SnajpagentPeerStartupProof{}, ErrSnajpagentTeamHeld
	}
	return intent, proof, nil
}

func ObserveSnajpagentPeerStartup(row inputdelivery.ManagedAttempt, worker supervisor.WorkerReceipt,
	anchor sessionview.StartupAnchor,
) (inputdelivery.ManagedAttempt, error) {
	if row.Key.Kind != inputdelivery.ManagedPeerStartup || !row.WorkerIssued || row.Retired ||
		row.WorkerProof.State != "" || worker.RequestID != row.Intent.Operation || worker.State != supervisor.WorkerReady || !anchor.Valid() {
		return row, ErrSnajpagentTeamHeld
	}
	raw, err := snajpagentManagedDetail(SnajpagentPeerStartupProof{Worker: worker, Anchor: anchor})
	if err != nil {
		return row, err
	}
	row.WorkerProof = inputdelivery.ManagedWorkerProof{State: inputdelivery.ManagedProofReady, RequestID: worker.RequestID,
		OwnerSession: worker.Owner.SessionID, OwnerInstance: worker.Owner.InstanceID, Detail: raw}
	return row, row.Validate(row.Key.Session.Workspace)
}

func readReadySnajpagentPeer(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef,
	member SnajpagentRosterMember,
) (SnajpagentReadyMember, error) {
	var zero SnajpagentReadyMember
	if member.Ready == nil || !member.validReadyOrigin() {
		return zero, ErrSnajpagentTeamHeld
	}
	row, err := store.Load(ctx, SnajpagentPeerStartupKey(ref, member.Selection.Address))
	if err != nil {
		return zero, err
	}
	intent, proof, err := ReadSnajpagentPeerStartup(row, member)
	owner := proof.Worker.Owner
	if err != nil || !row.ReadyPublished || member.Ready.Startup == nil || proof.Anchor != *member.Ready.Startup ||
		owner.SessionID != member.Ready.SessionID || owner.InstanceID != member.Ready.InstanceID {
		return zero, ErrSnajpagentTeamHeld
	}
	// The lead route has the same instance root as every admitted member.
	directory := filepath.Join(filepath.Dir(filepath.Dir(intent.Lead.Identity.Directory)), member.Selection.Address, "dotdir")
	identity := backend.Identity{BackendID: "snajpagent", ConversationID: owner.SessionID, Generation: owner.InstanceID,
		Directory: directory, ScopeKey: inputdelivery.Digest([]string{"snajpagent-team-member", member.GrantDigest})}
	caller := SnajpagentTeamCaller{Session: ref, Member: member.Selection.Address, Incarnation: member.Incarnation,
		Identity: identity, Owner: sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}}
	return SnajpagentReadyMember{Caller: caller, WorkerRef: intent.Worker, Worker: proof.Worker, Startup: &proof.Anchor}, nil
}

func VerifySnajpagentPeerStage(ctx context.Context, store *inputdelivery.ManagedStore, custody sessionlaunch.LeadCustody,
	member SnajpagentRosterMember, host supervisor.Observation, wire supervisor.WorkerWireRequest, stage supervisor.WorkerRequest,
) (supervisor.MemberLaunchAdmission, error) {
	var zero supervisor.MemberLaunchAdmission
	validOrigin := custody.Phase == sessionlaunch.InputProved && stage.ForkRole.IsZero()
	if custody.Phase == sessionlaunch.ForkProved {
		loaded, err := supervisor.MemberStageRef(host, stage)
		validOrigin = err == nil && loaded == wire.Worker && custody.Spec.Worker.ValidForkRole() && stage.ValidForkRole() &&
			stage.ForkRole.Operation == custody.Spec.Worker.ForkRole.Operation && stage.ForkRole.Address == member.Selection.Address
	}
	if !stage.IRCStartupPeer || stage.Name != custody.Binding.Slug+"/"+member.Selection.Address ||
		!validOrigin || custody.Spec.Worker.HostContextSHA256 == "" ||
		custody.Supervisor != host || wire.Host != host.WorkerHost() || stage.ConfigDigest != member.ConfigDigest ||
		member.PackageRoot != custody.OriginalApp() || custody.Spec.Descriptor.AppStorePath != host.Descriptor.AppStorePath || member.ExecutionAccess != "full_access" ||
		stage.WorkingDirectory != custody.Spec.Worker.WorkingDirectory {
		return zero, ErrSnajpagentTeamHeld
	}
	ref := agentbackend.SessionRef{Workspace: custody.Binding.Workspace, Slug: custody.Binding.Slug, Incarnation: custody.Binding.SessionIncarnation}
	row, err := store.Load(ctx, SnajpagentPeerStartupKey(ref, member.Selection.Address))
	if err != nil {
		return zero, err
	}
	intent, _, err := ReadSnajpagentPeerStartup(row, member)
	if err != nil || !row.WorkerIssued || intent.Host != wire.Host || intent.Worker != wire.Worker ||
		intent.Lead.Owner.SessionID != custody.Owner.SessionID || intent.Lead.Owner.InstanceID != custody.Owner.InstanceID ||
		intent.Lead.Incarnation != custody.Spec.LeadIncarnation || stage.HostContextSHA256 != intent.ContextSHA256 ||
		(wire.Operation == supervisor.WorkerWireStart && (member.Ready != nil || row.WorkerProof.State != "")) {
		return zero, ErrSnajpagentTeamHeld
	}
	return supervisor.MemberLaunchAdmission{LeadRef: custody.Worker,
		Lead: supervisor.WorkerReceipt{RequestID: custody.Worker.RequestID, State: supervisor.WorkerReady,
			Owner: custody.Owner, PreviousOwner: custody.Spec.Worker.ManagedResume.Owner},
		ContextSHA256: member.HostContextSHA256}, nil
}
