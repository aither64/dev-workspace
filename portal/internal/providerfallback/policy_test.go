package providerfallback

import (
	"encoding/json"
	"strings"
	"testing"
)

const configJSON = `{"schema":1,"maxTransitionsPerChain":1,"rules":[{"id":"cyber-blue","backend":"codex","from":{"providers":["codex-lb","openai"]},"on":["cyber_policy"],"target":{"provider":"openai","model":"gpt-daybreak-blue-latest"},"continue":true}]}`

func TestTypedTerminalCategories(t *testing.T) {
	for _, v := range []struct {
		status, code string
		want         Category
	}{
		{"failed", "cyberPolicy", CyberPolicy}, {"failed", "usageLimitExceeded", UsageExhausted},
		{"inProgress", "cyberPolicy", ""}, {"completed", "cyberPolicy", ""},
		{"failed", "rateLimitExceeded", ""}, {"failed", "serverOverloaded", ""},
		{"failed", "429", ""}, {"failed", "cyber_policy", ""}, {"failed", "other", ""},
		{"failed", "budgetLimitExceeded", ""}, {"failed", "", ""},
	} {
		if got := CodexCategory(v.status, v.code); got != v.want {
			t.Errorf("%q/%q: %q, want %q", v.status, v.code, got, v.want)
		}
	}
}

func TestMatchingPreservesExecutedEffortAndBudget(t *testing.T) {
	c, err := Decode([]byte(configJSON))
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"openai", "codex-lb"} {
		for _, effort := range []string{"low", "high", "xhigh"} {
			e := FailureEvent{Backend: "codex", Provider: provider, Model: "gpt-6.1-sol", ReasoningEffort: effort, Category: CyberPolicy}
			selection := c.Match(e, 0)
			if selection == nil || selection.Target.Provider != "openai" || selection.Target.Model != "gpt-daybreak-blue-latest" || selection.ReasoningEffort != effort || !selection.Continue {
				t.Fatalf("%s/%s: %+v", provider, effort, selection)
			}
			if c.Match(e, 1) != nil {
				t.Fatal("charged chain selected another transition")
			}
			e.Provider, e.Model = selection.Target.Provider, selection.Target.Model
			if c.Match(e, 0) != nil {
				t.Fatal("target-to-self loop")
			}
		}
	}
	if c.Match(FailureEvent{Backend: "snajpagent", Provider: "codex-lb", Model: "gpt-6.1-sol", ReasoningEffort: "high", Category: CyberPolicy}, 0) != nil {
		t.Fatal("Codex portal rules selected a target for Snajpagent")
	}
	if c.Match(FailureEvent{Backend: "codex", Provider: "openai", Category: UsageExhausted}, 0) != nil {
		t.Fatal("usage enabled without an opt-in rule")
	}
}

func TestFirstMatchExactModelsAndUsageOptIn(t *testing.T) {
	c, err := Decode([]byte(configJSON))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Rules[0]
	r.ID = "usage-first"
	r.From.Models = []string{"source-model"}
	r.On = []Category{UsageExhausted}
	r.Target.Model = "first-target"
	c.Rules = append([]Rule{r}, c.Rules...)
	r.ID = "usage-second"
	r.Target.Model = "second-target"
	c.Rules = append(c.Rules, r)
	data, _ := json.Marshal(c)
	c, err = Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	e := FailureEvent{Backend: "codex", Provider: "codex-lb", Model: "source-model", ReasoningEffort: "xhigh", Category: UsageExhausted}
	if got := c.Match(e, 0); got == nil || got.RuleID != "usage-first" || got.Target.Model != "first-target" {
		t.Fatalf("first match: %+v", got)
	}
	e.Model = "different-model"
	if c.Match(e, 0) != nil {
		t.Fatal("nonexact model matched")
	}
	e.Model = "source-model"
	e.Backend = "pi"
	if c.Match(e, 0) != nil {
		t.Fatal("unsupported backend matched")
	}
}

func TestStrictConfiguration(t *testing.T) {
	for name, data := range map[string]string{
		"effort override":       strings.Replace(configJSON, `"model":"gpt-daybreak-blue-latest"`, `"model":"gpt-daybreak-blue-latest","reasoningEffort":"low"`, 1),
		"duplicate field":       strings.Replace(configJSON, `"schema":1`, `"schema":1,"schema":1`, 1),
		"unknown field":         strings.Replace(configJSON, `"schema":1`, `"schema":1,"command":"exec"`, 1),
		"null budget":           strings.Replace(configJSON, `"maxTransitionsPerChain":1`, `"maxTransitionsPerChain":null`, 1),
		"loop budget":           strings.Replace(configJSON, `"maxTransitionsPerChain":1`, `"maxTransitionsPerChain":2`, 1),
		"zero budget":           strings.Replace(configJSON, `"maxTransitionsPerChain":1`, `"maxTransitionsPerChain":0`, 1),
		"unknown category":      strings.Replace(configJSON, `"cyber_policy"`, `"rate_limited"`, 1),
		"empty provider":        strings.Replace(configJSON, `"provider":"openai"`, `"provider":""`, 1),
		"URL target":            strings.Replace(configJSON, `"provider":"openai"`, `"provider":"https://example.test"`, 1),
		"empty model":           strings.Replace(configJSON, `"model":"gpt-daybreak-blue-latest"`, `"model":""`, 1),
		"empty sources":         strings.Replace(configJSON, `["codex-lb","openai"]`, `[]`, 1),
		"duplicate source":      strings.Replace(configJSON, `["codex-lb","openai"]`, `["openai","openai"]`, 1),
		"empty model condition": strings.Replace(configJSON, `"providers":["codex-lb","openai"]`, `"providers":["codex-lb","openai"],"models":[]`, 1),
		"nonJSON":               `schema: 1`, "trailing": configJSON + `{}`, "oversized": strings.Repeat(" ", MaxBytes) + configJSON,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode([]byte(data)); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
	c, _ := Decode([]byte(configJSON))
	c.Rules = append(c.Rules, c.Rules[0])
	data, _ := json.Marshal(c)
	if _, err := Decode(data); err == nil {
		t.Fatal("duplicate rule ID accepted")
	}
	a, err := Decode([]byte(strings.Replace(configJSON, `"maxTransitionsPerChain":1,`, "", 1)))
	if err != nil || a.MaxTransitionsPerChain != 1 {
		t.Fatalf("default budget: %+v %v", a, err)
	}
	b, _ := Decode([]byte(configJSON))
	if a.Digest != b.Digest {
		t.Fatal("equivalent default changes policy identity")
	}
	if missing, err := Read(t.TempDir() + "/absent.json"); err != nil || missing.Match(FailureEvent{}, 0) != nil {
		t.Fatal("missing configuration enabled routing")
	}
}
