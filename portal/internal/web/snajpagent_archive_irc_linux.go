//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

// admitSnajpagentLifecycleIRCRelease grants only reduction of the original
// pair. The lifecycle command owns runtime EX and supplies the durable fence.
// This callback releases its Team lock before the supervisor awaits RELEASED.
func admitSnajpagentLifecycleIRCRelease(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, cohort supervisor.IRCCohort, progress *session.LifecycleProgress, raw json.RawMessage,
	issue func(string) error,
) (result error) {
	scope := config.Scope
	scope.Slug = host.Descriptor.Slug
	if !scope.valid() || config.Check == nil || issue == nil || wire.Operation != "irc-release" || wire.Host != host.WorkerHost() ||
		host.Descriptor.Workspace != scope.Workspace || host.Descriptor.AppStorePath != config.PackageRoot ||
		progress == nil || !progress.ManagedDrain || len(raw) == 0 || rejectDuplicateCreationJSONKeys(raw) != nil ||
		!(progress.Operation == "archive" && progress.Phase == "prepared" || progress.Operation == "delete" && progress.Phase == "thread_retiring") {
		return sessionlaunch.ErrHeld
	}
	var record SnajpagentArchiveRecord
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&record) != nil || decoder.Decode(&struct{}{}) != io.EOF || !record.Valid(progress.JournalID, scope.Workspace, scope.Slug) ||
		record.Phase != "quiescing" || record.Cohort == nil || record.Cohort.IRC == nil || record.Cohort.Final != nil ||
		record.Sample.Worker.Host != host || record.Sample.Worker.Worker != cohort.LeadRef || record.Sample.Owner != cohort.Lead.Owner ||
		cohort.Lead.State != supervisor.WorkerReady || cohort.Member.State != supervisor.WorkerReady {
		return sessionlaunch.ErrHeld
	}
	grant := *record.Cohort.IRC
	if grant.Member != wire.Member || grant.Generation != wire.Generation {
		return sessionlaunch.ErrHeld
	}
	var witness *SnajpagentArchiveMemberSeal
	for _, member := range record.Cohort.Members {
		if member.Worker.Worker.Member == grant.Member {
			witness = &member
			break
		}
	}
	if witness == nil || witness.Worker.Worker != cohort.MemberRef || witness.Sampled.Owner != cohort.Member.Owner {
		return sessionlaunch.ErrHeld
	}
	transition, err := os.OpenFile(filepath.Join(scope.UserStateRoot, "transition.lock"), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		return err
	}
	runtimePath := filepath.Join(config.AuthorityDir, scope.Slug+".lock")
	runtime, err := os.OpenFile(runtimePath, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer runtime.Close()
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || !sameSnajpagentHistoryLock(runtime, runtimePath) ||
			!errors.Is(unix.Flock(int(runtime.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) || config.Check(ctx, transition, false) != nil {
			return sessionlaunch.ErrHeld
		}
		current, currentRaw, err := session.ReadManagedDrainProgress(scope.Workspace, scope.Slug)
		if err != nil || current == nil || current.JournalID != progress.JournalID || current.Evidence != progress.Evidence ||
			current.Operation != progress.Operation || current.Phase != progress.Phase || !bytes.Equal(raw, currentRaw) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	unlock, err := teams.LockOperationShared(ctx, scope.Slug)
	if err != nil {
		return err
	}
	defer unlock()
	roster, err := teams.LoadSnajpagent(scope.Slug)
	closing := grant
	closing.State = "closing"
	if err != nil || roster.IRC == nil || *roster.IRC != closing {
		return sessionlaunch.ErrHeld
	}
	sampled := roster
	sampled.IRC = &grant
	if inputdelivery.Digest(sampled) != record.Cohort.RosterSHA256 || len(roster.Members) != len(record.Cohort.Members) {
		return sessionlaunch.ErrHeld
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil || binding.Revision != record.Sample.Target.BindingRevision || inputdelivery.Digest(binding) != record.Sample.Target.BindingDigest {
		return sessionlaunch.ErrHeld
	}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: epoch, ExpectedReceiptID: record.Sample.ReceiptID,
			ExpectedReceiptSHA256: record.Sample.ReceiptSHA256}, err
	}
	lead, err := OpenSnajpagentTeamLead(ctx, scope, binding, admit, func(_ context.Context, original, current session.BackendBinding) error {
		return roster.VerifyBinding(original, current)
	})
	leadReady := supervisor.WorkerReceipt{RequestID: lead.Worker.RequestID, State: supervisor.WorkerReady,
		Owner: lead.Owner, PreviousOwner: lead.Spec.Worker.ManagedResume.Owner}
	if err != nil || lead.Supervisor != host || lead.Worker != cohort.LeadRef || leadReady != cohort.Lead ||
		inputdelivery.Digest(lead) != record.Sample.ReadySHA256 || !lead.Spec.Worker.IRCControl {
		return sessionlaunch.ErrHeld
	}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	for i, m := range roster.Members {
		ready, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, roster.Scope(), m, lead)
		member := record.Cohort.Members[i]
		if err != nil || ready.WorkerRef != member.Worker.Worker || ready.Worker.Owner != member.Sampled.Owner ||
			ready.FirstInput != member.FirstInput || inputdelivery.Digest(ready) != member.ReadySHA256 ||
			m.Selection.Address == grant.Member && ready.Worker != cohort.Member {
			return sessionlaunch.ErrHeld
		}
	}
	current, err := teams.LoadSnajpagent(scope.Slug)
	if err != nil || !reflect.DeepEqual(current, roster) || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return issue(closing.Endpoint)
}

