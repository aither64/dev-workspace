package sessionlaunch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// A reader calling any embedded native method would panic.
type forbiddenCustodyPeers struct {
	Host
	Worker
}

func custodyReader(t *testing.T, c *Controller) *Controller {
	t.Helper()
	return &Controller{Bindings: c.Bindings, Host: forbiddenCustodyPeers{}, Worker: forbiddenCustodyPeers{},
		Admit: func(context.Context, agentbackend.SessionRef, string) error {
			t.Fatal("retained read used mutation admission")
			return ErrConflict
		},
	}
}

func permitCustodyRead(context.Context, CreationRef) error { return nil }

func fixtureReady(t *testing.T, c *Controller, spec Spec) Progress {
	t.Helper()
	result, err := c.PublishReady(t.Context(), spec, func(_ context.Context, ref InitialInputRef) (sessionview.Receipt, error) {
		return sessionview.Receipt{RequestID: ref.OperationID, Status: sessionview.Committed, Sequence: 5, Event: "input_received"}, nil
	})
	if err != nil || result.Phase != Ready {
		t.Fatalf("publish ready = %+v, %v", result, err)
	}
	return result
}

func observeCustodyFiles(t *testing.T, c *Controller, spec Spec) func() {
	t.Helper()
	continuation, err := c.continuationPath(spec)
	if err != nil {
		t.Fatal(err)
	}
	workspaceDigest := sha256.Sum256([]byte(spec.Descriptor.Workspace))
	binding := filepath.Join(c.Bindings.Root, "session-backends", fmt.Sprintf("%x", workspaceDigest), spec.Descriptor.Slug+".json")
	type file struct {
		path string
		data []byte
		info os.FileInfo
	}
	var saved []file
	for _, path := range []string{continuation, binding} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		saved = append(saved, file{path, data, info})
	}
	return func() {
		t.Helper()
		for _, before := range saved {
			after, err := os.ReadFile(before.path)
			if err != nil || !bytes.Equal(before.data, after) {
				t.Errorf("the retained file changed: %s (%v)", before.path, err)
			}
			info, err := os.Stat(before.path)
			if err != nil || !os.SameFile(info, before.info) || !info.ModTime().Equal(before.info.ModTime()) {
				t.Errorf("the retained file was rewritten: %s (%v)", before.path, err)
			}
		}
	}
}

func TestOpenLeadReopensBoundCreatingAndReadyEvidence(t *testing.T) {
	c, spec, peers := fixture(t)
	creating, err := c.Continue(t.Context(), spec)
	if err != nil || creating.Phase != LeadProved || creating.Binding.Revision != 2 {
		t.Fatalf("create bound lead = %+v, %v", creating, err)
	}
	admitted := 0
	accepted := spec.creationRef()
	admit := func(_ context.Context, ref CreationRef) error {
		admitted++
		if ref != accepted {
			t.Fatalf("read admission addressed another receipt: %+v", ref)
		}
		return nil
	}
	check := func(progress Progress, phase Phase) {
		t.Helper()
		defer observeCustodyFiles(t, c, spec)()
		want := LeadCustody{Spec: spec, Phase: phase, Binding: progress.Binding, Host: peers.host.RequestRef,
			Running: peers.host, Supervisor: peers.supervisor, Worker: peers.worker, Owner: peers.owner, Input: progress.Input}
		for range 2 {
			got, err := custodyReader(t, c).OpenLead(t.Context(), accepted, progress.Binding, admit)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("reopen proved lead = %+v, %v", got, err)
			}
			// The reader returns its own decoded binding on every read.
			got.Binding.Conversations[0].NativeID = "changed by consumer"
		}
	}
	check(creating, LeadProved)
	ready := fixtureReady(t, c, spec)
	check(ready, InputProved)
	if admitted != 4 {
		t.Fatalf("read admission calls = %d, want 4", admitted)
	}
	if _, err := custodyReader(t, c).OpenLead(t.Context(), accepted, creating.Binding, admit); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale creating binding accepted after ready publication: %v", err)
	}
}

