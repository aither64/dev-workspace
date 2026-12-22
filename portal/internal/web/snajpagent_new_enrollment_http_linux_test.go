package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
)

func newEnrollmentHTTPFixture(t *testing.T, gateway bool) (*pairedNewSplitFixture, *atomic.Int32) {
	t.Helper()
	f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
	s := f.server
	installed := s.config.SnajpagentNew
	allow := func(ctx context.Context) error { return ctx.Err() }
	installed.CheckTeam, installed.CheckNativeDirect, installed.CheckDirectProviderMenu = allow, allow, allow
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}

	config, err := s.installedSnajpagentSelection(snajpagentNewRequest{
		HostProvider: installed.GatewayProvider, Profile: providerconfig.Gateway, Model: f.form.Get("model"), Effort: f.form.Get("effort"),
	})
	if err != nil {
		t.Fatal(err)
	}
	menu := fullFallbackTestMenu(config, installed.GatewayProvider)
	if gateway {
		menu.FallbackOriginalEffort = true
		menu.Fallback.Model.Effort = ""
		menu.Profiles[0].Models[0].Efforts = []string{config.Primary.Model.Effort}
		installed.OriginalEffortFallbackMenu = &menu
		installed.CheckOriginalEffortFallbackMenu = allow
	} else {
		menu.Initial = providerconfig.Selection{Profile: providerconfig.Subscription, Model: menu.Fallback.Model}
		menu.Fallback = nil
		installed.DirectSelectionMenu = &menu
		f.form.Set("provider", "openai")
		f.form.Set("model", menu.Initial.Model.ID)
		f.form.Set("effort", menu.Initial.Model.Effort)
	}

	var attempts atomic.Int32
	runtime := &s.config.snajpagentWebNew.runtime
	openStore := runtime.openProvisionedDelivery
	s.bindInstalledPairedNew(runtime, installed)
	runtime.openProvisionedDelivery = openStore
	runtime.withDestinationLocks = func(context.Context, *os.File, snajpagentCreationReceipt, func(*session.RuntimeLock, *session.RuntimeLock) error) error {
		attempts.Add(1)
		return sessionlaunch.ErrHeld
	}
	return f, &attempts
}

