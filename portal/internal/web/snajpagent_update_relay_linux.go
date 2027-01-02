package web

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

// Legacy peers can retain a permanent Room send warning only while
// reserved. Prove idle before reserving, using native replay for a
// closed provider failure. The old writer can independently lack projections.
// Scope all of this evidence to one live cohort and its drain sockets.
type snajpagentRestartRelay map[ownerlaunch.Owner]*snajpagentRelayPeer

type snajpagentRelayPeer struct {
	after         uint64
	failedTurn    bool
	address       string
	idle          sessionview.DirectWatermark
	required      atomic.Bool
	verifyFailure func(context.Context, sessionview.State) bool
}

var errSnajpagentRoomRelay = errors.New("The portal could not match a worker’s Room messages with the lead’s history. The team is still running.")

func (p *snajpagentRelayPeer) observe(err error, state sessionview.State) error {
	if p != nil && err == sessionview.ErrSnapshotBusy && !state.Active && state.ActiveTurnID == "" && state.ActiveGoals.ActiveGoalCount == 0 &&
		p.idle.Sequence != 0 && p.idle == sessionview.DirectWatermark(snajpagentStopBound(state)) {
		p.required.Store(true)
		return nil
	}
	return err
}

// A worker can finish after reservation, and a Room event can advance
// a failed lead's journal. Only grace can establish a new proof. Final
// admission still requires precisely the same cut, including draft checks.
func (p *snajpagentRelayPeer) sample(ctx context.Context, err error, state sessionview.State) error {
	if p == nil || p.verifyFailure == nil || err != sessionview.ErrSnapshotBusy ||
		state.Active || state.ActiveTurnID != "" || state.ActiveGoals.ActiveGoalCount != 0 {
		return p.observe(err, state)
	}
	cut := sessionview.DirectWatermark(snajpagentStopBound(state))
	if cut != p.idle && p.verifyFailure(ctx, state) {
		p.failedTurn, p.idle = true, cut
	}
	return p.observe(err, state)
}

type snajpagentRelayRead func(context.Context, ownerlaunch.StoppedJournalSnapshot, string, string, []string, bool, uint64) ([]string, error)

// Only legacy failures need this check. SnapshotReady cannot distinguish
// their failure from a detached terminal attachment. Both /attach and
// /receive stage every draft in media. Check once under the reservation.
func noSnajpagentDraftMedia(cut ownerlaunch.StoppedJournalSnapshot) bool {
	dir, err := os.Open(filepath.Join(cut.Dotdir, "sessions", cut.Owner.SessionID, "media"))
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	defer dir.Close()
	_, err = dir.Readdirnames(1)
	return err == io.EOF
}

// Only a native replay at the exact preflight cut can supply a prior
// shutdown boundary. A first launch has no preceding writer.
func (relay snajpagentRestartRelay) admitReplay(cut ownerlaunch.StoppedJournalSnapshot, admission stop.TeamAdmission, through sessionview.DirectWatermark, revision string) bool {
	if revision == "" || through != (sessionview.DirectWatermark{Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256}) {
		return false
	}
	if peer := relay[cut.Owner]; peer != nil {
		peer.after = 0
		if n := len(admission.Prior); n != 0 {
			peer.after = admission.Prior[n-1].Through.Sequence
		}
	}
	return true
}

// Compare each writer since its last verified shutdown. A new member
// without a predecessor starts at zero. Legacy verifier packages only
// support lifetime comparison, so use that for both sides together.
func (relay snajpagentRestartRelay) boundaries(verifier string, lead ownerlaunch.Owner) func(ownerlaunch.Owner) uint64 {
	_, err := os.Stat(verifier + ".relay-after")
	return func(owner ownerlaunch.Owner) uint64 {
		if err == nil && relay[lead] != nil && relay[owner] != nil {
			return relay[owner].after
		}
		return 0
	}
}

// All current writes must appear in order on the exact same Room's lead. The
// final check may use only proved peers, never a new busy observation.
func (relay snajpagentRestartRelay) prove(ctx context.Context, cuts []ownerlaunch.StoppedJournalSnapshot, verifier, endpoint string, read snajpagentRelayRead) (snajpagentRestartRelay, error) {
	var peers []ownerlaunch.StoppedJournalSnapshot
	var names []string
	proved := make(snajpagentRestartRelay)
	for i, cut := range cuts {
		p := relay[cut.Owner]
		if p == nil || !p.required.Load() {
			continue
		}
		if p.idle != (sessionview.DirectWatermark{Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256}) {
			return nil, errSnajpagentRoomRelay
		}
		if p.failedTurn && !noSnajpagentDraftMedia(cut) {
			return nil, sessionview.ErrSnapshotBusy
		}
		// The lead has a separate native failure proof and never
		// substitutes for a peer's matching Room send stream.
		if p.failedTurn && i == 0 && p.address == "" {
			proved[cut.Owner] = p
			continue
		}
		if i == 0 || p.address == "" {
			return nil, errSnajpagentRoomRelay
		}
		peers = append(peers, cut)
		names = append(names, p.address)
		proved[cut.Owner] = p
	}
	for owner, p := range relay {
		if p.required.Load() && proved[owner] == nil {
			return nil, errSnajpagentRoomRelay
		}
	}
	if len(peers) == 0 {
		return proved, ctx.Err()
	}
	after := relay.boundaries(verifier, cuts[0].Owner)
	for len(peers) > 0 {
		n := min(8, len(peers))
		received, err := read(ctx, cuts[0], verifier, endpoint, names[:n], false, after(cuts[0].Owner))
		if err != nil || len(received) != n {
			return nil, errors.Join(errSnajpagentRoomRelay, err)
		}
		for i, peer := range peers[:n] {
			written, err := read(ctx, peer, verifier, endpoint, names[i:i+1], true, after(peer.Owner))
			if err != nil || len(written) != 1 || written[0] == "" || written[0] != received[i] {
				return nil, errors.Join(errSnajpagentRoomRelay, err)
			}
		}
		names, peers = names[n:], peers[n:]
	}
	return proved, ctx.Err()
}

func (s *Server) proveSnajpagentRoomRelay(ctx context.Context, relay snajpagentRestartRelay, cuts []ownerlaunch.StoppedJournalSnapshot, source, target, endpoint string) (snajpagentRestartRelay, error) {
	if len(relay) == 0 {
		return nil, nil
	}
	verifier, err := s.openSnajpagentUpdateRoomVerifier(ctx, source, target)
	if err != nil {
		return nil, err
	}
	return relay.prove(ctx, cuts, verifier, endpoint, stop.ReadRoomRelay)
}
