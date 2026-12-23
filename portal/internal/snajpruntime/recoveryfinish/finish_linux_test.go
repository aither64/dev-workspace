package recoveryfinish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestFinishExactCohort(t *testing.T) {
	for _, size := range []int{8, 9} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			f := newFinishFixture(t, size)
			f.requireHeld(t, "before finish verification", f.verify(t))
			_, err := LoadTerminalBinding(t.Context(), f.dir, f.binding.Link, f.binding.ReceiptSHA256)
			f.requireHeld(t, "load before terminal", err)
			if err := f.publish(t); err != nil {
				t.Fatal(err)
			}
			f.requireHeld(t, "verified only", f.verify(t))
			terminal := f.approve(t)
			f.requireHeld(t, "approval only", f.verify(t))
			_, err = LoadTerminalBinding(t.Context(), f.dir, f.binding.Link, f.binding.ReceiptSHA256)
			f.requireHeld(t, "load approval only", err)
			f.write(t, "released.json", terminal)
			binding, err := LoadTerminalBinding(t.Context(), f.dir, f.binding.Link, f.binding.ReceiptSHA256)
			if err != nil || binding != f.binding {
				t.Fatalf("load exact terminal binding: %v", err)
			}
			_, err = LoadTerminalBinding(t.Context(), f.dir, f.binding.Link, f.binding.HolderSHA256)
			f.requireHeld(t, "crossed original receipt", err)
			if err := f.verify(t); err != nil {
				t.Fatalf("historical handback with separately checked current rights: %v", err)
			}
			checks := 0
			boundaries, err := VerifyWithBoundaries(t.Context(), f.dir, f.binding, func(ctx context.Context) (Current, error) {
				checks++
				return f.readCurrent(ctx)
			})
			if err != nil || len(boundaries) != size || checks != 1 {
				t.Fatalf("verified boundary projection: %d boundaries, %d current checks, %v", len(boundaries), checks, err)
			}
			for i, release := range f.checked.Releases {
				if got, want := boundaries[i], (VerifiedBoundary{release.Worker, release.Owner, release.Target.Boundary}); got != want {
					t.Fatalf("boundary at release position %d differs from sealed release", i)
				}
			}
			f.requireHeld(t, "publish after handback", f.publish(t))
			stale := f.binding
			stale.BorrowGeneration--
			f.requireHeld(t, "stale generation", Verify(t.Context(), f.dir, stale, f.readCurrent))
			f.requireHeld(t, "current rights lost", Verify(t.Context(), f.dir, f.binding,
				func(context.Context) (Current, error) { return Current{}, sessionlaunch.ErrHeld }))
			f.checked.Continuation.Supervisor.PID++
			f.requireHeld(t, "crossed historical continuation", f.verify(t))
		})
	}
}

func TestFinishRefusesUnprovedSeat(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Checked)
	}{
		{"drop last", func(c *Checked) { c.Releases = c.Releases[:len(c.Releases)-1] }},
		{"reorder", func(c *Checked) { c.Releases[0], c.Releases[1] = c.Releases[1], c.Releases[0] }},
		{"crossed owner", func(c *Checked) { c.Releases[0].Owner = c.Releases[1].Owner }},
		{"crossed original", func(c *Checked) { c.OriginalSeats[1], c.OriginalSeats[2] = c.OriginalSeats[2], c.OriginalSeats[1] }},
		{"crossed epoch", func(c *Checked) { c.Releases[0].RoomGeneration = c.Room.Generation }},
		{"crossed cut", func(c *Checked) { c.Releases[0].Target.Cut = c.Releases[1].Target.Cut }},
		{"held result", func(c *Checked) { c.Releases[0].Outcome = "" }},
	}
	for _, size := range []int{8, 9} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%d/%s", size, tc.name), func(t *testing.T) {
				f := newFinishFixture(t, size)
				tc.change(&f.checked)
				f.requireHeld(t, "finish publication", f.publish(t))
				if _, err := os.Stat(filepath.Join(f.dir.Name(), f.verifiedName())); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unproved finish left a verification record: %v", err)
				}
			})
		}
	}
}

