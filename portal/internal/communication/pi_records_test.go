package communication

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
)

type piCommunicationGate struct {
	scope      agentbackend.SessionRef
	generation string
}

func (g piCommunicationGate) WithPiTeamWrite(ctx context.Context, s agentbackend.SessionRef, generation string, run func() error) error {
	if s != g.scope || generation != g.generation {
		return piruntime.ErrScope
	}
	return run()
}
func TestPiCommunicationUpgradePreservesLegacyPendingAndSamePackageDelivery(t *testing.T) {
	s, ids, transport := fixture(t)
	ctx := context.Background()
	allow(t, s, ids["a"], "b")
	transport.held = "Recipient waiting"
	id := send(t, s, ids["a"], "b", 1)
	before, err := s.Store.read()
	if err != nil {
		t.Fatal(err)
	}
	legacyBytes, _ := json.Marshal(before)
	var legacy state
	if err := json.Unmarshal(legacyBytes, &legacy); err != nil {
		t.Fatal(err)
	}
	same, _ := json.Marshal(&legacy)
	if string(same) != string(legacyBytes) {
		t.Fatal("legacy bytes changed")
	}
	scope := monitoroperation.PiSessionRecord{Workspace: "/workspace", Slug: "2026-11-12-pi", Incarnation: strings.Repeat("a", 64)}
	generation := strings.Repeat("b", 64)
	gate := piCommunicationGate{scope.Ref(), generation}
	pi := EndpointRecord{Pi: &PiEndpoint{Backend: "pi", Session: scope, LeadIncarnation: strings.Repeat("c", 64), NativeID: "pi-lead"}}
	old := ids["a"]
	codex := EndpointRecord{Codex: &old}
	add := func(p *PiCommunicationState) error {
		p.Grants = append(p.Grants, PiGrantRecord{ID: strings.Repeat("d", 32), A: pi, B: codex, ApprovedBy: scope.Slug, Approval: "exact user-approved pair", CreatedAt: time.Now().UTC()})
		return nil
	}
	if err := s.Store.UpdatePi(ctx, nil, scope, generation, add); !errors.Is(err, piruntime.ErrUnavailable) {
		t.Fatal(err)
	}
	still, _ := os.ReadFile(filepath.Join(s.Store.directory, "state.json"))
	if string(still) != string(legacyBytes) {
		t.Fatal("refused upgrade changed legacy bytes")
	}
	if err := s.Store.UpdatePi(ctx, gate, scope, generation, add); err != nil {
		t.Fatal(err)
	}
	after, err := s.Store.read()
	if err != nil {
		t.Fatal(err)
	}
	if after.Schema != 2 || !reflect.DeepEqual(before.Grants, after.Grants) || !reflect.DeepEqual(before.Messages, after.Messages) {
		t.Fatal("upgrade lost legacy pending obligation")
	}
	if err := s.Dispatch(ctx, id); err == nil {
		t.Fatal("schema2 legacy delivery bypassed absent current package gate")
	}
	s.Store.Schema2Write = func(ctx context.Context, run func() error) error {
		return gate.WithPiTeamWrite(ctx, scope.Ref(), generation, run)
	}
	transport.held = ""
	if err := s.Dispatch(ctx, id); err != nil {
		t.Fatal(err)
	}
	if transport.sends != 1 {
		t.Fatal("legacy message repeated")
	}
	current, err := s.Store.read()
	if err != nil || len(current.Pi.Grants) != 2 || current.Messages[0].Status != "delivered" {
		t.Fatal("same-package legacy delivery erased Pi grant", err)
	}
	data, _ := os.ReadFile(filepath.Join(s.Store.directory, "state.json"))
	var oldReader legacyState
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if d.Decode(&oldReader) == nil && oldReader.Schema == 1 {
		t.Fatal("old reader accepted schema2")
	}
}
func TestPiCommunicationStrictEndpointAndLegacyOptionSeparation(t *testing.T) {
	for _, raw := range []string{`{"backend":"pi","session":{"workspace":"/workspace","slug":"2026-11-12-pi","incarnation":"` + strings.Repeat("a", 64) + `"},"leadIncarnation":"` + strings.Repeat("b", 64) + `","nativeId":"native","thread":"fake-codex"}`, `{"slug":"legacy","thread":"thread","incarnation":"i","backend":"codex"}`, `{"slug":"legacy","thread":null,"incarnation":"i"}`} {
		var endpoint EndpointRecord
		if json.Unmarshal([]byte(raw), &endpoint) == nil {
			t.Fatal("mixed/null endpoint accepted")
		}
	}
}

