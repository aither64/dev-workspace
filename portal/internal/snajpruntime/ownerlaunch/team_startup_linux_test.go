//go:build linux

package ownerlaunch

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestManagedIRCLeadArgumentsForNewAndResume(t *testing.T) {
	r := makeRequest(t, "/bin/snajpagent")
	r.AuthDirectory = t.TempDir()
	r.Cgroup = "/user.slice/managed-fixture"
	r.ManagedNewV1 = strings.Repeat("a", 64)
	r.ConfigDigest = strings.Repeat("b", 64)
	r.HostContextSHA256 = strings.Repeat("c", 64)
	r.HostTool, r.IRCControl = os.Stdin, os.Stdout
	want := []string{r.Executable, "--internal-managed-new-v1", "--dotdir", r.Dotdir,
		"--config", r.ConfigPath, "--auth-dir", r.AuthDirectory, "--name", r.Name,
		"--config-sha256", r.ConfigDigest, "--initial-sha256", r.ManagedNewV1,
		"--host-context-v1", r.HostContextSHA256, "--irc-control-v2"}
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, want) {
		t.Fatalf("managed lead launch arguments = %q, error %v", r.command().Args, err)
	}
	r.Name, r.SessionID = "", strings.Repeat("d", 32)
	r.ResumeCut = "1:2:1:3:1:4:3:8192:" + strings.Repeat("e", 64) + ":2:" + strings.Repeat("f", 32)
	want[8], want[9] = "--resume", r.SessionID
	want[12], want[13] = "--resume-cut", r.ResumeCut
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, want) {
		t.Fatalf("managed lead Resume arguments = %q, error %v", r.command().Args, err)
	}
}

func TestManagedIRCPeerStartupArgumentsAndResumeCut(t *testing.T) {
	r := makeRequest(t, "/bin/snajpagent")
	r.AuthDirectory = t.TempDir()
	r.Cgroup = "/user.slice/managed-fixture"
	r.ConfigDigest = strings.Repeat("a", 64)
	r.HostContextSHA256 = strings.Repeat("b", 64)
	r.HostTool, r.IRCControl = os.Stdin, os.Stdout
	r.IRCStartupPeer = true
	if err := r.validate(); err != nil {
		t.Fatal(err)
	}
	want := []string{"--name", r.Name, "--config-sha256", r.ConfigDigest, "--peer",
		"--host-context-v1", r.HostContextSHA256, "--irc-control-v2"}
	args := r.command().Args
	if !slices.Equal(args[len(args)-len(want):], want) {
		t.Fatalf("managed peer arguments = %q", args)
	}
	r.Name, r.SessionID = "", strings.Repeat("c", 32)
	r.ResumeCut = "1:2:1:3:1:4:2:8192:" + strings.Repeat("d", 64) +
		":peer:1024:" + strings.Repeat("e", 64) + ":" + r.HostContextSHA256
	if err := r.validate(); err != nil || !IsPeerResumeCut(r.ResumeCut) {
		t.Fatalf("peer Resume rejected: %v", err)
	}
	r.HostContextSHA256 = strings.Repeat("f", 64)
	if r.validate() == nil {
		t.Fatal("peer Resume accepted a different startup context")
	}
	r.HostContextSHA256 = strings.Repeat("b", 64)
	r.ResumeCut = strings.Replace(r.ResumeCut, ":peer:1024:", ":peer:8193:", 1)
	if r.validate() == nil {
		t.Fatal("peer Resume accepted an anchor outside the retained cut")
	}
}
