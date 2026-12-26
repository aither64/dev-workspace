package stop

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

// TeamAdmission binds existing public receipts to their authenticated issuers.
// The final interval belongs to the owner named in the evidence request.
type TeamAdmission struct {
	Prior  []TeamIssuer          `json:"prior"`
	Direct map[uint64]TeamDirect `json:"direct"`
}

type TeamIssuer struct {
	Instance string                      `json:"instance"`
	Through  sessionview.DirectWatermark `json:"through"`
}

type TeamDirect struct {
	Request  string `json:"request"`
	Instance string `json:"instance"`
}

// teamReplay is sent only to the selected target, never a public reader.
// Check the frozen launch and origin without opening a new owner.
type teamReplay struct {
	TeamAdmission
	Config  string                     `json:"config"`
	Digest  string                     `json:"digest"`
	Auth    string                     `json:"auth"`
	Goals   bool                       `json:"goals"`
	Request string                     `json:"request,omitempty"`
	Initial uint64                     `json:"initial,omitempty"`
	Startup *sessionview.StartupAnchor `json:"startup,omitempty"`
}

type settledEOFRequest struct {
	Launch     *teamReplay      `json:"launch,omitempty"`
	Operation  string           `json:"operation"`
	InstanceID string           `json:"instance_id"`
	Directory  evidenceIdentity `json:"directory"`
	Lock       evidenceIdentity `json:"lock"`
	Journal    evidenceIdentity `json:"journal"`
}

// ReadSettledEOF calls the qualified writer's passive cold evidence operation.
// The caller retains the old owner, host loss and stopped OFD proof throughout.
func ReadSettledEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot) (sessionview.DirectWatermark, string, error) {
	return readNativeEOF(ctx, source, source.Executable, "settled_eof", nil)
}

// ReadUpdateEOF uses the independently qualified target verifier while
// retaining the original producer and its exact stopped files in source.
// It verifies stopped custody, the startup chain, physical EOF and decoded
// eligibility. Protected history and native restore require separate proof.
func ReadUpdateEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier string) (sessionview.DirectWatermark, string, error) {
	return readNativeEOF(ctx, source, verifier, "update_eof", nil)
}

// ReadTeamUpdateEOF runs the same native restore check under the old
// writer lock before Stop and under stopped custody after Room teardown.
// Live evidence never substitutes for the stopped lock or proves release.
func ReadTeamUpdateEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier string,
	native ownerlaunch.Request, initial uint64, request string, startup sessionview.StartupAnchor, live bool, admission TeamAdmission,
) (sessionview.DirectWatermark, string, error) {
	launch := &teamReplay{TeamAdmission: admission, Config: native.ConfigPath, Digest: native.ConfigDigest, Auth: native.AuthDirectory, Goals: native.GoalPolicyV1}
	if native.Dotdir != source.Dotdir || native.Executable != source.Executable || !absoluteEvidencePath(launch.Config) ||
		!absoluteEvidencePath(launch.Auth) || !lowerHex(launch.Digest, 64) || !lowerHex(native.HostContextSHA256, 64) || native.AllowPrimarySelection {
		return sessionview.DirectWatermark{}, "", ErrConflict
	}
	if native.IRCStartupPeer {
		if !startup.Valid() || startup.ContextSHA256 != native.HostContextSHA256 || initial != 0 || request != "" || launch.Goals {
			return sessionview.DirectWatermark{}, "", ErrConflict
		}
		launch.Startup = &startup
	} else {
		if startup != (sessionview.StartupAnchor{}) || !native.FixedPrimarySelection || initial == 0 || !lowerHex(request, 32) {
			return sessionview.DirectWatermark{}, "", ErrConflict
		}
		launch.Initial, launch.Request = initial, request
	}
	operation := "team_update"
	if live {
		operation = "live_update"
	}
	return readNativeEOF(ctx, source, verifier, operation, launch)
}

func readNativeEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier, operation string, launch *teamReplay) (sessionview.DirectWatermark, string, error) {
	var zero sessionview.DirectWatermark
	if !absoluteEvidencePath(source.Executable) || !absoluteEvidencePath(source.Dotdir) || !absoluteEvidencePath(verifier) ||
		!lowerHex(source.Owner.SessionID, 32) || !lowerHex(source.Owner.InstanceID, 32) {
		return zero, "", ErrConflict
	}
	req := settledEOFRequest{Launch: launch, Operation: operation, InstanceID: source.Owner.InstanceID,
		Directory: evidenceIdentity(source.Directory), Lock: evidenceIdentity(source.Lock), Journal: evidenceIdentity(source.Journal)}
	input, err := json.Marshal(req)
	if err != nil {
		return zero, "", err
	}
	timeout := evidenceTimeout
	if launch != nil {
		if len(input) > 2<<20 {
			return zero, "", ErrConflict
		}
		timeout = 16 * time.Second // Native replay has a 15 second deadline.
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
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
