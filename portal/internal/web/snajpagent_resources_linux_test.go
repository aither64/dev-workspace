package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

type resourceHistoryHost struct {
	*protectedHistoryHostFixture
	validations, hostReads, readyReads int
	inspect                            func(int, *hostcontroller.HostObservation) error
	validate                           func(int) error
}

func (h *resourceHistoryHost) ValidateRequest(d supervisor.Descriptor, ref hostcontroller.RequestRef) error {
	h.validations++
	if h.validate != nil {
		if err := h.validate(h.validations); err != nil {
			return err
		}
	}
	return h.snajpagentCompositionPeer.ValidateRequest(d, ref)
}

func (h *resourceHistoryHost) Inspect(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	h.hostReads++
	fresh, err := h.snajpagentCompositionPeer.Inspect(ctx, ref)
	if err == nil && h.inspect != nil {
		err = h.inspect(h.hostReads, &fresh)
	}
	return fresh, err
}

func (h *resourceHistoryHost) ObserveReady(ctx context.Context, d supervisor.Descriptor, fresh hostcontroller.HostObservation, path string,
	uid uint32,
) (supervisor.Observation, error) {
	h.readyReads++
	return h.snajpagentCompositionPeer.ObserveReady(ctx, d, fresh, path, uid)
}

type resourceFixture struct {
	*protectedHistoryFixture
	reader                snajpagentResourceReader
	release               func()
	lead                  sessionlaunch.LeadCustody
	host                  *resourceHistoryHost
	cgroup, tmp, varTmp   string
	mountRoot             string
	mounts                [2]string
	mountLookups          int
	connects, closes      int
	rechecks, admissions  int
	attached              bool
	allowHistory          bool
	peerErr, admissionErr error
	peers                 []<-chan error
}

func newResourceFixture(t *testing.T) *resourceFixture {
	t.Helper()
	history := newProtectedHistoryFixtureWithCommitment(t, false, false, true)
	lead, err := history.server.openProtectedHistoryLead(t.Context(), history.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(lead.release)
	t.Cleanup(release)
	host := &resourceHistoryHost{protectedHistoryHostFixture: history.host}
	reader := newSnajpagentResourceReader(host, history.config.SnajpagentHistory.HostStateRoot)
	reader.cgroupRoot = t.TempDir()
	f := &resourceFixture{
		protectedHistoryFixture: history, lead: lead.custody, host: host, reader: reader, release: release,
		cgroup: filepath.Join(reader.cgroupRoot, lead.custody.Running.ControlGroup),
		tmp:    filepath.Join(lead.custody.Spec.InstanceDirectory, "tmp"), varTmp: filepath.Join(lead.custody.Spec.InstanceDirectory, "var-tmp"),
	}
	for _, path := range []string{f.cgroup, f.tmp, f.varTmp} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{
		filepath.Join(f.cgroup, "cpu.stat"):       "usage_usec 246\n",
		filepath.Join(f.cgroup, "memory.current"): "9007199254740993\n",
		filepath.Join(f.cgroup, "pids.current"):   "13\n",
		filepath.Join(f.cgroup, "io.stat"):        "1:2 rbytes=8 wbytes=0 rios=1 wios=0\n1:3 wbytes=2 rios=2 wios=0\n",
		filepath.Join(f.tmp, "input"):             "abc",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(f.tmp, "input"), filepath.Join(f.varTmp, "same")); err != nil {
		t.Fatal(err)
	}
	// A directory alias supplies the same inodes without a privileged mount.
	f.mountRoot = filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(lead.custody.Spec.InstanceDirectory, f.mountRoot); err != nil {
		t.Fatal(err)
	}
	f.mounts = [2]string{filepath.Join(f.mountRoot, "tmp"), filepath.Join(f.mountRoot, "var-tmp")}
	f.reader.scratchMounts = func(pid int32) [2]string {
		f.mountLookups++
		if pid != f.lead.Owner.PID {
			t.Fatalf("scratch proof derived from PID %d instead of original writer %d", pid, f.lead.Owner.PID)
		}
		return f.mounts
	}
	f.reader.connectOwner = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (func(context.Context) error, func(), error) {
		f.connects++
		if dotdir != filepath.Join(f.lead.Spec.InstanceDirectory, "members", "lead", "dotdir") ||
			executable != filepath.Join(f.lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent") ||
			owner != f.lead.Owner || group != f.lead.Running.ControlGroup {
			return nil, nil, errors.New("owner attestation was redirected")
		}
		attached := f.attached
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.hello(owner.SessionID, owner.InstanceID); err != nil {
				return err
			}
			// A busy writer can send a state spontaneously. The caller may
			// already have finished after the hello. Still check that it sent
			// no further frames, even if the state write raced with close.
			if !attached {
				if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
					"seq": 123, "end": 4096, "sha256": snajpagentHistoryTestDigest, "schema": 4, "active": true,
					"provider": "gateway", "model": "fixture", "effort": "high", "service_tier": "",
				}}); err != nil && !errors.Is(err, unix.EPIPE) && !errors.Is(err, unix.ECONNRESET) {
					return err
				}
				var unexpected [1]byte
				n, err := w.conn.Read(unexpected[:])
				if n == 0 && (errors.Is(err, io.EOF) || errors.Is(err, unix.ECONNRESET)) {
					return nil
				}
				return fmt.Errorf("busy owner received another frame: %d bytes, %v", n, err)
			}
			return w.closed()
		})
		f.peers = append(f.peers, done)
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		if err != nil {
			return nil, nil, err
		}
		return func(ctx context.Context) error {
			f.rechecks++
			return errors.Join(ctx.Err(), f.peerErr)
		}, func() { f.closes++; _ = client.Close() }, nil
	}
	t.Cleanup(func() {
		for _, peer := range f.peers {
			awaitInitialInputPeer(t, peer)
		}
		if f.connects != f.closes || (!f.allowHistory && (f.opens.Load() != 0 || f.reads.Load() != 0)) ||
			history.host.started != 1 || history.host.workersStarted != 1 {
			t.Error("resource read added a launch or transcript effect, or leaked a peer")
		}
	})
	return f
}

