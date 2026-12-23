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

// SnajpagentReleasedRecoveryCheck verifies the completed handback chain and its
// exact original and successor while the caller retains ordinary admission.
type SnajpagentReleasedRecoveryCheck func(context.Context, SnajpagentReceiptScope, string,
	sessionlaunch.ManagedRecoveryResumeSource, sessionlaunch.ManagedResumeRecord) error

type SnajpagentRecoveryPackages struct {
	OriginalApp, CurrentApp string
	Recovery                []sessionlaunch.RecoveryLaunchPackages
}

// ReadSnajpagentRecoveryPackages is a retained-command package selector. The
// caller keeps ordinary admission through use and supplies current custody or
// the same independently admitted terminal archive used to select custody.
func ReadSnajpagentRecoveryPackages(ctx context.Context, scope SnajpagentReceiptScope, current sessionlaunch.LeadCustody,
	archive *SnajpagentArchiveRecord, admit SnajpagentReceiptAdmit, verify SnajpagentReleasedRecoveryCheck,
) (SnajpagentRecoveryPackages, error) {
	var zero SnajpagentRecoveryPackages
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return zero, err
	}
	defer retained.directory.Close()
	if current.Binding.CreationReceiptID != retained.facts.Creation.ReceiptID ||
		current.Binding.SessionIncarnation != retained.facts.Creation.Session.Incarnation {
		return zero, sessionlaunch.ErrHeld
	}
	check := func(ctx context.Context) error {
		return recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission)
	}
	controller := snajpagentContinuityController(scope)
	bindSnajpagentReleasedRecovery(&controller, scope, retained.facts.ReceiptSHA256, check, verify)
	var terminal *sessionlaunch.ManagedResumeArchive
	if archive != nil {
		if archive.Sample.ReceiptID != retained.facts.Creation.ReceiptID || archive.Sample.ReceiptSHA256 != retained.facts.ReceiptSHA256 {
			return zero, sessionlaunch.ErrHeld
		}
		value := archive.resumeArchive()
		terminal = &value
	}
	original, recovery, err := controller.ReadRecoveryLaunchPackages(ctx, current, terminal)
	if err != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return SnajpagentRecoveryPackages{OriginalApp: original, CurrentApp: current.Spec.Descriptor.AppStorePath, Recovery: recovery}, nil
}

