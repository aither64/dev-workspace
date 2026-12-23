package web

import (
	"context"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/recoveryfinish"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type SnajpagentRecoveryFinishInputs struct {
	ReceiptSHA256        string
	SourceApp, TargetApp string
	OriginalSeats        []recoveryfinish.OriginalSeat
}

// ReadSnajpagentRecoveryFinishInputs reads the original Ready records under
// the caller's existing ordinary locks. It never reconnects original owners
// or treats this historical evidence as authority over the current launch.
func ReadSnajpagentRecoveryFinishInputs(ctx context.Context, scope SnajpagentReceiptScope,
	link sessionlaunch.ManagedRecoveryResumeLink, check func(context.Context) error,
) (_ SnajpagentRecoveryFinishInputs, result error) {
	var zero SnajpagentRecoveryFinishInputs
	if check == nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	linked, err := readSnajpagentLinkedRecoverySource(ctx, scope, link)
	if err != nil {
		return zero, err
	}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil {
			return SnajpagentReceiptAdmission{}, err
		}
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: epoch, ExpectedReceiptSHA256: linked.ReceiptSHA256}, nil
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return zero, err
	}
	defer retained.directory.Close()
	receipt := retained.receipt
	if !receipt.hasInitialInput() || receipt.Request.WholeFork != nil || !matchesRetainedSnajpagentPrivacy(scope, retained.facts.Sensitive) {
		return zero, sessionlaunch.ErrHeld
	}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return zero, err
	}
	roster, err := teams.LoadSnajpagent(scope.Slug)
	if err != nil || !matchesSnajpagentFullLifecycleRoster(receipt, roster) ||
		len(roster.Members) != len(linked.Source.Cut.Members) || roster.Scope() != linked.Session {
		return zero, sessionlaunch.ErrHeld
	}
	controller := snajpagentContinuityController(scope)
	binding, err := controller.Bindings.LoadRetained(scope.Slug)
	if err != nil || binding.Revision != linked.Source.Cut.BindingRevision ||
		inputdelivery.Digest(binding) != linked.Source.Cut.BindingSHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	var originBinding session.BackendBinding
	original, err := controller.OpenOriginalTeamLead(ctx, retained.facts.Creation, binding,
		func(ctx context.Context, _ sessionlaunch.CreationRef) error {
			return recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission)
		}, func(ctx context.Context, origin, current session.BackendBinding) error {
			if !reflect.DeepEqual(current, binding) || roster.VerifyBinding(origin, current) != nil {
				return sessionlaunch.ErrHeld
			}
			originBinding = origin
			return check(ctx)
		})
	if err != nil {
		return zero, err
	}
	cut := linked.Source.Cut
	sequence, operation, err := original.Origin()
	if err != nil || sequence != cut.OriginSequence || operation != cut.OriginOperation ||
		original.Running.InvocationRef != linked.Source.Predecessor || original.Spec.Descriptor.AppStorePath != linked.Source.SourceApp ||
		original.Owner != cut.Lead.Journal.Owner || original.Worker != cut.Lead.Worker.Worker ||
		inputdelivery.Digest(original) != cut.Lead.ReadySHA256 ||
		verifySnajpagentLeadOrigin(retained.directory, snajpagentInitialInputName(receipt), receipt, original, originBinding, original.Owner) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	out := SnajpagentRecoveryFinishInputs{ReceiptSHA256: linked.ReceiptSHA256, SourceApp: linked.Source.SourceApp, TargetApp: linked.Source.TargetApp,
		OriginalSeats: []recoveryfinish.OriginalSeat{{Address: "lead", Owner: original.Owner}}}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, check)
	if err != nil {
		return zero, err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	for i, member := range roster.Members {
		old := cut.Members[i]
		ready, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), member)
		if err != nil || ready.Startup == nil || !ready.Startup.Valid() || ready.Worker.Owner != old.Journal.Owner ||
			ready.WorkerRef != old.Worker.Worker || member.Selection.Address != ready.WorkerRef.Member ||
			member.PackageRoot != out.SourceApp || inputdelivery.Digest(ready) != old.ReadySHA256 {
			return zero, sessionlaunch.ErrHeld
		}
		out.OriginalSeats = append(out.OriginalSeats, recoveryfinish.OriginalSeat{Address: member.Selection.Address, Owner: ready.Worker.Owner})
	}
	return out, recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission)
}