func (f *resourceFixture) admit(ctx context.Context) error {
	f.admissions++
	return errors.Join(ctx.Err(), f.admissionErr)
}

func TestSnajpagentResourcesRunningUsesOriginalInvocation(t *testing.T) {
	for _, name := range []string{"active", "classic-attached"} {
		t.Run(name, func(t *testing.T) {
			f := newResourceFixture(t)
			f.attached = name == "classic-attached"
			got, err := f.reader.observe(t.Context(), f.lead, f.admit, nil, false)
			if err != nil || got.historical {
				t.Fatalf("running observation = %+v, %v", got.sample.values, err)
			}
			values := got.sample.values
			complete := func(value uint64) snajpruntime.Measurement {
				return snajpruntime.Measurement{Value: value, State: snajpruntime.MeasurementComplete}
			}
			if values.ObservedAt.IsZero() || values.CPUUsageUsec != complete(246) || values.MemoryBytes != complete(9007199254740993) ||
				values.PIDs != complete(13) || values.IO.ReadBytes != (snajpruntime.Measurement{Value: 8, State: snajpruntime.MeasurementPartial}) ||
				values.IO.ReadOperations != complete(3) || values.IO.WriteOperations != complete(0) ||
				values.IO.WriteBytes != complete(2) || values.Scratch.LogicalBytes != complete(3) ||
				values.Scratch.AllocatedBytes.State != snajpruntime.MeasurementComplete {
				t.Fatalf("counter and scratch values = %+v", values)
			}
			if f.host.validations != 2 || f.host.hostReads != 2 || f.host.readyReads != 2 || f.host.inspections.Load() != 2 ||
				f.connects != 1 || f.rechecks != 1 || f.admissions != 3 || f.mountLookups != 1 {
				t.Fatal("running read used unexpected host, owner or admission work")
			}
		})
	}
}

func TestSnajpagentResourcesStoppedOnlyReturnsExactPreviousSample(t *testing.T) {
	f := newResourceFixture(t)
	before, err := f.reader.observe(t.Context(), f.lead, f.admit, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	// Model an exact stopped request after a successor reuses its path names.
	for _, path := range []string{f.cgroup, f.tmp, f.varTmp} {
		if err := os.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.host.inspect = func(_ int, seen *hostcontroller.HostObservation) error {
		seen.Outcome, seen.MainPID = hostcontroller.Stopped, 0
		return nil
	}
	foreign := before.sample
	foreign.source.owner.StartTicks++
	requireNoRetainedReadyOpens(t, []string{f.cgroup, f.tmp, f.varTmp}, func() {
		for _, tc := range []struct {
			name  string
			prior *snajpagentResourceSample
			grant error
			ok    bool
		}{
			{name: "cold"},
			{name: "different-prior-owner", prior: &foreign},
			{name: "same", prior: &before.sample, ok: true},
			{name: "withdrawn", prior: &before.sample, grant: sessionlaunch.ErrHeld},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f.admissionErr = tc.grant
				got, err := f.reader.observe(t.Context(), f.lead, f.admit, tc.prior, false)
				if tc.ok {
					if err != nil || !got.historical || got.sample != before.sample {
						t.Fatalf("stopped historical = %+v, %v", got.sample.values, err)
					}
				} else if !errors.Is(err, sessionlaunch.ErrHeld) || got != (snajpagentResourceObservation{}) {
					t.Fatalf("unavailable stopped observation was published: %v", err)
				}
			})
		}
	})
	if f.host.validations != 5 || f.host.hostReads != 5 || f.host.readyReads != 2 || f.host.inspections.Load() != 2 ||
		f.connects != 1 || f.rechecks != 1 || f.mountLookups != 1 {
		t.Fatal("stopped read did running work")
	}
}

