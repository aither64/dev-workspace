package web

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"golang.org/x/sys/unix"
)

func TestSnajpagentRecoveryOriginalInstalledPlan(t *testing.T) {
	root := func(letter string) string { return "/nix/store/" + strings.Repeat(letter, 32) + "-dev-workspace" }
	pair := SnajpagentRecoveryInstalledPair{SourceApp: root("a"), TargetApp: root("b"), UpdateHost: root("c") +
		"/bin/workspace-snajpagent-update-host", ViewerApp: root("d")}
	for _, mode := range []string{"eight seats", "nine seats", "crossed source", "crossed rights", "missing authority",
		"missing source pin", "wrong lane", "mask present", "null Stock pins", "mixed Stock pins", "wrong target", "scope drift", "short backup"} {
		t.Run(mode, func(t *testing.T) {
			path := t.TempDir()
			if err := os.Chmod(path, 0700); err != nil {
				t.Fatal(err)
			}
			dir, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			wire := func(value any) []byte {
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				return append(body, '\n')
			}
			write := func(name string, value any) string {
				body := wire(value)
				if err := os.WriteFile(filepath.Join(path, name), body, 0600); err != nil {
					t.Fatal(err)
				}
				return planDigest(string(body))
			}
			scope := SnajpagentReceiptScope{WorkspaceName: "fixture", Workspace: "/workspace", UserStateRoot: "/state", Slug: "fixture"}
			host := hostcontroller.InvocationRef{BootID: strings.Repeat("a", 32), InvocationID: strings.Repeat("b", 32)}
			operation := strings.Repeat("c", 32)
			parts := make(map[string]string)
			count := 9
			if mode == "eight seats" {
				count = 8
			}
			seats := make([]snajpagentRecoverySeat, count)
			for i := range seats {
				address := fmt.Sprintf("seat%d", i)
				if i == 0 {
					address = "lead"
				}
				seats[i].Address = address
				for _, leaf := range []string{"worker-launch.json", "requests/id.json", "config-id.ini"} {
					name := filepath.Join("members", address, leaf)
					parts[name] = filepath.Join("/instance", name)
				}
			}
			installed := pair
			if mode == "crossed source" {
				installed.SourceApp = root("f")
			}
			pairSHA := planDigest(string(wire(installed)))
			authoritySHA, deliverySHA := planDigest("installed authority\n"), planDigest("approved deliveries\n")
			rights := map[string]string{"installed_pair_sha256": pairSHA, "new_authority_sha256": authoritySHA}
			selection := map[string]any{
				"kind": "p43-installed-original", "workspace": scope.Workspace, "state_root": scope.UserStateRoot,
				"slug": scope.Slug, "operation": operation, "source_selection_sha256": planDigest("approved source\n"),
				"installed_pair": installed, "installed_pair_sha256": pairSHA, "rights": rights,
				"backup_parts": parts, "delivery_sha256": deliverySHA,
			}
			switch mode {
			case "crossed rights":
				rights["installed_pair_sha256"] = planDigest("different pair\n")
			case "missing authority":
				delete(rights, "new_authority_sha256")
			case "missing source pin":
				delete(selection, "source_selection_sha256")
			case "wrong lane":
				selection["kind"] = "p43-installed-disposable-outgoing"
			case "mask present":
				selection["stock_portal_mask"] = map[string]int{"inode": 1}
			case "short backup":
				delete(parts, "members/lead/worker-launch.json")
			}
			target := planDigest(string(wire(selection)))
			scopeSHA := write("scope.json", snajpagentOutgoingScope{Slug: scope.Slug, Selection: wire(selection),
				Predecessor: host, RosterRevision: 16, RoomBefore: "enabled", RoomNow: "closing",
				SourceApp: pair.SourceApp, TargetApp: pair.TargetApp})
			if mode == "scope drift" {
				scopeSHA = planDigest("different scope\n")
			}
			preservation := planDigest("original preservation\n")
			intent := map[string]any{"slug": scope.Slug, "roomState": "closing", "host": host,
				"operation": operation, "target_sha256": target, "backupSHA256": preservation}
			switch mode {
			case "null Stock pins":
				intent["planSHA256"], intent["adapterSHA256"] = nil, nil
			case "mixed Stock pins":
				intent["planSHA256"] = planDigest("Stock plan\n")
			case "wrong target":
				intent["target_sha256"] = planDigest("other selection\n")
			}
			retirementSHA := write("retirement.json", map[string]any{"kind": "sysinfo-original-retired",
				"intentSHA256": write("intent.json", intent), "terminal": map[string]any{"host": host, "backupSHA256": preservation}})
			capsuleSHA := write("stopped.json", snajpagentStoppedRecovery{Schema: 1, Predecessor: host, Seats: seats,
				Operation: operation, SourceApp: pair.SourceApp, TargetApp: pair.TargetApp, TargetSHA256: target,
				PreservationSHA256: preservation, ScopeSHA256: scopeSHA, RetirementSHA256: retirementSHA})
			plan, err := ReadSnajpagentRecoveryInstalledPlan(dir, scope, capsuleSHA)
			if mode != "eight seats" && mode != "nine seats" {
				if err == nil {
					t.Fatal("accepted crossed original plan")
				}
				return
			}
			if err != nil || plan.Pair != pair || plan.DeliverySHA256 != deliverySHA || plan.NewAuthoritySHA256 != authoritySHA ||
				len(plan.BackupParts) != count*3 || plan.Mask != (SnajpagentRecoveryStockMask{}) || plan.PlanSHA256 != "" || plan.AdapterSHA256 != "" {
				t.Fatalf("checked plan = %+v, %v", plan, err)
			}
			if _, err := ReadSnajpagentRecoveryInstalledPlan(dir, scope, ""); err == nil {
				t.Fatal("accepted missing stopped digest")
			}
		})
	}
}