func TestManagedNewEnrollmentRefusalHTTP(t *testing.T) {
	for _, tc := range []struct {
		name      string
		state     EnrollmentState
		fail      string
		unlock    bool
		discovery bool
		gateway   bool
	}{
		{name: "absent", state: EnrollmentAbsent, unlock: true},
		{name: "expired", state: EnrollmentExpired, unlock: true},
		{name: "refresh due", state: EnrollmentRefreshDue, unlock: true},
		{name: "absent after discovery", state: EnrollmentAbsent, unlock: true, discovery: true},
		{name: "unknown", state: EnrollmentUnknown},
		{name: "sample error", state: EnrollmentExpired, fail: "sample"},
		{name: "pin unavailable", state: EnrollmentAbsent, fail: "open"},
		{name: "directory replaced", state: EnrollmentAbsent, fail: "pin"},
		{name: "authority withdrawn", state: EnrollmentExpired, fail: "authority"},
		{name: "write uncertain", state: EnrollmentExpired, fail: "metadata"},
		{name: "gateway absent", state: EnrollmentAbsent, unlock: true, gateway: true},
		{name: "gateway expired", state: EnrollmentExpired, unlock: true, gateway: true},
		{name: "gateway refresh due", state: EnrollmentRefreshDue, unlock: true, gateway: true},
		{name: "gateway sample error", state: EnrollmentExpired, fail: "sample", gateway: true},
		{name: "gateway write uncertain", state: EnrollmentExpired, fail: "metadata", gateway: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, attempts := newEnrollmentHTTPFixture(t, tc.gateway)
			s, ctx := f.server, t.Context()
			installed := s.config.SnajpagentNew
			var catalog []byte
			if tc.name == "absent" {
				installed.CheckAttachmentUpload = func(ctx context.Context) error { return ctx.Err() }
				draft, err := s.uploadStore.NewDraft(ctx)
				if err != nil {
					t.Fatal(err)
				}
				staging := &uploads.Backend{Store: s.uploadStore, ScopeID: draft.ID}
				const content = "fixture attachment"
				file, err := staging.Create(ctx, conversation.UploadRequest{
					ClientID: preparationTestID(3), Name: "fixture.txt", Size: int64(len(content)),
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := staging.Append(ctx, file.ID, 0, planDigest(content), strings.NewReader(content)); err != nil {
					t.Fatal(err)
				}
				if _, err := staging.Complete(ctx, file.ID); err != nil {
					t.Fatal(err)
				}
				f.form.Set("uploadScope", draft.ID)
				f.form.Set("attachmentIds", file.ID)
				catalog, err = os.ReadFile(filepath.Join(s.uploadStore.Directory, "catalog.json"))
				if err != nil {
					t.Fatal(err)
				}
			}
			samples, current := 0, true
			checkMenu := func(ctx context.Context) error {
				if !current {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}
			installed.CheckDirectProviderMenu = checkMenu
			installed.CheckOriginalEffortFallbackMenu = checkMenu
			installed.OpenSubscriptionEnrollment = func(context.Context) (*SnajpagentEnrollmentPin, error) {
				if tc.fail == "open" {
					return nil, errors.New("private observation failure")
				}
				return &SnajpagentEnrollmentPin{
					Directory: sessionview.ManagedAuthDirectory{Device: 1, Inode: 42},
					Sample: func(context.Context) (EnrollmentState, error) {
						samples++
						if tc.discovery && samples <= 3 {
							return EnrollmentValid, nil
						}
						switch tc.fail {
						case "sample":
							return tc.state, errors.New("private observation failure")
						case "authority":
							current = false
						case "metadata":
							path := s.preparationPath(managedTestRequestID, false)
							if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
								t.Fatal(err)
							}
							if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
								t.Fatal(err)
							}
						}
						return tc.state, nil
					},
					Recheck: func(ctx context.Context) error {
						if tc.fail == "pin" {
							return sessionlaunch.ErrHeld
						}
						return ctx.Err()
					},
					Close: func() error { return nil },
				}, nil
			}
			response := f.request(ctx)
			var body map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			status, code := http.StatusServiceUnavailable, "preparation_persistence_unconfirmed"
			if tc.unlock {
				status, code = http.StatusConflict, "preparation_provider_rejected"
				advice := "Renew the Snajpagent Codex login, or choose the gateway."
				if tc.state == EnrollmentAbsent {
					advice = "Sign in to Codex for Snajpagent, or choose the gateway."
				}
				if tc.gateway {
					advice = "Sign in to Codex again for Snajpagent to start this session."
					if tc.state == EnrollmentAbsent {
						advice = "Sign in to Codex for Snajpagent to start this session."
					}
				}
				if body["error"] != advice {
					t.Errorf("enrollment advice = %q", body["error"])
				}
			}
			if response.Code != status || body["code"] != code || body["requestId"] != managedTestRequestID ||
				len(body) != 3 || strings.Contains(body["error"], "private observation failure") {
				t.Fatalf("response = %d %v", response.Code, body)
			}
			if tc.discovery && samples != 4 {
				t.Fatalf("second decision was not exercised, samples = %d", samples)
			}
			if tc.fail != "metadata" {
				if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("enrollment refusal saved a preparation: %v", err)
				}
			}
			slug := f.form.Get("creation_date") + "-" + f.form.Get("name")
			if _, err := os.Lstat(s.creationPath(slug)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("enrollment refusal wrote a receipt: %v", err)
			}
			if attempts.Load() != 0 || f.opens.Load() != 0 || f.roots.Load() != 0 || f.owners.Load() != 0 || f.calls(t) != 0 {
				t.Fatal("enrollment refusal proceeded to an effect")
			}
			if catalog != nil {
				current, err := os.ReadFile(filepath.Join(s.uploadStore.Directory, "catalog.json"))
				if err != nil || !bytes.Equal(catalog, current) {
					t.Fatalf("enrollment refusal changed the upload catalog: %v", err)
				}
				f.form.Set("provider", installed.GatewayProvider)
				f.form.Set("model", "fixture-model")
				f.file(t, "fail-2") // Stop the disposable worker after the correction is accepted.
				if response := f.request(ctx); response.Code != http.StatusAccepted {
					t.Fatalf("corrected draft = %d %s", response.Code, response.Body)
				}
				s.operationWG.Wait()
				record, err := s.readManagedPreparation(managedTestRequestID)
				if err != nil || record.Managed.Identity.NativeDirect || record.Snapshot.Input.Provider != installed.GatewayProvider {
					t.Fatalf("corrected request was not accepted on the chosen gateway: %v", err)
				}
			}
		})
	}
}

func TestManagedNewEnrollmentRefusalKeepsAcceptedReceipt(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testManagedNewEnrollmentReplay(t, false) })
	t.Run("gateway", func(t *testing.T) { testManagedNewEnrollmentReplay(t, true) })
}

func testManagedNewEnrollmentReplay(t *testing.T, gateway bool) {
	t.Helper()
	f, _ := newEnrollmentHTTPFixture(t, gateway)
	s, ctx := f.server, t.Context()
	samples := 0
	state := EnrollmentValid
	s.config.SnajpagentNew.OpenSubscriptionEnrollment = func(context.Context) (*SnajpagentEnrollmentPin, error) {
		return &SnajpagentEnrollmentPin{
			Directory: sessionview.ManagedAuthDirectory{Device: 1, Inode: 42},
			Sample:    func(context.Context) (EnrollmentState, error) { samples++; return state, nil },
			Recheck:   func(ctx context.Context) error { return ctx.Err() },
			Close:     func() error { return nil },
		}, nil
	}
	if response := f.request(ctx); response.Code != http.StatusAccepted {
		t.Fatalf("initial acceptance = %d %s", response.Code, response.Body)
	}
	s.operationWG.Wait()
	slug := f.form.Get("creation_date") + "-" + f.form.Get("name")
	_, before, err := s.readSnajpagentCreationReceipt(slug)
	if err != nil {
		t.Fatal(err)
	}
	state, samples = EnrollmentExpired, 0
	if response := f.request(ctx); response.Code != http.StatusAccepted {
		t.Fatalf("accepted replay = %d %s", response.Code, response.Body)
	}
	f.form.Set("goal", "Changed fixture request")
	if response := f.request(ctx); response.Code != http.StatusConflict ||
		strings.Contains(response.Body.String(), "preparation_provider_rejected") {
		t.Fatalf("changed accepted body = %d %s", response.Code, response.Body)
	}
	_, after, err := s.readSnajpagentCreationReceipt(slug)
	if err != nil || !bytes.Equal(before, after) || samples != 0 {
		t.Fatalf("accepted request rechecked enrollment or changed its receipt: %v", err)
	}
}
