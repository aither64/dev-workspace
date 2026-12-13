//go:build linux

package teamruntime

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func SnajpagentAssignmentStartup(member SnajpagentTeamMemberRoute, addID string, request SnajpagentTeamAssignment) (string, error) {
	if !validSnajpagentTeamSession(member.Session) || !projectUUIDPattern.MatchString(addID) ||
		!lowerHexTeam(member.Incarnation, 64) || member.Member != request.To ||
		!validSnajpagentTeamMessage(request.MessageID, request.To, request.Text) {
		return "", ErrSnajpagentTeamPolicy
	}
	return snajpagentFirstAssignmentCommitment(snajpagentFirstAssignmentID(member, addID, request.MessageID),
		teamAssignmentEnvelope("lead", request.To, request.Text)), nil
}

func ReadySnajpagentMember(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef,
	member SnajpagentRosterMember, worker supervisor.WorkerRequestRef, owner ownerlaunch.Owner,
) (SnajpagentTeamCaller, string, error) {
	var zero SnajpagentTeamCaller
	if store == nil || member.Ready == nil {
		return zero, "", ErrSnajpagentTeamHeld
	}
	r, found, err := newSnajpagentManagedRecords(store, nil).Assignment(ctx, ref, member.Selection.Address)
	if err != nil {
		return zero, "", err
	}
	if !found {
		return zero, "", ErrSnajpagentTeamHeld
	}
	caller, err := validateSnajpagentReadyMember(r, member, worker, owner)
	return caller, r.MessageID, err
}

func validateSnajpagentReadyMember(r snajpagentTeamAssignmentRecord, member SnajpagentRosterMember,
	worker supervisor.WorkerRequestRef, owner ownerlaunch.Owner,
) (SnajpagentTeamCaller, error) {
	ready := member.Ready
	if ready == nil || r.State != SnajpagentTeamAccepted || r.Receipt == nil || r.FirstInputID == "" ||
		r.Worker == nil || r.Worker.State != supervisor.WorkerReady || r.WorkerRef != worker ||
		r.AddID != member.AddID || r.Member.Incarnation != member.Incarnation || r.Worker.Owner != owner ||
		r.NativeID != ready.InputID || r.MessageID != ready.MessageID || owner.SessionID != ready.SessionID ||
		owner.InstanceID != ready.InstanceID || r.Receipt.RequestID != r.NativeID ||
		r.Receipt.Event != "input_received" || r.Receipt.Sequence == 0 || !r.Ready {
		return SnajpagentTeamCaller{}, ErrSnajpagentTeamHeld
	}
	return SnajpagentTeamCaller{Session: r.Session, Member: member.Selection.Address, Incarnation: member.Incarnation,
		Identity: r.Identity, Owner: sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}}, nil
}

type SnajpagentReadyMember struct {
	Caller     SnajpagentTeamCaller
	WorkerRef  supervisor.WorkerRequestRef
	Worker     supervisor.WorkerReceipt
	FirstInput sessionview.Receipt
}

func ReadSnajpagentReadyMember(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef,
	member SnajpagentRosterMember,
) (SnajpagentReadyMember, error) {
	var zero SnajpagentReadyMember
	if store == nil {
		return zero, ErrSnajpagentTeamUnavailable
	}
	r, found, err := newSnajpagentManagedRecords(store, nil).Assignment(ctx, ref, member.Selection.Address)
	if err != nil {
		return zero, err
	}
	if !found || r.Worker == nil {
		return zero, ErrSnajpagentTeamHeld
	}
	caller, err := validateSnajpagentReadyMember(r, member, r.WorkerRef, r.Worker.Owner)
	if err != nil {
		return zero, err
	}
	return SnajpagentReadyMember{Caller: caller, WorkerRef: r.WorkerRef, Worker: *r.Worker, FirstInput: *r.Receipt}, nil
}

// CurrentSnajpagentReadyMember keeps the original Add and first assignment
// proof, resolving the writer only through the published successor custody.
func CurrentSnajpagentReadyMember(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef,
	member SnajpagentRosterMember, lead sessionlaunch.LeadCustody,
) (SnajpagentReadyMember, error) {
	original, err := ReadSnajpagentReadyMember(ctx, store, ref, member)
	if err != nil || lead.Spec.Worker.Action != supervisor.WorkerResume {
		return original, err
	}
	var zero SnajpagentReadyMember
	readySHA256 := inputdelivery.Digest(original)
	for _, current := range lead.Members {
		worker := current.Spec.Request
		if worker.Member != member.Selection.Address {
			continue
		}
		ref, refErr := supervisor.MemberStageRef(lead.Supervisor, worker)
		prior := worker.ManagedResume
		_, tool, toolErr := supervisor.MemberReportTool(member.Selection.Instructions)
		if refErr != nil || toolErr != nil || ref != current.Worker || member.AddID != worker.AddID ||
			member.Incarnation != worker.MemberIncarnation || member.ConfigDigest != worker.ConfigDigest ||
			member.PackageRoot != lead.Spec.Descriptor.AppStorePath || member.ExecutionAccess != "full_access" ||
			member.ToolPolicyDigest != tool || worker.HostToolSHA256 != tool ||
			prior.ReadySHA256 != readySHA256 || prior.Predecessor.Worker != original.WorkerRef ||
			prior.Owner != original.Worker.Owner || current.Spec.FirstInput != original.FirstInput ||
			current.Ready.State != supervisor.WorkerReady || current.Ready.RequestID != worker.ID ||
			current.Ready.PreviousOwner != original.Worker.Owner || current.Ready.Owner.SessionID != original.Worker.Owner.SessionID ||
			current.Ready.Owner.InstanceID == original.Worker.Owner.InstanceID || current.Ready.Owner.BootID != lead.Supervisor.BootID {
			return zero, ErrSnajpagentTeamHeld
		}
		original.WorkerRef, original.Worker = current.Worker, current.Ready
		original.Caller.Owner.InstanceID = current.Ready.Owner.InstanceID
		original.Caller.Identity.Generation = current.Ready.Owner.InstanceID
		return original, ctx.Err()
	}
	return zero, ErrSnajpagentTeamHeld
}

