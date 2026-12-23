package piruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

func TestSubscriptionCreateRefusalRequiresExactEmptyRecovery(t *testing.T) {
	for _, mode := range []string{"restored", "unknown", "history", "submission"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, _, _, handle := policySupervisorFixture(t)
			if err := os.MkdirAll(filepath.Join(handle.Conversation.Session.Workspace, "work", handle.Conversation.Session.Slug), 0700); err != nil {
				t.Fatal(err)
			}
			settings := EffectiveSettings{Provider: "openai-codex", AccountRef: "subscription", Model: "lead-model", Thinking: "high", PolicyRevision: "policy", Revision: 1, Subscription: "daybreak"}
			s.config.AccountBindings = []AccountBinding{{Provider: settings.Provider, AccountRef: settings.AccountRef}}
			s.config.DirectSubscription = true
			s.config.SubscriptionAccountProof = "ebad6f525d9f5cded591d57e2877634837a7d4314e6133362a25bdd347dab7bb"
			s.directModelsPath = "/fixture/direct-models.json"
			policy := policyTarget("default", 1, []string{"read"}, []string{"read"})
			request := CreateRequest{Session: handle.Conversation.Session, Member: "lead", Incarnation: strings.Repeat("c", 64),
				CreationID: strings.Repeat("9", 64), Settings: settings, ToolPolicy: &policy, Instructions: "Exact role.",
				SubscriptionRequirements: []SubscriptionRequirement{{Model: settings.Model, Thinking: settings.Thinking}}}
			starts := 0
			s.start = func(_ context.Context, _ workerMetadata, handle agentbackend.ExecutionHandle, cfg workerConfig, _ func()) (worker, error) {
				starts++
				var record conversationRecord
				if err := readPrivate(filepath.Join(filepath.Dir(cfg.HistoryDir), "conversation.json"), &record); err != nil ||
					!record.Loaded || record.SubscriptionInitRefused || record.Conversation != handle.Conversation || !cfg.EmptyProven {
					t.Fatalf("init began before consuming durable refusal: %v", err)
				}
				if starts == 2 && mode == "unknown" {
					return nil, context.DeadlineExceeded
				}
				if starts < 3 {
					return nil, errWorkerSubscriptionInitRefused
				}
				return &policyWorker{policy: policy, generation: handle.Generation, snapshot: workerSnapshot{
					NativeID: handle.Conversation.NativeID, HistoryFile: filepath.Join(cfg.HistoryDir, "new.jsonl"), Model: settings.Model, Provider: settings.Provider, Thinking: settings.Thinking,
				}}, nil
			}
			state, err := s.create(ctx, request)
			if err != ErrSubscriptionInitRefused || state.State != SubscriptionInitRefusedState || state.Generation != handle.Generation || state.Persisted {
				t.Fatalf("missing typed refusal: %+v, %v", state, err)
			}
			ref := state.Conversation
			root := filepath.Join(s.stateRoot, "members", ref.Member, ref.Incarnation)
			var saved conversationRecord
			if err = readPrivate(filepath.Join(root, "conversation.json"), &saved); err != nil || saved.Loaded || !saved.SubscriptionInitRefused || saved.ToolPolicy != nil || saved.Conversation != ref {
				t.Fatalf("missing retained proof: %+v, %v", saved, err)
			}
			delete(s.members, root) // Re-read the same private mapping on recovery.
			if _, err = s.create(ctx, request); !errors.Is(err, ErrHeld) {
				t.Fatal("ordinary Create reopened refused initialization", err)
			}
			if _, err = s.load(ctx, agentbackend.ExecutionHandle{Conversation: ref, Generation: handle.Generation}); !errors.Is(err, ErrHeld) {
				t.Fatal("ordinary Load reopened refused initialization", err)
			}
			request.RetryQualification = &QualificationRefusal{NativeID: ref.NativeID, HistoryRef: state.HistoryRef}
			crossed := request
			crossed.RetryQualification = &QualificationRefusal{NativeID: newUUID(), HistoryRef: state.HistoryRef}
			if _, err = s.create(ctx, crossed); !errors.Is(err, ErrHeld) {
				t.Fatal("crossed native identity accepted", err)
			}
			crossed = request
			crossed.Incarnation = strings.Repeat("d", 64)
			if _, err = s.create(ctx, crossed); !errors.Is(err, ErrHeld) {
				t.Fatal("retry allocated a missing mapping", err)
			}
			crossed = request
			changedPolicy := policyTarget("default", 1, []string{"bash"}, []string{"bash"})
			crossed.ToolPolicy = &changedPolicy
			if _, err = s.create(ctx, crossed); !errors.Is(err, ErrHeld) || starts != 1 {
				t.Fatal("retry accepted a different initial policy", starts, err)
			}
			switch mode {
			case "history", "submission":
				dir := map[string]string{"history": "history", "submission": "submissions"}[mode]
				if err = os.WriteFile(filepath.Join(root, dir, "retained"), []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err = s.create(ctx, request); !errors.Is(err, ErrHeld) || starts != 1 {
					t.Fatal("retry admitted existing effects", starts, err)
				}
			case "unknown":
				if _, err = s.create(ctx, request); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("unknown outcome was reclassified", err)
				}
				if _, err = s.create(ctx, request); !errors.Is(err, ErrHeld) || starts != 2 {
					t.Fatal("unknown retry regained permission", starts, err)
				}
			case "restored":
				again, err := s.create(ctx, request)
				if err != ErrSubscriptionInitRefused || again != state {
					t.Fatalf("repeated denial changed mapping: %+v, %v", again, err)
				}
				ready, err := s.create(ctx, request)
				if err != nil || ready.State != "idle" || ready.Conversation != ref || ready.HistoryRef != state.HistoryRef || starts != 3 {
					t.Fatalf("recovery did not initialize the original mapping: %+v, %v", ready, err)
				}
				if _, err = s.create(ctx, request); !errors.Is(err, ErrHeld) || starts != 3 {
					t.Fatal("consumed refusal remains replayable", starts, err)
				}
			}
		})
	}
}

