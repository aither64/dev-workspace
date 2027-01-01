package teamruntime

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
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
	firstRoster, err := store.WriteInitialSnajpagentIRCRoomRecovery(ctx, roster, grant, check)
	if err != nil || !reflect.DeepEqual(firstRoster.RoomIRC, &first) {
		t.Fatalf("initial capable policy: %v", err)
	}
	legacy, err := store.LoadSnajpagent(roster.Slug)
	if err != nil || legacy.RoomIRC.Recovery != nil ||
		inputdelivery.Digest(legacy) != inputdelivery.Digest(firstRoster) {
		t.Fatalf("changed canonical roster or digest: %v", err)
	}
	refuse("stale empty roster", roster, first)
	encoded, err := os.ReadFile(store.path(roster.Slug))
	if err != nil {
		t.Fatal(err)
	}
	record, err := DecodeRosterRecord(encoded)
	if err != nil || !reflect.DeepEqual(record.Snajpagent, &legacy) || bytes.Contains(encoded, []byte(`"recovery"`)) {
		t.Fatalf("ordinary inventory cannot read canonical bytes: %v", err)
	}
	nested := bytes.Replace(encoded, []byte(`"roomIrc":{`),
		[]byte(`"roomIrc":{"recovery":{"epoch":1,"desired":"joined"},`), 1)
	if _, err := DecodeRosterRecord(nested); err == nil {
		t.Fatal("strict inventory accepted the retired nested format")
	}
	private, err := os.ReadFile(store.snajpagentRoomBindingPath(roster))
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][2]string{
		{`"epoch":1`, `"epoch":0`}, {`"epoch":1`, `"epoch":1,"epoch":1`},
		{`"epoch":1`, `"epoch":2`}, {`"epoch":1`, `"epoch":"1"`},
		{`"desired":"joined"`, `"desired":"withdrawn"`}, {`"desired":"joined"`, `"enabled":true`},
		{`"desired":"joined"`, `"desired":null`},
		{first.Generation, strings.Repeat("0", 32)},
	} {
		bad := bytes.Replace(private, []byte(invalid[0]), []byte(invalid[1]), 1)
		if err := os.WriteFile(store.snajpagentRoomBindingPath(roster), bad, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LoadSnajpagentRoomRecovery(roster.Slug); err == nil {
			t.Fatalf("accepted malformed or crossed private binding %s", invalid[1])
		}
		if _, err := store.LoadSnajpagent(roster.Slug); err != nil {
			t.Fatalf("private damage affected ordinary reader: %v", err)
		}
	}
	if err := os.WriteFile(store.snajpagentRoomBindingPath(roster), private, 0600); err != nil {
		t.Fatal(err)
	}
	combined := *firstRoster.RoomIRC
	combined.State = "closing"
	withdraw := *combined.Recovery
	withdraw.Desired = SnajpagentRoomWithdrawn
	combined.Recovery = &withdraw
	checksBeforeRefusal := 0
	if _, err := store.WriteSnajpagentIRCRoomRecovery(ctx, firstRoster, combined, func(context.Context) error {
		checksBeforeRefusal++
		return nil
	}); err == nil || checksBeforeRefusal != 0 {
		t.Fatalf("combined phase/withdrawal reached the CAS: checks=%d err=%v", checksBeforeRefusal, err)
	}
	if current, err := store.LoadSnajpagentRoomRecovery(roster.Slug); err != nil || !reflect.DeepEqual(current, firstRoster) {
		t.Fatalf("refused combined write changed current epoch: %v", err)
	}
	for epoch := uint64(1); epoch <= 2; epoch++ {
		active := *firstRoster.RoomIRC
		closing := active
		closing.State = "closing"
		var closed SnajpagentRoster
		if epoch == 2 {
			// A legacy lifecycle coordinator can change only the canonical
			// phase while the original aware owner retains the same binding.
			raw := firstRoster
			raw.RoomIRC = &closing
			if err := monitoroperation.WritePiRecord(store.path(roster.Slug), raw, maxRosterBytes); err != nil {
				t.Fatal(err)
			}
			closed, err = store.LoadSnajpagentRoomRecovery(roster.Slug)
			if err != nil || !reflect.DeepEqual(closed, raw) {
				t.Fatalf("canonical closing lost the original binding: %v", err)
			}
		} else {
			closed = write(firstRoster, closing)
		}
		finished := closing
		finished.State = "revoked"
		if _, err := store.WriteSnajpagentIRCRoomRecovery(ctx, closed, finished, func(context.Context) error {
			return errors.New("joint Release unproved")
		}); err == nil {
			t.Fatal("revoked without the release verifier")
		}
		if epoch == 2 {
			recovery := *closing.Recovery
			recovery.Desired = SnajpagentRoomWithdrawn
			closing.Recovery = &recovery
			withdrawn := write(closed, closing)
			if inputdelivery.Digest(withdrawn) != inputdelivery.Digest(closed) {
				t.Fatal("withdrawal changed the canonical roster")
			}
			slots, err := store.readSnajpagentRoomBindings(roster)
			if err != nil {
				t.Fatal(err)
			}
			reversed := slots
			reversed.Prior, reversed.Prepared = reversed.Prepared, reversed.Prior
			if err := monitoroperation.WritePiRecord(store.snajpagentRoomBindingPath(roster), reversed, maxSnajpagentRoomBindingBytes); err != nil {
				t.Fatal(err)
			}
			if _, err := store.LoadSnajpagentRoomRecovery(roster.Slug); err == nil {
				t.Fatal("reversed withdrawal slots resurrected a joined desire")
			}
			if err := monitoroperation.WritePiRecord(store.snajpagentRoomBindingPath(roster), slots, maxSnajpagentRoomBindingBytes); err != nil {
				t.Fatal(err)
			}
			finished.Recovery = &recovery
			closed = withdrawn
		}
		retired := write(closed, finished)
		if epoch == 2 {
			if _, err := NextSnajpagentIRCRoomEpoch(retired, grant); err == nil {
				t.Fatal("override of explicit withdrawal")
			}
			if _, err := store.WriteInitialSnajpagentIRCRoomRecovery(ctx, retired, grant, check); err == nil {
				t.Fatal("same creator used the explicit new launch path")
			}
			newCreator := grant
			newCreator.SupervisorSHA256 = strings.Repeat("7", 64)
			replaced, err := store.WriteInitialSnajpagentIRCRoomRecovery(ctx, retired, newCreator, check)
			if err != nil || replaced.RoomIRC.Recovery.Epoch != 1 || replaced.RoomIRC.Recovery.PreviousGeneration != "" ||
				replaced.RoomIRC.Generation == retired.RoomIRC.Generation {
				t.Fatalf("authorized fresh successor could not publish epoch one: %v", err)
			}
			break
		}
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

		checks := 0
		interrupt := errors.New("stop after private sync")
		if _, err := store.WriteSnajpagentIRCRoomRecovery(ctx, retired, next, func(context.Context) error {
			checks++
			if checks == 3 {
				return interrupt
			}
			return nil
		}); !errors.Is(err, interrupt) {
			t.Fatalf("interrupted publication did not stop after private sync: %v", err)
		}
		if observed, err := store.LoadSnajpagentRoomRecovery(roster.Slug); err != nil || !reflect.DeepEqual(observed, retired) {
			t.Fatalf("prepared generation displaced the committed one: %v", err)
		}
		firstRoster = write(retired, next)
	}
}

