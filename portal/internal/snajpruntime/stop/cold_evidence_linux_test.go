package stop

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSettledEOFReplyRequiresExactOwnerFilesAndFrame(t *testing.T) {
	session := strings.Repeat("a", 32)
	request := settledEOFRequest{Operation: "settled_eof", InstanceID: strings.Repeat("b", 32),
		Directory: evidenceIdentity{Device: 1, Inode: 2}, Lock: evidenceIdentity{Device: 1, Inode: 3},
		Journal: evidenceIdentity{Device: 1, Inode: 4}}
	bound := wireEvidenceBound{Sequence: 6, End: 10, SHA256: strings.Repeat("c", 64)}
	frame := map[string]any{"type": "settled_eof", "session_id": session, "instance_id": request.InstanceID,
		"directory": request.Directory, "lock": request.Lock, "journal": request.Journal, "through": bound}
	decode := func(t *testing.T, data map[string]any, newline bool) error {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		if newline {
			raw = append(raw, '\n')
		}
		cut, _, err := decodeSettledEOF(raw, session, request)
		if err == nil && (cut.Sequence != bound.Sequence || cut.End != bound.End || cut.SHA256 != bound.SHA256) {
			t.Fatal("cold frontier was changed in decoding")
		}
		return err
	}
	if err := decode(t, frame, true); err != nil {
		t.Fatal(err)
	}
	frame["type"] = "update_eof"
	if err := decode(t, frame, true); err == nil {
		t.Fatal("Cold accepted Update proof")
	}
	request.Operation = "update_eof"
	if err := decode(t, frame, true); err != nil {
		t.Fatalf("exact Update proof refused: %v", err)
	}
	frame["type"] = "settled_eof"
	if err := decode(t, frame, true); err == nil {
		t.Fatal("Update accepted Cold proof")
	}
	for _, op := range []string{"archive_eof", "team_update", "live_update"} {
		request.Operation = op
		if err := decode(t, frame, true); err == nil {
			t.Fatal("crossed replay mode accepted")
		}
		frame["type"] = op
		if err := decode(t, frame, true); err != nil {
			t.Fatal(err)
		}
	}
	request.Operation = "team_update"
	if err := decode(t, frame, true); err == nil {
		t.Fatal("live replay substituted for stopped custody")
	}
	request.Operation = "settled_eof"
	frame["type"] = "settled_eof"
	if err := decode(t, frame, false); err == nil {
		t.Fatal("missing final newline accepted")
	}
	frame["auth_revision"] = strings.Repeat("d", 32) + ".1.2.3.4"
	if err := decode(t, frame, true); err != nil {
		t.Fatalf("valid private revision refused: %v", err)
	}
	request.Operation = "room_relay"
	frame["type"] = request.Operation
	frame["relay"] = []string{bound.SHA256}
	if decode(t, frame, true) == nil {
		t.Fatal("accepted unsolicited Room evidence")
	}
	request.roomRelay = &roomRelay{Endpoint: "room", Peers: []string{"peer"}, Outgoing: true}
	wire, err := json.Marshal(request)
	if err != nil || len(evidenceObjectLimit(wire, 8)) != 8 {
		t.Fatal("missing relay request fields")
	}
	if err := decode(t, frame, true); err != nil || len(request.results) != 1 || request.results[0] != bound.SHA256 {
		t.Fatalf("relay reply: %v", err)
	}
	for _, bad := range []any{nil, []string{"short"}, []string{bound.SHA256, bound.SHA256}} {
		frame["relay"] = bad
		if decode(t, frame, true) == nil {
			t.Fatal("accepted malformed relay reply")
		}
	}
	request.roomRelay = nil
	delete(frame, "relay")
	request.Operation = "settled_eof"
	frame["type"] = request.Operation
	frame["auth_revision"] = "wrong:" + frame["auth_revision"].(string)
	if err := decode(t, frame, true); err == nil {
		t.Fatal("invalid private revision accepted")
	}
	delete(frame, "auth_revision")
	frame["lock"] = request.Journal
	if err := decode(t, frame, true); err == nil {
		t.Fatal("crossed lock accepted")
	}
	frame["lock"] = request.Lock
	frame["instance_id"] = session
	if err := decode(t, frame, true); err == nil {
		t.Fatal("wrong original writer accepted")
	}
}
