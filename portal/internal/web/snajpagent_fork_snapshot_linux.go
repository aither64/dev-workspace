//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func (s *Server) captureSnajpagentForkSnapshots(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	op *SnajpagentTeamScope, check func(context.Context) error,
) (_ snajpagentForkCapture, release func(), err error) {
	var zero snajpagentForkCapture
	installed := s.config.SnajpagentNew
	if installed == nil || installed.OpenHistoryReader == nil || grant == nil || grant.helpers == nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	cohort, err := s.pinSnajpagentForkCohort(ctx, lead, op, check)
	if err != nil {
		return zero, nil, wholeForkHold("source-pin", err)
	}
	defer func() {
		if err != nil {
			cohort.close()
		}
	}()
	store, err := op.Delivery(ctx)
	if err != nil {
		return zero, nil, wholeForkHold("delivery-store", err)
	}
	inputs, err := s.readSnajpagentForkInputs(ctx, lead, op, cohort, store)
	if err != nil {
		return zero, nil, wholeForkHold("delivery-inventory", err)
	}
	app := lead.custody.Spec.Descriptor.AppStorePath
	reader, recheckReader, err := qualifySnajpagentForkSourceReader(ctx, app, installed.OpenHistoryReader)
	if err != nil {
		return zero, nil, wholeForkHold("source-reader", err)
	}
	retained := installed.RetainedPairedWriter
	capture := snajpagentForkCapture{cohort: cohort, rows: make(map[string][]ownerlaunch.ForkRoleRow, len(cohort.seats))}
	checks := []func(context.Context) error{check, op.Check}
	for i := range cohort.seats {
		seat := &cohort.seats[i]
		proof := inputs[seat.ref.Member]
		admission := history.ForkTransferAdmission{Reader: reader, ProtectedAdmission: history.ProtectedAdmission{
			Conversation: seat.ref, Pin: seat.pin, PolicyRevision: "protected-fork-transfer-v3",
			InitialSequence: seat.initial.Sequence, InitialID: seat.initial.RequestID,
		}}
		if seat.startup != nil {
			admission.Startup = *seat.startup
			memberInputs := make(history.MemberDirectInputs, len(proof.inputs))
			for seq, exact := range proof.inputs {
				memberInputs[seq] = history.MemberDirectInput{Request: exact.claim.RequestID, Instance: exact.claim.InstanceID}
			}
			admission.MemberDirect = &memberInputs
		}
		var bindRetained func(context.Context, *history.ForkTransferAdmission) (func(context.Context) error, error)
		if retained != nil && retained.PackageRoot == app && lead.custody.Spec.Worker.NativeTeamFallback {
			bindRetained = func(ctx context.Context, admission *history.ForkTransferAdmission) (func(context.Context) error, error) {
				if check(ctx) != nil || op.Check(ctx) != nil {
					return nil, sessionlaunch.ErrHeld
				}
				if seat.startup != nil {
					return s.bindSnajpagentForkRetainedPeer(ctx, lead, op, seat, admission)
				}
				if i == 0 {
					return s.bindSnajpagentForkRetainedSource(ctx, grant, lead, seat, admission)
				}
				return nil, sessionlaunch.ErrHeld
			}
		}
		bound := history.Watermark{Sequence: seat.state.Sequence, End: seat.state.End, SHA256: seat.state.SHA256}
		rows, recheck, err := readSnajpagentForkSourceRows(ctx, admission, bound, proof, grant.helpers.ReadForkTransferSnapshot, bindRetained)
		if err != nil {
			return zero, nil, wholeForkHold("source-snapshot", err)
		}
		if recheck != nil {
			checks = append(checks, recheck)
		}
		capture.rows[seat.ref.Member] = rows
	}
	current := func(ctx context.Context) error {
		for _, verify := range checks {
			if err := verify(ctx); err != nil {
				return err
			}
		}
		return recheckReader(ctx)
	}
	if err := s.captureSnajpagentWholeForkLeadGoals(ctx, lead, &capture, current); err != nil {
		return zero, nil, wholeForkHold("source-goals", err)
	}
	if err := cohort.recheck(ctx, lead, op, installed.HostHelper, current); err != nil {
		return zero, nil, wholeForkHold("source-recheck", err)
	}
	capture.check = current
	return capture, cohort.close, nil
}

