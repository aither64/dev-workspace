package web

import (
	"context"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

// snajpagentRecoveryInterval carries the exact live P/B/W proof for the
// independent interval reader. Its caller owns audience and transport grants.
type snajpagentRecoveryInterval struct {
	Pin           *ownerlaunch.JournalPin
	Conversation  agentbackend.ConversationRef
	Owner         ownerlaunch.Owner
	Recovery      sessionview.ContextRecovery
	Watermark     sessionview.DirectWatermark
	Initial       sessionview.Receipt
	Startup       *sessionview.StartupAnchor
	ReceiptSHA256 string
	Recheck       func(context.Context) error
}

// checkSnajpagentHeldInterval keeps the projection inside the transfer's
// native verification. The operation owner receives only the verdict.
func checkSnajpagentHeldInterval(ctx context.Context, scope SnajpagentReceiptScope, source snajpagentRecoverySource,
	link sessionlaunch.ManagedRecoveryResumeLink, resume sessionlaunch.ManagedResumeRecord,
	lead sessionlaunch.LeadCustody, address string, check func(context.Context) error,
	verify func(context.Context, snajpagentRecoveryInterval) error,
) error {
	if verify == nil {
		return sessionlaunch.ErrHeld
	}
	proof, err := pinSnajpagentRecoveryInterval(ctx, scope, source, link, resume, lead, address, false, check)
	if err != nil {
		return err
	}
	defer proof.Pin.Close()
	if err := verify(ctx, proof); err != nil {
		return err
	}
	return proof.Recheck(ctx)
}

// pinSnajpagentRecoveryInterval accepts only a resolved schema-7 arm and
// source from readSnajpagentRecoverySource. For a public read the caller's
// check must retain whole-cohort release and current read authority.
func pinSnajpagentRecoveryInterval(ctx context.Context, scope SnajpagentReceiptScope, proven snajpagentRecoverySource,
	link sessionlaunch.ManagedRecoveryResumeLink, resume sessionlaunch.ManagedResumeRecord,
	lead sessionlaunch.LeadCustody, address string, released bool, check func(context.Context) error,
) (snajpagentRecoveryInterval, error) {
	var zero snajpagentRecoveryInterval
	source := proven.Source
	request := resume.Request
	members := len(source.Cut.Members)
	conversation, err := lead.Binding.Resolve(address)
	if err != nil || conversation.Session != proven.Session || !scope.valid() || !link.Valid() || !proven.matches(scope, link) ||
		request.Recovery == nil || *request.Recovery != link || request.Archive != nil || request.Cold != nil ||
		resume.Phase != sessionlaunch.Ready ||
		request.OperationID != sessionlaunch.RecoveryOperationID(source.Operation, source.TargetSHA256) ||
		request.OperationID != link.OperationID || source.StoppedSHA256 != link.StoppedSHA256 ||
		resume.Owner == nil || *resume.Owner != lead.Owner || lead.Spec != request.Spec ||
		resume.Worker == nil || *resume.Worker != lead.Worker || resume.Supervisor == nil || *resume.Supervisor != lead.Supervisor ||
		resume.Running == nil || *resume.Running != lead.Running ||
		lead.Spec.Descriptor.AppStorePath != source.TargetApp || lead.Running.BootID != source.Predecessor.BootID ||
		lead.Running.InvocationID == source.Predecessor.InvocationID ||
		!sessionlaunch.ValidRecoveryMemberCount(members) || request.Cohort == nil ||
		len(request.Cohort.Members) != members || len(resume.Members) != members || len(lead.Members) != members ||
		len(lead.Binding.Conversations) != members+1 || check == nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	old := source.Cut.Lead.Journal
	owner, config, role := lead.Owner, request.Spec.Worker.ConfigDigest, "lead"
	initial := lead.Input
	var startup *sessionview.StartupAnchor
	for i, member := range lead.Members {
		prior, staged, progress := source.Cut.Members[i], request.Cohort.Members[i], resume.Members[i]
		seat := lead.Binding.Conversations[i+1]
		if member.Spec.Request.Member != prior.Worker.Worker.Member || seat.Address != member.Spec.Request.Member ||
			seat.NativeID != prior.Journal.Owner.SessionID || staged.Request != member.Spec.Request ||
			progress.Ready == nil || *progress.Ready != member.Ready || progress.Worker != member.Worker ||
			member.Ready.PreviousOwner != prior.Journal.Owner || member.Spec.Startup == nil ||
			member.Spec.Startup.ContextSHA256 != member.Spec.Request.HostContextSHA256 {
			return zero, sessionlaunch.ErrHeld
		}
		if member.Spec.Request.Member == address {
			role, initial = "startup", sessionview.Receipt{}
			old, owner, config = prior.Journal, member.Ready.Owner, member.Spec.Request.ConfigDigest
			startup = member.Spec.Startup
		}
	}
	if conversation.NativeID != owner.SessionID || address != "lead" && startup == nil {
		return zero, sessionlaunch.ErrHeld
	}
	cut := sessionview.DirectWatermark{Sequence: old.Sequence, End: old.End, SHA256: old.SHA256}
	if role == "lead" {
		sequence, operation, err := lead.Origin()
		if err != nil || operation != source.Cut.OriginOperation || sequence != source.Cut.OriginSequence || sequence > cut.Sequence {
			return zero, sessionlaunch.ErrHeld
		}
	} else if !startup.Matches(cut) {
		return zero, sessionlaunch.ErrHeld
	}
	executable := filepath.Join(source.TargetApp, "bin", "snajpagent")
	pin, err := ownerlaunch.PinJournal(ctx, old.Dotdir, executable, owner, lead.Running.ControlGroup)
	if err != nil {
		return zero, err
	}
	state, err := pin.RecheckRecoveryState(ctx, old)
	bound := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	recovery := state.ContextRecovery
	phase := recovery.Status
	if err != nil || state.Active || recovery.Operation != source.Operation || recovery.Predecessor != old.Owner.InstanceID ||
		recovery.ConfigSHA256 != config || recovery.Role != role || recovery.Cut != cut ||
		released && phase != "released" || !released && phase != "held" && phase != "joining" || check(ctx) != nil {
		pin.Close()
		return zero, sessionlaunch.ErrHeld
	}
	recheck := func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		current, err := pin.RecheckRecoveryState(ctx, old)
		if err != nil || current.Active || current.ContextRecovery != recovery ||
			current.Sequence != bound.Sequence || current.End != bound.End || current.SHA256 != bound.SHA256 {
			return sessionlaunch.ErrHeld
		}
		return check(ctx)
	}
	return snajpagentRecoveryInterval{Pin: pin, Conversation: conversation, Owner: owner, Recovery: recovery, Watermark: bound,
		Initial: initial, Startup: startup, ReceiptSHA256: proven.ReceiptSHA256, Recheck: recheck}, nil
}
