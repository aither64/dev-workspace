//go:build linux

package sessionlifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

type custodyStub func(context.Context, sessionlaunch.CreationRef, session.BackendBinding, sessionlaunch.ReadAdmission) (sessionlaunch.LeadCustody, error)

func (f custodyStub) OpenLead(ctx context.Context, ref sessionlaunch.CreationRef, binding session.BackendBinding,
	admit sessionlaunch.ReadAdmission,
) (sessionlaunch.LeadCustody, error) {
	return f(ctx, ref, binding, admit)
}

type archiveHost struct {
	*fakeHost
	onStop func(hostcontroller.InvocationRef)
}

func (h archiveHost) Stop(ctx context.Context, ref hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	if h.onStop != nil {
		h.onStop(ref)
	}
	return h.fakeHost.Stop(ctx, ref)
}

type archiveFixture struct {
	request ArchiveRequest
	owner   ArchiveOwnership
	lead    custodyStub
	host    *fakeHost
	target  StopTarget
	path    string
	admit   ArchiveAdmission
}

func makeArchiveFixture(t *testing.T) archiveFixture {
	t.Helper()
	retained, _, host := drainFixture(t)
	workspace := t.TempDir()
	retained.Binding.Workspace = workspace
	retained.Descriptor.Workspace = workspace
	host.descriptor = retained.Descriptor
	target, err := retained.Target()
	if err != nil {
		t.Fatal(err)
	}
	request := ArchiveRequest{
		OperationID: strings.Repeat("a", 64), Mode: "archived",
		Creation: sessionlaunch.CreationRef{Session: target.Session, ReceiptID: retained.Binding.CreationReceiptID,
			LeadIncarnation: retained.Binding.Conversations[0].Incarnation, HostInstanceID: retained.Invocation.InstanceID,
			HostRequestID: retained.Invocation.RequestID},
	}
	owner := ArchiveOwnership{Binding: retained.Binding, Current: retained.Invocation,
		AdmitLeadRead: func(_ context.Context, ref sessionlaunch.CreationRef) error {
			if ref != request.Creation {
				return ErrHeld
			}
			return nil
		}}
	lead := custodyStub(func(ctx context.Context, ref sessionlaunch.CreationRef, binding session.BackendBinding,
		admit sessionlaunch.ReadAdmission,
	) (sessionlaunch.LeadCustody, error) {
		if err := admit(ctx, ref); err != nil {
			return sessionlaunch.LeadCustody{}, err
		}
		return sessionlaunch.LeadCustody{Spec: sessionlaunch.Spec{Descriptor: retained.Descriptor},
			Phase: sessionlaunch.InputProved, Binding: binding, Host: retained.Invocation.RequestRef,
			Running: hostcontroller.HostObservation{InvocationRef: retained.Invocation, Outcome: hostcontroller.Running, MainPID: 42}}, nil
	})
	directory := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, target.Session.Slug+".archive.json")
	admit := func(_ context.Context, got ArchiveRequest) (ArchiveOwnership, error) {
		if got != request {
			return ArchiveOwnership{}, ErrHeld
		}
		return owner, nil
	}
	return archiveFixture{request: request, owner: owner, lead: lead, host: host, target: target, path: path, admit: admit}
}

func (f archiveFixture) read(t *testing.T, drained bool) archiveDrainJournal {
	t.Helper()
	journal, err := readArchiveDrainJournal(f.path)
	if err != nil || journal.Target != f.target || journal.OperationID != f.request.OperationID ||
		journal.Phase != "prepared" || (journal.Drained != nil) != drained || (drained && *journal.Drained != f.target) {
		t.Fatalf("archive journal = %+v, %v", journal, err)
	}
	return journal
}

func (f archiveFixture) expectPending(t *testing.T) {
	t.Helper()
	ref := f.request.Creation.Session
	if pending, err := session.PendingLifecycle(ref.Workspace, ref.Slug); err != nil || pending != "archive" {
		t.Fatalf("existing pending lifecycle fence = %q, %v", pending, err)
	}
	progress, err := session.PendingLifecycleProgress(ref.Workspace, ref.Slug)
	if err != nil || progress == nil || progress.JournalID != f.request.OperationID || progress.Phase != "prepared" {
		t.Fatalf("archive progress = %+v, %v", progress, err)
	}
}

