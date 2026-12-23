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
	r.NativeTeamFallback = true
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, want) {
		t.Fatalf("mixed lead launch arguments = %q, error %v", r.command().Args, err)
	}
	r.GoalPolicyV1 = true
	wantGoals := slices.Insert(slices.Clone(want), len(want)-3, "--goal-policy-v1")
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, wantGoals) {
		t.Fatalf("mixed lead goal arguments = %q, error %v", r.command().Args, err)
	}
	r.AllowPrimarySelection = true
	if r.validate() == nil {
		t.Fatal("Full lead goals admitted primary selection")
	}
	r.AllowPrimarySelection, r.GoalPolicyV1 = false, false
	r.NativeTeamFallback = false
	r.Name, r.SessionID = "", strings.Repeat("d", 32)
	r.ResumeCut = "1:2:1:3:1:4:3:8192:" + strings.Repeat("e", 64) + ":2:" + strings.Repeat("f", 32)
	want[8], want[9] = "--resume", r.SessionID
	want[12], want[13] = "--resume-cut", r.ResumeCut
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, want) {
		t.Fatalf("managed lead Resume arguments = %q, error %v", r.command().Args, err)
	}
	r.NativeTeamFallback = true
	if r.validate() == nil {
		t.Fatal("mixed lead Resume accepted a key-only cut")
	}
	keyOnlyCut := r.ResumeCut
	r.ResumeCut += ":" + strings.Repeat("a", 32) + ".1.2.3.4"
	want[13] = r.ResumeCut
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, want) {
		t.Fatalf("mixed lead Resume arguments = %q, error %v", r.command().Args, err)
	}
	r.GoalPolicyV1 = true
	wantGoals[8], wantGoals[9], wantGoals[12], wantGoals[13] = "--resume", r.SessionID, "--resume-cut", r.ResumeCut
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, wantGoals) {
		t.Fatalf("mixed lead goal Resume arguments = %q, error %v", r.command().Args, err)
	}
	r.NativeTeamFallback = false
	if r.validate() == nil {
		t.Fatal("key-only lead Resume accepted a mixed cut")
	}
	r.ResumeCut = keyOnlyCut
	wantGoals[13] = r.ResumeCut
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, wantGoals) {
		t.Fatalf("fixed gateway lead goal Resume arguments = %q, error %v", r.command().Args, err)
	}
	r.RecoveryOperation, r.RecoveryPredecessor = strings.Repeat("a", 32), strings.Repeat("b", 32)
	wantGoals[8], wantGoals[12] = "--recover-context-v1", "--recovery-cut"
	wantGoals = slices.Insert(wantGoals, 14, "--recovery-operation", r.RecoveryOperation,
		"--recovery-predecessor", r.RecoveryPredecessor)
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, wantGoals) {
		t.Fatalf("held lead recovery arguments = %q, error %v", r.command().Args, err)
	}
	r.RecoveryPredecessor = ""
	if r.validate() == nil {
		t.Fatal("accepted a recovery without the original incarnation")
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
	r.NativeTeamFallback = true
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, args) {
		t.Fatalf("mixed peer launch arguments = %q, error %v", r.command().Args, err)
	}
	r.GoalPolicyV1 = true
	if r.validate() == nil {
		t.Fatal("fresh Full peer accepted goal policy")
	}
	r.GoalPolicyV1 = false
	r.NativeTeamFallback = false
	r.Name, r.SessionID = "", strings.Repeat("c", 32)
	r.ResumeCut = "1:2:1:3:1:4:2:8192:" + strings.Repeat("d", 64) +
		":peer:1024:" + strings.Repeat("e", 64) + ":" + r.HostContextSHA256
	if err := r.validate(); err != nil || !IsPeerResumeCut(r.ResumeCut) {
		t.Fatalf("peer Resume rejected: %v", err)
	}
	r.NativeTeamFallback = true
	if r.validate() == nil {
		t.Fatal("mixed peer Resume accepted a key-only cut")
	}
	keyOnlyCut := r.ResumeCut
	r.ResumeCut += ":" + strings.Repeat("a", 32) + ".1.2.3.4"
	want = []string{"--resume", r.SessionID, "--config-sha256", r.ConfigDigest, "--resume-cut", r.ResumeCut,
		"--host-context-v1", r.HostContextSHA256, "--irc-control-v2"}
	args = r.command().Args
	if err := r.validate(); err != nil || !IsPeerResumeCut(r.ResumeCut) || !slices.Equal(args[len(args)-len(want):], want) {
		t.Fatalf("mixed peer Resume arguments = %q, error %v", args, err)
	}
	r.GoalPolicyV1 = true
	if r.validate() == nil {
		t.Fatal("resumed Full peer accepted goal policy")
	}
	r.GoalPolicyV1 = false
	r.NativeTeamFallback = false
	if r.validate() == nil {
		t.Fatal("key-only peer Resume accepted a mixed cut")
	}
	r.NativeTeamFallback = true
	r.HostContextSHA256 = strings.Repeat("f", 64)
	if r.validate() == nil {
		t.Fatal("peer Resume accepted a different startup context")
	}
	r.HostContextSHA256 = strings.Repeat("b", 64)
	r.ResumeCut += ":extra"
	if r.validate() == nil {
		t.Fatal("mixed peer Resume accepted an extra field")
	}
	r.ResumeCut = keyOnlyCut + ":" + strings.Repeat("a", 32) + ".01.2.3.4"
	if r.validate() == nil {
		t.Fatal("mixed peer Resume accepted a malformed auth revision")
	}
	r.NativeTeamFallback = false
	r.ResumeCut = keyOnlyCut
	r.RecoveryOperation, r.RecoveryPredecessor = strings.Repeat("a", 32), strings.Repeat("b", 32)
	want = []string{"--recover-context-v1", r.SessionID, "--config-sha256", r.ConfigDigest,
		"--recovery-cut", r.ResumeCut, "--recovery-operation", r.RecoveryOperation,
		"--recovery-predecessor", r.RecoveryPredecessor, "--host-context-v1", r.HostContextSHA256, "--irc-control-v2"}
	args = r.command().Args
	if err := r.validate(); err != nil || !slices.Equal(args[len(args)-len(want):], want) {
		t.Fatalf("held Startup recovery arguments = %q, error %v", args, err)
	}
	r.ResumeCut = strings.Replace(r.ResumeCut, ":peer:1024:", ":peer:8193:", 1)
	if r.validate() == nil {
		t.Fatal("peer Resume accepted an anchor outside the retained cut")
	}
}

