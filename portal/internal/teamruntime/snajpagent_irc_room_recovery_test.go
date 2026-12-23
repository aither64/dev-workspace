package teamruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
)

func TestSnajpagentIRCRoomRecoveryCAS(t *testing.T) {
	ctx := t.Context()
	roster := snajpagentStartupRosterForTest(t)
	store, err := NewStore(t.TempDir(), roster.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := store.LockOperation(ctx, roster.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := monitoroperation.WritePiRecord(store.path(roster.Slug), roster, maxRosterBytes); err != nil {
		t.Fatal(err)
	}
	grant := SnajpagentIRCRoom{
		Generation: strings.Repeat("a", 32), State: "enabled", RosterRevision: roster.Revision,
		Endpoint: "team/" + strings.Repeat("b", 32), SupervisorSHA256: strings.Repeat("c", 64),
		Owners: []SnajpagentIRCRoomOwner{
			{"lead", strings.Repeat("d", 64), strings.Repeat("e", 32), strings.Repeat("f", 32)},
			{"implementer0", strings.Repeat("5", 64), roster.Members[0].Ready.SessionID, roster.Members[0].Ready.InstanceID},
		},
	}
	check := context.Context.Err
	write := func(before SnajpagentRoster, next SnajpagentIRCRoom) SnajpagentRoster {
		t.Helper()
		current, err := store.WriteSnajpagentIRCRoomRecovery(ctx, before, next, check)
		if err != nil {
			t.Fatal(err)
		}
		persisted, err := store.LoadSnajpagentRoomRecovery(roster.Slug)
		if err != nil || !reflect.DeepEqual(persisted, current) {
			t.Fatalf("read back recovery state: %v", err)
		}
		return current
	}
	refuse := func(reason string, before SnajpagentRoster, next SnajpagentIRCRoom) {
		t.Helper()
		if _, err := store.WriteSnajpagentIRCRoomRecovery(ctx, before, next, check); err == nil {
			t.Fatalf("accepted %s", reason)
		}
	}
	derive := func(before SnajpagentRoster) SnajpagentIRCRoom {
		t.Helper()
		next, err := NextSnajpagentIRCRoomEpoch(before, grant)
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	first := derive(roster)
	if _, err := store.WriteSnajpagentIRCRoom(ctx, roster, first, check); err == nil {
		t.Fatal("ordinary Room writer enabled the capable shape")
	}
	firstRoster := write(roster, first)
	if _, err := store.LoadSnajpagent(roster.Slug); err == nil {
		t.Fatal("ordinary roster reader accepted the capable record")
	}
	refuse("stale empty roster", roster, first)
	encoded, err := json.Marshal(firstRoster)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeRosterRecord(encoded); err == nil {
		t.Fatal("ordinary inventory decoder accepted the capable record")
	}
	for _, invalid := range [][2]string{
		{`"epoch":1`, `"epoch":0`}, {`"epoch":1`, `"epoch":1,"epoch":1`},
		{`"epoch":1`, `"epoch":2`}, {`"epoch":1`, `"epoch":"1"`},
		{`"desired":"joined"`, `"desired":"withdrawn"`}, {`"desired":"joined"`, `"enabled":true`},
		{`"desired":"joined"`, `"desired":null`},
	} {
		var decoded SnajpagentRoster
		bad := bytes.Replace(encoded, []byte(invalid[0]), []byte(invalid[1]), 1)
		if err := monitoroperation.DecodePiRecord(bad, &decoded, maxRosterBytes); err == nil && decoded.Validate() == nil {
			t.Fatalf("accepted malformed capable Room %s", invalid[1])
		}
	}
	for epoch := uint64(1); epoch <= 2; epoch++ {
		active := *firstRoster.RoomIRC
		closing := active
		closing.State = "closing"
		closed := write(firstRoster, closing)
		finished := closing
		finished.State = "revoked"
		if _, err := store.WriteSnajpagentIRCRoomRecovery(ctx, closed, finished, func(context.Context) error {
			return errors.New("joint Release unproved")
		}); err == nil {
			t.Fatal("revoked without the release verifier")
		}
		retired := write(closed, finished)
		next := derive(retired)
		if next.Recovery.Epoch != epoch+1 || next.Recovery.PreviousGeneration != active.Generation ||
			next.Generation == active.Generation || next.RosterRevision != active.RosterRevision || !reflect.DeepEqual(next.Owners, active.Owners) {
			t.Fatal("successor lost original scope or reused an epoch")
		}
		refuse("publication before retirement", closed, next)
		refuse("reuse of retired generation", retired, active)
		wrong := next
		wrong.Owners = append([]SnajpagentIRCRoomOwner(nil), wrong.Owners...)
		wrong.Owners[0].Instance = strings.Repeat("0", 32)
		refuse("crossed owner", retired, wrong)
		if epoch == 2 {
			withdrawn := finished
			recovery := *withdrawn.Recovery
			recovery.Desired = SnajpagentRoomWithdrawn
			withdrawn.Recovery = &recovery
			terminal := write(retired, withdrawn)
			refuse("stale CAS after withdrawal", retired, next)
			refuse("override of explicit withdrawal", terminal, next)
			break
		}
		firstRoster = write(retired, next)
	}
}
