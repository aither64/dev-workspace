//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

var errSnajpagentRestartDrain = errors.New("SV/1 drain reservation unproved")

type snajpagentRestartCohort struct {
	lead  sessionlaunch.LeadCustody
	seats []snajpagentRestartSeat
	drain []snajpagentRestartDrainSeat
	relay snajpagentRestartRelay
}

type snajpagentRestartDrainSeat struct {
	reservation *sessionview.UpdateDrain
	checkPeer   func(context.Context) error
}

func (s *Server) captureSnajpagentRestartCohort(ctx context.Context, op lifecycleOperation, cohort *snajpagentRestartCohort) error {
	return s.withSnajpagentUpdate(ctx, op.Slug, op.Options.JournalID, op.Options.TargetID,
		func(a *snajpagentColdAdmission, _ SnajpagentArchivePreflightOptions, host *hostcontroller.Controller, target string, _ func()) error {
			current, found, err := readSnajpagentUpdateReceipt(a.scope)
			if err != nil || !found || op.Phase != "starting" || !sameRunningSnajpagentRestart(current, op) {
				return errors.Join(sessionlaunch.ErrConflict, err)
			}
			lead, err := a.openLead(ctx, a.original.Binding, false)
			if err != nil {
				return err
			}
			boot, source := s.snajpagentRecoveryBoot(), lead.Spec.Descriptor.AppStorePath
			if a.roster != nil && (a.roster.RoomIRC == nil || a.roster.RoomIRC.State != "enabled") ||
				snajpagentUpdateTargetID(a, lead, a.roster, target) != op.Options.TargetID ||
				lead.Running.BootID != boot || s.checkSnajpagentGracefulRestart(ctx, source, target) != nil {
				return sessionlaunch.ErrConflict
			}
			var verifier string
			if a.roster != nil {
				verifier, err = s.openSnajpagentUpdateRoomVerifier(ctx, source, target)
				if err != nil {
					return err
				}
			}
			if err := s.checkSnajpagentUpdateIntake(ctx, a, lead); err != nil {
				return err
			}
			if err := proveSnajpagentRestartLive(ctx, a, lead, host); err != nil {
				return err
			}
			seats, err := readSnajpagentRestartSeats(ctx, a, lead, s.config.SnajpagentNew.deliveryStoreVersion())
			if err != nil {
				return err
			}
			if err := a.check(ctx); err != nil {
				return err
			}
			checkState, closeEnrollment, err := s.openSnajpagentRestartStateCheck(ctx, a, lead, seats)
			if err != nil {
				return err
			}
			defer closeEnrollment()
			nativeID := (supervisor.ManagedResumeProjection{UpdateOperationID: op.Options.JournalID}).NativeUpdateOperationID()
			executable := filepath.Join(source, "bin", "snajpagent")
			// Only an idle Full peer on this qualified pair can use the
			// Room relay proof. Each observation owns one array slot.
			before := make([]sessionview.DirectWatermark, len(seats))
			capture := func(ctx context.Context, i int, client *sessionview.Client, state sessionview.State, route *stop.RoomCloseRoute) error {
				if err := checkState(ctx, i, client, state, route); err != nil {
					return err
				}
				if a.roster == nil || len(s.config.SnajpagentNew.UpdateSources) == 0 {
					return ctx.Err()
				}
				if i > 0 {
					if snajpagentRestartSnapshotResult(proveSnajpagentRestartQuiescence(ctx, client, state), true) == nil {
						before[i] = sessionview.DirectWatermark(snajpagentStopBound(state))
					}
				} else if lead.Spec.Worker.FixedPrimarySelection && !state.Active && state.ActiveTurnID == "" &&
					state.ActiveGoals.ActiveGoalCount == 0 && proveSnajpagentRestartQuiescence(ctx, client, state) == sessionview.ErrSnapshotBusy {
					// A legacy lead keeps reporting busy until the next turn. Prove
					// the terminal failure before reserving this exact owner.
					cut, current, err := ownerlaunch.SnapshotLiveTransferJournal(ctx, seats[i].dotdir, executable, seats[i].Owner, lead.Supervisor.ControlGroup)
					if err == nil && snajpagentStopBound(current) == snajpagentStopBound(state) &&
						stop.VerifyFailedCompactEOF(ctx, cut, verifier) == nil {
						before[i] = sessionview.DirectWatermark(snajpagentStopBound(state))
					}
				}
				return ctx.Err()
			}
			drain, err := reserveSnajpagentRestartCohort(ctx, seats, nativeID, capture, func(ctx context.Context, seat snajpagentRestartSeat) (*sessionview.Client, func(context.Context) error, error) {
				return ownerlaunch.ConnectView(ctx, seat.dotdir, executable, seat.Owner, lead.Supervisor.ControlGroup)
			})
			if err != nil {
				return err
			}
			captured := snajpagentRestartCohort{lead: lead, seats: seats, drain: drain, relay: make(snajpagentRestartRelay)}
			for i, cut := range before {
				if i == 0 && cut.Sequence != 0 {
					captured.relay[seats[i].Owner] = &snajpagentRelayPeer{failedCompact: true, idle: cut}
				} else if cut.Sequence != 0 {
					captured.relay[seats[i].Owner] = &snajpagentRelayPeer{address: a.roster.Members[i-1].Selection.Address, idle: cut}
				}
			}
			if err := a.check(ctx); err != nil {
				captured.close()
				if len(drain) != 0 {
					return errors.Join(errSnajpagentRestartDrain, err)
				}
				return err
			}
			*cohort = captured
			return nil
		})
}

