package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/leadattach"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

const (
	fixtureSnajpagentHostHelper = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-host/bin/workspace-snajpagent-host"
	fixtureSnajpagentNixStore   = "/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-nix/bin/nix-store"
)

func decodeFixtureSnajpagentAuthority(t *testing.T, authority snajpagentNewAuthority) (snajpagentNewAuthority, error) {
	t.Helper()
	data, err := json.Marshal(authority)
	if err != nil {
		t.Fatal(err)
	}
	return decodeSnajpagentNewAuthority(data)
}

func TestInstalledSnajpagentSelectionMenuIsSchemaThreeAndCanonical(t *testing.T) {
	authority := snajpagentNewAuthority{
		Schema: 3, WorkspaceName: "fixture", WorkspaceRoot: "/workspace", GatewayProvider: "fixture-gateway",
		OwnerUID: 1000, OwnerHome: "/home/fixture", StateRoot: "/run/fixture",
		HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore, GatewayTurns: "write",
		SelectionMenu: snajpagentSelectionMenu(`{"initial":{"effort":"high","model":"gpt-6","provider":"fixture-gateway"},"profiles":[{"models":[{"efforts":["high","medium"],"model":"gpt-6"}],"provider":"fixture-gateway"},{"models":[{"efforts":["high"],"model":"gpt-6.1"}],"provider":"openai"}]}`),
	}
	decoded, err := decodeFixtureSnajpagentAuthority(t, authority)
	if err != nil || decoded.SelectionMenu != authority.SelectionMenu {
		t.Fatalf("selection menu decode = %q, %v", decoded.SelectionMenu, err)
	}
	catalog := codexproviders.Catalog{Schema: 1, InitialProvider: "fixture-gateway", Providers: []codexproviders.Provider{
		{ID: "openai", Label: "OpenAI", Kind: "subscription"},
		{ID: "fixture-gateway", Label: "Gateway", Kind: "codex-lb", BaseURL: "https://gateway.invalid/v1", TokenFile: "/run/gateway-key"},
	}}
	catalogBytes, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	catalogPath := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catalogPath, catalogBytes, 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalogPath)
	catalogSHA := fmt.Sprintf("%x", sha256.Sum256(catalogBytes))
	base := string(authority.SelectionMenu)
	baseDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(base+"\x00"+catalogSHA)))
	menu, err := resolveSnajpagentSelectionMenu(decoded)
	if err != nil || menu == nil || len(menu.Profiles) != 2 || menu.Profiles[0].HostProvider != "fixture-gateway" ||
		menu.Profiles[1].Native != providerconfig.Subscription || menu.Profiles[1].Protocol != providerconfig.ProtocolCodex ||
		menu.Initial.Model.ID != "gpt-6" || menu.AuthorityRevision != baseDigest || menu.Fallback != nil {
		t.Fatalf("selection menu resolution = %+v, %v", menu, err)
	}
	t.Run("separate direct authority", func(t *testing.T) {
		gatewayProfile := `{"models":[{"efforts":["high","medium"],"model":"gpt-6"}],"provider":"fixture-gateway"}`
		subscriptionProfile := `{"models":[{"efforts":["low"],"model":"gpt-6-luna"},{"efforts":["high","xhigh"],"model":"gpt-6.2-sol"},{"efforts":["xhigh"],"model":"gpt-6.3-astra"}],"provider":"openai"}`
		directWire := `{"initial":{"effort":"low","model":"gpt-6-luna","provider":"openai"},"profiles":[` + gatewayProfile + "," + subscriptionProfile + "]}"
		directDeclaration := `{"schema":1,"workspace_name":"fixture","selection_menu":` + directWire + "}\n"
		menus, err := resolveSnajpagentCompanionMenus([]byte(directDeclaration), decoded)
		direct := menus.Direct
		directDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(directWire+"\x00"+catalogSHA)))
		if err != nil || direct == nil || direct.Initial.Profile != providerconfig.Subscription ||
			direct.Initial.Model != (providerconfig.Model{ID: "gpt-6-luna", Effort: "low"}) ||
			direct.AuthorityRevision != directDigest || direct.Fallback != nil ||
			!reflect.DeepEqual(direct.Profiles[0], menu.Profiles[0]) || len(direct.Profiles[1].Models) != 3 {
			t.Fatalf("direct companion resolution = %+v, %v", direct, err)
		}
		for _, invalid := range []string{
			"",
			strings.Replace(directDeclaration, `"schema":1`, `"schema":1,"schema":1`, 1),
			strings.Replace(directDeclaration, `"workspace_name":"fixture"`, `"workspace_name":"different"`, 1),
			strings.Replace(directDeclaration, `"high","medium"`, `"high"`, 1),
			strings.Replace(directDeclaration, `"low","model":"gpt-6-luna"`, `"xhigh","model":"gpt-6.3-astra"`, 1),
			strings.Replace(directDeclaration, `"initial"`, `"fallback":{"daybreak":false,"effort":"low","model":"gpt-6-luna"},"initial"`, 1),
		} {
			if got, err := resolveSnajpagentCompanionMenus([]byte(invalid), decoded); got != (snajpagentCompanionMenus{}) || err == nil {
				t.Fatal("direct companion accepted invalid scope or mode")
			}
		}
		changedDeclaration := strings.Replace(directDeclaration, `"high","xhigh"`, `"high"`, 1)
		changed, err := resolveSnajpagentCompanionMenus([]byte(changedDeclaration), decoded)
		if err != nil || changed.Direct.AuthorityRevision == direct.AuthorityRevision {
			t.Fatal("changed subscription role rows kept the direct authority revision")
		}
		gatewayWire := strings.Replace(base, `"model":"gpt-6.1"`, `"model":"gpt-6.1"},{"efforts":["high","medium"],"model":"gpt-6-sol"`, 1)
		privateGateway := strings.Replace(gatewayProfile, `"model":"gpt-6"}`, `"model":"gpt-6"},{"efforts":["high","xhigh"],"model":"gpt-6-sol"}`, 1)
		directWithPrivate := strings.Replace(directWire, gatewayProfile, privateGateway, 1)
		companion := `{"schema":1,"workspace_name":"fixture","selection_menu":` + directWithPrivate +
			`,"gateway_selection_menu":` + gatewayWire + `,"fallback":{"daybreak":true,"effort":"original","model":"gpt-6-sol"}}` + "\n"
		extra := `,{"efforts":["xhigh"],"model":"gpt-6-astra"}`
		extended := strings.Replace(companion, `],"provider":"fixture-gateway"`, extra+`],"provider":"fixture-gateway"`, 1)
		if _, err := resolveSnajpagentCompanionMenus([]byte(extended), decoded); err == nil {
			t.Fatal("unpaired private model accepted")
		}
		extended = strings.Replace(extended, `],"provider":"openai"`, extra+`],"provider":"openai"`, 1)
		if _, err := resolveSnajpagentCompanionMenus([]byte(extended), decoded); err != nil {
			t.Fatal(err)
		}
		fresh, err := resolveSnajpagentCompanionMenus([]byte(companion), decoded)
		if err != nil || fresh.Gateway == nil || !fresh.Gateway.FallbackOriginalEffort ||
			fresh.Gateway.Fallback.Model.ID != "gpt-6-sol" || !reflect.DeepEqual(fresh.Gateway.Profiles[0], menu.Profiles[0]) ||
			fresh.Direct.Fallback != nil || len(fresh.Direct.Profiles[0].Models) != 2 {
			t.Fatalf("fresh companion gateways or fallback differ: %+v, %v", fresh, err)
		}
		for _, invalid := range []string{
			strings.Replace(companion, `"effort":"original"`, `"effort":"high"`, 1),
			strings.Replace(companion, `"high","medium"],"model":"gpt-6-sol"`, `"high"],"model":"gpt-6-sol"`, 1),
			strings.Replace(companion, `"high","xhigh"],"model":"gpt-6-sol"`, `"low","xhigh"],"model":"gpt-6-sol"`, 1),
		} {
			if _, err := resolveSnajpagentCompanionMenus([]byte(invalid), decoded); err == nil {
				t.Fatal("fresh companion accepted changed policy or unsupported pair")
			}
		}
		reopened, err := resolveSnajpagentSelectionMenu(decoded)
		if err != nil || !reflect.DeepEqual(reopened, menu) {
			t.Fatal("direct companion changed the original menu")
		}
	})
	for _, mode := range []string{"read", "write"} {
		for _, daybreak := range []bool{false, true} {
			field := fmt.Sprintf(`"fallback":{"daybreak":%t,"effort":"high","model":"gpt-6.1"}`, daybreak)
			for _, variant := range []struct {
				name string
				wire string
			}{
				{"generated", "{" + field + "," + base[1:]},
				{"existing", base[:len(base)-1] + "," + field + "}"},
			} {
				t.Run(fmt.Sprintf("%s/daybreak=%t/%s", mode, daybreak, variant.name), func(t *testing.T) {
					withFallback := authority
					withFallback.GatewayTurns = mode
					withFallback.SelectionMenu = snajpagentSelectionMenu(variant.wire)
					got, err := decodeFixtureSnajpagentAuthority(t, withFallback)
					if err != nil || got != withFallback {
						t.Fatalf("fallback declaration changed or failed to decode: %v", err)
					}
					fallbackMenu, err := resolveSnajpagentSelectionMenu(got)
					want := providerconfig.SubscriptionFallback{
						Model:    providerconfig.Model{ID: "gpt-6.1", Effort: "high"},
						Daybreak: daybreak,
					}
					digest := fmt.Sprintf("%x", sha256.Sum256([]byte(variant.wire+"\x00"+catalogSHA)))
					if err != nil || fallbackMenu == nil || fallbackMenu.Fallback == nil ||
						*fallbackMenu.Fallback != want || fallbackMenu.AuthorityRevision != digest {
						t.Fatalf("fallback or exact authority digest differs: %v", err)
					}
					prepared, err := providerconfig.PrepareSelectable(providerconfig.Config{
						Primary: fallbackMenu.Initial, GatewayBaseURL: "https://gateway.invalid/v1",
						GatewayKeyFile: "/run/gateway-key", GatewayExactTokenCountOff: true,
					}, *fallbackMenu)
					line := fmt.Sprintf("fallback_model = %s/%q/%q\n", providerconfig.Subscription, want.Model.ID, want.Model.Effort)
					if err != nil || !strings.Contains(string(prepared.INI), line) ||
						strings.Contains(string(prepared.INI), "fallback_daybreak = true\n") != daybreak {
						t.Fatalf("rendered fallback differs: %v", err)
					}
				})
			}
		}

		withoutFallback := authority
		withoutFallback.GatewayTurns = mode
		if got, err := decodeFixtureSnajpagentAuthority(t, withoutFallback); err != nil || got != withoutFallback {
			t.Fatalf("%s no-fallback declaration changed or failed to decode: %v", mode, err)
		}
	}

	field := `"fallback":{"daybreak":true,"effort":"high","model":"gpt-6.1"}`
	generated := "{" + field + "," + base[1:]
	gatewayProfile := `{"models":[{"efforts":["high","medium"],"model":"gpt-6"}],"provider":"fixture-gateway"}`
	subscriptionProfile := `{"models":[{"efforts":["high"],"model":"gpt-6.1"}],"provider":"openai"}`
	for _, malformed := range []struct {
		name string
		wire string
	}{
		{"duplicate fallback", generated[:len(generated)-1] + "," + field + "}"},
		{"duplicate Daybreak", strings.Replace(generated, `"daybreak":true`, `"daybreak":true,"daybreak":true`, 1)},
		{"unknown key", strings.Replace(generated, `"daybreak":true`, `"daybreak":true,"extra":false`, 1)},
		{"null fallback", strings.Replace(generated, field, `"fallback":null`, 1)},
		{"null Daybreak", strings.Replace(generated, `"daybreak":true`, `"daybreak":null`, 1)},
		{"missing Daybreak", strings.Replace(generated, `"daybreak":true,`, "", 1)},
		{"fallback in the middle", strings.Replace(base, `,"profiles"`, ","+field+`,"profiles"`, 1)},
		{"oversized menu", strings.Replace(generated, "gpt-6.1", strings.Repeat("x", 8*1024), 1)},
	} {
		t.Run(malformed.name, func(t *testing.T) {
			withFallback := authority
			withFallback.SelectionMenu = snajpagentSelectionMenu(malformed.wire)
			if _, err := decodeFixtureSnajpagentAuthority(t, withFallback); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("authority accepted malformed fallback: %v", err)
			}
		})
	}
	for _, disallowed := range []struct {
		name string
		wire string
	}{
		{"unlisted fallback model", strings.Replace(generated, "gpt-6.1", "other-model", 1)},
		{"unlisted fallback effort", strings.Replace(generated, `"effort":"high"`, `"effort":"low"`, 1)},
		{"reversed profiles", strings.Replace(generated, gatewayProfile+","+subscriptionProfile, subscriptionProfile+","+gatewayProfile, 1)},
	} {
		t.Run(disallowed.name, func(t *testing.T) {
			withFallback := authority
			withFallback.SelectionMenu = snajpagentSelectionMenu(disallowed.wire)
			if disallowed.wire == generated {
				t.Fatal("test declaration did not change")
			}
			got, err := decodeFixtureSnajpagentAuthority(t, withFallback)
			if err != nil {
				t.Fatal(err)
			}
			if menu, err := resolveSnajpagentSelectionMenu(got); !errors.Is(err, errSnajpagentNewAuthority) || menu != nil {
				t.Fatalf("authority resolved the invalid fallback: %v", err)
			}
		})
	}
	gatewayOnly := decoded
	gatewayOnly.SelectionMenu = snajpagentSelectionMenu(`{"initial":{"effort":"high","model":"gpt-6","provider":"fixture-gateway"},"profiles":[{"models":[{"efforts":["high","medium"],"model":"gpt-6"}],"provider":"fixture-gateway"}]}`)
	if menu, err := resolveSnajpagentSelectionMenu(gatewayOnly); !errors.Is(err, errSnajpagentNewAuthority) || menu != nil {
		t.Fatalf("gateway-only selectable menu = %+v, %v", menu, err)
	}
	gatewayOnly.SelectionMenu = ""
	if menu, err := resolveSnajpagentSelectionMenu(gatewayOnly); menu != nil || err != nil {
		t.Fatalf("fixed gateway declaration = %+v, %v", menu, err)
	}
	authority.Schema, authority.GatewayTurns = 1, ""
	if _, err := decodeFixtureSnajpagentAuthority(t, authority); err == nil {
		t.Fatal("accepted a selection menu on the legacy declaration")
	}
	var invalidMenu snajpagentSelectionMenu
	if err := invalidMenu.UnmarshalJSON([]byte(`{"profiles":[],"initial":{"provider":"x","model":"m","effort":"e"},"profiles":[]}`)); err == nil {
		t.Fatal("accepted duplicate selection-menu keys")
	}
}

