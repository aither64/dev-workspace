package piruntime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

func syntheticPiAccess(claims string) string {
	return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".AA"
}

func TestSubscriptionAccountProofMatchesWorkerAndRejectsAmbiguousClaims(t *testing.T) {
	const want = "ebad6f525d9f5cded591d57e2877634837a7d4314e6133362a25bdd347dab7bb"
	const account = `"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account_1"}`
	for _, claims := range []string{`{` + account + `}`, `{` + account + `,"generation":2}`} {
		got, err := SubscriptionAccountProof([]byte(syntheticPiAccess(claims)))
		if err != nil || got != want {
			t.Fatalf("cross-language proof mismatch: %v", err)
		}
	}
	for _, claims := range []string{
		`{}`,
		`{` + account + `,` + account + `}`,
		`{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account_1","chatgpt_account_id":"replacement"}}`,
		`{"https://api.openai.com/auth":{"chatgpt_account_id":123}}`,
		`{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture/account"}}`,
	} {
		if got, err := SubscriptionAccountProof([]byte(syntheticPiAccess(claims))); err == nil || got != "" {
			t.Fatal("invalid credential claims accepted")
		}
	}
	different, err := SubscriptionAccountProof([]byte(syntheticPiAccess(strings.Replace("{"+account+"}", "fixture-account_1", "Fixture-account_1", 1))))
	if err != nil || different == want {
		t.Fatal("account binding was not case-sensitive")
	}
}

func TestSubscriptionAccountProofFrozenWithRuntimeAndRequiredForActiveCalls(t *testing.T) {
	root := t.TempDir()
	auth := filepath.Join(root, "auth")
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	account := func(name string) string {
		return syntheticPiAccess(`{"https://api.openai.com/auth":{"chatgpt_account_id":"` + name + `"}}`)
	}
	writeAuth := func(name string) {
		t.Helper()
		data := `{"openai-codex":{"type":"oauth","access":"` + account(name) + `","refresh":"synthetic","expires":1}}`
		if err := os.WriteFile(filepath.Join(auth, "auth.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeAuth("synthetic-original")
	proof, err := SubscriptionAccountProof([]byte(account("synthetic-original")))
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "app")
	marker := filepath.Join(app, "share/dev-workspace/pi-initial-provider-selection.json")
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		t.Fatal(err)
	}
	writeMarker := func(version string) {
		t.Helper()
		if err := os.WriteFile(marker, []byte(`{"schema":1,"pi_initial_provider_selection":`+version+`}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m := &Manager{config: Config{UserStateRoot: root, AuthDirectory: auth, HostStateRoot: root,
		AccountBindings:       []AccountBinding{{Provider: "openai", AccountRef: "gateway"}},
		DirectAccountBindings: []AccountBinding{{Provider: "openai-codex", AccountRef: "subscription"}},
	}}
	check := StartRequest{AppStorePath: app, DirectSubscription: true, SubscriptionAccountProof: proof}
	writeMarker("1")
	if !errors.Is(m.checkSubscriptionExecution(check), ErrHeld) {
		t.Fatal("active direct work admitted through old package")
	}
	writeMarker("2")
	unbound := check
	unbound.SubscriptionAccountProof = ""
	if !errors.Is(m.checkSubscriptionExecution(unbound), ErrHeld) {
		t.Fatal("prior unbound direct record learned the current account")
	}
	if err := m.checkSubscriptionExecution(check); err != nil {
		t.Fatal("original account refused", err)
	}
	writeAuth("synthetic-replacement")
	if !errors.Is(m.checkSubscriptionExecution(check), ErrHeld) {
		t.Fatal("replacement account admitted to active direct operation")
	}
	if err := m.checkSubscriptionExecution(StartRequest{}); err != nil {
		t.Fatal("old gateway work depended on direct enrollment", err)
	}

	check.AppStorePath = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture"
	check.Session = agentbackend.SessionRef{Workspace: "/fixture", Slug: "2026-12-17-subscription", Incarnation: strings.Repeat("a", 64)}
	check.RequestID = "11111111-1111-4111-8111-111111111111"
	check.BindingRevision, check.ProfilePath, check.ProfileGeneration = 1, "/profile", "fixture"
	record, err := m.reserveRuntimeRecord(check, "")
	if err != nil {
		t.Fatal(err)
	}
	record.Phase = "starting"
	dir, err := stateDirectory(root, check.Session)
	if err != nil || makePrivateDirectory(dir) != nil || writePrivate(filepath.Join(dir, "runtime.json"), record) != nil {
		t.Fatal("could not write disposable runtime record")
	}
	for _, operation := range []string{"create", "load", "send", "input_delivery_v1", "send_checked", "utility_create", "utility_load", "utility_send"} {
		if err := m.call(context.Background(), record.Runtime, operation, nil, nil); !errors.Is(err, ErrHeld) {
			t.Fatalf("%s went past the original account guard: %v", operation, err)
		}
	}
	original, _, err := m.ReadInitialStart(context.Background(), check.Session, check.RequestID)
	if err != nil || original.SubscriptionAccountProof != proof {
		t.Fatal("passive original Start depended on the current login", err)
	}
	legacy := check
	legacy.SubscriptionAccountProof = ""
	legacyRecord, err := m.reserveRuntimeRecord(legacy, "")
	if err != nil || m.validateRuntimeRecord(legacyRecord, check.Session) != nil {
		t.Fatal("prior unbound direct runtime could not be read passively", err)
	}
	updated := record
	updated.Start.SubscriptionAccountProof = strings.Repeat("f", 64)
	if err := m.validateRuntimeRecord(updated, check.Session); err == nil || sameSubscriptionStart(record.Start, updated.Start) {
		t.Fatal("changed proof paired with original runtime config")
	}
}

func TestSubscriptionAccountWorkerIdentityPrivateWire(t *testing.T) {
	account := strings.Repeat("a", 64)
	settings := EffectiveSettings{Provider: "openai-codex", Model: "gpt-6-luna", Thinking: "low", Subscription: "standard"}
	wire, _ := json.Marshal(workerConfig{Settings: settings, SubscriptionAccountProof: account})
	if !strings.Contains(string(wire), `"subscriptionAccountProof":"`+account+`"`) {
		t.Fatal("worker config omitted the account proof")
	}
	public, _ := json.Marshal(settings)
	if strings.Contains(string(public), account) || strings.Contains(string(public), "subscriptionAccountProof") {
		t.Fatal("private account proof escaped into settings")
	}
	identity := workerIdentityProof{Version: 1, InputDelivery: 1, NativeID: "native", Provider: settings.Provider, Model: settings.Model,
		Thinking: settings.Thinking, Subscription: settings.Subscription, SubscriptionAccountProof: account}
	wire, _ = json.Marshal(identity)
	var observed workerIdentityProof
	if err := json.Unmarshal(wire, &observed); err != nil || observed != identity {
		t.Fatal("bound identity proof refused", err)
	}
	legacyWithProof := strings.Replace(string(wire), `,"subscription":"standard"`, "", 1)
	if err := json.Unmarshal([]byte(legacyWithProof), &observed); err == nil {
		t.Fatal("legacy worker identity accepted account proof")
	}
}