// revokeSnajpagentArchiveIRC accepts only the sampled grant and its two
// ordered reductions. A durable revoked record proves a previously observed
// joint RELEASED, even if the command lost its reply after that CAS.
func revokeSnajpagentArchiveIRC(ctx context.Context, options SnajpagentArchivePreflightOptions, record SnajpagentArchiveRecord) (teamruntime.SnajpagentRoster, error) {
	var zero teamruntime.SnajpagentRoster
	config, installed := options.Config, options.Config.SnajpagentNew
	c := record.Cohort
	if record.Phase != "quiescing" || c == nil || c.Final != nil || c.RoomIRC == nil && c.ReleaseGeneration() == "" ||
		installed == nil || installed.CheckTeam == nil || options.Check == nil || checkSnajpagentArchiveOperation(options) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	check := func(ctx context.Context) error {
		if options.Check(ctx) != nil || installed.CheckTeam(ctx) != nil || matchingArchiveCohortOperation(options, record) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	teams, err := teamruntime.NewStore(config.UserStateRoot, config.Workspace)
	if err != nil || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	load := func() (teamruntime.SnajpagentRoster, error) {
		roster, err := teams.LoadSnajpagentRoomRecovery(options.Slug)
		if err != nil || check(ctx) != nil || !c.matchesRosterTransition(roster) ||
			c.RoomIRC != nil && c.RoomIRC.State == "revoked" && roster.RoomIRC.State != "revoked" {
			return zero, sessionlaunch.ErrHeld
		}
		return roster, nil
	}
	lock, err := teams.LockOperation(ctx, options.Slug)
	if err != nil {
		return zero, err
	}
	roster, err := load()
	if err != nil {
		lock()
		return zero, err
	}
	state, member, version := "", "", 1
	operation := supervisor.IRCRoomRelease
	write := func(roster teamruntime.SnajpagentRoster, state string) (teamruntime.SnajpagentRoster, error) {
		if roster.RoomIRC != nil {
			next := *roster.RoomIRC
			next.State = state
			if next.Recovery != nil {
				return teams.WriteSnajpagentIRCRoomRecovery(ctx, roster, next, check)
			}
			return teams.WriteSnajpagentIRCRoom(ctx, roster, next, check)
		}
		next := *roster.IRC
		next.State = state
		return teams.WriteSnajpagentIRCGrant(ctx, roster, next, check)
	}
	if roster.RoomIRC != nil {
		state, version = roster.RoomIRC.State, 2
	} else {
		state, member, operation = roster.IRC.State, roster.IRC.Member, "irc-release"
	}
	if state == "revoked" {
		defer lock()
		if roster.RoomIRC == nil {
			return roster, nil
		}
		// Durable retirement already proves the exact owner's scoped Release.
		// The lifecycle guard and the frozen grant still bind this withdrawal.
		return withdrawSnajpagentLifecycleRoom(ctx, teams, roster, check)
	}
	if state == "enabled" {
		roster, err = write(roster, "closing")
	}
	lock()
	if err != nil {
		return roster, err
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	wanted := record.Sample.Worker.Host
	observed, err := host.InspectCurrent(ctx, record.Sample.Target.Invocation)
	if err != nil || observed.Outcome != hostcontroller.Running || observed.InvocationRef != record.Sample.Target.Invocation ||
		observed.MainPID != wanted.PID || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	ready, err := host.ObserveReady(ctx, wanted.Descriptor, observed, record.Sample.Socket, uint32(os.Geteuid()))
	if err != nil || ready != wanted || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	wire := supervisor.IRCWireRequest{Version: version, Operation: operation, Host: ready.WorkerHost(), Member: member, Generation: c.ReleaseGeneration()}
	reply, err := releaseArchiveIRC(ctx, wire, func() (supervisor.IRCWireReply, error) {
		if err := check(ctx); err != nil {
			return supervisor.IRCWireReply{}, err
		}
		return host.ExchangeIRC(ctx, observed, ready, uint32(os.Geteuid()), wire)
	})
	if err != nil || reply.Request != wire || reply.Outcome != "released" || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	lock, err = teams.LockOperation(ctx, options.Slug)
	if err != nil {
		return zero, err
	}
	defer lock()
	current, err := load()
	if err != nil || inputdelivery.Digest(current) != inputdelivery.Digest(roster) {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	if roster.RoomIRC != nil && roster.RoomIRC.Recovery != nil {
		want := *roster.RoomIRC.Recovery
		want.Desired = teamruntime.SnajpagentRoomWithdrawn
		if current.RoomIRC.Recovery == nil || *current.RoomIRC.Recovery != want {
			return zero, sessionlaunch.ErrHeld
		}
	}
	return write(current, "revoked")
}

// The caller holds Team EX and has matched the frozen lifecycle grant.
// A legacy Room has no retained desire to withdraw.
func withdrawSnajpagentLifecycleRoom(ctx context.Context, store *teamruntime.Store, roster teamruntime.SnajpagentRoster,
	check func(context.Context) error,
) (teamruntime.SnajpagentRoster, error) {
	if err := check(ctx); err != nil {
		return teamruntime.SnajpagentRoster{}, err
	}
	room := roster.RoomIRC
	if room == nil || room.State != "closing" && room.State != "revoked" {
		return teamruntime.SnajpagentRoster{}, sessionlaunch.ErrHeld
	}
	if room.Recovery == nil || room.Recovery.Desired == teamruntime.SnajpagentRoomWithdrawn {
		return roster, nil
	}
	next, recovery := *room, *room.Recovery
	recovery.Desired = teamruntime.SnajpagentRoomWithdrawn
	next.Recovery = &recovery
	return store.WriteSnajpagentIRCRoomRecovery(ctx, roster, next, check)
}

func matchingArchiveCohortOperation(options SnajpagentArchivePreflightOptions, record SnajpagentArchiveRecord) error {
	progress, current, err := readSnajpagentManagedDrain(options.Config.Workspace, options.Slug)
	if err != nil || progress.JournalID != options.OperationID || progress.Operation != options.Operation ||
		record.Phase != "drained" && !(progress.Operation == "archive" && progress.Phase == "prepared" ||
			progress.Operation == "delete" && progress.Phase == "thread_retiring") ||
		!reflect.DeepEqual(current, record) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func readSnajpagentManagedDrain(workspace, slug string) (*session.LifecycleProgress, SnajpagentArchiveRecord, error) {
	var record SnajpagentArchiveRecord
	progress, raw, err := session.ReadManagedDrainProgress(workspace, slug)
	if err != nil || progress == nil || !progress.ManagedDrain || rejectDuplicateCreationJSONKeys(raw) != nil {
		return nil, record, sessionlaunch.ErrHeld
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&record) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
		!record.Valid(progress.JournalID, workspace, slug) {
		return nil, SnajpagentArchiveRecord{}, sessionlaunch.ErrHeld
	}
	return progress, record, nil
}

// A lifecycle fence can contend with the first Release. Older supervisors
// also bound each request to 15 seconds and retain per-writer progress.
// Repeat only the same acknowledged, held Room request. Each exchange
// rechecks the exact owner and generation under the original archive budget.
func releaseArchiveIRC(ctx context.Context, wire supervisor.IRCWireRequest, exchange func() (supervisor.IRCWireReply, error)) (supervisor.IRCWireReply, error) {
	for delay := 250 * time.Millisecond; ; delay = min(2*time.Second, delay*2) {
		if err := ctx.Err(); err != nil {
			return supervisor.IRCWireReply{}, err
		}
		reply, err := exchange()
		if err != nil || wire.Operation != supervisor.IRCRoomRelease || reply.Request != wire || reply.Outcome != "held" {
			return reply, err
		}
		select {
		case <-ctx.Done():
			return supervisor.IRCWireReply{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}
