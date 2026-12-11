package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
)

func TestPiRuntimeUpgradeAuthorityRejectsUnprovenGenerationWithoutWriting(t *testing.T) {
	binding := backendBindingFixture()
	authority := backendAuthorityFixture()
	directory := filepath.Join(t.TempDir(), "authority")
	if err := PublishPiRuntimeAuthority(directory, binding, authority); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, binding.Slug+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublishPiRuntimeUpgradeAuthority(directory, binding, authority, piruntime.UpgradeProof{}); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatal("unproven successor published", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("failed successor proof changed authority", err)
	}
	changed := authority
	changed.Generation = strings.Repeat("f", 64)
	if err := PublishPiRuntimeAuthority(directory, binding, changed); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatal("ordinary publisher admitted successor", err)
	}
}

func TestBackendPublicationCASAndInterruptedProjection(t *testing.T) {
	ctx := context.Background()
	store := BackendBindingStore{Root: t.TempDir(), Workspace: "/srv/workspace"}
	reserved := backendBindingFixture()
	reserved.State = "creating"
	for i := range reserved.Conversations {
		reserved.Conversations[i].State, reserved.Conversations[i].NativeID = "creating", ""
	}
	created, err := store.Create(ctx, reserved)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := store.Create(ctx, reserved); err != nil || !reflect.DeepEqual(created, replay) {
		t.Fatalf("creation replay changed identity: %#v %v", replay, err)
	}
	conflict := reserved
	conflict.CreationReceiptID = "different-owner"
	if _, err := store.Create(ctx, conflict); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("foreign create: %v", err)
	}
	authorityDirectory := filepath.Join(t.TempDir(), "authority")
	authority := backendAuthorityFixture()
	authority.State = "starting"
	if err := PublishPiRuntimeAuthority(authorityDirectory, created, authority); err != nil {
		t.Fatal(err)
	}
	ready := created
	ready.Conversations = append([]BackendConversation(nil), created.Conversations...)
	ready.State, ready.Revision = "ready", 2
	ready.Conversations[0].State, ready.Conversations[0].NativeID = "ready", "native-lead"
	wrongReceipt := ready
	wrongReceipt.CreationReceiptID = "different-owner"
	if _, err := store.CompareAndSwap(ctx, 1, wrongReceipt); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("CAS replaced the creation receipt: %v", err)
	}
	committed, err := store.CompareAndSwap(ctx, 1, ready)
	if err != nil {
		t.Fatal(err)
	}
	if committed.Conversations[1].State != "creating" {
		t.Fatal("root readiness invented a ready member")
	}
	added := committed
	added.Conversations = append(append([]BackendConversation(nil), committed.Conversations...),
		BackendConversation{Address: "implementer3", Incarnation: strings.Repeat("d", 64), State: "creating"})
	added.Revision++
	added.CreationReceiptID = "different-owner"
	if _, err := store.AppendReserved(ctx, committed.Revision, added); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("Add replaced the creation receipt: %v", err)
	}
	// Simulate the crash boundary after binding publication and before live
	// projection. The mismatch must keep dispatch held after reopening stores.
	reopened, err := store.Load(reserved.Slug)
	if err != nil {
		t.Fatal(err)
	}
	live, err := LoadPiRuntimeAuthority(authorityDirectory, reserved.Slug, store.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := live.ValidateBinding(reopened); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("partial publication dispatched: %v", err)
	}
	if _, err := store.CompareAndSwap(ctx, 1, ready); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("stale CAS accepted: %v", err)
	}
	authority.BindingRevision, authority.State = 2, "ready"
	if err := PublishPiRuntimeAuthority(authorityDirectory, reopened, authority); err != nil {
		t.Fatal(err)
	}
	if err := PublishPiRuntimeAuthority(authorityDirectory, reopened, authority); err != nil {
		t.Fatalf("projection replay: %v", err)
	}
	live, err = LoadPiRuntimeAuthority(authorityDirectory, reserved.Slug, store.Workspace)
	if err != nil || live.ValidateBinding(reopened) != nil {
		t.Fatalf("projection not reconciled: %v", err)
	}
	stale := authority
	stale.Generation = strings.Repeat("f", 64)
	if err := PublishPiRuntimeAuthority(authorityDirectory, reopened, stale); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("generation silently replaced: %v", err)
	}
}

