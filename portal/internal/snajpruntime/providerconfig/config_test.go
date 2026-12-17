package providerconfig

import (
	"encoding/json"
	"strings"
	"testing"
)

func sampleConfig() Config {
	return Config{
		GatewayBaseURL: "https://gateway.example.invalid/responses-api/v1/",
		GatewayKeyFile: "/run/example-credentials/gateway key",
		Primary:        Selection{Profile: Gateway, Model: Model{ID: "provider/standard-model", Effort: "medium"}},
		Fallback:       &SubscriptionFallback{Model: Model{ID: "gpt-5.5", Effort: "high"}, Daybreak: true},
	}
}

func TestPrepareProviderINI(t *testing.T) {
	const expected = `[agent]
provider = codex-lb
model = provider/standard-model
reasoning_effort = medium
fallback_model = codex/"gpt-5.5"/"high"

[provider codex]
auth = chatgpt
base_url = https://chatgpt.com/backend-api/codex
fallback_daybreak = true

[provider codex-lb]
auth = api_key
base_url = https://gateway.example.invalid/responses-api/v1
api_key = /run/example-credentials/gateway key
`
	const expectedStatus = `{"Profiles":[{"ID":"codex","Auth":"chatgpt"},{"ID":"codex-lb","Auth":"api_key"}]}`
	for _, test := range []struct {
		name          string
		tokenCountOff bool
		wantINI       string
	}{
		{"default", false, expected},
		{"gateway token count off", true, expected + "exact_token_count = false\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := sampleConfig()
			config.GatewayExactTokenCountOff = test.tokenCountOff
			prepared, err := Prepare(config)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(prepared.INI); got != test.wantINI {
				t.Fatalf("INI differs from expected native configuration:\n%s", got)
			}
			status, err := json.Marshal(prepared)
			if err != nil {
				t.Fatal(err)
			}
			if string(status) != expectedStatus {
				t.Fatalf("status = %s", status)
			}
		})
	}
}

func TestManagedGatewayKeyPath(t *testing.T) {
	config, menu := selectableFixture()
	prepared, err := PrepareSelectable(config, menu)
	if err != nil {
		t.Fatal(err)
	}
	ini := string(prepared.INI) + "\n[irc]\nroom_name = #team\n"
	if path, ok := ManagedGatewayKeyPath([]byte(ini)); !ok || path != config.GatewayKeyFile {
		t.Fatal("managed selectable INI did not retain the exact gateway path")
	}
	key := "api_key = " + config.GatewayKeyFile
	for _, tc := range []struct{ name, ini string }{
		{"environment", strings.Replace(ini, key, "api_key = ${FIXTURE_KEY}", 1)},
		{"literal", strings.Replace(ini, key, `api_key = "fixture literal"`, 1)},
		{"relative", strings.Replace(ini, key, "api_key = fixture-key", 1)},
		{"another path", strings.Replace(ini, key, key+"\napi_key = /other/file", 1)},
		{"duplicate provider", ini + "\n[provider codex-lb]\nauth = api_key\nbase_url = https://fixture.example/v1\napi_key = /other/file\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if path, ok := ManagedGatewayKeyPath([]byte(tc.ini)); ok || path != "" {
				t.Fatal("noncanonical managed source supplied a gateway path")
			}
		})
	}
}

func TestPrepareFixedGateway(t *testing.T) {
	config := sampleConfig()
	config.Fallback = nil
	config.GatewayExactTokenCountOff = true
	const expected = `[agent]
provider = codex-lb
model = provider/standard-model
reasoning_effort = medium

[provider codex-lb]
auth = api_key
base_url = https://gateway.example.invalid/responses-api/v1
api_key = /run/example-credentials/gateway key
exact_token_count = false
`
	ini, err := PrepareFixedGateway(config)
	if err != nil || string(ini) != expected {
		t.Fatalf("fixed gateway INI = %q, %v", ini, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*Config)
	}{
		{"subscription", func(c *Config) { c.Primary.Profile = Subscription }},
		{"fallback", func(c *Config) { c.Fallback = sampleConfig().Fallback }},
		{"exact token counting", func(c *Config) { c.GatewayExactTokenCountOff = false }},
		{"gateway endpoint", func(c *Config) { c.GatewayBaseURL = "https://gateway.invalid" }},
		{"key reference", func(c *Config) { c.GatewayKeyFile = "relative/key" }},
		{"model", func(c *Config) { c.Primary.Model.ID = "none" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := config
			tc.edit(&changed)
			if ini, err := PrepareFixedGateway(changed); err == nil || ini != nil {
				t.Fatalf("invalid fixed gateway rendered: %q, %v", ini, err)
			}
		})
	}
}