func TestManagedDirectOwnerArgumentsAndResumeCut(t *testing.T) {
	r := makeRequest(t, "/bin/snajpagent")
	r.AuthDirectory = t.TempDir()
	r.Cgroup = "/user.slice/managed-fixture"
	r.ManagedNewV1, r.ConfigDigest = strings.Repeat("a", 64), strings.Repeat("b", 64)
	want := r.command().Args
	r.NativeDirect, r.PrimaryDaybreak = true, true
	if err := r.validate(); err != nil || !slices.Equal(r.command().Args, want) {
		t.Fatalf("direct Solo changed argv or refused: %v", err)
	}
	r.AllowPrimarySelection = true
	if r.validate() == nil {
		t.Fatal("fixed direct owner accepted primary selection")
	}
	r.AllowPrimarySelection, r.NativeDirect = false, false
	if r.validate() == nil {
		t.Fatal("Daybreak accepted on a gateway owner")
	}
	r.NativeDirect = true
	r.Name, r.SessionID = "", strings.Repeat("c", 32)
	r.ResumeCut = "1:2:1:3:1:4:3:8192:" + strings.Repeat("d", 64) + ":2:" + strings.Repeat("e", 32)
	if r.validate() == nil {
		t.Fatal("direct Solo accepted a key-only cut")
	}
	r.ResumeCut += ":" + strings.Repeat("f", 32) + ".1.2.3.4"
	if err := r.validate(); err != nil {
		t.Fatalf("direct Solo refused the enrollment cut: %v", err)
	}
	r.HostContextSHA256 = strings.Repeat("1", 64)
	r.HostTool, r.IRCControl = os.Stdin, os.Stdout
	if err := r.validate(); err != nil {
		t.Fatalf("direct Full refused the enrollment cut: %v", err)
	}
	r.NativeTeamFallback = true
	if r.validate() == nil {
		t.Fatal("direct Full accepted gateway fallback")
	}
}

func TestReleasedRecoveryResumeRequiresQualifiedFullShape(t *testing.T) {
	for _, peer := range []bool{false, true} {
		role := "lead"
		if peer {
			role = "startup"
		}
		t.Run(role, func(t *testing.T) {
			r := makeRequest(t, "/bin/snajpagent")
			r.AuthDirectory, r.Cgroup = t.TempDir(), "/user.slice/managed-fixture"
			r.Name, r.SessionID = "", strings.Repeat("a", 32)
			r.HostTool, r.IRCControl = os.Stdin, os.Stdout
			r.ConfigDigest, r.HostContextSHA256 = strings.Repeat("b", 64), strings.Repeat("c", 64)
			r.NativeTeamFallback, r.IRCStartupPeer, r.FixedPrimarySelection = true, peer, !peer
			r.ResumeCut = "1:2:1:3:1:4:3:8192:" + strings.Repeat("d", 64)
			if peer {
				r.ResumeCut += ":peer:1024:" + strings.Repeat("e", 64) + ":" + r.HostContextSHA256
			} else {
				r.ManagedNewV1 = strings.Repeat("f", 64)
				r.ResumeCut += ":2:" + strings.Repeat("e", 32)
			}
			r.ResumeCut += ":" + strings.Repeat("b", 32) + ".1.2.3.4"
			ordinary := r.command().Args
			r.ReleasedRecoveryPredecessor = strings.Repeat("c", 32)
			want := slices.Insert(slices.Clone(ordinary), 14, "--released-recovery-v1", r.ReleasedRecoveryPredecessor)
			if err := r.validate(); err != nil || !slices.Equal(r.command().Args, want) {
				t.Fatalf("checked Full Resume did not insert the exact argument after its cut: %v", err)
			}
			for name, change := range map[string]func(*Request){
				"fresh": func(bad *Request) { bad.SessionID, bad.ResumeCut, bad.Name = "", "", "fresh" },
				"first recovery": func(bad *Request) {
					bad.RecoveryOperation, bad.RecoveryPredecessor = strings.Repeat("d", 32), strings.Repeat("e", 32)
				},
				"direct":   func(bad *Request) { bad.NativeTeamFallback, bad.NativeDirect = false, true },
				"no prior": func(bad *Request) { bad.ReleasedRecoveryPredecessor = "malformed" },
				"no room":  func(bad *Request) { bad.IRCControl = nil },
			} {
				t.Run(name, func(t *testing.T) {
					bad := r
					change(&bad)
					if bad.validate() == nil {
						t.Fatal("ineligible launch accepted released recovery argv")
					}
				})
			}
		})
	}
}
