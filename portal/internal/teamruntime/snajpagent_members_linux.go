//go:build linux

package teamruntime

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"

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
	Startup    *sessionview.StartupAnchor `json:",omitempty"`
}

func ReadSnajpagentReadyMember(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef,
	member SnajpagentRosterMember,
) (SnajpagentReadyMember, error) {
	var zero SnajpagentReadyMember
	if store == nil {
		return zero, ErrSnajpagentTeamUnavailable
	}
	if member.HostContextSHA256 != "" {
		return readReadySnajpagentPeer(ctx, store, ref, member)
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
	return currentSnajpagentReadyMember(ctx, store, ref, member, lead, original, nil)
}

// CurrentRecoveredSnajpagentStartup preserves the original roster and Ready
// proof. The roots come from verified retained custody. Check joins the two
// Ready records to the ordered member transfer chain under the same guards.
func CurrentRecoveredSnajpagentStartup(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef,
	member SnajpagentRosterMember, lead sessionlaunch.LeadCustody, originalApp, currentApp string,
	check func(context.Context, SnajpagentReadyMember, SnajpagentReadyMember) error,
) (SnajpagentReadyMember, error) {
	original, err := ReadSnajpagentReadyMember(ctx, store, ref, member)
	if err != nil || original.Startup == nil || check == nil || lead.Spec.Worker.Action != supervisor.WorkerResume ||
		originalApp == "" || originalApp != member.PackageRoot || currentApp == "" ||
		currentApp != lead.Spec.Descriptor.AppStorePath || currentApp != lead.Supervisor.Descriptor.AppStorePath {
		return SnajpagentReadyMember{}, errors.Join(err, ErrSnajpagentTeamHeld)
	}
	return currentSnajpagentReadyMember(ctx, store, ref, member, lead, original, func(ctx context.Context, current SnajpagentReadyMember) error {
		return check(ctx, original, current)
	})
}

func currentSnajpagentReadyMember(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef, member SnajpagentRosterMember, lead sessionlaunch.LeadCustody,
	original SnajpagentReadyMember, checkRecoveredStartup func(context.Context, SnajpagentReadyMember) error,
) (SnajpagentReadyMember, error) {
	var zero SnajpagentReadyMember
	readySHA256 := inputdelivery.Digest(original)
	memberApp := lead.Spec.Descriptor.AppStorePath
	if _, adopted := lead.AdoptedUpdate(); adopted {
		memberApp = lead.OriginalApp()
	}
	for _, current := range lead.Members {
		worker := current.Spec.Request
		if worker.Member != member.Selection.Address {
			continue
		}
		stageRef, refErr := supervisor.MemberStageRef(lead.Supervisor, worker)
		prior := worker.ManagedResume
		policyOK := false
		if original.Startup != nil {
			policyOK = worker.IRCStartupPeer && worker.HostContextSHA256 == member.HostContextSHA256 &&
				worker.HostToolSHA256 == "" && reflect.DeepEqual(current.Spec.Startup, original.Startup)
		} else {
			_, tool, toolErr := supervisor.MemberReportTool(member.Selection.Instructions)
			policyOK = toolErr == nil && member.ToolPolicyDigest == tool && worker.HostToolSHA256 == tool
		}
		originalTransfer := prior.Predecessor.Worker == original.WorkerRef
		originMatches := prior.Predecessor.Host.Descriptor.AppStorePath == member.PackageRoot
		if originalTransfer && !originMatches && original.Startup != nil && checkRecoveredStartup == nil {
			// A peer can first join after the team has moved packages. Match
			// that exact launch host against the original issued Add.
			row, err := store.Load(ctx, SnajpagentPeerStartupKey(ref, member.Selection.Address))
			if err != nil {
				return zero, err
			}
			intent, proof, err := ReadSnajpagentPeerStartup(row, member)
			originMatches = err == nil && intent.Host == prior.Predecessor.Host.WorkerHost() && proof.Worker == original.Worker
		}
		if refErr != nil || !policyOK || stageRef != current.Worker || member.AddID != worker.AddID ||
			member.Incarnation != worker.MemberIncarnation || member.ConfigDigest != worker.ConfigDigest ||
			checkRecoveredStartup == nil && member.PackageRoot != memberApp ||
			member.ExecutionAccess != "full_access" ||
			originalTransfer && (prior.ReadySHA256 != readySHA256 || prior.Owner != original.Worker.Owner ||
				!originMatches) ||
			prior.Predecessor.Worker.AddID != member.AddID || prior.Predecessor.Worker.MemberIncarnation != member.Incarnation ||
			prior.Owner.SessionID != original.Worker.Owner.SessionID || current.Spec.FirstInput != original.FirstInput ||
			current.Ready.State != supervisor.WorkerReady || current.Ready.RequestID != worker.ID ||
			current.Ready.PreviousOwner != prior.Owner || current.Ready.Owner.SessionID != original.Worker.Owner.SessionID ||
			current.Ready.Owner.InstanceID == prior.Owner.InstanceID || current.Ready.Owner.BootID != lead.Supervisor.BootID {
			return zero, ErrSnajpagentTeamHeld
		}
		projected := original
		projected.WorkerRef, projected.Worker = current.Worker, current.Ready
		projected.Caller.Owner.InstanceID = current.Ready.Owner.InstanceID
		projected.Caller.Identity.Generation = current.Ready.Owner.InstanceID
		if checkRecoveredStartup != nil {
			if err := checkRecoveredStartup(ctx, projected); err != nil {
				return zero, err
			}
		}
		return projected, ctx.Err()
	}
	// The complete restored prefix has two publication revisions per member.
	// An Add published after that prefix starts on this host.
	if checkRecoveredStartup == nil && member.Ready.BindingRevision > 3+uint64(len(lead.Members))*2 &&
		original.Worker.Owner.BootID == lead.Supervisor.BootID &&
		original.Worker.PreviousOwner == (ownerlaunch.Owner{}) {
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
		Lead: supervisor.WorkerReceipt{RequestID: custody.Worker.RequestID, State: supervisor.WorkerReady,
			Owner: custody.Owner, PreviousOwner: custody.Spec.Worker.ManagedResume.Owner},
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

// SnajpagentLifecycleMember pairs the original Add with the exact ready
// assignment and its sealed writer boundary.
type SnajpagentLifecycleMember struct {
	Member     SnajpagentRosterMember
	Ready      SnajpagentReadyMember
	Original   SnajpagentReadyMember
	Continuity sessionlaunch.WriterContinuity
	Cut        uint64
}

// ReadSnajpagentLifecycleTeam checks both directions of the frozen assignment
// inventory and scopes each Report to its original recipient and assignment.
// The caller holds Team and destination exclusion throughout. No native actions
// occur here. checkReport may collect exact unsettled records for passive lookup.
func ReadSnajpagentLifecycleTeam(ctx context.Context, store *inputdelivery.ManagedStore, lead SnajpagentTeamCaller,
	leadOwner ownerlaunch.Owner, executable, cgroup string, members map[string]SnajpagentLifecycleMember,
	checkReport func(inputdelivery.ManagedAttempt) bool, continuity ...sessionlaunch.WriterContinuity,
) error {
	if store == nil || !validSnajpagentTeamCaller(lead) || lead.Member != "lead" || checkReport == nil {
		return ErrSnajpagentTeamHeld
	}
	leadProof := sessionlaunch.WriterContinuity{}
	if len(continuity) == 1 {
		leadProof = continuity[0]
	}
	from := func(scope sessionlaunch.WriterContinuity, current SnajpagentTeamCaller, saved SnajpagentTeamCaller) (sessionlaunch.WriterInterval, bool) {
		if len(scope.Intervals) == 0 {
			return sessionlaunch.WriterInterval{}, current == saved
		}
		window, ok := scope.ClaimedBy(saved.Owner.SessionID, saved.Owner.InstanceID)
		current.Owner = saved.Owner
		current.Identity.Generation = saved.Owner.InstanceID
		return window, ok && current == saved && window.Outgoing != nil
	}
	seen := make(map[string]bool, len(members))
	if err := store.ReadTeamLifecycle(ctx, lead.Session, inputdelivery.ManagedAssignment, func(row inputdelivery.ManagedAttempt) bool {
		address := row.Key.Member
		saved, exists := members[address]
		if !exists || seen[address] || saved.Member.HostContextSHA256 != "" {
			return false
		}
		assignment, err := snajpagentAssignmentFromManaged(row)
		original := saved.Original
		if original.WorkerRef == (supervisor.WorkerRequestRef{}) {
			original = saved.Ready
		}
		issuer, issued := from(leadProof, lead, assignment.Lead)
		assignmentGroup := cgroup
		if len(leadProof.Intervals) != 0 {
			assignmentGroup = issuer.ControlGroup
			issued = issued && issuer.Supervisor.WorkerHost() == assignment.WorkerHost
		}
		if err != nil || !issued || assignment.Member.Cgroup != assignmentGroup || assignment.Receipt == nil ||
			assignment.Worker == nil || *assignment.Worker != original.Worker || *assignment.Receipt != original.FirstInput ||
			assignment.Receipt.Sequence > saved.Cut || assignment.WorkerRef != original.WorkerRef {
			return false
		}
		if len(saved.Continuity.Intervals) != 0 {
			memberIssuer, ok := saved.Continuity.Issuer(original.Worker.Owner)
			if !ok || memberIssuer.Supervisor != issuer.Supervisor || !memberIssuer.Contains(original.FirstInput.Sequence, saved.Cut) {
				return false
			}
		}
		caller, err := validateSnajpagentReadyMember(assignment, saved.Member, original.WorkerRef, original.Worker.Owner)
		if err != nil || caller != original.Caller || !snajpagentLifecycleEnvelope(assignment.Wire, "lead", address, assignment.MessageID) {
			return false
		}
		seen[address] = true
		return true
	}); err != nil {
		return errors.Join(err, ErrSnajpagentTeamHeld)
	}
	if err := store.ReadTeamLifecycle(ctx, lead.Session, inputdelivery.ManagedPeerStartup, func(row inputdelivery.ManagedAttempt) bool {
		address := row.Key.Member
		saved, exists := members[address]
		if !exists || seen[address] || saved.Member.HostContextSHA256 == "" || saved.Member.Ready == nil ||
			saved.Member.Ready.Startup == nil || !row.ReadyPublished {
			return false
		}
		intent, proof, err := ReadSnajpagentPeerStartup(row, saved.Member)
		original := saved.Original
		if original.WorkerRef == (supervisor.WorkerRequestRef{}) {
			original = saved.Ready
		}
		issuer, issued := from(leadProof, lead, intent.Lead)
		if len(leadProof.Intervals) != 0 {
			issued = issued && issuer.Supervisor.WorkerHost() == intent.Host
		}
		if err != nil || !issued || original.Startup == nil || proof.Anchor != *original.Startup ||
			proof.Anchor != *saved.Member.Ready.Startup || proof.Anchor.Sequence > saved.Cut ||
			intent.Worker != original.WorkerRef || proof.Worker != original.Worker {
			return false
		}
		if len(saved.Continuity.Intervals) != 0 {
			memberIssuer, ok := saved.Continuity.Issuer(original.Worker.Owner)
			if !ok || memberIssuer.Supervisor != issuer.Supervisor || !memberIssuer.Contains(proof.Anchor.Sequence, saved.Cut) {
				return false
			}
		}
		seen[address] = true
		return true
	}); err != nil || len(seen) != len(members) {
		return errors.Join(err, ErrSnajpagentTeamHeld)
	}

	return store.ReadTeamLifecycle(ctx, lead.Session, inputdelivery.ManagedReport, func(row inputdelivery.ManagedAttempt) bool {
		saved, exists := members[row.Key.Member]
		if !exists || saved.Member.Ready == nil {
			return false
		}
		reportRow := row
		reportRow.Retired = false // A fenced unissued claim retains its original intent.
		report, err := snajpagentReportFromManaged(reportRow)
		if err != nil {
			return false
		}
		leadIssuer, leadOK := from(leadProof, lead, report.Lead)
		memberIssuer, memberOK := from(saved.Continuity, saved.Ready.Caller, report.Member)
		owner, group := leadOwner, cgroup
		if len(leadProof.Intervals) != 0 {
			owner, group = leadIssuer.Owner, leadIssuer.ControlGroup
			leadOK = leadOK && leadIssuer.Supervisor == memberIssuer.Supervisor &&
				(row.InputProof.Sequence == 0 || leadIssuer.Contains(row.InputProof.Sequence, 0))
		}
		return leadOK && memberOK && report.LeadOwner == owner && report.LeadCgroup == group &&
			report.LeadDotdir == lead.Identity.Directory && report.LeadExecutable == executable &&
			report.AssignmentID == saved.Member.Ready.MessageID &&
			snajpagentLifecycleEnvelope(report.Wire, report.Member.Member, "lead", report.MessageID) && checkReport(row)
	})
}

func snajpagentLifecycleEnvelope(wire, from, to, id string) bool {
	marker := ":first-assignment-body:"
	sample := teamAssignmentEnvelope(from, to, marker)
	prefix, suffix, _ := strings.Cut(sample, marker)
	message, ok := strings.CutPrefix(wire, prefix)
	if !ok {
		return false
	}
	message, ok = strings.CutSuffix(message, suffix)
	return ok && validSnajpagentTeamMessage(id, to, message) && wire == teamAssignmentEnvelope(from, to, message)
}

// LookupSnajpagentLifecycleReport reuses the saved Report decoder and exact
// receipt projection, without opening a controller or changing its claim.
func LookupSnajpagentLifecycleReport(ctx context.Context, client *sessionview.Client,
	row inputdelivery.ManagedAttempt,
) (inputdelivery.ManagedInputProof, error) {
	var zero inputdelivery.ManagedInputProof
	r, err := snajpagentReportFromManaged(row)
	if err != nil || row.Key.Kind != inputdelivery.ManagedReport || !row.InputIssued || client == nil || client.Identity() != r.Lead.Owner {
		return zero, ErrSnajpagentTeamHeld
	}
	request := sessionview.TurnRequest{Owner: r.Lead.Owner, RequestID: r.NativeID, TurnID: r.TurnID}
	receipt, err := client.LookupTurnReceipt(ctx, request, sessionview.TurnSteer)
	if err != nil {
		return zero, err
	}
	r, err = applyReportReceipt(r, receipt)
	if err != nil || r.State != SnajpagentTeamAccepted && r.State != SnajpagentTeamRefused {
		return zero, ErrSnajpagentTeamHeld
	}
	next, err := snajpagentReportToManaged(r)
	return next.InputProof, err
}