func TestPrepareOptionalFallback(t *testing.T) {
	config := sampleConfig()
	config.Primary.Profile = Subscription
	config.Primary.Model = Model{ID: "gpt-5.5", Effort: "low"}
	config.Fallback = nil
	prepared, err := Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	if ini := string(prepared.INI); strings.Contains(ini, "fallback_") ||
		!strings.Contains(ini, "provider = codex\nmodel = gpt-5.5\nreasoning_effort = low\n") {
		t.Fatalf("unexpected subscription primary configuration:\n%s", ini)
	}
	config.Fallback = &SubscriptionFallback{Model: Model{ID: "standard/model:snapshot", Effort: "high"}}
	prepared, err = Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	if ini := string(prepared.INI); !strings.Contains(ini, `fallback_model = codex/"standard/model:snapshot"/"high"`) ||
		strings.Contains(ini, "fallback_daybreak") {
		t.Fatalf("unexpected fallback without Daybreak:\n%s", ini)
	}
}

func TestPrepareRejectsUnsafeInput(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*Config)
	}{
		{"unknown provider", func(c *Config) { c.Primary.Profile = "external" }},
		{"gateway userinfo", func(c *Config) { c.GatewayBaseURL = "https://user:fixture@host.invalid/v1" }},
		{"gateway injection", func(c *Config) { c.GatewayBaseURL = "https://host.invalid/v1\n[provider rogue]" }},
		{"gateway query", func(c *Config) { c.GatewayBaseURL = "https://host.invalid/v1?" }},
		{"gateway fragment", func(c *Config) { c.GatewayBaseURL = "https://host.invalid/v1#x" }},
		{"gateway wrong scheme", func(c *Config) { c.GatewayBaseURL = "ftp://host.invalid/v1" }},
		{"gateway missing host", func(c *Config) { c.GatewayBaseURL = "https:///v1" }},
		{"gateway wrong path", func(c *Config) { c.GatewayBaseURL = "https://host.invalid/v2" }},
		{"gateway opaque escaped suffix", func(c *Config) { c.GatewayBaseURL = "https://host.invalid/api%2Fv1" }},
		{"gateway oversized", func(c *Config) { c.GatewayBaseURL = "https://host.invalid/" + strings.Repeat("a", maxURLBytes) + "/v1" }},
		{"key literal", func(c *Config) { c.GatewayKeyFile = `"fixture"` }},
		{"key environment", func(c *Config) { c.GatewayKeyFile = "${FIXTURE}" }},
		{"relative key path", func(c *Config) { c.GatewayKeyFile = "relative/gateway" }},
		{"key traversal", func(c *Config) { c.GatewayKeyFile = "/one/../two" }},
		{"key injection", func(c *Config) { c.GatewayKeyFile = "/key\r\napi_key=fixture" }},
		{"key trimmed", func(c *Config) { c.GatewayKeyFile = "/key " }},
		{"key oversized", func(c *Config) { c.GatewayKeyFile = "/" + strings.Repeat("a", maxKeyPathBytes) }},
		{"primary missing model", func(c *Config) { c.Primary.Model.ID = "" }},
		{"primary default model", func(c *Config) { c.Primary.Model.ID = "default" }},
		{"primary disabled model", func(c *Config) { c.Primary.Model.ID = "none" }},
		{"primary model injection", func(c *Config) { c.Primary.Model.ID = "one\x00two" }},
		{"primary model malformed UTF-8", func(c *Config) { c.Primary.Model.ID = "one\xff" }},
		{"primary oversized multibyte model", func(c *Config) { c.Primary.Model.ID = strings.Repeat("é", 128) }},
		{"primary missing effort", func(c *Config) { c.Primary.Model.Effort = "" }},
		{"primary default effort", func(c *Config) { c.Primary.Model.Effort = "default" }},
		{"fallback alias", func(c *Config) { c.Fallback.Model.ID = "gpt-daybreak-deprecated" }},
		{"fallback selector injection", func(c *Config) { c.Fallback.Model.ID = `model"/other/"value` }},
		{"fallback missing effort", func(c *Config) { c.Fallback.Model.Effort = "" }},
		{"fallback oversized effort", func(c *Config) { c.Fallback.Model.Effort = strings.Repeat("a", maxEffortBytes+1) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := sampleConfig()
			test.edit(&config)
			prepared, err := Prepare(config)
			if err == nil || prepared.INI != nil || prepared.Profiles != [2]ConfiguredProfile{} {
				t.Fatal("expected an error and no prepared configuration")
			}
			if strings.Contains(err.Error(), "fixture") {
				t.Fatal("error contains an input value")
			}
		})
	}
}