func bindSnajpagentReleasedRecovery(controller *sessionlaunch.Controller, scope SnajpagentReceiptScope,
	receiptSHA256 string, admit func(context.Context) error, verify SnajpagentReleasedRecoveryCheck,
) {
	if verify == nil || admit == nil {
		return
	}
	controller.ResumeRecovery = snajpagentReleasedRecoverySourceReader(scope, receiptSHA256, admit)
	controller.VerifyRecovery = func(ctx context.Context, source sessionlaunch.ManagedRecoveryResumeSource, resume sessionlaunch.ManagedResumeRecord) error {
		if resume.Request.Recovery == nil || resume.Phase != sessionlaunch.Ready || !resume.Complete() ||
			!sessionlaunch.ValidRecoveryMemberCount(len(source.Cut.Members)) ||
			len(resume.Members) != len(source.Cut.Members) || admit(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		if err := verify(ctx, scope, receiptSHA256, source, resume); err != nil {
			return err
		}
		return admit(ctx)
	}
}

func snajpagentReleasedRecoverySourceReader(scope SnajpagentReceiptScope, receiptSHA256 string,
	check func(context.Context) error,
) sessionlaunch.ResumeRecoveryReader {
	return func(ctx context.Context, link sessionlaunch.ManagedRecoveryResumeLink) (sessionlaunch.ManagedRecoveryResumeSource, error) {
		if !messageDigestPattern.MatchString(receiptSHA256) || check(ctx) != nil {
			return sessionlaunch.ManagedRecoveryResumeSource{}, sessionlaunch.ErrHeld
		}
		record, err := readSnajpagentLinkedRecoverySource(ctx, scope, link)
		if err != nil || record.ReceiptSHA256 != receiptSHA256 {
			return sessionlaunch.ManagedRecoveryResumeSource{}, sessionlaunch.ErrHeld
		}
		return record.Source, ctx.Err()
	}
}

// openSnajpagentReleasedWriter binds the historical recovery to the admitted
// current lead. The boundary provider verifies the terminal handback, and
// the caller keeps its ordinary installed-package and scope checks in force.
func openSnajpagentReleasedWriter(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	check func(context.Context) error, provider SnajpagentRecoveryWriterBoundaries,
) (sessionlaunch.ReleasedRecovery, error) {
	var zero sessionlaunch.ReleasedRecovery
	if check == nil || provider == nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || len(raw) == 0 || receipt.ReceiptID != lead.Binding.CreationReceiptID ||
		retainedSnajpagentCreationRef(receipt).Session.Incarnation != lead.Binding.SessionIncarnation {
		return zero, sessionlaunch.ErrHeld
	}
	digest := planDigest(string(raw))
	controller := snajpagentContinuityController(scope)
	controller.ResumeRecovery = snajpagentReleasedRecoverySourceReader(scope, digest, check)
	selected, err := controller.ReadReleasedRecovery(ctx, lead, nil, snajpagentCommandBoundaries(provider, scope, digest, check))
	if err != nil {
		return zero, err
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	return selected, ctx.Err()
}

func openSnajpagentReleasedRecovery(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody,
	admit func(context.Context) error, verify SnajpagentReleasedRecoveryCheck,
) (snajpagentRecoverySource, *sessionlaunch.ManagedResumeRecord, error) {
	var zero snajpagentRecoverySource
	if lead.Spec.Worker.ManagedResume.RecoveryOperation == "" || admit == nil || verify == nil || admit(ctx) != nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || len(raw) == 0 || receipt.ReceiptID != lead.Binding.CreationReceiptID ||
		retainedSnajpagentCreationRef(receipt).Session.Incarnation != lead.Binding.SessionIncarnation {
		return zero, nil, sessionlaunch.ErrHeld
	}
	digest := planDigest(string(raw))
	controller := snajpagentContinuityController(scope)
	bindSnajpagentReleasedRecovery(&controller, scope, digest, admit, verify)
	completed, err := controller.CompletedResume(ctx, lead)
	if err != nil || completed == nil || completed.Request.Recovery == nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	linked, err := readSnajpagentLinkedRecoverySource(ctx, scope, *completed.Request.Recovery)
	if err != nil || linked.ReceiptSHA256 != digest || admit(ctx) != nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	return linked, completed, ctx.Err()
}

func (r snajpagentRecoverySource) matches(scope SnajpagentReceiptScope, link sessionlaunch.ManagedRecoveryResumeLink) bool {
	s := r.Source
	d := s.Cut.Lead.Worker.Host.Descriptor
	return r.Schema == 1 && r.Session.Workspace == scope.Workspace && r.Session.Slug == scope.Slug &&
		d.Workspace == r.Session.Workspace && d.Slug == r.Session.Slug && d.Incarnation == r.Session.Incarnation &&
		messageDigestPattern.MatchString(r.ReceiptSHA256) && messageDigestPattern.MatchString(r.RosterSHA256) &&
		s.StoppedSHA256 == link.StoppedSHA256 && s.SourceApp == d.AppStorePath && s.SourceApp != s.TargetApp &&
		snajpagentAppStorePath.MatchString(s.SourceApp) && snajpagentAppStorePath.MatchString(s.TargetApp) &&
		s.Predecessor.BootID == s.Cut.Lead.Journal.Owner.BootID &&
		sessionlaunch.ValidRecoveryMemberCount(len(s.Cut.Members)) &&
		sessionlaunch.RecoveryOperationID(s.Operation, s.TargetSHA256) == link.OperationID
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
	source, err := readSnajpagentLinkedRecoverySource(ctx, scope, link)
	if err != nil || compareSnajpagentRecoverySource(ctx, operation, want, link, source, prove) != nil {
		return snajpagentRecoverySource{}, sessionlaunch.ErrHeld
	}
	return source, ctx.Err()
}

// Reopening canonical bytes establishes their identity, not current
// authority. The held and released callers verify different boundaries.
func readSnajpagentLinkedRecoverySource(ctx context.Context, scope SnajpagentReceiptScope,
	link sessionlaunch.ManagedRecoveryResumeLink,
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
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return zero, sessionlaunch.ErrHeld
	}
	return source, ctx.Err()
}

// Pin every original before the first worker issue. Under retained admission
// the caller rechecks the surviving pins and releases only the issued seat.
func pinSnajpagentRecoveryWriters(ctx context.Context, cut sessionlaunch.ManagedResumeCutProof, install bool,
	check func(context.Context, ownerlaunch.StoppedJournalSnapshot) error,
) ([]*ownerlaunch.StoppedJournalPin, error) {
	if !sessionlaunch.ValidRecoveryMemberCount(len(cut.Members)) || check == nil {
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
