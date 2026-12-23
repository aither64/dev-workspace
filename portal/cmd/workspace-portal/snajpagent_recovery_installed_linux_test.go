package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestSnajpagentRecoveryOrderedSourcePolicy(t *testing.T) {
	root := func(letter string) string { return "/nix/store/" + strings.Repeat(letter, 32) + "-dev-workspace" }
	h, d, other, target := root("a"), root("b"), root("c"), root("d")
	reader := root("f") + "/bin/snajpagent"
	selected := &portalServingSelection{savedPrimary: h, previousPrimary: d, recoveryPackage: target}
	authority := snajpagentNewAuthority{OwnerUID: 1000, WorkspaceRoot: "/workspace", StateRoot: "/state",
		HostHelper: root("g") + "/bin/workspace-snajpagent-host"}
	ordered := []string{h, d}
	for _, test := range []struct {
		name, source, reader string
		marker, policy       []string
		want                 bool
	}{
		{"H", h, reader, ordered, ordered, true},
		{"D", d, reader, ordered, ordered, true},
		{"other predecessor", other, reader, ordered, ordered, false},
		{"reversed marker and policy", h, reader, []string{d, h}, []string{d, h}, false},
		{"omitted marker and policy", h, reader, []string{h}, []string{h}, false},
		{"crossed marker and policy", h, reader, []string{h, other}, []string{h, other}, false},
		{"duplicate marker and policy", h, reader, []string{h, h}, []string{h, h}, false},
		{"reversed helper", h, reader, ordered, []string{d, h}, false},
		{"omitted helper", h, reader, ordered, []string{h}, false},
		{"crossed helper", h, reader, ordered, []string{h, other}, false},
		{"reader in predecessor root", d, d + "/bin/snajpagent", ordered, ordered, false},
		{"reader in target root", d, target + "/bin/snajpagent", ordered, ordered, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			marker := snajpagentRecoveryPair{Schema: 2, Sources: test.marker, Reader: test.reader}
			sources, err := checkSnajpagentRecoverySources(selected, test.source, target, marker)
			if err == nil {
				if !slices.Equal(sources, ordered) {
					t.Fatalf("checked sources = %v, want %v", sources, ordered)
				}
				policy, marshalErr := json.Marshal(map[string]any{
					"owner_uid": authority.OwnerUID, "state_root": authority.StateRoot,
					"host_state": "/var/lib/dev-workspaces/snajpagent-runtime-host",
					"systemctl":  root("h") + "/bin/systemctl", "timeout": root("h") + "/bin/timeout",
					"update_policy": map[string]any{
						"schema": 1, "workspace": authority.WorkspaceRoot, "incumbent_helper": authority.HostHelper,
						"target": target, "sources": test.policy,
					},
				})
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				err = checkSnajpagentHostUpdatePolicy(policy, authority, target, sources)
			}
			if (err == nil) != test.want {
				t.Fatalf("admission error = %v, want acceptance %v", err, test.want)
			}
		})
	}
}

func TestSnajpagentRecoveryOriginalAuthorityBytes(t *testing.T) {
	wire := []byte("{\"schema\":3,\"workspace_name\":\"fixture\",\"workspace_root\":\"/work/fixture\"," +
		"\"gateway_provider\":\"test-gateway\",\"gateway_turns\":\"write\",\"goal_policy\":true," +
		"\"owner_uid\":1000,\"owner_home\":\"/home/fixture\",\"state_root\":\"/state/native\"," +
		"\"host_helper\":\"" + fixtureSnajpagentHostHelper + "\",\"nix_store\":\"" + fixtureSnajpagentNixStore + "\"}")
	authority, err := decodeSnajpagentNewAuthority(wire)
	if err != nil {
		t.Fatal(err)
	}
	digest := snajpagentRecoverySHA(wire)
	if err := checkSnajpagentRecoveryOriginalAuthority(wire, digest, authority); err != nil {
		t.Fatal(err)
	}
	changed := append(append([]byte(nil), wire...), '\n')
	if err := checkSnajpagentRecoveryOriginalAuthority(changed, digest, authority); err == nil {
		t.Fatal("admitted changed installed bytes with otherwise equal rights")
	}
	authority.GoalPolicy = false
	if err := checkSnajpagentRecoveryOriginalAuthority(wire, digest, authority); err == nil {
		t.Fatal("admitted a different current authority")
	}
}