func TestInstalledSnajpagentNewOptInAndDrift(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installed portal runs as workspace owner")
	}
	scope := t.TempDir()
	data := fmt.Sprintf(`{"schema":1,"workspace_name":"fixture","workspace_root":%q,"gateway_provider":"test-gateway",
        "owner_uid":%d,"owner_home":%q,"state_root":%q,
        "host_helper":"/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-host/bin/workspace-snajpagent-host",
        "nix_store":"/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-nix/bin/nix-store"}`,
		filepath.Join(scope, "work"), os.Geteuid(), filepath.Join(scope, "home"), filepath.Join(scope, "runtime"))
	authority, err := decodeSnajpagentNewAuthority([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(data, `"schema":1`, `"schema":1,"schema":1`, 1),
		strings.Replace(data, `"schema":1`, `"Schema":1`, 1),
		strings.Replace(data, `"gateway_provider":"test-gateway"`, `"gateway_provider":null`, 1),
		data + " {}",
	} {
		if _, err := decodeSnajpagentNewAuthority([]byte(invalid)); err == nil {
			t.Fatal("accepted invalid authority")
		}
	}
	file := filepath.Join(scope, "authority.json")
	if err := os.WriteFile(file, []byte(data), 0444); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(scope, "alias")
	if err := os.Symlink(file, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnajpagentAuthorityFile(alias, uint32(os.Geteuid())); err == nil {
		t.Fatal("accepted a symlink authority")
	}
	if _, err := readSnajpagentAuthorityFile(file, 0); err == nil {
		t.Fatal("accepted a workspace-owned authority")
	}
	options := serveOptions{
		workspace: authority.WorkspaceRoot, workspaceName: authority.WorkspaceName,
		transitionLock: filepath.Join(scope, "transition.lock"), authorityDir: filepath.Join(scope, "authority"),
		userStateRoot: filepath.Join(scope, "user-state"),
	}
	checkRegistration := func(context.Context, string, string) error { return nil }
	missing := func() (snajpagentNewAuthority, error) { return snajpagentNewAuthority{}, os.ErrNotExist }
	current := authority
	load := func() (snajpagentNewAuthority, error) { return current, nil }
	packageChecks := 0
	var packageErr error
	verify := func(serveOptions, snajpagentNewAuthority) error { packageChecks++; return packageErr }
	ctx := t.Context()
	if services, enabled, err := composeSnajpagentNew(ctx, options, nil, missing, verify); err != nil || services != nil || enabled || packageChecks != 0 {
		t.Fatalf("ordinary startup = %v, %v", services, err)
	}
	other := options
	other.workspace = filepath.Join(scope, "other")
	if services, enabled, err := composeSnajpagentNew(ctx, other, checkRegistration, load, verify); err != nil || services != nil || enabled || packageChecks != 0 {
		t.Fatalf("foreign startup = %v, %v", services, err)
	}
	if _, enabled, err := composeSnajpagentNew(ctx, options, nil, load, verify); err == nil || enabled {
		t.Fatal("installed New accepted absent registry reader")
	}
	services, enabled, err := composeSnajpagentNew(ctx, options, checkRegistration, load, verify)
	if err != nil || services == nil || enabled || services.GatewayTextV1 || services.CheckHistoryPair != nil || packageChecks != 1 ||
		services.HostHelper != authority.HostHelper ||
		!strings.HasPrefix(services.AuthDirectory, filepath.Join(authority.OwnerHome, ".local/state/dev-workspaces/snajpagent/work-")) {
		t.Fatalf("selected workspace startup = %v, %v", services, err)
	}
	packageErr = errors.New("profile moved")
	if err := services.CheckAuthority(ctx); !errors.Is(err, packageErr) || packageChecks != 2 {
		t.Fatalf("profile drift = %v", err)
	}
	current.GatewayProvider = "other"
	if err := services.CheckAuthority(ctx); !errors.Is(err, errSnajpagentNewAuthority) || packageChecks != 2 {
		t.Fatalf("authority drift = %v", err)
	}
}

func TestInstalledSnajpagentClosedDeclaration(t *testing.T) {
	const legacy = `{"schema":1,"workspace_name":"fixture","workspace_root":"/work/fixture","gateway_provider":"test-gateway",
        "owner_uid":1000,"owner_home":"/home/fixture","state_root":"/state/native",
        "host_helper":"` + fixtureSnajpagentHostHelper + `","nix_store":"` + fixtureSnajpagentNixStore + `"}`
	const field = `"gateway_text_v1":true`
	closed := strings.Replace(legacy, `"schema":1`, `"schema":2,`+field, 1)
	const mode = `"gateway_turns":"read"`
	paired := strings.Replace(legacy, `"schema":1`, `"schema":3,`+mode, 1)
	for _, wire := range []struct {
		schema int
		mode   string
		data   string
	}{
		{1, "", legacy},
		{2, "", closed},
		{3, "read", paired},
		{3, "write", strings.Replace(paired, mode, `"gateway_turns":"write"`, 1)},
	} {
		got, err := decodeSnajpagentNewAuthority([]byte(wire.data))
		if err != nil || got.Schema != wire.schema || got.GatewayTextV1 != (wire.schema == 2) || got.GatewayTurns != wire.mode ||
			got.StateRoot != "/state/native" || got.HostHelper != fixtureSnajpagentHostHelper || got.NixStore != fixtureSnajpagentNixStore {
			t.Fatalf("schema %d decoded as %+v, %v", wire.schema, got, err)
		}
	}
	for _, test := range []struct{ name, wire string }{
		{"schema 1 with true", strings.Replace(closed, `"schema":2`, `"schema":1`, 1)},
		{"schema 1 with false", strings.Replace(legacy, `"schema":1`, `"schema":1,"gateway_text_v1":false`, 1)},
		{"schema 2 missing bit", strings.Replace(legacy, `"schema":1`, `"schema":2`, 1)},
		{"false", strings.Replace(closed, field, `"gateway_text_v1":false`, 1)},
		{"null", strings.Replace(closed, field, `"gateway_text_v1":null`, 1)},
		{"string", strings.Replace(closed, field, `"gateway_text_v1":"true"`, 1)},
		{"number", strings.Replace(closed, field, `"gateway_text_v1":1`, 1)},
		{"duplicate bit", strings.Replace(closed, field, field+","+field, 1)},
		{"duplicate escaped bit", strings.Replace(closed, field, field+`,"gateway_text_\u00761":true`, 1)},
		{"duplicate schema", strings.Replace(closed, `"schema":2`, `"schema":1,"schema":2`, 1)},
		{"unknown key", strings.Replace(closed, field, field+`,"extra":true`, 1)},
		{"alternate spelling", strings.Replace(closed, field, `"GATEWAY_TEXT_V1":true`, 1)},
		{"missing original key", strings.Replace(closed, `"owner_home":"/home/fixture",`, "", 1)},
		{"unsupported schema", strings.Replace(closed, `"schema":2`, `"schema":4`, 1)},
		{"schema 1 with paired mode", strings.Replace(paired, `"schema":3`, `"schema":1`, 1)},
		{"schema 2 with paired mode", strings.Replace(closed, field, field+","+mode, 1)},
		{"schema 3 with true legacy bit", strings.Replace(paired, mode, mode+","+field, 1)},
		{"schema 3 with false legacy bit", strings.Replace(paired, mode, mode+`,"gateway_text_v1":false`, 1)},
		{"schema 3 missing mode", strings.Replace(paired, mode+",", "", 1)},
		{"schema 3 missing original key", strings.Replace(paired, `"owner_home":"/home/fixture",`, "", 1)},
		{"schema 3 duplicate mode", strings.Replace(paired, mode, mode+`,"gateway_turns":"write"`, 1)},
		{"schema 3 duplicate escaped mode", strings.Replace(paired, mode, mode+`,"gateway_\u0074urns":"read"`, 1)},
		{"schema 3 alternate spelling", strings.Replace(paired, mode, `"GATEWAY_TURNS":"read"`, 1)},
		{"schema 3 unknown key", strings.Replace(paired, mode, mode+`,"extra":false`, 1)},
		{"schema 3 null mode", strings.Replace(paired, mode, `"gateway_turns":null`, 1)},
		{"schema 3 boolean mode", strings.Replace(paired, mode, `"gateway_turns":true`, 1)},
		{"schema 3 empty mode", strings.Replace(paired, mode, `"gateway_turns":""`, 1)},
		{"schema 3 invalid mode", strings.Replace(paired, mode, `"gateway_turns":"Read"`, 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := decodeSnajpagentNewAuthority([]byte(test.wire)); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("invalid declaration returned %v", err)
			}
		})
	}
}