func TestValidateCommunicationRecordDelegatesWithoutFilesystemEffects(t *testing.T) {
	parent := t.TempDir()
	workspace := filepath.Join(parent, "not-created")
	at := time.Now().UTC()
	a := Identity{Slug: "a", Thread: "thread-a", Incarnation: "incarnation-a"}
	b := Identity{Slug: "b", Thread: "thread-b", Incarnation: "incarnation-b"}
	grantID, messageID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	legacy := state{Schema: 1, Workspace: workspace,
		Grants:   []Grant{{ID: grantID, A: a, B: b, ApprovedBy: a.Slug, Approval: "exact approved pair", CreatedAt: at}},
		Messages: []Message{{ID: messageID, GrantID: grantID, From: a, To: b, Text: "original pending message", CreatedAt: at, Status: "pending"}}}
	encoded, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacyBytes := []byte(strings.Replace(string(encoded), `"status":"pending"`, `"status":"pending","options":null,"receipt":null`, 1))
	before := append([]byte(nil), legacyBytes...)
	if err := ValidateCommunicationRecord(legacyBytes, workspace); err != nil {
		t.Fatal("retained legacy payload/null refused", err)
	}
	var decoded state
	if err := json.Unmarshal(legacyBytes, &decoded); err != nil || !reflect.DeepEqual(decoded.Messages, legacy.Messages) || !reflect.DeepEqual(decoded.Grants, legacy.Grants) || string(before) != string(legacyBytes) {
		t.Fatal("pure validation changed legacy pending values or bytes", err)
	}

	pi := decoded.aggregate()
	scope := monitoroperation.PiSessionRecord{Workspace: workspace, Slug: "2026-11-12-pi", Incarnation: strings.Repeat("c", 64)}
	endpoint := EndpointRecord{Pi: &PiEndpoint{Backend: "pi", Session: scope, LeadIncarnation: strings.Repeat("d", 64), NativeID: "pi-lead"}}
	piGrantID := strings.Repeat("e", 32)
	pi.Grants = append(pi.Grants, PiGrantRecord{ID: piGrantID, A: EndpointRecord{Codex: &a}, B: endpoint, ApprovedBy: a.Slug, Approval: "exact mixed pair", CreatedAt: at})
	pi.Messages = append(pi.Messages, PiMessageRecord{ID: strings.Repeat("f", 32), GrantID: piGrantID, From: EndpointRecord{Codex: &a}, To: endpoint, Text: "Pi held message", CreatedAt: at, Status: "held"})
	piBytes, err := json.Marshal(pi)
	if err != nil {
		t.Fatal(err)
	}
	piBytes = []byte(strings.Replace(string(piBytes), `"status":"pending"`, `"status":"pending","options":null,"receipt":null`, 1))
	if err := ValidateCommunicationRecord(piBytes, workspace); err != nil {
		t.Fatal("valid mixed Pi record refused", err)
	}

	cases := []struct {
		name      string
		data      []byte
		workspace string
	}{
		{"wrong-scope", piBytes, workspace + "-other"},
		{"wrong-version", []byte(strings.Replace(string(piBytes), `"schema":2`, `"schema":3`, 1)), workspace},
		{"unknown-field", []byte(strings.Replace(string(piBytes), `"schema":2`, `"schema":2,"unknown":true`, 1)), workspace},
		{"duplicate-key", []byte(strings.Replace(string(piBytes), `"schema":2`, `"schema":2,"schema":2`, 1)), workspace},
		{"null-pi-identity", []byte(strings.Replace(string(piBytes), `"nativeId":"pi-lead"`, `"nativeId":null`, 1)), workspace},
		{"legacy-missing-grant", []byte(strings.Replace(string(legacyBytes), `"grantId":"`+grantID+`"`, `"grantId":"`+strings.Repeat("0", 32)+`"`, 1)), workspace},
		{"legacy-missing-delivery", []byte(strings.Replace(string(legacyBytes), `"status":"pending"`, `"status":"delivered"`, 1)), workspace},
		{"legacy-unknown-field", []byte(strings.Replace(string(legacyBytes), `"schema":1`, `"schema":1,"unknown":true`, 1)), workspace},
		{"trailing-json", append(append([]byte(nil), legacyBytes...), []byte(`{}`)...), workspace},
		{"oversized", []byte(strings.Repeat(" ", maxStateBytes+1)), workspace},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < 2; i++ {
				if err := ValidateCommunicationRecord(tc.data, tc.workspace); err == nil {
					t.Fatal("owning malformed/scope refusal bypassed")
				}
			}
		})
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 0 {
		t.Fatal("pure validation created workspace/state/lock files", err)
	}
}

