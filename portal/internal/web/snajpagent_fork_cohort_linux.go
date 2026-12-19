//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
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
	var full snajpagentForkFullObservation
	var group string
	if op.Roster == nil {
		group, err = verifySnajpagentHistoryOwner(ctx, s.snajpagentHistory.services.protected.host, custody)
	} else {
		full, err = openSnajpagentForkFullObservation(ctx, op.config.HostStateRoot, installed.HostHelper, custody)
		group = full.fresh.ControlGroup
	}
	if err != nil {
		return nil, wholeForkHold("source-host", err)
	}
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	for i := range cohort.seats {
		seat := &cohort.seats[i]
		dotdir := op.leadCaller().Identity.Directory
		if seat.ref.Member != "lead" {
			proof, err := full.verifyMember(ctx, op, seat.ref.Member)
			if err != nil || proof.Startup == nil || proof.Worker.PreviousOwner != (ownerlaunch.Owner{}) || snajpagentMemberDirectRef(proof) != seat.ref {
				return nil, wholeForkHold("source-member", errors.Join(err, sessionlaunch.ErrHeld))
			}
			seat.member, seat.owner, seat.initial, seat.startup = proof, proof.Worker.Owner, proof.FirstInput, proof.Startup
			dotdir = proof.Caller.Identity.Directory
		}
		pin, state, err := ownerlaunch.PinJournalWithState(ctx, dotdir, executable, seat.owner, group)
		if err != nil {
			return nil, wholeForkHold("source-journal-pin", err)
		}
		seat.pin, seat.state = pin, state
	}
	// With the enabled Full Room, each member was just authenticated under
	// these same locks. Authenticate Room Status at the common cut and
	// compare the durable proofs and idle states without a second live pass.
	var initial *snajpagentForkFullObservation
	if op.Roster != nil && op.Roster.RoomIRC != nil && op.Roster.RoomIRC.State == "enabled" {
		initial = &full
	}
	if err := cohort.recheckCut(ctx, lead, op, installed.HostHelper, check, initial); err != nil {
		return nil, err
	}
	return cohort, nil
}

func (c *snajpagentForkCohort) recheck(ctx context.Context, lead *snajpagentHistoryLead,
	op *SnajpagentTeamScope, helper string, check func(context.Context) error,
) error {
	return c.recheckCut(ctx, lead, op, helper, check, nil)
}

func (c *snajpagentForkCohort) recheckCut(ctx context.Context, lead *snajpagentHistoryLead,
	op *SnajpagentTeamScope, helper string, check func(context.Context) error, initial *snajpagentForkFullObservation,
) error {
	if check(ctx) != nil || op.Check(ctx) != nil {
		return wholeForkHold("source-authority", errors.Join(ctx.Err(), sessionlaunch.ErrHeld))
	}
	current, err := lead.reopen(ctx, lead.audience.receipt)
	if err != nil || !reflect.DeepEqual(current, lead.custody) {
		return wholeForkHold("source-lead", errors.Join(err, sessionlaunch.ErrHeld))
	}
	verifyMember := op.currentReadyMember
	if op.Roster != nil {
		full := initial
		if full == nil {
			fresh, err := openSnajpagentForkFullObservation(ctx, op.config.HostStateRoot, helper, current)
			if err != nil {
				return wholeForkHold("source-host", err)
			}
			full = &fresh
			verifyMember = func(ctx context.Context, address string) (teamruntime.SnajpagentReadyMember, error) {
				return fresh.verifyMember(ctx, op, address)
			}
		}
		if err := full.verifyRoom(ctx, current, op.Roster); err != nil {
			return wholeForkHold("source-room", err)
		}
	}
	for i := range c.seats {
		seat := &c.seats[i]
		if seat.ref.Member != "lead" {
			member, err := verifyMember(ctx, seat.ref.Member)
			if err != nil || !reflect.DeepEqual(member, seat.member) {
				return wholeForkHold("source-member", errors.Join(err, sessionlaunch.ErrHeld))
			}
		}
		state, err := seat.pin.RecheckState(ctx)
		if err != nil || !seat.matchesState(state) {
			return wholeForkHold("source-journal-cut", errors.Join(err, sessionlaunch.ErrHeld))
		}
	}
	return wholeForkHold("source-authority", check(ctx))
}

// A single Full proof pass shares its fresh lead host observation. The Room
// and each member use a separately authenticated passive socket exchange.
// A new pass opens a new observation, including within receipt policy checks.
type snajpagentForkFullHost interface {
	snajpagentRoomObserver
	snajpagentReadyMemberObserver
}

type snajpagentForkFullObservation struct {
	host  snajpagentForkFullHost
	fresh hostcontroller.HostObservation
	ready supervisor.Observation
}

func openSnajpagentForkFullObservation(ctx context.Context, root, helper string,
	lead sessionlaunch.LeadCustody,
) (snajpagentForkFullObservation, error) {
	host, err := hostcontroller.New(root, helper)
	if err != nil {
		return snajpagentForkFullObservation{}, err
	}
	return observeSnajpagentForkFull(ctx, host, lead)
}

func observeSnajpagentForkFull(ctx context.Context, host snajpagentForkFullHost,
	lead sessionlaunch.LeadCustody,
) (snajpagentForkFullObservation, error) {
	fresh, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, lead)
	if err != nil {
		return snajpagentForkFullObservation{}, errors.Join(ctx.Err(), err)
	}
	return snajpagentForkFullObservation{host: host, fresh: fresh, ready: ready}, nil
}

func (o snajpagentForkFullObservation) verifyRoom(ctx context.Context, lead sessionlaunch.LeadCustody,
	roster *teamruntime.SnajpagentRoster,
) error {
	if roster.RoomIRC == nil {
		return nil
	}
	room := *roster.RoomIRC
	if room.State != "enabled" || room.RosterRevision != roster.Revision {
		return sessionlaunch.ErrHeld
	}
	return exchangeObservedSnajpagentIRCRoom(ctx, o.host, lead, o.fresh, o.ready, room, true)
}

func (o snajpagentForkFullObservation) verifyMember(ctx context.Context, op *SnajpagentTeamScope,
	address string,
) (teamruntime.SnajpagentReadyMember, error) {
	return op.verifyReadyMemberObserved(ctx, address, o.host, o.fresh, o.ready)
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
