// Package recoveryfinish seals the all-seat handback for one managed recovery.
package recoveryfinish

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strconv"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

// Binding contains the independently selected source and private holder pins.
type Binding struct {
	Link              sessionlaunch.ManagedRecoveryResumeLink `json:"link"`
	ReceiptSHA256     string                                  `json:"receipt_sha256"`
	ReservationSHA256 string                                  `json:"reservation_sha256"`
	HolderSHA256      string                                  `json:"holder_sha256"`
	BorrowGeneration  uint64                                  `json:"borrow_generation"`
}

// Current is the independently reopened source and its exact completed arm.
// A verification caller must also prove ordinary current custody and rights.
// Later Room epochs do not rewrite the matched historical completed arm.
type Current struct {
	OriginalSeats []OriginalSeat
	Source        sessionlaunch.ManagedRecoveryResumeSource
	Continuation  sessionlaunch.ManagedResumeProgress
}

// OriginalSeat comes from the independently admitted, lead-first original roster.
type OriginalSeat struct {
	Address string
	Owner   ownerlaunch.Owner
}

// Room is the checked final joined protected epoch at handback. The caller
// proves both live routes, exact roster authority and the protected epoch.
type Room struct {
	Epoch            uint64                               `json:"epoch"`
	Generation       string                               `json:"generation"`
	RosterSHA256     string                               `json:"roster_sha256"`
	RosterRevision   uint64                               `json:"roster_revision"`
	SupervisorSHA256 string                               `json:"supervisor_sha256"`
	Owners           []teamruntime.SnajpagentIRCRoomOwner `json:"owners"`
	JoinedProtected  bool                                 `json:"joined_protected"`
}

// SeatRelease carries the original sealed native release reference, its
// checked committed result and an independent same-owner released readback.
// The caller resolves uncertainty using only the original receipt.
type SeatRelease struct {
	Worker               supervisor.WorkerRequestRef `json:"worker"`
	Owner                ownerlaunch.Owner           `json:"owner"`
	ReceiptID            string                      `json:"receipt_id"`
	ControllerGeneration uint64                      `json:"controller_generation"`
	Epoch                uint64                      `json:"epoch"`
	RoomGeneration       string                      `json:"room_generation"`
	Target               sessionview.ContextRecovery `json:"target"`
	Outcome              sessionview.ReceiptStatus   `json:"outcome"`
	Released             sessionview.ContextRecovery `json:"released"`
}

// Checked is supplied by the single synchronous successor borrower, under the
// original exclusion. Releases are in original Startup roster order, then lead.
type Checked struct {
	Current
	Room     Room
	Releases []SeatRelease
}

// VerifiedBoundary identifies a successor worker and owner at the exact
// boundary recorded in its checked native release.
type VerifiedBoundary struct {
	Worker   supervisor.WorkerRequestRef
	Owner    ownerlaunch.Owner
	Boundary sessionview.DirectWatermark
}

type verification struct {
	Schema             int           `json:"schema"`
	Operation          string        `json:"operation"`
	TargetSHA256       string        `json:"target_sha256"`
	Disposition        string        `json:"disposition"`
	Verified           bool          `json:"verified"`
	BorrowGeneration   uint64        `json:"borrow_generation"`
	Binding            Binding       `json:"binding"`
	ContinuationSHA256 string        `json:"continuation_sha256"`
	ObservationSHA256  string        `json:"observation_sha256"`
	Room               Room          `json:"room"`
	Releases           []SeatRelease `json:"releases"`
}

type approval struct {
	Schema             int    `json:"schema"`
	HolderSHA256       string `json:"holder_sha256"`
	ReservationSHA256  string `json:"reservation_sha256"`
	Disposition        string `json:"disposition"`
	StoppedSHA256      string `json:"stopped_sha256"`
	VerificationSHA256 string `json:"verification_sha256"`
	BorrowGeneration   uint64 `json:"borrow_generation"`
}

type release struct {
	approval
	ApprovalSHA256 string `json:"approval_sha256"`
}