func TestSnajpagentRecoveryOriginalLaunchArchive(t *testing.T) {
	root := t.TempDir()
	attempt, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	backup := filepath.Join(root, "backup")
	if err := os.Mkdir(backup, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, body []byte) string {
		if err := os.WriteFile(filepath.Join(backup, name), body, 0600); err != nil {
			t.Fatal(err)
		}
		return planDigest(string(body))
	}
	encode := func(value any) []byte {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return append(body, '\n')
	}
	var (
		archive   bytes.Buffer
		record    snajpagentStoppedRecovery
		inventory = make(map[string]any)
		names     = make(map[string]string)
	)
	tarWriter := tar.NewWriter(&archive)
	for i := 0; i < 8; i++ {
		address := fmt.Sprintf("seat%d", i)
		record.Seats = append(record.Seats, snajpagentRecoverySeat{Address: address})
		for _, leaf := range []string{"worker-launch.json", "requests/original.json", "config-original.ini"} {
			name := filepath.Join("members", address, leaf)
			body := []byte(name + "\n")
			if err := tarWriter.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0600, Uid: os.Geteuid(), Size: int64(len(body))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tarWriter.Write(body); err != nil {
				t.Fatal(err)
			}
			inventory[name] = []any{[9]int64{2: unix.S_IFREG | 0600, 3: int64(os.Geteuid()), 5: int64(len(body))}, "0", planDigest(string(body))}
			names[name] = filepath.Join("/instance", name)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	preserved := snajpagentOutgoingPreservation{FilesSHA256: write("files.tar", archive.Bytes()), InventorySHA256: write("inventory.json", encode(inventory))}
	record.PreservationSHA256 = write("backup.json", encode(preserved))
	check := func(ctx context.Context) error { return ctx.Err() }
	read, err := readSnajpagentOriginalRecoveryLaunches(t.Context(), attempt, record, names, "/instance", check)
	if err != nil {
		t.Fatal(err)
	}
	const key = "members/seat0/requests/original.json"
	body, err := read(names[key], 4096)
	if err != nil || string(body) != key+"\n" {
		t.Fatalf("retained original request failed: %v", err)
	}
	if _, err := read("/instance/members/seat0/requests/successor.json", 4096); err == nil {
		t.Fatal("returned bytes for an unbound successor request")
	}
	names[key] = "/instance/members/seat1/requests/original.json"
	if _, err := readSnajpagentOriginalRecoveryLaunches(t.Context(), attempt, record, names, "/instance", check); err == nil {
		t.Fatal("accepted a crossed original logical path")
	}
	names[key] = filepath.Join("/instance", key)
	inventory[key] = inventory["members/seat1/requests/original.json"]
	preserved.InventorySHA256 = write("inventory.json", encode(inventory))
	record.PreservationSHA256 = write("backup.json", encode(preserved))
	if _, err := readSnajpagentOriginalRecoveryLaunches(t.Context(), attempt, record, names, "/instance", check); err == nil {
		t.Fatal("accepted a crossed original inventory entry")
	}
}