func TestInstalledSnajpagentGatewayTurnsHold(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installed portal runs as workspace owner")
	}
	for _, mode := range []string{"read", "write"} {
		t.Run(mode, func(t *testing.T) {
			f := newSnajpagentAttachFixture(t, "ready schema 2")
			options := f.options.install
			path := filepath.Join(t.TempDir(), "authority.json")
			legacy := snajpagentNewAuthority{
				Schema: 2, WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace,
				GatewayProvider: "test-gateway", OwnerUID: os.Geteuid(), OwnerHome: filepath.Dir(options.workspace),
				StateRoot:  filepath.Join(filepath.Dir(options.workspace), "host-state"),
				HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore, GatewayTextV1: true,
			}
			replace := func(authority snajpagentNewAuthority) {
				t.Helper()
				data, err := json.Marshal(authority)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+".next", data, 0444); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(path+".next", path); err != nil {
					t.Fatal(err)
				}
			}
			load := func() (snajpagentNewAuthority, error) {
				data, err := readSnajpagentAuthorityFile(path, uint32(os.Geteuid()))
				if err != nil {
					return snajpagentNewAuthority{}, err
				}
				return decodeSnajpagentNewAuthority(data)
			}
			ctx := t.Context()
			check := workspaceRegistrationCheck(f.options.registry)
			packageChecks := 0
			verify := func(serveOptions, snajpagentNewAuthority) error { packageChecks++; return nil }
			inventory := portalweb.SnajpagentInventoryScope{Workspace: options.workspace, WorkspaceName: options.workspaceName}

			replace(legacy)
			old, enabled, err := composeSnajpagentNew(ctx, options, check, load, verify)
			if err != nil || old == nil || !enabled || packageChecks != 1 {
				t.Fatalf("legacy admission: %+v, %t, %v", old, enabled, err)
			}
			if pinned, err := loadRetainedInventoryHost(inventory, load); err != nil || pinned == nil || *pinned != legacy {
				t.Fatalf("legacy inventory authority: %+v, %v", pinned, err)
			}

			paired := legacy
			paired.Schema, paired.GatewayTextV1, paired.GatewayTurns = 3, false, mode
			replace(paired)
			if reopened, err := load(); err != nil || reopened != paired {
				t.Fatalf("paired declaration reopened as %+v, %v", reopened, err)
			}
			if err := old.CheckAuthority(ctx); !errors.Is(err, errSnajpagentNewAuthority) || packageChecks != 1 {
				t.Fatalf("legacy service kept authority after replacement: %v, package checks %d", err, packageChecks)
			}
			if services, enabled, err := composeSnajpagentNew(ctx, options, check, load, verify); services != nil || enabled ||
				!errors.Is(err, errSnajpagentNewAuthority) || packageChecks != 1 {
				t.Fatalf("paired service gained admission: %+v, %t, %v, package checks %d", services, enabled, err, packageChecks)
			}
			if pinned, err := loadRetainedInventoryHost(inventory, load); pinned != nil || !errors.Is(err, errSnajpagentInventory) {
				t.Fatalf("paired inventory gained admission: %+v, %v", pinned, err)
			}
			inventory.WorkspaceName = "other"
			if pinned, err := loadRetainedInventoryHost(inventory, load); pinned != nil || err != nil {
				t.Fatalf("foreign inventory declaration changed absence: %+v, %v", pinned, err)
			}

			f.deps.loadCold = func(ctx context.Context, options serveOptions, ordinary, paired workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
				return prepareSnajpagentCold(ctx, options, ordinary, paired, snajpagentColdDependencies{
					load: load, verifyPackage: verify,
					verifyPair:  func(serveOptions, snajpagentNewAuthority) (string, error) { return "native", nil },
					checkAbsent: portalweb.CheckSnajpagentManagedDeliveryAbsent,
				})
			}
			f.deps.verifyMarker = func(string) error {
				t.Error("paired attach entered terminal marker verification")
				return nil
			}
			if err := runSnajpagentAttach(ctx, f.options, f.executable, f.transition, f.streams, f.deps, nil); !errors.Is(err, leadattach.ErrHeld) ||
				f.calls != 0 || packageChecks != 1 {
				t.Fatalf("paired attach gained admission: %v, calls %d, package checks %d", err, f.calls, packageChecks)
			}
		})
	}
}