// Publish writes only the existing finish verification record. It does not
// approve release, issue a native action or open ingress. check must passively
// recheck the holder, preservation, scope, every release and current authority;
// it runs again immediately before publication and must return the same facts.
func Publish(ctx context.Context, custodyDir *os.File, expected Binding, check func(context.Context) (Checked, error)) error {
	if check == nil || ctx.Err() != nil {
		return sessionlaunch.ErrHeld
	}
	d, err := openDirectory(custodyDir, expected)
	if err != nil {
		return err
	}
	defer d.close()
	name := finishName(expected.BorrowGeneration) + ".verified.json"
	assemble := func() ([]byte, error) {
		checked, err := check(ctx)
		if err != nil || ctx.Err() != nil {
			return nil, sessionlaunch.ErrHeld
		}
		proof, err := d.project(expected, checked.Current, checked.Room, checked.Releases)
		if err != nil {
			return nil, err
		}
		return encode(proof)
	}
	raw, err := assemble()
	if err != nil {
		return err
	}
	return d.publish(ctx, name, raw, func() error {
		if !absent(d.root, "released.json") || !absent(d.root, finishName(expected.BorrowGeneration)+".approved.json") {
			return sessionlaunch.ErrHeld
		}
		again, err := assemble()
		if err != nil || !bytes.Equal(again, raw) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	})
}

// Verify checks the historical terminal handback under fresh ordinary
// admission. check must independently resolve the original receipt, source,
// completed invocation, current owner and applicable rights, without invoking
// public recovery admission recursively. Call again at any later use boundary.
func Verify(ctx context.Context, custodyDir *os.File, expected Binding, check func(context.Context) (Current, error)) error {
	_, err := verifyReleases(ctx, custodyDir, expected, check)
	return err
}

// VerifyWithBoundaries performs the same terminal verification as Verify.
// It returns the checked boundaries in original Startup roster order, then
// the lead. Match both Worker and Owner at use under the caller's admission.
func VerifyWithBoundaries(ctx context.Context, custodyDir *os.File, expected Binding,
	check func(context.Context) (Current, error),
) ([]VerifiedBoundary, error) {
	releases, err := verifyReleases(ctx, custodyDir, expected, check)
	if err != nil {
		return nil, err
	}
	boundaries := make([]VerifiedBoundary, len(releases))
	for i, release := range releases {
		boundaries[i] = VerifiedBoundary{Worker: release.Worker, Owner: release.Owner, Boundary: release.Target.Boundary}
	}
	return boundaries, nil
}

func verifyReleases(ctx context.Context, custodyDir *os.File, expected Binding,
	check func(context.Context) (Current, error),
) ([]SeatRelease, error) {
	if check == nil || ctx.Err() != nil {
		return nil, sessionlaunch.ErrHeld
	}
	d, err := openDirectory(custodyDir, expected)
	if err != nil {
		return nil, err
	}
	defer d.close()
	terminal, err := readFile(d.root, "released.json", "")
	if err != nil {
		return nil, err
	}
	chain, proof, err := d.terminalVerification(expected, terminal)
	if err != nil {
		return nil, err
	}
	current, err := check(ctx)
	if err != nil || ctx.Err() != nil {
		return nil, sessionlaunch.ErrHeld
	}
	want, err := d.project(expected, current, proof.Room, proof.Releases)
	if err != nil {
		return nil, err
	}
	raw, err := encode(want)
	if err != nil || !bytes.Equal(chain.verified, raw) {
		return nil, sessionlaunch.ErrHeld
	}
	if err := d.recheckTerminal(chain); err != nil {
		return nil, err
	}
	if err := errors.Join(ctx.Err(), d.recheck()); err != nil {
		return nil, err
	}
	return proof.Releases, nil
}

func finishName(generation uint64) string { return "finish." + strconv.FormatUint(generation, 10) }

type linkedSource struct {
	Schema        int                                       `json:"schema"`
	Session       agentbackend.SessionRef                   `json:"session"`
	ReceiptSHA256 string                                    `json:"receipt_sha256"`
	RosterSHA256  string                                    `json:"roster_sha256"`
	Source        sessionlaunch.ManagedRecoveryResumeSource `json:"source"`
}