func communicationWireFixture(t testing.TB) []byte {
	t.Helper()
	s := pendingProjectionFixture(t, "original")
	st, err := s.Store.read()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(st.aggregate())
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPiCommunicationWireValidationFreshResultAndChangedInput(t *testing.T) {
	data := communicationWireFixture(t)
	original := bytes.Clone(data)
	communicationWireSlot.Lock()
	communicationWireSlot.pair = nil
	communicationWireSlot.Unlock()
	first, err := DecodePiCommunication(data)
	if err != nil {
		t.Fatal(err)
	}
	for i := range first.Messages {
		m := &first.Messages[i]
		if m.Options != nil {
			m.Options.AdditionalContext["fixture"] = codex.AdditionalContextEntry{Kind: "application", Value: "tampered"}
		}
		if m.PiDelivery != nil {
			m.PiDelivery.Settings.Model = "tampered"
		}
	}
	value, err := DecodePiCommunication(original)
	encoded, _ := json.Marshal(value)
	if err != nil || !bytes.Equal(encoded, original) {
		t.Fatal("warm result aliased previous nested options/delivery", err)
	}
	value.Messages[0].Text = "changed warm result"
	again, err := DecodePiCommunication(original)
	encoded, _ = json.Marshal(again)
	if err != nil || !bytes.Equal(encoded, original) {
		t.Fatal("warm result contaminated the stored template", err)
	}
	i := bytes.Index(data, []byte(`"schema"`))
	if i < 0 {
		t.Fatal("fixture has no schema")
	}
	data[i+1] = 'S'
	if _, err := DecodePiCommunication(data); err == nil {
		t.Fatal("input alias contaminated exact-field validation")
	}
	cases := map[string][]byte{
		"duplicate": []byte(strings.Replace(string(original), `"schema":2`, `"schema":2,"schema":2`, 1)),
		"unknown":   []byte(strings.Replace(string(original), `"schema":2`, `"schema":2,"unknown":true`, 1)),
		"null":      []byte(strings.Replace(string(original), `"grants":[`, `"grants":null,"discarded":[`, 1)),
		"missing":   []byte(strings.Replace(string(original), `"workspace":"/workspace",`, ``, 1)),
		"trailing":  append(bytes.Clone(original), []byte(`{}`)...),
		"utf8":      append(bytes.Clone(original), 0xff),
		"depth":     []byte(strings.Repeat("[", 33) + "0" + strings.Repeat("]", 33)),
	}
	for name, changed := range cases {
		t.Run(name, func(t *testing.T) {
			for i := 0; i < 2; i++ {
				if _, err := DecodePiCommunication(changed); err == nil {
					t.Fatal("changed malformed wire input was certified")
				}
			}
		})
	}
	if err := ValidateCommunicationRecord(original, "/other-workspace"); err == nil {
		t.Fatal("warm wire input bypassed current store workspace")
	}
	if err := ValidateCommunicationRecord(original, "/workspace"); err != nil {
		t.Fatal("failed input poisoned the last successful wire validation", err)
	}
}

func TestPiCommunicationWireValidationConcurrentInputs(t *testing.T) {
	original := communicationWireFixture(t)
	var alternate PiCommunicationState
	if err := json.Unmarshal(original, &alternate); err != nil {
		t.Fatal(err)
	}
	alternate.Messages[0].Text = "different pending payload"
	other, err := json.Marshal(alternate)
	if err != nil {
		t.Fatal(err)
	}
	inputs := [][]byte{original, other}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				index := (i + j) % 2
				value, err := DecodePiCommunication(inputs[index])
				encoded, _ := json.Marshal(value)
				if err != nil || !bytes.Equal(encoded, inputs[index]) {
					t.Error("concurrent decoding changed the full typed result", err)
				}
			}
		}(i)
	}
	wg.Wait()
}