func qualifySnajpagentForkSourceReader(ctx context.Context, app string, open func(context.Context, string) (string, error)) (string, func(context.Context) error, error) {
	writer := filepath.Join(app, "bin", "snajpagent")
	reader, err := open(ctx, writer)
	if err != nil || reader == "" {
		return "", nil, errors.Join(err, sessionlaunch.ErrHeld)
	}
	return reader, func(ctx context.Context) error {
		current, err := open(ctx, writer)
		if err != nil || current != reader {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		return nil
	}, nil
}

func readSnajpagentForkSourceRows(ctx context.Context, admission history.ForkTransferAdmission, bound history.Watermark,
	proof snajpagentForkInputs, read func(context.Context, history.ForkTransferAdmission) (history.ForkTransferSnapshot, error),
	bindRetained func(context.Context, *history.ForkTransferAdmission) (func(context.Context) error, error),
) ([]ownerlaunch.ForkRoleRow, func(context.Context) error, error) {
	ref := admission.Conversation
	snapshot, err := read(ctx, admission)
	var recheck func(context.Context) error
	// An independently qualified compacted source can supply a private transfer
	// after a typed strict coverage refusal at the same pin.
	if bindRetained != nil && errors.Is(err, history.ErrProtectedUnsupported) {
		if admission.Startup.Valid() {
			if proof.issuedDirect || !proof.complete() {
				return nil, nil, sessionlaunch.ErrHeld
			}
			admission.InputSHA256 = planDigest("")
		} else {
			admission.InputSHA256 = snajpagentPublicInputDigest(proof.initialSequence, proof.initialSHA256, proof.inputs)
		}
		recheck, err = bindRetained(ctx, &admission)
		if err != nil {
			return nil, nil, err
		}
		snapshot, err = read(ctx, admission)
	}
	if err != nil {
		return nil, nil, err
	}
	if snapshot.Conversation != ref || snapshot.Watermark != bound || snapshot.Rows == nil {
		return nil, nil, sessionlaunch.ErrHeld
	}
	rows, err := joinSnajpagentForkSourceRows(snapshot.Rows, proof, admission.InputSHA256 != "")
	if err != nil {
		return nil, nil, err
	}
	return rows, recheck, nil
}

func joinSnajpagentForkSourceRows(rows []history.ForkTransferRow, proof snajpagentForkInputs, retainedB bool) ([]ownerlaunch.ForkRoleRow, error) {
	seed := make([]ownerlaunch.ForkRoleRow, 0, len(rows))
	for _, row := range rows {
		if input := row.Input; input != nil {
			if row.Role != "user" || !proof.consume(input.Sequence, input.Event, input.RequestID, input.TurnID, row.Text, retainedB) {
				return nil, sessionlaunch.ErrHeld
			}
		} else if row.Role != "assistant" {
			return nil, sessionlaunch.ErrHeld
		}
		seed = append(seed, ownerlaunch.ForkRoleRow{Role: row.Role, Text: row.Text})
	}
	if !proof.complete() {
		return nil, sessionlaunch.ErrHeld
	}
	return seed, nil
}

func (s *Server) bindSnajpagentForkRetainedSource(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	seat *snajpagentForkSeat, admission *history.ForkTransferAdmission,
) (func(context.Context) error, error) {
	snapshot, err := seat.pin.Snapshot()
	if err != nil {
		return nil, err
	}
	pinned := snajpagentPinnedHistory{snapshot: snapshot, idlePin: seat.pin, state: seat.state,
		authDirectory: seat.state.AuthDirectory, recheck: seat.pin.Recheck}
	witness, err := s.snajpagentPublicHistoryWitness(ctx, lead, pinned, nil)
	if err != nil {
		return nil, err
	}
	if witness.startup.AuthRevisionSHA256 != "" && s.verifySnajpagentPublicStartup(ctx, grant, lead, pinned,
		snajpagentPublicHistoryReader{executable: admission.Reader, witness: witness}) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	auth := s.snajpagentHistory.services.protected.authDirectory
	launch, err := supervisor.ReadWorkerLaunch(lead.custody.Spec.InstanceDirectory, lead.custody.Supervisor,
		lead.custody.Worker, lead.custody.Owner, snapshot.Executable, auth)
	if err != nil || launch.Request != lead.custody.Spec.Worker || launch.Request.ConfigDigest != lead.receipt.Snajpagent.ConfigDigest {
		return nil, sessionlaunch.ErrHeld
	}
	gateway, ok := providerconfig.ManagedGatewayKeyPath(launch.Config)
	if !ok {
		return nil, sessionlaunch.ErrHeld
	}
	files, err := sampleSnajpagentPublicHistoryFiles(launch.Native.ConfigPath, gateway, auth, pinned.authDirectory)
	if err != nil {
		return nil, err
	}
	admission.Config, admission.ConfigSHA256, admission.AuthDir = launch.Native.ConfigPath, launch.Native.ConfigDigest, auth
	admission.AuthRevisionSHA256 = witness.AuthRevisionSHA256
	admission.AuthDirectory = ownerlaunch.JournalFileID{Device: pinned.authDirectory.Device, Inode: pinned.authDirectory.Inode}
	return func(ctx context.Context) error {
		current, err := s.snajpagentPublicHistoryWitness(ctx, lead, pinned, nil)
		if err != nil || current != witness || !files.unchanged() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}, nil
}

func (s *Server) bindSnajpagentForkRetainedPeer(ctx context.Context, lead *snajpagentHistoryLead, op *SnajpagentTeamScope,
	seat *snajpagentForkSeat, admission *history.ForkTransferAdmission,
) (func(context.Context) error, error) {
	snapshot, err := seat.pin.Snapshot()
	if err != nil {
		return nil, err
	}
	request := snajpagentProtectedSourceRequest{
		ref: seat.ref, reader: admission.Reader, owner: seat.owner, startup: *seat.startup,
		dotdir: snapshot.Dotdir, executable: snapshot.Executable, policyRevision: admission.PolicyRevision,
	}
	pinned := snajpagentPinnedHistory{
		idlePin: seat.pin, state: seat.state, authDirectory: seat.state.AuthDirectory, observe: seat.pin.RecheckState,
	}
	member, qualified := s.qualifiedSnajpagentMemberStartup(op, seat.member, request, pinned, false)
	if !qualified || member.PackageRoot != lead.custody.Spec.Descriptor.AppStorePath ||
		seat.state.Provider != string(providerconfig.Gateway) || seat.state.Model != member.Selection.Model ||
		seat.state.Effort != member.Selection.Effort {
		return nil, sessionlaunch.ErrHeld
	}
	peer, err := s.bindSnajpagentMemberStartupSource(ctx, op, seat.member, request, pinned, lead.receipt, member)
	if err != nil {
		return nil, err
	}
	proof := peer.admission
	admission.Config, admission.ConfigSHA256, admission.AuthDir = proof.Config, proof.ConfigSHA256, proof.AuthDir
	admission.AuthRevisionSHA256, admission.AuthDirectory = proof.AuthRevisionSHA256, proof.AuthDirectory
	admission.StartupWitness = proof.StartupWitness
	// The cohort already reauthenticates the same owner and idle state.
	return func(ctx context.Context) error {
		return errors.Join(ctx.Err(), peer.checkFiles())
	}, nil
}

func (s *Server) captureSnajpagentWholeForkLeadGoals(ctx context.Context, lead *snajpagentHistoryLead,
	capture *snajpagentForkCapture, current func(context.Context) error,
) (err error) {
	seat := &capture.cohort.seats[0]
	snapshot, err := seat.pin.Snapshot()
	if err != nil {
		return err
	}
	client, peer, err := ownerlaunch.ConnectView(ctx, snapshot.Dotdir, snapshot.Executable, seat.owner, lead.custody.Supervisor.ControlGroup)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	bound := sessionview.DirectWatermark{Sequence: seat.state.Sequence, End: seat.state.End, SHA256: seat.state.SHA256}
	if !lead.custody.Spec.Worker.GoalPolicyV1 {
		return errors.Join(client.SnapshotReady(ctx, bound), peer(ctx), current(ctx))
	}
	gate := func(ctx context.Context) error {
		installed := s.config.SnajpagentNew
		if s.verifySnajpagentGoalOperator(ctx) != nil || installed.CheckGoalField == nil || installed.CheckGoalField(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return errors.Join(current(ctx), peer(ctx), seat.pin.Recheck(ctx))
	}
	return capture.checkLeadGoalSnapshot(ctx, client, bound, seat.state.ActiveGoals.GoalSetRevision, gate)
}

func (capture *snajpagentForkCapture) checkLeadGoalSnapshot(ctx context.Context, client *sessionview.Client,
	bound sessionview.DirectWatermark, pinnedRevision uint64, gate func(context.Context) error,
) error {
	goals, revision, err := captureSnajpagentForkGoals(ctx, client, bound, gate)
	if err != nil {
		return err
	}
	capture.goals, capture.goalRev = goals, revision
	// Native snapshot_ready uses the presence of the revision field to
	// distinguish a nonempty goal directory from a proved empty one.
	if goals == "" {
		err = client.SnapshotReady(ctx, bound)
	} else {
		err = client.GoalSnapshotReady(ctx, bound, pinnedRevision)
	}
	return errors.Join(err, gate(ctx))
}