func (d directory) project(binding Binding, current Current, room Room, releases []SeatRelease) (verification, error) {
	var zero verification
	source, progress := current.Source, current.Continuation
	operation, target, link, generation := source.Operation, source.TargetSHA256, binding.Link, binding.BorrowGeneration
	if !nativeID(operation) || !digest(target) || !link.Valid() || link.OperationID != sessionlaunch.RecoveryOperationID(operation, target) ||
		source.StoppedSHA256 != link.StoppedSHA256 || !validOriginalSeats(current.OriginalSeats, source) || source.SourceApp == source.TargetApp ||
		!digest(binding.ReceiptSHA256) || generation == 0 || !d.custody(binding, operation, target, source.Predecessor.BootID) {
		return zero, sessionlaunch.ErrHeld
	}
	if _, err := readFile(d.attempt, "stopped.json", link.StoppedSHA256); err != nil {
		return zero, err
	}
	body, err := readFile(d.parent, link.OperationID+".json", link.SourceSHA256)
	var linked linkedSource
	if err != nil || !decodeExact(body, &linked) || linked.Schema != 1 || linked.ReceiptSHA256 != binding.ReceiptSHA256 ||
		!digest(linked.RosterSHA256) || linked.RosterSHA256 != progressRoster(progress) {
		return zero, sessionlaunch.ErrHeld
	}
	linked.Source = source
	if expected, err := encode(linked); err != nil || !bytes.Equal(expected, body) {
		return zero, sessionlaunch.ErrHeld
	}
	observation := progress.Supervisor
	spec := progress.Request.Spec
	if linked.Session.Workspace != spec.Descriptor.Workspace || linked.Session.Slug != spec.Descriptor.Slug ||
		linked.Session.Incarnation != spec.Descriptor.Incarnation || !validContinuation(binding, source, progress, len(current.OriginalSeats)-1) {
		return zero, sessionlaunch.ErrHeld
	}
	var observed struct {
		Schema           int                    `json:"schema"`
		Operation        string                 `json:"operation"`
		TargetSHA256     string                 `json:"target_sha256"`
		StoppedSHA256    string                 `json:"stopped_sha256"`
		BorrowGeneration uint64                 `json:"borrow_generation"`
		Observation      supervisor.Observation `json:"observation"`
	}
	member, err := readFile(d.attempt, "successor."+strconv.FormatUint(generation, 10)+".json", "")
	if err != nil || (!decodeSorted(member, &observed) && !decodeExact(member, &observed)) || observed.Schema != 1 || observed.Operation != operation ||
		observed.TargetSHA256 != target || observed.StoppedSHA256 != link.StoppedSHA256 ||
		observed.BorrowGeneration != generation || observed.Observation != observation ||
		!validReleaseSet(source, progress, room, releases, current.OriginalSeats) {
		return zero, sessionlaunch.ErrHeld
	}
	return verification{1, operation, target, "finish", true, generation, binding,
		inputdelivery.Digest(progress), hash(member), room, releases}, nil
}

func validOriginalSeats(original []OriginalSeat, source sessionlaunch.ManagedRecoveryResumeSource) bool {
	count := len(original)
	if (count != 8 && count != 9) || len(source.Cut.Members) != count-1 || original[0].Address != "lead" {
		return false
	}
	for i, seat := range original {
		writer := source.Cut.Lead
		if i > 0 {
			writer = source.Cut.Members[i-1]
		}
		if seat.Address != writer.Worker.Worker.Member || seat.Owner != writer.Journal.Owner ||
			!nativeID(seat.Owner.InstanceID) || !nativeID(seat.Owner.SessionID) || seat.Owner.BootID != source.Predecessor.BootID {
			return false
		}
	}
	return true
}

func progressRoster(progress sessionlaunch.ManagedResumeProgress) string {
	if progress.Request.Cohort == nil {
		return ""
	}
	return progress.Request.Cohort.RosterSHA256
}

func validContinuation(binding Binding, source sessionlaunch.ManagedRecoveryResumeSource, progress sessionlaunch.ManagedResumeProgress, members int) bool {
	r, observed, old := progress.Request, progress.Supervisor, source.Predecessor
	if progress.Phase != sessionlaunch.Ready || r.Recovery == nil || *r.Recovery != binding.Link || r.OperationID != binding.Link.OperationID ||
		r.Archive != nil || r.Cold != nil || r.Cohort == nil || len(r.Cohort.Members) != members ||
		len(progress.Members) != members || len(progress.MemberReady) != members ||
		r.Spec.Descriptor != observed.Descriptor || r.Spec.Descriptor.AppStorePath != source.TargetApp ||
		observed.PID <= 0 || observed.Version != 1 || !digest(observed.Digest) || !nativeID(observed.InvocationID) ||
		observed.Descriptor.InstanceID != old.InstanceID || observed.Descriptor.ReplacesRequestID != old.RequestID ||
		observed.Descriptor.RequestID == old.RequestID || observed.InvocationID == old.InvocationID ||
		observed.BootID != old.BootID || observed.ControlGroup != old.ControlGroup ||
		!digest(r.Cohort.BindingSHA256) || r.Cohort.BindingSHA256 != source.Cut.BindingSHA256 {
		return false
	}
	born, err := strconv.ParseUint(observed.PIDStart, 10, 64)
	return err == nil && born != 0
}

