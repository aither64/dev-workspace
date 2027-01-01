//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

type snajpagentUpdateAdmissionRecord struct {
	Cuts   []ownerlaunch.StoppedJournalSnapshot `json:"cuts"`
	Routes []stop.RoomCloseRoute                `json:"routes"`
}

func (r snajpagentUpdateAdmissionRecord) valid(digest, target, operation string, predecessor hostcontroller.InvocationRef, endpoint string) bool {
	if !messageDigestPattern.MatchString(digest) || len(r.Cuts) < 2 || len(r.Cuts) != len(r.Routes) ||
		snajpagentUpdateAdmissionSHA256(target, operation, predecessor, r.Cuts) != digest {
		return false
	}
	for _, route := range r.Routes {
		if route.Endpoint != endpoint || !route.Valid() {
			return false
		}
	}
	return true
}

func (r snajpagentUpdateAdmissionRecord) encode() ([]byte, error) {
	raw, err := json.Marshal(r)
	if err != nil || len(raw) >= session.MaxManagedCohortLifecycleBytes {
		return nil, sessionlaunch.ErrHeld
	}
	return append(raw, '\n'), nil
}

func readSnajpagentUpdateAdmission(ctx context.Context, scope SnajpagentReceiptScope, digest string) (snajpagentUpdateAdmissionRecord, error) {
	var record snajpagentUpdateAdmissionRecord
	if ctx.Err() != nil || !scope.valid() || !messageDigestPattern.MatchString(digest) {
		return record, sessionlaunch.ErrHeld
	}
	key := filepath.Base(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace))
	dir, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "snajpagent", key, "recovery")
	if err != nil {
		return record, err
	}
	defer dir.Close()
	file, err := openRetainedSnajpagentFile(dir, digest+".admitted")
	if err != nil {
		return record, err
	}
	defer file.Close()
	raw, err := readSnajpagentPrivateRecord(file, session.MaxManagedCohortLifecycleBytes)
	if err != nil || json.Unmarshal(raw, &record) != nil {
		return record, sessionlaunch.ErrHeld
	}
	canonical, err := record.encode()
	if err != nil || !bytes.Equal(raw, canonical) {
		return record, sessionlaunch.ErrHeld
	}
	return record, ctx.Err()
}

// Full Update uses the same qualified replay program before Stop and under
// stopped custody. Older installations have only the target's native reader.
func (s *Server) teamUpdateVerifier(ctx context.Context, source, target string) (string, error) {
	if s.config.SnajpagentNew.OpenUpdateRoomVerifier == nil {
		return filepath.Join(target, "bin", "snajpagent"), nil
	}
	return s.openSnajpagentUpdateRoomVerifier(ctx, source, target)
}

func (s *Server) openSnajpagentUpdateRoomVerifier(ctx context.Context, source, target string) (string, error) {
	open := s.config.SnajpagentNew.OpenUpdateRoomVerifier
	if open == nil {
		return "", sessionlaunch.ErrHeld
	}
	path, err := open(ctx, source, target)
	if err != nil || path == "" {
		return "", errors.Join(err, sessionlaunch.ErrHeld)
	}
	return path, nil
}

