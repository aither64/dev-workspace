//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/web"
)

func TestPiTeamPreflightLargeManagedCohortEnvelopes(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, location string
		pass           bool
	}{
		{"retained-after-revive", "retained", true}, {"pending-archive", "archive", true},
		{"pending-removal", "removal", true}, {"removal-recovery", "recovery", true},
		{"bad-terminal-proof", "retained", false}, {"wrong-retained-operation", "retained", false},
		{"wrong-workspace", "archive", false}, {"wrong-pending-slug", "removal", false},
		{"wrong-recovery-path", "recovery", false}, {"wrong-recovery-slug", "recovery", false},
		{"mixed-pi", "archive", false}, {"oversized-ordinary", "archive", false},
		{"oversized-revive", "revive", false}, {"over-limit", "retained", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, scope := piTeamScannerFixture(t)
			scope.Slug = "2026-12-18-cohort"
			operation := strings.Repeat("d", 64)
			record := piTeamManagedCohortFixture(t, scope, operation)
			heads := map[string]string{}
			for i := 0; i < 900; i++ {
				heads[fmt.Sprintf("project-%03d", i)] = strings.Repeat("e", 64)
			}
			document := map[string]any{"schema": 6, "workspace": scope.Workspace, "slug": scope.Slug,
				"operation_id": operation, "phase": "archived", "mode": "archived", "retained_thread_id": nil,
				"finalized_at": "2026-12-18T12:00:00Z", "proven_heads": heads, "target_tracking_sha256": strings.Repeat("a", 64), "snajpagent": record}
			if data, err := json.Marshal(document); err != nil || web.ValidateSnajpagentArchivedRecord(data, scope.Workspace, scope.Slug, operation) != nil {
				t.Fatalf("fixture does not contain a valid managed terminal: %v", err)
			}
			var path string
			recovery := filepath.Join(userstate.WorkspaceDirectory(s.root, "removed", scope.Workspace), "20261218T120000.123456Z-"+scope.Slug+"-1234")
			switch tc.location {
			case "retained":
				// The retained copy is independent of the current tracking location.
				path = filepath.Join(userstate.WorkspaceDirectory(s.root, "archived-worktrees", scope.Workspace), scope.Slug, operation, "lifecycle.json")
				if err := os.MkdirAll(filepath.Join(scope.Workspace, "work", scope.Slug), 0700); err != nil {
					t.Fatal(err)
				}
			case "archive", "revive":
				path = filepath.Join(scope.Workspace, "worktrees", ".locks", scope.Slug+"."+tc.location+".json")
				document["phase"] = "prepared"
			case "removal", "recovery":
				var inventory []map[string]any
				for i := 0; i < 300; i++ {
					name := fmt.Sprintf("project-%03d", i)
					inventory = append(inventory, map[string]any{"name": name, "project": name, "branch": "example",
						"path": filepath.Join(scope.Workspace, "worktrees", scope.Slug, name), "git_common_dir": filepath.Join(scope.Workspace, "repos", name+".git"),
						"head_sha": operation, "dirty": false, "removed": false})
				}
				document = map[string]any{"schema": 3, "workspace": scope.Workspace, "slug": scope.Slug,
					"operation_id": operation, "phase": "thread_retiring", "state": "prepared", "tracking": "work",
					"force": false, "recovery": recovery, "worktrees": inventory, "snajpagent": record}
				path = filepath.Join(scope.Workspace, "worktrees", ".locks", scope.Slug+".removal.json")
				if tc.location == "recovery" {
					path = filepath.Join(recovery, "recovery.json")
				}
			}
			switch tc.name {
			case "bad-terminal-proof":
				document["target_tracking_sha256"] = "different"
			case "wrong-retained-operation":
				path = filepath.Join(filepath.Dir(filepath.Dir(path)), strings.Repeat("c", 64), "lifecycle.json")
			case "wrong-workspace":
				foreign := filepath.Join(scope.Workspace, "foreign")
				record.Sample.Target.Session.Workspace = foreign
				document["workspace"], document["snajpagent"] = foreign, record
			case "wrong-pending-slug", "wrong-recovery-slug":
				record.Sample.Target.Session.Slug = "foreign"
				document["slug"], document["snajpagent"] = "foreign", record
			case "wrong-recovery-path":
				document["recovery"] = filepath.Join(recovery, "foreign")
			case "mixed-pi":
				document["pi"] = map[string]any{}
			case "oversized-ordinary":
				delete(document, "snajpagent")
				delete(document, "retained_thread_id")
				document["schema"] = 4
			}
			data := piTeamWriteFixture(t, path, document)
			if tc.name == "over-limit" {
				data = append(data, []byte(strings.Repeat(" ", (1<<20)+1-len(data)))...)
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if len(data) <= 64<<10 {
				t.Fatalf("fixture was only %d bytes", len(data))
			}
			before := piTeamFixtureSnapshot(t, s.root)
			command := exec.Command(executable, "-test.run=^TestPiTeamPreflightProcess$", "--", "pi-team-preflight", "--state-root", s.root, "--workspace", scope.Workspace)
			command.Env = append(os.Environ(), "P2_TEAM_PREFLIGHT_PROCESS=1")
			output, err := command.CombinedOutput()
			if tc.pass && (err != nil || string(output) != "{\"schema\":1,\"required\":false,\"sessions\":[]}\n") || !tc.pass && err == nil {
				t.Fatalf("actual preflight (%d bytes): %v: %s", len(data), err, output)
			}
			if !reflect.DeepEqual(before, piTeamFixtureSnapshot(t, s.root)) {
				t.Fatal("preflight changed retained files")
			}
		})
	}
}

