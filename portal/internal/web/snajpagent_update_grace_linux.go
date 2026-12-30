//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

const snajpagentRestartGrace = 300 * time.Second

var errSnajpagentUpdateReplay = errors.New("The new Snajpagent build could not restore a team member’s saved history or settings. The current workers are still running.")

// On a drained Full team the native snapshot operation also requires
// every public projection. Defer that refusal alone to the target's
// private replay. Historical peer sends have a separate, two-sided proof.
func snajpagentRestartSnapshotResult(err error, teamReplay bool) error {
	if teamReplay && err == sessionview.ErrSnapshotUnavailable {
		return nil
	}
	return err
}

var errSnajpagentRestartLateWork = errors.New("restart quiescence changed before Stop")

func snajpagentRestartWaitUntil(started string, now time.Time) (time.Time, error) {
	first, err := time.Parse(time.RFC3339Nano, started)
	if err != nil || first.After(now) {
		return time.Time{}, sessionlaunch.ErrHeld
	}
	// Add the retained remainder to the live clock. A later wall-clock
	// step cannot extend this attempt's existing monotonic budget.
	return now.Add(first.Add(snajpagentRestartGrace).Sub(now)), nil
}

// Compare the elapsed deadline even before the context timer signals.
func snajpagentRestartAdmissionError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func (s *Server) withSnajpagentUpdateRead(ctx context.Context, slug string,
	run func(*snajpagentColdAdmission, *hostcontroller.Controller, string) error,
) error {
	scope, installed := s.updateScope(slug), s.config.SnajpagentNew
	if !scope.valid() || ctx.Done() == nil || installed == nil || installed.CheckUpdate == nil || installed.CheckHistoryPair == nil ||
		installed.UpdateWriter == nil || !snajpagentUpdatePackageRoot(installed.UpdateWriter.PackageRoot) ||
		s.snajpagentRecoveryBoot() == "" {
		return sessionlaunch.ErrHeld
	}
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		return err
	}
	defer unlock()
	runtime, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, slug)
	if err != nil {
		return err
	}
	defer runtime.Close()
	check := func(ctx context.Context) error {
		if transition == nil || s.requireSnajpagentRetainedAuthority(ctx, transition) != nil ||
			s.requireSnajpagentProviderAdmission(slug) != nil || installed.CheckHistoryPair(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	a, err := openSnajpagentTransferAdmission(ctx, scope, "", check)
	if err != nil {
		return err
	}
	if a.roster != nil {
		unlock, err := a.teams.TryLockOperationShared(ctx, slug)
		if err != nil {
			return err
		}
		defer unlock()
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return err
	}
	host, err = host.WithUpdateHelper(installed.UpdateHostHelper)
	if err != nil {
		return err
	}
	if err := host.CheckUpdateHelper(ctx); err != nil {
		return err
	}
	return run(a, host, installed.UpdateWriter.PackageRoot)
}

func proveSnajpagentRestartLive(ctx context.Context, a *snajpagentColdAdmission, lead sessionlaunch.LeadCustody, host *hostcontroller.Controller) error {
	if a.roster != nil {
		room := a.roster.RoomIRC
		if room == nil || len(room.Owners) != len(a.roster.Members)+1 ||
			room.SupervisorSHA256 != inputdelivery.Digest(lead.Supervisor.WorkerHost()) ||
			!archiveRoomOwner(room.Owners[0], lead.Worker, lead.Owner) {
			return sessionlaunch.ErrHeld
		}
		if room.State != "enabled" {
			if err := checkSnajpagentRestartRoom(a.teams, *a.roster); err != nil {
				return err
			}
		}
	}
	_, err := inspectSnajpagentArchiveBoundary(ctx, host, lead, a.check)
	return err
}

type snajpagentRestartSeat struct {
	ownerlaunch.Owner
	dotdir  string
	startup sessionview.StartupAnchor
}

type snajpagentRestartStateCheck func(context.Context, int, *sessionview.Client, sessionview.State, *stop.RoomCloseRoute) error

func (s *Server) openSnajpagentRestartStateCheck(ctx context.Context, a *snajpagentColdAdmission,
	lead sessionlaunch.LeadCustody, seats []snajpagentRestartSeat,
) (snajpagentRestartStateCheck, func(), error) {
	pin, err := s.openInstalledSnajpagentNewEnrollment(ctx, a.receipt)
	if err != nil {
		return nil, nil, err
	}
	close := func() {}
	if pin != nil {
		close = func() { _ = pin.Close() }
		if err := pin.sampleValid(ctx); err != nil {
			close()
			return nil, nil, err
		}
	} else if s.installedSnajpagentNeedsEnrollment(a.receipt) {
		return nil, nil, sessionlaunch.ErrHeld
	}
	check := func(ctx context.Context, i int, client *sessionview.Client, state sessionview.State, admitted *stop.RoomCloseRoute) error {
		if pin != nil && (!pin.matches(state) || pin.check(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		if a.roster != nil {
			if err := proveSnajpagentRestartRoom(ctx, client, state, a.roster.RoomIRC.Endpoint, a.roster.RoomIRC.State == "closing", admitted); err != nil {
				return err
			}
		}
		if i == 0 {
			return s.checkSnajpagentLeadGoalPolicy(ctx, a.receipt, lead, false, state)
		}
		if state.Startup != seats[i].startup || !state.ManagedNewOffV1 || state.ManagedNewSelectV1 {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	return check, close, nil
}

// Before Stop, read the original owners’ Room state. The pending Update reserves
// supervisor Room Status for the linked successor.
func proveSnajpagentRestartRoom(ctx context.Context, client *sessionview.Client, state sessionview.State, endpoint string, closing bool, admitted *stop.RoomCloseRoute) error {
	resume := state.UpdateResume
	var routes []sessionview.IRCObservation
	var err error
	switch resume.Status {
	case sessionview.UpdateResumeReleased:
		routes, err = client.ResumedRoomRoutes(ctx, endpoint, resume.Cut.Sequence)
	case "":
		routes, err = client.IRCRoutes(ctx, endpoint)
	}
	if err != nil {
		return err
	}
	if closing {
		return proveDisconnectedRestartRoom(routes, endpoint, admitted)
	}
	if !supervisor.JoinedIRCRoom(routes, admitted != nil || resume.Status == sessionview.UpdateResumeReleased) {
		return sessionlaunch.ErrHeld
	}
	if admitted != nil {
		for _, route := range routes {
			if route.Connected && route.Joined && route.Route.Room == "#team" && route.Route.Identity == "agent" {
				*admitted = stop.RoomCloseRoute{Endpoint: endpoint, Connection: route.Route.Connection, Generation: route.Route.Generation}
				if !admitted.Valid() {
					return sessionlaunch.ErrHeld
				}
				break
			}
		}
	}
	return nil
}

// A fenced ordinary Room has already recorded the disconnect. Require
// the same complete agent/operator pair on every seat, with neither side
// still connected. The normal drain and journal checks remain in force.
func proveDisconnectedRestartRoom(routes []sessionview.IRCObservation, endpoint string, admitted *stop.RoomCloseRoute) error {
	var pair stop.RoomCloseRoute
	var agent, operator bool
	for _, r := range routes {
		if r.Route.Room != "#team" {
			continue
		}
		route := stop.RoomCloseRoute{Endpoint: endpoint, Connection: r.Route.Connection, Generation: r.Route.Generation}
		if r.Connected || r.Joined || r.Endpoint != endpoint || !route.Valid() || (agent || operator) && pair != route {
			return sessionlaunch.ErrHeld
		}
		pair = route
		switch {
		case r.Route.Identity == "agent" && !agent:
			agent = true
		case r.Route.Identity == "operator" && !operator:
			operator = true
		default:
			return sessionlaunch.ErrHeld
		}
	}
	if !agent || !operator {
		return sessionlaunch.ErrHeld
	}
	if admitted != nil {
		*admitted = pair
	}
	return nil
}

func sameRunningSnajpagentRestart(current, expected lifecycleOperation) bool {
	return current.State == "running" && sameLifecycleRequest(current, expected) &&
		current.Phase == expected.Phase && current.Options.JournalExpected == expected.Options.JournalExpected &&
		current.Options.JournalEvidence == expected.Options.JournalEvidence
}

func (s *Server) waitSnajpagentRestartGrace(ctx context.Context, op lifecycleOperation, deadline time.Time,
	cohort *snajpagentRestartCohort, interruption *snajpagentRestartInterruption,
) error {
	scope := s.updateScope(op.Slug)
	if len(cohort.seats) == 0 {
		// The guarded census and all-seat reservation share the original
		// admission budget, including any earlier writers holding the runtime.
		if err := s.captureSnajpagentRestartCohort(ctx, op, cohort); err != nil {
			return err
		}
	}
	quiet := func(ctx context.Context) (bool, error) {
		current, found, err := readSnajpagentUpdateReceipt(scope)
		if err != nil || !found || !sameRunningSnajpagentRestart(current, op) {
			return false, errors.Join(err, sessionlaunch.ErrHeld)
		}
		runtime, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, op.Slug)
		if err != nil {
			return false, nil
		}
		defer runtime.Close()
		_, _, err = s.observeSnajpagentRestartSeats(ctx, cohort.lead, cohort.seats, true, nil, cohort.relay)
		if snajpagentRestartRefused(err) || snajpagentRestartIntakeVeto(err) {
			return false, err
		}
		return err == nil, nil
	}
	if err := interruption.wait(ctx, deadline, time.Now, waitSnajpagentRestartTick, quiet, func(ctx context.Context) (bool, error) {
		return s.interruptSnajpagentRestart(ctx, op, cohort, interruption.goal)
	}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// Early quiescence must survive exclusive re-entry. A changed sample leaves
// the same receipt and deadline in force. The same deadline also bounds final proof.
func recheckSnajpagentRestartGrace(ctx context.Context, deadline time.Time, now func() time.Time,
	observe, check func(context.Context) error, failure error,
) error {
	if failure != nil && !snajpagentRestartPreflightRace(failure) {
		return failure
	}
	remaining := deadline.Sub(now())
	if remaining <= 0 {
		return errors.Join(failure, context.DeadlineExceeded)
	}
	probe, cancel := context.WithTimeout(ctx, min(2*time.Second, remaining))
	defer cancel()
	if err := check(probe); err != nil {
		return errors.Join(failure, err)
	}
	observed := observe(probe)
	if err := check(probe); err != nil {
		return errors.Join(failure, err)
	}
	if !now().Before(deadline) {
		return errors.Join(failure, observed, context.DeadlineExceeded)
	}
	if probe.Err() == nil && (snajpagentRestartWorkChanged(observed) ||
		observed == nil && errors.Is(failure, sessionview.ErrQueueChanged)) {
		return errSnajpagentRestartLateWork
	}
	return errors.Join(failure, observed, probe.Err())
}

func readSnajpagentRestartSeats(ctx context.Context, a *snajpagentColdAdmission, lead sessionlaunch.LeadCustody,
	version int,
) (_ []snajpagentRestartSeat, result error) {
	if !snajpagentRestartShape(a.receipt, lead, a.roster != nil) {
		return nil, errSnajpagentRestartUnsupportedSeat
	}
	root := filepath.Join(lead.Spec.InstanceDirectory, "members")
	seats := []snajpagentRestartSeat{{Owner: lead.Owner, dotdir: filepath.Join(root, "lead", "dotdir")}}
	if a.roster == nil {
		return seats, nil
	}
	if a.roster.RoomIRC == nil || len(a.roster.RoomIRC.Owners) != len(a.roster.Members)+1 {
		return nil, sessionlaunch.ErrHeld
	}
	store, err := openSnajpagentArchiveDelivery(ctx, a.scope, version, a.check)
	if err != nil {
		return nil, err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	for i, member := range a.roster.Members {
		ready, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, a.roster.Scope(), member, lead)
		if err != nil || ready.Startup == nil || !archiveRoomOwner(a.roster.RoomIRC.Owners[i+1], ready.WorkerRef, ready.Worker.Owner) {
			return nil, errors.Join(err, sessionlaunch.ErrHeld)
		}
		seats = append(seats, snajpagentRestartSeat{Owner: ready.Worker.Owner, dotdir: ready.Caller.Identity.Directory, startup: *ready.Startup})
	}
	return seats, a.check(ctx)
}

func (s *Server) observeSnajpagentRestartSeats(ctx context.Context, lead sessionlaunch.LeadCustody,
	seats []snajpagentRestartSeat, readiness bool, checkState snajpagentRestartStateCheck, relay snajpagentRestartRelay,
) (bool, bool, error) {
	type observation struct {
		canInterrupt, goalPause bool
		err                     error
	}
	executable := filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	teamReplay := len(s.config.SnajpagentNew.UpdateSources) != 0 && lead.Spec.Worker.FixedPrimarySelection && lead.Spec.Worker.HostContextSHA256 != ""
	results := make(chan observation, len(seats))
	for i, seat := range seats {
		go func() {
			client, peer, err := ownerlaunch.ConnectView(ctx, seat.dotdir, executable, seat.Owner, lead.Supervisor.ControlGroup)
			if err != nil {
				results <- observation{err: err}
				return
			}
			defer client.Close()
			capable := client.Supports(sessionview.UpdateDrainCapability) && client.Supports(sessionview.UpdateInterruptCapability)
			var sampled sessionview.State
			err = observeSnajpagentRestartView(ctx, client, peer, readiness, teamReplay, relay[seat.Owner], func(state sessionview.State) error {
				if checkState == nil {
					sampled = state
					return nil
				}
				return checkState(ctx, i, client, state, nil)
			})
			if readiness && checkState == nil && sampled.Sequence != 0 && err == sessionview.ErrSnapshotBusy {
				err = relay[seat.Owner].sample(ctx, err, sampled)
			}
			results <- observation{canInterrupt: capable, goalPause: i == 0 && client.Supports(sessionview.UpdateGoalPauseCapability), err: err}
		}()
	}
	canInterrupt := len(seats) != 0
	var goalPause bool
	var busy, unavailable, refused error
	for range seats {
		result := <-results
		canInterrupt = canInterrupt && result.canInterrupt
		goalPause = goalPause || result.goalPause
		switch err := result.err; {
		case snajpagentRestartRefused(err), snajpagentRestartIntakeVeto(err):
			refused = err
		case snajpagentRestartWorkChanged(err):
			busy = err
		case err != nil:
			unavailable = err
		}
	}
	if refused != nil {
		return false, false, refused
	}
	if unavailable != nil {
		return false, false, unavailable
	}
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	return canInterrupt, canInterrupt && goalPause, busy
}

func observeSnajpagentRestartView(ctx context.Context, client *sessionview.Client, checkPeer func(context.Context) error, readiness, teamReplay bool, relay *snajpagentRelayPeer, checkState func(sessionview.State) error) error {
	var observed error
	if !client.Supports(sessionview.SnapshotReadyCapability) || !client.Supports(sessionview.UpdateDrainCapability) {
		observed = errSnajpagentRestartUnsupportedSeat
	} else {
		state, err := client.NextState(ctx)
		observed = err
		if observed == nil && checkState != nil {
			observed = checkState(state)
		}
		if observed == nil {
			observed = verifySnajpagentRestartQueue(ctx, client, sessionview.DirectWatermark(snajpagentStopBound(state)))
		}
		if observed == nil && readiness {
			snapshot := snajpagentRestartSnapshotResult(proveSnajpagentRestartQuiescence(ctx, client, state), teamReplay)
			observed = relay.observe(snapshot, state)
		}
	}
	if err := checkPeer(ctx); err != nil {
		return err
	}
	return observed
}

func snajpagentRestartWorkChanged(err error) bool {
	return errors.Is(err, sessionview.ErrSnapshotBusy) || errors.Is(err, sessionview.ErrSnapshotConflict) ||
		errors.Is(err, sessionview.ErrQueueChanged)
}

func snajpagentRestartRefused(err error) bool {
	return errors.Is(err, errSnajpagentRestartUnsupportedSeat) || errors.Is(err, sessionview.ErrSnapshotUnavailable) ||
		errors.Is(err, sessionview.ErrSnapshotInvalid) || errors.Is(err, sessionview.ErrIdentity) || errors.Is(err, sessionview.ErrProtocol)
}

func proveSnajpagentRestartQuiescence(ctx context.Context, client *sessionview.Client, state sessionview.State) error {
	if !client.Supports(sessionview.SnapshotReadyCapability) {
		return errSnajpagentRestartUnsupportedSeat
	}
	if state.Active && state.ActiveTurnID != "" {
		return sessionview.ErrSnapshotBusy
	}
	if state.Active || state.ActiveTurnID != "" || state.ActiveGoals.ActiveGoalCount != 0 {
		return sessionlaunch.ErrHeld
	}
	// D/H STATE only identifies an open turn. SnapshotReady success is
	// positive quiescence, including execution outside a turn.
	cut := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	if state.GoalPolicy.Present() && state.ActiveGoals.GoalSetRevision != 0 && client.Supports(sessionview.GoalPolicyCapability) {
		err := client.GoalSnapshotReady(ctx, cut, state.ActiveGoals.GoalSetRevision)
		if err != nil && !errors.Is(err, sessionview.ErrSnapshotConflict) {
			return err
		}
		if err == nil {
			return nil
		}
	}
	return client.SnapshotReady(ctx, cut)
}

func waitSnajpagentRestart(ctx context.Context, deadline time.Time, now func() time.Time,
	wait func(context.Context, time.Duration) error, sample func(context.Context) (bool, error),
) error {
	for ctx.Err() == nil && now().Before(deadline) {
		probe, cancel := context.WithTimeout(ctx, min(10*time.Second, deadline.Sub(now())))
		quiet, err := sample(probe)
		cancel()
		if err != nil {
			return err
		}
		if quiet {
			return ctx.Err()
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			break
		}
		if err := wait(ctx, min(5*time.Second, remaining)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func waitSnajpagentRestartTick(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
