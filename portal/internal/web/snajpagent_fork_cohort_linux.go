//go:build linux

package web

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentForkSeat struct {
	ref       agentbackend.ConversationRef
	owner     ownerlaunch.Owner
	initial   sessionview.Receipt
	startup   *sessionview.StartupAnchor
	member    teamruntime.SnajpagentReadyMember
	selection teamruntime.MemberSpec
	state     sessionview.State
	pin       *ownerlaunch.JournalPin
}

type snajpagentForkCohort struct {
	seats   []snajpagentForkSeat
	unlocks []func()
}

func (c *snajpagentForkCohort) close() {
	for i := len(c.seats) - 1; i >= 0; i-- {
		if pin := c.seats[i].pin; pin != nil {
			pin.Close()
		}
	}
	for i := len(c.unlocks) - 1; i >= 0; i-- {
		c.unlocks[i]()
	}
	c.seats, c.unlocks = nil, nil
}

// The caller retains the source transition, runtime and Team scopes. Acquire
// conversation exclusion in address order and pin each original owner before
// verifying the complete cohort at the first common cut.
func (s *Server) pinSnajpagentForkCohort(ctx context.Context, lead *snajpagentHistoryLead,
	op *SnajpagentTeamScope, check func(context.Context) error,
) (_ *snajpagentForkCohort, err error) {
	request := lead.receipt.Request
	custody := lead.custody
	if check == nil || check(ctx) != nil || op.Check(ctx) != nil ||
		!reflect.DeepEqual(op.Custody, custody) || request.Kind != "new" || request.Fork != nil || request.Plan != nil ||
		custody.Phase != sessionlaunch.InputProved || !custody.Spec.Worker.ManagedResume.IsZero() ||
		request.InitialInput.Text == "" || len(request.InitialInput.AttachmentIDs) != 0 || request.InitialInput.PrivateInputSHA256 != "" {
		return nil, sessionlaunch.ErrHeld
	}
	ref := lead.audience.handle.Conversation
	cohort := &snajpagentForkCohort{seats: []snajpagentForkSeat{{ref: ref, owner: custody.Owner, initial: custody.Input}}}
	defer func() {
		if err != nil {
			cohort.close()
		}
	}()
	if op.Roster != nil {
		members := slices.Clone(op.Roster.Members)
		slices.SortFunc(members, func(a, b teamruntime.SnajpagentRosterMember) int {
			return strings.Compare(a.Selection.Address, b.Selection.Address)
		})
		for _, member := range members {
			if member.Ready == nil {
				return nil, sessionlaunch.ErrHeld
			}
			memberRef := ref
			memberRef.Member, memberRef.Incarnation, memberRef.NativeID = member.Selection.Address, member.Incarnation, member.Ready.SessionID
			cohort.seats = append(cohort.seats, snajpagentForkSeat{ref: memberRef, selection: member.Selection})
		}
	}
	for _, seat := range cohort.seats {
		unlock, err := s.lockSnajpagentDeliveryConversation(ctx, seat.ref, true)
		if err != nil {
			return nil, err
		}
		cohort.unlocks = append(cohort.unlocks, unlock)
	}
	installed := s.config.SnajpagentNew
	if installed == nil {
		return nil, sessionlaunch.ErrHeld
	}
	group, err := verifySnajpagentHistoryOwner(ctx, s.snajpagentHistory.services.protected.host, custody)
	if err != nil {
		return nil, err
	}
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	for i := range cohort.seats {
		seat := &cohort.seats[i]
		dotdir := op.leadCaller().Identity.Directory
		if seat.ref.Member != "lead" {
			proof, err := op.VerifyReadyMember(ctx, seat.ref.Member, installed.HostHelper)
			if err != nil || proof.Startup == nil || proof.Worker.PreviousOwner != (ownerlaunch.Owner{}) || snajpagentMemberDirectRef(proof) != seat.ref {
				return nil, sessionlaunch.ErrHeld
			}
			seat.member, seat.owner, seat.initial, seat.startup = proof, proof.Worker.Owner, proof.FirstInput, proof.Startup
			dotdir = proof.Caller.Identity.Directory
		}
		pin, state, err := ownerlaunch.PinJournalWithState(ctx, dotdir, executable, seat.owner, group)
		if err != nil {
			return nil, err
		}
		seat.pin, seat.state = pin, state
	}
	if err := cohort.recheck(ctx, lead, op, installed.HostHelper, check); err != nil {
		return nil, err
	}
	return cohort, nil
}

func (c *snajpagentForkCohort) recheck(ctx context.Context, lead *snajpagentHistoryLead,
	op *SnajpagentTeamScope, helper string, check func(context.Context) error,
) error {
	if check(ctx) != nil || op.Check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	current, err := lead.reopen(ctx, lead.audience.receipt)
	if err != nil || !reflect.DeepEqual(current, lead.custody) {
		return sessionlaunch.ErrHeld
	}
	if op.Roster != nil && op.Roster.RoomIRC != nil {
		room := op.Roster.RoomIRC
		if room.State != "enabled" || room.RosterRevision != op.Roster.Revision ||
			exchangeSnajpagentIRCRoom(ctx, op.config, helper, current, *room, true) != nil {
			return sessionlaunch.ErrHeld
		}
	}
	for i := range c.seats {
		seat := &c.seats[i]
		if seat.ref.Member != "lead" {
			member, err := op.VerifyReadyMember(ctx, seat.ref.Member, helper)
			if err != nil || !reflect.DeepEqual(member, seat.member) {
				return sessionlaunch.ErrHeld
			}
		}
		state, err := seat.pin.RecheckState(ctx)
		if err != nil || !seat.matchesState(state) {
			return sessionlaunch.ErrHeld
		}
	}
	return check(ctx)
}

func (seat *snajpagentForkSeat) matchesState(state sessionview.State) bool {
	if !reflect.DeepEqual(state, seat.state) || state.Active || state.ActiveTurnID != "" ||
		state.Provider == "" || state.Model == "" || state.Effort == "" {
		return false
	}
	if seat.startup != nil {
		bound := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
		return seat.initial == (sessionview.Receipt{}) && state.Startup == *seat.startup && seat.startup.Matches(bound)
	}
	return state.Startup == (sessionview.StartupAnchor{}) && snajpagentNativeID.MatchString(seat.initial.RequestID) &&
		snajpagentCommittedInput(seat.initial, seat.initial.RequestID) && seat.initial.Sequence <= state.Sequence
}
