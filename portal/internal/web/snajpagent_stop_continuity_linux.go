package web

import (
	"context"
	"path/filepath"
	"reflect"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

// The history caller retains the exact idle pin, read authority and destination
// exclusion. A proved result can be included in that pin's existing selector.
func (s *Server) readSnajpagentHistoryStop(ctx context.Context, target stop.Target,
	continuity sessionlaunch.WriterContinuity, pinned ownerlaunch.JournalSnapshot, group string,
	state sessionview.State, read func(context.Context) error,
) (stop.Settled, error) {
	if read == nil || pinned.Owner != target.Owner || !snajpagentDirectIdle(state,
		sessionview.DirectWatermark{Sequence: pinned.Sequence, End: pinned.End, SHA256: pinned.SHA256},
		sessionview.Identity{SessionID: target.Owner.SessionID, InstanceID: target.Owner.InstanceID}) {
		return stop.Settled{}, stop.ErrHeld
	}
	return (stop.Store{Root: s.config.UserStateRoot}).ReadSettledVerified(ctx, target, func(ctx context.Context, prior stop.Intent) error {
		if prior.Target == target {
			settled := stop.Settled{OperationID: prior.OperationID, FinalIdle: prior.FinalIdle,
				GoalSetRevision: prior.Pause.Receipt.GoalSetRevision}
			if verifySnajpagentStopContinuation(ctx, settled, target, pinned, group, state, read) {
				return read(ctx)
			}
			return stop.ErrHeld
		}
		if !continuity.Through(pinned) {
			return stop.ErrHeld
		}
		return verifySnajpagentTransferredStop(ctx, continuity, target, prior, pinned.Dotdir, pinned.Executable, group, &state, read)
	})
}

func (s *Server) readSnajpagentStopIssuers(ctx context.Context, lead *snajpagentHistoryLead,
	read func(context.Context) error,
) (sessionlaunch.WriterContinuity, error) {
	scope, receipt := lead.audience.receipt, lead.audience.receiptSHA256
	controller := snajpagentCommandContinuity(scope, receipt, read, lead.checkRecovery)
	var provider SnajpagentRecoveryWriterBoundaries
	if installed := s.config.SnajpagentNew; installed != nil {
		provider = installed.RecoveryWriterBoundaries
	}
	boundaries := snajpagentCommandBoundaries(provider, scope, receipt, read)
	return readSnajpagentCommandWriterIssuers(ctx, &controller, lead.custody, nil, boundaries)
}

func (s *Server) readSnajpagentDirectStop(ctx context.Context, lead *snajpagentHistoryLead, target stop.Target,
	pin ownerlaunch.JournalSnapshot, group string, state sessionview.State, read func(context.Context) error,
) (stop.Settled, error) {
	store := stop.Store{Root: s.config.UserStateRoot}
	settled, err := store.ReadSettled(target)
	if err == nil {
		if !verifySnajpagentStopContinuation(ctx, settled, target, pin, group, state, read) {
			return stop.Settled{}, errSnajpagentDirectBeforeEffect
		}
		return settled, nil
	}
	if lead.custody.Spec.Worker.ManagedResume.Owner == (ownerlaunch.Owner{}) {
		return stop.Settled{}, err
	}
	continuity, err := s.readSnajpagentStopIssuers(ctx, lead, read)
	if err != nil {
		return stop.Settled{}, err
	}
	return s.readSnajpagentHistoryStop(ctx, target, continuity, pin, group, state, read)
}

// readSnajpagentLiveSettledStop proves a barrier through this observation.
// A missing slot takes the existing local path without another native read.
func (s *Server) readSnajpagentLiveSettledStop(ctx context.Context, lead *snajpagentHistoryLead, target stop.Target, group string,
	state sessionview.State, read func(context.Context) error,
) (settled stop.Settled, saved stop.Intent, err error) {
	settled, err = (stop.Store{Root: s.config.UserStateRoot}).ReadSettledVerified(ctx, target, func(ctx context.Context, prior stop.Intent) error {
		saved = prior
		if prior.Target != target {
			return s.verifySnajpagentPreviousStop(ctx, lead, target, prior, group, &state, read)
		}
		barrier := stop.Settled{OperationID: prior.OperationID, FinalIdle: prior.FinalIdle,
			GoalSetRevision: prior.Pause.Receipt.GoalSetRevision}
		if matchesSnajpagentDirectStop(state, barrier) && !state.Active && state.ActiveGoals.ActiveGoalCount == 0 {
			return read(ctx)
		}
		bound := snajpagentStopBound(state)
		dotdir, executable := snajpagentStopPaths(lead.custody)
		if bound.Sequence <= prior.FinalIdle.Sequence || bound.End <= prior.FinalIdle.End ||
			!verifySnajpagentStopChain(ctx, barrier, target, dotdir, executable, group, bound,
				func(live sessionview.State) bool { return matchesSnajpagentStopObservation(live, state) }, read) {
			return stop.ErrHeld
		}
		return nil
	})
	return settled, saved, err
}

func snajpagentStopBound(state sessionview.State) stop.Bound {
	return stop.Bound{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
}

func snajpagentStopPaths(lead sessionlaunch.LeadCustody) (dotdir, executable string) {
	return filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir"),
		filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
}

// Streaming may advance W after the observation. The helper still verifies
// the exact supplied bound, under the same work and settings selection.
func matchesSnajpagentStopObservation(live, observed sessionview.State) bool {
	return live.Active == observed.Active && live.ActiveTurnID == observed.ActiveTurnID &&
		live.ActiveGoals == observed.ActiveGoals && live.GoalPolicy == observed.GoalPolicy &&
		live.Provider == observed.Provider && live.Model == observed.Model && live.Effort == observed.Effort
}

func (s *Server) verifySnajpagentPreviousStop(ctx context.Context, lead *snajpagentHistoryLead, target stop.Target, prior stop.Intent,
	group string, state *sessionview.State, read func(context.Context) error,
) error {
	if err := read(ctx); err != nil {
		return err
	}
	continuity, err := s.readSnajpagentStopIssuers(ctx, lead, read)
	if err != nil {
		return err
	}
	dotdir, executable := snajpagentStopPaths(lead.custody)
	if !snajpagentLeadBindingPrefix(lead.custody.Binding, lead.originalBinding, target.Execution.Conversation) {
		return stop.ErrHeld
	}
	return verifySnajpagentTransferredStop(ctx, continuity, target, prior, dotdir, executable, group, state, read)
}

func verifySnajpagentTransferredStop(ctx context.Context, continuity sessionlaunch.WriterContinuity, target stop.Target, prior stop.Intent,
	dotdir, executable, group string, state *sessionview.State, read func(context.Context) error,
) error {
	if target.Owner != continuity.Owner ||
		prior.Target.Execution.Conversation != target.Execution.Conversation || prior.Target.OriginalRoot != target.OriginalRoot ||
		prior.Target.BindingRevision != target.BindingRevision || len(continuity.Intervals) < 2 {
		return stop.ErrHeld
	}
	latest := continuity.Intervals[len(continuity.Intervals)-1]
	if latest.Owner != target.Owner || latest.Outgoing != nil || latest.ControlGroup != group ||
		filepath.Join(latest.Supervisor.Descriptor.AppStorePath, "bin", "snajpagent") != executable {
		return stop.ErrHeld
	}
	original := continuity.Intervals[0].Binding
	if target.BindingRevision != 3 || !snajpagentLeadBindingPrefix(latest.Binding, original, target.Execution.Conversation) {
		return stop.ErrHeld
	}
	var seals []ownerlaunch.StoppedJournalSnapshot
	verified := make(map[ownerlaunch.Owner]ownerlaunch.StoppedJournalSnapshot)
	for i, interval := range continuity.Intervals[:len(continuity.Intervals)-1] {
		if len(seals) == 0 {
			if interval.Owner != prior.Target.Owner {
				continue
			}
			if !snajpagentLeadBindingPrefix(interval.Binding, original, target.Execution.Conversation) ||
				interval.Incoming != nil && !snajpagentBoundFollows(interval.Incoming.JournalSnapshot, prior.Initial) ||
				!interval.Contains(prior.FinalIdle.Sequence, 0) {
				return stop.ErrHeld
			}
		}
		if interval.Outgoing == nil || interval.Outgoing.Owner != interval.Owner ||
			interval.Outgoing.Executable != filepath.Join(interval.Supervisor.Descriptor.AppStorePath, "bin", "snajpagent") ||
			continuity.Intervals[i+1].Incoming == nil || *continuity.Intervals[i+1].Incoming != *interval.Outgoing {
			return stop.ErrHeld
		}
		seals = append(seals, *interval.Outgoing)
		verified[interval.Owner] = *interval.Outgoing
	}
	if len(seals) == 0 {
		return stop.ErrHeld
	}
	var through stop.Bound
	if state != nil {
		through = snajpagentStopBound(*state)
		if through == prior.FinalIdle && (state.Active || state.ActiveGoals.ActiveGoalCount != 0 ||
			state.ActiveGoals.GoalSetRevision != prior.Pause.Receipt.GoalSetRevision) {
			return stop.ErrHeld
		}
	}
	reader := snajpagentStopChainReader(target, dotdir, executable, group, func(live sessionview.State) bool {
		return state == nil || matchesSnajpagentStopObservation(live, *state)
	}, read)
	reader.AdmitPredecessor = func(seal ownerlaunch.StoppedJournalSnapshot) bool {
		expected, ok := verified[seal.Owner]
		return ok && expected == seal
	}
	return reader.VerifyTransferChain(ctx, target, prior.FinalIdle, seals, through)
}

// The verified custody reader supplies the ordered Add/Ready prefixes. Here
// compare their immutable lead projection and original creation identity.
func snajpagentLeadBindingPrefix(binding, original session.BackendBinding, ref agentbackend.ConversationRef) bool {
	if binding.Revision < 3 || original.Revision < 3 || len(binding.Conversations) == 0 || len(original.Conversations) == 0 {
		return false
	}
	row := session.BackendConversation{Address: "lead", Incarnation: ref.Incarnation, NativeID: ref.NativeID, State: "ready"}
	if ref.Member != row.Address || binding.Conversations[0] != row || original.Conversations[0] != row ||
		binding.Workspace != ref.Session.Workspace || binding.Slug != ref.Session.Slug ||
		binding.SessionIncarnation != ref.Session.Incarnation || binding.Backend != ref.Backend || binding.State != "ready" {
		return false
	}
	binding.Revision, original.Revision = 3, 3
	binding.Conversations, original.Conversations = nil, nil
	return reflect.DeepEqual(binding, original)
}

func snajpagentBoundFollows(from ownerlaunch.JournalSnapshot, through stop.Bound) bool {
	return through.Sequence > from.Sequence && through.End > from.End ||
		through.Sequence == from.Sequence && through.End == from.End && through.SHA256 == from.SHA256
}

func recoverSnajpagentHistoricalDelivery(ctx context.Context, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, row inputdelivery.ManagedAttempt, issuer ownerlaunch.Owner, read func(context.Context) error,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	if err := read(ctx); err != nil {
		return held, err
	}
	controller := snajpagentCommandContinuity(lead.audience.receipt, lead.audience.receiptSHA256, read, lead.checkRecovery)
	continuity, err := controller.ReadWriterContinuity(ctx, lead.custody, nil)
	if err != nil || continuity.Owner != lead.custody.Owner {
		return held, sessionlaunch.ErrHeld
	}
	return readSnajpagentSealedDelivery(ctx, continuity, lead.originalBinding, lead.audience.handle.Conversation, store, row, issuer, read)
}

// The browser key and typed payload have already matched. The old writer's
// terminal ledger entry stays read-only and no socket participates.
func readSnajpagentSealedDelivery(ctx context.Context, continuity sessionlaunch.WriterContinuity, original session.BackendBinding,
	ref agentbackend.ConversationRef, store *inputdelivery.ManagedStore, row inputdelivery.ManagedAttempt,
	issuer ownerlaunch.Owner, read func(context.Context) error,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	if row.Validate(ref.Session.Workspace) != nil || row.Claim == nil || row.Retired || !row.InputIssued ||
		row.Key.Kind != inputdelivery.ManagedDirect && row.Key.Kind != inputdelivery.ManagedComposer ||
		row.Key.Session != ref.Session || row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation ||
		original.Revision != 3 || row.Intent.BindingRevision != original.Revision || issuer.SessionID != ref.NativeID ||
		row.Claim.SessionID != issuer.SessionID || row.Claim.InstanceID != issuer.InstanceID ||
		row.InputProof.State != inputdelivery.ManagedProofAccepted && row.InputProof.State != inputdelivery.ManagedProofRefused {
		return held, sessionlaunch.ErrConflict
	}
	indexed, err := store.Claimed(ctx, *row.Claim)
	if err != nil || !reflect.DeepEqual(indexed, row) || !snajpagentHistoricalDeliveryInterval(continuity, original, ref, row, issuer) {
		return held, sessionlaunch.ErrHeld
	}
	if err := read(ctx); err != nil {
		return held, err
	}
	return snajpagentComposerResult(row, row.InputProof), nil
}

func snajpagentHistoricalDeliveryInterval(continuity sessionlaunch.WriterContinuity, original session.BackendBinding,
	ref agentbackend.ConversationRef, row inputdelivery.ManagedAttempt, issuer ownerlaunch.Owner,
) bool {
	interval, ok := continuity.Issuer(issuer)
	if !ok || issuer == continuity.Owner || interval.Outgoing == nil || interval.Outgoing.Owner != issuer ||
		!snajpagentLeadBindingPrefix(interval.Binding, original, ref) {
		return false
	}
	frontier := stop.Bound(row.Intent.Frontier)
	if !snajpagentBoundFollows(ownerlaunch.JournalSnapshot{Sequence: frontier.Sequence, End: frontier.End, SHA256: frontier.SHA256},
		stop.Bound{Sequence: interval.Outgoing.Sequence, End: interval.Outgoing.End, SHA256: interval.Outgoing.SHA256}) ||
		interval.Incoming != nil && !snajpagentBoundFollows(interval.Incoming.JournalSnapshot, frontier) {
		return false
	}
	proof := row.InputProof
	return proof.State == inputdelivery.ManagedProofRefused ||
		proof.State == inputdelivery.ManagedProofAccepted && proof.Sequence > frontier.Sequence && interval.Contains(proof.Sequence, 0)
}