func TestSnajpagentColdDecisionFreezesSelectionAndOrdinaryAbsence(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installed portal runs as workspace owner")
	}
	root := t.TempDir()
	state := filepath.Join(root, "state")
	workspace := filepath.Join(root, "workspace")
	authorityDir := filepath.Join(root, "runtime", "authority")
	for _, path := range []string{state, workspace, authorityDir} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	transitionPath := filepath.Join(state, "transition.lock")
	transition, err := os.OpenFile(transitionPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	options := serveOptions{workspace: workspace, workspaceName: "fixture", userStateRoot: state,
		authorityDir: authorityDir, transitionLock: transitionPath, packageRoot: filepath.Join(root, "app")}
	authority := snajpagentNewAuthority{Schema: 1, WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace,
		GatewayProvider: "fixture", OwnerUID: os.Geteuid(), OwnerHome: root, StateRoot: filepath.Join(root, "native"),
		HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore}
	ordinary := func(ctx context.Context, name, workspace string) error {
		if name != options.workspaceName || workspace != options.workspace {
			return errors.New("wrong registration")
		}
		return ctx.Err()
	}

	t.Run("absence stays absent", func(t *testing.T) {
		current := snajpagentNewAuthority{}
		currentErr := error(os.ErrNotExist)
		absentCalls := 0
		dependencies := snajpagentColdDependencies{
			load:          func() (snajpagentNewAuthority, error) { return current, currentErr },
			verifyPackage: func(serveOptions, snajpagentNewAuthority) error { return nil },
			verifyPair:    func(serveOptions, snajpagentNewAuthority) (string, error) { return "native", nil },
			checkAbsent: func(ctx context.Context, _ portalweb.SnajpagentInventoryScope, admit func(context.Context) error) error {
				absentCalls++
				if err := admit(ctx); err != nil {
					return err
				}
				return admit(ctx)
			},
		}
		services, cold, err := prepareSnajpagentCold(t.Context(), options, ordinary, ordinary, dependencies)
		if err != nil || services != nil || cold(t.Context(), transition) != nil || absentCalls != 1 {
			t.Fatalf("clean absence = %+v, %v, checks %d", services, err, absentCalls)
		}
		currentErr = nil
		current = authority
		if err := cold(t.Context(), transition); !errors.Is(err, errSnajpagentNewAuthority) || absentCalls != 1 {
			t.Fatalf("late declaration replaced absence: %v, checks %d", err, absentCalls)
		}
	})

	t.Run("uncertain read cannot recover", func(t *testing.T) {
		reads := 0
		dependencies := snajpagentColdDependencies{
			load: func() (snajpagentNewAuthority, error) {
				reads++
				if reads == 1 {
					return snajpagentNewAuthority{}, errors.New("interrupted declaration")
				}
				return snajpagentNewAuthority{}, os.ErrNotExist
			},
			verifyPackage: func(serveOptions, snajpagentNewAuthority) error { return nil },
			verifyPair:    func(serveOptions, snajpagentNewAuthority) (string, error) { return "native", nil },
			checkAbsent: func(context.Context, portalweb.SnajpagentInventoryScope, func(context.Context) error) error {
				t.Fatal("uncertain selection reached absence scan")
				return nil
			},
		}
		_, cold, err := prepareSnajpagentCold(t.Context(), options, ordinary, ordinary, dependencies)
		if err == nil || !errors.Is(cold(t.Context(), transition), errSnajpagentNewAuthority) || reads != 1 {
			t.Fatalf("uncertain declaration recovered: %v, reads %d", err, reads)
		}
	})

	t.Run("legacy service and selection stay exact", func(t *testing.T) {
		current := authority
		packageChecks, absenceChecks := 0, 0
		dependencies := snajpagentColdDependencies{
			load:          func() (snajpagentNewAuthority, error) { return current, nil },
			verifyPackage: func(serveOptions, snajpagentNewAuthority) error { packageChecks++; return nil },
			verifyPair:    func(serveOptions, snajpagentNewAuthority) (string, error) { return "native", nil },
			checkAbsent: func(ctx context.Context, _ portalweb.SnajpagentInventoryScope, admit func(context.Context) error) error {
				absenceChecks++
				return admit(ctx)
			},
		}
		services, cold, err := prepareSnajpagentCold(t.Context(), options, ordinary, ordinary, dependencies)
		if err != nil || services == nil || cold(t.Context(), transition) != nil || packageChecks != 2 || absenceChecks != 1 {
			t.Fatalf("legacy cold admission = %+v, %v, package %d absence %d", services, err, packageChecks, absenceChecks)
		}
		current.GatewayProvider = "changed"
		if err := cold(t.Context(), transition); !errors.Is(err, errSnajpagentNewAuthority) || absenceChecks != 1 {
			t.Fatalf("changed legacy selection admitted: %v", err)
		}
	})

	t.Run("optional legacy composition failure stays passive", func(t *testing.T) {
		absenceChecks := 0
		dependencies := snajpagentColdDependencies{
			load:          func() (snajpagentNewAuthority, error) { return authority, nil },
			verifyPackage: func(serveOptions, snajpagentNewAuthority) error { return errors.New("optional package unavailable") },
			verifyPair:    func(serveOptions, snajpagentNewAuthority) (string, error) { return "native", nil },
			checkAbsent: func(ctx context.Context, _ portalweb.SnajpagentInventoryScope, admit func(context.Context) error) error {
				absenceChecks++
				return admit(ctx)
			},
		}
		services, cold, err := prepareSnajpagentCold(t.Context(), options, ordinary, ordinary, dependencies)
		if services != nil || err == nil || cold(t.Context(), transition) != nil || absenceChecks != 1 {
			t.Fatalf("optional legacy failure gained service or blocked ordinary start: %+v, %v, checks %d", services, err, absenceChecks)
		}
	})

	t.Run("legacy cold admission uses ordinary registration", func(t *testing.T) {
		ordinaryChecks, webChecks, absenceChecks := 0, 0, 0
		decision := snajpagentColdDecision{
			state: snajpagentColdLegacy, authority: authority,
			services: snajpagentColdServices{Present: true, HistoryPair: true}, compositionFailed: true,
			options: options,
			ordinary: func(ctx context.Context, name, workspace string) error {
				ordinaryChecks++
				if name != options.workspaceName || workspace != options.workspace {
					return errors.New("wrong ordinary registration")
				}
				return ctx.Err()
			},
			paired: func(context.Context, string, string) error {
				webChecks++
				return errors.New("changed web aliases")
			},
			dependencies: snajpagentColdDependencies{
				load: func() (snajpagentNewAuthority, error) { return authority, nil },
				checkAbsent: func(ctx context.Context, _ portalweb.SnajpagentInventoryScope, admit func(context.Context) error) error {
					absenceChecks++
					return admit(ctx)
				},
			},
		}
		if err := decision.check(t.Context(), transition); err != nil || ordinaryChecks != 2 || webChecks != 0 || absenceChecks != 1 {
			t.Fatalf("legacy cold registration = %v, ordinary %d web %d absence %d", err, ordinaryChecks, webChecks, absenceChecks)
		}
		for _, path := range []string{inputdelivery.ManagedProvisionPath(state, workspace), inputdelivery.ManagedPath(state, workspace)} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("legacy cold admission created %s: %v", path, err)
			}
		}
	})

	t.Run("unrelated declaration remains passive", func(t *testing.T) {
		unrelated := authority
		unrelated.WorkspaceName = "other"
		packageChecks, absenceChecks := 0, 0
		dependencies := snajpagentColdDependencies{
			load:          func() (snajpagentNewAuthority, error) { return unrelated, nil },
			verifyPackage: func(serveOptions, snajpagentNewAuthority) error { packageChecks++; return nil },
			verifyPair:    func(serveOptions, snajpagentNewAuthority) (string, error) { return "native", nil },
			checkAbsent: func(ctx context.Context, _ portalweb.SnajpagentInventoryScope, admit func(context.Context) error) error {
				absenceChecks++
				return admit(ctx)
			},
		}
		services, cold, err := prepareSnajpagentCold(t.Context(), options, ordinary, ordinary, dependencies)
		if err != nil || services != nil || cold(t.Context(), transition) != nil || packageChecks != 0 || absenceChecks != 1 {
			t.Fatalf("unrelated declaration changed ordinary start: %+v, %v, package %d absence %d", services, err, packageChecks, absenceChecks)
		}
	})

	t.Run("failed paired composition cannot recover", func(t *testing.T) {
		paired := authority
		paired.Schema, paired.GatewayTurns = 3, "read"
		pairChecks := 0
		dependencies := snajpagentColdDependencies{
			load:          func() (snajpagentNewAuthority, error) { return paired, nil },
			verifyPackage: func(serveOptions, snajpagentNewAuthority) error { return nil },
			verifyPair: func(serveOptions, snajpagentNewAuthority) (string, error) {
				pairChecks++
				if pairChecks == 1 {
					return "", errors.New("preliminary pair unavailable")
				}
				return "native", nil
			},
			checkAbsent: func(context.Context, portalweb.SnajpagentInventoryScope, func(context.Context) error) error {
				t.Fatal("failed pair used ordinary absence")
				return nil
			},
		}
		services, cold, err := prepareSnajpagentCold(t.Context(), options, ordinary, ordinary, dependencies)
		if services != nil || err == nil || !errors.Is(cold(t.Context(), transition), errSnajpagentNewAuthority) || pairChecks != 1 {
			t.Fatalf("failed preliminary pair recovered: %+v, %v, checks %d", services, err, pairChecks)
		}
	})
}

