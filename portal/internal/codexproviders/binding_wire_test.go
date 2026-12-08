package codexproviders

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestBindingWireCloneMutableFamilies(t *testing.T) {
	original := State{Operation: &Operation{Blockers: []string{"kept"}, Sessions: []string{"kept"}, Roots: map[string]string{"s": "kept"}, Worker: &BindingKey{Member: "kept"}, Automatic: &AutomaticGuard{RetryEpoch: 1}}, Receipts: map[string]RequestReceipt{"r": {Worker: &BindingKey{Member: "kept"}, Automatic: &AutomaticGuard{RetryEpoch: 1}}}, Sessions: map[string]Selection{"s": {Provider: "kept"}}, Workers: map[string]WorkerSelection{"w": {Provider: "kept"}}, Bindings: map[string]SessionBinding{"s": {Conversations: map[string]ConversationBinding{"c": {ThreadID: "kept"}}}}}
	before := corpusBytes(original)
	copy := cloneBindingWire(original)
	if !reflect.DeepEqual(original, copy) {
		t.Fatal("clone changed wire shape")
	}
	copy.Operation.Blockers[0] = "changed"
	copy.Operation.Sessions[0] = "changed"
	copy.Operation.Roots["s"] = "changed"
	copy.Operation.Worker.Member = "changed"
	copy.Operation.Automatic.RetryEpoch = 2
	copy.Operation.CancelRequested = true
	copy.Operation.Dismissed = true
	r := copy.Receipts["r"]
	r.Worker.Member = "changed"
	r.Automatic.RetryEpoch = 2
	copy.Receipts["new"] = r
	copy.Sessions["s"] = Selection{Provider: "changed"}
	copy.Workers["w"] = WorkerSelection{Provider: "changed"}
	binding := copy.Bindings["s"]
	binding.Conversations["c"] = ConversationBinding{ThreadID: "changed"}
	copy.Bindings["new"] = binding
	if !bytes.Equal(before, corpusBytes(original)) || original.Operation.CancelRequested || original.Operation.Dismissed {
		t.Fatal("clone shared a mutable field")
	}
	for _, value := range []State{{}, {Receipts: map[string]RequestReceipt{}, Sessions: map[string]Selection{}, Bindings: map[string]SessionBinding{}, Workers: map[string]WorkerSelection{}, Operation: &Operation{Blockers: []string{}, Sessions: []string{}, Roots: map[string]string{}}}} {
		if !reflect.DeepEqual(value, cloneBindingWire(value)) {
			t.Fatal("nil/empty shape changed")
		}
	}
}

func TestBindingWireValidationUsesOwnedFullCatalog(t *testing.T) {
	state, catalog := bindingWireFixture(t)
	data := corpusBytes(state)
	if _, err := DecodeBindingState(data, state.Workspace, state.Root, state.Socket, catalog); err != nil {
		t.Fatal(err)
	}
	// Retaining the same Digest cannot certify a changed provider list. Mutate
	// the caller's backing slice too, to detect an unowned catalog snapshot.
	for i := range catalog.Providers {
		catalog.Providers[i].ID = "removed"
	}
	if _, err := DecodeBindingState(data, state.Workspace, state.Root, state.Socket, catalog); err == nil {
		t.Fatal("changed catalog borrowed validation of the old providers")
	}
	_, catalog = bindingWireFixture(t)
	got, err := DecodeBindingState(data, state.Workspace, state.Root, state.Socket, catalog)
	if err != nil {
		t.Fatal("rejected catalog poisoned the valid pair", err)
	}
	got.Active = "removed"
	if err := ValidateBindings(got, catalog); err == nil {
		t.Fatal("mutable state borrowed wire validation")
	}
	for _, identity := range [][3]string{{"wrong", state.Root, state.Socket}, {state.Workspace, state.Root + "-other", state.Socket}, {state.Workspace, state.Root, state.Socket + "-other"}} {
		if _, err := DecodeBindingState(data, identity[0], identity[1], identity[2], catalog); err == nil {
			t.Fatal("current caller identity was not checked", identity)
		}
	}
}

