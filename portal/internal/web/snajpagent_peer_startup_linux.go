//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func (s *Server) snajpagentIRCStartupFrontier(ctx context.Context, config SnajpagentTeamConfig) (int, error) {
	receipt, _, err := readSnajpagentLifecycleReceipt(config.Scope)
	if err != nil || receipt.Request.Team == nil {
		return 0, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	sketch, err := teamruntime.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
	if err != nil {
		return 0, err
	}
	roster, err := sketch.LoadSnajpagent(config.Scope.Slug)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	// The unlocked read only identifies the one operation eligible for
	// recovery. The admitted scope below rechecks the full ordered prefix.
	address, addID := "", ""
	if len(roster.Members) != 0 {
		last := roster.Members[len(roster.Members)-1]
		_, id, found := receipt.Request.Team.member(last.Selection.Address)
		if !found || last.AddID != id {
			return 0, teamruntime.ErrSnajpagentTeamHeld
		}
		address, addID = last.Selection.Address, id
	}
	op, err := openSnajpagentTeamScope(ctx, config, false, false, addID, nil, address)
	if err != nil {
		return 0, err
	}
	next, err := snajpagentPeerStartupFrontier(ctx, op, receipt)
	return next, errors.Join(err, op.Close(ctx))
}

func snajpagentPeerStartupFrontier(ctx context.Context, op *SnajpagentTeamScope, receipt snajpagentCreationReceipt) (int, error) {
	team := receipt.Request.Team
	if team == nil || receipt.ReceiptID != op.Custody.Spec.ReceiptID || op.Custody.Spec.Worker.HostContextSHA256 == "" {
		return 0, teamruntime.ErrSnajpagentTeamHeld
	}
	if op.Roster == nil {
		return 0, op.Check(ctx)
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return 0, err
	}
	members := op.Roster.Members
	if op.Roster.IRC != nil || len(members) > len(team.Preset.Members) {
		return 0, teamruntime.ErrSnajpagentTeamHeld
	}
	for i, member := range members {
		if member.Selection != team.Preset.Members[i] || member.AddID != team.AddIDs[i] || member.HostContextSHA256 == "" ||
			member.CatalogDigest != op.config.Catalog.CatalogDigest || member.PackageRoot != op.Custody.OriginalApp() {
			return 0, teamruntime.ErrSnajpagentTeamHeld
		}
		if member.Ready == nil || i == len(members)-1 && op.partialReady != nil {
			if i != len(members)-1 {
				return 0, teamruntime.ErrSnajpagentTeamHeld
			}
			return i, op.Check(ctx)
		}
		if _, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, op.leadCaller().Session, member, op.Custody); err != nil {
			return 0, err
		}
	}
	return len(members), op.Check(ctx)
}

func (s *Server) startSnajpagentIRCMember(ctx context.Context, config SnajpagentTeamConfig,
	member teamruntime.MemberSpec, addID string,
) error {
	return s.startRoomPeer(ctx, config, member, addID, nil)
}

