//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentTeamAdmission struct {
	assign teamruntime.SnajpagentTeamAssignmentAdmission
	report teamruntime.SnajpagentTeamReportAdmission
}

func (a snajpagentTeamAdmission) Assign(ctx context.Context, caller teamruntime.SnajpagentTeamCaller, req teamruntime.SnajpagentTeamAssignment) (teamruntime.SnajpagentTeamAssignmentAdmission, error) {
	if caller != a.assign.Lead || req.To != a.assign.Member.Member {
		return teamruntime.SnajpagentTeamAssignmentAdmission{}, teamruntime.ErrSnajpagentTeamPolicy
	}
	return a.assign, ctx.Err()
}

func (a snajpagentTeamAdmission) Report(ctx context.Context, caller teamruntime.SnajpagentTeamCaller, _ teamruntime.SnajpagentTeamReport) (teamruntime.SnajpagentTeamReportAdmission, error) {
	if caller != a.report.Member {
		return teamruntime.SnajpagentTeamReportAdmission{}, teamruntime.ErrSnajpagentTeamPolicy
	}
	return a.report, ctx.Err()
}

type snajpagentTeamExchange struct {
	call func(context.Context, supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error)
}

func (m snajpagentTeamExchange) Start(ctx context.Context, request supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error) {
	if request.Operation != supervisor.WorkerWireStart {
		return supervisor.WorkerWireReply{}, teamruntime.ErrSnajpagentTeamPolicy
	}
	return m.call(ctx, request)
}

func (m snajpagentTeamExchange) Inspect(ctx context.Context, request supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error) {
	if request.Operation != supervisor.WorkerWireInspect {
		return supervisor.WorkerWireReply{}, teamruntime.ErrSnajpagentTeamPolicy
	}
	return m.call(ctx, request)
}

func (op *SnajpagentTeamScope) member(address string) (teamruntime.SnajpagentRosterMember, bool) {
	if op.Roster != nil {
		for _, member := range op.Roster.Members {
			if member.Selection.Address == address {
				return member, true
			}
		}
	}
	return teamruntime.SnajpagentRosterMember{}, false
}

func (op *SnajpagentTeamScope) leadCaller() teamruntime.SnajpagentTeamCaller {
	lead := op.Custody
	ref := agentbackend.SessionRef{Workspace: lead.Binding.Workspace, Slug: lead.Binding.Slug, Incarnation: lead.Binding.SessionIncarnation}
	id := backend.Identity{BackendID: string(lead.Binding.Backend), ConversationID: lead.Owner.SessionID, Generation: lead.Owner.InstanceID,
		Directory: filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir"),
		ScopeKey:  inputdelivery.Digest([]string{"snajpagent-team-lead", lead.Binding.CreationReceiptID, lead.Spec.LeadIncarnation})}
	return teamruntime.SnajpagentTeamCaller{Session: ref, Member: "lead", Incarnation: lead.Spec.LeadIncarnation,
		Identity: id, Owner: sessionview.Identity{SessionID: lead.Owner.SessionID, InstanceID: lead.Owner.InstanceID}}
}

