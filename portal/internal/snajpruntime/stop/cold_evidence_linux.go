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

type roomRelay struct {
	After    uint64   `json:"after,omitempty"`
	Endpoint string   `json:"endpoint"`
	Peers    []string `json:"peers"`
	Outgoing bool     `json:"outgoing"`
	results  []string
}

type settledEOFRequest struct {
	*roomRelay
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

// VerifyArchiveEOF proves native shutdown eligibility at the exact
// authenticated journal boundary. The caller retains the live owner or
// stopped reader pin for the entire check.
func VerifyArchiveEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier string, live bool) error {
	operation := "settled_eof"
	if live {
		operation = "archive_eof"
	}
	bound, _, err := readNativeEOF(ctx, source, verifier, operation, nil)
	if err != nil {
		return err
	}
	if bound != (sessionview.DirectWatermark{Sequence: source.Sequence, End: source.End, SHA256: source.SHA256}) {
		return ErrConflict
	}
	return nil
}

// VerifyFailedTurnEOF checks for a closed provider failure at the live
// cut. A peer still needs the two-sided Room relay check before Stop.
func VerifyFailedTurnEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier string, peer bool) error {
	operation := "failed_eof"
	if peer {
		operation = "peer_failed"
	}
	bound, revision, err := readNativeEOF(ctx, source, verifier, operation, nil)
	if err != nil {
		return err
	}
	if revision == "" || bound != (sessionview.DirectWatermark{Sequence: source.Sequence, End: source.End, SHA256: source.SHA256}) {
		return ErrConflict
	}
	return nil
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

// ReadRoomRelay returns one ordered digest per requested sender. Only a
// complete native scan at the already admitted live cut is usable. No
// message or digest becomes a delivery receipt or a persistent record.
func ReadRoomRelay(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier, endpoint string, peers []string, outgoing bool, after uint64) ([]string, error) {
	if after > source.Sequence || len(peers) == 0 || len(peers) > 8 || outgoing && len(peers) != 1 {
		return nil, ErrConflict
	}
	relay := &roomRelay{After: after, Endpoint: endpoint, Peers: peers, Outgoing: outgoing}
	bound, revision, err := runNativeEOF(ctx, source, verifier, "room_relay", nil, relay)
	if err != nil {
		return nil, err
	}
	if revision == "" || bound != (sessionview.DirectWatermark{Sequence: source.Sequence, End: source.End, SHA256: source.SHA256}) {
		return nil, ErrConflict
	}
	return relay.results, nil
}

func readNativeEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier, operation string, launch *teamReplay) (sessionview.DirectWatermark, string, error) {
	return runNativeEOF(ctx, source, verifier, operation, launch, nil)
}

func runNativeEOF(ctx context.Context, source ownerlaunch.StoppedJournalSnapshot, verifier, operation string, launch *teamReplay, relay *roomRelay) (sessionview.DirectWatermark, string, error) {
	var zero sessionview.DirectWatermark
	if !absoluteEvidencePath(source.Executable) || !absoluteEvidencePath(source.Dotdir) || !absoluteEvidencePath(verifier) ||
		!lowerHex(source.Owner.SessionID, 32) || !lowerHex(source.Owner.InstanceID, 32) {
		return zero, "", ErrConflict
	}
	req := settledEOFRequest{roomRelay: relay, Launch: launch, Operation: operation, InstanceID: source.Owner.InstanceID,
		Directory: evidenceIdentity(source.Directory), Lock: evidenceIdentity(source.Lock), Journal: evidenceIdentity(source.Journal)}
	input, err := json.Marshal(req)
	if err != nil {
		return zero, "", err
	}
	timeout := evidenceTimeout
	if relay != nil && len(input) > evidenceFrameLimit {
		return zero, "", ErrConflict
	}
	if launch != nil || relay != nil {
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
	fields := evidenceObjectLimit(frame, 9)
	if req.roomRelay != nil {
		if req.Operation != "room_relay" || len(fields) != 9 || json.Unmarshal(fields["relay"], &req.results) != nil || len(req.results) != len(req.Peers) {
			return zero, "", ErrConflict
		}
		for _, digest := range req.results {
			if !lowerHex(digest, 64) {
				return zero, "", ErrConflict
			}
		}
		delete(fields, "relay")
	}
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