func TestBindingWireCloneFieldCoverage(t *testing.T) {
	cases := map[reflect.Type][]string{
		reflect.TypeOf(State{}):               {"Operation", "Receipts", "Sessions", "Bindings", "Workers"},
		reflect.TypeOf(Operation{}):           {"Blockers", "Sessions", "Roots", "Worker", "Automatic"},
		reflect.TypeOf(RequestReceipt{}):      {"Worker", "Automatic"},
		reflect.TypeOf(SessionBinding{}):      {"Conversations"},
		reflect.TypeOf(ConversationBinding{}): {}, reflect.TypeOf(Selection{}): {}, reflect.TypeOf(WorkerSelection{}): {}, reflect.TypeOf(BindingKey{}): {}, reflect.TypeOf(AutomaticGuard{}): {},
	}
	for typ, want := range cases {
		var got []string
		for i := 0; i < typ.NumField(); i++ {
			if wireMutable(typ.Field(i).Type) {
				got = append(got, typ.Field(i).Name)
			}
		}
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatal("new mutable wire field needs explicit clone", typ, got, want)
		}
	}
}

func TestBindingWireTemplateKeepsControlSidecarFresh(t *testing.T) {
	state, catalog := bindingWireFixture(t)
	id := "44444444-4444-4444-8444-444444444444"
	state.Operation = &Operation{ID: id, Target: state.Active, CatalogDigest: strings.Repeat("a", 64), Phase: "waiting", Blockers: []string{}}
	root := t.TempDir()
	path, err := StatePath(root, state.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, corpusBytes(state), 0600); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []bool{false, true, false} {
		control, _ := json.Marshal(OperationControl{Operation: id, CancelRequested: flag, Dismissed: flag})
		if err = os.WriteFile(filepath.Join(filepath.Dir(path), id+".control.json"), control, 0600); err != nil {
			t.Fatal(err)
		}
		current, err := ReadState(root, state.Workspace, state.Root, state.Socket, catalog)
		if err != nil || current.Operation.CancelRequested != flag || current.Operation.Dismissed != flag {
			t.Fatal("current control sidecar lost", err)
		}
		current.Operation.CancelRequested = !flag
		current.Operation.Dismissed = !flag
		wire, err := ReadBindingState(root, state.Workspace, state.Root, state.Socket, catalog)
		if err != nil || wire.Operation.CancelRequested || wire.Operation.Dismissed {
			t.Fatal("sidecar/result contaminated wire template", err)
		}
	}
}

func bindingWireMemoryMetrics(b *testing.B, inputBytes int) {
	bindingWireSlot.Lock()
	pair := bindingWireSlot.pair
	bindingWireSlot.Unlock()
	b.ReportMetric(float64(inputBytes), "cache-input-B")
	if pair != nil {
		containers, strings := wireFootprint(reflect.ValueOf(pair.value))
		b.ReportMetric(float64(containers), "template-container-B")
		b.ReportMetric(float64(strings), "template-logical-string-B")
		started := time.Now()
		for i := 0; i < b.N; i++ {
			copy := cloneBindingWire(pair.value)
			runtime.KeepAlive(copy)
		}
		b.ReportMetric(float64(time.Since(started).Nanoseconds())/float64(b.N), "clone-ns/op")
	}
	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	b.ReportMetric(float64(memory.HeapAlloc), "process-retained-heap-B")
}

func wireMutable(t reflect.Type) bool {
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return false
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return true
	case reflect.Array:
		return wireMutable(t.Elem())
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if wireMutable(t.Field(i).Type) {
				return true
			}
		}
	}
	return false
}

// Logical graph storage excludes map bucket/allocator overhead and counts
// string contents per field, including sharing. HeapAlloc below is an actual
// whole benchmark-process post-GC measure, not an isolated cache heap bound.
func wireFootprint(v reflect.Value) (containers, strings int64) {
	containers = int64(v.Type().Size())
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		if v.Type().PkgPath() == "time" && v.Type().Name() == "Time" {
			return
		}
		switch v.Kind() {
		case reflect.String:
			strings += int64(v.Len())
		case reflect.Pointer:
			if !v.IsNil() {
				containers += int64(v.Type().Elem().Size())
				walk(v.Elem())
			}
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				walk(v.Field(i))
			}
		case reflect.Slice:
			containers += int64(v.Cap()) * int64(v.Type().Elem().Size())
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		case reflect.Map:
			containers += int64(v.Len()) * int64(v.Type().Key().Size()+v.Type().Elem().Size())
			it := v.MapRange()
			for it.Next() {
				walk(it.Key())
				walk(it.Value())
			}
		}
	}
	walk(v)
	return
}

