package hostcontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRecoveryAssistance(t *testing.T) {
	const childMode = "DEV_WORKSPACE_TEST_RECOVERY_ASSISTANCE"
	ready := []byte("{\"schema\":2,\"outcome\":\"update_ready\"}\n")
	issue := []string{"start-update", "--instance", "test-instance", "--request", "test-request",
		"--digest", "test-digest", "--boot-id", "test-boot", "--invocation-id", "test-invocation",
		"--predecessor-request", "test-old-request", "--predecessor-digest", "test-old-digest"}
	if mode := os.Getenv(childMode); mode != "" {
		a, err := OpenRecoveryAssistance(os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		if mode != "wrong uid" {
			// The subprocess test is unprivileged. Match its real parent's
			// kernel UID without running or authorizing any host helper.
			a.uid = uint32(os.Getuid())
		}
		c, err := (&Controller{
			run: func(_ context.Context, _ string, _ []string) ([]byte, int, error) {
				t.Fatal("assisted call fell back to the installed runner")
				return nil, 0, nil
			},
		}).WithAssistedRecoveryHelper("/nix/store/00000000000000000000000000000000-fixture/bin/workspace-snajpagent-update-host", a)
		if err != nil {
			t.Fatal(err)
		}
		if mode == "wrong uid" || mode == "truncated" {
			if err := c.CheckRecoveryHelper(t.Context()); !errors.Is(err, ErrUnavailable) {
				t.Fatal(err)
			}
			return
		}
		for range 2 {
			if err := c.CheckRecoveryHelper(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		output, code, err := c.runRecoveryHelper(ctx, issue)
		if mode == "lost reply" {
			if !errors.Is(err, ErrUnavailable) {
				t.Fatal(err)
			}
		} else if err != nil || code != 1 || string(output) != "unchanged stdout\n" {
			t.Fatalf("changed helper result: %q, %d, %v", output, code, err)
		}
		if _, _, err := c.runRecoveryHelper(ctx, issue); !errors.Is(err, ErrUnavailable) {
			t.Fatal("repeated the issue exchange")
		}
		return
	}

	for _, mode := range []string{"unchanged result", "lost reply", "wrong uid", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "wrong uid" && os.Getuid() == 0 {
				t.Skip("unprivileged parent required for the crossed UID case")
			}
			fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			parent := os.NewFile(uintptr(fds[0]), "test administrator")
			child := os.NewFile(uintptr(fds[1]), "test recovery caller")
			defer parent.Close()
			defer child.Close()
			if err := unix.SetsockoptInt(fds[0], unix.SOL_SOCKET, unix.SO_PASSCRED, 1); err != nil {
				t.Fatal(err)
			}
			channel, err := net.FileConn(parent)
			if err != nil {
				t.Fatal(err)
			}
			parent.Close()
			conn := channel.(*net.UnixConn)
			defer conn.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRecoveryAssistance$")
			cmd.Env = append(os.Environ(), childMode+"="+mode)
			cmd.Stdin = child
			var log bytes.Buffer
			cmd.Stdout, cmd.Stderr = &log, &log
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			child.Close()
			defer func() {
				if err := cmd.Wait(); err != nil {
					t.Errorf("caller failed: %v\n%s", err, &log)
				}
			}()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			readRequest := func(want []string) {
				t.Helper()
				packet, ancillary := make([]byte, replyLimit), make([]byte, unix.CmsgSpace(unix.SizeofUcred))
				n, size, flags, _, err := conn.ReadMsgUnix(packet, ancillary)
				encoded, encodeErr := json.Marshal(want)
				if err != nil || encodeErr != nil || !bytes.Equal(packet[:n], encoded) ||
					!validRecoveryAdministrator(ancillary[:size], flags, cmd.Process.Pid, uint32(os.Getuid())) {
					t.Fatalf("invalid request %q, %v", packet[:n], err)
				}
			}
			writeReply := func(reply []byte) {
				t.Helper()
				if _, err := conn.Write(reply); err != nil {
					t.Fatal(err)
				}
			}
			readRequest([]string{"start-update"})
			if mode == "truncated" {
				writeReply(make([]byte, replyLimit+2))
				return
			}
			writeReply(append([]byte{0}, ready...))
			if mode == "wrong uid" {
				return
			}
			readRequest([]string{"start-update"})
			writeReply(append([]byte{0}, ready...))
			readRequest(issue)
			if mode == "lost reply" {
				conn.Close()
				return
			}
			writeReply(append([]byte{1}, "unchanged stdout\n"...))
		})
	}
}