func TestSnajpagentServedTeamCatalogQualification(t *testing.T) {
	ctx := t.Context()
	authorityLost := errors.New("served authority changed")
	projectionLost := errors.New("served package projection changed")
	catalogDenied := errors.New("catalog qualification failed")
	var authorities, projections, loads atomic.Int32
	var noAuthority, noProjection, invalidCatalog atomic.Bool
	compose := func() func(context.Context) error {
		return newSnajpagentArchiveTeamCheck(func(ctx context.Context) error {
			authorities.Add(1)
			if noAuthority.Load() {
				return authorityLost
			}
			return ctx.Err()
		}, func(ctx context.Context) error {
			projections.Add(1)
			if noProjection.Load() {
				return projectionLost
			}
			return ctx.Err()
		}, func() error {
			loads.Add(1)
			if invalidCatalog.Load() {
				return catalogDenied
			}
			return nil
		})
	}
	check := compose()
	const parallel = 12
	start := make(chan struct{})
	var reads sync.WaitGroup
	for range parallel {
		reads.Add(1)
		go func() {
			defer reads.Done()
			<-start
			if err := check(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	reads.Wait()
	for range 3 {
		if err := check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if loads.Load() != 1 || authorities.Load() != parallel+3 || projections.Load() != parallel+3 {
		t.Fatalf("warm catalog/authority/projection = %d/%d/%d", loads.Load(), authorities.Load(), projections.Load())
	}
	noAuthority.Store(true)
	if err := check(ctx); !errors.Is(err, authorityLost) {
		t.Fatalf("warm check ignored authority withdrawal: %v", err)
	}
	noAuthority.Store(false)
	noProjection.Store(true)
	if err := check(ctx); !errors.Is(err, projectionLost) {
		t.Fatalf("warm check ignored package projection change: %v", err)
	}
	noProjection.Store(false)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := check(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("warm check ignored cancellation: %v", err)
	}
	if loads.Load() != 1 || authorities.Load() != parallel+6 || projections.Load() != parallel+6 {
		t.Fatalf("guarded catalog/authority/projection = %d/%d/%d", loads.Load(), authorities.Load(), projections.Load())
	}
	invalidCatalog.Store(true)
	bad := compose()
	if err := bad(ctx); !errors.Is(err, catalogDenied) {
		t.Fatalf("fresh composition ignored catalog refusal: %v", err)
	}
	invalidCatalog.Store(false)
	if err := bad(ctx); !errors.Is(err, catalogDenied) {
		t.Fatalf("failed composition reopened qualification: %v", err)
	}
	if err := compose()(ctx); err != nil || loads.Load() != 3 {
		t.Fatalf("new composition catalog loads = %d, err = %v", loads.Load(), err)
	}
}

func TestSnajpagentColdPairedServiceComposer(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installed portal runs as workspace owner")
	}
	for _, mode := range []string{"read", "write"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, "state")
			workspace := filepath.Join(root, "workspace")
			options := serveOptions{
				workspace: workspace, workspaceName: "fixture", userStateRoot: state,
				authorityDir:   filepath.Join(root, "runtime", "authority"),
				transitionLock: filepath.Join(state, "transition.lock"), packageRoot: filepath.Join(root, "app"),
			}
			authority := snajpagentNewAuthority{Schema: 3, GatewayTurns: mode,
				WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace, GatewayProvider: "fixture",
				OwnerUID: os.Geteuid(), OwnerHome: filepath.Join(root, "home"), StateRoot: filepath.Join(root, "native-state"),
				HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore}
			current := authority
			native := filepath.Join(root, "native", "bin", "snajpagent")
			currentNative := native
			var audienceErr, loadErr, pairErr error
			var cancelAudience, cancelLoad context.CancelFunc
			audienceChecks, pairChecks, opens := 0, 0, 0
			audience := func(ctx context.Context, name, gotWorkspace string) error {
				audienceChecks++
				if cancelAudience != nil {
					cancelAudience()
					return ctx.Err()
				}
				if name != options.workspaceName || gotWorkspace != options.workspace || audienceErr != nil {
					if audienceErr != nil {
						return audienceErr
					}
					return errors.New("wrong registered Web audience")
				}
				return ctx.Err()
			}
			options.snajpagentReadAudience = audience
			dependencies := snajpagentColdDependencies{
				load: func() (snajpagentNewAuthority, error) {
					if cancelLoad != nil {
						cancelLoad()
						return current, loadErr
					}
					return current, nil
				},
				verifyPackage: func(serveOptions, snajpagentNewAuthority) error { return nil },
				verifyPair: func(gotOptions serveOptions, gotAuthority snajpagentNewAuthority) (string, error) {
					pairChecks++
					if gotOptions.packageRoot != options.packageRoot || gotAuthority != current || pairErr != nil {
						if pairErr != nil {
							return "", pairErr
						}
						return "", errors.New("changed package inputs")
					}
					return currentNative, nil
				},
				checkAbsent: func(context.Context, portalweb.SnajpagentInventoryScope, func(context.Context) error) error {
					t.Fatal("paired service used ordinary absence")
					return nil
				},
				openProvisioned: func(context.Context, string, inputdelivery.ManagedProvisionScope, inputdelivery.Gate) (*inputdelivery.ManagedStore, error) {
					opens++
					return nil, errors.New("unexpected store open")
				},
			}
			decision := newSnajpagentColdDecision(options, audience, audience, dependencies)
			services, cold, err := decision.prepare(t.Context())
			if err != nil || services == nil || services.HostStateRoot != authority.StateRoot ||
				services.HostHelper != authority.HostHelper || services.NixStore != authority.NixStore ||
				services.AuthDirectory != snajpagentNewAuthDirectory(authority) ||
				services.GatewayProvider != authority.GatewayProvider || services.GatewayTextV1 ||
				services.GatewayTurns != portalweb.GatewayTurnsMode(mode) || services.CheckAuthority == nil ||
				services.CheckHistoryPair == nil || services.CheckStopRecovery == nil ||
				(services.CheckStop != nil) != (mode == "write") ||
				services.CheckSubscriptionEnrollment != nil || cold == nil || opens != 0 {
				t.Fatalf("paired service = %+v, cold=%t, err=%v, opens=%d", services, cold != nil, err, opens)
			}
			if audienceChecks != 2 || pairChecks != 2 {
				t.Fatalf("preliminary and compose checks = audience %d pair %d", audienceChecks, pairChecks)
			}

			if err := services.CheckAuthority(t.Context()); err != nil {
				t.Fatalf("authority recheck: %v", err)
			}
			if err := services.CheckHistoryPair(t.Context()); err != nil {
				t.Fatalf("history-pair recheck: %v", err)
			}
			if audienceChecks != 4 || pairChecks != 4 || opens != 0 {
				t.Fatalf("shared rechecks = audience %d pair %d opens %d", audienceChecks, pairChecks, opens)
			}

			t.Run("plan approvals require separate write opt-ins", func(t *testing.T) {
				if services.CheckPlanSame != nil || services.CheckPlanTransfer != nil {
					t.Fatal("paired authority granted plan approval without an opt-in")
				}
				for _, same := range []bool{true, false} {
					d := *decision
					d.authority.PlanSame, d.authority.PlanTransfer = same, !same
					current = d.authority
					data, err := json.Marshal(current)
					if err != nil {
						t.Fatal(err)
					}
					decoded, decodeErr := decodeSnajpagentNewAuthority(data)
					if mode == "read" {
						if !errors.Is(decodeErr, errSnajpagentNewAuthority) {
							t.Fatalf("read declaration admitted a plan action: %v", decodeErr)
						}
						continue
					}
					if decodeErr != nil || decoded != current {
						t.Fatalf("plan declaration mismatch: %+v, %v", decoded, decodeErr)
					}
					d.packagePair.managedSessionV1 = true
					d.dependencies.readManagedSession = func(string) (bool, error) { return true, nil }
					qualified, err := d.composePaired(t.Context())
					if err != nil || (qualified.CheckPlanSame != nil) != same || (qualified.CheckPlanTransfer != nil) == same {
						t.Fatalf("plan approval composition: %+v, %v", qualified, err)
					}
					check := qualified.CheckPlanSame
					if !same {
						check = qualified.CheckPlanTransfer
					}
					if err := check(t.Context()); err != nil {
						t.Fatal(err)
					}
					current = authority
					if err := check(t.Context()); !errors.Is(err, errSnajpagentNewAuthority) {
						t.Fatalf("plan grant survived declaration replacement: %v", err)
					}
				}
				current = authority
			})

			t.Run("independent extended permissions require the common package", func(t *testing.T) {
				if services.CheckAttachmentUpload != nil || services.CheckAttachmentRecovery != nil || services.CheckAttachmentDownload != nil {
					t.Fatal("ordinary paired authority granted attachments")
				}
				d := *decision
				d.authority.AttachmentUpload = mode == "write"
				d.authority.AttachmentRecovery = true
				d.authority.AttachmentDownload = true
				d.authority.GoalField = true
				d.authority.GoalWrite = mode == "write"
				d.authority.GoalPolicy = mode == "write"
				current = d.authority
				defer func() { current = authority }()
				unproved, err := d.composePaired(t.Context())
				if err != nil || unproved.CheckAttachmentUpload != nil || unproved.CheckAttachmentRecovery != nil ||
					unproved.CheckAttachmentDownload != nil || unproved.CheckGoalField != nil || unproved.CheckGoalWrite != nil ||
					unproved.CheckGoalPolicy != nil || unproved.ManagedSessionV1 {
					t.Fatalf("clean pair granted attachments: %v", err)
				}
				lost := false
				d.packagePair.managedSessionV1 = true
				d.dependencies.readManagedSession = func(app string) (bool, error) {
					if app != options.packageRoot {
						return false, errSnajpagentNewAuthority
					}
					return !lost, nil
				}
				qualified, err := d.composePaired(t.Context())
				if err != nil || (qualified.CheckAttachmentUpload != nil) != (mode == "write") ||
					qualified.CheckAttachmentRecovery == nil || qualified.CheckAttachmentDownload == nil ||
					qualified.CheckGoalField == nil || (qualified.CheckGoalWrite != nil) != (mode == "write") ||
					(qualified.CheckGoalPolicy != nil) != (mode == "write") || !qualified.ManagedSessionV1 {
					t.Fatalf("qualified attachment authority: %v", err)
				}
				if err := qualified.CheckAttachmentDownload(t.Context()); err != nil {
					t.Fatal(err)
				}
				lost = true
				if err := qualified.CheckAttachmentRecovery(t.Context()); !errors.Is(err, errSnajpagentNewAuthority) {
					t.Fatalf("pair withdrawal: %v", err)
				}
			})

			original := current
			if mode == "read" {
				current.GatewayTurns = "write"
			} else {
				current.GatewayTurns = "read"
			}
			if err := services.CheckAuthority(t.Context()); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("mode drift = %v", err)
			}
			current = original
			currentNative = filepath.Join(root, "changed", "bin", "snajpagent")
			if err := services.CheckHistoryPair(t.Context()); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("native drift = %v", err)
			}
			currentNative = native
			pairErr = errors.New("gateway-turns marker changed")
			if err := services.CheckAuthority(t.Context()); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("marker drift = %v", err)
			}
			pairErr = nil
			audienceErr = errors.New("registered Web audience changed")
			if err := services.CheckHistoryPair(t.Context()); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("audience drift = %v", err)
			}
			audienceErr = nil
			t.Run("audience cancellation", func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				cancelAudience = cancel
				pairBefore := pairChecks
				err := services.CheckHistoryPair(ctx)
				cancelAudience = nil
				if !errors.Is(err, context.Canceled) || pairChecks != pairBefore {
					t.Fatalf("canceled audience = %v, pair checks %d -> %d", err, pairBefore, pairChecks)
				}
			})
			t.Run("declaration cancellation", func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				cancelLoad = cancel
				loadErr = errors.New("fixture declaration read interrupted")
				audienceBefore, pairBefore := audienceChecks, pairChecks
				err := services.CheckAuthority(ctx)
				cancelLoad, loadErr = nil, nil
				if !errors.Is(err, context.Canceled) || audienceChecks != audienceBefore || pairChecks != pairBefore {
					t.Fatalf("canceled declaration = %v, audience checks %d -> %d, pair checks %d -> %d",
						err, audienceBefore, audienceChecks, pairBefore, pairChecks)
				}
			})
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := services.CheckAuthority(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled recheck = %v", err)
			}

			// The returned service owns an immutable copy of the exact selected
			// inputs, not the preparation object or a startup lock descriptor.
			decision.options.packageRoot = filepath.Join(root, "replacement-app")
			decision.authority.GatewayTurns = "other"
			if err := services.CheckHistoryPair(t.Context()); err != nil {
				t.Fatalf("prepared decision mutation changed frozen service: %v", err)
			}

			cliOptions := options
			cliOptions.snajpagentReadAudience = nil
			storedChecks, cliChecks := 0, 0
			stored := func(ctx context.Context, name, gotWorkspace string) error {
				storedChecks++
				if name != options.workspaceName || gotWorkspace != options.workspace {
					return errors.New("wrong stored registration")
				}
				return ctx.Err()
			}
			var cliErr error
			var cancelCLI context.CancelFunc
			cliRegistration := func(ctx context.Context, name, gotWorkspace string) error {
				cliChecks++
				if cancelCLI != nil {
					cancelCLI()
					return ctx.Err()
				}
				if name != options.workspaceName || gotWorkspace != options.workspace || cliErr != nil {
					if cliErr != nil {
						return cliErr
					}
					return errors.New("wrong explicit CLI registration")
				}
				return ctx.Err()
			}
			webless := newSnajpagentColdDecision(cliOptions, audience, stored, dependencies)
			if got, _, err := webless.prepare(t.Context()); got != nil || !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("CLI preliminary decision = %+v, %v", got, err)
			}
			if got, err := webless.composePaired(t.Context()); got != nil || !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("CLI gained paired Web service = %+v, %v", got, err)
			}
			cliDecision := newSnajpagentColdDecision(cliOptions, audience, stored, dependencies)
			if got, err := cliDecision.composePairedCLI(t.Context(), nil); got != nil || !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("CLI gained candidate without registration = %+v, %v", got, err)
			}
			canceled, cancelMissing := context.WithCancel(t.Context())
			cancelMissing()
			if got, err := cliDecision.composePaired(canceled); got != nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled Web candidate without audience = %+v, %v", got, err)
			}
			if got, err := cliDecision.composePairedCLI(canceled, nil); got != nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled CLI candidate without registration = %+v, %v", got, err)
			}
			cli, _, err := cliDecision.prepareWith(t.Context(), func(ctx context.Context) (*portalweb.SnajpagentNewServices, error) {
				return cliDecision.composePairedCLI(ctx, cliRegistration)
			})
			if err != nil || cli == nil || cli.HostStateRoot != authority.StateRoot ||
				cli.HostHelper != authority.HostHelper || cli.NixStore != "" || cli.AuthDirectory != "" ||
				cli.GatewayProvider != "" || cli.GatewayTextV1 ||
				cli.GatewayTurns != portalweb.GatewayTurnsMode(mode) || cli.CheckAuthority == nil ||
				cli.CheckHistoryPair != nil || cli.CheckStop != nil || cli.CheckStopRecovery != nil ||
				cli.CheckSubscriptionEnrollment != nil {
				t.Fatalf("paired CLI = %+v, err=%v", cli, err)
			}
			if err := cli.CheckAuthority(t.Context()); err != nil {
				t.Fatalf("CLI authority recheck: %v", err)
			}
			current.GatewayTurns = map[string]string{"read": "write", "write": "read"}[mode]
			if err := cli.CheckAuthority(t.Context()); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("CLI mode drift = %v", err)
			}
			current = original
			cliErr = errors.New("registered CLI scope changed")
			if err := cli.CheckAuthority(t.Context()); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("CLI registration loss = %v", err)
			}
			cliErr = nil
			ctx, cancel = context.WithCancel(t.Context())
			cancelCLI = cancel
			if err := cli.CheckAuthority(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("CLI registration cancellation = %v", err)
			}
			cancelCLI = nil
			if storedChecks != 2 || cliChecks != 4 || opens != 0 {
				t.Fatalf("paired CLI readers: stored=%d explicit=%d opens=%d", storedChecks, cliChecks, opens)
			}
		})
	}
}

