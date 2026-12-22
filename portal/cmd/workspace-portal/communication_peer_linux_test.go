//go:build linux

package main

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func TestCommunicationLeadAncestry(t *testing.T) {
	const flag = "PORTAL_TEST_COMMUNICATION_CHILD"
	if os.Getenv(flag) == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestCommunicationLeadAncestry$")
	child.Env = append(os.Environ(), flag+"=1")
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		if child.ProcessState == nil {
			_ = child.Wait()
		}
	})
	parent, err := readCommunicationProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	origin := portalweb.CommunicationLeadOrigin{PID: os.Getpid(), BootID: strings.TrimSpace(string(boot)),
		StartTicks: parent.start, Cgroup: parent.cgroup}
	peer := operatorPeer{Ucred: unix.Ucred{Pid: int32(child.Process.Pid), Uid: parent.uid}, cgroup: parent.cgroup}
	if !communicationLeadAncestry(peer, origin) {
		t.Fatal("live parent ancestry was not recognized")
	}
	sibling := exec.CommandContext(t.Context(), executable, "-test.run=^TestCommunicationLeadAncestry$")
	sibling.Env = child.Env
	otherInput, err := sibling.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := sibling.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = otherInput.Close()
		_ = sibling.Wait()
	})
	other, err := readCommunicationProcess(sibling.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	for name, denied := range map[string]portalweb.CommunicationLeadOrigin{
		"sibling":       {PID: sibling.Process.Pid, BootID: origin.BootID, StartTicks: other.start, Cgroup: origin.Cgroup},
		"same PID":      {PID: child.Process.Pid, BootID: origin.BootID, StartTicks: origin.StartTicks, Cgroup: origin.Cgroup},
		"wrong birth":   {PID: origin.PID, BootID: origin.BootID, StartTicks: origin.StartTicks + 1, Cgroup: origin.Cgroup},
		"wrong boot":    {PID: origin.PID, BootID: "different", StartTicks: origin.StartTicks, Cgroup: origin.Cgroup},
		"crossed group": {PID: origin.PID, BootID: origin.BootID, StartTicks: origin.StartTicks, Cgroup: "/crossed"},
	} {
		if communicationLeadAncestry(peer, denied) {
			t.Errorf("%s was accepted", name)
		}
	}
	_ = input.Close()
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if communicationLeadAncestry(peer, origin) {
		t.Fatal("exited child retained authority")
	}
}