func TestRetainedSnajpagentBindingPublicationIsHeld(t *testing.T) {
	ctx := context.Background()
	store := BackendBindingStore{Root: t.TempDir(), Workspace: "/srv/workspace"}
	pi := backendBindingFixture()
	snajpagent := pi
	snajpagent.Backend = "snajpagent"
	reserved := snajpagent
	reserved.State = "creating"
	reserved.Conversations = append([]BackendConversation(nil), reserved.Conversations...)
	for i := range reserved.Conversations {
		reserved.Conversations[i].State, reserved.Conversations[i].NativeID = "creating", ""
	}
	if _, err := store.Create(ctx, reserved); !errors.Is(err, agentbackend.ErrUnsupportedBinding) {
		t.Fatalf("Create admitted the new kind: %v", err)
	}
	next := snajpagent
	next.Revision++
	if _, err := store.CompareAndSwap(ctx, snajpagent.Revision, next); !errors.Is(err, agentbackend.ErrUnsupportedBinding) {
		t.Fatalf("CAS admitted the new kind: %v", err)
	}
	next.Conversations = append(append([]BackendConversation(nil), next.Conversations...),
		BackendConversation{Address: "implementer3", Incarnation: strings.Repeat("d", 64), State: "creating"})
	if _, err := store.AppendReserved(ctx, snajpagent.Revision, next); !errors.Is(err, agentbackend.ErrUnsupportedBinding) {
		t.Fatalf("Add admitted the new kind: %v", err)
	}
	entries, err := os.ReadDir(store.Root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("unsupported authoring wrote state: %v, %v", entries, err)
	}

	backendWrite(t, backendBindingPath(store.Root), backendJSON(t, snajpagent))
	next.Backend = pi.Backend
	if _, err := store.AppendReserved(ctx, snajpagent.Revision, next); !errors.Is(err, agentbackend.ErrUnsupportedBinding) {
		t.Fatalf("Add treated an existing snajpagent binding as Pi: %v", err)
	}
	next.Conversations = pi.Conversations
	if _, err := store.CompareAndSwap(ctx, snajpagent.Revision, next); !errors.Is(err, agentbackend.ErrUnsupportedBinding) {
		t.Fatalf("CAS treated an existing snajpagent binding as Pi: %v", err)
	}
	reserved.Backend = pi.Backend
	if _, err := store.Create(ctx, reserved); !errors.Is(err, agentbackend.ErrUnsupportedBinding) {
		t.Fatalf("Create treated an existing snajpagent binding as Pi: %v", err)
	}
	loaded, err := store.LoadRetained(snajpagent.Slug)
	if err != nil || !reflect.DeepEqual(loaded, snajpagent) {
		t.Fatalf("publication changed retained evidence: %#v, %v", loaded, err)
	}
}

func TestSnajpagentBindingReservationAndCAS(t *testing.T) {
	ctx := context.Background()
	store := BackendBindingStore{Root: t.TempDir(), Workspace: "/srv/workspace"}
	reservation := snajpagentReservationFixture()
	ref := agentbackend.SessionRef{Workspace: reservation.Workspace, Slug: reservation.Slug, Incarnation: reservation.SessionIncarnation}
	admissions := 0
	admit := func(_ context.Context, got agentbackend.SessionRef, receipt string) error {
		if got != ref || receipt != reservation.CreationReceiptID {
			t.Fatalf("admission received the wrong identity: %#v %q", got, receipt)
		}
		admissions++
		return nil
	}

	first, err := store.ReserveSnajpagent(ctx, reservation, admit)
	if err != nil || !reflect.DeepEqual(first.Binding(), reservation) || first.file.inode == 0 {
		t.Fatalf("reserve: %#v, %v", first, err)
	}
	replay, err := store.ReserveSnajpagent(ctx, reservation, admit)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatalf("exact replay: %#v, %v", replay, err)
	}
	differentMember := first.Binding()
	differentMember.Conversations[1].Incarnation = strings.Repeat("e", 64)
	if _, err := store.ReserveSnajpagent(ctx, differentMember, admit); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("same receipt changed member: %v", err)
	}

	ready := first.Binding()
	ready.State, ready.Revision = "ready", 2
	ready.Conversations[0].State, ready.Conversations[0].NativeID = "ready", "native-lead"
	for _, change := range []struct {
		name string
		edit func(*BackendBinding)
		want error
	}{
		{"kind", func(b *BackendBinding) { b.Backend = agentbackend.Pi }, agentbackend.ErrUnsupportedBinding},
		{"contract", func(b *BackendBinding) { b.BackendContract++ }, agentbackend.ErrUnsupportedBinding},
		{"receipt", func(b *BackendBinding) { b.CreationReceiptID = strings.Repeat("e", 64) }, agentbackend.ErrBindingConflict},
		{"incarnation", func(b *BackendBinding) { b.SessionIncarnation = strings.Repeat("e", 64) }, agentbackend.ErrBindingConflict},
		{"member", func(b *BackendBinding) { b.Conversations[0].Incarnation = strings.Repeat("e", 64) }, agentbackend.ErrBindingConflict},
	} {
		t.Run(change.name, func(t *testing.T) {
			next := ready
			next.Conversations = append([]BackendConversation(nil), ready.Conversations...)
			change.edit(&next)
			if _, err := store.CompareAndSwapSnajpagent(ctx, first, next, admit); !errors.Is(err, change.want) {
				t.Fatalf("changed identity reached CAS: %v", err)
			}
		})
	}

	// Replacement with the same decoded fields still invalidates an earlier
	// observation. Replay reopens the currently retained file.
	path := backendBindingPath(store.Root)
	if err := writeBackendRecord(filepath.Dir(path), filepath.Base(path), reservation); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompareAndSwapSnajpagent(ctx, first, ready, admit); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("CAS adopted a replaced record: %v", err)
	}
	current, err := store.ReserveSnajpagent(ctx, reservation, admit)
	if err != nil || current.file == first.file {
		t.Fatalf("reopened replacement: %#v, %v", current, err)
	}
	committed, err := store.CompareAndSwapSnajpagent(ctx, current, ready, admit)
	if err != nil || !reflect.DeepEqual(committed.Binding(), ready) || committed.file == current.file {
		t.Fatalf("advance: %#v, %v", committed, err)
	}
	recovered, err := store.ReserveSnajpagent(ctx, reservation, admit)
	if err != nil || !reflect.DeepEqual(committed, recovered) {
		t.Fatalf("cold replay replaced an advanced session: %#v, %v", recovered, err)
	}
	if _, err := store.CompareAndSwapSnajpagent(ctx, current, ready, admit); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("stale revision admitted: %v", err)
	}
	reassigned := recovered.Binding()
	reassigned.Revision++
	reassigned.Conversations[0].NativeID = "other-native-lead"
	if _, err := store.CompareAndSwapSnajpagent(ctx, recovered, reassigned, admit); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("native identity changed: %v", err)
	}
	if admissions != 8 {
		t.Fatalf("expected fresh admission for each valid operation attempt, got %d", admissions)
	}
}

