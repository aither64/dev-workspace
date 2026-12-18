//go:build linux

package web

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentMemberCaption struct {
	store  *inputdelivery.ManagedStore
	commit snajpagentMemberDirectCommit
}

func (s *Server) canReadSnajpagentMemberCaption(op *SnajpagentTeamScope) bool {
	installed := s.config.SnajpagentNew
	app := op.Custody.Spec.Descriptor.AppStorePath
	return installed != nil && installed.PairedWriter != nil && app == installed.PairedWriter.PackageRoot &&
		!installed.isRetainedPairedWriter(app)
}

// The receipt authorizes a caption only for the selected original Full New.
// The admitted grant and Team scope remain held through the page write.
func checkSnajpagentMemberCaptionReceipt(ctx context.Context, op *SnajpagentTeamScope, grant *snajpagentHistoryGrant) error {
	receipt, raw, err := readSnajpagentLifecycleReceipt(op.config.Scope)
	if err != nil || planDigest(string(raw)) != grant.audience.receiptSHA256 ||
		receipt.ReceiptID != op.Roster.RootCreationID || receipt.Request.Sensitive != grant.audience.sensitive ||
		!snajpagentFixedGatewayFallback(op.Custody.Spec.Worker, receipt) ||
		!matchesSnajpagentLeadCommitment(op.Custody, receipt) {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (s *Server) readSnajpagentMemberCaption(ctx context.Context, op *SnajpagentTeamScope, grant *snajpagentHistoryGrant,
	request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory, timing *snajpagentHistoryTiming,
) backend.TranscriptEntry {
	var empty backend.TranscriptEntry
	caption := request.memberCaption
	if caption == nil || caption.commit.receipt.Sequence == 0 || !pinned.active || pinned.readTail == nil ||
		pinned.observe == nil || !request.startup.Valid() || pinned.state.Startup != request.startup ||
		!snajpagentMemberCaptionTurn(pinned.state, pinned.state, timing) ||
		!ownerlaunch.MatchesManagedAuthDirectory(s.config.SnajpagentNew.AuthDirectory, pinned.state.AuthDirectory) ||
		checkSnajpagentMemberCaptionReceipt(ctx, op, grant) != nil {
		return empty
	}
	tail, present, err := pinned.readTail(ctx)
	if err != nil || !present {
		return empty
	}
	return snajpagentMemberCaptionEntry(tail, timing, request.owner, pinned.bound, caption.commit.receipt)
}

func snajpagentMemberCaptionEntry(tail sessionview.DirectTail, timing *snajpagentHistoryTiming, owner ownerlaunch.Owner,
	bound history.Watermark, committed sessionview.DirectReceipt,
) backend.TranscriptEntry {
	var empty backend.TranscriptEntry
	identity := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
	cut := sessionview.DirectWatermark{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
	input := committed.Request
	if timing == nil || timing.owner != owner || timing.bound != bound || timing.turn.StartedAtMS <= 0 ||
		timing.turn.CompletedAtMS != 0 || !snajpagentNativeID.MatchString(timing.turn.TurnID) ||
		tail.Owner != identity || tail.Watermark != cut || tail.TurnID != timing.turn.TurnID ||
		tail.Origin != sessionview.DirectTailSubmit || tail.Phase != sessionview.DirectTailActive ||
		tail.Policy != 1 || tail.EndSeq != 0 || !snajpagentNativeID.MatchString(tail.ResponseID) ||
		tail.User == nil || tail.User.Text == "" || tail.Preview != nil || tail.Preceding == nil ||
		!committed.ScopedFor(input) || committed.Status != sessionview.Committed ||
		input.Owner != identity || input.RequestID != tail.RequestID || input.Watermark != *tail.Preceding ||
		input.PrivateInputSHA256 != "" || input.ProtectedDirectRevision != "" ||
		committed.Sequence != tail.InputSeq || tail.InputSeq > cut.Sequence ||
		tail.User.ID != "event/"+strconv.FormatUint(tail.InputSeq, 10)+"/input_received" {
		return empty
	}
	return backend.TranscriptEntry{ItemID: tail.User.ID, Kind: "userMessage", Text: tail.User.Text}
}

func snajpagentMemberCaptionTurn(current, original sessionview.State, timing *snajpagentHistoryTiming) bool {
	return timing != nil && current.Active && current.ActiveTurnID == timing.turn.TurnID &&
		current.Provider == string(providerconfig.Gateway) && current.Startup == original.Startup &&
		current.AuthDirectory == original.AuthDirectory
}

func (caption *snajpagentMemberCaption) recheck(ctx context.Context, op *SnajpagentTeamScope, grant *snajpagentHistoryGrant,
	current, original sessionview.State, timing *snajpagentHistoryTiming,
) error {
	if !snajpagentMemberCaptionTurn(current, original, timing) || checkSnajpagentMemberCaptionReceipt(ctx, op, grant) != nil {
		return sessionlaunch.ErrHeld
	}
	row, err := caption.store.Load(ctx, caption.commit.attempt.Key)
	if err != nil || !reflect.DeepEqual(row, caption.commit.attempt) {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func appendSnajpagentMemberCaption(page *backend.TranscriptPage, member string, entry backend.TranscriptEntry, turn string) bool {
	if len(page.Entries) >= history.MaxEntries {
		return false
	}
	index := len(page.Entries)
	for i, row := range page.Entries {
		if row.ItemID == entry.ItemID {
			return false
		}
		if index == len(page.Entries) && row.Kind == "tool" && row.TurnID == turn && row.TurnStatus == "" {
			index = i
		}
	}
	entries := make([]backend.TranscriptEntry, 0, len(page.Entries)+1)
	entries = append(entries, page.Entries[:index]...)
	entries = append(entries, entry)
	entries = append(entries, page.Entries[index:]...)
	result := *page
	result.Entries = entries
	if data, err := json.Marshal(map[string]any{"member": member, "transcript": result}); err != nil || len(data)+1 > history.MaxPageBytes {
		return false
	}
	page.Entries = entries
	return true
}