func TestSnajpagentIRCRoomAppend(t *testing.T) {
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
	grant := SnajpagentIRCRoom{Generation: strings.Repeat("a", 32), State: "enabled", RosterRevision: roster.Revision,
		Endpoint: "team/" + strings.Repeat("b", 32), SupervisorSHA256: strings.Repeat("c", 64), Owners: []SnajpagentIRCRoomOwner{
			{"lead", strings.Repeat("d", 64), strings.Repeat("e", 32), strings.Repeat("f", 32)},
			{"implementer0", strings.Repeat("5", 64), roster.Members[0].Ready.SessionID, roster.Members[0].Ready.InstanceID},
		}}
	initial, err := store.WriteInitialSnajpagentIRCRoomRecovery(ctx, roster, grant, context.Context.Err)
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.LoadSnajpagent(roster.Slug)
	if err != nil {
		t.Fatal(err)
	}
	added := before
	added.Revision++
	m := before.Members[0]
	m.Index = 1
	m.Selection.Address = "implementer1"
	m.AddID = "12345678-1234-4234-8234-123456789abd"
	m.Incarnation = strings.Repeat("7", 64)
	m.PriorBindingRevision, m.PriorRosterRevision = 5, 2
	peer := *m.Ready
	m.Ready = nil
	added.Members = append([]SnajpagentRosterMember{before.Members[0]}, m)
	verify := func(ctx context.Context, member SnajpagentRosterMember) error {
		if member.AddID != m.AddID {
			t.Fatal("verified the wrong peer")
		}
		return ctx.Err()
	}
	check := func(prev, next SnajpagentRoster) {
		t.Helper()
		if err := store.PublishSnajpagentRoster(ctx, &prev, next, verify); err != nil {
			t.Fatal(err)
		}
		got, err := store.LoadSnajpagentRoomRecovery(next.Slug)
		if err != nil || !reflect.DeepEqual(got.RoomIRC.Recovery, initial.RoomIRC.Recovery) ||
			!reflect.DeepEqual(got.RoomIRC.Owners, next.RoomIRC.Owners) || got.RoomIRC.Generation != initial.RoomIRC.Generation {
			t.Fatalf("room changed: %v", err)
		}
	}
	check(before, added)
	ready := added
	ready.Revision++
	peer.RosterRevision, peer.BindingRevision = 4, 7
	peer.SessionID, peer.InstanceID = strings.Repeat("3", 32), strings.Repeat("4", 32)
	ready.Members = append([]SnajpagentRosterMember(nil), added.Members...)
	ready.Members[1].Ready = &peer
	room := *added.RoomIRC
	room.RosterRevision = 4
	room.Owners = append(append([]SnajpagentIRCRoomOwner(nil), room.Owners...), SnajpagentIRCRoomOwner{"implementer1", strings.Repeat("6", 64), peer.SessionID, peer.InstanceID})
	ready.RoomIRC = &room
	room.Owners[0].WorkerSHA256 = strings.Repeat("7", 64)
	if err := store.PublishSnajpagentRoster(ctx, &added, ready, verify); err == nil {
		t.Fatal("replaced existing lead")
	}
	room.Owners[0] = before.RoomIRC.Owners[0]
	check(added, ready)
	lead := session.BackendBinding{Revision: 3, State: "ready", Backend: before.Backend, BackendContract: before.BackendContract,
		Workspace: before.Workspace, Slug: before.Slug, CreationReceiptID: before.RootCreationID, SessionIncarnation: before.SessionIncarnation,
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: before.LeadIncarnation, NativeID: grant.Owners[0].Session, State: "ready"}}}
	for _, pair := range []struct{ seen, staged, committed SnajpagentRoster }{
		{before, added, before}, {before, added, added}, {added, ready, added}, {added, ready, ready}, {before, ready, ready},
	} {
		binding, err := pair.committed.binding(lead)
		if err != nil || !pair.staged.ContinuesRoom(pair.seen, binding) {
			t.Fatalf("watch cut during append %d/%d: %v", pair.staged.Revision, binding.Revision, err)
		}
		binding.Conversations[1].NativeID = strings.Repeat("9", 32)
		if pair.staged.ContinuesRoom(pair.seen, binding) {
			t.Fatal("watch admitted changed binding")
		}
	}
	bound, err := ready.binding(lead)
	if err != nil {
		t.Fatal(err)
	}
	room.Owners[0].WorkerSHA256 = strings.Repeat("7", 64)
	if ready.ContinuesRoom(before, bound) {
		t.Fatal("watch admitted changed writer")
	}
	room.Owners[0] = before.RoomIRC.Owners[0]
	for _, split := range []struct{ staged, committed SnajpagentRoster }{{added, before}, {ready, added}} {
		prior, ok := split.staged.BeforeRoomPublication(split.committed.Revision + 3)
		if !ok || !reflect.DeepEqual(prior, &split.committed) {
			t.Fatal("reload lost the last committed team")
		}
		if _, ok := split.staged.BeforeRoomPublication(split.committed.Revision + 2); ok {
			t.Fatal("accepted multiple missing publications")
		}
	}
	if prior, ok := ready.BeforeLastPeerReady(m.Selection.Address, m.AddID); !ok || !reflect.DeepEqual(prior, &added) {
		t.Fatal("cannot recover Ready before binding publication")
	}
	if _, ok := ready.BeforeLastPeerReady(m.Selection.Address, before.Members[0].AddID); ok {
		t.Fatal("another UUID recovered Ready")
	}
}
