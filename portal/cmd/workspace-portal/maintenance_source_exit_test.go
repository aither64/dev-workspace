package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestMaintenanceWorkerSourceExitProof(t *testing.T) {
	for _, fault := range []string{"forced", "legacy-clean", "no-cutover", "live-pid", "recycled-pid", "no-grant", "wrong-workspace", "wrong-native", "wrong-process", "wrong-epoch", "not-ready", "old-attempt", "wrong-boot", "invocation", "active", "substate", "main-pid", "control-pid", "job", "cgroup", "invalid-group", "result", "exit-code", "exit-status", "listener", "unknown-unit", "changed-recheck"} {
		t.Run(fault, func(t *testing.T) {
			ctx := context.Background()
			m, o := maintenanceCapableWorkerFixture(t, false)
			boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
			if err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(t.TempDir(), "source.sock")
			s := maintenance.Service{Workspace: m.workspace, Unit: "workspace-codex@fixture.service", Native: "/source/native", PID: 1 << 30, ProcessIdentity: strings.TrimSpace(string(boot)) + ":1073741824:1", Socket: socket, SocketEpoch: "captured-socket"}
			if fault == "live-pid" || fault == "recycled-pid" {
				s.PID = os.Getpid()
				if fault == "live-pid" {
					s.ProcessIdentity, err = processIdentity(s.PID)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			attempt := maintenance.StartupAttempt{Sequence: 1, Invocation: "captured-invocation", PID: s.PID, ProcessIdentity: s.ProcessIdentity, Boot: strings.TrimSpace(string(boot)), Cgroup: "/workspace-maintenance-absent-fixture", Disposition: "ready", NativeExecutable: s.Native, SocketEpoch: s.SocketEpoch}
			grant := maintenance.StartupGrant{Workspace: s.Workspace, Unit: s.Unit, Native: s.Native, ArgvDigest: "saved-plan", Invocation: attempt.Invocation, Sequence: 1, Attempts: []maintenance.StartupAttempt{attempt}}
			fields := map[string]string{"InvocationID": attempt.Invocation, "ActiveState": "failed", "SubState": "failed", "MainPID": "0", "ControlPID": "0", "Job": "", "ControlGroup": "", "Result": "timeout", "ExecMainCode": "2", "ExecMainStatus": "9"}
			switch fault {
			case "legacy-clean":
				fields["ActiveState"], fields["SubState"], fields["Result"] = "inactive", "dead", "success"
			case "wrong-workspace":
				grant.Workspace += "/other"
			case "wrong-native":
				grant.Attempts[0].NativeExecutable = "/other/native"
			case "wrong-process":
				grant.Attempts[0].ProcessIdentity = "other"
			case "wrong-epoch":
				grant.Attempts[0].SocketEpoch = "other"
			case "not-ready":
				grant.Attempts[0].Disposition = "consumed"
			case "old-attempt":
				grant.Sequence = 2
				newer := attempt
				newer.Sequence = 2
				newer.Invocation = "newer"
				grant.Invocation = newer.Invocation
				grant.Attempts = append(grant.Attempts, newer)
			case "wrong-boot":
				grant.Attempts[0].Boot = "other-boot"
			case "invocation":
				fields["InvocationID"] = "other-invocation"
			case "active":
				fields["ActiveState"] = "active"
			case "substate":
				fields["SubState"] = "stop-sigkill"
			case "main-pid":
				fields["MainPID"] = "42"
			case "control-pid":
				fields["ControlPID"] = "42"
			case "job":
				fields["Job"] = "42 /job"
			case "cgroup":
				fields["ControlGroup"] = "/other-group"
			case "invalid-group":
				grant.Attempts[0].Cgroup = "/"
			case "result":
				fields["Result"] = "signal"
			case "exit-code":
				fields["ExecMainCode"] = "1"
			case "exit-status":
				fields["ExecMainStatus"] = "15"
			case "listener":
				listener, err := net.Listen("unix", socket)
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
			}
			_, err = m.store.Update(ctx, o.OperationID, 0, func(current *maintenance.Operation) error {
				current.Services = []maintenance.Service{s}
				current.SourcesStopped = false
				current.CutoverIntent = fault != "no-cutover"
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			startup := maintenance.StartupSelection{Schema: 1, Profile: m.store.Profile, OperationID: "22334455-2233-4233-8233-223344552233", CandidatePackage: "/previous-compatible-package", SourceProfileToken: "earlier-token", AuthorizedProfileToken: "earlier-selected", Enabled: true, TargetEnabled: true, LaunchGrants: []maintenance.StartupGrant{grant}}
			if fault != "legacy-clean" && fault != "no-grant" {
				writeSourceExitJSON(t, filepath.Join(m.store.Root, "maintenance/startup.json"), startup)
			}
			bin := t.TempDir()
			observation := filepath.Join(bin, "unit")
			var unit strings.Builder
			for _, key := range []string{"InvocationID", "ActiveState", "SubState", "MainPID", "ControlPID", "Job", "ControlGroup", "Result", "ExecMainCode", "ExecMainStatus"} {
				fmt.Fprintf(&unit, "%s=%s\n", key, fields[key])
			}
			if err := os.WriteFile(observation, []byte(unit.String()), 0600); err != nil {
				t.Fatal(err)
			}
			shell, err := exec.LookPath("sh")
			if err != nil {
				t.Fatal(err)
			}
			script := "#!" + shell + "\n[ \"$1\" = --user ] && [ \"$2\" = show ] && [ \"$3\" = \"$SOURCE_EXIT_UNIT\" ] || exit 64\ncat -- \"$SOURCE_EXIT_OBSERVATION\"\n"
			if fault == "changed-recheck" {
				script += "sed -i s/captured-invocation/replacement-invocation/ \"$SOURCE_EXIT_OBSERVATION\"\n"
			}
			if fault == "unknown-unit" {
				script = "#!" + shell + "\nexit 1\n"
			}
			if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("SOURCE_EXIT_UNIT", s.Unit)
			t.Setenv("SOURCE_EXIT_OBSERVATION", observation)
			before, err := m.store.Load(o.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			request := maintenance.Request{Schema: 1, Action: "source-current", OperationID: o.OperationID, Unit: s.Unit}
			response, proofErr := m.worker(ctx, request)
			accepted := fault == "forced" || fault == "legacy-clean"
			if accepted && (proofErr != nil || response.Status != "source-stopped") {
				t.Fatalf("source checkpoint: %+v %v", response, proofErr)
			}
			if !accepted && proofErr == nil {
				t.Fatal("unproved source accepted", response.Status)
			}
			request.Action = "sources-stopped"
			_, checkpointErr := m.worker(ctx, request)
			if (checkpointErr == nil) != accepted {
				t.Fatalf("sources-stopped: %v", checkpointErr)
			}
			after, err := m.store.Load(o.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			if after.SourcesStopped != accepted || after.ActivationIntent || !reflect.DeepEqual(before.Services, after.Services) || !reflect.DeepEqual(before.Participants, after.Participants) || string(before.Preparation) != string(after.Preparation) {
				t.Fatal("source proof changed recovery authority or admitted activation")
			}
			if fault != "legacy-clean" && fault != "no-grant" {
				retained, err := m.store.Startup()
				if err != nil || !reflect.DeepEqual(retained, startup) {
					t.Fatal("source proof mutated startup grants", err)
				}
			}
		})
	}
}

func writeSourceExitJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMaintenanceWorkerCurrentSourceStopAdmission(t *testing.T) {
	ctx := context.Background()
	m, o := maintenanceCapableWorkerFixture(t, false)
	socket := filepath.Join(t.TempDir(), "native.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	identity, err := processIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	native, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := session.SocketIdentity(socket)
	if err != nil {
		t.Fatal(err)
	}
	group, err := processCgroup(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	source := maintenance.Service{Workspace: m.workspace, Unit: "workspace-codex@current.service", PID: os.Getpid(), ProcessIdentity: identity, Native: native, Socket: socket, SocketEpoch: epoch}
	bin := t.TempDir()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	unit := fmt.Sprintf("InvocationID=current\nActiveState=active\nSubState=running\nMainPID=%d\nControlPID=0\nJob=\nControlGroup=%s\nResult=success\nExecMainCode=0\nExecMainStatus=0\n", source.PID, group)
	if err := os.WriteFile(filepath.Join(bin, "unit"), []byte(unit), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!"+shell+"\nexec cat \"$SOURCE_CURRENT_UNIT\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SOURCE_CURRENT_UNIT", filepath.Join(bin, "unit"))
	_, err = m.store.Update(ctx, o.OperationID, 0, func(current *maintenance.Operation) error {
		current.Services = []maintenance.Service{source}
		current.SourcesStopped = false
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	request := maintenance.Request{Schema: 1, OperationID: o.OperationID, Action: "source-current", Unit: source.Unit}
	response, err := m.worker(ctx, request)
	if err != nil || response.Status != "source-current" {
		t.Fatal("exact live source not admitted", response, err)
	}
	request.Action = "sources-stopped"
	if _, err := m.worker(ctx, request); err == nil {
		t.Fatal("live source marked stopped")
	}
	request.Action, request.Unit = "source-current", "workspace-codex@foreign.service"
	if _, err := m.worker(ctx, request); err == nil {
		t.Fatal("foreign service admitted")
	}
	if err := maintenance.RequireAdmission(m.store.Root, m.store.Profile, m.workspace); err == nil {
		t.Fatal("source proof released new work")
	}
}
