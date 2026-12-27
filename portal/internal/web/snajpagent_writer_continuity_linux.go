package web

import (
	"context"
	"reflect"
	"slices"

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
		ResumeUpdate: func(ctx context.Context, link sessionlaunch.ManagedUpdateResumeLink) (sessionlaunch.ManagedUpdateResumeSource, error) {
			return readSnajpagentUpdateSource(ctx, scope, link)
		},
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
	updateSource := controller.ResumeUpdate
	updateReads := make(map[sessionlaunch.ManagedUpdateResumeLink]sessionlaunch.ManagedUpdateResumeSource)
	controller.ResumeUpdate = func(ctx context.Context, link sessionlaunch.ManagedUpdateResumeLink) (sessionlaunch.ManagedUpdateResumeSource, error) {
		if record, ok := updateReads[link]; ok {
			return record, ctx.Err()
		}
		record, err := updateSource(ctx, link)
		if err == nil {
			updateReads[link] = record
		}
		return record, err
	}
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

// The command's retained scope provides the original receipt and ordinary
// authority. The same checked continuation is used for later issuer reads.
func snajpagentCommandContinuity(scope SnajpagentReceiptScope, receiptSHA256 string,
	check func(context.Context) error, verify SnajpagentReleasedRecoveryCheck,
) sessionlaunch.Controller {
	controller := snajpagentContinuityReadController(scope)
	bindSnajpagentReleasedRecovery(&controller, scope, receiptSHA256, check, verify)
	return controller
}

func snajpagentCommandBoundaries(provider SnajpagentRecoveryWriterBoundaries, scope SnajpagentReceiptScope, receipt string,
	check func(context.Context) error,
) sessionlaunch.ReadRecoveryWriterBoundaries {
	if provider == nil {
		return nil
	}
	read := provider(scope, receipt)
	return func(ctx context.Context, source sessionlaunch.ManagedRecoveryResumeSource, arm sessionlaunch.ManagedResumeRecord,
	) ([]sessionlaunch.RecoveryWriterBoundary, error) {
		if read == nil || check == nil || check(ctx) != nil {
			return nil, sessionlaunch.ErrHeld
		}
		rows, err := read(ctx, source, arm)
		if err != nil {
			return nil, err
		}
		if err := check(ctx); err != nil {
			return nil, err
		}
		return rows, nil
	}
}

func readSnajpagentCommandWriterIssuers(ctx context.Context, c *sessionlaunch.Controller, lead sessionlaunch.LeadCustody,
	archive *sessionlaunch.ManagedResumeArchive, read sessionlaunch.ReadRecoveryWriterBoundaries,
) (sessionlaunch.WriterContinuity, error) {
	if read == nil {
		return c.ReadWriterContinuity(ctx, lead, archive)
	}
	return c.ReadRecoveryWriterIssuers(ctx, lead, archive, read)
}

func snajpagentHasRecoveryIssuerBoundary(writers sessionlaunch.WriterContinuity) bool {
	return slices.ContainsFunc(writers.Intervals, func(interval sessionlaunch.WriterInterval) bool {
		return interval.RecoveryBoundary != nil
	})
}

func openSnajpagentCommandTeamLead(ctx context.Context, scope SnajpagentReceiptScope, binding session.BackendBinding,
	admit SnajpagentReceiptAdmit, verifyTeam sessionlaunch.TeamBindingRead, recovery SnajpagentReleasedRecoveryCheck,
) (sessionlaunch.LeadCustody, error) {
	if verifyTeam == nil {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	if recovery == nil {
		return OpenSnajpagentTeamLead(ctx, scope, binding, admit, verifyTeam)
	}
	lead, _, err := openSnajpagentLeadCustodyWithResume(ctx, scope, binding, admit, false, verifyTeam,
		nil, snajpagentForkPeerStartup{}, recovery)
	return lead, err
}

// The linked caller has already checked the complete retained ownership chain.
func (s *Server) requireSnajpagentRecoveryCommandWriter(ctx context.Context, app string) error {
	installed := s.config.SnajpagentNew
	if installed == nil || installed.CheckReleasedRecovery == nil || installed.CheckRecoveryCommandPackage == nil {
		return sessionlaunch.ErrHeld
	}
	return installed.CheckRecoveryCommandPackage(ctx, app)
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
	return resolveSnajpagentMemberIssuers(ctx, controller, lead, member, first, current, from, nil, roles...)
}

func resolveSnajpagentMemberIssuers(ctx context.Context, controller *sessionlaunch.Controller,
	lead sessionlaunch.LeadCustody, member teamruntime.SnajpagentRosterMember, first, current teamruntime.SnajpagentReadyMember,
	from *sessionlaunch.ManagedResumeArchive, read sessionlaunch.ReadRecoveryWriterBoundaries, roles ...ownerlaunch.ForkRoleRef,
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
	if read != nil {
		return controller.ReadRecoveryMemberWriterIssuers(ctx, lead, from, read, first.WorkerRef, first.Worker, current.Worker, current.WorkerRef,
			first.FirstInput, member.Ready.BindingRevision, digest, first.Startup, roles...)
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
	return resolveSnajpagentRetainedMemberIssuers(ctx, controller, store, lead, member, first, current, from, fork, nil)
}

func resolveSnajpagentRetainedMemberIssuers(ctx context.Context, controller *sessionlaunch.Controller, store *inputdelivery.ManagedStore,
	lead sessionlaunch.LeadCustody, member teamruntime.SnajpagentRosterMember, first, current teamruntime.SnajpagentReadyMember,
	from *sessionlaunch.ManagedResumeArchive, fork *snajpagentWholeForkRequest, read sessionlaunch.ReadRecoveryWriterBoundaries,
) (sessionlaunch.WriterContinuity, error) {
	role, err := wholeForkMemberRole(ctx, store, lead, member, first, fork)
	if err != nil {
		return sessionlaunch.WriterContinuity{}, err
	}
	if role != nil {
		return resolveSnajpagentMemberIssuers(ctx, controller, lead, member, first, current, from, read, role.Ref)
	}
	return resolveSnajpagentMemberIssuers(ctx, controller, lead, member, first, current, from, read)
}

// A command holds the original receipt and Team exclusion. Keep roster
// provenance on the old Ready and bind the actual current Ready to this cut.
func readSnajpagentCommandMember(ctx context.Context, controller *sessionlaunch.Controller, store *inputdelivery.ManagedStore,
	roster teamruntime.SnajpagentRoster, lead sessionlaunch.LeadCustody, member teamruntime.SnajpagentRosterMember,
	from *sessionlaunch.ManagedResumeArchive, fork *snajpagentWholeForkRequest, read sessionlaunch.ReadRecoveryWriterBoundaries,
) (teamruntime.SnajpagentReadyMember, teamruntime.SnajpagentReadyMember, sessionlaunch.WriterContinuity, error) {
	var zero teamruntime.SnajpagentReadyMember
	var proof sessionlaunch.WriterContinuity
	var first teamruntime.SnajpagentReadyMember
	app := lead.Spec.Descriptor.AppStorePath
	update, adopted := lead.AdoptedUpdate()
	ordinaryUpdate := adopted && lead.OriginalApp() == member.PackageRoot && update.TargetApp == app
	if member.PackageRoot != app && !ordinaryUpdate {
		if read == nil {
			return zero, zero, proof, sessionlaunch.ErrHeld
		}
		originalApp, arms, err := controller.ReadRecoveryLaunchPackages(ctx, lead, from)
		if err != nil || len(arms) == 0 {
			return zero, zero, proof, sessionlaunch.ErrHeld
		}
		current, err := teamruntime.CurrentRecoveredSnajpagentStartup(ctx, store, roster.Scope(), member, lead, originalApp, app,
			func(ctx context.Context, original, current teamruntime.SnajpagentReadyMember) error {
				first = original
				var err error
				proof, err = resolveSnajpagentRetainedMemberIssuers(ctx, controller, store, lead, member, original, current, from, fork, read)
				return err
			})
		return first, current, proof, err
	}
	first, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), member)
	if err != nil {
		return zero, zero, proof, err
	}
	current, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, roster.Scope(), member, lead)
	if err != nil {
		return zero, zero, proof, err
	}
	proof, err = resolveSnajpagentRetainedMemberIssuers(ctx, controller, store, lead, member, first, current, from, fork, read)
	return first, current, proof, err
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
	if op.config.CheckReleasedRecovery != nil {
		proof, err := ReadSnajpagentReceipt(ctx, op.config.Scope, op.admit)
		if err != nil {
			return sessionlaunch.WriterContinuity{}, err
		}
		bindSnajpagentReleasedRecovery(&controller, op.config.Scope, proof.ReceiptSHA256, op.Check, op.config.CheckReleasedRecovery)
	}
	return resolveSnajpagentRetainedMemberContinuity(ctx, &controller, store, op.Custody, member, first, current, nil, fork)
}
