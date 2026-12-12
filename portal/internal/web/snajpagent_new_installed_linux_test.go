package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestInstalledSnajpagentProviderProjection(t *testing.T) {
	auth := filepath.Join(t.TempDir(), "auth")
	key := filepath.Join(t.TempDir(), "fixture-key")
	gateway := codexproviders.Provider{ID: "test-gateway", Kind: "codex-lb", BaseURL: "http://127.0.0.1:41234/v1", TokenFile: key}
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{
		{ID: "openai", Kind: "subscription"}, gateway,
		{ID: "other-gateway", Kind: "codex-lb", BaseURL: gateway.BaseURL, TokenFile: key},
	}}
	for _, test := range []struct {
		host    string
		profile providerconfig.ProfileID
		want    error
	}{
		{"openai", providerconfig.Subscription, nil},
		{"test-gateway", providerconfig.Gateway, nil},
		{"openai", providerconfig.Gateway, sessionlaunch.ErrConflict},
		{"other-gateway", providerconfig.Gateway, sessionlaunch.ErrHeld},
		{"", providerconfig.Subscription, sessionlaunch.ErrHeld},
	} {
		request := snajpagentNewRequest{HostProvider: test.host, Profile: test.profile, Model: "fixture-model", Effort: "low"}
		config, err := projectSnajpagentProvider(catalog, gateway.ID, request)
		if !errors.Is(err, test.want) {
			t.Fatalf("project %q to %q = %v, want %v", test.host, test.profile, err, test.want)
		}
		if test.want != nil {
			continue
		}
		if config.Primary != (providerconfig.Selection{Profile: test.profile, Model: providerconfig.Model{ID: "fixture-model", Effort: "low"}}) ||
			config.GatewayBaseURL != gateway.BaseURL || config.GatewayKeyFile != key || config.Fallback != nil {
			t.Fatalf("projection = %+v", config)
		}
		ini, err := providerconfig.Prepare(config)
		if err != nil {
			t.Fatal(err)
		}
		receipt := snajpagentCreationReceipt{Request: request, Snajpagent: snajpagentCreationIdentity{ConfigDigest: planDigest(string(ini.INI))}}
		if _, err := snajpagentAcceptedProvider(config, receipt); err != nil {
			t.Fatal(err)
		}
		config.GatewayBaseURL = "http://127.0.0.1:41235/v1"
		if _, err := snajpagentAcceptedProvider(config, receipt); !errors.Is(err, sessionlaunch.ErrConflict) {
			t.Fatalf("changed effective configuration = %v", err)
		}
	}
	if _, err := projectSnajpagentProvider(catalog, "openai", snajpagentNewRequest{}); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("accepted subscription as the host gateway: %v", err)
	}
	request := snajpagentNewRequest{HostProvider: gateway.ID, Profile: providerconfig.Gateway, Model: "fixture-model", Effort: "low"}
	config, err := projectSnajpagentProvider(catalog, gateway.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkInstalledSnajpagentEnrollment(config, auth); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("missing workspace auth = %v", err)
	}
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkInstalledSnajpagentEnrollment(config, auth); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("missing gateway credential file = %v", err)
	}
	if err := os.WriteFile(key, []byte("offline fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkInstalledSnajpagentEnrollment(config, auth); err != nil {
		t.Fatal(err)
	}
	config.Fallback = &providerconfig.SubscriptionFallback{}
	if err := checkInstalledSnajpagentEnrollment(config, auth); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("fallback without approved enrollment = %v", err)
	}
	config.Fallback = nil
	config.Primary.Profile = providerconfig.Subscription
	if err := checkInstalledSnajpagentEnrollment(config, auth); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("subscription without approved enrollment = %v", err)
	}
}

func TestInstalledSnajpagentExactIndirectRoot(t *testing.T) {
	app := "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-test-app"
	for _, mode := range []string{"fresh", "adopted", "missing", "unregistered", "foreign", "substituted", "ambiguous", "replaced during query"} {
		t.Run(mode, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "runtime")
			request := filepath.Join(state, "instances", "11111111-1111-4111-8111-111111111111",
				"requests", "22222222-2222-4222-8222-222222222222")
			if err := os.MkdirAll(request, 0700); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(request, "package-root")
			target := app
			if mode == "substituted" {
				target += "-foreign"
			}
			if mode != "missing" && mode != "fresh" {
				if err := os.Symlink(target, root); err != nil {
					t.Fatal(err)
				}
			}
			queries, writes := 0, 0
			store := snajpagentRootStore{stateRoot: state, root: root, app: app}
			store.run = func(_ context.Context, args ...string) ([]byte, error) {
				if slices.Equal(args, []string{"--query", "--roots", app}) {
					queries++
					exact := fmt.Sprintf("%s -> %s\n", root, app)
					switch mode {
					case "fresh":
						if writes == 0 {
							return nil, nil
						}
					case "unregistered":
						return nil, nil
					case "foreign":
						return []byte(fmt.Sprintf("%s/other-root -> %s\n", request, app)), nil
					case "ambiguous":
						return []byte(exact + exact), nil
					case "replaced during query":
						if err := os.Remove(root); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(app+"-foreign", root); err != nil {
							t.Fatal(err)
						}
					}
					return []byte(exact), nil
				}
				if !slices.Equal(args, []string{"--option", "substituters", "", "--option", "builders", "", "--option", "max-jobs", "0",
					"--realise", app, "--add-root", root, "--indirect"}) {
					t.Fatalf("unexpected store call %q", args)
				}
				writes++
				return nil, os.Symlink(app, root)
			}
			err := store.verify(t.Context(), root, app, mode == "fresh" || mode == "unregistered")
			if mode == "fresh" || mode == "adopted" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("inexact root accepted")
			}
			if mode == "fresh" {
				if writes != 1 || queries != 2 {
					t.Fatalf("fresh store calls: %d writes, %d queries", writes, queries)
				}
			} else if writes != 0 {
				t.Fatalf("retained or invalid root caused %d writes", writes)
			}
			if (mode == "missing" || mode == "substituted") && queries != 0 {
				t.Fatalf("rejected local root reached store: %d queries", queries)
			}
		})
	}
}
