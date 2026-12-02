// Package providerfallback selects configured routes for typed terminal failures.
// It has no authority to discover models, change settings, or submit input.
package providerfallback

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
)

const MaxBytes = 64 * 1024
const MaxRules = 64

type Category string

const (
	CyberPolicy    Category = "cyber_policy"
	UsageExhausted Category = "usage_exhausted"
)

// CodexCategory accepts only exact App Server terminal discriminators. HTTP
// status, usage previews and error text cannot establish these categories.
func CodexCategory(status, code string) Category {
	if status != "failed" {
		return ""
	}
	switch code {
	case "cyberPolicy":
		return CyberPolicy
	case "usageLimitExceeded":
		return UsageExhausted
	default:
		return ""
	}
}

type Source struct {
	Providers []string `json:"providers"`
	Models    []string `json:"models,omitempty"`
}

// Targets intentionally have no effort field. Execution must preserve the
// failing turn's authoritative effort and validate it at the destination.
type Target struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

type Rule struct {
	ID       string     `json:"id"`
	Backend  string     `json:"backend"`
	From     Source     `json:"from"`
	On       []Category `json:"on"`
	Target   Target     `json:"target"`
	Continue bool       `json:"continue"`
}

type Config struct {
	Schema                 int    `json:"schema"`
	MaxTransitionsPerChain int    `json:"maxTransitionsPerChain"`
	Rules                  []Rule `json:"rules"`
	Digest                 string `json:"-"`
}

var providerID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)
var ruleID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
var digestID = regexp.MustCompile(`^[0-9a-f]{64}$`)
var effortID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
var ErrConfig = errors.New("invalid provider fallback configuration")

// Read treats an absent package configuration as no routing. A malformed
// installed configuration remains an error; it never becomes a default policy.
func Read(path string) (Config, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return Config{}, err
	}
	return Decode(data)
}

func Decode(data []byte) (Config, error) {
	if len(data) > MaxBytes || !json.Valid(data) {
		return Config{}, ErrConfig
	}
	var syntax yaml.Node
	if yaml.Unmarshal(data, &syntax) != nil || len(syntax.Content) != 1 || !uniqueObject(syntax.Content[0]) {
		return Config{}, ErrConfig
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields["schema"] == nil || fields["rules"] == nil {
		return Config{}, ErrConfig
	}
	var rules []map[string]json.RawMessage
	if json.Unmarshal(fields["rules"], &rules) != nil {
		return Config{}, ErrConfig
	}
	for _, r := range rules {
		if string(r["continue"]) != "true" && string(r["continue"]) != "false" {
			return Config{}, ErrConfig
		}
	}
	c := Config{MaxTransitionsPerChain: 1}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF {
		return Config{}, ErrConfig
	}
	if c.Schema != 1 || c.MaxTransitionsPerChain != 1 || c.Rules == nil || len(c.Rules) > MaxRules {
		return Config{}, ErrConfig
	}
	ids := map[string]bool{}
	for _, r := range c.Rules {
		if !ruleID.MatchString(r.ID) || ids[r.ID] || r.Backend != "codex" || !uniqueIDs(r.From.Providers, providerID, 32) || (r.From.Models != nil && !uniqueIDs(r.From.Models, modelID, 64)) || !providerID.MatchString(r.Target.Provider) || !modelID.MatchString(r.Target.Model) || len(r.On) == 0 || len(r.On) > 2 {
			return Config{}, ErrConfig
		}
		ids[r.ID] = true
		seen := map[Category]bool{}
		for _, cat := range r.On {
			if (cat != CyberPolicy && cat != UsageExhausted) || seen[cat] {
				return Config{}, ErrConfig
			}
			seen[cat] = true
		}
	}
	canonical, err := json.Marshal(c)
	if err != nil {
		return Config{}, ErrConfig
	}
	h := sha256.Sum256(canonical)
	c.Digest = hex.EncodeToString(h[:])
	return c, nil
}

func uniqueIDs(values []string, pattern *regexp.Regexp, max int) bool {
	if len(values) == 0 || len(values) > max {
		return false
	}
	seen := map[string]bool{}
	for _, v := range values {
		if !pattern.MatchString(v) || seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}

// JSON nulls and duplicate object keys are configuration mistakes, including
// optional fields. They must not acquire zero-value/default interpretations.
func uniqueObject(n *yaml.Node) bool {
	if n.Tag == "!!null" {
		return false
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i].Value
			if seen[key] || !uniqueObject(n.Content[i+1]) {
				return false
			}
			seen[key] = true
		}
	} else {
		for _, child := range n.Content {
			if !uniqueObject(child) {
				return false
			}
		}
	}
	return true
}

// FailureEvent is populated by the adapter only after proving current managed
// execution. Identity/proof fields are retained by the retry owner, not inferred
// by this matcher from a transcript or notification.
type FailureEvent struct {
	Backend         string
	WorkerIdentity  string
	BindingRevision uint64
	Thread          string
	Turn            string
	Provider        string
	Model           string
	ReasoningEffort string
	Category        Category
	ProofDigest     string
}

type Selection struct {
	PolicyDigest    string `json:"policyDigest"`
	RuleID          string `json:"ruleId"`
	Target          Target `json:"target"`
	ReasoningEffort string `json:"reasoningEffort"`
	Continue        bool   `json:"continue"`
}

func (s Selection) Valid() bool {
	return digestID.MatchString(s.PolicyDigest) && ruleID.MatchString(s.RuleID) && providerID.MatchString(s.Target.Provider) && modelID.MatchString(s.Target.Model) && effortID.MatchString(s.ReasoningEffort)
}

// Match is ordered first-match selection with one charged transition per chain.
// A target equal to the current tuple is skipped. It never resets a budget or
// chooses an alternate target when availability/effort validation fails later.
func (c Config) Match(e FailureEvent, transitions int) *Selection {
	if c.Schema != 1 || c.Digest == "" || transitions < 0 || transitions >= c.MaxTransitionsPerChain {
		return nil
	}
	for _, r := range c.Rules {
		if r.Backend != e.Backend || !slices.Contains(r.From.Providers, e.Provider) || r.From.Models != nil && !slices.Contains(r.From.Models, e.Model) || !slices.Contains(r.On, e.Category) || r.Target.Provider == e.Provider && r.Target.Model == e.Model {
			continue
		}
		return &Selection{PolicyDigest: c.Digest, RuleID: r.ID, Target: r.Target, ReasoningEffort: e.ReasoningEffort, Continue: r.Continue}
	}
	return nil
}