func TestSnajpagentColdDecisionChecksProvisionedPairBeforeStartup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installed portal runs as workspace owner")
	}
	for _, mode := range []string{"read", "write"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, "state")
			workspace := filepath.Join(root, "workspace")
			authorityDir := filepath.Join(root, "runtime", "authority")
			for _, path := range []string{state, workspace, authorityDir} {
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			transitionPath := filepath.Join(state, "transition.lock")
			transition, err := os.OpenFile(transitionPath, os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer transition.Close()
			if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH); err != nil {
				t.Fatal(err)
			}
			options := serveOptions{workspace: workspace, workspaceName: "fixture", userStateRoot: state,
				authorityDir: authorityDir, transitionLock: transitionPath, packageRoot: filepath.Join(root, "app")}
			authority := snajpagentNewAuthority{Schema: 3, GatewayTurns: mode,
				WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace, GatewayProvider: "fixture",
				OwnerUID: os.Geteuid(), OwnerHome: root, StateRoot: filepath.Join(root, "native"),
				HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore}
			if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(state, workspace)), 0700); err != nil {
				t.Fatal(err)
			}
			gate := func(_ context.Context, run func() error) error { return run() }
			scope := inputdelivery.ManagedProvisionScope{WorkspaceName: options.workspaceName, Workspace: workspace, StoreVersion: 2}
			store, err := inputdelivery.ProvisionManaged(t.Context(), state, scope, gate,
				func(context.Context, inputdelivery.ManagedProvisionScope) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			database := inputdelivery.ManagedPath(state, workspace)
			if got := managedOpenFileCount(t, database); got != 0 {
				t.Fatalf("provisioning fixture retained %d database descriptors", got)
			}
			t.Run("complete proof closes before success", func(t *testing.T) {
				pairChecks, registrationChecks := 0, 0
				var opened *inputdelivery.ManagedStore
				registration := func(ctx context.Context, name, root string) error {
					registrationChecks++
					if name != options.workspaceName || root != workspace {
						return errors.New("wrong scope")
					}
					return ctx.Err()
				}
				dependencies := pairedColdDependencies(t, authority, root, &pairChecks, &opened)
				selected := options
				selected.snajpagentReadAudience = registration
				services, cold, err := prepareSnajpagentCold(t.Context(), selected, registration, registration, dependencies)
				if services == nil || err != nil {
					t.Fatalf("paired selection did not compose service: %+v, %v", services, err)
				}
				if err := cold(t.Context(), transition); err != nil || pairChecks != 5 || registrationChecks != 5 {
					t.Fatalf("paired cold proof = %v, pair checks %d, registration checks %d", err, pairChecks, registrationChecks)
				}
				if got := managedOpenFileCount(t, database); got != 0 {
					t.Fatalf("complete proof retained %d database descriptors", got)
				}
				assertManagedStoreClosed(t, opened)
			})
			t.Run("late audience withdrawal closes", func(t *testing.T) {
				pairChecks, registrationChecks := 0, 0
				var opened *inputdelivery.ManagedStore
				registration := func(ctx context.Context, name, root string) error {
					registrationChecks++
					if name != options.workspaceName || root != workspace {
						return errors.New("wrong scope")
					}
					if registrationChecks >= 4 {
						if opened == nil {
							t.Fatal("audience changed before the provisioned store was returned")
						}
						return errors.New("web audience withdrawn")
					}
					return ctx.Err()
				}
				selected := options
				selected.snajpagentReadAudience = registration
				services, cold, err := prepareSnajpagentCold(t.Context(), selected, registration, registration,
					pairedColdDependencies(t, authority, root, &pairChecks, &opened))
				if services == nil || err != nil {
					t.Fatalf("withdrawal selection did not compose service: %+v, %v", services, err)
				}
				if err := cold(t.Context(), transition); !errors.Is(err, errSnajpagentNewAuthority) || registrationChecks != 5 {
					t.Fatalf("late audience withdrawal = %v, registration checks %d", err, registrationChecks)
				}
				if got := managedOpenFileCount(t, database); got != 0 {
					t.Fatalf("audience withdrawal retained %d database descriptors", got)
				}
				assertManagedStoreClosed(t, opened)
			})
			t.Run("late cancellation closes and preserves cause", func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				pairChecks := 0
				var opened *inputdelivery.ManagedStore
				registration := func(ctx context.Context, name, root string) error {
					if name != options.workspaceName || root != workspace {
						return errors.New("wrong scope")
					}
					return ctx.Err()
				}
				dependencies := pairedColdDependencies(t, authority, root, &pairChecks, &opened)
				verify := dependencies.verifyPair
				dependencies.verifyPair = func(options serveOptions, authority snajpagentNewAuthority) (string, error) {
					native, err := verify(options, authority)
					if pairChecks == 4 {
						if opened == nil {
							t.Fatal("context canceled before the provisioned store was returned")
						}
						cancel()
					}
					return native, err
				}
				selected := options
				selected.snajpagentReadAudience = registration
				services, cold, err := prepareSnajpagentCold(ctx, selected, registration, registration, dependencies)
				if services == nil || err != nil {
					t.Fatalf("cancel selection did not compose service: %+v, %v", services, err)
				}
				if err := cold(ctx, transition); !errors.Is(err, context.Canceled) {
					t.Fatalf("late cancellation = %v", err)
				}
				if got := managedOpenFileCount(t, database); got != 0 {
					t.Fatalf("late cancellation retained %d database descriptors", got)
				}
				assertManagedStoreClosed(t, opened)
			})
			reopened, err := inputdelivery.OpenProvisionedManaged(t.Context(), state, scope, gate)
			if err != nil {
				t.Fatalf("cold proof damaged provisioned pair: %v", err)
			}
			if err := reopened.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func pairedColdDependencies(t *testing.T, authority snajpagentNewAuthority, root string, pairChecks *int,
	opened **inputdelivery.ManagedStore) snajpagentColdDependencies {
	t.Helper()
	return snajpagentColdDependencies{
		load:          func() (snajpagentNewAuthority, error) { return authority, nil },
		verifyPackage: func(serveOptions, snajpagentNewAuthority) error { return nil },
		verifyPair: func(serveOptions, snajpagentNewAuthority) (string, error) {
			(*pairChecks)++
			return filepath.Join(root, "native", "bin", "snajpagent"), nil
		},
		readManagedSession: func(string) (bool, error) { return true, nil },
		checkAbsent: func(context.Context, portalweb.SnajpagentInventoryScope, func(context.Context) error) error {
			t.Fatal("paired selection used ordinary absence")
			return nil
		},
		openProvisioned: func(ctx context.Context, root string, scope inputdelivery.ManagedProvisionScope, gate inputdelivery.Gate) (*inputdelivery.ManagedStore, error) {
			store, err := inputdelivery.OpenProvisionedManaged(ctx, root, scope, gate)
			*opened = store
			return store, err
		},
	}
}

