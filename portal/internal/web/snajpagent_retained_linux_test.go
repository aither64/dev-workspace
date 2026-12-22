package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const retainedReceiptCanary = "synthetic-private-prompt-never-projected"

func retainedReceiptFixture(t *testing.T) (SnajpagentReceiptScope, string, snajpagentCreationReceipt) {
	t.Helper()
	r := snajpagentNewFixture()
	root := t.TempDir()
	r.Workspace = filepath.Join(root, "workspace")
	r.Request.InitialInput.Text = retainedReceiptCanary
	r.Request.InitialInput.PayloadDigest = r.Request.InitialInput.digest()
	scope := SnajpagentReceiptScope{
		WorkspaceName: r.WorkspaceName, Workspace: r.Workspace,
		UserStateRoot: filepath.Join(root, "state"), Slug: r.Request.Slug,
	}
	directory := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "portal", scope.Workspace), "creations")
	return scope, filepath.Join(directory, scope.Slug+".json"), r
}

func writeRetainedReceiptFixture(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func retainedReceiptBytes(t *testing.T, receipt snajpagentCreationReceipt) []byte {
	t.Helper()
	raw, err := receipt.encode()
	if err != nil {
		t.Fatal(err)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	return append(pretty.Bytes(), '\n')
}

func TestSnajpagentRetainedReceiptReturnsOnlyExactOriginalFacts(t *testing.T) {
	for _, optional := range []bool{false, true} {
		t.Run(fmt.Sprint(optional), func(t *testing.T) {
			scope, path, r := retainedReceiptFixture(t)
			r.Request.Sensitive = optional
			if optional {
				r.Request.HostProvider = "openai"
				disabled := false
				r.Request.BrowserNotificationsEnabled = &disabled
			}
			raw := retainedReceiptBytes(t, r)
			writeRetainedReceiptFixture(t, path, raw)
			// A foreign malformed sibling is outside the known slot.
			writeRetainedReceiptFixture(t, filepath.Join(filepath.Dir(path), "foreign.json"), []byte(retainedReceiptCanary))
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(raw))
			pin := SnajpagentReceiptAdmission{DeletionHistorySHA256: r.DeletionHistorySHA256, ExpectedReceiptID: r.ReceiptID, ExpectedReceiptSHA256: digest}
			calls := 0
			got, err := ReadSnajpagentReceipt(t.Context(), scope, func(_ context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
				calls++
				if selected != scope {
					t.Fatalf("admission scope = %+v", selected)
				}
				return pin, nil
			})
			ids := r.Snajpagent
			want := ReceiptFacts{
				Creation: sessionlaunch.CreationRef{
					Session:   agentbackend.SessionRef{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: ids.SessionIncarnation},
					ReceiptID: r.ReceiptID, LeadIncarnation: ids.LeadIncarnation, HostInstanceID: ids.HostInstanceID,
					HostRequestID: ids.HostRequestID, WorkerRequestID: ids.WorkerRequestID,
					ConfigDigest: ids.ConfigDigest, InitialOperationID: r.Request.InitialInput.OperationID,
				},
				DeletionHistorySHA256: r.DeletionHistorySHA256, Sensitive: optional, ReceiptSHA256: digest,
			}
			if err != nil || got != want || calls != 2 {
				t.Fatalf("receipt facts = %+v, %v, %d admissions", got, err, calls)
			}
			encoded, err := json.Marshal(got)
			if err != nil || bytes.Contains(encoded, []byte(retainedReceiptCanary)) ||
				bytes.Contains(encoded, []byte(r.Request.InitialInput.AttachmentIDs[0])) ||
				bytes.Contains(encoded, []byte(r.Request.InitialInput.BrowserID)) ||
				bytes.Contains(encoded, []byte(r.Request.InitialInput.WireSHA256)) {
				t.Fatalf("private request leaked into facts: %s (%v)", encoded, err)
			}

			s := &Server{
				config:         Config{Workspace: scope.Workspace, WorkspaceName: scope.WorkspaceName},
				operationStore: &lifecycleOperationStore{directory: filepath.Dir(filepath.Dir(path))},
			}
			gotReceipt, original, err := s.readSnajpagentCreationReceipt(scope.Slug)
			if err != nil || !gotReceipt.sameRequest(r) || !bytes.Equal(original, raw) {
				t.Fatalf("New's private receipt or original bytes changed: %v", err)
			}
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("passive read replaced receipt: %v", err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.readSnajpagentCreationReceipt(scope.Slug); !errors.Is(err, os.ErrNotExist) || !os.IsNotExist(err) {
				t.Fatalf("New stopped recognizing unpublished receipt: %v", err)
			}
		})
	}
}

func TestSnajpagentRetainedReceiptDistinguishesAbsenceAndHeld(t *testing.T) {
	for _, scenario := range []string{"absent", "missing parent", "pinned miss", "wrong epoch", "wrong receipt", "wrong bytes",
		"missing grant", "zero epoch", "revoked fact", "revoked miss", "changed grant", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			scope, path, r := retainedReceiptFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario != "missing parent" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
			}
			pin := SnajpagentReceiptAdmission{DeletionHistorySHA256: r.DeletionHistorySHA256}
			want := error(ErrSnajpagentReceiptAbsent)
			wantCalls := 2
			switch scenario {
			case "missing parent":
				want, wantCalls = SnajpagentReceiptStoreHeld, 1
			case "pinned miss":
				pin.ExpectedReceiptID = r.ReceiptID
				want, wantCalls = SnajpagentReceiptClaimHeld, 1
			case "missing grant":
				want, wantCalls = SnajpagentReceiptAdmissionHeld, 1
			case "zero epoch":
				pin.DeletionHistorySHA256 = strings.Repeat("0", 64)
				want, wantCalls = SnajpagentReceiptAdmissionHeld, 1
			case "wrong epoch", "wrong receipt", "wrong bytes", "revoked fact", "changed grant", "canceled":
				writeRetainedReceiptFixture(t, path, retainedReceiptBytes(t, r))
				want = SnajpagentReceiptAdmissionHeld
				switch scenario {
				case "wrong epoch":
					pin.DeletionHistorySHA256 = strings.Repeat("c", 64)
					want, wantCalls = SnajpagentReceiptClaimHeld, 1
				case "wrong receipt":
					pin.ExpectedReceiptID = strings.Repeat("d", 64)
					want, wantCalls = SnajpagentReceiptClaimHeld, 1
				case "wrong bytes":
					pin.ExpectedReceiptSHA256 = strings.Repeat("e", 64)
					want, wantCalls = SnajpagentReceiptClaimHeld, 1
				}
			case "revoked miss":
				want = SnajpagentReceiptAdmissionHeld
			}
			calls := 0
			got, err := ReadSnajpagentReceipt(ctx, scope, func(_ context.Context, _ SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
				calls++
				if scenario == "missing grant" || calls == 2 && (scenario == "revoked fact" || scenario == "revoked miss") {
					return SnajpagentReceiptAdmission{}, errors.New(retainedReceiptCanary)
				}
				if calls == 2 && scenario == "changed grant" {
					pin.ExpectedReceiptID = r.ReceiptID
				}
				if calls == 2 && scenario == "canceled" {
					cancel()
				}
				return pin, nil
			})
			if got != (ReceiptFacts{}) || !errors.Is(err, want) || calls != wantCalls || strings.Contains(err.Error(), retainedReceiptCanary) {
				t.Fatalf("receipt = %+v, %v, %d admissions; want %v, %d", got, err, calls, want, wantCalls)
			}
			if want != ErrSnajpagentReceiptAbsent && (!errors.Is(err, ErrSnajpagentReceiptHeld) || errors.Is(err, os.ErrNotExist)) {
				t.Fatalf("hold was misclassified: %v", err)
			}
			if scenario == "missing parent" {
				if _, err := os.Stat(scope.UserStateRoot); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("read created private directories: %v", err)
				}
			}
		})
	}
}

