//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

type archiveComposerCut struct {
	Digest   string
	Last     uint64
	Frontier sessionview.DirectWatermark
}

func (c archiveComposerCut) coveredBy(bound history.Watermark) bool {
	return c.Last <= bound.Sequence && (c.Frontier.Sequence < bound.Sequence ||
		c.Frontier == (sessionview.DirectWatermark{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}))
}

func readArchiveComposerCut(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef,
	validate func(inputdelivery.ManagedAttempt) bool,
) (archiveComposerCut, error) {
	var cut archiveComposerCut
	hash := sha256.New()
	count := 0
	err := store.ReadComposer(ctx, ref, func(row inputdelivery.ManagedAttempt) bool {
		if !validate(row) {
			return false
		}
		frontier := sessionview.DirectWatermark(row.Intent.Frontier)
		if frontier.Sequence == cut.Frontier.Sequence && frontier != cut.Frontier {
			return false
		}
		if frontier.Sequence > cut.Frontier.Sequence {
			cut.Frontier = frontier
		}
		cut.Last = max(cut.Last, frontier.Sequence, row.InputProof.Sequence)
		encoded, err := json.Marshal(row)
		if err != nil {
			return false
		}
		digest := sha256.Sum256(encoded)
		_, _ = hash.Write(digest[:])
		count++
		return true
	})
	if err != nil {
		return archiveComposerCut{}, err
	}
	if count != 0 {
		cut.Digest = hex.EncodeToString(hash.Sum(nil))
	}
	return cut, nil
}

type archiveComposerScope struct {
	ref                           agentbackend.ConversationRef
	owner                         ownerlaunch.Owner
	binding                       uint64
	receipt                       SnajpagentReceiptAdmission
	initialID                     string
	configDigest                  string
	provider                      string
	menu                          *providerconfig.LaunchMenu
	nativeDirect, primaryDaybreak bool
	fixedPrimarySelection         bool
	directModel                   providerconfig.Model
	stop                          stop.Settled
	stopID                        string
	retiredStops                  map[string]stop.Intent
	continuity                    sessionlaunch.WriterContinuity
}

type archiveComposerStopHistory interface {
	LoadRetiredEntry(agentbackend.ConversationRef, string) (stop.Intent, error)
	CheckRetiredNativeIDs(stop.Target, ...string) error
}

func (s *archiveComposerScope) readRetiredStops(ctx context.Context, store *inputdelivery.ManagedStore, stateRoot string) error {
	operations := map[string]bool{}
	var claims []string
	err := store.ReadComposer(ctx, s.ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		var hint struct {
			StopOperation string `json:"stop_operation"`
		}
		if row.Claim == nil || json.Unmarshal(row.Intent.Detail, &hint) != nil {
			return false
		}
		if hint.StopOperation != "" && hint.StopOperation != s.stopID {
			if !snajpagentNativeID.MatchString(hint.StopOperation) {
				return false
			}
			operations[hint.StopOperation] = true
		}
		claims = append(claims, row.Claim.RequestID)
		return true
	})
	if err != nil || len(claims) == 0 {
		return err
	}
	// The paired Composer producer also supplies the retained Stop reader.
	// Check it outside SQLite's row callback, through the same exclusion.
	retired, ok := any(stop.Store{Root: stateRoot}).(archiveComposerStopHistory)
	target := stop.Target{Execution: agentbackend.ExecutionHandle{Conversation: s.ref, Generation: s.owner.InstanceID},
		OriginalRoot: s.owner.SessionID, BindingRevision: s.binding, Owner: s.owner}
	if !ok || retired.CheckRetiredNativeIDs(target, claims...) != nil {
		return sessionlaunch.ErrHeld
	}
	s.retiredStops = make(map[string]stop.Intent, len(operations))
	for operation := range operations {
		if err := ctx.Err(); err != nil {
			return err
		}
		intent, err := retired.LoadRetiredEntry(s.ref, "operation-"+operation)
		if err != nil || intent.OperationID != operation || intent.Target.Execution.Conversation != s.ref ||
			intent.Target.OriginalRoot != target.OriginalRoot || intent.Target.BindingRevision != target.BindingRevision {
			return sessionlaunch.ErrHeld
		}
		if intent.Target != target {
			issuer, ok := s.continuity.Issuer(intent.Target.Owner)
			if !ok || issuer.Outgoing == nil || !issuer.Contains(intent.FinalIdle.Sequence, 0) ||
				!issuer.ContainsFrontier(sessionview.DirectWatermark(intent.FinalIdle)) {
				return sessionlaunch.ErrHeld
			}
		}
		s.retiredStops[operation] = intent
	}
	return nil
}

