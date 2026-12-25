package providerconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func selectableFixture() (Config, LaunchMenu) {
	gateway := "https://gateway.example.invalid/v1"
	digest := sha256.Sum256([]byte(gateway))
	subscriptionDigest := sha256.Sum256([]byte(subscriptionBase))
	menu := LaunchMenu{
		AuthorityRevision: strings.Repeat("a", 64),
		Initial:           Selection{Profile: Gateway, Model: Model{ID: "gateway-model", Effort: "low"}},
		Profiles: []LaunchProfile{
			{HostProvider: "approved-gateway", Label: "Approved gateway", BaseURL: gateway,
				KeyFile: "/run/credentials/gateway", Native: Gateway,
				EndpointSHA256: hex.EncodeToString(digest[:]), Protocol: ProtocolResponses,
				Models: []LaunchModel{{ID: "gateway-model", Efforts: []string{"low", "high"}}}},
			{HostProvider: "openai", Label: "OpenAI", BaseURL: subscriptionBase, Native: Subscription,
				EndpointSHA256: hex.EncodeToString(subscriptionDigest[:]), Protocol: ProtocolCodex,
				Models: []LaunchModel{{ID: "subscription-model", Efforts: []string{"high"}}}},
		},
	}
	return Config{GatewayBaseURL: gateway, GatewayKeyFile: menu.Profiles[0].KeyFile,
		GatewayExactTokenCountOff: true, Primary: menu.Initial}, menu
}

func TestPrepareSelectableProviderMenu(t *testing.T) {
	config, menu := selectableFixture()
	prepared, err := PrepareSelectable(config, menu)
	if err != nil {
		t.Fatal(err)
	}
	ini := string(prepared.INI)
	for _, expected := range []string{
		"# dev-workspace-selection-v1 ",
		"provider = codex-lb\nmodel = gateway-model\nreasoning_effort = low\n",
		"[provider codex-lb]\n",
		"exact_token_count = false\n",
		"[model-limit codex-lb/gateway-model]\nreasoning_efforts = [\"low\",\"high\"]\n",
	} {
		if !strings.Contains(ini, expected) {
			t.Fatalf("selectable INI lacks %q:\n%s", expected, ini)
		}
	}
	again, err := PrepareSelectable(config, menu.Clone())
	if err != nil || string(again.INI) != ini {
		t.Fatalf("selectable rendering was not deterministic: %v", err)
	}

	gatewayOnly := menu.Clone()
	gatewayOnly.Profiles = gatewayOnly.Profiles[:1]
	if _, err := PrepareSelectable(config, gatewayOnly); err == nil {
		t.Fatal("accepted a selectable launch without its subscription profile")
	}

	changed := menu.Clone()
	changed.Profiles[0].Models[0].Efforts[0] = "medium"
	if _, err := PrepareSelectable(config, changed); err == nil {
		t.Fatal("accepted a menu that no longer contains the admitted initial tuple")
	}
	config.GatewayExactTokenCountOff = false
	if _, err := PrepareSelectable(config, menu); err == nil {
		t.Fatal("accepted selectable gateway token counting")
	}
}

func TestDirectLaunchChoicesKeepWorkerMenu(t *testing.T) {
	config, original := selectableFixture()
	config.Primary = Selection{Profile: Subscription, Model: Model{ID: "subscription-model", Effort: "high"}}
	ini, err := PrepareDirect(config, original, true)
	if err != nil {
		t.Fatal(err)
	}
	current := original.Clone()
	current.AuthorityRevision = strings.Repeat("c", 64)
	current.Profiles[1].Models = []LaunchModel{{ID: "new-only", Efforts: []string{"low"}}}
	current.Initial = Selection{Profile: Subscription, Model: Model{ID: "new-only", Effort: "low"}}
	saved, err := DirectLaunchChoices(ini.INI, current, config.Primary)
	if err != nil {
		t.Fatal(err)
	}
	again, err := PrepareDirect(config, saved, true)
	if err != nil || string(again.INI) != string(ini.INI) || saved.permits(current.Initial) || !current.permits(current.Initial) {
		t.Fatal("new offers changed the existing worker or leaked into its menu")
	}
	if _, err := DirectLaunchChoices(ini.INI[1:], current, config.Primary); err == nil {
		t.Fatal("accepted missing launch metadata")
	}
}