func assertManagedStoreClosed(t *testing.T, store *inputdelivery.ManagedStore) {
	t.Helper()
	if store == nil {
		t.Fatal("provisioned store was not returned")
	}
	_, err := store.Claimed(t.Context(), inputdelivery.ManagedClaim{
		SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32), RequestID: strings.Repeat("c", 32),
	})
	if !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("provisioned store remained usable after cold proof: %v", err)
	}
}

func managedOpenFileCount(t *testing.T, database string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err != nil {
			continue
		}
		target = strings.TrimSuffix(target, " (deleted)")
		if target == database || target == database+"-wal" || target == database+"-shm" {
			count++
		}
	}
	return count
}

func TestInstalledSnajpagentInventoryDeclarationUncertainty(t *testing.T) {
	root := t.TempDir()
	scope := portalweb.SnajpagentInventoryScope{Workspace: filepath.Join(root, "work"), WorkspaceName: "fixture"}
	legacy := snajpagentNewAuthority{
		Schema: 2, WorkspaceName: scope.WorkspaceName, WorkspaceRoot: scope.Workspace,
		OwnerUID: 1000, OwnerHome: root, StateRoot: filepath.Join(root, "runtime"),
		GatewayProvider: "test-gateway", HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore,
	}
	invalidLegacy, err := json.Marshal(legacy) // Schema 2 requires the legacy bit.
	if err != nil {
		t.Fatal(err)
	}
	paired := legacy
	paired.Schema, paired.GatewayTurns = 3, "read"
	raw, err := json.Marshal(paired)
	if err != nil {
		t.Fatal(err)
	}
	invalidPaired := strings.Replace(string(raw), `"gateway_turns":"read"`, `"gateway_turns":"invalid"`, 1)
	for _, tc := range []struct {
		name string
		data []byte
		dir  bool
		want error
	}{
		{name: "absent"},
		{name: "invalid legacy", data: invalidLegacy, want: errSnajpagentInventory},
		{name: "invalid paired", data: []byte(invalidPaired), want: errSnajpagentInventory},
		{name: "unreadable as an authority file", dir: true, want: errSnajpagentInventory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "authority.json")
			switch {
			case tc.dir:
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case tc.data != nil:
				if err := os.WriteFile(path, tc.data, 0444); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			authority, err := loadRetainedInventoryHost(scope, func() (snajpagentNewAuthority, error) {
				calls++
				data, err := readSnajpagentAuthorityFile(path, uint32(os.Geteuid()))
				if err != nil {
					return snajpagentNewAuthority{}, err
				}
				return decodeSnajpagentNewAuthority(data)
			})
			if authority != nil || err != tc.want || calls != 1 {
				t.Fatalf("inventory authority %+v, error %v, loads %d", authority, err, calls)
			}
		})
	}
}

func TestInstalledSnajpagentRuntimeMarker(t *testing.T) {
	match := `{"schema":1,"host_launcher_contract":1,"launch_request_schema":1,"supervisor_protocol":1}`
	if err := decodeSnajpagentNewMarker([]byte(match)); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(match, `"schema":1`, `"schema":2`, 1),
		strings.Replace(match, `"host_launcher_contract":1`, `"host_launcher_contract":true`, 1),
		strings.Replace(match, `"supervisor_protocol":1`, `"supervisor_protocol":1,"extra":1`, 1),
	} {
		if err := decodeSnajpagentNewMarker([]byte(invalid)); err == nil {
			t.Fatal("accepted incompatible runtime marker")
		}
	}
}

func TestInstalledSnajpagentNewWrappedNixStore(t *testing.T) {
	wrapper := "/nix/store/" + strings.Repeat("a", 32) + "-nix"
	payload := "/nix/store/" + strings.Repeat("b", 32) + "-nix"
	foreign := "/nix/store/" + strings.Repeat("c", 32) + "-nix"
	program := filepath.Join(wrapper, "bin", "nix-store")
	sibling := filepath.Join(wrapper, "bin", "nix")
	target := filepath.Join(payload, "bin", "nix")
	for _, test := range []struct {
		name, alias, link, resolved string
		path                        string
		mode, uid                   uint32
	}{
		{name: "exact selected two-link output", alias: "nix", link: target, resolved: target},
		{name: "direct cross-output alias", alias: target, link: target, resolved: target},
		{name: "extra relative component", alias: "./nix", link: target, resolved: target},
		{name: "relative escape", alias: "nix", link: "../../" + filepath.Base(payload) + "/bin/nix", resolved: target},
		{name: "wrong program name", alias: "nix", link: filepath.Join(payload, "bin", "other"), resolved: filepath.Join(payload, "bin", "other")},
		{name: "target outside store", alias: "nix", link: "/tmp/foreign/bin/nix", resolved: "/tmp/foreign/bin/nix"},
		{name: "unselected resolved output", alias: "nix", link: target, resolved: filepath.Join(foreign, "bin", "nix")},
		{name: "noncanonical raw target", alias: "nix", link: payload + "/./bin/nix", resolved: target},
		{name: "missing sibling link", alias: "nix", resolved: target},
		{name: "symlink wrapper directory", alias: "nix", link: target, resolved: target, path: wrapper, mode: unix.S_IFLNK | 0o777},
		{name: "symlink payload bin", alias: "nix", link: target, resolved: target, path: filepath.Dir(target), mode: unix.S_IFLNK | 0o777},
		{name: "writable payload directory", alias: "nix", link: target, resolved: target, path: payload, mode: unix.S_IFDIR | 0o775},
		{name: "foreign directory owner", alias: "nix", link: target, resolved: target, path: wrapper, mode: unix.S_IFDIR | 0o555, uid: 1000},
		{name: "linked payload", alias: "nix", link: target, resolved: target, path: target, mode: unix.S_IFLNK | 0o777},
		{name: "nonexecutable payload", alias: "nix", link: target, resolved: target, path: target, mode: unix.S_IFREG | 0o444},
	} {
		t.Run(test.name, func(t *testing.T) {
			readlink := func(path string) (string, error) {
				switch path {
				case program:
					return test.alias, nil
				case sibling:
					if test.link != "" {
						return test.link, nil
					}
				}
				return "", os.ErrNotExist
			}
			lstat := func(path string, info *unix.Stat_t) error {
				switch path {
				case wrapper, filepath.Dir(program), payload, filepath.Dir(target):
					info.Mode = unix.S_IFDIR | 0o555
				case target:
					info.Mode = unix.S_IFREG | 0o555
				default:
					return os.ErrNotExist
				}
				if path == test.path {
					info.Mode, info.Uid = test.mode, test.uid
				}
				return nil
			}
			if got := matchesWrappedSnajpagentNixStore(program, test.resolved, readlink, lstat); got != (test.name == "exact selected two-link output") {
				t.Fatalf("wrapped nix-store admission = %t", got)
			}
		})
	}
}

