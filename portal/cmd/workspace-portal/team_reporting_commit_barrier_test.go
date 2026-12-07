//go:build live_switch_integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/aither64/codex-web/codex"
)

const nativeReportingCommitEventLimit = 256

type nativeReportingCommitEvent struct {
	kind                 codex.ObserverEventKind
	generation, sequence uint64
	thread, revision     string
	status, reason       string
}

type nativeReportingCommitArm struct {
	generation, sequence uint64
	thread, revision     string
}

type nativeReportingRevisionAcknowledgement struct {
	thread, revision string
}

// nativeReportingCommitBarrier observes only native publication boundaries. It
// never subscribes, resumes, or mutates read state; the ordinary fixture client
// remains the sole owner of submissions and the one final cold history proof.
type nativeReportingCommitBarrier struct {
	client *codex.Client

	mu                       sync.Mutex
	events                   []nativeReportingCommitEvent
	notify                   chan struct{}
	waiting                  chan nativeReportingCommitArm
	generation               uint64
	invalid                  error
	revisionAcknowledgements chan<- nativeReportingRevisionAcknowledgement
}

func newNativeReportingCommitBarrier(ctx context.Context, socket string) (*nativeReportingCommitBarrier, error) {
	barrier := &nativeReportingCommitBarrier{notify: make(chan struct{}, 1), waiting: make(chan nativeReportingCommitArm, 8)}
	barrier.client = codex.NewWithOptions(socket, codex.ClientOptions{
		ClientInfo: codex.ClientInfo{
			Name: "dev-workspace-native-reporting-commit-observer", Title: "Native reporting commit observer", Version: "0.1.0",
		},
		ObserverOnly:        true,
		AllowImplicitResume: func(string) bool { return false },
		ObserveEvent:        barrier.observe,
	})
	if err := barrier.client.Ensure(ctx); err != nil {
		barrier.client.Close()
		return nil, fmt.Errorf("initialize commit observer: %w", err)
	}
	generation, ready := barrier.client.ObserverGeneration()
	if generation == 0 || !ready {
		barrier.client.Close()
		return nil, errors.New("commit observer has no ready generation")
	}
	barrier.mu.Lock()
	barrier.generation = generation
	barrier.mu.Unlock()
	return barrier, nil
}

func (b *nativeReportingCommitBarrier) observe(event codex.ObserverEvent) {
	observed := nativeReportingCommitEvent{
		kind: event.Kind, generation: event.Generation, sequence: event.Sequence,
		thread: event.ThreadID, reason: event.Reason,
	}
	if event.Kind == codex.ObserverNotification {
		switch event.Method {
		case "thread/readState/changed":
			var params struct {
				ThreadID  string `json:"threadId"`
				ReadState struct {
					Revision string `json:"revision"`
				} `json:"readState"`
			}
			if json.Unmarshal(event.Params, &params) != nil || params.ThreadID == "" ||
				(event.ThreadID != "" && event.ThreadID != params.ThreadID) || params.ReadState.Revision == "" {
				observed.kind, observed.reason = codex.ObserverInvalid, "invalid-read-state"
			} else {
				observed.thread, observed.revision = params.ThreadID, params.ReadState.Revision
			}
		case "thread/status/changed":
			var params struct {
				ThreadID string `json:"threadId"`
				Status   struct {
					Type string `json:"type"`
				} `json:"status"`
			}
			if json.Unmarshal(event.Params, &params) != nil || params.ThreadID == "" ||
				(event.ThreadID != "" && event.ThreadID != params.ThreadID) || params.Status.Type == "" {
				observed.kind, observed.reason = codex.ObserverInvalid, "invalid-thread-status"
			} else {
				observed.thread, observed.status = params.ThreadID, params.Status.Type
			}
		default:
			return
		}
	} else if event.Kind != codex.ObserverConnected && event.Kind != codex.ObserverDisconnected &&
		event.Kind != codex.ObserverClosed && event.Kind != codex.ObserverInvalid {
		return
	}

	b.mu.Lock()
	if len(b.events) >= nativeReportingCommitEventLimit {
		if b.invalid == nil {
			b.invalid = errors.New("commit observer event bound exceeded")
		}
	} else {
		b.events = append(b.events, observed)
		if observed.kind == codex.ObserverInvalid && b.invalid == nil {
			b.invalid = fmt.Errorf("commit observer invalidated: %s", observed.reason)
		}
	}
	acknowledgements := b.revisionAcknowledgements
	b.mu.Unlock()
	if observed.kind == codex.ObserverNotification && observed.revision != "" && acknowledgements != nil {
		// The fake transport provisions one slot per bounded observer event, so
		// this cannot block while acknowledging that ObserveEvent consumed it.
		acknowledgements <- nativeReportingRevisionAcknowledgement{
			thread: observed.thread, revision: observed.revision,
		}
	}
	select {
	case b.notify <- struct{}{}:
	default:
	}
}

