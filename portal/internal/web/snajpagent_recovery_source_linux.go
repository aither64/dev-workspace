package web

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

type snajpagentRecoverySource struct {
	Schema        int                                       `json:"schema"`
	Session       agentbackend.SessionRef                   `json:"session"`
	ReceiptSHA256 string                                    `json:"receipt_sha256"`
	RosterSHA256  string                                    `json:"roster_sha256"`
	Source        sessionlaunch.ManagedRecoveryResumeSource `json:"source"`
}

// The verifier joins the private records to current stopped authority, the
// preserved backup and original delivery dispositions. Its result has the
// original lead and roster cut proof, never a derived replacement receipt.
type snajpagentRecoverySourceProof func(context.Context, snajpagentStoppedRecovery, snajpagentRecoveryProofs) (sessionlaunch.ManagedResumeCutProof, error)

func (r snajpagentRecoverySource) matches(scope SnajpagentReceiptScope, link sessionlaunch.ManagedRecoveryResumeLink) bool {
	s := r.Source
	d := s.Cut.Lead.Worker.Host.Descriptor
	return r.Schema == 1 && r.Session.Workspace == scope.Workspace && r.Session.Slug == scope.Slug &&
		d.Workspace == r.Session.Workspace && d.Slug == r.Session.Slug && d.Incarnation == r.Session.Incarnation &&
		messageDigestPattern.MatchString(r.ReceiptSHA256) && messageDigestPattern.MatchString(r.RosterSHA256) &&
		s.StoppedSHA256 == link.StoppedSHA256 && s.SourceApp == d.AppStorePath && s.SourceApp != s.TargetApp &&
		snajpagentAppStorePath.MatchString(s.SourceApp) && snajpagentAppStorePath.MatchString(s.TargetApp) &&
		s.Predecessor.BootID == s.Cut.Lead.Journal.Owner.BootID &&
		len(s.Cut.Members) == 8 && sessionlaunch.RecoveryOperationID(s.Operation, s.TargetSHA256) == link.OperationID
}

func (r snajpagentRecoverySource) matchesStopped(record snajpagentStoppedRecovery) bool {
	s := r.Source
	if s.Predecessor != record.Predecessor || s.SourceApp != record.SourceApp || s.TargetApp != record.TargetApp ||
		s.Operation != record.Operation || s.TargetSHA256 != record.TargetSHA256 || len(record.Seats) != len(s.Cut.Members)+1 {
		return false
	}
	for i, seat := range record.Seats {
		writer := s.Cut.Lead
		if i > 0 {
			writer = s.Cut.Members[i-1]
		}
		journal := writer.Journal
		if writer.Worker.Worker.Member != seat.Address ||
			journal.Owner.SessionID != seat.Session || journal.Owner.InstanceID != seat.Predecessor ||
			journal.Sequence != seat.Cut.Sequence || journal.End != seat.Cut.End || journal.SHA256 != seat.Cut.SHA256 ||
			journal.Executable != filepath.Join(s.SourceApp, "bin", "snajpagent") {
			return false
		}
	}
	return true
}

func compareSnajpagentRecoverySource(ctx context.Context, operation *os.File, want snajpagentRecoverySelection,
	link sessionlaunch.ManagedRecoveryResumeLink, source snajpagentRecoverySource, prove snajpagentRecoverySourceProof,
) error {
	if prove == nil {
		return sessionlaunch.ErrHeld
	}
	record, proofs, err := readSnajpagentStoppedRecovery(ctx, operation, link.StoppedSHA256, want)
	if err != nil || !source.matchesStopped(record) {
		return sessionlaunch.ErrHeld
	}
	cut, err := prove(ctx, record, proofs)
	if err != nil || !reflect.DeepEqual(cut, source.Source.Cut) {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

// publishSnajpagentRecoverySource joins the stopped handoff to the canonical
// continuation source before any worker pin can be made available.
func publishSnajpagentRecoverySource(ctx context.Context, scope SnajpagentReceiptScope, operation *os.File,
	want snajpagentRecoverySelection, source snajpagentRecoverySource, prove snajpagentRecoverySourceProof,
) (sessionlaunch.ManagedRecoveryResumeLink, error) {
	var zero sessionlaunch.ManagedRecoveryResumeLink
	link := sessionlaunch.ManagedRecoveryResumeLink{
		OperationID:   sessionlaunch.RecoveryOperationID(want.Operation, want.TargetSHA256),
		StoppedSHA256: source.Source.StoppedSHA256,
	}
	if !scope.valid() || !source.matches(scope, link) || compareSnajpagentRecoverySource(ctx, operation, want, link, source, prove) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	raw, err := json.Marshal(source)
	if err != nil || len(raw) >= session.MaxManagedCohortLifecycleBytes {
		return zero, sessionlaunch.ErrHeld
	}
	link.SourceSHA256, err = publishSnajpagentLinkedSource(ctx, scope, link.OperationID, append(raw, '\n'))
	if err != nil {
		return zero, err
	}
	return link, nil
}

func readSnajpagentRecoverySource(ctx context.Context, scope SnajpagentReceiptScope, operation *os.File,
	want snajpagentRecoverySelection, link sessionlaunch.ManagedRecoveryResumeLink, prove snajpagentRecoverySourceProof,
) (snajpagentRecoverySource, error) {
	var zero snajpagentRecoverySource
	if !scope.valid() || !link.Valid() {
		return zero, sessionlaunch.ErrHeld
	}
	key := filepath.Base(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace))
	folder, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "snajpagent", key, "recovery")
	if err != nil {
		return zero, err
	}
	defer folder.Close()
	raw, err := readRecoveryProof(folder, link.OperationID+".json", link.SourceSHA256)
	var source snajpagentRecoverySource
	if err != nil || json.Unmarshal(raw, &source) != nil || !source.matches(scope, link) {
		return zero, sessionlaunch.ErrHeld
	}
	canonical, err := json.Marshal(source)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) ||
		compareSnajpagentRecoverySource(ctx, operation, want, link, source, prove) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return source, ctx.Err()
}

// Pin every original before the first worker issue. Under retained admission
// the caller rechecks the surviving pins and releases only the issued seat.
func pinSnajpagentRecoveryWriters(ctx context.Context, cut sessionlaunch.ManagedResumeCutProof, install bool,
	check func(context.Context, ownerlaunch.StoppedJournalSnapshot) error,
) ([]*ownerlaunch.StoppedJournalPin, error) {
	if len(cut.Members) != 8 || check == nil {
		return nil, sessionlaunch.ErrHeld
	}
	writers := append([]sessionlaunch.SealedResumeWriter{cut.Lead}, cut.Members...)
	pins := make([]*ownerlaunch.StoppedJournalPin, 0, len(writers))
	success := false
	defer func() {
		if !success {
			for _, pin := range pins {
				pin.Close()
			}
		}
	}()
	for _, writer := range writers {
		pin, err := ownerlaunch.OpenStoppedJournal(ctx, writer.Journal, check)
		if err != nil {
			return nil, err
		}
		pins = append(pins, pin)
	}
	for _, pin := range pins {
		verify := pin.RequireRecoveryLockPair
		if install {
			verify = pin.FenceLegacyWriters
		}
		if err := verify(ctx); err != nil {
			return nil, err
		}
	}
	success = true
	return pins, nil
}