func TestFinishRechecksBeforePublication(t *testing.T) {
	f := newFinishFixture(t, 9)
	calls := 0
	err := Publish(t.Context(), f.dir, f.binding, func(context.Context) (Checked, error) {
		calls++
		if calls == 2 {
			f.checked.Room.JoinedProtected = false
		}
		return f.checked, nil
	})
	f.requireHeld(t, "authority lost at publication", err)
	if calls != 2 {
		t.Fatalf("checked %d times", calls)
	}
	if _, err := os.Stat(filepath.Join(f.dir.Name(), f.verifiedName())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted finish left a verification record: %v", err)
	}
}

func TestFinishRejectsRechainedUnprovedVerification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func([]SeatRelease) []SeatRelease
	}{
		{"drop last", func(seats []SeatRelease) []SeatRelease { return seats[:len(seats)-1] }},
		{"wrong boundary", func(seats []SeatRelease) []SeatRelease {
			seats[0].Target.Boundary.End++
			return seats
		}},
		{"crossed boundary", func(seats []SeatRelease) []SeatRelease {
			seats[0].Target.Boundary = seats[1].Target.Boundary
			seats[0].Released.Boundary = seats[1].Released.Boundary
			return seats
		}},
		{"crossed final seat", func(seats []SeatRelease) []SeatRelease {
			seats[len(seats)-1].Worker = seats[0].Worker
			return seats
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinishFixture(t, 9)
			if err := f.publish(t); err != nil {
				t.Fatal(err)
			}
			name := f.verifiedName()
			raw, err := os.ReadFile(filepath.Join(f.dir.Name(), name))
			if err != nil {
				t.Fatal(err)
			}
			var saved verification
			if !decodeExact(raw, &saved) {
				t.Fatal("invalid fixture verification")
			}
			saved.Releases = tc.change(saved.Releases)
			f.write(t, name, saved)
			f.write(t, "released.json", f.approve(t))
			f.requireHeld(t, "unproved release under matching terminal chain", f.verify(t))
			boundaries, err := VerifyWithBoundaries(t.Context(), f.dir, f.binding, f.readCurrent)
			f.requireHeld(t, "unproved boundary under matching terminal chain", err)
			if boundaries != nil {
				t.Fatal("unproved chain exposed boundary data")
			}
		})
	}
}

func TestFinishBoundaryProjectionRequiresUnchangedTerminal(t *testing.T) {
	f := newFinishFixture(t, 9)
	if err := f.publish(t); err != nil {
		t.Fatal(err)
	}
	terminal := f.approve(t)
	boundaries, err := VerifyWithBoundaries(t.Context(), f.dir, f.binding, f.readCurrent)
	f.requireHeld(t, "no terminal release", err)
	if boundaries != nil {
		t.Fatal("approval alone exposed boundary data")
	}
	f.write(t, "released.json", terminal)
	boundaries, err = VerifyWithBoundaries(t.Context(), f.dir, f.binding, func(ctx context.Context) (Current, error) {
		terminal["approval_sha256"] = f.binding.ReservationSHA256
		f.write(t, "released.json", terminal)
		return f.readCurrent(ctx)
	})
	f.requireHeld(t, "terminal changed during admission", err)
	if boundaries != nil {
		t.Fatal("changed terminal exposed boundary data")
	}
}

type finishFixture struct {
	dir     *os.File
	binding Binding
	checked Checked
}

func (f finishFixture) publish(t *testing.T) error {
	return Publish(t.Context(), f.dir, f.binding, func(context.Context) (Checked, error) {
		return f.checked, nil
	})
}

func (f finishFixture) readCurrent(context.Context) (Current, error) {
	return f.checked.Current, nil
}

func (f finishFixture) verify(t *testing.T) error {
	return Verify(t.Context(), f.dir, f.binding, f.readCurrent)
}