func TestInstalledSnajpagentReadCommandComposition(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installed portal runs as workspace owner")
	}
	proof := os.Getenv("PORTAL_TEST_SNAJPAGENT_READ_PAIR")
	if proof == "" {
		t.Skip("requires the retained qualified package fixture")
	}
	var derivations struct {
		App, Native struct{ Output string }
	}
	data, err := os.ReadFile(filepath.Join(proof, "derivations.json"))
	if err != nil || json.Unmarshal(data, &derivations) != nil {
		t.Fatalf("read fixture package identity: %v", err)
	}
	app, err := filepath.EvalSymlinks(filepath.Join(proof, "candidate"))
	if err != nil || app != derivations.App.Output {
		t.Fatalf("fixture app identity changed: %v", err)
	}
	if native, err := snajpagentReadNative(app); err != nil || native != filepath.Join(derivations.Native.Output, "bin", "snajpagent") {
		t.Fatalf("qualified fixture pair held: %v", err)
	}

	root := t.TempDir()
	state := filepath.Join(root, "state")
	profile := filepath.Join(root, "profile")
	if err := os.Symlink(app, profile); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_NAMESPACE", "fixture-namespace")
	t.Setenv("DEV_WORKSPACES_RUNTIME_DIR", "")
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "xdg"))
	runtime := filepath.Join(root, "xdg", "fixture-namespace")
	const name = "fixture"
	instance := filepath.Join(runtime, name)
	authorityDir := filepath.Join(instance, "authority")
	if err := os.MkdirAll(authorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	authority := snajpagentNewAuthority{
		Schema: 1, WorkspaceName: name, WorkspaceRoot: filepath.Join(root, "work"), OwnerUID: os.Geteuid(),
		OwnerHome: root, StateRoot: filepath.Join(root, "native-state"), GatewayProvider: "unused-test-gateway",
		HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore,
	}
	options := serveOptions{
		workspace: authority.WorkspaceRoot, workspaceName: name, userStateRoot: state, packageRoot: app, hostProfile: profile,
		transitionLock: filepath.Join(state, "transition.lock"), authorityDir: authorityDir,
		unixSocket: filepath.Join(instance, "portal.sock"), codexSocket: filepath.Join(instance, "app-server.sock"),
		baseURL:        "https://fixture.example.test",
		trustedOrigins: trustedOriginValues{"https://one.example.test", "https://two.example.test"},
	}
	path := filepath.Join(root, "registry.json")
	entry := workspaceBinding{Name: name, Root: options.workspace, Hostname: "fixture.example.test",
		Aliases: []string{"two.example.test", "one.example.test"}}
	writeRegistry := func(entry workspaceBinding) {
		t.Helper()
		wire, err := json.Marshal(workspaceRegistry{Schema: 1, Workspaces: []workspaceBinding{entry}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, wire, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeRegistry(entry)
	load := func() (snajpagentNewAuthority, error) { return decodeFixtureSnajpagentAuthority(t, authority) }
	verify := func(options serveOptions, current snajpagentNewAuthority) error {
		// The root-owned /etc declaration and Nix helper authority belong to
		// the installed guest. Use its selected-profile check on disposable
		// state here and exercise the real package capability reader.
		selected, err := filepath.EvalSymlinks(options.hostProfile)
		if err != nil || selected != options.packageRoot || current.OwnerUID != os.Geteuid() {
			return errSnajpagentNewAuthority
		}
		return nil
	}
	ordinary := workspaceRegistrationCheck(path)
	withoutHTTP := options
	withoutHTTP.baseURL, withoutHTTP.unixSocket, withoutHTTP.trustedOrigins = "", "", nil
	cli, err := composeServeSnajpagentNew(t.Context(), withoutHTTP, ordinary, load, verify)
	if err != nil || cli == nil || cli.CheckAuthority(t.Context()) != nil || cli.CheckHistoryPair != nil || cli.GatewayTextV1 {
		t.Fatalf("HTTP-independent authority changed: %v", err)
	}
	options.snajpagentReadAudience = workspaceHistoryRegistrationCheck(path, options)
	services, err := composeServeSnajpagentNew(t.Context(), options, ordinary, load, verify)
	if err != nil || services == nil || services.CheckHistoryPair == nil || services.CheckHistoryPair(t.Context()) != nil || services.GatewayTextV1 {
		t.Fatalf("schema-1 reader was unavailable: %v", err)
	}
	authority.Schema, authority.GatewayTextV1 = 2, true
	enabled, err := composeServeSnajpagentNew(t.Context(), options, ordinary, load, verify)
	if err != nil || enabled == nil || !enabled.GatewayTextV1 || enabled.CheckHistoryPair == nil ||
		enabled.CheckHistoryPair(t.Context()) != nil || enabled.AuthDirectory != services.AuthDirectory ||
		enabled.HostStateRoot != services.HostStateRoot || enabled.HostHelper != services.HostHelper || enabled.NixStore != services.NixStore {
		t.Fatalf("schema-2 reader did not preserve the qualified pair and paths: %v", err)
	}
	cli, err = composeServeSnajpagentNew(t.Context(), withoutHTTP, ordinary, load, verify)
	if err != nil || cli == nil || cli.CheckAuthority(t.Context()) != nil || cli.CheckHistoryPair != nil || cli.GatewayTextV1 {
		t.Fatalf("schema-2 CLI authority acquired HTTP capability: %v", err)
	}
	if services.CheckAuthority(t.Context()) == nil || services.CheckHistoryPair(t.Context()) == nil {
		t.Fatal("schema-1 callbacks accepted a schema-2 declaration on reopen")
	}
	authority.Schema, authority.GatewayTextV1 = 1, false
	if enabled.CheckAuthority(t.Context()) == nil || enabled.CheckHistoryPair(t.Context()) == nil {
		t.Fatal("schema-2 callbacks accepted a schema-1 declaration on reopen")
	}
	check := options.snajpagentReadAudience
	if check == nil || check(t.Context(), name, options.workspace) != nil {
		t.Fatal("configured socket and exact audience did not admit before listener creation")
	}
	t.Run("valid audience without managed New marker", func(t *testing.T) {
		candidate := os.Getenv("PORTAL_TEST_SNAJPAGENT_READ_UNMARKED")
		if candidate == "" {
			t.Skip("requires an existing unmarked app fixture")
		}
		unmarked, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			t.Fatal(err)
		}
		if native, err := os.Readlink(filepath.Join(unmarked, "bin", "snajpagent")); err != nil || !snajpagentStoreProgram(native, "snajpagent") {
			t.Fatalf("unmarked fixture lacks a direct native link: %v", err)
		}
		marker, err := readSnajpagentAuthorityFile(filepath.Join(unmarked, "share", "dev-workspace", "snajpagent-runtime.json"), 0)
		if err != nil || decodeSnajpagentNewMarker(marker) != nil {
			t.Fatalf("unmarked fixture lacks the installed supervisor marker: %v", err)
		}
		if marked, err := supervisor.ReadManagedNewMarker(unmarked); marked || err != nil {
			t.Fatalf("unmarked fixture is not missing the managed New marker: %v", err)
		}
		unmarkedOptions := options
		unmarkedOptions.packageRoot = unmarked
		unmarkedOptions.hostProfile = filepath.Join(t.TempDir(), "profile")
		if err := os.Symlink(unmarked, unmarkedOptions.hostProfile); err != nil {
			t.Fatal(err)
		}
		unmarkedOptions.snajpagentReadAudience = workspaceHistoryRegistrationCheck(path, unmarkedOptions)
		if check := unmarkedOptions.snajpagentReadAudience; check == nil || check(t.Context(), name, options.workspace) != nil {
			t.Fatal("unmarked app did not preserve the exact workspace audience")
		}
		services, err := composeServeSnajpagentNew(t.Context(), unmarkedOptions, ordinary, load, verify)
		if err != nil || services == nil || services.CheckAuthority(t.Context()) != nil || services.CheckHistoryPair != nil {
			t.Fatalf("unmarked app did not leave only passive decoding: %v", err)
		}
	})
	t.Setenv("DEV_WORKSPACES_RUNTIME_DIR", runtime)
	if checkOverride := workspaceHistoryRegistrationCheck(path, options); checkOverride == nil ||
		checkOverride(t.Context(), name, options.workspace) != nil {
		t.Fatal("exact configured runtime override did not admit")
	}
	for _, changed := range []workspaceBinding{
		{Name: name, Root: options.workspace, Hostname: "other.example.test", Aliases: entry.Aliases},
		{Name: name, Root: options.workspace, Hostname: entry.Hostname, Aliases: []string{"one.example.test"}},
		{Name: name, Root: options.workspace, Hostname: entry.Hostname, Aliases: []string{"one.example.test", "other.example.test"}},
	} {
		writeRegistry(changed)
		if check(t.Context(), name, options.workspace) == nil || ordinary(t.Context(), name, options.workspace) != nil {
			t.Fatal("fresh managed audience admitted registry drift or changed the ordinary reader")
		}
	}
	writeRegistry(entry)
	if check(t.Context(), name, filepath.Join(root, "foreign")) == nil {
		t.Fatal("managed audience admitted a different root")
	}
	if err := os.Chmod(authorityDir, 0755); err != nil {
		t.Fatal(err)
	}
	if check(t.Context(), name, options.workspace) == nil {
		t.Fatal("managed audience admitted a changed private runtime")
	}
	if err := os.Chmod(authorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	badSocket := options
	badSocket.unixSocket = filepath.Join(root, "foreign.sock")
	badSocket.snajpagentReadAudience = workspaceHistoryRegistrationCheck(path, badSocket)
	authority.Schema, authority.GatewayTextV1 = 2, true
	unbound, err := composeServeSnajpagentNew(t.Context(), badSocket, ordinary, load, verify)
	if err != nil || unbound == nil || unbound.GatewayTextV1 || unbound.CheckHistoryPair != nil || unbound.CheckAuthority(t.Context()) != nil {
		t.Fatal("invalid socket did not leave only ordinary and passive decoding")
	}
	authority.Schema, authority.GatewayTextV1 = 1, false
	authority.GatewayProvider = "changed-declaration"
	if services.CheckHistoryPair(t.Context()) == nil {
		t.Fatal("read callback reused changed declaration")
	}
	authority.GatewayProvider = "unused-test-gateway"
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, profile); err != nil {
		t.Fatal(err)
	}
	if services.CheckHistoryPair(t.Context()) == nil {
		t.Fatal("read callback reused changed package selection")
	}
}