func verifySnajpagentRoomClose(ctx context.Context, plan *snajpagentColdPlan, admitted snajpagentUpdateAdmissionRecord, verifier string) error {
	writers := append([]snajpagentColdWriter{plan.lead}, plan.members...)
	if len(admitted.Cuts) != len(writers) {
		return sessionlaunch.ErrHeld
	}
	cut := plan.source.cut()
	if len(cut.Members)+1 != len(writers) {
		return sessionlaunch.ErrHeld
	}
	for i, writer := range writers {
		from, final := admitted.Cuts[i], cut.Lead.Journal
		if i != 0 {
			final = cut.Members[i-1].Journal
		}
		if final != writer.seal.Journal {
			return sessionlaunch.ErrHeld
		}
		if from == final {
			continue
		}
		prior := stop.Bound{Sequence: from.Sequence, End: from.End, SHA256: from.SHA256}
		from.Sequence, from.End, from.SHA256 = final.Sequence, final.End, final.SHA256
		if from != final || writer.pin == nil || writer.pin.Recheck(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		role := "member"
		if i == 0 {
			role = "lead"
		}
		if err := stop.VerifyRoomClose(ctx, final, prior, admitted.Routes[i], role, verifier); err != nil {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
		if err := writer.pin.Recheck(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Server) publishSnajpagentUpdateStoppedPlan(ctx context.Context, scope SnajpagentReceiptScope, plan *snajpagentColdPlan,
	expected lifecycleOperation, admittedDigest string, reentry bool, check func(context.Context) error,
) (sessionlaunch.ManagedColdResumeLink, error) {
	var zero sessionlaunch.ManagedColdResumeLink
	source := plan.source
	finalDigest := snajpagentUpdateSourceAdmissionSHA256(source)
	if finalDigest != admittedDigest {
		if source.Room == nil {
			return zero, sessionlaunch.ErrHeld
		}
		record, err := readSnajpagentUpdateAdmission(ctx, scope, admittedDigest)
		if err != nil || !record.valid(admittedDigest, source.UpdateTargetID, source.operationID(), source.Update.Predecessor, source.Room.Endpoint) {
			return zero, errors.Join(err, sessionlaunch.ErrHeld)
		}
		program, err := s.openSnajpagentUpdateRoomVerifier(ctx, source.Update.SourceApp, source.Update.TargetApp)
		if err != nil {
			return zero, err
		}
		if err := verifySnajpagentRoomClose(ctx, plan, record, program); err != nil {
			return zero, err
		}
	} else if reentry && source.Room != nil && s.config.SnajpagentNew.OpenUpdateRoomVerifier != nil {
		record, err := readSnajpagentUpdateAdmission(ctx, scope, admittedDigest)
		switch {
		case errors.Is(err, os.ErrNotExist):
			// A receipt already advanced to the final digest can only
			// reuse the immutable source that preceded its advance.
			raw, err := source.encode()
			if err != nil {
				return zero, err
			}
			if _, err := readSnajpagentTransferSource(ctx, scope, source.operationID(), planDigest(string(raw)), true); err != nil {
				return zero, err
			}
		case err != nil || !record.valid(admittedDigest, source.UpdateTargetID, source.operationID(), source.Update.Predecessor, source.Room.Endpoint):
			return zero, errors.Join(err, sessionlaunch.ErrHeld)
		}
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	published, err := publishSnajpagentColdSource(ctx, scope, source)
	if err != nil {
		return zero, err
	}
	if finalDigest != admittedDigest {
		verifyPublished := func(ctx context.Context) error {
			_, err := readSnajpagentTransferSource(ctx, scope, published.OperationID, published.SourceSHA256, true)
			return err
		}
		if err := s.advanceSnajpagentUpdateCut(ctx, scope, expected, admittedDigest, finalDigest, check, verifyPublished); err != nil {
			return zero, err
		}
	}
	return published, nil
}

func (s *Server) advanceSnajpagentUpdateCut(ctx context.Context, scope SnajpagentReceiptScope, expected lifecycleOperation,
	admitted, final string, check, verifyPublished func(context.Context) error,
) error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	current, exists := s.operations[expected.Slug]
	saved, found, err := readSnajpagentUpdateReceipt(scope)
	if err != nil || !exists || !found || !sameLifecycleOperation(saved, current) ||
		!sameLifecycleRequest(current, expected) || current.State != "running" || current.Phase != "stopping" ||
		!current.Options.JournalExpected || current.Options.JournalEvidence != admitted ||
		s.restartUpdateSessionTarget(expected.Slug) != current.Options.SessionTargetID {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	if err := check(ctx); err != nil {
		return err
	}
	if err := verifyPublished(ctx); err != nil {
		return err
	}
	if err := snajpagentRestartAdmissionError(ctx); err != nil {
		return err
	}
	current.Options.JournalEvidence = final
	if err := s.replaceLifecycleOperationLocked(expected.Slug, current); err != nil {
		// The receipt rename may already be visible. Reconcile the exact
		// write in memory and return the failure before this invocation
		// can arm the successor.
		renamed, found, readErr := readSnajpagentUpdateReceipt(scope)
		if readErr == nil && found && sameLifecycleOperation(renamed, current) &&
			verifyPublished(context.WithoutCancel(ctx)) == nil {
			s.operations[expected.Slug] = renamed.clone()
			s.operationRevisions[expected.Slug]++
			s.publishLifecycleSnapshot(expected.Slug, renamed, time.Time{})
		}
		return err
	}
	return snajpagentRestartAdmissionError(ctx)
}
