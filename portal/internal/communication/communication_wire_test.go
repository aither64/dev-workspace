package communication

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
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

func TestCommunicationWireCloneMutableFamilies(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	a := EndpointRecord{Codex: &Identity{Slug: "kept", Thread: "kept", Incarnation: "kept"}}
	p := EndpointRecord{Pi: &PiEndpoint{Backend: "pi", NativeID: "kept"}}
	original := PiCommunicationState{Grants: []PiGrantRecord{{A: a, B: p, RevokedAt: &at}}, Messages: []PiMessageRecord{{From: a, To: p, Options: &codex.TurnOptions{AdditionalContext: map[string]codex.AdditionalContextEntry{"k": {Value: "kept"}}, ThreadPolicy: codex.ThreadPolicy{MCPServer: &codex.ThreadMCPServer{Name: "kept", Args: []string{"kept"}}}}, Receipt: &codex.SendReceipt{TurnID: "kept"}, PiDelivery: &monitoroperation.PiDeliveryRecord{Generation: "kept"}}}}
	before, _ := json.Marshal(original)
	copy := cloneCommunicationWire(original)
	if !reflect.DeepEqual(original, copy) {
		t.Fatal("clone changed wire shape")
	}
	copy.Grants[0].A.Codex.Thread = "changed"
	copy.Grants[0].B.Pi.NativeID = "changed"
	*copy.Grants[0].RevokedAt = at.Add(time.Second)
	m := &copy.Messages[0]
	m.From.Codex.Thread = "changed"
	m.To.Pi.NativeID = "changed"
	m.Options.Model = "changed"
	m.Options.AdditionalContext["k"] = codex.AdditionalContextEntry{Value: "changed"}
	m.Options.ThreadPolicy.MCPServer.Name = "changed"
	m.Options.ThreadPolicy.MCPServer.Args[0] = "changed"
	m.Receipt.TurnID = "changed"
	m.PiDelivery.Generation = "changed"
	after, _ := json.Marshal(original)
	if !bytes.Equal(before, after) {
		t.Fatal("clone shared a mutable field")
	}
	for _, value := range []PiCommunicationState{{}, {Grants: []PiGrantRecord{}, Messages: []PiMessageRecord{}}, {Messages: []PiMessageRecord{{Options: &codex.TurnOptions{AdditionalContext: map[string]codex.AdditionalContextEntry{}, ThreadPolicy: codex.ThreadPolicy{MCPServer: &codex.ThreadMCPServer{Args: []string{}}}}}}}} {
		if !reflect.DeepEqual(value, cloneCommunicationWire(value)) {
			t.Fatal("nil/empty shape changed")
		}
	}
}

func TestCommunicationWireCloneFieldCoverage(t *testing.T) {
	cases := map[reflect.Type][]string{
		reflect.TypeOf(PiCommunicationState{}): {"Grants", "Messages"},
		reflect.TypeOf(PiGrantRecord{}):        {"A", "B", "RevokedAt"},
		reflect.TypeOf(PiMessageRecord{}):      {"From", "To", "Options", "Receipt", "PiDelivery", "SnajpagentDelivery"},
		reflect.TypeOf(EndpointRecord{}):       {"Codex", "Pi", "Snajpagent"}, reflect.TypeOf(Identity{}): {}, reflect.TypeOf(PiEndpoint{}): {},
		reflect.TypeOf(SnajpagentEndpoint{}): {}, reflect.TypeOf(SnajpagentDelivery{}): {},
		reflect.TypeOf(codex.TurnOptions{}): {"AdditionalContext", "ThreadPolicy"}, reflect.TypeOf(codex.ThreadPolicy{}): {"MCPServer"}, reflect.TypeOf(codex.ThreadMCPServer{}): {"Args"}, reflect.TypeOf(codex.AdditionalContextEntry{}): {}, reflect.TypeOf(codex.SendReceipt{}): {},
		reflect.TypeOf(monitoroperation.PiDeliveryRecord{}): {},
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

func communicationWireMemoryMetrics(b *testing.B, inputBytes int) {
	communicationWireSlot.Lock()
	pair := communicationWireSlot.pair
	communicationWireSlot.Unlock()
	b.ReportMetric(float64(inputBytes), "cache-input-B")
	if pair != nil {
		containers, strings := wireFootprint(reflect.ValueOf(pair.value))
		b.ReportMetric(float64(containers), "template-container-B")
		b.ReportMetric(float64(strings), "template-logical-string-B")
		started := time.Now()
		for i := 0; i < b.N; i++ {
			copy := cloneCommunicationWire(pair.value)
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

func TestCommunicationSizedAcquisition(t *testing.T) {
	for _, hint := range []int64{0, 2, 64, -1, maxStateBytes + 1} {
		got, err := readCommunicationBytes(strings.NewReader("complete"), hint)
		if err != nil || string(got) != "complete" {
			t.Fatal("hint became EOF/acceptance rule", hint, err)
		}
	}
	got, err := readCommunicationBytes(strings.NewReader(strings.Repeat("x", maxStateBytes+2)), maxStateBytes)
	if err != nil || len(got) != maxStateBytes+1 {
		t.Fatal("overflow guard missing", len(got), err)
	}
	failure := errors.New("read failure")
	if _, err := readCommunicationBytes(io.MultiReader(strings.NewReader("prefix"), iotest.ErrReader(failure)), 2); !errors.Is(err, failure) {
		t.Fatal("read failure accepted a prefix", err)
	}
}

func TestCommunicationEarlyReaderKeepsStrictFallbackAndWorkspace(t *testing.T) {
	service, _, _ := capturedPiFixture(t, "original")
	store := service.Store
	path := filepath.Join(store.directory, "state.json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	communicationWireSlot.Lock()
	communicationWireSlot.pair = nil
	communicationWireSlot.Unlock()
	cold, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	warm, err := store.read()
	if err != nil || !reflect.DeepEqual(cold, warm) {
		t.Fatal("cold/warm projection changed", err)
	}
	other := &Store{directory: store.directory, workspace: "/other-workspace"}
	if _, err := other.read(); err == nil {
		t.Fatal("early hit reused old workspace authority")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.read(); err == nil {
		t.Fatal("early hit bypassed current private mode")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	for _, changed := range [][]byte{append(bytes.Clone(original), []byte("{}")...), []byte(strings.Replace(string(original), `"schema":2`, `"schema":2,"unknown":true`, 1))} {
		if err := os.WriteFile(path, changed, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.read(); err == nil {
			t.Fatal("changed malformed file inherited old certification")
		}
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.read(); err != nil {
		t.Fatal("restored exact state refused", err)
	}
	root := t.TempDir()
	missing, err := NewStore(root, "/workspace")
	if err != nil {
		t.Fatal(err)
	}
	value, err := missing.read()
	if err != nil || value.Schema != 1 || value.Workspace != "/workspace" {
		t.Fatal("missing-state contract changed", err)
	}
}