func TestOpenLeadRequiresExactAcceptedReferenceAndBinding(t *testing.T) {
	c, spec, _ := fixture(t)
	if _, err := c.Continue(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	ready := fixtureReady(t, c, spec)
	defer observeCustodyFiles(t, c, spec)()
	reader := custodyReader(t, c)
	for name, change := range map[string]func(*CreationRef){
		"workspace":        func(r *CreationRef) { r.Session.Workspace = "/workspace/another" },
		"receipt":          func(r *CreationRef) { r.ReceiptID = strings.Repeat("1", 64) },
		"incarnation":      func(r *CreationRef) { r.Session.Incarnation = strings.Repeat("1", 64) },
		"lead incarnation": func(r *CreationRef) { r.LeadIncarnation = strings.Repeat("1", 64) },
		"host instance":    func(r *CreationRef) { r.HostInstanceID = hostID },
		"host request":     func(r *CreationRef) { r.HostRequestID = instanceID },
		"worker request":   func(r *CreationRef) { r.WorkerRequestID = hostID },
		"config":           func(r *CreationRef) { r.ConfigDigest = strings.Repeat("1", 64) },
		"initial input":    func(r *CreationRef) { r.InitialOperationID = strings.Repeat("1", 32) },
	} {
		t.Run(name, func(t *testing.T) {
			accepted := spec.creationRef()
			change(&accepted)
			if got, err := reader.OpenLead(t.Context(), accepted, ready.Binding, permitCustodyRead); !errors.Is(err, ErrConflict) || !reflect.DeepEqual(got, LeadCustody{}) {
				t.Fatalf("different accepted reference returned %+v, %v", got, err)
			}
		})
	}
	wrong := ready.Binding
	wrong.Conversations = append([]session.BackendConversation(nil), wrong.Conversations...)
	wrong.Conversations[0].NativeID = strings.Repeat("1", 32)
	if _, err := reader.OpenLead(t.Context(), spec.creationRef(), wrong, permitCustodyRead); !errors.Is(err, ErrConflict) {
		t.Fatalf("different native ID at same binding revision accepted: %v", err)
	}
	denied := errors.New("read access denied")
	admit := func(context.Context, CreationRef) error { return denied }
	if _, err := reader.OpenLead(t.Context(), spec.creationRef(), ready.Binding, admit); !errors.Is(err, denied) {
		t.Fatalf("denied admission was not returned: %v", err)
	}
	if _, err := reader.OpenLead(t.Context(), spec.creationRef(), ready.Binding, nil); !errors.Is(err, ErrHeld) {
		t.Fatalf("missing admission accepted: %v", err)
	}
}

func TestOpenLeadHoldsUntilOwnerIsRetainedByBinding(t *testing.T) {
	c, spec, peers := fixture(t)
	reader := custodyReader(t, c)
	open := func(binding session.BackendBinding) {
		t.Helper()
		if proof, err := reader.OpenLead(t.Context(), spec.creationRef(), binding, permitCustodyRead); !errors.Is(err, ErrHeld) || !reflect.DeepEqual(proof, LeadCustody{}) {
			t.Fatalf("unproved lead returned %+v, %v", proof, err)
		}
	}
	open(spec.reservation())
	peers.workerStartErr = errLost
	if result, err := c.Continue(t.Context(), spec); !errors.Is(err, errLost) || result.Phase != WorkerIssued {
		t.Fatalf("unknown lead launch = %+v, %v", result, err)
	}
	open(spec.reservation())

	blocked := errors.New("binding CAS held after owner checkpoint")
	admit := c.Admit
	c.Admit = func(ctx context.Context, target agentbackend.SessionRef, receipt string) error {
		record, err := c.load(spec)
		if err == nil && record.Phase == LeadProved {
			return blocked
		}
		return admit(ctx, target, receipt)
	}
	if result, err := c.Continue(t.Context(), spec); !errors.Is(err, blocked) || result.Phase != LeadProved || result.Binding.Revision != 1 {
		t.Fatalf("unpublished native ID = %+v, %v", result, err)
	}
	defer observeCustodyFiles(t, c, spec)()
	open(spec.reservation())
}

func TestOpenLeadRejectsIncompleteRetainedProof(t *testing.T) {
	for name, change := range map[string]func(*continuation){
		"missing owner":       func(r *continuation) { r.Owner = nil },
		"partial owner":       func(r *continuation) { r.Owner.StartTicks = 0 },
		"unknown host":        func(r *continuation) { r.Running.Outcome = "unknown" },
		"wrong worker digest": func(r *continuation) { r.Worker.Digest = strings.Repeat("1", 64) },
		"wrong native":        func(r *continuation) { r.Owner.SessionID = strings.Repeat("1", 32) },
		"missing input":       func(r *continuation) { r.Input = nil },
		"wrong input":         func(r *continuation) { r.Input.RequestID = strings.Repeat("1", 32) },
		"lead phase with ready binding": func(r *continuation) {
			r.Phase, r.Input = LeadProved, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, spec, _ := fixture(t)
			if _, err := c.Continue(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			ready := fixtureReady(t, c, spec)
			record, err := c.load(spec)
			if err != nil {
				t.Fatal(err)
			}
			change(record)
			path, err := c.continuationPath(spec)
			if err != nil {
				t.Fatal(err)
			}
			if err := publish(path, *record, false); err != nil {
				t.Fatal(err)
			}
			defer observeCustodyFiles(t, c, spec)()
			if got, err := custodyReader(t, c).OpenLead(t.Context(), spec.creationRef(), ready.Binding, permitCustodyRead); !errors.Is(err, ErrConflict) || !reflect.DeepEqual(got, LeadCustody{}) {
				t.Fatalf("incomplete durable proof returned %+v, %v", got, err)
			}
		})
	}
}

func TestOpenLeadBindsOriginalWorkerStage(t *testing.T) {
	for _, mode := range []string{"unmarked", "dropped mode", "changed commitment", "recomputed commitment", "wrong host"} {
		t.Run(mode, func(t *testing.T) {
			c, spec, peers := fixture(t)
			if mode != "unmarked" {
				spec.Worker.ManagedNewV1 = strings.Repeat("a", 64)
			}
			peers.spec = spec
			dir := filepath.Join(spec.InstanceDirectory, "members", "lead", "requests")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			var err error
			peers.worker, err = supervisor.StageWorker(spec.InstanceDirectory, peers.supervisor, spec.Worker)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Continue(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			ready := fixtureReady(t, c, spec)
			record, err := c.load(spec)
			if err != nil {
				t.Fatal(err)
			}
			stagePath := filepath.Join(dir, spec.Worker.ID+".json")
			if err := os.Remove(stagePath); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "dropped mode":
				record.Spec.Worker.ManagedNewV1 = ""
			case "changed commitment", "recomputed commitment":
				record.Spec.Worker.ManagedNewV1 = strings.Repeat("b", 64)
				if mode == "recomputed commitment" {
					ref, err := supervisor.StageWorker(spec.InstanceDirectory, peers.supervisor, record.Spec.Worker)
					if err != nil {
						t.Fatal(err)
					}
					record.Worker = &ref
				}
			case "wrong host":
				record.Supervisor.PIDStart = "12346"
			}
			path, err := c.continuationPath(spec)
			if err != nil {
				t.Fatal(err)
			}
			if mode != "unmarked" {
				if err := publish(path, *record, false); err != nil {
					t.Fatal(err)
				}
			}
			defer observeCustodyFiles(t, c, spec)()
			got, err := custodyReader(t, c).OpenLead(t.Context(), spec.creationRef(), ready.Binding, permitCustodyRead)
			if mode == "unmarked" || mode == "recomputed commitment" {
				// The receipt join supplies the commitment check once generic
				// custody has verified the canonical stage.
				if err != nil || got.Worker != *record.Worker || got.Spec != record.Spec {
					t.Fatalf("consistent stage custody: %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrConflict) || !reflect.DeepEqual(got, LeadCustody{}) {
				t.Fatalf("custody accepted changed stage evidence: %v", err)
			}
		})
	}
}
