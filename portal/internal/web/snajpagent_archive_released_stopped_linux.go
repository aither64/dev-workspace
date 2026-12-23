//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentStoppedLifecycleSeat struct {
	selected      sessionlaunch.ReleasedRecovery
	conversation  agentbackend.ConversationRef
	configuration string
	journal       ownerlaunch.StoppedJournalSnapshot
	request       sessionview.PrepareShutdownRequest
	prepared      sessionview.PrepareShutdownReceipt
	inputs        *history.MemberDirectInputs
}

func bindSnajpagentReleasedStoppedCohort(ctx context.Context, config Config, scope SnajpagentReceiptScope,
	controller *sessionlaunch.Controller, lead sessionlaunch.LeadCustody,
	roster teamruntime.SnajpagentRoster, record SnajpagentArchiveRecord, archive sessionlaunch.ManagedResumeArchive,
	boundaries sessionlaunch.ReadRecoveryWriterBoundaries, check func(context.Context) error,
) (func(int, *ownerlaunch.StoppedJournalPin) error, error) {
	installed := config.SnajpagentNew
	app := lead.Spec.Descriptor.AppStorePath
	if installed == nil || installed.CheckRecoveryCommandPackage == nil || installed.OpenRecoveryIntervalReader == nil ||
		check == nil || check(ctx) != nil || installed.CheckRecoveryCommandPackage(ctx, app) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	selected, err := controller.ReadReleasedRecovery(ctx, lead, &archive, boundaries)
	if err != nil {
		return nil, err
	}
	sample := record.LeadCut()
	ref := archiveCommunicationRef(sample)
	seats := make([]snajpagentStoppedLifecycleSeat, 0, len(roster.Members)+1)
	appendSeat := func(ref agentbackend.ConversationRef, writers sessionlaunch.WriterContinuity, configDigest string,
		journal ownerlaunch.StoppedJournalSnapshot, request sessionview.PrepareShutdownRequest, prepared *sessionview.PrepareShutdownReceipt, inputs *history.MemberDirectInputs,
	) error {
		if prepared == nil || !writers.Through(journal.JournalSnapshot) ||
			journal.Executable != filepath.Join(app, "bin", "snajpagent") {
			return sessionlaunch.ErrHeld
		}
		custody, err := lead.Binding.Resolve(ref.Member)
		if err != nil || custody != ref {
			return sessionlaunch.ErrHeld
		}
		seat := selected
		seat.Writers = writers
		seats = append(seats, snajpagentStoppedLifecycleSeat{selected: seat, conversation: ref,
			configuration: configDigest, journal: journal, request: request, prepared: *prepared, inputs: inputs})
		return nil
	}
	if err := appendSeat(ref, selected.Writers, lead.Spec.Worker.ConfigDigest, sample.Journal, record.Request, record.Receipt, nil); err != nil {
		return nil, err
	}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
	if err != nil {
		return nil, err
	}
	readMembers := func() error {
		for i, m := range record.Cohort.Members {
			member := roster.Members[i]
			child, err := lead.Binding.Resolve(member.Selection.Address)
			if err != nil || child.Incarnation != member.Incarnation || child.Member != m.Worker.Worker.Member ||
				child.NativeID != m.Sampled.Owner.SessionID {
				return sessionlaunch.ErrHeld
			}
			_, ready, writers, err := readSnajpagentCommandMember(ctx, controller, store, roster, lead, member, &archive, nil, boundaries)
			if err != nil || ready.WorkerRef != m.Worker.Worker || ready.Worker.Owner != m.Sampled.Owner {
				return sessionlaunch.ErrHeld
			}
			journal := record.Cohort.memberCut(i)
			admission := SnajpagentReceiptAdmission{ExpectedReceiptID: sample.ReceiptID, ExpectedReceiptSHA256: sample.ReceiptSHA256}
			inputs, err := readSnajpagentMemberDirectInputs(ctx, store, child, writers, journal.Sequence, admission)
			if err != nil {
				return err
			}
			if err := appendSeat(child, writers, member.ConfigDigest, journal, m.Request, m.Receipt, inputs); err != nil {
				return err
			}
		}
		return nil
	}
	if err := errors.Join(readMembers(), store.Close(context.WithoutCancel(ctx))); err != nil {
		return nil, err
	}
	return func(index int, pin *ownerlaunch.StoppedJournalPin) error {
		if index >= len(seats) {
			return sessionlaunch.ErrHeld
		}
		seat := seats[index]
		return proveSnajpagentArchiveReleasedStoppedPage(ctx, seat, sample.ReceiptSHA256, pin,
			installed.OpenRecoveryIntervalReader, check)
	}, check(ctx)
}

// Archive's genuine Prepare must identify the same seat and cut that its
// shared stopped reader and native EOF proof independently observe.
func proveSnajpagentArchiveReleasedStoppedPage(ctx context.Context, seat snajpagentStoppedLifecycleSeat, receipt string,
	pin *ownerlaunch.StoppedJournalPin, openReader func(context.Context, string, string) (string, error),
	check func(context.Context) error,
) error {
	want, request, prepared := seat.journal, seat.request, seat.prepared
	writers := seat.selected.Writers
	var startup sessionview.StartupAnchor
	if writers.Startup != nil {
		startup = *writers.Startup
	}
	if check == nil || check(ctx) != nil || writers.Owner != want.Owner || !prepared.ScopedFor(request) ||
		prepared.Status != sessionview.Prepared || !prepared.Proof.DirectCovered || prepared.Proof.AuthRevision == "" ||
		request.Owner != (sessionview.Identity{SessionID: want.Owner.SessionID, InstanceID: want.Owner.InstanceID}) ||
		prepared.Proof.Watermark != archiveShutdownWatermark(want) || prepared.Proof.Startup != startup ||
		prepared.Proof.InitialSequence != writers.FirstInput.Sequence || prepared.Proof.InitialRequestID != writers.FirstInput.RequestID {
		return sessionlaunch.ErrHeld
	}
	auth, err := recheckSnajpagentReleasedStoppedEOF(ctx, pin, want)
	if err != nil || auth != prepared.Proof.AuthRevision {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	return proveSnajpagentReleasedStoppedPage(ctx, seat.selected, receipt, seat.conversation, seat.configuration,
		want, pin, seat.inputs, openReader, check)
}
