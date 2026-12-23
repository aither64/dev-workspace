package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestSnajpagentOutgoingRecovery(t *testing.T) {
	for _, mode := range []string{
		"eight", "nine", "scope", "selection", "order", "missing seat", "intent order", "issue missing",
		"issue crossed", "no drain", "final cut", "native cut", "ready crossed", "anchor crossed", "lead input crossed",
		"journal role", "original lock", "missing lock size", "preservation", "delivery",
		"backup manifest", "backup delivery", "backup inventory", "backup archive", "lost custody",
		"stock", "stock crossed plan", "stock missing adapter", "stock unapproved", "stock alias plan", "stock double adapter",
	} {
		t.Run(mode, func(t *testing.T) {
			testSnajpagentOutgoingRecovery(t, mode)
		})
	}
}

func testSnajpagentOutgoingRecovery(t *testing.T, mode string) {
	t.Helper()
	path := t.TempDir()
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	write := func(name string, value any) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(path, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		raw := outgoingTestJSON(t, value)
		if err := os.WriteFile(filepath.Join(path, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return planDigest(string(raw))
	}
	const slug = "test-original"
	const boot = "11111111-2222-4333-8444-555555555555"
	host := hostcontroller.InvocationRef{
		RequestRef: hostcontroller.RequestRef{InstanceID: boot, RequestID: boot, Digest: planDigest("request")},
		BootID:     boot, InvocationID: strings.Repeat("a", 32),
		ControlGroup: "/system.slice/workspace-snajpagent-session@" + boot + ".service",
	}
	hostWire := map[string]string{
		"InstanceID": host.InstanceID, "RequestID": host.RequestID, "Digest": host.Digest, "BootID": host.BootID,
		"InvocationID": host.InvocationID, "ControlGroup": host.ControlGroup,
	}
	selection := map[string]string{"selection": "synthetic held cut"}
	record := snajpagentStoppedRecovery{
		Schema: 1, Predecessor: host, Operation: strings.Repeat("b", 32),
		TargetSHA256: planDigest(string(outgoingTestJSON(t, selection))),
		SourceApp:    "/nix/store/" + strings.Repeat("a", 32) + "-source",
		TargetApp:    "/nix/store/" + strings.Repeat("b", 32) + "-target",
	}
	record.OperationID = sessionlaunch.RecoveryOperationID(record.Operation, record.TargetSHA256)
	selected := snajpagentRecoverySelection{Operation: record.Operation, TargetSHA256: record.TargetSHA256,
		Boot: boot, Source: record.SourceApp, Target: record.TargetApp, Predecessor: host}
	checks := 0
	delivery := map[string]any{"managed_attempts": []string{}, "managed_intake_v1": []string{}}
	inventory := map[string]string{"original": "synthetic file inventory"}
	archive := []byte("synthetic archive bytes")
	want := snajpagentOutgoingRecoveryEvidence{
		Attempt: directory, Slug: slug, RosterRevision: 42, DeliverySHA256: planDigest(string(outgoingTestJSON(t, delivery))),
		Recheck: func(ctx context.Context) error {
			checks++
			if mode == "lost custody" {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
	}
	scope := map[string]any{
		"slug": slug, "selection": selection, "predecessor": hostWire, "roster_revision": want.RosterRevision,
		"room_before": "enabled", "room_now": "closing", "source_app": record.SourceApp, "target_app": record.TargetApp,
	}
	preservation := map[string]string{
		"filesSHA256": planDigest(string(archive)), "inventorySHA256": planDigest(string(outgoingTestJSON(t, inventory))),
		"deliverySHA256": want.DeliverySHA256,
	}
	preservationSHA := write("backup/backup.json", preservation)
	if mode == "backup manifest" {
		write("backup/backup.json", map[string]string{"filesSHA256": planDigest("foreign archive")})
	}
	if mode == "backup delivery" {
		delivery["managed_attempts"] = []string{"foreign row"}
	}
	if mode == "backup inventory" {
		inventory["original"] = "changed file list"
	}
	if mode == "backup archive" {
		archive[0] = 'x'
	}
	write("backup/delivery.json", delivery)
	write("backup/inventory.json", inventory)
	if err := os.WriteFile(filepath.Join(path, "backup", "files.tar"), archive, 0o600); err != nil {
		t.Fatal(err)
	}
	deliveries := map[string]string{
		"slug": slug, "operation": record.Operation, "managed_rows_sha256": want.DeliverySHA256,
	}
	count := 9
	if mode == "eight" {
		count = 8
	}
	addresses := make([]string, 0, count)
	cuts := make(map[string]sessionview.DirectWatermark, count)
	for i := 0; i < count; i++ {
		address, role := fmt.Sprintf("member%d", i-1), "startup"
		if i == 0 {
			address, role = "lead", "lead"
		}
		addresses = append(addresses, address)
		owner := ownerlaunch.Owner{SessionID: fmt.Sprintf("%032x", i+1), InstanceID: fmt.Sprintf("%032x", i+20),
			PID: int32(i + 100), StartTicks: uint64(i + 1000), BootID: boot}
		cut := sessionview.DirectWatermark{Sequence: uint64(i + 3), End: uint64(i + 120), SHA256: planDigest(address)}
		cuts[address] = cut
		ready := supervisor.WorkerReceipt{RequestID: fmt.Sprintf("%032x", i+60), State: supervisor.WorkerReady, Owner: owner}
		expected := snajpagentOutgoingSeatEvidence{Ready: ready}
		var anchor any
		if i == 0 {
			lead := snajpagentOutgoingLeadAnchor{
				Input:   sessionview.Receipt{RequestID: strings.Repeat("c", 32), Status: sessionview.Committed, Sequence: 2, Event: "input_received"},
				Through: sessionview.DirectWatermark{Sequence: 2, End: 100, SHA256: planDigest("original input frontier")},
			}
			expected.LeadAnchor = lead
			if mode == "lead input crossed" {
				lead.Input.RequestID = strings.Repeat("e", 32)
			}
			anchor = lead
		} else {
			startup := sessionview.StartupAnchor{
				Sequence: 1, End: 55, SHA256: planDigest("startup " + address), ContextSHA256: planDigest("startup context " + address),
			}
			expected.Startup = startup
			if mode == "anchor crossed" && i == count-1 {
				startup.ContextSHA256 = planDigest("foreign anchor")
			}
			anchor = startup
		}
		want.Seats = append(want.Seats, expected)
		lock := map[string]uint64{"device": 8, "inode": uint64(i + 300), "nlink": 1, "bytes": 0}
		writer := sessionlaunch.SealedResumeWriter{
			ReadySHA256: planDigest("admitted Ready " + address),
			Journal: ownerlaunch.StoppedJournalSnapshot{
				JournalSnapshot: ownerlaunch.JournalSnapshot{
					Owner: owner, Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256,
					Executable: filepath.Join(record.SourceApp, "bin", "snajpagent"),
				},
				Lock: ownerlaunch.JournalFileID{Device: lock["device"], Inode: lock["inode"]},
			},
		}
		writer.Worker.Worker.Member = address
		writer.Worker.Worker.RequestID = ready.RequestID
		journal := map[string]any{"address": address, "session": owner.SessionID, "predecessor": owner.InstanceID,
			"role": role, "cut": cut, "lock": lock}
		if i == count-1 {
			switch mode {
			case "ready crossed":
				ready.Owner = want.Cut.Lead.Journal.Owner
			case "journal role":
				journal["role"] = "lead"
			case "original lock":
				lock["inode"]++
			case "missing lock size":
				delete(lock, "bytes")
			}
		}
		folder := filepath.Join("seats", address)
		record.Seats = append(record.Seats, snajpagentRecoverySeat{
			Address: address, Session: owner.SessionID, Predecessor: owner.InstanceID, Role: role, Cut: cut,
			ReadySHA256:   write(filepath.Join(folder, "ready.json"), ready),
			AnchorSHA256:  write(filepath.Join(folder, "anchor.json"), anchor),
			JournalSHA256: write(filepath.Join(folder, "journal.json"), journal),
		})
		selected.Seats = append(selected.Seats, snajpagentRecoverySeatID{address, owner.SessionID, owner.InstanceID})
		if i == 0 {
			want.Cut.Lead = writer
		} else {
			want.Cut.Members = append(want.Cut.Members, writer)
		}
	}
	terminal := map[string]any{
		"host": hostWire, "backupSHA256": preservationSHA, "originalBirthsGone": count + 1,
		"writerLocksFree": count, "finalCuts": cuts, "durableDrain": true, "emptyUnit": true,
		"jobAbsent": true, "listenersAbsent": true, "prefixesPreserved": true, "suffixExplained": true, "deliveryPreserved": true,
	}
	switch mode {
	case "scope":
		scope["roster_revision"] = want.RosterRevision + 1
	case "selection":
		selection["selection"] = "crossed"
	case "order":
		record.Seats[1], record.Seats[2] = record.Seats[2], record.Seats[1]
	case "missing seat":
		record.Seats = record.Seats[:count-1]
	case "intent order":
		addresses[1], addresses[2] = addresses[2], addresses[1]
	case "no drain":
		terminal["durableDrain"] = false
	case "final cut":
		cuts[addresses[count-1]] = cuts[addresses[0]]
	case "native cut":
		want.Cut.Members[count-2].Journal.End++
	case "preservation":
		preservation["inventorySHA256"] = planDigest("crossed inventory")
	case "delivery":
		deliveries["managed_rows_sha256"] = planDigest("crossed delivery")
	}
	intent := map[string]any{
		"host": hostWire, "slug": slug, "seats": addresses, "roomState": "closing", "operation": record.Operation,
		"target_sha256": record.TargetSHA256, "backupSHA256": preservationSHA,
	}
	if strings.HasPrefix(mode, "stock") {
		want.StockPlanSHA256 = planDigest("installed plan")
		want.StockAdapterSHA256 = planDigest("installed adapter")
		intent["planSHA256"], intent["adapterSHA256"] = want.StockPlanSHA256, want.StockAdapterSHA256
		switch mode {
		case "stock crossed plan":
			intent["planSHA256"] = planDigest("foreign installed plan")
		case "stock missing adapter":
			delete(intent, "adapterSHA256")
		case "stock unapproved":
			want.StockPlanSHA256, want.StockAdapterSHA256 = "", ""
		case "stock alias plan":
			delete(intent, "planSHA256")
			intent["PlanSHA256"] = want.StockPlanSHA256
		case "stock double adapter":
			intent["AdapterSHA256"] = want.StockAdapterSHA256
		}
	}
	intentSHA := write("intent.json", intent)
	if mode != "issue missing" {
		issueSHA := intentSHA
		if mode == "issue crossed" {
			issueSHA = planDigest("different original issue")
		}
		write("stop.possibly-issued.json", map[string]any{
			"host": hostWire, "intentSHA256": issueSHA, "kind": "sysinfo-stop-possible",
		})
	}
	record.ScopeSHA256 = write("scope.json", scope)
	record.PreservationSHA256 = write("preservation.json", preservation)
	record.DeliveriesSHA256 = write("deliveries.json", deliveries)
	record.RetirementSHA256 = write("retirement.json", map[string]any{
		"kind": "sysinfo-original-retired", "intentSHA256": intentSHA, "terminal": terminal,
	})
	digest := write("stopped.json", record)
	got, proofs, err := readSnajpagentStoppedRecovery(t.Context(), directory, digest, selected)
	if mode == "order" || mode == "missing seat" {
		if err == nil {
			t.Fatal("stopped reader admitted a different roster")
		}
		return
	}
	if err != nil {
		t.Fatalf("capsule should pass the byte pins before typed validation: %v", err)
	}
	link := sessionlaunch.ManagedRecoveryResumeLink{OperationID: record.OperationID, StoppedSHA256: digest}
	source := snajpagentRecoverySource{Source: sessionlaunch.ManagedRecoveryResumeSource{
		Operation: record.Operation, TargetSHA256: record.TargetSHA256, Predecessor: host,
		SourceApp: record.SourceApp, TargetApp: record.TargetApp, Cut: want.Cut,
	}}
	if mode == "native cut" {
		if _, err := want.prove(t.Context(), got, proofs); err == nil {
			t.Fatal("typed join admitted a changed native cut")
		}
		return
	}
	err = compareSnajpagentRecoverySource(t.Context(), directory, selected, link, source, want.prove)
	if mode == "eight" || mode == "nine" || mode == "stock" {
		if err != nil || checks != 1 {
			t.Fatalf("exact %d seats did not join under one recheck: %v, checks=%d", count, err, checks)
		}
	} else if err == nil || (checks == 1) != (mode == "lost custody") {
		t.Fatalf("wrong disposition for %s: %v, checks=%d", mode, err, checks)
	}
}

func outgoingTestJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	// Components use sorted objects. The stopped capsule itself has Go
	// struct field order, including for its nested seats and invocation.
	if _, capsule := value.(snajpagentStoppedRecovery); !capsule {
		var sorted any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&sorted); err != nil {
			t.Fatal(err)
		}
		raw, err = json.Marshal(sorted)
		if err != nil {
			t.Fatal(err)
		}
	}
	return append(raw, '\n')
}
