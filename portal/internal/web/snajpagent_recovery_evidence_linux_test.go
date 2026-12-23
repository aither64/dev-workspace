package web

import (
	"bytes"
	"context"
	"encoding/json"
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
	allowed = false
	if _, err := readSnajpagentRecoverySource(t.Context(), scope, directory, want, link, prove); err == nil {
		t.Fatal("signed bytes bypassed withdrawn authority")
	}
}