func piTeamManagedCohortFixture(t *testing.T, scope monitoroperation.PiSessionRecord, operation string) web.SnajpagentArchiveRecord {
	t.Helper()
	digest := strings.Repeat("b", 64)
	id := func(n int) string { return fmt.Sprintf("11111111-1111-4111-8111-%012x", n) }
	ref := hostcontroller.RequestRef{InstanceID: id(1), RequestID: id(2), Digest: digest}
	invocation := hostcontroller.InvocationRef{RequestRef: ref, BootID: id(3), InvocationID: strings.Repeat("c", 32),
		ControlGroup: "/system.slice/workspace-snajpagent-session@" + ref.InstanceID + ".service"}
	app := "/nix/store/" + strings.Repeat("a", 32) + "-snajpagent-app"
	host := supervisor.Observation{Version: 1, Descriptor: supervisor.Descriptor{Schema: 1, Workspace: scope.Workspace,
		Slug: scope.Slug, Incarnation: scope.Incarnation, BindingRevision: 1, InstanceID: ref.InstanceID, RequestID: ref.RequestID, AppStorePath: app},
		Digest: ref.Digest, BootID: invocation.BootID, InvocationID: invocation.InvocationID, PID: 100, PIDStart: "17", ControlGroup: invocation.ControlGroup}
	instance := filepath.Join(scope.Workspace, "instances", ref.InstanceID)
	writer := func(i int, member string) (supervisor.ManagedResumePredecessor, ownerlaunch.StoppedJournalSnapshot, sessionview.PrepareShutdownRequest) {
		owner := ownerlaunch.Owner{SessionID: fmt.Sprintf("%032x", i+20), InstanceID: fmt.Sprintf("%032x", i+40), PID: int32(100 + i), StartTicks: 17, BootID: invocation.BootID}
		worker := supervisor.WorkerRequestRef{Member: member, RequestID: id(i + 10), Digest: digest}
		if i != 0 {
			worker.AddID, worker.MemberIncarnation = id(i+100), fmt.Sprintf("%064x", i)
		}
		cut := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Dotdir: filepath.Join(instance, "members", member, "dotdir"), Executable: filepath.Join(app, "bin", "snajpagent"), Owner: owner,
			Directory: ownerlaunch.JournalFileID{Inode: uint64(3*i + 1)}, Journal: ownerlaunch.JournalFileID{Inode: uint64(3*i + 2)},
			Sequence: 4, End: 4096, SHA256: digest}, Lock: ownerlaunch.JournalFileID{Inode: uint64(3*i + 3)}}
		prepare := sessionview.PrepareShutdownRequest{Owner: sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID},
			RequestID: fmt.Sprintf("%032x", i+60), Generation: 7, Watermark: sessionview.DirectWatermark{Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256}}
		return supervisor.ManagedResumePredecessor{Host: host, Worker: worker, EnvironmentDigest: digest}, cut, prepare
	}
	const writers = 6
	worker, cut, prepare := writer(0, "lead")
	target := sessionlifecycle.StopTarget{Session: agentbackend.SessionRef{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: scope.Incarnation},
		BindingRevision: 3 + 2*(writers-1), BindingDigest: digest, Invocation: invocation}
	leadInput := strings.Repeat("f", 32)
	record := web.SnajpagentArchiveRecord{Schema: 5, OperationID: operation, Phase: "drained", Drained: &target, Request: prepare,
		Sample: web.SnajpagentArchiveSample{Target: target, Owner: cut.Owner, LeadIncarnation: digest, ReadySHA256: digest,
			InitialRequestID: leadInput, InitialSequence: 1, ReceiptID: digest, ReceiptSHA256: digest, Journal: cut,
			Socket: filepath.Join(instance, "control.sock"), ControlGroup: invocation.ControlGroup, Worker: worker},
		Receipt: &sessionview.PrepareShutdownReceipt{Request: prepare, Scoped: true, Status: sessionview.Prepared,
			Proof: sessionview.PrepareShutdownProof{Watermark: prepare.Watermark, DirectCovered: true, InitialSequence: 1, InitialRequestID: leadInput}},
		Cohort: &web.SnajpagentArchiveCohort{RosterSHA256: digest, AttemptsSHA256: digest, RoomIRC: &teamruntime.SnajpagentIRCRoom{
			State: "revoked", RosterRevision: 2 * (writers - 1), Generation: strings.Repeat("d", 32), Endpoint: "team/" + leadInput,
			SupervisorSHA256: inputdelivery.Digest(host.WorkerHost())}},
		CompletedResume: &sessionlaunch.ManagedResumeRecord{Phase: sessionlaunch.Ready, Owner: &cut.Owner, Host: &ref,
			Running: &hostcontroller.HostObservation{InvocationRef: invocation}, Supervisor: &host, Worker: &worker.Worker,
			Request: sessionlaunch.ManagedResumeSpec{OperationID: strings.Repeat("e", 64), Cohort: &sessionlaunch.ManagedResumeCohort{}}}}
	room := record.Cohort.RoomIRC
	room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: "lead", WorkerSHA256: inputdelivery.Digest(worker.Worker), Session: cut.Owner.SessionID, Instance: cut.Owner.InstanceID})
	for i := 1; i < writers; i++ {
		member := fmt.Sprintf("implementer%d", i-1)
		worker, cut, prepare := writer(i, member)
		anchor := sessionview.StartupAnchor{Sequence: 1, End: 200, SHA256: digest, ContextSHA256: digest}
		room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: member, WorkerSHA256: inputdelivery.Digest(worker.Worker), Session: cut.Owner.SessionID, Instance: cut.Owner.InstanceID})
		record.Cohort.Members = append(record.Cohort.Members, web.SnajpagentArchiveMemberSeal{Worker: worker, Sampled: cut, ReadySHA256: digest, Startup: anchor, Request: prepare,
			Receipt: &sessionview.PrepareShutdownReceipt{Request: prepare, Scoped: true, Status: sessionview.Prepared,
				Proof: sessionview.PrepareShutdownProof{Watermark: prepare.Watermark, DirectCovered: true, Startup: anchor}}})
		arm := record.CompletedResume
		arm.Request.Cohort.Members = append(arm.Request.Cohort.Members, sessionlaunch.ManagedResumeMemberSpec{Request: supervisor.WorkerRequest{Member: member}})
		arm.Members = append(arm.Members, sessionlaunch.ManagedResumeMemberProgress{Worker: worker.Worker})
	}
	if !record.Valid(operation, scope.Workspace, scope.Slug) {
		t.Fatal("invalid synthetic cohort")
	}
	return record
}