func TestSubscriptionWorkerRefusalDetachesOnlyProvenInit(t *testing.T) {
	for _, mode := range []string{"shared", "dedicated", "generic", "unexpected body", "outstanding callback"} {
		t.Run(mode, func(t *testing.T) {
			_, _, _, handle := policySupervisorFixture(t)
			ctx := context.Background()
			identity := retainedWorkerIdentity(handle)
			key := digestValue(identity)
			neighbor := &workerProcess{}
			host := &workerHost{closed: make(chan struct{}), admission: &hostAdmission{}, shared: mode != "dedicated",
				endpoints: map[string]*workerProcess{}}
			if host.shared {
				host.endpoints["neighbor"] = neighbor
			}
			host.input = inputMetadataWriter(func(data []byte) (int, error) {
				var request struct {
					ID string
					Op string
				}
				if err := json.Unmarshal(data, &request); err != nil || request.Op != "init" {
					t.Fatal("expected worker init", err)
				}
				p := host.endpoints[key]
				reply := workerReply{Schema: 1, ID: request.ID, Identity: identity, Error: subscriptionInitRefused}
				switch mode {
				case "generic":
					reply.Error = "worker operation unresolved"
				case "unexpected body":
					reply.Body = json.RawMessage(`{}`)
				case "outstanding callback":
					p.hostPending["fixture"] = func() {}
				}
				p.pending[request.ID] <- reply
				return len(data), nil
			})
			_, err := host.attach(ctx, identity, workerConfig{}, nil)
			proven := mode == "shared" || mode == "dedicated"
			if (err == errWorkerSubscriptionInitRefused) != proven || (host.endpoints[key] == nil) != proven ||
				host.shared && host.endpoints["neighbor"] != neighbor {
				t.Fatal("refusal changed the wrong endpoint state", err)
			}
		})
	}
}

