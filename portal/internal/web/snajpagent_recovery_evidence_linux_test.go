package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestSnajpagentRecoveryStoppedEvidence(t *testing.T) {
	for _, mode := range []string{"exact", "changed boot", "crossed pair", "crossed ninth seat", "third-party proof",
		"hard link", "symlink", "unexpected seat file", "noncanonical capsule", "wrong capsule digest"} {
		t.Run(mode, func(t *testing.T) {
			path := t.TempDir()
			if err := os.Chmod(path, 0o700); err != nil {
				t.Fatal(err)
			}
			directory, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer directory.Close()
			write := func(name, data string) string {
				t.Helper()
				if err := os.WriteFile(filepath.Join(path, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
				return planDigest(data)
			}
			boot := "11111111-2222-3333-4444-555555555555"
			host := hostcontroller.InvocationRef{
				RequestRef: hostcontroller.RequestRef{
					InstanceID: boot, RequestID: boot, Digest: strings.Repeat("a", 64),
				},
				BootID: boot, InvocationID: strings.Repeat("b", 32),
				ControlGroup: "/system.slice/workspace-snajpagent-session@" + boot + ".service",
			}
			record := snajpagentStoppedRecovery{
				Schema: 1, Operation: strings.Repeat("c", 32), TargetSHA256: strings.Repeat("d", 64),
				Predecessor: host, SourceApp: "/nix/store/" + strings.Repeat("a", 32) + "-source",
				TargetApp:   "/nix/store/" + strings.Repeat("b", 32) + "-target",
				ScopeSHA256: write("scope.json", "{}"), RetirementSHA256: write("retirement.json", "{}"),
				PreservationSHA256: write("preservation.json", "{}"), DeliveriesSHA256: write("deliveries.json", "{}"),
			}
			record.OperationID = sessionlaunch.RecoveryOperationID(record.Operation, record.TargetSHA256)
			want := snajpagentRecoverySelection{Operation: record.Operation, TargetSHA256: record.TargetSHA256,
				Boot: boot, Source: record.SourceApp, Target: record.TargetApp, Predecessor: host}
			for i := 0; i < 9; i++ {
				address, role := fmt.Sprintf("member%d", i-1), "startup"
				if i == 0 {
					address, role = "lead", "lead"
				}
				folder := filepath.Join("seats", address)
				if err := os.MkdirAll(filepath.Join(path, folder), 0o700); err != nil {
					t.Fatal(err)
				}
				seat := snajpagentRecoverySeat{Address: address, Role: role,
					Session: fmt.Sprintf("%032x", i+1), Predecessor: fmt.Sprintf("%032x", i+20),
					Cut:           sessionview.DirectWatermark{Sequence: 4, End: 64, SHA256: strings.Repeat("f", 64)},
					ReadySHA256:   write(filepath.Join(folder, "ready.json"), "{}"),
					AnchorSHA256:  write(filepath.Join(folder, "anchor.json"), "{}"),
					JournalSHA256: write(filepath.Join(folder, "journal.json"), "{}"),
				}
				record.Seats = append(record.Seats, seat)
				want.Seats = append(want.Seats, snajpagentRecoverySeatID{seat.Address, seat.Session, seat.Predecessor})
			}
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			lastProof := filepath.Join("seats", "member7", "journal.json")
			switch mode {
			case "changed boot":
				want.Boot = "22222222-2222-3333-4444-555555555555"
			case "crossed pair":
				want.Target = want.Source
			case "crossed ninth seat":
				want.Seats[8].Predecessor = want.Seats[7].Predecessor
			case "third-party proof":
				write(lastProof, `{"other":true}`)
			case "hard link":
				if err := os.Link(filepath.Join(path, lastProof), filepath.Join(path, "alias.json")); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Remove(filepath.Join(path, lastProof)); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(path, "scope.json"), filepath.Join(path, lastProof)); err != nil {
					t.Fatal(err)
				}
			case "unexpected seat file":
				write(filepath.Join("seats", "member7", "unexpected.json"), "{}")
			case "noncanonical capsule":
				raw = bytes.Replace(raw, []byte(`"schema":1`), []byte(`"schema":1,"schema":1`), 1)
			}
			digest := write("stopped.json", string(raw)+"\n")
			if mode == "wrong capsule digest" {
				digest = strings.Repeat("0", 64)
			}
			got, proofs, err := readSnajpagentStoppedRecovery(t.Context(), directory, digest, want)
			if mode != "exact" {
				if err == nil || got.Schema != 0 || len(proofs.Seats) != 0 {
					t.Fatalf("unproved stopped packet crossed %s", mode)
				}
				return
			}
			if err != nil || got.OperationID != record.OperationID || !slices.Equal(got.Seats, record.Seats) || len(proofs.Seats) != 9 {
				t.Fatalf("exact stopped packet: %v", err)
			}
			checkFixedRecoverySource(t, directory, digest, want, record)
		})
	}
}

func checkFixedRecoverySource(t *testing.T, directory *os.File, digest string,
	want snajpagentRecoverySelection, record snajpagentStoppedRecovery,
) {
	t.Helper()
	fixture := newArchiveFixture(t)
	scope := fixture.audience.receipt
	source := snajpagentRecoverySource{Schema: 1, Session: fixture.request.Creation.Session,
		ReceiptSHA256: fixture.admitted.ExpectedReceiptSHA256, RosterSHA256: planDigest("original roster"),
		Source: sessionlaunch.ManagedRecoveryResumeSource{
			Operation: record.Operation, TargetSHA256: record.TargetSHA256, StoppedSHA256: digest,
			Predecessor: record.Predecessor, SourceApp: record.SourceApp, TargetApp: record.TargetApp,
		}}
	writers := make([]sessionlaunch.SealedResumeWriter, 9)
	for i, seat := range record.Seats {
		w := &writers[i]
		w.Worker = fixture.worker
		w.Worker.Host.Descriptor.AppStorePath = record.SourceApp
		w.Worker.Worker.Member = seat.Address
		w.ReadySHA256 = planDigest("canonical Ready " + seat.Address)
		w.Journal = ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Dotdir: filepath.Join(directory.Name(), seat.Address), Executable: filepath.Join(record.SourceApp, "bin", "snajpagent"),
			Owner:    ownerlaunch.Owner{SessionID: seat.Session, InstanceID: seat.Predecessor, BootID: record.Predecessor.BootID},
			Sequence: seat.Cut.Sequence, End: seat.Cut.End, SHA256: seat.Cut.SHA256,
		}}
	}
	source.Source.Cut.Lead, source.Source.Cut.Members = writers[0], writers[1:]
	allowed := true
	prove := func(ctx context.Context, got snajpagentStoppedRecovery, proofs snajpagentRecoveryProofs) (sessionlaunch.ManagedResumeCutProof, error) {
		if !allowed || got.OperationID != record.OperationID || len(proofs.Seats) != 9 {
			return sessionlaunch.ManagedResumeCutProof{}, sessionlaunch.ErrHeld
		}
		return source.Source.Cut, ctx.Err()
	}
	if _, err := publishSnajpagentRecoverySource(t.Context(), scope, directory, want, source, nil); err == nil {
		t.Fatal("published recovery without independent authority")
	}
	link, err := publishSnajpagentRecoverySource(t.Context(), scope, directory, want, source, prove)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := publishSnajpagentRecoverySource(t.Context(), scope, directory, want, source, prove); err != nil || same != link {
		t.Fatalf("unproved retry of the canonical source: %v", err)
	}
	loaded, err := readSnajpagentRecoverySource(t.Context(), scope, directory, want, link, prove)
	if err != nil || !reflect.DeepEqual(loaded, source) || link.StoppedSHA256 != digest {
		t.Fatalf("canonical recovery source: %v", err)
	}
	t.Run("dormant Update inventory", func(t *testing.T) {
		scan := func() (bool, error) {
			inv := retainedInventory{ctx: t.Context(), SnajpagentInventoryScope: inventoryFixtureScope(fixture.server),
				seal: make(map[string]inventoryStamp), facts: map[string]*retainedSession{
					scope.Slug: {lead: &fixture.lead, binding: &fixture.lead.Binding},
				}}
			inv.portalTransit = inv.namespace("portal")
			err := inv.inspectRestartUpdateDependencies()
			if err == nil && !inv.unchanged() {
				t.Fatal("inventory changed the sealed source")
			}
			return inv.updateDependent, err
		}
		if dependent, err := scan(); err != nil || dependent {
			t.Fatalf("ordinary Update inventory refused or classified the exact assisted source: dependency=%t, err=%v",
				dependent, err)
		}
		raw, err := json.Marshal(source)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "recovery", link.OperationID+".json")
		for _, tc := range []struct {
			name        string
			old, edited string
		}{
			{"unknown schema", `"schema":1`, `"schema":99`},
			{"assisted as ordinary Update", `"schema":1`, `"schema":2`},
			{"mixed receipt identities", `"receipt_sha256":`, `"receipt_id":"` + fixture.admitted.ExpectedReceiptID + `","receipt_sha256":`},
			{"assisted as Cold", `"receipt_sha256":`, `"receipt_id":`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				changed := bytes.Replace(raw, []byte(tc.old), []byte(tc.edited), 1)
				if bytes.Equal(changed, raw) {
					t.Fatal("the test did not change the stored source")
				}
				if err := os.WriteFile(path, append(changed, '\n'), 0600); err != nil {
					t.Fatal(err)
				}
				if dependent, err := scan(); !errors.Is(err, retainedInventoryUnsafe) || dependent {
					t.Fatalf("unknown or crossed source accepted: dependency=%t, err=%v", dependent, err)
				}
			})
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	})

	controller := snajpagentContinuityController(scope)
	if controller.ResumeRecovery != nil || controller.VerifyRecovery != nil {
		t.Fatal("ordinary continuity obtained a released recovery reader")
	}
	ordinary, finished := true, false
	bindSnajpagentReleasedRecovery(&controller, scope, source.ReceiptSHA256, func(ctx context.Context) error {
		if !ordinary {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}, func(ctx context.Context, selected SnajpagentReceiptScope, receipt string, got sessionlaunch.ManagedRecoveryResumeSource,
		resume sessionlaunch.ManagedResumeRecord) error {
		if !finished || selected != scope || source.ReceiptSHA256 != receipt || !reflect.DeepEqual(got, source.Source) ||
			resume.Request.Recovery == nil || *resume.Request.Recovery != link {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	})
	proof, err := controller.ResumeRecovery(t.Context(), link)
	if err != nil || !reflect.DeepEqual(proof, source.Source) {
		t.Fatalf("released loader lost the exact source: %v", err)
	}
	completed := sessionlaunch.ManagedResumeRecord{Phase: sessionlaunch.Ready, Members: make([]sessionlaunch.ManagedResumeMemberProgress, 8),
		Request: sessionlaunch.ManagedResumeSpec{Recovery: &link, Cohort: &sessionlaunch.ManagedResumeCohort{}}}
	if err := controller.VerifyRecovery(t.Context(), proof, completed); err == nil {
		t.Fatal("Ready and canonical bytes proved handback without the terminal verifier")
	}
	finished = true
	if err := controller.VerifyRecovery(t.Context(), proof, completed); err != nil {
		t.Fatalf("exact terminal verifier was not called: %v", err)
	}
	ordinary = false
	if err := controller.VerifyRecovery(t.Context(), proof, completed); err == nil {
		t.Fatal("terminal custody bypassed current ordinary read refusal")
	}
	allowed = false
	if _, err := readSnajpagentRecoverySource(t.Context(), scope, directory, want, link, prove); err == nil {
		t.Fatal("signed bytes bypassed withdrawn authority")
	}
}

func TestSnajpagentRecoveryPackagesNeedsExactRetainedCustody(t *testing.T) {
	fixture := newArchiveFixture(t)
	scope := fixture.audience.receipt
	admitting := true
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if !admitting || selected != scope {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return fixture.admitted, ctx.Err()
	}
	ordinary, err := ReadSnajpagentRecoveryPackages(t.Context(), scope, fixture.lead, nil, admit, nil)
	if err != nil || ordinary.OriginalApp != fixture.lead.Spec.Descriptor.AppStorePath ||
		ordinary.CurrentApp != ordinary.OriginalApp || len(ordinary.Recovery) != 0 {
		t.Fatalf("ordinary package selection: %#v, %v", ordinary, err)
	}
	crossed := fixture.lead
	crossed.Owner.InstanceID = strings.Repeat("9", 32)
	if _, err := ReadSnajpagentRecoveryPackages(t.Context(), scope, crossed, nil, admit, nil); err == nil {
		t.Fatal("foreign current owner selected a retained package")
	}
	if _, err := ReadSnajpagentRecoveryPackages(t.Context(), scope, fixture.lead, &SnajpagentArchiveRecord{}, admit, nil); err == nil {
		t.Fatal("unproved archive selected a retained package")
	}
	admitting = false
	if _, err := ReadSnajpagentRecoveryPackages(t.Context(), scope, fixture.lead, nil, admit, nil); err == nil {
		t.Fatal("revoked ordinary admission selected a retained package")
	}
}
