package web

import (
	"context"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func snajpagentContinuityController(scope SnajpagentReceiptScope) sessionlaunch.Controller {
	return sessionlaunch.Controller{
		Bindings: session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace},
		ResumeCold: func(ctx context.Context, link sessionlaunch.ManagedColdResumeLink) (sessionlaunch.ManagedColdResumeSource, error) {
			record, err := readSnajpagentColdSource(ctx, scope, link)
			return record.Source, err
		},
		ResumeArchive: func(ctx context.Context, link sessionlaunch.ManagedResumeLink) (sessionlaunch.ManagedResumeArchive, error) {
			var zero sessionlaunch.ManagedResumeArchive
			if ctx.Err() != nil || !link.Valid() {
				return zero, sessionlaunch.ErrHeld
			}
			record, _, err := readSnajpagentArchivedRecord(scope, link.ArchiveOperation)
			digest, digestErr := snajpagentArchiveDigest(record)
			if err != nil || digestErr != nil || digest != link.ArchiveSHA256 {
				return zero, sessionlaunch.ErrHeld
			}
			return record.resumeArchive(), ctx.Err()
		},
	}
}

// Cache only validated immutable transfer sources within one held inventory read.
func snajpagentContinuityReadController(scope SnajpagentReceiptScope) sessionlaunch.Controller {
	controller := snajpagentContinuityController(scope)
	coldSource := controller.ResumeCold
	coldReads := make(map[sessionlaunch.ManagedColdResumeLink]sessionlaunch.ManagedColdResumeSource)
	controller.ResumeCold = func(ctx context.Context, link sessionlaunch.ManagedColdResumeLink) (sessionlaunch.ManagedColdResumeSource, error) {
		if record, ok := coldReads[link]; ok {
			return record, ctx.Err()
		}
		record, err := coldSource(ctx, link)
		if err == nil {
			coldReads[link] = record
		}
		return record, err
	}
	source := controller.ResumeArchive
	reads := make(map[sessionlaunch.ManagedResumeLink]sessionlaunch.ManagedResumeArchive)
	controller.ResumeArchive = func(ctx context.Context, link sessionlaunch.ManagedResumeLink) (sessionlaunch.ManagedResumeArchive, error) {
		if record, ok := reads[link]; ok {
			return record, ctx.Err()
		}
		record, err := source(ctx, link)
		if err == nil {
			reads[link] = record
		}
		return record, err
	}
	return controller
}

func (r SnajpagentArchiveRecord) resumeArchive() sessionlaunch.ManagedResumeArchive {
	lead := r.LeadCut()
	out := sessionlaunch.ManagedResumeArchive{
		BindingRevision: lead.Target.BindingRevision, BindingSHA256: lead.Target.BindingDigest,
		OriginSequence: lead.InitialSequence, OriginOperation: lead.InitialRequestID,
		Lead:      sessionlaunch.SealedResumeWriter{Worker: lead.Worker, Journal: lead.Journal, ReadySHA256: lead.ReadySHA256},
		Completed: r.CompletedResume,
	}
	if r.Cohort != nil {
		for i, member := range r.Cohort.Members {
			out.Members = append(out.Members, sessionlaunch.SealedResumeWriter{
				Worker: member.Worker, Journal: r.Cohort.memberCut(i), ReadySHA256: member.ReadySHA256,
			})
		}
	}
	return out
}

// The live caller supplies admitted custody. The cold caller additionally
// supplies the terminal record held by its stopped reader.
func loadSnajpagentLeadWriterContinuity(ctx context.Context, scope SnajpagentReceiptScope,
	current sessionlaunch.LeadCustody, archive *SnajpagentArchiveRecord,
) (sessionlaunch.WriterContinuity, error) {
	controller := snajpagentContinuityController(scope)
	var from *sessionlaunch.ManagedResumeArchive
	if archive != nil {
		value := archive.resumeArchive()
		from = &value
	}
	return controller.ReadWriterContinuity(ctx, current, from)
}

func openSnajpagentArchivedPredecessor(ctx context.Context, scope SnajpagentReceiptScope,
	original sessionlaunch.LeadCustody, archive SnajpagentArchiveRecord,
) (sessionlaunch.LeadCustody, error) {
	controller := snajpagentContinuityController(scope)
	return controller.ArchivedLead(ctx, original, archive.resumeArchive())
}

