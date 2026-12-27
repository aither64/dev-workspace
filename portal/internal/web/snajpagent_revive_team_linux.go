//go:build linux

package web

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/google/uuid"
)

type snajpagentResumeTeamPlan struct {
	models   []teamWorkerModel
	roster   teamruntime.SnajpagentRoster
	launches []supervisor.WorkerLaunchProjection
	cuts     []string
}

// readSnajpagentResumeTeam reauthorizes each frozen installed role and launch
// before any restoration. It only reads the original named Ready records.
func (s *Server) readSnajpagentResumeTeam(ctx context.Context, scope SnajpagentReceiptScope, record SnajpagentArchiveRecord, issued int, originalApp string) (snajpagentResumeTeamPlan, error) {
	var zero snajpagentResumeTeamPlan
	installed := s.config.SnajpagentNew
	c := record.Cohort
	if installed == nil || installed.CheckTeam == nil || installed.CheckHistoryPair == nil ||
		installed.CheckTeam(ctx) != nil || installed.CheckHistoryPair(ctx) != nil ||
		c == nil || c.NativeTeamFallback && (installed.CheckNativeTeamFallback == nil || installed.CheckNativeTeamFallback(ctx) != nil) ||
		record.nativeDirect() && installed.checkDirectProvider(ctx) != nil ||
		record.Phase != "drained" || issued < 0 || issued > len(c.Members) {
		return zero, sessionlaunch.ErrHeld
	}
	teams, err := agentteams.LoadInstalled(s.config.PackageRoot)
	if err != nil || !teams.Managed || teams.Catalog == nil || !teams.Catalog.FullExecutionAccess() {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	store, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return zero, err
	}
	unlock, err := store.LockOperationShared(ctx, scope.Slug)
	if err != nil {
		return zero, err
	}
	defer unlock()
	roster, err := store.LoadSnajpagent(scope.Slug)
	if err != nil || len(roster.Members) != len(c.Members) || roster.Scope() != record.Sample.Target.Session ||
		roster.RootCreationID != record.Sample.ReceiptID ||
		c.Final == nil && inputdelivery.Digest(roster) != c.RosterSHA256 ||
		c.Final != nil && (inputdelivery.Digest(roster) != c.Final.RosterSHA256 || !c.matchesRevokedRoster(roster)) {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	var origin snajpagentCreationReceipt
	if c.RoomIRC != nil {
		receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
		if err != nil || planDigest(string(raw)) != record.Sample.ReceiptSHA256 ||
			!record.matchesReceiptProvider(receipt.Snajpagent) || !matchesSnajpagentFullLifecycleRoster(receipt, roster) {
			return zero, sessionlaunch.ErrHeld
		}
		origin = receipt
		if receipt.Snajpagent.NativeTeamFallback && installed.checkSelectionMenu(ctx, receipt.Snajpagent) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		if !installed.matchesRetainedPreset(teams.Catalog, receipt) {
			return zero, sessionlaunch.ErrHeld
		}
	}
	plan := snajpagentResumeTeamPlan{roster: roster}
	if origin.Snajpagent.NativeDirect && len(c.Members) != 0 && peerSelectionSupported(c.Members[0].Worker.Host.Descriptor.AppStorePath) {
		plan.models = teamWorkerModels(installed.teamMenu(c.Members[0].Worker.Host.Descriptor.AppStorePath, origin), string(providerconfig.Subscription))
	}
	for i, m := range roster.Members {
		seal := c.Members[i]
		var launch supervisor.WorkerLaunchProjection
		if i >= issued {
			launch, err = supervisor.ReadWorkerLaunch(filepath.Dir(record.Sample.Socket), seal.Worker.Host,
				seal.Worker.Worker, seal.Sampled.Owner, seal.Sampled.Executable, installed.AuthDirectory)
			if err != nil || launch.Predecessor != seal.Worker || launch.Owner != seal.Sampled.Owner ||
				!record.matchesProvider(launch.Request) ||
				m.Ready == nil || m.Ready.SessionID != launch.Owner.SessionID ||
				m.Ready.InputID != seal.FirstInput.RequestID || !seal.matchesOrigin(seal.FirstInput, m.Ready.Startup) || !matchesSnajpagentMemberPredecessor(record, i, m, launch) ||
				s.checkSnajpagentResumeMemberLaunch(ctx, scope, teams.Catalog, originalApp, m, launch, origin) != nil {
				return zero, errors.Join(err, sessionlaunch.ErrHeld)
			}
		}

		if seal.Receipt == nil || seal.Receipt.Status != sessionview.Prepared || !seal.Receipt.ScopedFor(seal.Request) ||
			!seal.matchesProof(seal.Receipt.Proof, record.authBound()) ||
			record.authBound() && (record.Receipt == nil || seal.Receipt.Proof.AuthRevision != record.Receipt.Proof.AuthRevision) {
			return zero, sessionlaunch.ErrHeld
		}
		cut, err := snajpagentResumeJournalCut(c.memberCut(i), seal.Receipt.Proof)
		if err != nil {
			return zero, err
		}
		plan.launches, plan.cuts = append(plan.launches, launch), append(plan.cuts, cut)
	}
	return plan, ctx.Err()
}

func (installed *SnajpagentNewServices) matchesRetainedPreset(catalog *agentteams.Catalog, receipt snajpagentCreationReceipt) bool {
	menu := installed.receiptMenu(receipt)
	id := receipt.Request.Team.Preset.ID
	current, err := teamruntime.FindCatalogPreset(*catalog, id)
	if err == nil && matchesSnajpagentRetainedFullPreset(menu, current, receipt) {
		return true
	}
	source, err := teamruntime.SourceCatalogPreset(*catalog, id)
	return err == nil && matchesSnajpagentRetainedFullPreset(menu, source, receipt)
}

func matchesSnajpagentRetainedFullPreset(menu *providerconfig.LaunchMenu, current teamruntime.Preset, receipt snajpagentCreationReceipt) bool {
	saved := receipt.Request.Team.Preset
	if receipt.Request.WholeFork != nil {
		// The receipt and frozen roster own the inherited seat settings. The
		// installed preset proves the same catalogue policy on reopen.
		return saved.ID == current.ID && saved.CatalogDigest == current.CatalogDigest && saved.TeamDigest == current.TeamDigest &&
			(!receipt.Snajpagent.NativeDirect || snajpagentDirectPresetSelection(menu, saved, receipt.Snajpagent.DaybreakPreset) == nil)
	}
	current, err := snajpagentResolveStartingRoles(current, receipt.Snajpagent, receipt.Request.Model, receipt.Request.Effort)
	if err != nil || !reflect.DeepEqual(current, saved) {
		return false
	}
	return !receipt.Snajpagent.NativeDirect || snajpagentDirectPresetSelection(menu, current, receipt.Snajpagent.DaybreakPreset) == nil
}

func matchesSnajpagentMemberPredecessor(record SnajpagentArchiveRecord, i int, m teamruntime.SnajpagentRosterMember,
	launch supervisor.WorkerLaunchProjection,
) bool {
	worker := launch.Request
	if completed := record.CompletedResume; completed != nil && i < len(completed.Members) {
		cohort := completed.Request.Cohort
		return cohort != nil && i < len(cohort.Members) && completed.Members[i].Ready != nil &&
			cohort.Members[i].Request == worker && completed.Members[i].Worker == launch.Predecessor.Worker &&
			completed.Members[i].Ready.Owner == launch.Owner &&
			completed.Members[i].Ready.PreviousOwner == worker.ManagedResume.Owner
	}
	return m.Ready != nil && m.Ready.InstanceID == launch.Owner.InstanceID && worker.Action == supervisor.WorkerStart &&
		worker.ID == m.AddID && worker.Name == record.Sample.Target.Session.Slug+"/"+m.Selection.Address && worker.SessionID == ""
}

func (s *Server) checkSnajpagentResumeMemberLaunch(ctx context.Context, scope SnajpagentReceiptScope, catalog *agentteams.Catalog,
	originalApp string, member teamruntime.SnajpagentRosterMember, launch supervisor.WorkerLaunchProjection, origin snajpagentCreationReceipt,
) error {
	installed := s.config.SnajpagentNew
	selected, worker := member.Selection, launch.Request
	team := origin.Request.Team
	if fork := origin.Request.WholeFork; fork != nil {
		role := fork.role(selected.Address)
		if role == nil || role.Ref.Child != launch.Owner.SessionID || fork.DestinationApp != originalApp || !worker.Fork.IsZero() ||
			member.Ready == nil || member.Ready.Startup == nil || !member.Ready.Startup.Valid() ||
			!(worker.Action == supervisor.WorkerStart && worker.ForkRole == role.Ref ||
				worker.Action == supervisor.WorkerResume && worker.ForkRole.IsZero()) {
			return sessionlaunch.ErrHeld
		}
	} else if !worker.ForkRole.IsZero() {
		return sessionlaunch.ErrHeld
	}
	if member.ExecutionAccess != "full_access" || member.CatalogDigest != catalog.CatalogDigest ||
		member.PackageRoot != originalApp || worker.AllowPrimarySelection || (team != nil) != worker.IRCStartupPeer ||
		worker.Member != selected.Address || worker.AddID != member.AddID || worker.MemberIncarnation != member.Incarnation ||
		!worker.IRCControl || !archivePeerLaunchMatches(member, worker) ||
		team != nil && !origin.Snajpagent.matchesProvider(worker) ||
		worker.WorkingDirectory != filepath.Join(scope.Workspace, "work", scope.Slug) || worker.ConfigDigest != member.ConfigDigest || launch.Native.AuthDirectory != installed.AuthDirectory {
		return sessionlaunch.ErrHeld
	}
	if team != nil {
		packet, digest, err := team.memberContext(selected.Instructions)
		if err != nil || worker.HostContext != packet || worker.HostContextSHA256 != digest {
			return sessionlaunch.ErrHeld
		}
	} else {
		current, err := teamruntime.ResolveRole(catalog, "", selected.Role, true)
		if err != nil || selected.Model != current.Model ||
			(selected.Effort != current.Effort && !slices.Contains(current.AllowedEfforts, selected.Effort)) ||
			selected.Behavior != current.Behavior || selected.Purpose != current.Purpose || selected.Access != current.Access ||
			selected.Instructions != current.Instructions {
			return sessionlaunch.ErrHeld
		}
		_, tool, err := supervisor.MemberReportTool(selected.Instructions)
		if err != nil || tool != worker.HostToolSHA256 || tool != member.ToolPolicyDigest {
			return sessionlaunch.ErrHeld
		}
	}
	request := snajpagentNewRequest{HostProvider: installed.GatewayProvider,
		Profile: providerconfig.Gateway, Model: selected.Model, Effort: selected.Effort}
	if worker.NativeDirect {
		request.HostProvider, request.Profile = origin.Request.HostProvider, origin.Request.Profile
	}
	config, err := s.installedSnajpagentSelection(request)
	if err != nil || !worker.NativeDirect && checkInstalledSnajpagentEnrollment(ctx, config, installed) != nil ||
		worker.NativeDirect && installed.checkSelectionMenu(ctx, origin.Snajpagent) != nil {
		return sessionlaunch.ErrHeld
	}
	var ini []byte
	if worker.IRCStartupPeer {
		ini, err = prepareSnajpagentFullRoleConfig(config, selected.Address, origin.Snajpagent, installed.receiptMenu(origin))
	} else {
		ini, err = acceptedSnajpagentTeamIRCConfig(config, member.Incarnation, member.ConfigDigest)
	}
	if err != nil || !bytes.Equal(ini, launch.Config) {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (p snajpagentResumeTeamPlan) build(record SnajpagentArchiveRecord) (*sessionlaunch.ManagedResumeCohort, error) {
	cohort := &sessionlaunch.ManagedResumeCohort{BindingSHA256: record.Sample.Target.BindingDigest, RosterSHA256: inputdelivery.Digest(p.roster)}
	for i, launch := range p.launches {
		id, err := uuid.NewRandom()
		if err != nil {
			return nil, err
		}
		seal := record.Cohort.Members[i]
		request := launch.Request
		request.ID, request.Action, request.Name = id.String(), supervisor.WorkerResume, ""
		request.SessionID, request.PreviousRequestID = launch.Owner.SessionID, launch.Request.ID
		request.Fork = ownerlaunch.ForkSeed{}
		request.ForkRole = ownerlaunch.ForkRoleRef{}
		request.ManagedResume = supervisor.ManagedResumeProjection{Predecessor: launch.Predecessor, Owner: launch.Owner,
			ReadySHA256: seal.ReadySHA256, Cut: p.cuts[i]}
		member := sessionlaunch.ManagedResumeMemberSpec{Request: request, FirstInput: seal.FirstInput}
		if seal.Startup.Valid() {
			member.Startup = &seal.Startup
		}
		cohort.Members = append(cohort.Members, member)
	}
	return cohort, nil
}

type snajpagentResumeTeamPins struct {
	record     SnajpagentArchiveRecord
	plan       snajpagentResumeTeamPlan
	check      func(context.Context) error
	executable string
	pins       map[string]*ownerlaunch.StoppedJournalPin
	enrollment *SnajpagentEnrollmentPin
}

func (p *snajpagentResumeTeamPins) open(ctx context.Context, issued int) error {
	p.pins = make(map[string]*ownerlaunch.StoppedJournalPin)
	for i, m := range p.record.Cohort.Members {
		if i < issued {
			continue
		}
		cut := p.record.Cohort.memberCut(i)
		pin, err := ownerlaunch.OpenStoppedJournal(ctx, cut, func(ctx context.Context, current ownerlaunch.StoppedJournalSnapshot) error {
			if current != cut {
				return sessionlaunch.ErrHeld
			}
			return p.check(ctx)
		})
		if err != nil {
			return err
		}
		p.pins[m.Worker.Worker.Member] = pin
	}
	return p.check(ctx)
}

func (p *snajpagentResumeTeamPins) close() {
	for _, pin := range p.pins {
		pin.Close()
	}
}

func (p *snajpagentResumeTeamPins) checkSpec(ctx context.Context, spec sessionlaunch.ManagedResumeSpec) error {
	c := spec.Cohort
	if p.check(ctx) != nil || c == nil || c.BindingSHA256 != p.record.Sample.Target.BindingDigest ||
		c.RosterSHA256 != inputdelivery.Digest(p.plan.roster) || !p.record.matchesProvider(spec.Spec.Worker) || len(c.Members) != len(p.record.Cohort.Members) ||
		len(c.Members) != len(p.plan.cuts) {
		return sessionlaunch.ErrHeld
	}
	for i, m := range c.Members {
		seal, roster := p.record.Cohort.Members[i], p.plan.roster.Members[i]
		w, prior := m.Request, m.Request.ManagedResume
		if !seal.matchesOrigin(m.FirstInput, m.Startup) || prior.Owner != seal.Sampled.Owner || prior.Predecessor != seal.Worker ||
			prior.ReadySHA256 != seal.ReadySHA256 || prior.Cut != p.plan.cuts[i] || w.Member != roster.Selection.Address ||
			w.AddID != roster.AddID || w.MemberIncarnation != roster.Incarnation || w.SessionID != seal.Sampled.Owner.SessionID ||
			w.PreviousRequestID != seal.Worker.Worker.RequestID || w.Action != supervisor.WorkerResume || w.Name != "" ||
			!w.Fork.IsZero() || !w.ForkRole.IsZero() || w.ConfigDigest != roster.ConfigDigest || !archivePeerLaunchMatches(roster, w) || !w.IRCControl || w.AllowPrimarySelection ||
			w.WorkingDirectory != spec.Spec.Worker.WorkingDirectory || !p.record.matchesProvider(w) {
			return sessionlaunch.ErrHeld
		}
		if expected := p.plan.launches[i].Request; expected.ID != "" {
			// These are the only intentional differences from the verified original launch.
			expected.ID, expected.Action, expected.Name = w.ID, w.Action, ""
			expected.SessionID, expected.PreviousRequestID, expected.ManagedResume = w.SessionID, w.PreviousRequestID, prior
			expected.Fork = ownerlaunch.ForkSeed{}
			expected.ForkRole = ownerlaunch.ForkRoleRef{}
			if expected != w {
				return sessionlaunch.ErrHeld
			}
		}
	}
	return p.check(ctx)
}

func (p *snajpagentResumeTeamPins) release(ctx context.Context, member sessionlaunch.ManagedResumeMemberSpec) error {
	address := member.Request.Member
	pin := p.pins[address]
	if pin == nil || p.check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := pin.Recheck(ctx); err != nil {
		return err
	}
	pin.Close()
	delete(p.pins, address)
	return p.check(ctx)
}

func (p *snajpagentResumeTeamPins) verifyReady(ctx context.Context, member sessionlaunch.ManagedResumeMemberCustody) error {
	for i, prior := range p.record.Cohort.Members {
		if prior.Worker.Worker.Member != member.Worker.Member {
			continue
		}
		if member.Ready.PreviousOwner != prior.Sampled.Owner || !prior.matchesOrigin(member.Spec.FirstInput, member.Spec.Startup) || p.check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		want := p.record.Cohort.memberCut(i)
		want.Owner = member.Ready.Owner
		pin, state, err := ownerlaunch.PinJournalWithState(ctx, want.Dotdir, p.executable, want.Owner, p.record.Sample.ControlGroup)
		if err != nil {
			return err
		}
		defer pin.Close()
		current, err := pin.Snapshot()
		if err != nil || current != want.JournalSnapshot || state.Active || state.ActiveTurnID != "" ||
			!state.ManagedNewOffV1 || state.Startup != prior.Startup || state.ManagedNewSelectV1 ||
			p.record.nativeDirect() && (p.enrollment == nil || !p.enrollment.matches(state) ||
				state.Provider != string(providerconfig.Subscription) ||
				(state.Model != p.plan.roster.Members[i].Selection.Model || state.Effort != p.plan.roster.Members[i].Selection.Effort) &&
					!teamWorkerAllows(p.plan.models, state.Model, state.Effort)) ||
			ownerlaunch.VerifyDetached(ctx, want.Dotdir, p.executable, want.Owner) != nil {
			return sessionlaunch.ErrHeld
		}
		stopped, err := ownerlaunch.SnapshotStoppedJournal(ctx, want.JournalSnapshot, p.record.Sample.ControlGroup)
		if err != nil || stopped != want || pin.Recheck(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return p.check(ctx)
	}
	return sessionlaunch.ErrHeld
}

func archivePeerLaunchMatches(member teamruntime.SnajpagentRosterMember, worker supervisor.WorkerRequest) bool {
	if member.HostContextSHA256 != "" {
		return worker.IRCStartupPeer && worker.ManagedNewV1 == "" && worker.HostToolSHA256 == "" &&
			worker.HostContextSHA256 == member.HostContextSHA256
	}
	return !worker.IRCStartupPeer && worker.ManagedNewV1 != "" && worker.HostContextSHA256 == "" &&
		worker.HostToolSHA256 == member.ToolPolicyDigest
}
