package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type snajpagentRecoveryReleaseIntent struct {
	Link           sessionlaunch.ManagedRecoveryResumeLink `json:"link"`
	Worker         supervisor.WorkerRequestRef             `json:"worker"`
	Owner          ownerlaunch.Owner                       `json:"owner"`
	RoomGeneration string                                  `json:"room_generation"`
	Epoch          uint64                                  `json:"epoch"`
	Release        sessionview.ContextRecoveryReleaseRef   `json:"release"`
}

type snajpagentRecoverySeatRelease struct {
	Intent   snajpagentRecoveryReleaseIntent
	Released sessionview.ContextRecovery
}

func releaseSnajpagentRecoveryCohort(ctx context.Context, attempt *os.File, scope SnajpagentReceiptScope,
	source snajpagentRecoverySource, resume sessionlaunch.ManagedResumeRecord, lead sessionlaunch.LeadCustody,
	roomGeneration string, epoch uint64, check func(context.Context) error,
) ([]snajpagentRecoverySeatRelease, error) {
	if resume.Request.Recovery == nil || !scope.valid() || !source.matches(scope, *resume.Request.Recovery) ||
		len(lead.Members) != len(source.Source.Cut.Members) || check == nil || check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	members := source.Source.Cut.Members
	settled := make([]snajpagentRecoverySeatRelease, 0, len(members)+1)
	for i := 0; i <= len(members); i++ {
		address := "lead"
		if i < len(members) {
			address = members[i].Worker.Worker.Member
			if lead.Members[i].Worker.Member != address || address == "lead" {
				return nil, sessionlaunch.ErrHeld
			}
		}
		seat, err := releaseSnajpagentRecoverySeat(ctx, attempt, scope, source, *resume.Request.Recovery,
			resume, lead, address, roomGeneration, epoch, check)
		if err != nil {
			return nil, err
		}
		settled = append(settled, seat)
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	return settled, ctx.Err()
}

// releaseSnajpagentRecoverySeat runs inside the existing synchronous borrower.
// Check verifies the current Room RUN and protection, custody and seat order.
// A recorded intent selects only passive reconciliation, even after reentry.
func releaseSnajpagentRecoverySeat(ctx context.Context, attempt *os.File, scope SnajpagentReceiptScope,
	source snajpagentRecoverySource, link sessionlaunch.ManagedRecoveryResumeLink, resume sessionlaunch.ManagedResumeRecord,
	lead sessionlaunch.LeadCustody, address, roomGeneration string, epoch uint64, check func(context.Context) error,
) (snajpagentRecoverySeatRelease, error) {
	var zero snajpagentRecoverySeatRelease
	if attempt == nil || !recoverySeatAddress.MatchString(address) || !snajpagentNativeID.MatchString(roomGeneration) ||
		epoch == 0 || check == nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	worker := lead.Worker
	if address != "lead" {
		for _, member := range lead.Members {
			if member.Worker.Member == address {
				worker = member.Worker
				break
			}
		}
		if worker.Member != address {
			return zero, sessionlaunch.ErrHeld
		}
	}
	name := "release-context." + address + ".json"
	file, err := openRetainedSnajpagentFile(attempt, name)
	if err == nil {
		raw, err := readSnajpagentPrivateRecord(file, 64<<10)
		file.Close()
		var saved snajpagentRecoveryReleaseIntent
		if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Link != link || saved.Worker != worker ||
			saved.Epoch == 0 || !snajpagentNativeID.MatchString(saved.RoomGeneration) {
			return zero, sessionlaunch.ErrHeld
		}
		canonical, err := json.Marshal(saved)
		if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
			return zero, sessionlaunch.ErrHeld
		}
		return checkSnajpagentRecoverySeatRelease(ctx, scope, source, resume, lead, address, saved, check)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return zero, err
	}
	pinned, err := pinSnajpagentRecoveryInterval(ctx, scope, source, link, resume, lead, address, false, check)
	if err != nil {
		return zero, err
	}
	defer pinned.Pin.Close()
	if pinned.Recovery.Status != "joining" {
		return zero, sessionlaunch.ErrHeld
	}
	view, peer, err := connectSnajpagentRecoverySeat(ctx, pinned, lead)
	if err != nil {
		return zero, err
	}
	defer view.Close()
	state, err := view.NextState(ctx)
	if err != nil || state.ContextRecovery != pinned.Recovery || state.Active || peer(ctx) != nil || pinned.Recheck(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	controller, err := view.AcquireController(ctx)
	if err != nil {
		return zero, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return zero, err
	}
	ref := sessionview.ContextRecoveryReleaseRef{RequestID: hex.EncodeToString(id[:]), Generation: controller.Generation,
		Owner: sessionview.Identity{SessionID: pinned.Owner.SessionID, InstanceID: pinned.Owner.InstanceID}, Recovery: pinned.Recovery}
	intent := snajpagentRecoveryReleaseIntent{Link: link, Worker: worker, Owner: pinned.Owner, RoomGeneration: roomGeneration,
		Epoch: epoch, Release: ref}
	raw, err := json.Marshal(intent)
	if err != nil || pinned.Recheck(ctx) != nil || peer(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if err := publishSnajpagentPrivateFile(filepath.Join(attempt.Name(), name), append(raw, '\n')); err != nil {
		return zero, err
	}
	if pinned.Recheck(ctx) != nil || peer(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if err := view.ReleaseContextRecovery(ctx, controller, ref.Owner, ref.Recovery, ref.RequestID); err != nil {
		return zero, err
	}
	if err := view.Close(); err != nil {
		return zero, err
	}
	return checkSnajpagentRecoverySeatRelease(ctx, scope, source, resume, lead, address, intent, check)
}

func checkSnajpagentRecoverySeatRelease(ctx context.Context, scope SnajpagentReceiptScope, source snajpagentRecoverySource,
	resume sessionlaunch.ManagedResumeRecord, lead sessionlaunch.LeadCustody, address string,
	intent snajpagentRecoveryReleaseIntent, check func(context.Context) error,
) (snajpagentRecoverySeatRelease, error) {
	var zero snajpagentRecoverySeatRelease
	pinned, err := pinSnajpagentRecoveryInterval(ctx, scope, source, intent.Link, resume, lead, address, true, check)
	if err != nil {
		return zero, err
	}
	defer pinned.Pin.Close()
	ref := intent.Release
	joining := pinned.Recovery
	joining.Status = "joining"
	if pinned.Owner != intent.Owner || ref.Recovery != joining ||
		ref.Owner != (sessionview.Identity{SessionID: pinned.Owner.SessionID, InstanceID: pinned.Owner.InstanceID}) {
		return zero, sessionlaunch.ErrHeld
	}
	view, peer, err := connectSnajpagentRecoverySeat(ctx, pinned, lead)
	if err != nil {
		return zero, err
	}
	defer view.Close()
	state, err := view.NextState(ctx)
	if err != nil || state.ContextRecovery != pinned.Recovery {
		return zero, sessionlaunch.ErrHeld
	}
	if err := view.LookupContextRecoveryRelease(ctx, ref); err != nil {
		return zero, err
	}
	if peer(ctx) != nil || pinned.Recheck(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return snajpagentRecoverySeatRelease{Intent: intent, Released: pinned.Recovery}, nil
}

func connectSnajpagentRecoverySeat(ctx context.Context, pinned snajpagentRecoveryInterval, lead sessionlaunch.LeadCustody,
) (*sessionview.Client, func(context.Context) error, error) {
	snapshot, err := pinned.Pin.Snapshot()
	if err != nil {
		return nil, nil, err
	}
	return ownerlaunch.ConnectView(ctx, snapshot.Dotdir, snapshot.Executable, pinned.Owner, lead.Supervisor.ControlGroup)
}