func (b *nativeReportingCommitBarrier) acknowledgeRevisions(ch chan<- nativeReportingRevisionAcknowledgement) error {
	if ch == nil || cap(ch) < nativeReportingCommitEventLimit {
		return errors.New("commit observer revision acknowledgement channel is not bounded")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.revisionAcknowledgements != nil {
		return errors.New("commit observer revision acknowledgements are already configured")
	}
	b.revisionAcknowledgements = ch
	return nil
}

func (b *nativeReportingCommitBarrier) arm(thread string) (nativeReportingCommitArm, error) {
	if thread == "" {
		return nativeReportingCommitArm{}, errors.New("commit barrier requires a thread")
	}
	generation, ready := b.client.ObserverGeneration()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.invalid != nil {
		return nativeReportingCommitArm{}, b.invalid
	}
	if !ready || generation == 0 || generation != b.generation {
		return nativeReportingCommitArm{}, errors.New("commit observer generation changed before arm")
	}
	arm := nativeReportingCommitArm{generation: generation, thread: thread}
	for _, event := range b.events {
		if event.generation != generation {
			continue
		}
		if event.sequence > arm.sequence {
			arm.sequence = event.sequence
		}
		if event.thread == thread && event.revision != "" {
			arm.revision = event.revision
		}
	}
	return arm, nil
}

func (b *nativeReportingCommitBarrier) awaitCommittedTurn(
	ctx context.Context,
	ordinary *codex.Client,
	arm nativeReportingCommitArm,
	targetTurn, text, clientID string,
	receipt *codex.SendReceipt,
	expectedGlobalTextCount int,
) error {
	if ordinary == nil || arm.thread == "" || arm.generation == 0 || targetTurn == "" || text == "" {
		return errors.New("commit barrier received incomplete turn identity")
	}
	select {
	case b.waiting <- arm:
	default:
	}
	readStateSequence := uint64(0)
	for {
		b.mu.Lock()
		invalid := b.invalid
		committed := false
		for _, event := range b.events {
			if event.sequence <= arm.sequence {
				continue
			}
			if event.generation != arm.generation || event.kind == codex.ObserverDisconnected ||
				event.kind == codex.ObserverClosed || event.kind == codex.ObserverInvalid {
				invalid = errors.New("commit observer coverage changed while waiting for turn")
				break
			}
			if readStateSequence == 0 && event.kind == codex.ObserverNotification && event.thread == arm.thread &&
				event.revision != "" && event.revision != arm.revision {
				readStateSequence = event.sequence
				continue
			}
			if readStateSequence != 0 && event.kind == codex.ObserverNotification && event.thread == arm.thread &&
				event.status == "idle" && event.sequence > readStateSequence {
				committed = true
				break
			}
		}
		b.mu.Unlock()
		if invalid != nil {
			return invalid
		}
		if committed {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.notify:
		}
	}
	if generation, ready := b.client.ObserverGeneration(); !ready || generation != arm.generation {
		return errors.New("commit observer generation changed before history proof")
	}
	state, err := ordinary.ReadTurnState(ctx, arm.thread)
	if err != nil {
		return fmt.Errorf("read exact committed turn state: %w", err)
	}
	if state.ThreadID != arm.thread || state.Status != "idle" || state.LatestTurnID != targetTurn || state.LatestTurnStatus != "completed" || state.TerminalFailure != nil {
		return fmt.Errorf("committed turn state = %+v, want idle completed turn %s", state, targetTurn)
	}
	transcript, err := ordinary.ReadThread(ctx, arm.thread)
	if err != nil {
		return fmt.Errorf("read exact committed turn history: %w", err)
	}
	if transcript.ThreadID != arm.thread || transcript.Status != "idle" || transcript.LatestTurnID != targetTurn {
		return fmt.Errorf("committed transcript identity = %+v, want thread %s turn %s", transcript, arm.thread, targetTurn)
	}
	textCount, clientCount, targetCount := 0, 0, 0
	for _, entry := range transcript.Entries {
		if entry.Kind != "userMessage" {
			continue
		}
		if entry.Text == text {
			textCount++
		}
		if clientID != "" && entry.ClientUserMessageID == clientID {
			clientCount++
		}
		if entry.TurnID == targetTurn && entry.TurnStatus == "completed" && entry.Text == text && entry.ClientUserMessageID == clientID {
			targetCount++
		}
	}
	if targetCount != 1 || (clientID != "" && clientCount != 1) ||
		(expectedGlobalTextCount > 0 && textCount != expectedGlobalTextCount) {
		return fmt.Errorf("committed turn evidence counts text=%d wantGlobal=%d client=%d target=%d", textCount, expectedGlobalTextCount, clientCount, targetCount)
	}
	if receipt != nil {
		if receipt.TurnID != targetTurn || receipt.ClientUserMessageID != clientID || receipt.QueuedSubmissionID != "" || receipt.Steered {
			return fmt.Errorf("committed receipt identity changed: %+v", *receipt)
		}
		reconciled, found, err := ordinary.ReconcileSend(ctx, arm.thread, text, clientID, "")
		if err != nil || !found || reconciled != *receipt {
			return fmt.Errorf("reconcile committed receipt: got %+v found=%v: %w", reconciled, found, err)
		}
	}
	return nil
}

func (b *nativeReportingCommitBarrier) close() {
	if b == nil || b.client == nil {
		return
	}
	b.client.Close()
	b.client = nil
}
