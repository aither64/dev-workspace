package stop

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os/exec"
	"strings"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

// RoomCloseRoute is the exact joined pair observed at the admitted watermark.
type RoomCloseRoute struct {
	Endpoint   string `json:"endpoint"`
	Connection string `json:"connection"`
	Generation uint64 `json:"generation"`
}

func (r RoomCloseRoute) Valid() bool {
	id, ok := strings.CutPrefix(r.Endpoint, "team/")
	return ok && lowerHex(id, 32) && lowerHex(r.Connection, 32) &&
		r.Generation > 0 && r.Generation < math.MaxInt64
}

type roomCloseRequest struct {
	Operation string            `json:"operation"`
	Directory evidenceIdentity  `json:"directory"`
	Journal   evidenceIdentity  `json:"journal"`
	From      wireEvidenceBound `json:"from"`
	Through   wireEvidenceBound `json:"through"`
	Role      string            `json:"role"`
	RoomCloseRoute
}

// VerifyRoomClose classifies the exact advanced interval. The caller retains
// the stopped pin, and independently proves settlement with the target reader.
func VerifyRoomClose(ctx context.Context, final ownerlaunch.StoppedJournalSnapshot, from Bound, route RoomCloseRoute, role, verifier string) error {
	through := Bound{Sequence: final.Sequence, End: final.End, SHA256: final.SHA256}
	if !route.Valid() || role != "lead" && role != "member" ||
		!validBound(from) || !validBound(through) || through.Sequence <= from.Sequence || through.End <= from.End ||
		!absoluteEvidencePath(final.Dotdir) || !absoluteEvidencePath(verifier) ||
		!lowerHex(final.Owner.SessionID, 32) || final.Directory.Inode == 0 || final.Journal.Inode == 0 {
		return ErrConflict
	}
	req := roomCloseRequest{Operation: "room_close", Directory: evidenceIdentity(final.Directory),
		Journal: evidenceIdentity(final.Journal), From: wireEvidenceBound(from), Through: wireEvidenceBound(through),
		Role: role, RoomCloseRoute: route}
	input, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, evidenceTimeout)
	defer cancel()
	var output evidenceFrame
	cmd := exec.CommandContext(ctx, verifier, "--internal-stop-evidence-v1", final.Dotdir, final.Owner.SessionID)
	cmd.Dir, cmd.Env = "/", []string{}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(input), &output
	cmd.WaitDelay = evidencePipeDelay
	if err := cmd.Run(); err != nil || output.overflow {
		return evidenceHold(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return decodeRoomClose(output.data[:output.used], final.Owner.SessionID, req)
}

func decodeRoomClose(frame []byte, sessionID string, req roomCloseRequest) error {
	if !utf8.Valid(frame) || len(frame) == 0 || frame[len(frame)-1] != '\n' || bytes.ContainsAny(frame[:len(frame)-1], "\r\n") {
		return ErrConflict
	}
	f := evidenceObjectLimit(frame, 10)
	if len(f) != 10 || evidenceValue[string](f["type"]) != "room_close" || evidenceValue[string](f["session_id"]) != sessionID ||
		!sameEvidenceIdentity(f["directory"], req.Directory) || !sameEvidenceIdentity(f["journal"], req.Journal) ||
		!sameEvidenceBound(f["from"], req.From) || !sameEvidenceBound(f["through"], req.Through) ||
		evidenceValue[string](f["role"]) != req.Role || evidenceValue[string](f["endpoint"]) != req.Endpoint ||
		evidenceValue[string](f["connection"]) != req.Connection || evidenceValue[uint64](f["generation"]) != req.Generation {
		return ErrConflict
	}
	return nil
}