func (f finishFixture) requireHeld(t *testing.T, reason string, err error) {
	t.Helper()
	if !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("%s: expected held, got %v", reason, err)
	}
}

func (f finishFixture) verifiedName() string {
	return filepath.Join("attempt", finishName(f.binding.BorrowGeneration)+".verified.json")
}

func (f finishFixture) write(t *testing.T, path string, value any) string {
	t.Helper()
	raw, err := encode(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir.Name(), path), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return hash(raw)
}

// The custodian uses sorted JSON and publishes terminal only after approval.
func (f finishFixture) approve(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir.Name(), f.verifiedName()))
	if err != nil {
		t.Fatal(err)
	}
	approved := map[string]any{
		"schema": 1, "disposition": "finish", "borrow_generation": f.binding.BorrowGeneration,
		"holder_sha256": f.binding.HolderSHA256, "reservation_sha256": f.binding.ReservationSHA256,
		"stopped_sha256": f.binding.Link.StoppedSHA256, "verification_sha256": hash(raw),
	}
	approved["approval_sha256"] = f.write(t, finishName(f.binding.BorrowGeneration)+".approved.json", approved)
	return approved
}

func newFinishFixture(t *testing.T, size int) finishFixture {
	t.Helper()
	id := func(i int) string { return fmt.Sprintf("%032x", i) }
	sha := func(i int) string { return fmt.Sprintf("%064x", i) }
	uuid := func(i int) string { return fmt.Sprintf("11111111-2222-4333-8444-%012x", i) }
	operation, target, boot := id(1), sha(2), uuid(3)
	link := sessionlaunch.ManagedRecoveryResumeLink{OperationID: sessionlaunch.RecoveryOperationID(operation, target)}
	recovery := filepath.Join(t.TempDir(), "recovery")
	root := filepath.Join(recovery, link.OperationID)
	attempt := filepath.Join(root, "attempt")
	if err := os.MkdirAll(attempt, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dir.Close() })
	f := finishFixture{dir: dir}
	group := "/system.slice/workspace-snajpagent-session@" + uuid(4) + ".service"
	desc := supervisor.Descriptor{Schema: 1, Workspace: "/fixture/workspace", Slug: "finish-fixture",
		Incarnation: sha(7), BindingRevision: 7, InstanceID: uuid(4), RequestID: uuid(6), ReplacesRequestID: uuid(5),
		AppStorePath: "/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-target"}
	observed := supervisor.Observation{Version: 1, Descriptor: desc, Digest: inputdelivery.Digest(desc), BootID: boot,
		InvocationID: id(8), ControlGroup: group, PID: 50, PIDStart: "60"}
	oldDesc := desc
	oldDesc.RequestID, oldDesc.ReplacesRequestID = desc.ReplacesRequestID, ""
	oldDesc.AppStorePath = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-source"
	old := observed
	old.Descriptor, old.Digest, old.InvocationID = oldDesc, inputdelivery.Digest(oldDesc), id(9)
	old.PID, old.PIDStart = 40, "45"
	predecessor := hostcontroller.InvocationRef{
		RequestRef: hostcontroller.RequestRef{InstanceID: desc.InstanceID, RequestID: oldDesc.RequestID, Digest: old.Digest},
		BootID:     boot, InvocationID: old.InvocationID, ControlGroup: group,
	}
	source := sessionlaunch.ManagedRecoveryResumeSource{
		Operation: operation, TargetSHA256: target, Predecessor: predecessor, SourceApp: oldDesc.AppStorePath, TargetApp: desc.AppStorePath,
		Cut: sessionlaunch.ManagedResumeCutProof{BindingSHA256: sha(10), BindingRevision: desc.BindingRevision},
	}
	progress := sessionlaunch.ManagedResumeProgress{
		Phase: sessionlaunch.Ready, Supervisor: observed,
		Request: sessionlaunch.ManagedResumeSpec{OperationID: link.OperationID,
			Spec: sessionlaunch.Spec{Descriptor: desc}, Recovery: &link,
			Cohort: &sessionlaunch.ManagedResumeCohort{BindingSHA256: source.Cut.BindingSHA256, RosterSHA256: sha(11)}},
	}
	room := Room{Epoch: 2, Generation: id(12), RosterSHA256: sha(13), RosterRevision: 8,
		SupervisorSHA256: inputdelivery.Digest(observed.WorkerHost()), JoinedProtected: true}
	original := make([]OriginalSeat, 0, size)
	releases := make([]SeatRelease, size)
	var stoppedSeats []map[string]any
	for i := 0; i < size; i++ {
		address, role := "lead", "lead"
		if i > 0 {
			address, role = fmt.Sprintf("member%d", i-1), "startup"
		}
		originalOwner := ownerlaunch.Owner{SessionID: id(100 + i), InstanceID: id(120 + i),
			PID: int32(140 + i), StartTicks: uint64(160 + i), BootID: boot}
		owner := ownerlaunch.Owner{SessionID: originalOwner.SessionID, InstanceID: id(180 + i),
			PID: int32(200 + i), StartTicks: uint64(220 + i), BootID: boot}
		original = append(original, OriginalSeat{Address: address, Owner: originalOwner})
		ref := supervisor.WorkerRequestRef{Member: address, RequestID: uuid(240 + i)}
		oldRef := supervisor.WorkerRequestRef{Member: address, RequestID: uuid(260 + i), Digest: sha(280 + i)}
		if i > 0 {
			ref.AddID, ref.MemberIncarnation = uuid(300+i), sha(320+i)
			oldRef.AddID, oldRef.MemberIncarnation = ref.AddID, ref.MemberIncarnation
		}
		cut := sessionview.DirectWatermark{Sequence: uint64(i + 10), End: uint64(i + 100), SHA256: sha(340 + i)}
		writer := sessionlaunch.SealedResumeWriter{
			Worker: supervisor.ManagedResumePredecessor{Host: old, Worker: oldRef, EnvironmentDigest: sha(360 + i)},
			Journal: ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
				Dotdir: filepath.Join(attempt, "fixture", address), Executable: filepath.Join(source.SourceApp, "bin", "snajpagent"),
				Owner: originalOwner, Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256}},
			ReadySHA256: sha(380 + i),
		}
		request := supervisor.WorkerRequest{ID: ref.RequestID, Member: address, Action: supervisor.WorkerResume,
			ConfigDigest: sha(400 + i), SessionID: originalOwner.SessionID, PreviousRequestID: oldRef.RequestID,
			AddID: ref.AddID, MemberIncarnation: ref.MemberIncarnation,
			ManagedResume: supervisor.ManagedResumeProjection{Predecessor: writer.Worker, Owner: originalOwner,
				ReadySHA256: writer.ReadySHA256, RecoveryOperation: operation}}
		ref.Digest = inputdelivery.Digest(request)
		if i == 0 {
			source.Cut.Lead = writer
			progress.Request.Spec.Worker, progress.Worker, progress.Owner = request, ref, owner
		} else {
			source.Cut.Members = append(source.Cut.Members, writer)
			progress.Request.Cohort.Members = append(progress.Request.Cohort.Members, sessionlaunch.ManagedResumeMemberSpec{
				Request: request, Startup: &sessionview.StartupAnchor{},
			})
			progress.Members = append(progress.Members, ref)
			progress.MemberReady = append(progress.MemberReady, supervisor.WorkerReceipt{
				RequestID: ref.RequestID, State: supervisor.WorkerReady, Owner: owner, PreviousOwner: originalOwner,
			})
		}
		room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: address,
			WorkerSHA256: inputdelivery.Digest(ref), Session: owner.SessionID, Instance: owner.InstanceID})
		nativeTarget := sessionview.ContextRecovery{Operation: operation, Predecessor: originalOwner.InstanceID,
			ConfigSHA256: request.ConfigDigest, Role: role, Cut: cut, Status: "joining",
			Boundary: sessionview.DirectWatermark{Sequence: cut.Sequence + 1, End: cut.End + 25, SHA256: sha(420 + i)}}
		released := nativeTarget
		released.Status = "released"
		r := SeatRelease{Worker: ref, Owner: owner, ReceiptID: id(440 + i), ControllerGeneration: 1,
			Epoch: room.Epoch, RoomGeneration: room.Generation, Target: nativeTarget,
			Outcome: sessionview.Committed, Released: released}
		if i == 1 {
			r.Epoch, r.RoomGeneration = 1, id(14) // first Startup committed before an admitted recut
		}
		releases[(i+size-1)%size] = r
		stoppedSeats = append(stoppedSeats, map[string]any{"address": address, "session": originalOwner.SessionID,
			"predecessor": originalOwner.InstanceID, "role": role, "cut": cut, "ready_sha256": writer.ReadySHA256,
			"anchor_sha256": sha(460 + i), "journal_sha256": sha(480 + i)})
	}
	link.StoppedSHA256 = f.write(t, "attempt/stopped.json", map[string]any{
		"schema": 1, "operation": operation, "operation_id": link.OperationID, "target_sha256": target,
		"predecessor": predecessor, "source_app": source.SourceApp, "target_app": source.TargetApp, "seats": stoppedSeats,
		"scope_sha256": sha(15), "retirement_sha256": sha(16), "preservation_sha256": sha(17), "deliveries_sha256": sha(18),
	})
	source.StoppedSHA256 = link.StoppedSHA256
	receipt := sha(19)
	link.SourceSHA256 = f.write(t, filepath.Join("..", link.OperationID+".json"), linkedSource{
		Schema: 1, ReceiptSHA256: receipt, RosterSHA256: progress.Request.Cohort.RosterSHA256, Source: source,
		Session: agentbackend.SessionRef{Workspace: desc.Workspace, Slug: desc.Slug, Incarnation: desc.Incarnation},
	})
	locks := make(map[string]string)
	for _, name := range []string{"transition", "provider_creation", "creation", "runtime", "team"} {
		locks[name] = filepath.Join(recovery, name+".lock")
	}
	reservation := f.write(t, "reservation.json", map[string]any{
		"schema": 1, "operation": operation, "target_sha256": target, "attempt": attempt, "locks": locks,
	})
	holder := f.write(t, "holder.json", map[string]any{
		"schema": 1, "reservation_sha256": reservation,
		"identity": map[string]any{"pid": 42, "birth": 34, "boot": boot},
		"pins": [][]int{{1, 21, 1000, 33152, 1, 90}, {1, 22, 1000, 33152, 1, 90},
			{1, 23, 1000, 33152, 1, 90}, {1, 24, 1000, 33152, 1, 90}, {1, 25, 1000, 33152, 1, 90}},
	})
	f.write(t, "team-released.json", map[string]any{
		"holder_sha256": holder, "stopped_sha256": link.StoppedSHA256,
	})
	observationJSON, err := json.Marshal(observed)
	if err != nil {
		t.Fatal(err)
	}
	var sortedObservation map[string]any
	if err := json.Unmarshal(observationJSON, &sortedObservation); err != nil {
		t.Fatal(err)
	}
	f.write(t, "attempt/successor.2.json", map[string]any{
		"schema": 1, "operation": operation, "target_sha256": target,
		"stopped_sha256": link.StoppedSHA256, "borrow_generation": 2, "observation": sortedObservation,
	})
	f.binding = Binding{Link: link, ReceiptSHA256: receipt, ReservationSHA256: reservation, HolderSHA256: holder, BorrowGeneration: 2}
	f.checked = Checked{Current: Current{OriginalSeats: original, Source: source, Continuation: progress}, Room: room, Releases: releases}
	return f
}