func (s archiveComposerScope) matches(row inputdelivery.ManagedAttempt) bool {
	key, intent, claim, proof := row.Key, row.Intent, row.Claim, row.InputProof
	if claim != nil && claim.InstanceID != s.owner.InstanceID {
		issuer, ok := s.continuity.ClaimedBy(claim.SessionID, claim.InstanceID)
		if !ok || issuer.Outgoing == nil || !issuer.ContainsFrontier(sessionview.DirectWatermark(intent.Frontier)) ||
			proof.Sequence != 0 && !issuer.Contains(proof.Sequence, 0) {
			return false
		}
		s.owner = issuer.Owner
	}
	if key.Kind != inputdelivery.ManagedKind("composer") || key.Session != s.ref.Session ||
		key.Member != s.ref.Member || key.Conversation != s.ref.Incarnation ||
		intent.BindingRevision != s.binding || claim == nil || claim.SessionID != s.owner.SessionID || claim.InstanceID != s.owner.InstanceID ||
		claim.RequestID == s.initialID || claim.RequestID == s.stop.PauseID || claim.RequestID == s.stop.CancelID {
		return false
	}
	fields, err := snajpagentReceiptFields(intent.Detail,
		[]string{"boot", "pid", "receipt_id", "receipt_sha256", "schema", "settings", "start"}, "queue", "stop_operation", "upload_claim_sha256")
	if err != nil {
		return false
	}
	var detail struct {
		Boot          string `json:"boot"`
		PID           int32  `json:"pid"`
		ReceiptID     string `json:"receipt_id"`
		ReceiptSHA256 string `json:"receipt_sha256"`
		Schema        int    `json:"schema"`
		Start         uint64 `json:"start"`
		StopOperation string `json:"stop_operation"`
	}
	if json.Unmarshal(intent.Detail, &detail) != nil || detail.Schema != 1 || detail.Boot != s.owner.BootID || detail.PID != s.owner.PID ||
		detail.Start != s.owner.StartTicks || detail.ReceiptID != s.receipt.ExpectedReceiptID || detail.ReceiptSHA256 != s.receipt.ExpectedReceiptSHA256 ||
		!s.matchesSettings(fields["settings"]) {
		return false
	}
	if raw := fields["upload_claim_sha256"]; raw != nil {
		var digest string
		if intent.ComposerAction != inputdelivery.ComposerSteer || json.Unmarshal(raw, &digest) != nil || !messageDigestPattern.MatchString(digest) {
			return false
		}
	}
	if fields["stop_operation"] != nil {
		if !snajpagentNativeID.MatchString(detail.StopOperation) || !s.matchesStop(detail.StopOperation, intent.Frontier, proof.Sequence) {
			return false
		}
	} else if s.stopID != "" && intent.Frontier.Sequence >= s.stop.FinalIdle.Sequence {
		return false
	}
	if queue := fields["queue"]; queue != nil {
		if !archiveComposerQueueMatches(queue, intent.Frontier.Sequence) || intent.TurnID != "" {
			return false
		}
	}
	if proof.State == "" {
		return row.Retired && !row.InputIssued
	}
	if row.Retired || !row.InputIssued || proof.RequestID != claim.RequestID || proof.TurnID != intent.TurnID {
		return false
	}
	if snajpagentIssuedNonissue(row) {
		return fields["queue"] == nil && (intent.ComposerAction == inputdelivery.ComposerEnqueue || intent.ComposerAction == inputdelivery.ComposerSteer)
	}
	if !snajpagentComposerProofDetail(proof.Detail) {
		return false
	}
	if proof.State == inputdelivery.ManagedProofRefused {
		return proof.Event == "" && proof.Sequence == 0
	}
	if proof.State != inputdelivery.ManagedProofAccepted || proof.Sequence <= intent.Frontier.Sequence {
		return false
	}
	switch proof.Event {
	case "future_turn_queued":
		return fields["queue"] == nil && intent.TurnID == ""
	case "future_turn_edited", "future_turn_cancelled":
		return fields["queue"] != nil && intent.TurnID == ""
	case "steering_added":
		return fields["queue"] == nil && snajpagentNativeID.MatchString(intent.TurnID)
	default:
		return false
	}
}

func (s archiveComposerScope) matchesStop(operation string, frontier inputdelivery.ManagedFrontier, sequence uint64) bool {
	idle := s.stop.FinalIdle
	if operation != s.stopID {
		prior, ok := s.retiredStops[operation]
		if !ok || frontier.Sequence >= idle.Sequence || sequence >= idle.Sequence {
			return false
		}
		idle = prior.FinalIdle
	}
	return idle.Sequence > 0 && (frontier.Sequence > idle.Sequence ||
		frontier.Sequence == idle.Sequence && frontier.End == idle.End && frontier.SHA256 == idle.SHA256)
}