// Collect the capability of every attested owner before reserving any seat.
// Every owner must support a live reservation and the passive Queue proof.
func reserveSnajpagentRestartCohort(ctx context.Context, seats []snajpagentRestartSeat, operationID string, checkState snajpagentRestartStateCheck,
	connect func(context.Context, snajpagentRestartSeat) (*sessionview.Client, func(context.Context) error, error),
) ([]snajpagentRestartDrainSeat, error) {
	clients := make([]*sessionview.Client, len(seats))
	drain := make([]snajpagentRestartDrainSeat, len(seats))
	retained := false
	defer func() {
		if !retained {
			for _, client := range clients {
				if client != nil {
					_ = client.Close()
				}
			}
		}
	}()
	if err := parallelSnajpagentRestartDrain(ctx, len(seats), func(i int) error {
		client, peer, err := connect(ctx, seats[i])
		if err != nil {
			return err
		}
		clients[i], drain[i].checkPeer = client, peer
		return observeSnajpagentRestartView(ctx, client, peer, false, false, nil, func(state sessionview.State) error {
			if checkState == nil {
				return nil
			}
			return checkState(ctx, i, client, state, nil)
		})
	}); err != nil {
		return nil, err
	}
	if len(clients) == 0 {
		return nil, sessionlaunch.ErrHeld
	}
	if err := parallelSnajpagentRestartDrain(ctx, len(seats), func(i int) error {
		reservation, err := clients[i].ReserveUpdateDrain(ctx, operationID)
		if err != nil {
			return err
		}
		drain[i].reservation = reservation
		return drain[i].checkPeer(ctx)
	}); err != nil {
		return nil, errors.Join(errSnajpagentRestartDrain, err)
	}
	retained = true
	return drain, nil
}

func (c *snajpagentRestartCohort) matches(lead sessionlaunch.LeadCustody, seats []snajpagentRestartSeat) bool {
	return len(c.seats) != 0 && c.lead.Running.InvocationRef == lead.Running.InvocationRef &&
		c.lead.Spec.Descriptor.AppStorePath == lead.Spec.Descriptor.AppStorePath &&
		c.lead.Supervisor.ControlGroup == lead.Supervisor.ControlGroup && slices.Equal(c.seats, seats)
}

func (c *snajpagentRestartCohort) matchesCuts(cuts []ownerlaunch.StoppedJournalSnapshot) bool {
	if len(cuts) != len(c.seats) {
		return false
	}
	executable := filepath.Join(c.lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	for i, cut := range cuts {
		if cut.Owner != c.seats[i].Owner || cut.Dotdir != c.seats[i].dotdir || cut.Executable != executable {
			return false
		}
	}
	return true
}

func (c *snajpagentRestartCohort) checkDrain(ctx context.Context) error {
	if len(c.drain) == 0 || len(c.drain) != len(c.seats) {
		return errSnajpagentRestartDrain
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := parallelSnajpagentRestartDrain(probe, len(c.drain), func(i int) error {
		seat := c.drain[i]
		if err := seat.checkPeer(probe); err != nil {
			return err
		}
		if err := seat.reservation.Check(probe); err != nil {
			return err
		}
		return seat.checkPeer(probe)
	}); err != nil {
		return errors.Join(errSnajpagentRestartDrain, err)
	}
	return nil
}

func (c *snajpagentRestartCohort) close() {
	for _, seat := range c.drain {
		_ = seat.reservation.Close()
	}
	c.drain = nil
}

func parallelSnajpagentRestartDrain(ctx context.Context, count int, run func(int) error) error {
	results := make(chan error, count)
	for i := range count {
		go func() { results <- run(i) }()
	}
	var result error
	for range count {
		result = errors.Join(result, <-results)
	}
	return errors.Join(result, ctx.Err())
}