func TestSnajpagentBindingReservationRefusesUnownedState(t *testing.T) {
	ctx := context.Background()
	store := BackendBindingStore{Root: t.TempDir(), Workspace: "/srv/workspace"}
	reservation := snajpagentReservationFixture()
	denied := errors.New("registration no longer exists")
	reject := func(context.Context, agentbackend.SessionRef, string) error { return denied }
	if _, err := store.ReserveSnajpagent(ctx, reservation, nil); err == nil {
		t.Fatal("reserved without admission")
	}
	if _, err := store.ReserveSnajpagent(ctx, reservation, reject); !errors.Is(err, denied) {
		t.Fatalf("reserved after a refused admission: %v", err)
	}
	entries, err := os.ReadDir(store.Root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("refused admission wrote state: %v, %v", entries, err)
	}

	admit := func(context.Context, agentbackend.SessionRef, string) error { return nil }
	path := backendBindingPath(store.Root)
	pi := backendBindingFixture()
	future := reservation
	future.BackendContract++
	for _, data := range [][]byte{backendJSON(t, pi), backendJSON(t, future), []byte(`{"schema":1}`)} {
		backendWrite(t, path, data)
		if _, err := store.ReserveSnajpagent(ctx, reservation, admit); err == nil {
			t.Fatal("reserved over an incompatible record")
		}
		actual, err := os.ReadFile(path)
		if err != nil || string(actual) != string(data) {
			t.Fatalf("refused reservation changed bytes: %v", err)
		}
	}
}

func snajpagentReservationFixture() BackendBinding {
	binding := backendBindingFixture()
	binding.Backend, binding.State = "snajpagent", "creating"
	binding.CreationReceiptID = strings.Repeat("d", 64)
	for i := range binding.Conversations {
		binding.Conversations[i].State, binding.Conversations[i].NativeID = "creating", ""
	}
	return binding
}