func TestSubscriptionKeepsOriginalRuntimeBindingsAndBytes(t *testing.T) {
	gateway := []AccountBinding{{Provider: "openai", AccountRef: "gateway"}}
	direct := append(append([]AccountBinding{}, gateway...), AccountBinding{Provider: "openai-codex", AccountRef: "subscription"})
	manager := &Manager{config: Config{UserStateRoot: "/private", HostStateRoot: "/host", AuthDirectory: "/auth", AccountBindings: gateway, DirectAccountBindings: direct}}
	start := StartRequest{
		Session:   agentbackend.SessionRef{Workspace: "/fixture", Slug: "2026-12-17-demo", Incarnation: strings.Repeat("a", 64)},
		RequestID: "11111111-1111-4111-8111-111111111111", BindingRevision: 1, ProfilePath: "/profile",
		AppStorePath: "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture", ProfileGeneration: "fixture",
	}
	legacy, err := manager.reserveRuntimeRecord(start, "")
	if err != nil {
		t.Fatal(err)
	}
	_, legacyJSON, err := manager.frozenRequestBytes(legacy)
	if err != nil || strings.Contains(string(legacyJSON), "direct_subscription") || strings.Contains(string(legacyJSON), "openai-codex") {
		t.Fatalf("changed gateway runtime config: %s (%v)", legacyJSON, err)
	}
	if err := manager.validateRuntimeRecord(legacy, start.Session); err != nil {
		t.Fatal(err)
	}
	start.DirectSubscription = true
	subscription, err := manager.reserveRuntimeRecord(start, "")
	if err != nil {
		t.Fatal(err)
	}
	_, directJSON, err := manager.frozenRequestBytes(subscription)
	if err != nil || !strings.Contains(string(directJSON), `"direct_subscription":true`) || !strings.Contains(string(directJSON), "openai-codex") {
		t.Fatalf("missing direct runtime config: %s (%v)", directJSON, err)
	}
	if err := manager.validateRuntimeRecord(subscription, start.Session); err != nil {
		t.Fatal(err)
	}
	subscription.Start.DirectSubscription = false
	if err := manager.validateRuntimeRecord(subscription, start.Session); err == nil {
		t.Fatal("direct binding accepted with omitted start intent")
	}
}

func TestSubscriptionRequirementAndWorkerProofWire(t *testing.T) {
	settings := EffectiveSettings{Provider: "openai-codex", AccountRef: "subscription", Model: "lead-model", Thinking: "high", PolicyRevision: "policy", Revision: 1, Subscription: "daybreak"}
	requirements := []SubscriptionRequirement{{Model: "lead-model", Thinking: "high"}, {Model: "peer-model", Thinking: "xhigh"}}
	if err := validateSubscriptionRequirements("lead", settings, requirements); err != nil {
		t.Fatal(err)
	}
	for _, rows := range [][]SubscriptionRequirement{requirements[1:], append(append([]SubscriptionRequirement{}, requirements...), requirements[0])} {
		if validateSubscriptionRequirements("lead", settings, rows) == nil {
			t.Fatal("accepted incorrect frozen roster")
		}
	}
	if validateSubscriptionRequirements("implementer0", settings, requirements) == nil {
		t.Fatal("passed roster-wide proof to a lazy peer")
	}
	data, err := json.Marshal(workerConfig{Settings: settings, SubscriptionRequirements: requirements})
	if err != nil || !strings.Contains(string(data), `"Subscription":"daybreak"`) ||
		!strings.Contains(string(data), `"subscriptionRequirements":[{"Model":"lead-model","Thinking":"high"},{"Model":"peer-model","Thinking":"xhigh"}]`) {
		t.Fatalf("Go/JS wire mismatch: %s (%v)", data, err)
	}
	proof := workerIdentityProof{Version: 1, InputDelivery: 1, NativeID: "native", Model: settings.Model, Provider: settings.Provider, Thinking: settings.Thinking, Subscription: settings.Subscription}
	data, _ = json.Marshal(proof)
	var decoded workerIdentityProof
	if err := json.Unmarshal(data, &decoded); err != nil || decoded != proof {
		t.Fatalf("direct proof rejected: %+v (%v)", decoded, err)
	}
	invalid := strings.Replace(string(data), `"subscription":"daybreak"`, `"subscription":""`, 1)
	if json.Unmarshal([]byte(invalid), &decoded) == nil {
		t.Fatal("present empty subscription consumed as legacy")
	}
	proof.Subscription = ""
	data, _ = json.Marshal(proof)
	if strings.Contains(string(data), "subscription") || json.Unmarshal(data, &decoded) != nil || decoded.Subscription != "" {
		t.Fatal("legacy proof changed")
	}
}