func TestSnajpagentRetainedReceiptRejectsUnsafeScopeAndState(t *testing.T) {
	for _, scenario := range []string{"unsafe scope", "wrong workspace", "wrong slug", "legacy Codex", "legacy Pi",
		"new schema", "duplicate key", "unknown key", "null optional", "empty host provider", "bad payload", "invalid UTF-8",
		"mode", "directory mode", "parent symlink", "slot symlink", "fifo", "size"} {
		t.Run(scenario, func(t *testing.T) {
			scope, path, r := retainedReceiptFixture(t)
			raw := retainedReceiptBytes(t, r)
			want := SnajpagentReceiptFormatHeld
			switch scenario {
			case "unsafe scope":
				scope.Slug = "../unsafe"
				want = SnajpagentReceiptScopeHeld
			case "wrong workspace":
				raw = bytes.Replace(raw, []byte(scope.Workspace), []byte("/different/workspace"), 1)
			case "wrong slug":
				raw = bytes.Replace(raw, []byte(scope.Slug), []byte("2026-12-11-different"), 1)
			case "legacy Codex", "legacy Pi":
				schema, backend := 1, ""
				if scenario == "legacy Pi" {
					schema, backend = 4, "pi"
				}
				old := creationReceipt{Schema: schema, Workspace: scope.Workspace,
					Request: creationRequest{Kind: "new", Backend: backend, Slug: scope.Slug}}
				var err error
				raw, err = json.Marshal(old)
				if err != nil {
					t.Fatal(err)
				}
			case "new schema":
				raw = bytes.Replace(raw, []byte(`"schema": 6`), []byte(`"schema": 9`), 1)
			case "duplicate key":
				raw = append([]byte(`{"schema":6,`), raw[1:]...)
			case "unknown key":
				raw = append([]byte(`{"`+retainedReceiptCanary+`":false,`), raw[1:]...)
			case "null optional":
				raw = bytes.Replace(raw, []byte(`"automaticGoal": false`), []byte(`"browserNotificationsEnabled":null,"automaticGoal":false`), 1)
			case "empty host provider":
				raw = bytes.Replace(raw, []byte(`"automaticGoal": false`), []byte(`"hostProvider":"","automaticGoal":false`), 1)
			case "bad payload":
				raw = bytes.Replace(raw, []byte(r.Request.InitialInput.PayloadDigest), []byte(strings.Repeat("a", 64)), 1)
			case "invalid UTF-8":
				raw = append(raw, 0xff)
			case "size":
				raw = make([]byte, maxCreationReceiptBytes+1)
				want = SnajpagentReceiptStoreHeld
			default:
				want = SnajpagentReceiptStoreHeld
			}
			writeRetainedReceiptFixture(t, path, raw)

			var err error
			switch scenario {
			case "mode":
				err = os.Chmod(path, 0644)
			case "directory mode":
				err = os.Chmod(filepath.Dir(path), 0755)
			case "parent symlink":
				parent := filepath.Dir(filepath.Dir(path))
				err = errors.Join(os.Rename(parent, parent+"-other"), os.Symlink(parent+"-other", parent))
			case "slot symlink":
				err = errors.Join(os.Rename(path, path+".other"), os.Symlink(path+".other", path))
			case "fifo":
				err = errors.Join(os.Remove(path), unix.Mkfifo(path, 0600))
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := ReadSnajpagentReceipt(t.Context(), scope, func(_ context.Context, _ SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
				if scenario == "unsafe scope" {
					t.Fatal("invalid coordinates reached admission")
				}
				return SnajpagentReceiptAdmission{DeletionHistorySHA256: r.DeletionHistorySHA256}, nil
			})
			if got != (ReceiptFacts{}) || !errors.Is(err, want) || strings.Contains(err.Error(), retainedReceiptCanary) {
				t.Fatalf("unsafe state = %+v, %v; want %v", got, err, want)
			}
		})
	}
}