func TestBackendPublicationRefusesMalformedAndLegacyState(t *testing.T) {
	store := BackendBindingStore{Root: t.TempDir(), Workspace: "/srv/workspace"}
	reserved := backendBindingFixture()
	reserved.State = "creating"
	for i := range reserved.Conversations {
		reserved.Conversations[i].State, reserved.Conversations[i].NativeID = "creating", ""
	}
	directory, err := store.publicationDirectory(reserved.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, reserved.Slug+".json")
	bytes := []byte(`{"schema":9}`)
	if err := os.WriteFile(path, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(context.Background(), reserved); err == nil {
		t.Fatal("malformed binding repaired")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(bytes) {
		t.Fatal("malformed authority overwritten")
	}
	authorityDirectory := t.TempDir()
	legacy := []byte(`{"schema":1,"state":"ready","slug":"example","workspace":"/srv/workspace","tmux_socket":"/run/tmux.sock","tmux_session_id":"$1"}`)
	authorityPath := filepath.Join(authorityDirectory, reserved.Slug+".json")
	if err := os.WriteFile(authorityPath, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if err := PublishPiRuntimeAuthority(authorityDirectory, backendBindingFixture(), backendAuthorityFixture()); !errors.Is(err, agentbackend.ErrBindingConflict) {
		t.Fatalf("legacy authority adopted: %v", err)
	}
	after, _ = os.ReadFile(authorityPath)
	if string(after) != string(legacy) {
		t.Fatal("legacy authority overwritten")
	}
}

func TestPiRuntimeUpgradeProjectionPreservesRemovedAndUnstartedBindings(t *testing.T) {
	b := BackendBinding{Conversations: []BackendConversation{{Address: "lead", Incarnation: strings.Repeat("a", 64), NativeID: "lead", State: "ready"}, {Address: "implementer0", Incarnation: strings.Repeat("b", 64), State: "creating"}, {Address: "reviewer0", Incarnation: strings.Repeat("c", 64), NativeID: "reviewer", State: "ready"}}}
	rows := []PiRuntimeUpgradeMember{{Address: "implementer0", Incarnation: strings.Repeat("b", 64), State: "creating"}, {Address: "reviewer0", Incarnation: strings.Repeat("c", 64), State: "removed"}}
	// A real binding fixture supplies the owning scope/record shape below.
	b.Schema = 1
	b.Backend = agentbackend.Pi
	b.BackendContract = 1
	b.Workspace = t.TempDir()
	b.Slug = "2026-11-19-projection"
	b.SessionIncarnation = strings.Repeat("d", 64)
	b.CreationReceiptID = strings.Repeat("e", 64)
	b.Revision = 3
	b.State = "ready"
	for _, schema := range []int{2, 3, 4, 5} {
		p, e := ProjectPiRuntimeUpgrade(b, schema, 4, rows)
		if e != nil || len(p.Members()) != 1 || p.Members()[0].Member != "lead" {
			t.Fatal(schema, p, e)
		}
	}
	for _, change := range []string{"missing", "incarnation", "pending", "mapped"} {
		r := append([]PiRuntimeUpgradeMember{}, rows...)
		bound := b
		bound.Conversations = append([]BackendConversation{}, b.Conversations...)
		switch change {
		case "missing":
			r = r[:1]
		case "incarnation":
			r[1].Incarnation = strings.Repeat("f", 64)
		case "pending":
			r[0].InitialInputID = "11111111-1111-4111-8111-111111111111"
		case "mapped":
			bound.Conversations[1].NativeID = "partial"
		}
		if _, e := ProjectPiRuntimeUpgrade(bound, 5, 4, r); e == nil {
			t.Fatal("unsafe projection", change)
		}
	}
}

func TestPiTeamConflictProjectionKeepsReservedCreatingSeparate(t *testing.T) {
	binding := backendBindingFixture()
	binding.Conversations[1].State = "creating"
	binding.Conversations[1].NativeID = ""
	rows := []PiRuntimeUpgradeMember{{Address: binding.Conversations[1].Address, Incarnation: binding.Conversations[1].Incarnation, State: "creating", InitialInputID: "11111111-1111-4111-8111-111111111111"}}
	if _, err := ProjectPiRuntimeUpgrade(binding, 5, 2, rows); err == nil {
		t.Fatal("ordinary upgrade adopted recovery exception")
	}
	p, err := ProjectPiRuntimeTeamConflictUpgrade(binding, 5, 2, rows)
	if err != nil || len(p.Members()) != 1 || len(p.retainedCreating) != 1 || !reflect.DeepEqual(p.binding, binding) {
		t.Fatal(p, err)
	}
	for _, fault := range []string{"fork", "mapped", "ready", "wrong-scope"} {
		b := binding
		b.Conversations = append([]BackendConversation{}, binding.Conversations...)
		r := append([]PiRuntimeUpgradeMember{}, rows...)
		switch fault {
		case "fork":
			r[0].Fork = true
		case "mapped":
			b.Conversations[1].NativeID = "partial"
		case "ready":
			b.Conversations[1].State = "ready"
		case "wrong-scope":
			r[0].Incarnation = strings.Repeat("f", 64)
		}
		if _, err := ProjectPiRuntimeTeamConflictUpgrade(b, 5, 2, r); err == nil {
			t.Fatal("unsafe retained empty", fault)
		}
	}
}