func (s *Server) startRoomPeer(ctx context.Context, config SnajpagentTeamConfig, member teamruntime.MemberSpec, addID string, addition *roomAddition) error {
	receipt, _, err := readSnajpagentLifecycleReceipt(config.Scope)
	if err != nil || receipt.Request.Team == nil {
		return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	team := receipt.Request.Team
	saved, savedAdd, found := team.member(member.Address)
	if addition == nil && (!found || saved != member || savedAdd != addID) || addition != nil && found {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	packet, contextDigest, err := team.memberContext(member.Instructions)
	if err != nil {
		return err
	}
	provider, err := s.installedSnajpagentSelection(snajpagentNewRequest{HostProvider: receipt.Request.HostProvider,
		Profile: receipt.Request.Profile, Model: member.Model, Effort: member.Effort})
	if err != nil || !receipt.Snajpagent.NativeDirect && checkInstalledSnajpagentEnrollment(ctx, provider, s.config.SnajpagentNew) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	installed := s.config.SnajpagentNew
	if !s.snajpagentNewTeamRouteAvailable(ctx, receipt.Snajpagent) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	var pin *SnajpagentEnrollmentPin
	var ini []byte
	if receipt.Snajpagent.authBound() {
		if _, err := s.installedSnajpagentProviderConfig(receipt); err != nil {
			return err
		}
		pin, err = s.openInstalledSnajpagentNewEnrollment(ctx, receipt)
		if err != nil || pin == nil {
			return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
		}
		defer pin.Close()
		if err := pin.sampleValid(ctx); err != nil {
			return err
		}
	}
	ini, err = prepareSnajpagentFullRoleConfig(provider, member.Address, receipt.Snajpagent, installed.receiptMenu(receipt))
	if err != nil {
		return err
	}
	host, err := hostcontroller.New(config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return err
	}
	op, err := openSnajpagentTeamScope(ctx, config, true, true, addID, nil, member.Address)
	if err != nil {
		return err
	}
	if addition != nil {
		// Re-resolve the exact selection under the same exclusive scope as Add.
		// A concurrent request may have consumed this address in the meantime.
		selected, err := s.fullTeamAddition(op, receipt, addition.request)
		expanded, expandErr := team.withRoster(op.Roster)
		if err != nil || expandErr != nil || selected != member || addition.request.MessageID != addID || !addition.admits(op.Roster) {
			return errors.Join(teamruntime.ErrSnajpagentTeamConflict, op.Close(ctx))
		}
		if !slices.Contains(expanded.AddIDs, addID) {
			expanded.Preset.Members = append(slices.Clone(expanded.Preset.Members), member)
			expanded.AddIDs = append(slices.Clone(expanded.AddIDs), addID)
		}
		receipt.Request.Team = expanded
	}
	launch, err := reserveSnajpagentPeerStart(ctx, op, host, receipt, member, addID, packet, contextDigest, ini, pin)
	if err := errors.Join(err, op.Close(ctx)); err != nil {
		return err
	}
	if launch.ref == (supervisor.WorkerRequestRef{}) {
		return nil
	}
	if pin != nil && (!s.snajpagentNewTeamRouteAvailable(ctx, receipt.Snajpagent) || pin.check(ctx) != nil) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	// The supervisor opens this scope again to verify the issued startup.
	// External Start/Inspect therefore runs after all local guards close.
	reply, err := host.ExchangeMember(ctx, launch.fresh, launch.host, launch.uid, launch.operation, launch.ref)
	// An issued frame may have been lost before admission. Only a fresh
	// inspection proving absence or an ownerless refusal permits another
	// Start. The supervisor repeats the lookup under its mutation slot.
	if err == nil && addition != nil && launch.retryStart(reply) {
		reply, err = host.ExchangeMember(ctx, launch.fresh, launch.host, launch.uid, supervisor.WorkerWireStart, launch.ref)
	}
	if err != nil || reply.Outcome != supervisor.WorkerFound || reply.Receipt == nil ||
		reply.Receipt.State != supervisor.WorkerReady ||
		(launch.saved.Worker != (supervisor.WorkerReceipt{}) && launch.saved.Worker != *reply.Receipt) {
		return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	worker := *reply.Receipt
	if pin != nil && (!s.snajpagentNewTeamRouteAvailable(ctx, receipt.Snajpagent) || pin.check(ctx) != nil) {
		return teamruntime.ErrSnajpagentTeamHeld
	}

	op, err = openSnajpagentTeamScope(ctx, config, true, true, addID, nil, member.Address)
	if err != nil {
		return err
	}
	err = completeSnajpagentPeerStart(ctx, op, launch, worker, launch.saved.Anchor, pin)
	return errors.Join(err, op.Close(ctx))
}

type snajpagentPeerLaunch struct {
	ref       supervisor.WorkerRequestRef
	fresh     hostcontroller.HostObservation
	host      supervisor.Observation
	uid       uint32
	operation supervisor.WorkerOperation
	row       inputdelivery.ManagedAttempt
	saved     teamruntime.SnajpagentPeerStartupProof
	fork      *snajpagentWholeForkRole
}

func (l snajpagentPeerLaunch) retryStart(reply supervisor.WorkerWireReply) bool {
	if l.operation != supervisor.WorkerWireInspect || l.saved.Worker != (supervisor.WorkerReceipt{}) || reply.Request.Worker != l.ref {
		return false
	}
	return reply.Outcome == supervisor.WorkerMissing && reply.Receipt == nil ||
		reply.Outcome == supervisor.WorkerFound && reply.Receipt != nil &&
			*reply.Receipt == (supervisor.WorkerReceipt{RequestID: l.ref.RequestID, State: supervisor.WorkerRefused})
}

func reserveSnajpagentPeerStart(ctx context.Context, op *SnajpagentTeamScope, host *hostcontroller.Controller,
	receipt snajpagentCreationReceipt, selection teamruntime.MemberSpec, addID, packet, contextDigest string, ini []byte, pin *SnajpagentEnrollmentPin,
) (snajpagentPeerLaunch, error) {
	var launch snajpagentPeerLaunch
	frontier, err := snajpagentPeerStartupFrontier(ctx, op, receipt)
	if err != nil {
		return launch, err
	}
	team := receipt.Request.Team
	identity := receipt.Snajpagent
	if identity.authBound() != (pin != nil) || !identity.matchesProvider(op.Custody.Spec.Worker) {
		return launch, teamruntime.ErrSnajpagentTeamHeld
	}
	slot := slices.Index(team.AddIDs, addID)
	if slot < 0 || slot > frontier {
		return launch, teamruntime.ErrSnajpagentTeamHeld
	}
	if slot < frontier {
		return launch, op.Check(ctx)
	}
	fresh, observed, _, err := observeSnajpagentHistoryOwner(ctx, host, op.Custody)
	if err != nil {
		return launch, err
	}
	lead := op.leadCaller()
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	leadView, peer, err := ownerlaunch.ConnectView(ctx, lead.Identity.Directory, executable, op.Custody.Owner, fresh.ControlGroup)
	if err != nil {
		return launch, err
	}
	defer leadView.Close()
	if pin != nil {
		state, err := leadView.NextState(ctx)
		if err != nil || !pin.matches(state) {
			return launch, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
		}
	}
	check := func(ctx context.Context) error {
		if pin != nil && pin.check(ctx) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return errors.Join(op.Check(ctx), peer(ctx))
	}
	if err := check(ctx); err != nil {
		return launch, err
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return launch, err
	}
	member, found := op.member(selection.Address)
	if !found || op.partialPeerAdd {
		if err := requireAbsentSnajpagentPeerStart(ctx, store, lead.Session, selection.Address); err != nil {
			return launch, err
		}
		member, err = publishSnajpagentPeerAdd(ctx, op, selection, addID, contextDigest, ini, check)
		if err != nil {
			return launch, err
		}
	}
	if member.Selection != selection || member.AddID != addID || member.HostContextSHA256 != contextDigest || member.ConfigDigest != planDigest(string(ini)) {
		return launch, teamruntime.ErrSnajpagentTeamConflict
	}
	stage := supervisor.WorkerRequest{ID: member.AddID, Member: selection.Address, Action: supervisor.WorkerStart,
		WorkingDirectory: op.Custody.Spec.Worker.WorkingDirectory, ConfigDigest: member.ConfigDigest,
		Name: op.config.Scope.Slug + "/" + selection.Address, AddID: member.AddID, MemberIncarnation: member.Incarnation,
		HostContext: packet, HostContextSHA256: contextDigest, IRCControl: true, IRCStartupPeer: true,
		NativeTeamFallback: identity.NativeTeamFallback, NativeDirect: identity.NativeDirect, PrimaryDaybreak: identity.PrimaryDaybreak}
	fork := receipt.Request.WholeFork.role(member.Selection.Address)
	if receipt.Request.WholeFork != nil {
		if fork == nil || receipt.Request.WholeFork.DestinationApp != observed.Descriptor.AppStorePath ||
			receipt.Request.WholeFork.Roles[0].Ref != op.Custody.Spec.Worker.ForkRole {
			return launch, teamruntime.ErrSnajpagentTeamHeld
		}
		stage.ForkRole = fork.Ref
	}
	ref, err := supervisor.MemberStageRef(observed, stage)
	if err != nil {
		return launch, err
	}
	row, err := teamruntime.NewSnajpagentPeerStartup(lead, observed, member, ref)
	if err != nil {
		return launch, err
	}
	foundRow, err := store.Load(ctx, row.Key)
	if errors.Is(err, inputdelivery.ErrNotFound) {
		if op.partialReady != nil || member.Ready != nil {
			return launch, teamruntime.ErrSnajpagentTeamHeld
		}
		if err := saveSnajpagentPeerStart(ctx, store, check, nil, row); err != nil {
			return launch, err
		}
		foundRow = row
	} else if err != nil {
		return launch, err
	}
	if !reflect.DeepEqual(foundRow.Intent, row.Intent) {
		return launch, teamruntime.ErrSnajpagentTeamConflict
	}
	_, saved, err := teamruntime.ReadSnajpagentPeerStartup(foundRow, member)
	if err != nil || (op.partialReady != nil && saved.Worker == (supervisor.WorkerReceipt{})) {
		return launch, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	operation := supervisor.WorkerWireInspect
	if !foundRow.WorkerIssued {
		dir := filepath.Join(op.Custody.Spec.InstanceDirectory, "members", selection.Address)
		if err := stageSnajpagentTeamWorkerConfig(dir, ini); err != nil {
			return launch, err
		}
		if fork != nil {
			if err := check(ctx); err != nil {
				return launch, err
			}
			if err := supervisor.StageForkRoleSeed(op.Custody.Spec.InstanceDirectory, stage, fork.Seed); err != nil {
				return launch, err
			}
		}
		staged, err := host.StageMember(observed, stage)
		if err != nil || staged != ref {
			return launch, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
		}
		issued := foundRow
		issued.WorkerIssued = true
		if err := saveSnajpagentPeerStart(ctx, store, check, &foundRow, issued); err != nil {
			return launch, err
		}
		foundRow, operation = issued, supervisor.WorkerWireStart
	}
	return snajpagentPeerLaunch{ref: ref, fresh: fresh, host: observed, uid: op.Custody.Spec.WorkspaceUID,
		operation: operation, row: foundRow, saved: saved, fork: fork}, nil
}

func requireAbsentSnajpagentPeerStart(ctx context.Context, store *inputdelivery.ManagedStore,
	ref agentbackend.SessionRef, address string,
) error {
	_, err := store.Load(ctx, teamruntime.SnajpagentPeerStartupKey(ref, address))
	if !errors.Is(err, inputdelivery.ErrNotFound) {
		return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	return nil
}

func publishSnajpagentPeerAdd(ctx context.Context, op *SnajpagentTeamScope, selection teamruntime.MemberSpec,
	addID, contextDigest string, ini []byte, check func(context.Context) error,
) (teamruntime.SnajpagentRosterMember, error) {
	var member teamruntime.SnajpagentRosterMember
	next := teamruntime.NewSnajpagentRoster(op.Original)
	prior := op.Roster
	if op.partialPeerAdd {
		next = *op.Roster
		var ok bool
		prior, ok = next.BeforeLastAdd(addID)
		if !ok {
			return member, teamruntime.ErrSnajpagentTeamHeld
		}
		member = next.Members[len(next.Members)-1]
	} else {
		if prior != nil {
			next = *prior
		}
		suffix, ok := strings.CutPrefix(selection.Address, selection.Role)
		index, err := strconv.ParseUint(suffix, 10, 64)
		if !ok || err != nil {
			return member, teamruntime.ErrSnajpagentTeamPolicy
		}
		// The grant belongs to the original team catalog. The startup
		// intent binds the executing supervisor, including after an update.
		grant := inputdelivery.Digest([]any{"snajpagent-irc-peer-v2", next.Scope(), next.RootCreationID, addID,
			selection, next.Revision, op.Custody.Binding.Revision, op.config.Catalog.CatalogDigest, op.Custody.OriginalApp(), contextDigest})
		member = teamruntime.SnajpagentRosterMember{Selection: selection, Index: index, AddID: addID, AddedAt: time.Now().UTC(),
			Incarnation: inputdelivery.Digest([]string{"snajpagent-member-v1", grant}), PriorRosterRevision: next.Revision,
			PriorBindingRevision: op.Custody.Binding.Revision, GrantDigest: grant, CatalogDigest: op.config.Catalog.CatalogDigest,
			PackageRoot: op.Custody.OriginalApp(), ExecutionAccess: "full_access", HostContextSHA256: contextDigest,
			ConfigDigest: planDigest(string(ini))}
		next.Revision++
		next.Members = append(slices.Clone(next.Members), member)
	}
	if member.Selection != selection || member.AddID != addID || member.HostContextSHA256 != contextDigest || member.ConfigDigest != planDigest(string(ini)) {
		return member, teamruntime.ErrSnajpagentTeamConflict
	}
	if err := completeSnajpagentPeerRoster(ctx, op, prior, next, check); err != nil {
		return member, err
	}
	op.Roster = &next
	op.partialPeerAdd = false
	return member, nil
}

func completeSnajpagentPeerStart(ctx context.Context, op *SnajpagentTeamScope, launch snajpagentPeerLaunch,
	worker supervisor.WorkerReceipt, savedAnchor sessionview.StartupAnchor, pin *SnajpagentEnrollmentPin,
) error {
	member, found := op.member(launch.ref.Member)
	if !found || op.Custody.Supervisor != launch.host || worker.RequestID != launch.ref.RequestID ||
		(op.Custody.Spec.Worker.NativeTeamFallback || op.Custody.Spec.Worker.NativeDirect) != (pin != nil) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	dir := filepath.Join(op.Custody.Spec.InstanceDirectory, "members", member.Selection.Address, "dotdir")
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	view, peer, err := ownerlaunch.ConnectView(ctx, dir, executable, worker.Owner, launch.fresh.ControlGroup)
	if err != nil {
		return err
	}
	defer view.Close()
	state, err := view.NextState(ctx)
	profile := providerconfig.Gateway
	if op.Custody.Spec.Worker.NativeDirect {
		profile = providerconfig.Subscription
	}
	if err != nil || state.Active || !state.Startup.Valid() || state.Startup.ContextSHA256 != member.HostContextSHA256 ||
		(savedAnchor.Valid() && savedAnchor != state.Startup) ||
		pin != nil && (!pin.matches(state) || state.Provider != string(profile) ||
			state.Model != member.Selection.Model || state.Effort != member.Selection.Effort) {
		return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	check := func(ctx context.Context) error {
		if pin != nil && pin.check(ctx) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return errors.Join(op.Check(ctx), peer(ctx))
	}
	if launch.fork != nil {
		current, _, err := readSnajpagentLifecycleReceipt(op.config.Scope)
		if err != nil || current.ReceiptID != op.Custody.Spec.ReceiptID ||
			!reflect.DeepEqual(current.Request.WholeFork.role(member.Selection.Address), launch.fork) || check(ctx) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		ref := agentbackend.ConversationRef{Session: op.leadCaller().Session, Backend: snajpagentNewBackend,
			Member: member.Selection.Address, Incarnation: member.Incarnation, NativeID: worker.Owner.SessionID}
		if err := verifySnajpagentWholeForkImport(ctx, op.config.PackageRoot, dir, launch.fresh.ControlGroup,
			ref, worker.Owner, state.Startup, *launch.fork, false, pin); err != nil {
			return err
		}
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return err
	}
	row, err := store.Load(ctx, launch.row.Key)
	if err != nil || !reflect.DeepEqual(row.Intent, launch.row.Intent) || !row.WorkerIssued {
		return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	_, stored, err := teamruntime.ReadSnajpagentPeerStartup(row, member)
	if err != nil {
		return err
	}
	if row.WorkerProof.State == "" {
		next, err := teamruntime.ObserveSnajpagentPeerStartup(row, worker, state.Startup)
		if err != nil {
			return err
		}
		if err := saveSnajpagentPeerStart(ctx, store, check, &row, next); err != nil {
			return err
		}
		row = next
	} else if stored.Worker != worker || stored.Anchor != state.Startup {
		return teamruntime.ErrSnajpagentTeamConflict
	}
	// Freeze the proved anchor before updating roster and binding. Exact
	// recovery can finish either half of the publication without launching.
	if !row.ReadyPublished {
		next := row
		next.ReadyPublished = true
		if err := saveSnajpagentPeerStart(ctx, store, check, &row, next); err != nil {
			return err
		}
	}
	current := *op.Roster
	next := current
	if member.Ready == nil {
		next.Revision++
		next.Members = slices.Clone(current.Members)
		index := slices.IndexFunc(next.Members, func(m teamruntime.SnajpagentRosterMember) bool {
			return m.AddID == member.AddID
		})
		next.Members[index].Ready = &teamruntime.SnajpagentRosterReady{RosterRevision: next.Revision,
			BindingRevision: next.Revision + 3, SessionID: worker.Owner.SessionID, InstanceID: worker.Owner.InstanceID, Startup: &state.Startup}
		if current.RoomIRC != nil {
			room := *current.RoomIRC
			room.RosterRevision = next.Revision
			room.Owners = append(slices.Clone(room.Owners), teamruntime.SnajpagentIRCRoomOwner{Address: member.Selection.Address, WorkerSHA256: inputdelivery.Digest(launch.ref), Session: worker.Owner.SessionID, Instance: worker.Owner.InstanceID})
			next.RoomIRC = &room
		}
	} else {
		if member.Ready.Startup == nil || *member.Ready.Startup != state.Startup ||
			member.Ready.SessionID != worker.Owner.SessionID || member.Ready.InstanceID != worker.Owner.InstanceID {
			return teamruntime.ErrSnajpagentTeamConflict
		}
		if op.partialReady == nil {
			return check(ctx)
		}
		current = *op.partialReady
	}
	return completeSnajpagentPeerRoster(ctx, op, &current, next, check)
}

func completeSnajpagentPeerRoster(ctx context.Context, op *SnajpagentTeamScope, prior *teamruntime.SnajpagentRoster,
	next teamruntime.SnajpagentRoster, check func(context.Context) error,
) error {
	admit := func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if ref != next.Scope() || receipt != next.RootCreationID {
			return teamruntime.ErrSnajpagentTeamPolicy
		}
		_, err := op.admit(ctx, op.config.Scope)
		return err
	}
	return op.teams.CompleteSnajpagentRoster(ctx, op.bindings, op.Original, prior, next, admit,
		func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error { return check(ctx) })
}

func saveSnajpagentPeerStart(ctx context.Context, store *inputdelivery.ManagedStore, check func(context.Context) error,
	prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt,
) error {
	if err := check(ctx); err != nil {
		return err
	}
	saved, err := store.CAS(ctx, prior, next, func(ctx context.Context, attempt inputdelivery.ManagedAttempt) error {
		if attempt.Key != next.Key || attempt.Key.Kind != inputdelivery.ManagedPeerStartup {
			return teamruntime.ErrSnajpagentTeamPolicy
		}
		return ctx.Err()
	})
	if err == nil && !saved {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return err
}
