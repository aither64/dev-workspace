//go:build linux

package ownerlaunch

import (
	"os"
	"slices"
	"strings"
	"testing"
)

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
