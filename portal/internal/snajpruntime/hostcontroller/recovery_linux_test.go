package hostcontroller

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestStartRecoveryRequiresExactSameBootAndRetirement(t *testing.T) {
	rawBoot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	bootID := strings.TrimSpace(string(rawBoot))
	for _, mode := range []string{"lost reply", "changed boot", "unretired", "denied", "crossed reply", "live socket"} {
		t.Run(mode, func(t *testing.T) {
			c, d, ref, boundary, socket := coldSocketFixture(t)
			old := boundary.Predecessor
			old.BootID = bootID
			if mode == "changed boot" {
				old.BootID = instance
			}
			expected := HostObservation{
				InvocationRef: InvocationRef{ref, bootID, strings.Repeat("2", 32), group},
				Outcome:       Running, MainPID: 42,
			}
			if mode == "live socket" {
				observeSocket(t, socket, 0o600)
			} else {
				abandonControlSocket(t, socket, 0o600)
			}
			original, err := os.Lstat(socket)
			if err != nil {
				t.Fatal(err)
			}
			var starts, observations int
			const helper = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture/bin/workspace-snajpagent-update-host"
			c.run = func(_ context.Context, selected string, args []string) ([]byte, int, error) {
				switch {
				case reflect.DeepEqual(args, []string{"start-update"}) && selected == helper:
					return []byte(`{"schema":2,"outcome":"update_ready"}`), 0, nil
				case reflect.DeepEqual(args, hostArgs("inspect-current", old.RequestRef, &old)) && selected == c.helper:
					observations++
					prior := HostObservation{InvocationRef: old, Outcome: Stopped}
					if mode == "unretired" {
						prior.Outcome, prior.MainPID = Running, 42
					}
					return wire(t, prior), 0, nil
				case reflect.DeepEqual(args, append(hostArgs("start-update", ref, &old),
					"--predecessor-request", old.RequestID, "--predecessor-digest", old.Digest)) && selected == helper:
					starts++
					if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("abandoned socket still present before issue: %v", err)
					}
					if mode == "lost reply" {
						return nil, 0, errors.New("reply lost")
					}
					reply := expected
					reply.BootID = instance
					return wire(t, reply), 0, nil
				case reflect.DeepEqual(args, hostArgs("inspect", ref, nil)) && selected == c.helper:
					return wire(t, expected), 0, nil
				default:
					t.Fatalf("unexpected helper call %q %v", selected, args)
					return nil, 1, nil
				}
			}
			bound, err := c.WithRecoveryHelper(helper)
			if err != nil || bound.CheckRecoveryHelper(t.Context()) != nil {
				t.Fatalf("qualified additive helper: %v", err)
			}
			bound, err = bound.WithUpdateHelper("/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-fixture/bin/workspace-snajpagent-update-host")
			if err != nil {
				t.Fatal(err)
			}
			bound, err = bound.WithStartAdmission(func(ctx context.Context) error {
				if mode == "denied" {
					return ErrIdentity
				}
				return ctx.Err()
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bound.StartRecovery(t.Context(), d, ref, old); err == nil {
				t.Fatalf("unexpected success for %s", mode)
			}
			if mode == "lost reply" || mode == "crossed reply" {
				got, err := bound.Inspect(t.Context(), ref)
				if err != nil || got != expected || starts != 1 || observations < 2 {
					t.Fatalf("reconcile exact once: starts=%d observations=%d err=%v", starts, observations, err)
				}
				return
			}
			current, err := os.Lstat(socket)
			if starts != 0 || err != nil || !os.SameFile(original, current) {
				t.Fatalf("refusal changed supervisor custody: starts=%d err=%v", starts, err)
			}
		})
	}
}