func TestSnajpagentResourcesDiscardsChangedOrInterruptedSample(t *testing.T) {
	for _, name := range []string{"changed-descriptor", "changed-request", "changed-boot", "changed-invocation", "changed-group",
		"changed-main-pid", "changed-worker", "changed-live-peer", "changed-scratch", "changed-cgroup", "missing-scratch",
		"timeout", "cancelled", "stopped-during-walk", "withdrawn-after-walk"} {
		t.Run(name, func(t *testing.T) {
			f := newResourceFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if name == "missing-scratch" {
				if err := os.RemoveAll(f.varTmp); err != nil {
					t.Fatal(err)
				}
			}
			f.host.validate = func(n int) error {
				if n == 2 && name == "changed-descriptor" {
					return errors.New("descriptor changed")
				}
				return nil
			}
			f.host.inspect = func(n int, seen *hostcontroller.HostObservation) error {
				if n != 2 {
					return nil
				}
				switch name {
				case "changed-request":
					seen.Digest = planDigest("foreign request")
				case "changed-boot":
					seen.BootID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
				case "changed-invocation":
					seen.InvocationID = "11111111111111111111111111111111"
				case "changed-group":
					seen.ControlGroup += "-foreign"
				case "changed-main-pid":
					seen.MainPID++
				case "changed-worker":
					f.host.replaced.Store(true)
				case "changed-live-peer":
					f.peerErr = sessionview.ErrIdentity
				case "changed-scratch", "changed-cgroup":
					path := f.varTmp
					if name == "changed-cgroup" {
						path = f.cgroup
					}
					if err := os.Rename(path, path+".old"); err != nil {
						return err
					}
					return os.Mkdir(path, 0700)
				case "timeout":
					return context.DeadlineExceeded
				case "cancelled":
					cancel()
				case "stopped-during-walk":
					seen.Outcome, seen.MainPID = hostcontroller.Stopped, 0
				case "withdrawn-after-walk":
					f.admissionErr = sessionlaunch.ErrHeld
				default:
					return fmt.Errorf("unexpected second inspection for %s", name)
				}
				return nil
			}
			got, err := f.reader.observe(ctx, f.lead, f.admit, nil, false)
			if !errors.Is(err, sessionlaunch.ErrHeld) || got != (snajpagentResourceObservation{}) {
				t.Fatalf("changed observation was published: %+v, %v", got.sample.values, err)
			}
			if name != "missing-scratch" && f.host.validations != 2 {
				t.Fatal("did not reach post-walk validation")
			}
		})
	}
}

func TestSnajpagentResourcesHoldsScratchSubstitutedBeforeRead(t *testing.T) {
	f := newResourceFixture(t)
	for i, root := range []string{f.tmp, f.varTmp} {
		// The disposable original directories stand in for the inodes
		// held by the unchanged invocation's existing bind mounts.
		f.mounts[i] = root + ".mounted"
		if err := os.Rename(root, f.mounts[i]); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.reader.observe(t.Context(), f.lead, f.admit, nil, false)
	if !errors.Is(err, sessionlaunch.ErrHeld) || got != (snajpagentResourceObservation{}) {
		t.Fatalf("stable replacement published scratch %+v, error %v", got.sample.values.Scratch, err)
	}
	if f.host.hostReads != 1 || f.rechecks != 0 {
		t.Fatal("mismatched mount entered sampling")
	}
}

func TestSnajpagentResourcesHoldsUnverifiableScratchWithPriorSample(t *testing.T) {
	for _, name := range []string{"mount-disappeared", "mount-denied", "mount-changed-after-walk", "symlink-leaf"} {
		t.Run(name, func(t *testing.T) {
			f := newResourceFixture(t)
			before, err := f.reader.observe(t.Context(), f.lead, f.admit, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "mount-disappeared":
				if err := os.Remove(f.mountRoot); err != nil {
					t.Fatal(err)
				}
			case "mount-denied":
				parent := filepath.Dir(f.mountRoot)
				if err := os.Chmod(parent, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(parent, 0700); err != nil {
						t.Error(err)
					}
				})
			case "mount-changed-after-walk":
				foreign := t.TempDir()
				for _, branch := range []string{"tmp", "var-tmp"} {
					if err := os.Mkdir(filepath.Join(foreign, branch), 0700); err != nil {
						t.Fatal(err)
					}
				}
				f.host.inspect = func(n int, _ *hostcontroller.HostObservation) error {
					if n != 4 {
						return nil
					}
					if err := os.Remove(f.mountRoot); err != nil {
						return err
					}
					return os.Symlink(foreign, f.mountRoot)
				}
			case "symlink-leaf":
				f.mounts[1] = filepath.Join(t.TempDir(), "tmp")
				if err := os.Symlink(f.varTmp, f.mounts[1]); err != nil {
					t.Fatal(err)
				}
			}

			got, err := f.reader.observe(t.Context(), f.lead, f.admit, &before.sample, false)
			if !errors.Is(err, sessionlaunch.ErrHeld) || got != (snajpagentResourceObservation{}) {
				t.Fatalf("unverifiable mount published current or stale scratch %+v, error %v", got.sample.values.Scratch, err)
			}
			reads := 3
			if name == "mount-changed-after-walk" {
				reads++
			}
			if f.host.hostReads != reads {
				t.Fatalf("host reads %d, want %d", f.host.hostReads, reads)
			}
		})
	}
}
