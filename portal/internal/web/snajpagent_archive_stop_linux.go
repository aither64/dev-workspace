package web

import (
	"context"
	"errors"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

func archiveStopTarget(ref agentbackend.ConversationRef, owner ownerlaunch.Owner) stop.Target {
	return stop.Target{Execution: agentbackend.ExecutionHandle{Conversation: ref, Generation: owner.InstanceID},
		OriginalRoot: owner.SessionID, BindingRevision: 3, Owner: owner}
}

// Recheck a retained Stop as a barrier at the sealed idle cut. The exact
// stopped invocation must already have been proved by the lifecycle owner.
func readArchivedSnajpagentStop(ctx context.Context, stateRoot string, ref agentbackend.ConversationRef,
	final ownerlaunch.StoppedJournalSnapshot, continuity sessionlaunch.WriterContinuity, check func(context.Context) error,
	open stop.SettledReader,
) (stop.Settled, error) {
	store := stop.Store{Root: stateRoot}
	target := archiveStopTarget(ref, final.Owner)
	return store.ReadSettledVerified(ctx, target, func(ctx context.Context, prior stop.Intent) error {
		return verifyArchivedSnajpagentStop(ctx, target, prior, final, continuity, check, open)
	})
}

func verifyArchivedSnajpagentStop(ctx context.Context, target stop.Target, prior stop.Intent,
	final ownerlaunch.StoppedJournalSnapshot, continuity sessionlaunch.WriterContinuity, check func(context.Context) error,
	open stop.SettledReader,
) error {
	if check == nil || continuity.Owner != final.Owner ||
		prior.Target != archiveStopTarget(target.Execution.Conversation, prior.Target.Owner) {
		return sessionlaunch.ErrHeld
	}
	issuer, ok := continuity.Issuer(prior.Target.Owner)
	if !ok || issuer.Outgoing == nil || !issuer.Contains(prior.FinalIdle.Sequence, 0) ||
		!issuer.ContainsFrontier(sessionview.DirectWatermark(prior.Initial)) ||
		!issuer.ContainsFrontier(sessionview.DirectWatermark(prior.FinalIdle)) {
		return sessionlaunch.ErrHeld
	}
	pin, err := ownerlaunch.OpenStoppedJournal(ctx, final, func(ctx context.Context, want ownerlaunch.StoppedJournalSnapshot) error {
		if want != final {
			return sessionlaunch.ErrHeld
		}
		return check(ctx)
	})
	if err != nil {
		return err
	}
	defer pin.Close()
	end := stop.Bound{Sequence: final.Sequence, End: final.End, SHA256: final.SHA256}
	reader := stop.EvidenceReader{
		Admit: func(ctx context.Context, selection stop.Target) (stop.EvidenceSource, error) {
			if selection != target || pin.Recheck(ctx) != nil {
				return stop.EvidenceSource{}, sessionlaunch.ErrHeld
			}
			dir, journal, err := pin.EvidenceFiles()
			return stop.EvidenceSource{Target: target, Directory: dir, Journal: journal, Dotdir: final.Dotdir,
				Executable: final.Executable, StoppedThrough: end, Recheck: pin.Recheck}, err
		},
		VerifyHelper: func(ctx context.Context, executable string) error {
			if executable != final.Executable {
				return sessionlaunch.ErrHeld
			}
			return check(ctx)
		},
	}
	from := prior.FinalIdle
	if prior.Target == target && *issuer.Outgoing == final {
		return reader.VerifySettledChain(ctx, target, prior.OperationID, from, end, open, nil)
	}
	verify := false
	for _, interval := range continuity.Intervals {
		verify = verify || interval.Owner == issuer.Owner
		if !verify {
			continue
		}
		if interval.Outgoing == nil {
			return sessionlaunch.ErrHeld
		}
		cut := interval.Outgoing
		through := stop.Bound{Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256}
		if from != through {
			if err := reader.VerifyChain(ctx, target, from, through); err != nil {
				return err
			}
		}
		from = through
	}
	if from != end {
		return sessionlaunch.ErrHeld
	}
	// A repeated seal can leave every interval empty after the Stop.
	if from == prior.FinalIdle {
		return reader.VerifyChain(ctx, target, from, end)
	}
	return errors.Join(pin.Recheck(ctx), check(ctx))
}