func resolveSnajpagentMemberContinuity(ctx context.Context, controller *sessionlaunch.Controller,
	lead sessionlaunch.LeadCustody, member teamruntime.SnajpagentRosterMember, first, current teamruntime.SnajpagentReadyMember,
	from *sessionlaunch.ManagedResumeArchive, roles ...ownerlaunch.ForkRoleRef,
) (sessionlaunch.WriterContinuity, error) {
	if member.Ready == nil || first.FirstInput != current.FirstInput || !reflect.DeepEqual(first.Startup, current.Startup) {
		return sessionlaunch.WriterContinuity{}, sessionlaunch.ErrHeld
	}
	digest := func(ref supervisor.WorkerRequestRef, ready supervisor.WorkerReceipt) string {
		proof := first
		proof.WorkerRef, proof.Worker = ref, ready
		proof.Caller.Owner.InstanceID, proof.Caller.Identity.Generation = ready.Owner.InstanceID, ready.Owner.InstanceID
		return inputdelivery.Digest(proof)
	}
	return controller.ReadMemberWriterContinuity(ctx, lead, from, first.WorkerRef, first.Worker, current.Worker, current.WorkerRef,
		first.FirstInput, member.Ready.BindingRevision, digest, first.Startup, roles...)
}

func readSnajpagentMemberContinuity(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	roster teamruntime.SnajpagentRoster, store *inputdelivery.ManagedStore, address string, archive *SnajpagentArchiveRecord,
	accepted ...*snajpagentWholeForkRequest,
) (sessionlaunch.WriterContinuity, error) {
	controller := snajpagentContinuityController(scope)
	return readSnajpagentMemberContinuityWith(ctx, &controller, scope, lead, roster, store, address, archive, accepted...)
}

func readSnajpagentMemberContinuityWith(ctx context.Context, controller *sessionlaunch.Controller, scope SnajpagentReceiptScope,
	lead sessionlaunch.LeadCustody, roster teamruntime.SnajpagentRoster, store *inputdelivery.ManagedStore, address string,
	archive *SnajpagentArchiveRecord, accepted ...*snajpagentWholeForkRequest,
) (sessionlaunch.WriterContinuity, error) {
	for _, member := range roster.Members {
		if member.Selection.Address != address {
			continue
		}
		first, firstErr := teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), member)
		current, currentErr := teamruntime.CurrentSnajpagentReadyMember(ctx, store, roster.Scope(), member, lead)
		if firstErr != nil || currentErr != nil {
			return sessionlaunch.WriterContinuity{}, sessionlaunch.ErrHeld
		}
		var fork *snajpagentWholeForkRequest
		if len(accepted) == 1 {
			fork = accepted[0]
		} else {
			var digest string
			if archive != nil {
				digest = archive.Sample.ReceiptSHA256
			}
			var err error
			fork, err = readWholeForkForCustody(scope, lead, digest)
			if err != nil {
				return sessionlaunch.WriterContinuity{}, err
			}
		}
		var from *sessionlaunch.ManagedResumeArchive
		if archive != nil {
			value := archive.resumeArchive()
			from = &value
		}
		return resolveSnajpagentRetainedMemberContinuity(ctx, controller, store, lead, member, first, current, from, fork)
	}
	return sessionlaunch.WriterContinuity{}, sessionlaunch.ErrHeld
}

func resolveSnajpagentRetainedMemberContinuity(ctx context.Context, controller *sessionlaunch.Controller, store *inputdelivery.ManagedStore,
	lead sessionlaunch.LeadCustody, member teamruntime.SnajpagentRosterMember, first, current teamruntime.SnajpagentReadyMember,
	from *sessionlaunch.ManagedResumeArchive, fork *snajpagentWholeForkRequest,
) (sessionlaunch.WriterContinuity, error) {
	role, err := wholeForkMemberRole(ctx, store, lead, member, first, fork)
	if err != nil {
		return sessionlaunch.WriterContinuity{}, err
	}
	if role != nil {
		return resolveSnajpagentMemberContinuity(ctx, controller, lead, member, first, current, from, role.Ref)
	}
	return resolveSnajpagentMemberContinuity(ctx, controller, lead, member, first, current, from)
}

// VerifyReadyMember acquires the ordinary live scope before using this proof.
func (op *SnajpagentTeamScope) memberWriterContinuity(ctx context.Context, address string,
	current teamruntime.SnajpagentReadyMember,
) (sessionlaunch.WriterContinuity, error) {
	member, ok := op.member(address)
	if !ok {
		return sessionlaunch.WriterContinuity{}, sessionlaunch.ErrHeld
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return sessionlaunch.WriterContinuity{}, err
	}
	first, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, op.leadCaller().Session, member)
	if err != nil {
		return sessionlaunch.WriterContinuity{}, err
	}
	fork, err := readWholeForkForCustody(op.config.Scope, op.Custody, "")
	if err != nil {
		return sessionlaunch.WriterContinuity{}, err
	}
	controller := snajpagentContinuityController(op.config.Scope)
	return resolveSnajpagentRetainedMemberContinuity(ctx, &controller, store, op.Custody, member, first, current, nil, fork)
}
