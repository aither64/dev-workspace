package turnretry

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func oldMarkerAccepts(data []byte) bool {
	var marker struct {
		Schema int    `json:"schema"`
		Scope  Scope  `json:"scope"`
		Source string `json:"source"`
		Ready  bool   `json:"ready"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(&marker) == nil
}

func TestFallbackMarkerPreservesOldOnlyAndPrecedesNewMetadata(t *testing.T) {
	ctx := context.Background()
	source, plan, o, d := fallbackFixture(t, "high", "cyberPolicy")
	scope := source.Scope
	store := Store{Root: t.TempDir(), Workspace: scope.Workspace}
	tx, err := store.Lock(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(store.path(scope))
	if err != nil || !oldMarkerAccepts(old) {
		t.Fatal("ordinary marker changed", err)
	}
	tx.State.Enroll(Observation{})
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	unchanged, _ := os.ReadFile(store.path(scope))
	if !bytes.Equal(old, unchanged) {
		t.Fatal("old-only save introduced fallback marker")
	}
	if err := source.PrepareFallback(plan, o, time.Unix(1000, 0), d); err != nil {
		t.Fatal(err)
	}
	// Crash after synced marker, before SQLite metadata: this is already a
	// new-format recovery boundary, although its database still has old state.
	if err := store.requireProviderFallbackMarker(scope); err != nil {
		t.Fatal(err)
	}
	marked, _ := os.ReadFile(store.path(scope))
	if oldMarkerAccepts(marked) {
		t.Fatal("predecessor reader accepted new marker")
	}
	if current, err := store.Load(scope); err != nil || current.Fallback != nil {
		t.Fatal("marker-first interruption lost old metadata", err)
	}
	source.evidence = tx.State.evidence
	tx.State = source
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	loaded, err := store.Load(scope)
	if err != nil || loaded.Fallback == nil {
		t.Fatal("marked fallback did not load", err)
	}
	tx, err = store.Lock(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	tx.State.Cancel("cancelled")
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.State.Fallback, tx.State.Transitions = nil, 0
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	retained, _ := os.ReadFile(store.path(scope))
	if !bytes.Equal(marked, retained) {
		t.Fatal("terminal/old-shape rewrite stripped marker")
	}
}

func TestFallbackMetadataCannotLoadWithoutMarkerOrSaveAfterMarkerFailure(t *testing.T) {
	ctx := context.Background()
	source, plan, o, d := fallbackFixture(t, "xhigh", "cyberPolicy")
	store := Store{Root: t.TempDir(), Workspace: source.Scope.Workspace}
	tx, err := store.Lock(ctx, source.Scope)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(store.path(source.Scope))
	if err := source.PrepareFallback(plan, o, time.Unix(1000, 0), d); err != nil {
		t.Fatal(err)
	}
	source.evidence = tx.State.evidence
	tx.State = source
	if err := os.Remove(store.path(source.Scope)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Save(); err == nil {
		t.Fatal("saved new metadata after marker failure")
	}
	before, err := store.loadEvidence(source.Scope, true)
	if err != nil || before.Fallback != nil {
		t.Fatal("marker failure wrote SQLite metadata", err)
	}
	if err := atomicPrivateFile(store.path(source.Scope), old); err != nil {
		t.Fatal(err)
	}
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	marked, _ := os.ReadFile(store.path(source.Scope))
	if err := atomicPrivateFile(store.path(source.Scope), old); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(source.Scope); err == nil {
		t.Fatal("unmarked fallback metadata loaded as predecessor")
	}
	if err := atomicPrivateFile(store.path(source.Scope), marked); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(source.Scope); err != nil {
		t.Fatal("exact marked evidence did not recover", err)
	}
}

func TestFallbackMarkerRejectsMalformedCapability(t *testing.T) {
	scope := fixtureScope()
	data, _ := json.Marshal(evidenceMarker{Schema: Schema, Scope: scope, Source: "empty", Ready: true, ProviderFallback: 1})
	for _, bad := range []string{"0", "2", "null", "true", "1.0", `"1"`} {
		changed := strings.Replace(string(data), `"providerFallback":1`, `"providerFallback":`+bad, 1)
		if _, err := decodeMarker(scope, []byte(changed)); err == nil {
			t.Fatal("invalid capability marker accepted", bad)
		}
	}
	if _, err := decodeMarker(scope, []byte(strings.Replace(string(data), `"ready":true,`, "", 1))); err == nil {
		t.Fatal("incomplete marker accepted")
	}
}
