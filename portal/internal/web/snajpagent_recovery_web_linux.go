package web

import (
	"context"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// The caller retains ordinary scope and custody through use. A proved ordinary
// chain uses the existing writer gate. Failed recovery proof holds both paths.
func checkSnajpagentRetainedPackage(ctx context.Context, scope SnajpagentReceiptScope, current sessionlaunch.LeadCustody,
	admit SnajpagentReceiptAdmit, verify SnajpagentReleasedRecoveryCheck,
	checkWriter func(context.Context, string) error, checkRecovery func(context.Context, string) error,
) (SnajpagentRecoveryPackages, error) {
	var zero SnajpagentRecoveryPackages
	if checkRecovery == nil {
		return zero, checkWriter(ctx, current.Spec.Descriptor.AppStorePath)
	}
	if verify == nil || admit == nil {
		return zero, sessionlaunch.ErrHeld
	}
	packages, err := ReadSnajpagentRecoveryPackages(ctx, scope, current, nil, admit, verify)
	if err != nil {
		return zero, err
	}
	if len(packages.Recovery) == 0 {
		return zero, checkWriter(ctx, packages.CurrentApp)
	}
	// The verifier checked both installed roots of every historical arm.
	if err := checkRecovery(ctx, packages.OriginalApp); err != nil {
		return zero, err
	}
	if packages.CurrentApp != packages.OriginalApp {
		if err := checkRecovery(ctx, packages.CurrentApp); err != nil {
			return zero, err
		}
	}
	if _, err := admit(ctx, scope); err != nil {
		return zero, err
	}
	return packages, ctx.Err()
}

// Delivery has already checked the full retained package selection. Reopen
// exact Startup custody and the finish chain with the same ordinary guards.
func (op *SnajpagentTeamScope) currentRecoveredStartup(ctx context.Context, store *inputdelivery.ManagedStore,
	member teamruntime.SnajpagentRosterMember, selected *snajpagentReleasedHistoryWriter,
) (teamruntime.SnajpagentReadyMember, error) {
	var zero teamruntime.SnajpagentReadyMember
	if op.config.RecoveryWriterBoundaries == nil {
		return zero, sessionlaunch.ErrHeld
	}
	scope := op.config.Scope
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, op.admitReceipt)
	if err != nil {
		return zero, err
	}
	defer retained.directory.Close()
	check := func(ctx context.Context) error {
		return recheckSnajpagentReceiptAdmission(ctx, scope, op.admitReceipt, retained.admission)
	}
	read := op.config.RecoveryWriterBoundaries(scope, retained.facts.ReceiptSHA256)
	var proof sessionlaunch.ReleasedRecovery
	if selected != nil && read != nil {
		verify := read
		read = func(ctx context.Context, source sessionlaunch.ManagedRecoveryResumeSource, arm sessionlaunch.ManagedResumeRecord,
		) ([]sessionlaunch.RecoveryWriterBoundary, error) {
			if proof.Arm.Request.Recovery != nil || arm.Request.Recovery == nil {
				return nil, sessionlaunch.ErrHeld
			}
			rows, err := verify(ctx, source, arm)
			if err == nil {
				proof.Source, proof.Arm, proof.Boundaries = source, arm, rows
			}
			return rows, err
		}
	}
	if read == nil {
		return zero, sessionlaunch.ErrHeld
	}
	controller := snajpagentContinuityController(scope)
	bindSnajpagentReleasedRecovery(&controller, scope, retained.facts.ReceiptSHA256, check, op.config.CheckReleasedRecovery)
	return teamruntime.CurrentRecoveredSnajpagentStartup(ctx, store, op.leadCaller().Session, member, op.Custody,
		op.recovery.OriginalApp, op.recovery.CurrentApp,
		func(ctx context.Context, original, current teamruntime.SnajpagentReadyMember) error {
			role, err := wholeForkMemberRole(ctx, store, op.Custody, member, original, retained.receipt.Request.WholeFork)
			if err != nil {
				return err
			}
			var roles []ownerlaunch.ForkRoleRef
			if role != nil {
				roles = append(roles, role.Ref)
			}
			digest := func(ref supervisor.WorkerRequestRef, ready supervisor.WorkerReceipt) string {
				proof := original
				proof.WorkerRef, proof.Worker = ref, ready
				proof.Caller.Owner.InstanceID, proof.Caller.Identity.Generation = ready.Owner.InstanceID, ready.Owner.InstanceID
				return inputdelivery.Digest(proof)
			}
			proof.Writers, err = controller.ReadRecoveryMemberWriterIssuers(ctx, op.Custody, nil, read,
				original.WorkerRef, original.Worker, current.Worker, current.WorkerRef, original.FirstInput,
				member.Ready.BindingRevision, digest, original.Startup, roles...)
			if err != nil {
				return err
			}
			if selected != nil {
				if proof.Arm.Request.Recovery == nil || proof.Source.TargetApp != op.Custody.Spec.Descriptor.AppStorePath ||
					proof.Writers.Owner != current.Worker.Owner {
					return sessionlaunch.ErrHeld
				}
				*selected = snajpagentReleasedHistoryWriter{recovery: proof, receiptSHA256: retained.facts.ReceiptSHA256}
			}
			return check(ctx)
		})
}
