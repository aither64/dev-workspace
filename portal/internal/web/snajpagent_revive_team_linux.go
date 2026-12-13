//go:build linux

package web

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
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
	roster   teamruntime.SnajpagentRoster
	launches []supervisor.WorkerLaunchProjection
	cuts     []string
}

// readSnajpagentResumeTeam reauthorizes each frozen installed role and launch
// before any restoration. It only reads the original named Ready records.
func (s *Server) readSnajpagentResumeTeam(ctx context.Context, scope SnajpagentReceiptScope, record SnajpagentArchiveRecord, issued int) (snajpagentResumeTeamPlan, error) {
	var zero snajpagentResumeTeamPlan
	installed := s.config.SnajpagentNew
	c := record.Cohort
	if installed == nil || installed.CheckTeam == nil || installed.CheckHistoryPair == nil ||
		installed.CheckTeam(ctx) != nil || installed.CheckHistoryPair(ctx) != nil ||
		c == nil || record.Phase != "drained" || issued < 0 || issued > len(c.Members) {
		return zero, sessionlaunch.ErrHeld
	}
	teams, err := agentteams.LoadInstalled(s.config.PackageRoot)
	if err != nil || !teams.Managed || !teams.Catalog.FullExecutionAccess() {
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
	plan := snajpagentResumeTeamPlan{roster: roster}
	for i, m := range roster.Members {
		seal := c.Members[i]
		var launch supervisor.WorkerLaunchProjection
		if i >= issued {
			launch, err = supervisor.ReadWorkerLaunch(filepath.Dir(record.Sample.Socket), seal.Worker.Host,
				seal.Worker.Worker, seal.Sampled.Owner, seal.Sampled.Executable, installed.AuthDirectory)
			if err != nil || launch.Predecessor != seal.Worker || launch.Owner != seal.Sampled.Owner ||
				m.Ready == nil || m.Ready.SessionID != launch.Owner.SessionID ||
				m.Ready.InputID != seal.FirstInput.RequestID || !matchesSnajpagentMemberPredecessor(record, i, m, launch) ||
				s.checkSnajpagentResumeMemberLaunch(ctx, scope, teams.Catalog, m, launch) != nil {
				return zero, errors.Join(err, sessionlaunch.ErrHeld)
			}
		}

		if seal.Receipt == nil || seal.Receipt.Status != sessionview.Prepared || !seal.Receipt.ScopedFor(seal.Request) ||
			!seal.Receipt.Proof.DirectCovered || seal.Receipt.Proof.AuthRevision != "" ||
			seal.Receipt.Proof.InitialSequence != seal.FirstInput.Sequence || seal.Receipt.Proof.InitialRequestID != seal.FirstInput.RequestID {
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
	member teamruntime.SnajpagentRosterMember, launch supervisor.WorkerLaunchProjection,
) error {
	installed := s.config.SnajpagentNew
	selected, worker := member.Selection, launch.Request
	current, err := teamruntime.ResolveRole(catalog, "", selected.Role, true)
	if err != nil || member.ExecutionAccess != "full_access" || member.CatalogDigest != catalog.CatalogDigest ||
		member.PackageRoot != s.config.PackageRoot || selected.Model != current.Model ||
		(selected.Effort != current.Effort && !slices.Contains(current.AllowedEfforts, selected.Effort)) ||
		selected.Behavior != current.Behavior || selected.Purpose != current.Purpose || selected.Access != current.Access ||
		selected.Instructions != current.Instructions || worker.AllowPrimarySelection ||
		worker.Member != selected.Address || worker.AddID != member.AddID || worker.MemberIncarnation != member.Incarnation ||
		worker.ManagedNewV1 == "" || !worker.IRCControl ||
		worker.WorkingDirectory != filepath.Join(scope.Workspace, "work", scope.Slug) || worker.ConfigDigest != member.ConfigDigest ||
		launch.Native.ConfigDigest != member.ConfigDigest || launch.Native.AuthDirectory != installed.AuthDirectory {
		return sessionlaunch.ErrHeld
	}
	_, tool, err := supervisor.MemberReportTool(selected.Instructions)
	if err != nil || tool != worker.HostToolSHA256 || tool != member.ToolPolicyDigest {
		return sessionlaunch.ErrHeld
	}
	config, err := s.installedSnajpagentSelection(snajpagentNewRequest{HostProvider: installed.GatewayProvider,
		Profile: providerconfig.Gateway, Model: selected.Model, Effort: selected.Effort})
	if err != nil || checkInstalledSnajpagentEnrollment(ctx, config, installed) != nil {
		return sessionlaunch.ErrHeld
	}
	prepared, err := providerconfig.Prepare(config)
	if err != nil || !bytes.Equal(snajpagentTeamIRCConfig(prepared.INI, member.Incarnation), launch.Config) {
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
		request.ManagedResume = supervisor.ManagedResumeProjection{Predecessor: launch.Predecessor, Owner: launch.Owner,
			ReadySHA256: seal.ReadySHA256, Cut: p.cuts[i]}
		cohort.Members = append(cohort.Members, sessionlaunch.ManagedResumeMemberSpec{Request: request, FirstInput: seal.FirstInput})
	}
	return cohort, nil
}

type snajpagentResumeTeamPins struct {
	record     SnajpagentArchiveRecord
	plan       snajpagentResumeTeamPlan
	check      func(context.Context) error
	executable string
	pins       map[string]*ownerlaunch.StoppedJournalPin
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
		c.RosterSHA256 != inputdelivery.Digest(p.plan.roster) || len(c.Members) != len(p.record.Cohort.Members) ||
		len(c.Members) != len(p.plan.cuts) {
		return sessionlaunch.ErrHeld
	}
	for i, m := range c.Members {
		seal, roster := p.record.Cohort.Members[i], p.plan.roster.Members[i]
		w, prior := m.Request, m.Request.ManagedResume
		if m.FirstInput != seal.FirstInput || prior.Owner != seal.Sampled.Owner || prior.Predecessor != seal.Worker ||
			prior.ReadySHA256 != seal.ReadySHA256 || prior.Cut != p.plan.cuts[i] || w.Member != roster.Selection.Address ||
			w.AddID != roster.AddID || w.MemberIncarnation != roster.Incarnation || w.SessionID != seal.Sampled.Owner.SessionID ||
			w.PreviousRequestID != seal.Worker.Worker.RequestID || w.Action != supervisor.WorkerResume || w.Name != "" ||
			w.ConfigDigest != roster.ConfigDigest || w.HostToolSHA256 != roster.ToolPolicyDigest || !w.IRCControl || w.AllowPrimarySelection ||
			w.WorkingDirectory != spec.Spec.Worker.WorkingDirectory {
			return sessionlaunch.ErrHeld
		}
		if expected := p.plan.launches[i].Request; expected.ID != "" {
			// These are the only intentional differences from the verified original launch.
			expected.ID, expected.Action, expected.Name = w.ID, w.Action, ""
			expected.SessionID, expected.PreviousRequestID, expected.ManagedResume = w.SessionID, w.PreviousRequestID, prior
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
		if member.Ready.PreviousOwner != prior.Sampled.Owner || member.Spec.FirstInput != prior.FirstInput || p.check(ctx) != nil {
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
			!state.ManagedNewOffV1 || state.ManagedNewSelectV1 ||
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
