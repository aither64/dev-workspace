package web

import (
	"context"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// SnajpagentHeldRecoveryLink locates the one arm from the actual supervisor
// descriptor and the admitted original. It does not grant held authority.
func SnajpagentHeldRecoveryLink(ctx context.Context, scope SnajpagentReceiptScope, current supervisor.Descriptor,
	check func(context.Context) error,
) (sessionlaunch.ManagedRecoveryResumeLink, bool, error) {
	admission, err := openSnajpagentColdAdmission(ctx, scope, check)
	if err != nil {
		return sessionlaunch.ManagedRecoveryResumeLink{}, false, err
	}
	link, _, found, err := admission.controller.CurrentRecoveryLink(ctx, admission.original)
	if err != nil || !found {
		return link, found, err
	}
	if admission.roster == nil || current.InstanceID != admission.original.Spec.Descriptor.InstanceID ||
		current.ReplacesRequestID != admission.original.Spec.Descriptor.RequestID || current.Workspace != scope.Workspace ||
		current.Slug != scope.Slug || current.Incarnation != admission.roster.SessionIncarnation {
		return link, true, sessionlaunch.ErrHeld
	}
	source, err := readSnajpagentLinkedRecoverySource(ctx, scope, link)
	if err != nil || current.AppStorePath != source.Source.TargetApp {
		return link, true, sessionlaunch.ErrHeld
	}
	return link, true, admission.check(ctx)
}

// OpenSnajpagentHeldSupervisorProgress loads current saved progress under
// the exact linked source. The supervisor still checks the authenticated
// borrower and ordinary Team SH in openSnajpagentRecoverySupervisor.
func OpenSnajpagentHeldSupervisorProgress(ctx context.Context, scope SnajpagentReceiptScope,
	host supervisor.Observation, link sessionlaunch.ManagedRecoveryResumeLink, borrower SnajpagentRecoveryBorrower,
	check func(context.Context) error,
) (SnajpagentRecoverySupervisorProof, error) {
	var zero SnajpagentRecoverySupervisorProof
	admission, err := openSnajpagentColdAdmission(ctx, scope, check)
	if err != nil || admission.roster == nil || !link.Valid() {
		return zero, sessionlaunch.ErrHeld
	}
	source, err := readSnajpagentLinkedRecoverySource(ctx, scope, link)
	if err != nil || source.ReceiptSHA256 != admission.proof.ExpectedReceiptSHA256 ||
		source.Source.Predecessor != admission.original.Running.InvocationRef {
		return zero, sessionlaunch.ErrHeld
	}
	admission.controller.ResumeRecovery = func(ctx context.Context, selected sessionlaunch.ManagedRecoveryResumeLink) (sessionlaunch.ManagedRecoveryResumeSource, error) {
		if selected != link {
			return sessionlaunch.ManagedRecoveryResumeSource{}, sessionlaunch.ErrHeld
		}
		return source.Source, admission.check(ctx)
	}
	progress, found, err := admission.controller.InspectManagedRecoveryResume(ctx, admission.original, link)
	if err != nil || !found || progress.Supervisor != host {
		return zero, sessionlaunch.ErrHeld
	}
	proof := SnajpagentRecoverySupervisorProof{Link: link, Source: source.Source, Progress: progress,
		Roster: *admission.roster, Borrower: borrower, Close: func() {}}
	proof.Check = func(ctx context.Context) error {
		latest, err := readSnajpagentLinkedRecoverySource(ctx, scope, link)
		if err != nil || !reflect.DeepEqual(latest, source) {
			return sessionlaunch.ErrHeld
		}
		now, found, err := admission.controller.InspectManagedRecoveryResume(ctx, admission.original, link)
		if err != nil || !found || !reflect.DeepEqual(now, progress) {
			return sessionlaunch.ErrHeld
		}
		return admission.check(ctx)
	}
	if progress.Phase == sessionlaunch.Ready && admission.roster.RoomIRC != nil && admission.roster.RoomIRC.State == "enabled" {
		grant := supervisor.IRCRoomGrant{Endpoint: snajpagentTeamIRCEndpoint(*admission.roster),
			Owners: []supervisor.IRCRoomOwner{{Ref: progress.Worker, Owner: progress.Owner}}}
		if len(progress.Members) != len(progress.MemberReady) {
			return zero, sessionlaunch.ErrHeld
		}
		for i, member := range progress.Members {
			grant.Owners = append(grant.Owners, supervisor.IRCRoomOwner{Ref: member, Owner: progress.MemberReady[i].Owner})
		}
		proof.Grant = &grant
	}
	return proof, proof.Check(ctx)
}
