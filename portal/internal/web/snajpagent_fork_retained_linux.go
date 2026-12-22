package web

import (
	"context"
	"crypto/rand"

	"github.com/aither64/codex-web/conversation/backend"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func (receipt snajpagentCreationReceipt) retainedForkSource() string {
	if fork := receipt.Request.WholeFork; fork != nil {
		return fork.SourceSlug
	}
	if fork := receipt.Request.Fork; fork != nil {
		return fork.SourceSlug
	}
	return ""
}

// An internal startup may reopen the published prefix before the room has
// joined. Attach and lifecycle callers require the complete accepted cohort.
func matchesWholeForkBinding(fork *snajpagentWholeForkRequest, binding session.BackendBinding, complete bool) bool {
	if fork == nil {
		return true
	}
	seats := binding.Conversations
	if len(seats) == 0 || len(seats) > len(fork.Roles) || complete && len(seats) != len(fork.Roles) {
		return false
	}
	for i, seat := range seats {
		ref := fork.Roles[i].Ref
		if seat.Address != ref.Address || seat.State != "ready" || seat.NativeID != ref.Child {
			return false
		}
	}
	return true
}

// Only the internal startup operation can reopen the exact pending peer. The
// caller still verifies the actual binding against the roster projection.
type snajpagentForkPeerStartup struct {
	roster         *teamruntime.SnajpagentRoster
	address, addID string
}

func (startup snajpagentForkPeerStartup) matches(receipt snajpagentCreationReceipt, binding session.BackendBinding) bool {
	fork, team, roster := receipt.Request.WholeFork, receipt.Request.Team, startup.roster
	seats := binding.Conversations
	if fork == nil || team == nil || roster == nil || roster.RoomIRC != nil || roster.IRC != nil ||
		startup.address == "" || startup.addID == "" || len(seats) < 2 || len(seats) > len(fork.Roles) ||
		len(seats) != len(roster.Members)+1 {
		return false
	}
	last := len(seats) - 1
	seat, member := seats[last], roster.Members[last-1]
	role := fork.Roles[last].Ref
	selected, addID, found := team.member(startup.address)
	if !found || member.Selection != selected || member.AddID != startup.addID || addID != startup.addID ||
		seat.Address != startup.address || seat.Address != role.Address || seat.Incarnation != member.Incarnation ||
		seat.State != "creating" || seat.NativeID != "" ||
		member.Ready != nil && (member.Ready.Startup == nil || member.Ready.SessionID != role.Child) {
		return false
	}
	prefix := binding
	prefix.Conversations = seats[:last]
	return matchesWholeForkBinding(fork, prefix, false)
}

func matchesWholeForkLead(receipt snajpagentCreationReceipt, lead sessionlaunch.LeadCustody) bool {
	fork := receipt.Request.WholeFork
	if fork == nil || fork.DestinationApp != lead.Spec.Descriptor.AppStorePath ||
		!matchesWholeForkBinding(fork, lead.Binding, false) {
		return false
	}
	role := fork.role("lead")
	got, err := lead.ForkRole()
	if err != nil || role == nil || got != role.Ref {
		return false
	}
	qualified, err := supervisor.ReadNativeWholeForkMarker(fork.DestinationApp)
	return err == nil && qualified
}

func readWholeForkForCustody(scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	expectedSHA256 string,
) (*snajpagentWholeForkRequest, error) {
	if lead.Phase != sessionlaunch.ForkProved {
		return nil, nil
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || receipt.ReceiptID != lead.Spec.ReceiptID ||
		expectedSHA256 != "" && planDigest(string(raw)) != expectedSHA256 ||
		!matchesSnajpagentLeadCommitment(lead, receipt) {
		return nil, sessionlaunch.ErrHeld
	}
	return receipt.Request.WholeFork, nil
}

// Compare the accepted role to the separately retained original worker stage.
// The current Ready is allowed to be a successor of that exact child's writer.
func wholeForkMemberRole(ctx context.Context, store *inputdelivery.ManagedStore, lead sessionlaunch.LeadCustody,
	member teamruntime.SnajpagentRosterMember, first teamruntime.SnajpagentReadyMember, fork *snajpagentWholeForkRequest,
) (*snajpagentWholeForkRole, error) {
	if fork == nil {
		return nil, nil
	}
	address := member.Selection.Address
	role := fork.role(address)
	if role == nil || role.Ref.Child != first.Worker.Owner.SessionID || first.Startup == nil || !first.Startup.Valid() ||
		first.FirstInput != (sessionview.Receipt{}) || fork.DestinationApp != member.PackageRoot ||
		member.PackageRoot != lead.Spec.Descriptor.AppStorePath || first.Caller.Session.Incarnation != lead.Binding.SessionIncarnation {
		return nil, sessionlaunch.ErrHeld
	}
	row, err := store.Load(ctx, teamruntime.SnajpagentPeerStartupKey(first.Caller.Session, address))
	if err != nil {
		return nil, err
	}
	intent, proof, err := teamruntime.ReadSnajpagentPeerStartup(row, member)
	if err != nil || intent.Worker != first.WorkerRef || proof.Worker != first.Worker || proof.Anchor != *first.Startup ||
		intent.Lead.Session != first.Caller.Session || intent.Lead.Incarnation != lead.Spec.LeadIncarnation ||
		intent.Lead.Owner.SessionID != lead.Owner.SessionID {
		return nil, sessionlaunch.ErrHeld
	}
	staged, err := supervisor.ReadForkMemberRole(lead.Spec.InstanceDirectory, first.Caller.Session.Workspace, intent.Host, intent.Worker)
	if err != nil || staged != role.Ref {
		return nil, sessionlaunch.ErrHeld
	}
	return role, ctx.Err()
}

func retainedForkPageOrigin(receipt snajpagentCreationReceipt, address string) (*history.ForkPageOrigin, error) {
	if fork := receipt.Request.WholeFork; fork != nil {
		role := fork.role(address)
		if role == nil {
			return nil, sessionlaunch.ErrHeld
		}
		origin, err := history.NewForkRolePageOrigin(role.Ref, role.Seed)
		return &origin, err
	}
	if fork := receipt.Request.Fork; fork != nil && address == "lead" {
		origin, err := snajpagentForkPageOrigin(*fork)
		return &origin, err
	}
	return nil, nil
}

// The v3 seed may span multiple pages. Only the exact retained cut and
// authenticated cursors can carry its remaining ordinals.
func proveWholeForkPages(ctx context.Context, reader *history.Reader, id backend.Identity) error {
	var cursor backend.HistoryCursor
	for {
		page, err := reader.ReadPage(ctx, id, cursor)
		if err != nil {
			return err
		}
		if !page.HasOlder && page.OlderCursor == nil {
			return ctx.Err()
		}
		if !page.HasOlder || page.OlderCursor == nil || *page.OlderCursor == cursor {
			return sessionlaunch.ErrHeld
		}
		cursor = *page.OlderCursor
	}
}

func proveWholeForkArchiveIdle(ctx context.Context, writer snajpagentArchiveWriterIdle, pin snajpagentPinnedHistory) error {
	id := backend.Identity{BackendID: string(writer.ref.Backend), ScopeKey: writer.ref.Incarnation,
		ConversationID: writer.ref.NativeID, Directory: writer.worker.WorkingDirectory, Generation: writer.owner.InstanceID}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	role := writer.fork.RoleRef()
	if role != writer.continuity.ForkOrigin.Role {
		return sessionlaunch.ErrHeld
	}
	reader, err := history.NewReader(history.View{Identity: id, Conversation: writer.ref, Status: "idle",
		Watermark: pin.bound, ForkRoleSHA256: role.SHA256}, pin.source, key)
	if err != nil {
		return err
	}
	return proveWholeForkPages(ctx, reader, id)
}

// VerifyWholeForkAttach proves the ordered installed cohort before an Attach
// can use either its lead or a selected member's current terminal.
func (op *SnajpagentTeamScope) VerifyWholeForkAttach(ctx context.Context) error {
	fork, err := readWholeForkForCustody(op.config.Scope, op.Custody, "")
	if err != nil || fork == nil {
		return err
	}
	if op.Roster == nil || op.Check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return err
	}
	if err := verifyWholeForkCohort(ctx, store, op.Custody, *op.Roster, fork); err != nil {
		return err
	}
	return op.Check(ctx)
}

func verifyWholeForkCohort(ctx context.Context, store *inputdelivery.ManagedStore, lead sessionlaunch.LeadCustody,
	roster teamruntime.SnajpagentRoster, fork *snajpagentWholeForkRequest,
) error {
	if len(roster.Members)+1 != len(fork.Roles) || !matchesWholeForkBinding(fork, lead.Binding, true) {
		return sessionlaunch.ErrHeld
	}
	for i, member := range roster.Members {
		if member.Selection.Address != fork.Roles[i+1].Ref.Address {
			return sessionlaunch.ErrHeld
		}
		first, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), member)
		if err != nil {
			return err
		}
		if _, err := wholeForkMemberRole(ctx, store, lead, member, first, fork); err != nil {
			return err
		}
	}
	return ctx.Err()
}