func TestProviderSizedAcquisition(t *testing.T) {
	for _, hint := range []int64{0, 2, 64, -1, 1000} {
		got, err := readProviderBytes(strings.NewReader("complete"), hint, 64)
		if err != nil || string(got) != "complete" {
			t.Fatal("hint became an EOF or size rule", hint, string(got), err)
		}
	}
	got, err := readProviderBytes(strings.NewReader(strings.Repeat("x", 70)), 64, 64)
	if err != nil || len(got) != 65 {
		t.Fatal("overflow guard missing", len(got), err)
	}
	failure := errors.New("read failure")
	if _, err := readProviderBytes(io.MultiReader(strings.NewReader("prefix"), iotest.ErrReader(failure)), 2, 64); !errors.Is(err, failure) {
		t.Fatal("read failure accepted prefix", err)
	}
}

func TestBindingCanonicalProofIsExactAndMutableValidationStaysFull(t *testing.T) {
	state, catalog := bindingWireFixture(t)
	state.Operation = &Operation{ID: "44444444-4444-4444-8444-444444444444", Target: state.Active, CatalogDigest: strings.Repeat("a", 64), Phase: "waiting", Blockers: []string{}}
	original := corpusBytes(state)
	for i := 0; i < 2; i++ {
		if _, err := DecodeBindingState(original, state.Workspace, state.Root, state.Socket, catalog); err != nil {
			t.Fatal(err)
		}
	}
	state.Operation.Message = strings.Repeat("<", bindingStateLimit/4)
	if err := ValidateBindings(state, catalog); err == nil {
		t.Fatal("mutating validator skipped canonical size")
	}
	var raw bytes.Buffer
	// MarshalJSON methods use their own HTML escaping. Encode an equivalent
	// plain wire document to exercise raw-input versus canonical-size bounds.
	wireDocument := func(value State) map[string]any {
		var document map[string]any
		if err := json.Unmarshal(corpusBytes(value), &document); err != nil {
			t.Fatal(err)
		}
		return document
	}
	encoder := json.NewEncoder(&raw)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(wireDocument(state)); err != nil {
		t.Fatal(err)
	}
	if raw.Len() > bindingStateLimit {
		t.Fatal("fixture did not separate input and canonical bounds")
	}
	if _, err := DecodeBindingState(raw.Bytes(), state.Workspace, state.Root, state.Socket, catalog); err == nil {
		t.Fatal("changed wire borrowed old canonical-size proof")
	}
	if _, err := DecodeBindingState(original, state.Workspace, state.Root, state.Socket, catalog); err != nil {
		t.Fatal("failed changed input poisoned prior pair", err)
	}
	// The old canonical-size tail did not apply to schema1/2; do not lower that
	// support boundary or promote this exact strict-reader pair into ReadState.
	state.Schema, state.BindingRevision, state.Bindings, state.Workers = 2, 0, nil, nil
	state.Sessions, state.Receipts = nil, nil
	raw.Reset()
	if err := encoder.Encode(wireDocument(state)); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeBindingState(raw.Bytes(), state.Workspace, state.Root, state.Socket, catalog); err != nil {
		t.Fatal("legacy canonical support changed", err)
	}
	root := t.TempDir()
	path, _ := StatePath(root, state.Workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if value, err := ReadState(root, state.Workspace, state.Root, state.Socket, catalog); err != nil || value.Schema != 2 {
		t.Fatal("strict legacy template changed routing fallback", err)
	}
}

func TestBindingEarlyReaderFreshMetadataAndContext(t *testing.T) {
	state, catalog := bindingWireFixture(t)
	root := t.TempDir()
	path, _ := StatePath(root, state.Workspace)
	if _, err := ReadBindingState(root, state.Workspace, state.Root, state.Socket, catalog); !os.IsNotExist(err) {
		t.Fatal("missing strict state defaulted", err)
	}
	if value, err := ReadState(root, state.Workspace, state.Root, state.Socket, catalog); err != nil || value.Active != catalog.InitialProvider {
		t.Fatal("missing legacy default changed", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	original := corpusBytes(state)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := ReadState(root, state.Workspace, state.Root, state.Socket, catalog); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ReadState(root, state.Workspace, state.Root+"-other", state.Socket, catalog); err == nil {
		t.Fatal("early reader bypassed current identity")
	}
	changed := catalog
	changed.Providers = nil
	if _, err := ReadState(root, state.Workspace, state.Root, state.Socket, changed); err == nil {
		t.Fatal("early reader bypassed current catalog")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(root, state.Workspace, state.Root, state.Socket, catalog); err == nil {
		t.Fatal("early hit bypassed current private mode")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(bytes.Clone(original), []byte("{}")...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(root, state.Workspace, state.Root, state.Socket, catalog); err == nil {
		t.Fatal("trailing changed file inherited certification")
	}
}