func (s archiveComposerScope) matchesSettings(raw json.RawMessage) bool {
	fields, err := snajpagentReceiptFields(raw, []string{"authority_revision", "catalog_revision", "config_digest",
		"effort", "host_provider", "model", "provider", "selectable"}, "native_direct", "primary_daybreak")
	if err != nil || !optionalArchiveProviderFlags(fields) {
		return false
	}
	var settings snajpagentSavedSelection
	if json.Unmarshal(raw, &settings) != nil || !settings.valid() ||
		settings.ConfigDigest != s.configDigest || settings.Selectable != (s.menu != nil && !s.fixedPrimarySelection) ||
		settings.NativeDirect != s.nativeDirect || settings.PrimaryDaybreak != s.primaryDaybreak {
		return false
	}
	if s.fixedPrimarySelection {
		return settings.HostProvider == snajpagentArchiveMenuHost(s.menu, settings.Provider, settings.Model, settings.Effort)
	}
	if s.nativeDirect {
		return settings.Model == s.directModel.ID && settings.Effort == s.directModel.Effort
	}
	if s.menu == nil {
		return settings.HostProvider == s.provider
	}
	return settings.AuthorityRevision == s.menu.AuthorityRevision && settings.CatalogRevision == s.configDigest &&
		settings.HostProvider == snajpagentArchiveMenuHost(s.menu, settings.Provider, settings.Model, settings.Effort)
}

func archiveComposerQueueMatches(raw json.RawMessage, seq uint64) bool {
	if _, err := snajpagentReceiptFields(raw, []string{"queue_id", "queue_seq", "text_seq"}); err != nil {
		return false
	}
	var target struct {
		ID       string `json:"queue_id"`
		Sequence uint64 `json:"queue_seq"`
		Text     uint64 `json:"text_seq"`
	}
	return json.Unmarshal(raw, &target) == nil && snajpagentNativeID.MatchString(target.ID) &&
		target.Sequence > 0 && target.Sequence <= target.Text && target.Text <= seq
}

func snajpagentComposerProofDetail(raw json.RawMessage) bool {
	if _, err := snajpagentReceiptFields(raw, []string{"diagnostic", "schema"}); err != nil {
		return false
	}
	var data snajpagentDirectProofDetail
	return json.Unmarshal(raw, &data) == nil && data.Schema == 1
}

func archiveComposerStopID(root string, ref agentbackend.ConversationRef, settled stop.Settled) (string, error) {
	if settled == (stop.Settled{}) {
		return "", nil
	}
	intent, err := (stop.Store{Root: root}).Load(ref)
	if err != nil || intent.PauseID != settled.PauseID || intent.CancelID != settled.CancelID || intent.FinalIdle != settled.FinalIdle {
		return "", sessionlaunch.ErrHeld
	}
	return intent.OperationID, nil
}

func checkArchivedComposerCut(ctx context.Context, store *inputdelivery.ManagedStore, sample SnajpagentArchiveSample,
	continuity ...sessionlaunch.WriterContinuity,
) error {
	ref := archiveCommunicationRef(sample)
	cut, err := readArchiveComposerCut(ctx, store, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation || row.Claim == nil ||
			row.Claim.SessionID != sample.Owner.SessionID {
			return false
		}
		if row.Claim.InstanceID == sample.Owner.InstanceID && len(continuity) == 0 {
			return true
		}
		if len(continuity) != 1 {
			return false
		}
		issuer, ok := continuity[0].ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
		return ok && issuer.Outgoing != nil && issuer.ContainsFrontier(sessionview.DirectWatermark(row.Intent.Frontier)) &&
			(row.InputProof.Sequence == 0 || issuer.Contains(row.InputProof.Sequence, 0))
	})
	bound := history.Watermark{Sequence: sample.Journal.Sequence, End: sample.Journal.End, SHA256: sample.Journal.SHA256}
	if err != nil || cut.Digest != sample.ComposerSHA256 || !cut.coveredBy(bound) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func checkSnajpagentArchiveDeliveries(ctx context.Context, scope SnajpagentReceiptScope, sample SnajpagentArchiveSample,
	check func(context.Context) error, files *snajpagentArchiveFiles, cohort bool, continuity ...sessionlaunch.WriterContinuity,
) error {
	if err := checkSnajpagentArchiveCommunication(ctx, scope.UserStateRoot, sample); err != nil {
		return err
	}
	if len(continuity) != 1 && sample.ComposerSHA256 == "" {
		return nil
	}
	version := 2
	if len(continuity) == 1 && continuity[0].Incoming == nil && sample.ComposerSHA256 == "" && sample.CommunicationSHA256 == "" &&
		(files == nil || files.storeVersion != version) {
		// Legacy slot shapes predate the typed provision. The original
		// lifecycle preflight already checked its direct ledger.
		return nil
	}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, version, check)
	if err != nil {
		return err
	}
	ref := archiveCommunicationRef(sample)
	lead := sessionlaunch.LeadCustody{Owner: sample.Owner, Spec: sessionlaunch.Spec{InitialOperationID: sample.InitialRequestID}}
	proof := SnajpagentReceiptAdmission{ExpectedReceiptID: sample.ReceiptID, ExpectedReceiptSHA256: sample.ReceiptSHA256}
	seq, directErr := readSnajpagentArchiveDirectCut(ctx, store, scope, ref, lead, proof, stop.Settled{}, files, cohort, continuity...)
	if directErr == nil && seq > sample.Journal.Sequence {
		directErr = sessionlaunch.ErrHeld
	}
	composerErr := checkArchivedComposerCut(ctx, store, sample, continuity...)
	return errors.Join(directErr, composerErr, store.Close(context.WithoutCancel(ctx)))
}