// VerifySnajpagentMemberStage joins the installed supervisor's original v2
// request to current admitted Add metadata and its exact issued assignment.
// The caller obtains lead custody and delivery access under live authority.
func VerifySnajpagentMemberStage(ctx context.Context, store *inputdelivery.ManagedStore, custody sessionlaunch.LeadCustody,
	member SnajpagentRosterMember, host supervisor.Observation, request supervisor.WorkerWireRequest, stage supervisor.WorkerRequest,
) (supervisor.MemberLaunchAdmission, error) {
	var zero supervisor.MemberLaunchAdmission
	if store == nil || custody.Phase != sessionlaunch.InputProved || !custody.Spec.Worker.Fork.IsZero() ||
		custody.Supervisor != host || request.Host != host.WorkerHost() ||
		request.Version != supervisor.MemberWorkerWireVersion || request.Worker.Member != member.Selection.Address ||
		request.Worker.AddID != member.AddID || request.Worker.MemberIncarnation != member.Incarnation ||
		stage.Member != member.Selection.Address || stage.AddID != member.AddID || stage.MemberIncarnation != member.Incarnation ||
		stage.ConfigDigest != member.ConfigDigest || member.PackageRoot != host.Descriptor.AppStorePath ||
		member.ExecutionAccess != "full_access" || stage.WorkingDirectory != custody.Spec.Worker.WorkingDirectory ||
		(request.Operation == supervisor.WorkerWireStart && member.Ready != nil) {
		return zero, ErrSnajpagentTeamHeld
	}
	ref, err := supervisor.MemberStageRef(host, stage)
	if err != nil || ref != request.Worker {
		return zero, ErrSnajpagentTeamHeld
	}
	scope := custody.Spec
	record, found, err := newSnajpagentManagedRecords(store, nil).Assignment(ctx,
		agentbackend.SessionRef{Workspace: custody.Binding.Workspace, Slug: custody.Binding.Slug,
			Incarnation: custody.Binding.SessionIncarnation}, member.Selection.Address)
	if err != nil {
		return zero, err
	}
	dotdir := filepath.Join(scope.InstanceDirectory, "members", member.Selection.Address, "dotdir")
	if !found || record.State == SnajpagentTeamReserved || record.FirstInputID == "" ||
		record.WorkerHost != request.Host || record.WorkerRef != request.Worker || record.Member.Directory != dotdir ||
		record.Member.Executable != filepath.Join(member.PackageRoot, "bin", "snajpagent") ||
		record.Member.Cgroup != host.ControlGroup || record.Lead.Incarnation != scope.LeadIncarnation ||
		record.Lead.Owner.SessionID != custody.Owner.SessionID || record.Lead.Owner.InstanceID != custody.Owner.InstanceID ||
		stage.ManagedNewV1 != snajpagentFirstAssignmentCommitment(record.FirstInputID, record.Wire) {
		return zero, ErrSnajpagentTeamHeld
	}
	if request.Operation == supervisor.WorkerWireStart && (record.State != SnajpagentTeamWorkerIssued || record.Worker != nil) {
		return zero, ErrSnajpagentTeamHeld
	}
	_, digest, err := supervisor.MemberReportTool(member.Selection.Instructions)
	if err != nil || digest != stage.HostToolSHA256 || digest != member.ToolPolicyDigest {
		return zero, ErrSnajpagentTeamHeld
	}
	return supervisor.MemberLaunchAdmission{LeadRef: custody.Worker,
		Lead:         supervisor.WorkerReceipt{RequestID: custody.Worker.RequestID, State: supervisor.WorkerReady, Owner: custody.Owner},
		Instructions: member.Selection.Instructions}, nil
}

// NewSnajpagentTeamDelivery uses the existing provisioned managed store. The
// admission layer keeps runtime and Team locks through one operation; its
// SQL callback must consult only that frozen admission.
func NewSnajpagentTeamDelivery(store *inputdelivery.ManagedStore, admission SnajpagentTeamAdmission,
	members SnajpagentMemberControl, durable inputdelivery.ManagedAdmission,
) (SnajpagentTeamDelivery, error) {
	if store == nil || admission == nil || durable == nil {
		return SnajpagentTeamDelivery{}, ErrSnajpagentTeamUnavailable
	}
	return SnajpagentTeamDelivery{Admission: admission, Members: members, Records: newSnajpagentManagedRecords(store, durable)}, nil
}

// ReportResultForHost projects only the closed result. A transport or stale
// boundary after issuance leaves the exact external message recoverable.
func ReportResultForHost(result SnajpagentTeamReportResult, err error) supervisor.MemberReportResult {
	if err == nil && result.State == SnajpagentTeamAccepted && result.Receipt != nil &&
		result.Receipt.Event == "steering_added" && result.Receipt.Sequence > 0 {
		return supervisor.MemberReportCommitted
	}
	if result.State == SnajpagentTeamRefused ||
		(result.State == "" && errors.Is(err, ErrSnajpagentTeamPolicy)) {
		return supervisor.MemberReportRejected
	}
	return supervisor.MemberReportUnknown
}