func validReleaseSet(source sessionlaunch.ManagedRecoveryResumeSource, progress sessionlaunch.ManagedResumeProgress, room Room, releases []SeatRelease, original []OriginalSeat) bool {
	count := len(original)
	if len(releases) != count || len(room.Owners) != count || !room.JoinedProtected || room.Epoch == 0 || room.RosterRevision == 0 ||
		!nativeID(room.Generation) || !digest(room.RosterSHA256) ||
		room.SupervisorSHA256 != inputdelivery.Digest(progress.Supervisor.WorkerHost()) {
		return false
	}
	seenReceipt, seenSession, seenInstance, seenAddress := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	epochs := map[uint64]string{room.Epoch: room.Generation}
	generations := map[string]uint64{room.Generation: room.Epoch}
	var previousEpoch uint64
	for i, release := range releases {
		seat := (i + 1) % count // Room/source are lead-first, release is lead-last.
		writer, request := source.Cut.Lead, progress.Request.Spec.Worker
		ref, owner := progress.Worker, progress.Owner
		role := "lead"
		if seat != 0 {
			j := seat - 1
			writer, request = source.Cut.Members[j], progress.Request.Cohort.Members[j].Request
			ref = progress.Members[j]
			ready := progress.MemberReady[j]
			if progress.Request.Cohort.Members[j].Startup == nil || ready.State != supervisor.WorkerReady ||
				ready.RequestID != ref.RequestID || ready.PreviousOwner != writer.Journal.Owner {
				return false
			}
			owner, role = ready.Owner, "startup"
		}
		journal, current := writer.Journal, release.Released
		wantReleased := release.Target
		wantReleased.Status = "released"
		cut := sessionview.DirectWatermark{Sequence: journal.Sequence, End: journal.End, SHA256: journal.SHA256}
		boundary := release.Target.Boundary
		if ref.Member == "" || (ref.Member == "lead") != (seat == 0) || ref.Member != original[seat].Address ||
			ref.Member != request.Member || ref.RequestID != request.ID || !digest(ref.Digest) ||
			request.ManagedResume.RecoveryOperation != source.Operation || request.ManagedResume.Owner != journal.Owner ||
			request.ManagedResume.Predecessor != writer.Worker || request.ManagedResume.ReadySHA256 != writer.ReadySHA256 ||
			!digest(request.ConfigDigest) || release.Worker != ref || release.Owner != owner || owner.SessionID != journal.Owner.SessionID ||
			!nativeID(owner.SessionID) || !nativeID(owner.InstanceID) || owner.InstanceID == journal.Owner.InstanceID || owner.PID <= 0 ||
			owner.StartTicks == 0 || owner.BootID != progress.Supervisor.BootID || !nativeID(release.ReceiptID) || release.ControllerGeneration == 0 ||
			release.Target.Status != "joining" || release.Outcome != sessionview.Committed || current != wantReleased ||
			current.Operation != source.Operation || current.Predecessor != journal.Owner.InstanceID ||
			current.ConfigSHA256 != request.ConfigDigest || current.Role != role || current.Cut != cut ||
			cut.Sequence == 0 || cut.End == 0 || !digest(cut.SHA256) || boundary.Sequence == 0 || boundary.Sequence != cut.Sequence+1 ||
			boundary.End <= cut.End || !digest(boundary.SHA256) || release.Epoch == 0 || release.Epoch > room.Epoch ||
			!nativeID(release.RoomGeneration) || release.Epoch < previousEpoch ||
			seenReceipt[release.ReceiptID] || seenSession[owner.SessionID] || seenInstance[owner.InstanceID] || seenAddress[ref.Member] ||
			room.Owners[seat] != (teamruntime.SnajpagentIRCRoomOwner{Address: ref.Member, WorkerSHA256: inputdelivery.Digest(ref),
				Session: owner.SessionID, Instance: owner.InstanceID}) {
			return false
		}
		if generation, found := epochs[release.Epoch]; found && generation != release.RoomGeneration {
			return false
		}
		if epoch, found := generations[release.RoomGeneration]; found && epoch != release.Epoch {
			return false
		}
		seenReceipt[release.ReceiptID], seenSession[owner.SessionID], seenInstance[owner.InstanceID], seenAddress[ref.Member] = true, true, true, true
		epochs[release.Epoch], generations[release.RoomGeneration] = release.RoomGeneration, release.Epoch
		previousEpoch = release.Epoch
	}
	return true
}

func absent(fd int, name string) bool {
	var info unix.Stat_t
	return errors.Is(unix.Fstatat(fd, name, &info, unix.AT_SYMLINK_NOFOLLOW), unix.ENOENT)
}
