//go:build linux

package ownerlaunch

import (
	"bytes"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestForkRolePayloadAndDescriptors(t *testing.T) {
	seed := ForkRoleSeed{Address: "lead", Child: strings.Repeat("1", 32), Source: strings.Repeat("2", 32),
		Watermark: ForkWatermark{Sequence: 4, End: 300, SHA256: strings.Repeat("a", 64)},
		Operation: strings.Repeat("3", 32), Rows: []ForkRoleRow{{"user", "ordinary"}, {"user", "steered"}, {"assistant", "reply"}}}
	for _, kind := range []string{"solo", "solo-direct-irc", "full-lead", "full-peer"} {
		t.Run(kind, func(t *testing.T) {
			seed := seed
			if kind == "full-peer" {
				seed.Address, seed.Rows, seed.Watermark.Sequence = "implementer0", []ForkRoleRow{}, 1
			}
			payload, ref, err := seed.Encode()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := VerifyForkRoleSeed(payload, ref)
			if err != nil || !slices.Equal(decoded.Rows, seed.Rows) || !bytes.HasPrefix(payload, []byte(`{"version":3,`)) {
				t.Fatalf("seed validation: %v", err)
			}
			for _, tamper := range []ForkRoleRef{{}, {Address: "other", Child: ref.Child, Source: ref.Source,
				Operation: ref.Operation, Watermark: ref.Watermark, Bytes: ref.Bytes, SHA256: ref.SHA256}} {
				if _, err := VerifyForkRoleSeed(payload, tamper); err == nil {
					t.Fatal("foreign reference accepted")
				}
			}
			wrong := append(bytes.Clone(payload), '\n')
			if _, err := VerifyForkRoleSeed(wrong, ref); err == nil {
				t.Fatal("trailing newline accepted")
			}

			req := makeRequest(t, "/bin/snajpagent")
			req.AuthDirectory, req.Cgroup = t.TempDir(), "/system.slice/managed.fixture"
			req.ConfigDigest, req.ManagedNewV1 = strings.Repeat("b", 64), ref.SHA256
			req.ForkRole, req.ForkRolePayload = ref, payload
			ready := forkTestFile(t)
			want := []*os.File{ready}
			wantArgs := []string{"--fork-sha256", ref.SHA256, "--fork-address", ref.Address}
			switch kind {
			case "solo-direct-irc":
				req.NativeDirect, req.IRCControl = true, forkTestFile(t)
				want = append(want, nil, req.IRCControl)
				wantArgs = append(wantArgs, "--irc-control-v1")
			case "full-lead", "full-peer":
				req.HostTool, req.IRCControl = forkTestFile(t), forkTestFile(t)
				req.HostContextSHA256, req.NativeTeamFallback = strings.Repeat("c", 64), true
				want = append(want, req.HostTool, req.IRCControl)
				if kind == "full-lead" {
					req.FixedPrimarySelection = true
					wantArgs = append(wantArgs, "--allow-fixed-primary-selection")
				} else {
					req.IRCStartupPeer, req.ManagedNewV1 = true, ""
				}
				wantArgs = append(wantArgs, "--host-context-v1", req.HostContextSHA256, "--irc-control-v2")
			}
			if err := req.validate(); err != nil {
				t.Fatal(err)
			}
			args := req.command().Args
			if !slices.Equal(args[len(args)-len(wantArgs):], wantArgs) || slices.Contains(args, "--peer") {
				t.Fatalf("unexpected role Fork argv: %q", args)
			}
			files, memfd, err := req.managedFiles(ready)
			if err != nil {
				t.Fatal(err)
			}
			defer memfd.Close()
			if !slices.Equal(files, append(want, memfd)) {
				t.Fatal("role payload displaced an existing descriptor")
			}
			got, err := io.ReadAll(memfd)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("wrong sealed role content: %v", err)
			}
			seals, err := unix.FcntlInt(memfd.Fd(), unix.F_GET_SEALS, 0)
			if err != nil || seals != unix.F_SEAL_WRITE|unix.F_SEAL_GROW|unix.F_SEAL_SHRINK|unix.F_SEAL_SEAL {
				t.Fatalf("unexpected role seals %#x: %v", seals, err)
			}
			if kind == "solo-direct-irc" {
				for _, invalidate := range []func(*Request){
					func(r *Request) { r.NativeDirect = false },
					func(r *Request) { r.IRCStartupPeer = true },
					func(r *Request) { r.HostTool = forkTestFile(t) },
					func(r *Request) { r.HostContextSHA256 = strings.Repeat("d", 64) },
					func(r *Request) { r.SessionID, r.Name = ref.Child, "" },
				} {
					wrong := req
					invalidate(&wrong)
					if wrong.validate() == nil {
						t.Fatal("foreign launch mode accepted with Solo IRC v1")
					}
				}
			}
			req.AllowPrimarySelection = true
			if req.validate() == nil {
				t.Fatal("unqualified primary selection accepted")
			}
		})
	}
	for name, invalidate := range map[string]func(*ForkRoleSeed){
		"no lead rows": func(s *ForkRoleSeed) { s.Rows = []ForkRoleRow{} },
		"null rows":    func(s *ForkRoleSeed) { s.Address, s.Rows = "implementer0", nil },
		"tool row":     func(s *ForkRoleSeed) { s.Rows[0].Role = "tool" },
		"NUL":          func(s *ForkRoleSeed) { s.Rows[0].Text = "hidden\x00tail" },
		"too long":     func(s *ForkRoleSeed) { s.Rows[0].Text = strings.Repeat("x", 16<<10+1) },
		"same source":  func(s *ForkRoleSeed) { s.Child = s.Source },
	} {
		t.Run(name, func(t *testing.T) {
			changed := seed
			changed.Rows = slices.Clone(seed.Rows)
			invalidate(&changed)
			if _, err := changed.Ref(); err == nil {
				t.Fatal("invalid role seed accepted")
			}
		})
	}
}

func forkTestFile(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "descriptor-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}