func TestArchiveDrainRetainsExactAcknowledgementUnderExistingLocks(t *testing.T) {
	fixture := makeArchiveFixture(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	transitionPath := filepath.Join(root, "transition.lock")
	transition, err := os.OpenFile(transitionPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	slug := fixture.target.Session.Slug
	creation, err := session.LockCreation(root, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer creation.Close()
	runtime, err := session.LockRuntimeExclusive(root, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	admit := func(ctx context.Context, request ArchiveRequest) (ArchiveOwnership, error) {
		for _, name := range []string{"transition.lock", slug + ".creation.lock", slug + ".lock"} {
			probe, err := os.OpenFile(filepath.Join(root, name), os.O_RDWR, 0)
			if err != nil {
				return ArchiveOwnership{}, err
			}
			err = unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB)
			probe.Close()
			if !errors.Is(err, unix.EWOULDBLOCK) {
				return ArchiveOwnership{}, fmt.Errorf("ownership not held for %s", name)
			}
		}
		return fixture.admit(ctx, request)
	}
	controller := Controller{Host: archiveHost{fakeHost: fixture.host, onStop: func(ref hostcontroller.InvocationRef) {
		if ref != fixture.target.Invocation {
			t.Fatalf("wrong issued invocation %+v", ref)
		}
		fixture.read(t, false)
		fixture.expectPending(t)
	}}}
	proof, err := controller.DrainArchive(t.Context(), fixture.request, admit, fixture.lead)
	if err != nil || proof.Target() != fixture.target {
		t.Fatalf("archive drain = %+v, %v", proof, err)
	}
	fixture.read(t, true)
	fixture.expectPending(t)
	replay, err := (Controller{Host: fixture.host}).DrainArchive(t.Context(), fixture.request, admit, fixture.lead)
	if err != nil || replay != proof {
		t.Fatalf("repeat acknowledged drain = %+v, %v", replay, err)
	}
	checkCalls(t, fixture.host, "validate", "stop")
	if _, err := os.Lstat(strings.TrimSuffix(fixture.path, ".archive.json") + ".archive-cleanup.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("drain created a cleanup sidecar: %v", err)
	}
}

func TestArchiveDrainReopensAfterInterruptedPublication(t *testing.T) {
	for _, cut := range []struct {
		name          string
		interruptAck  bool
		passedPublish bool
	}{
		{"intent not published", false, false},
		{"intent published before host call", false, true},
		{"host stopped before ack publication", true, false},
		{"ack published before caller confirmation", true, true},
	} {
		t.Run(cut.name, func(t *testing.T) {
			f := makeArchiveFixture(t)
			c := Controller{Host: f.host}
			lost := errors.New("fixture interruption")
			persist := func(path string, journal archiveDrainJournal, first bool) error {
				if first == cut.interruptAck {
					return writeArchiveDrainJournal(path, journal, first)
				}
				if cut.passedPublish {
					if err := writeArchiveDrainJournal(path, journal, first); err != nil {
						return err
					}
				}
				return lost
			}
			if proof, err := c.drainArchive(t.Context(), f.request, f.admit, f.lead, persist); !errors.Is(err, lost) || proof != (DrainProof{}) {
				t.Fatalf("interrupted call = %+v, %v", proof, err)
			}
			if cut.interruptAck {
				checkCalls(t, f.host, "validate", "stop")
				f.read(t, cut.passedPublish)
			} else {
				checkCalls(t, f.host)
				if cut.passedPublish {
					f.read(t, false)
				} else if _, err := os.Lstat(f.path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("intent appeared before publish: %v", err)
				}
			}
			f.host.calls = nil
			proof, err := (Controller{Host: f.host}).DrainArchive(t.Context(), f.request, f.admit, f.lead)
			if err != nil || proof.Target() != f.target {
				t.Fatalf("cold replay = %+v, %v", proof, err)
			}
			f.read(t, true)
			if cut.interruptAck && cut.passedPublish {
				checkCalls(t, f.host)
			} else {
				checkCalls(t, f.host, "validate", "stop")
			}
		})
	}
}

func TestArchiveDrainLostReplyNeverTouchesSuccessor(t *testing.T) {
	f := makeArchiveFixture(t)
	c := Controller{Host: f.host}
	f.host.failure = hostcontroller.ErrUnavailable
	if _, err := c.DrainArchive(t.Context(), f.request, f.admit, f.lead); !errors.Is(err, hostcontroller.ErrUnavailable) {
		t.Fatalf("lost native stop reply = %v", err)
	}
	f.read(t, false)
	baseline, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.host.failure = nil
	f.host.calls = nil
	// The fake retains a stopped reply for the original invocation while a
	// successor now owns the same session and stable member binding.
	successor := f.owner
	successor.Current.RequestID = "0c665334-5e1e-4e15-ab71-81222be8e2a2"
	successor.Current.InvocationID = strings.Repeat("f", 32)
	admit := func(context.Context, ArchiveRequest) (ArchiveOwnership, error) { return successor, nil }
	if _, err := c.DrainArchive(t.Context(), f.request, admit, f.lead); !errors.Is(err, ErrHeld) {
		t.Fatalf("successor failed to hold original journal: %v", err)
	}
	other := f.request
	other.OperationID = strings.Repeat("b", 64)
	if _, err := c.DrainArchive(t.Context(), other, f.admit, f.lead); !errors.Is(err, ErrHeld) {
		t.Fatalf("different operation adopted issued stop: %v", err)
	}
	checkCalls(t, f.host)
	if after, err := os.ReadFile(f.path); err != nil || !bytes.Equal(baseline, after) {
		t.Fatalf("held replay changed journal: %v", err)
	}
	proof, err := c.DrainArchive(t.Context(), f.request, f.admit, f.lead)
	if err != nil || proof.Target() != f.target {
		t.Fatalf("exact lost-reply replay = %+v, %v", proof, err)
	}
	checkCalls(t, f.host, "validate", "stop")
	f.host.calls = nil
	if proof, err := c.DrainArchive(t.Context(), f.request, admit, f.lead); !errors.Is(err, ErrHeld) || proof != (DrainProof{}) {
		t.Fatalf("historic acknowledgement bypassed a successor: %+v, %v", proof, err)
	}
	checkCalls(t, f.host)
	f.read(t, true)
}

func TestArchiveDrainHoldsDeniedAdmissionAndOtherJournals(t *testing.T) {
	t.Run("generation or admission changed", func(t *testing.T) {
		f := makeArchiveFixture(t)
		denied := errors.New("fixture changed generation")
		admit := func(context.Context, ArchiveRequest) (ArchiveOwnership, error) { return ArchiveOwnership{}, denied }
		if _, err := (Controller{Host: f.host}).DrainArchive(t.Context(), f.request, admit, f.lead); !errors.Is(err, denied) {
			t.Fatalf("denied operation returned %v", err)
		}
		checkCalls(t, f.host)
		if _, err := os.Lstat(f.path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("denied admission wrote a journal: %v", err)
		}
	})
	t.Run("non-explicit archive", func(t *testing.T) {
		f := makeArchiveFixture(t)
		f.request.Mode = "complete"
		if _, err := (Controller{Host: f.host}).DrainArchive(t.Context(), f.request, f.admit, f.lead); !errors.Is(err, ErrHeld) {
			t.Fatalf("non-explicit archive returned %v", err)
		}
		checkCalls(t, f.host)
		if _, err := os.Lstat(f.path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("non-explicit archive wrote a journal: %v", err)
		}
	})
	for _, suffix := range []string{".archive-cleanup.json", ".services-cleanup.json", ".removal.json", ".revive.json", ".start.json", ".archive.json"} {
		t.Run(suffix, func(t *testing.T) {
			f := makeArchiveFixture(t)
			path := strings.TrimSuffix(f.path, ".archive.json") + suffix
			existing := []byte("{\"schema\":5,\"phase\":\"prepared\"}\n")
			if err := os.WriteFile(path, existing, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := (Controller{Host: f.host}).DrainArchive(t.Context(), f.request, f.admit, f.lead); !errors.Is(err, ErrHeld) {
				t.Fatalf("existing journal was not held: %v", err)
			}
			checkCalls(t, f.host)
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, existing) {
				t.Fatalf("existing journal changed: %v", err)
			}
		})
	}
}

func TestLegacyArchiveReaderRefusesPreparedDrainCheckpoint(t *testing.T) {
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		t.Skip("Ruby verifier available in the repository Nix development environment")
	}
	fixture := makeArchiveFixture(t)
	controller := Controller{Host: fixture.host}
	fixture.host.failure = hostcontroller.ErrUnavailable
	if _, err := controller.DrainArchive(t.Context(), fixture.request, fixture.admit, fixture.lead); !errors.Is(err, hostcontroller.ErrUnavailable) {
		t.Fatalf("issue without acknowledgement: %v", err)
	}
	legacy, err := filepath.Abs("../../../../libexec/dev-session")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); errors.Is(err, os.ErrNotExist) {
		t.Skip("legacy verifier source is unavailable")
	} else if err != nil {
		t.Fatal(err)
	}
	const probe = `
load ARGV.fetch(0)
runner = DevSession::Runner.allocate
runner.instance_variable_set(:@workspace, ARGV.fetch(1))
begin
  runner.send(:load_archive_journal, ARGV.fetch(2), operation_id: ARGV.fetch(3))
  abort 'legacy reader accepted the archive-drain checkpoint'
rescue DevSession::Error => error
  abort error.message unless error.message.start_with?('invalid archive journal:')
end
`
	ref := fixture.target.Session
	assertRefused := func() {
		t.Helper()
		if output, err := exec.CommandContext(t.Context(), ruby, "-e", probe, legacy, ref.Workspace, ref.Slug, fixture.request.OperationID).CombinedOutput(); err != nil {
			t.Fatalf("legacy archive reader = %v: %s", err, output)
		}
	}
	assertRefused()
	fixture.read(t, false)
	fixture.host.failure = nil
	if _, err := controller.DrainArchive(t.Context(), fixture.request, fixture.admit, fixture.lead); err != nil {
		t.Fatal(err)
	}
	assertRefused()
	fixture.read(t, true)
}
