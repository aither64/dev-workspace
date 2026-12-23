package stop

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type settledEOFRequest struct {
	Operation  string           `json:"operation"`
	InstanceID string           `json:"instance_id"`
	Directory  evidenceIdentity `json:"directory"`
	Lock       evidenceIdentity `json:"lock"`
	Journal    evidenceIdentity `json:"journal"`
}

// ReadSettledEOF calls the qualified writer's passive cold evidence operation.
// The caller retains the old owner, host loss and stopped OFD proof throughout.
func ReadSettledEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot) (sessionview.DirectWatermark, string, error) {
	return readStoppedEOF(ctx, source, source.Executable, "settled_eof")
}

// ReadUpdateEOF uses the independently qualified target verifier while
// retaining the original producer and its exact stopped files in source.
// It verifies stopped custody, the startup chain, physical EOF and decoded
// eligibility. Protected history and native restore require separate proof.
func ReadUpdateEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier string) (sessionview.DirectWatermark, string, error) {
	return readStoppedEOF(ctx, source, verifier, "update_eof")
}

func readStoppedEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier, operation string) (sessionview.DirectWatermark, string, error) {
	var zero sessionview.DirectWatermark
	if !absoluteEvidencePath(source.Executable) || !absoluteEvidencePath(source.Dotdir) || !absoluteEvidencePath(verifier) ||
		!lowerHex(source.Owner.SessionID, 32) || !lowerHex(source.Owner.InstanceID, 32) {
		return zero, "", ErrConflict
	}
	req := settledEOFRequest{Operation: operation, InstanceID: source.Owner.InstanceID,
		Directory: evidenceIdentity(source.Directory), Lock: evidenceIdentity(source.Lock), Journal: evidenceIdentity(source.Journal)}
	input, err := json.Marshal(req)
	if err != nil {
		return zero, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, evidenceTimeout)
	defer cancel()
	var output evidenceFrame
	cmd := exec.CommandContext(ctx, verifier, "--internal-stop-evidence-v1", source.Dotdir, source.Owner.SessionID)
	cmd.Dir, cmd.Env = "/", []string{}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(input), &output
	cmd.WaitDelay = evidencePipeDelay
	err = cmd.Run()
	if ctx.Err() != nil {
		return zero, "", ctx.Err()
	}
	if err != nil || output.overflow {
		return zero, "", ErrHeld
	}
	return decodeSettledEOF(output.data[:output.used], source.Owner.SessionID, req)
}

func decodeSettledEOF(frame []byte, sessionID string, req settledEOFRequest) (sessionview.DirectWatermark, string, error) {
	var zero sessionview.DirectWatermark
	if !utf8.Valid(frame) || len(frame) == 0 || frame[len(frame)-1] != '\n' || bytes.ContainsAny(frame[:len(frame)-1], "\r\n") {
		return zero, "", ErrConflict
	}
	fields := evidenceObject(frame)
	if evidenceValue[string](fields["type"]) != req.Operation || evidenceValue[string](fields["session_id"]) != sessionID ||
		evidenceValue[string](fields["instance_id"]) != req.InstanceID || !sameEvidenceIdentity(fields["directory"], req.Directory) ||
		!sameEvidenceIdentity(fields["lock"], req.Lock) || !sameEvidenceIdentity(fields["journal"], req.Journal) {
		return zero, "", ErrConflict
	}
	revision := evidenceValue[string](fields["auth_revision"])
	if len(fields) != 7 && (len(fields) != 8 || strings.ContainsRune(revision, ':') ||
		!ownerlaunch.ResumeCutHasAuthRevision(":"+revision)) {
		return zero, "", ErrConflict
	}
	through := evidenceObject(fields["through"])
	bound := Bound{Sequence: evidenceValue[uint64](through["seq"]), End: evidenceValue[uint64](through["end"]),
		SHA256: evidenceValue[string](through["sha256"])}
	if len(through) != 3 || !validBound(bound) {
		return zero, "", ErrConflict
	}
	return sessionview.DirectWatermark(bound), revision, nil
}