func BenchmarkCommunicationLargeCapturedDispatch(b *testing.B) {
	s, id, pi := capturedPiFixture(b, "original")
	ctx := context.Background()
	if err := s.Store.locked(ctx, true, func(st *state) error {
		p := st.aggregate()
		from := p.Messages[0].From
		target := Identity{"b", "thread-b", "incarnation-b"}
		to := EndpointRecord{Codex: &target}
		grant := strings.Repeat("f", 32)
		p.Grants = append(p.Grants, PiGrantRecord{ID: grant, A: from, B: to, ApprovedBy: "a", Approval: "explicit settled fixture pair", CreatedAt: p.Messages[0].CreatedAt})
		for i := 0; i < 591; i++ {
			messageID := fmt.Sprintf("%032x", i+1)
			p.Messages = append(p.Messages, PiMessageRecord{ID: messageID, GrantID: grant, From: from, To: to, Text: strings.Repeat("x", 1024), Envelope: strings.Repeat("e", 1536), CreatedAt: p.Messages[0].CreatedAt, Status: "delivered", Options: &codex.TurnOptions{Model: "retained", AdditionalContext: map[string]codex.AdditionalContextEntry{"fixture": {Kind: "application", Value: strings.Repeat("v", 11*1024)}}}, Receipt: &codex.SendReceipt{ClientUserMessageID: messageID, TurnID: "settled-turn"}})
		}
		if err := st.replaceAggregate(p); err != nil {
			return err
		}
		return s.Store.save(st)
	}); err != nil {
		b.Fatal(err)
	}
	if err := s.Dispatch(ctx, id); err != nil {
		b.Fatal(err)
	}
	stamp, _ := capturedLedgerSnapshot(b, s.Store)
	admissions, writes := 0, 0
	s.Store.Schema2Write = func(_ context.Context, run func() error) error { admissions++; return run() }
	reads, lookups := s.Store.RecordReads(), pi.lookups
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := s.Dispatch(ctx, id); err != nil {
			b.Fatal(err)
		}
		next, err := s.Store.communicationStamp()
		if err != nil {
			b.Fatal(err)
		}
		if next != stamp {
			writes++
		}
		stamp = next
	}
	b.StopTimer()
	if admissions != 2*b.N || s.Store.RecordReads()-reads != uint64(4*b.N) || pi.lookups-lookups != b.N || pi.sends != 1 {
		b.Fatal("large caller benchmark bypassed fresh reads/admission/lookup or resent")
	}
	b.ReportMetric(float64(admissions)/float64(b.N), "admissions/op")
	b.ReportMetric(float64(s.Store.RecordReads()-reads)/float64(b.N), "file-reads/op")
	b.ReportMetric(float64(pi.lookups-lookups)/float64(b.N), "lookups/op")
	b.ReportMetric(float64(writes)/float64(b.N), "writes/op")
	b.ReportMetric(float64(stamp.size), "state-bytes")
	communicationWireMemoryMetrics(b, int(stamp.size))
	runtime.KeepAlive(s)
}