func (s *Server) assignSnajpagentTeamMember(ctx context.Context, op *SnajpagentTeamScope, request teamRequestBody) error {
	if request.Address != "" || request.Role != "" || request.Preset != "" || request.modelProvided || request.effortProvided ||
		(request.From != "" && request.From != "lead") {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	member, exists := op.member(request.To)
	if !exists || member.PackageRoot != op.config.PackageRoot || member.CatalogDigest != op.config.Catalog.CatalogDigest {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	lead := op.leadCaller()
	address := member.Selection.Address
	directory := filepath.Join(op.Custody.Spec.InstanceDirectory, "members", address)
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	route := teamruntime.SnajpagentTeamMemberRoute{Session: lead.Session, Member: address,
		Incarnation: member.Incarnation, ScopeKey: inputdelivery.Digest([]string{"snajpagent-team-member", member.GrantDigest}),
		Directory: filepath.Join(directory, "dotdir"), Executable: executable}
	assignment := teamruntime.SnajpagentTeamAssignment{MessageID: request.MessageID, To: request.To, Text: request.Message}
	commitment, err := teamruntime.SnajpagentAssignmentStartup(route, member.AddID, assignment)
	if err != nil {
		return err
	}
	if op.Custody.Spec.Worker.HostContextSHA256 != "" {
		if member.Ready == nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if err := op.Check(ctx); err != nil {
			return err
		}
		return errSnajpagentTeamNativeIRCRequired
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return err
	}
	host, err := hostcontroller.New(op.config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return err
	}
	fresh, observed, _, err := observeSnajpagentHistoryOwner(ctx, host, op.Custody)
	if err != nil {
		return err
	}
	leadView, peer, err := ownerlaunch.ConnectView(ctx, lead.Identity.Directory, executable, op.Custody.Owner, fresh.ControlGroup)
	if err != nil {
		return err
	}
	defer leadView.Close()
	route.Cgroup = fresh.ControlGroup
	stage := supervisor.WorkerRequest{ID: member.AddID, Member: address, Action: supervisor.WorkerStart,
		WorkingDirectory: op.Custody.Spec.Worker.WorkingDirectory, ConfigDigest: member.ConfigDigest,
		Name: op.config.Scope.Slug + "/" + address, AddID: member.AddID, MemberIncarnation: member.Incarnation,
		ManagedNewV1: commitment, HostToolSHA256: member.ToolPolicyDigest, IRCControl: true}
	ref, err := supervisor.MemberStageRef(observed, stage)
	if err != nil {
		return err
	}
	check := func(ctx context.Context) error { return errors.Join(op.Check(ctx), peer(ctx)) }
	lease := teamruntime.SnajpagentTeamLease{Check: check, Release: func() {}}
	admission := snajpagentTeamAdmission{assign: teamruntime.SnajpagentTeamAssignmentAdmission{SnajpagentTeamLease: lease,
		Lead: lead, AddID: member.AddID, Member: route, WorkerHost: observed.WorkerHost(), Worker: ref,
		Stage: func(ctx context.Context, digest string) (supervisor.WorkerRequestRef, error) {
			if digest != commitment {
				return supervisor.WorkerRequestRef{}, teamruntime.ErrSnajpagentTeamConflict
			}
			if err := check(ctx); err != nil {
				return supervisor.WorkerRequestRef{}, err
			}
			if err := s.stageSnajpagentMemberConfig(ctx, directory, member); err != nil {
				return supervisor.WorkerRequestRef{}, err
			}
			return host.StageMember(observed, stage)
		},
		Ready: func(ctx context.Context, result teamruntime.SnajpagentTeamAssignmentResult) error {
			return op.publishMemberReady(ctx, member, result, check)
		}}}
	exchange := snajpagentTeamExchange{call: func(ctx context.Context, wire supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error) {
		if wire.Host != observed.WorkerHost() || wire.Worker != ref {
			return supervisor.WorkerWireReply{}, teamruntime.ErrSnajpagentTeamConflict
		}
		if err := check(ctx); err != nil {
			return supervisor.WorkerWireReply{}, err
		}
		return host.ExchangeMember(ctx, fresh, observed, op.Custody.Spec.WorkspaceUID, wire.Operation, wire.Worker)
	}}
	durable := func(ctx context.Context, attempt inputdelivery.ManagedAttempt) error {
		if attempt.Key.Kind != inputdelivery.ManagedAssignment || attempt.Key.Session != lead.Session || attempt.Key.Member != address {
			return teamruntime.ErrSnajpagentTeamPolicy
		}
		return ctx.Err()
	}
	delivery, err := teamruntime.NewSnajpagentTeamDelivery(store, admission, exchange, durable)
	if err != nil {
		return err
	}
	result, err := delivery.Assign(ctx, lead, assignment)
	if err != nil {
		return err
	}
	if !result.Ready {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return nil
}

func (s *Server) stageSnajpagentMemberConfig(ctx context.Context, directory string, member teamruntime.SnajpagentRosterMember) error {
	config, err := s.installedSnajpagentSelection(snajpagentNewRequest{HostProvider: s.config.SnajpagentNew.GatewayProvider,
		Profile: providerconfig.Gateway, Model: member.Selection.Model, Effort: member.Selection.Effort})
	if err != nil || checkInstalledSnajpagentEnrollment(ctx, config, s.config.SnajpagentNew) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	ini, err := acceptedSnajpagentTeamIRCConfig(config, member.Incarnation, member.ConfigDigest)
	if err != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return stageSnajpagentTeamWorkerConfig(directory, ini)
}

func stageSnajpagentTeamWorkerConfig(directory string, ini []byte) error {
	for _, path := range []string{directory, filepath.Join(directory, "dotdir"), filepath.Join(directory, "requests")} {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := privatePreparationDirectory(path); err != nil {
			return err
		}
		if err := syncPreparationDirectory(filepath.Dir(path)); err != nil {
			return err
		}
	}
	path := filepath.Join(directory, "config.ini")
	if err := verifySnajpagentNewConfig(path, ini); errors.Is(err, os.ErrNotExist) {
		if err := publishSnajpagentPrivateFile(path, ini); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return verifySnajpagentNewConfig(path, ini)
}

func (op *SnajpagentTeamScope) publishMemberReady(ctx context.Context, member teamruntime.SnajpagentRosterMember, result teamruntime.SnajpagentTeamAssignmentResult, check func(context.Context) error) error {
	if result.State != teamruntime.SnajpagentTeamAccepted || result.Receipt == nil || result.Worker == nil ||
		result.Worker.State != supervisor.WorkerReady || result.Receipt.Status != sessionview.Committed ||
		result.Receipt.Event != "input_received" || result.Receipt.RequestID != result.NativeID || result.Receipt.Sequence == 0 {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	owner := result.Worker.Owner
	if member.Ready != nil {
		ready := member.Ready
		if ready.InputID == result.NativeID && ready.MessageID == result.MessageID &&
			ready.SessionID == owner.SessionID && ready.InstanceID == owner.InstanceID {
			if op.partialReady == nil {
				return check(ctx)
			}
		} else {
			return teamruntime.ErrSnajpagentTeamConflict
		}
	}
	if err := op.lockForReady(ctx); err != nil {
		return err
	}
	current, err := op.teams.LoadSnajpagent(op.config.Scope.Slug)
	if err != nil {
		return err
	}
	binding, err := op.bindings.LoadRetained(op.config.Scope.Slug)
	if err != nil {
		return err
	}
	if op.partialReady != nil {
		if !reflect.DeepEqual(current, *op.Roster) || op.partialReady.VerifyBinding(op.Original, binding) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return op.finishMemberReady(ctx, member, owner, *op.partialReady, current, check)
	}
	if current.VerifyBinding(op.Original, binding) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	next := current
	next.Revision++
	next.Members = slices.Clone(current.Members)
	found := false
	for index, candidate := range current.Members {
		if reflect.DeepEqual(candidate, member) {
			found = true
			next.Members[index].Ready = &teamruntime.SnajpagentRosterReady{RosterRevision: next.Revision, BindingRevision: binding.Revision + 1,
				MessageID: result.MessageID, InputID: result.NativeID, SessionID: owner.SessionID, InstanceID: owner.InstanceID}
			break
		}
	}
	if !found {
		return teamruntime.ErrSnajpagentTeamConflict
	}
	return op.finishMemberReady(ctx, member, owner, current, next, check)
}

func (op *SnajpagentTeamScope) finishMemberReady(ctx context.Context, member teamruntime.SnajpagentRosterMember, owner ownerlaunch.Owner,
	current, next teamruntime.SnajpagentRoster, check func(context.Context) error,
) error {
	route := filepath.Join(op.Custody.Spec.InstanceDirectory, "members", member.Selection.Address, "dotdir")
	client, memberPeer, err := ownerlaunch.ConnectView(ctx, route, filepath.Join(member.PackageRoot, "bin", "snajpagent"), owner, op.Custody.Supervisor.ControlGroup)
	if err != nil {
		return err
	}
	defer client.Close()
	admit := func(ctx context.Context, scope agentbackend.SessionRef, receipt string) error {
		if scope != current.Scope() || receipt != current.RootCreationID {
			return teamruntime.ErrSnajpagentTeamConflict
		}
		_, err := op.admit(ctx, op.config.Scope)
		return err
	}
	verify := func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error {
		return errors.Join(check(ctx), memberPeer(ctx))
	}
	if err := op.teams.CompleteSnajpagentRoster(ctx, op.bindings, op.Original, &current, next, admit, verify); err != nil {
		return err
	}
	op.Roster = &next
	op.partialReady = nil
	return nil
}
