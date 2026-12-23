package web

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"regexp"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

var (
	recoverySeatAddress = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	recoveryNativeID    = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

type snajpagentRecoverySeat struct {
	Address       string                      `json:"address"`
	Session       string                      `json:"session"`
	Predecessor   string                      `json:"predecessor"`
	Role          string                      `json:"role"`
	Cut           sessionview.DirectWatermark `json:"cut"`
	ReadySHA256   string                      `json:"ready_sha256"`
	AnchorSHA256  string                      `json:"anchor_sha256"`
	JournalSHA256 string                      `json:"journal_sha256"`
}

// Field order is part of the private, canonical stopped handoff.
type snajpagentStoppedRecovery struct {
	Schema             int                          `json:"schema"`
	Operation          string                       `json:"operation"`
	OperationID        string                       `json:"operation_id"`
	TargetSHA256       string                       `json:"target_sha256"`
	Predecessor        hostcontroller.InvocationRef `json:"predecessor"`
	SourceApp          string                       `json:"source_app"`
	TargetApp          string                       `json:"target_app"`
	Seats              []snajpagentRecoverySeat     `json:"seats"`
	ScopeSHA256        string                       `json:"scope_sha256"`
	RetirementSHA256   string                       `json:"retirement_sha256"`
	PreservationSHA256 string                       `json:"preservation_sha256"`
	DeliveriesSHA256   string                       `json:"deliveries_sha256"`
}

type snajpagentRecoverySeatID struct {
	Address, Session, Predecessor string
}

// The inspecting caller supplies independent stopped authority, package
// selection and original roster by the time any host or worker can be issued.
// The bytes read below do not establish any of those facts.
type snajpagentRecoverySelection struct {
	Operation, TargetSHA256 string
	Boot, Source, Target    string
	Predecessor             hostcontroller.InvocationRef
	Seats                   []snajpagentRecoverySeatID
}

func (record snajpagentStoppedRecovery) matches(want snajpagentRecoverySelection) bool {
	if record.Schema != 1 || !recoveryNativeID.MatchString(want.Operation) ||
		record.Operation != want.Operation || record.TargetSHA256 != want.TargetSHA256 ||
		!messageDigestPattern.MatchString(want.TargetSHA256) ||
		record.OperationID != sessionlaunch.RecoveryOperationID(want.Operation, want.TargetSHA256) ||
		record.Predecessor != want.Predecessor || want.Boot == "" || want.Boot != record.Predecessor.BootID ||
		record.SourceApp != want.Source || record.TargetApp != want.Target || record.SourceApp == record.TargetApp ||
		!snajpagentAppStorePath.MatchString(record.SourceApp) || !snajpagentAppStorePath.MatchString(record.TargetApp) ||
		!sessionlaunch.ValidRecoveryMemberCount(len(want.Seats)-1) || len(want.Seats) != len(record.Seats) {
		return false
	}
	sessions, instances, addresses := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, seat := range record.Seats {
		id := snajpagentRecoverySeatID{seat.Address, seat.Session, seat.Predecessor}
		if id != want.Seats[i] || !recoverySeatAddress.MatchString(seat.Address) ||
			!recoveryNativeID.MatchString(seat.Session) || !recoveryNativeID.MatchString(seat.Predecessor) ||
			sessions[seat.Session] || instances[seat.Predecessor] || addresses[seat.Address] ||
			i == 0 && (seat.Role != "lead" || seat.Address != "lead") ||
			i > 0 && (seat.Role != "startup" || seat.Address == "lead") ||
			seat.Cut.Sequence == 0 || seat.Cut.Sequence > math.MaxInt64 || seat.Cut.End == 0 || seat.Cut.End > math.MaxInt64 ||
			!messageDigestPattern.MatchString(seat.Cut.SHA256) {
			return false
		}
		sessions[seat.Session], instances[seat.Predecessor], addresses[seat.Address] = true, true, true
	}
	return true
}

type snajpagentRecoveryProofs struct {
	Scope, Retirement, Preservation, Deliveries []byte
	Seats                                       []snajpagentRecoverySeatProofs
}

type snajpagentRecoverySeatProofs struct {
	Ready, Anchor, Journal []byte
}

// Read the handoff from the continuing operation's own pinned private
// directory. The supplied digest includes LF. This binds the saved proof
// bytes for independent reproof of current custody, exclusion and saved work.
func readSnajpagentStoppedRecovery(ctx context.Context, directory *os.File, digest string,
	want snajpagentRecoverySelection,
) (snajpagentStoppedRecovery, snajpagentRecoveryProofs, error) {
	var record snajpagentStoppedRecovery
	var proofs snajpagentRecoveryProofs
	held := sessionlaunch.ErrHeld
	if ctx.Err() != nil || directory == nil || !privateRecoveryDirectory(directory) {
		return record, proofs, held
	}
	raw, err := readRecoveryProof(directory, "stopped.json", digest)
	if err != nil || json.Unmarshal(raw, &record) != nil || !record.matches(want) {
		return snajpagentStoppedRecovery{}, proofs, held
	}
	canonical, err := json.Marshal(record)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return snajpagentStoppedRecovery{}, proofs, held
	}
	for _, file := range []struct {
		name, digest string
		proof        *[]byte
	}{
		{"scope.json", record.ScopeSHA256, &proofs.Scope},
		{"retirement.json", record.RetirementSHA256, &proofs.Retirement},
		{"preservation.json", record.PreservationSHA256, &proofs.Preservation},
		{"deliveries.json", record.DeliveriesSHA256, &proofs.Deliveries},
	} {
		if *file.proof, err = readRecoveryProof(directory, file.name, file.digest); err != nil {
			return snajpagentStoppedRecovery{}, snajpagentRecoveryProofs{}, err
		}
	}
	proofs.Seats, err = readRecoverySeatProofs(directory, record.Seats)
	if err != nil {
		return snajpagentStoppedRecovery{}, snajpagentRecoveryProofs{}, err
	}
	return record, proofs, ctx.Err()
}

func readRecoverySeatProofs(operation *os.File, seats []snajpagentRecoverySeat) ([]snajpagentRecoverySeatProofs, error) {
	folder, err := openRetainedSnajpagentFile(operation, "seats")
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	defer folder.Close()
	addresses := make([]string, len(seats))
	for i := range seats {
		addresses[i] = seats[i].Address
	}
	if !matchesRecoveryDirectory(folder, addresses) {
		return nil, sessionlaunch.ErrHeld
	}
	proofs := make([]snajpagentRecoverySeatProofs, len(seats))
	for i, seat := range seats {
		row, err := readRecoverySeat(folder, seat)
		if err != nil {
			return nil, err
		}
		proofs[i] = row
	}
	return proofs, nil
}

func readRecoverySeat(folder *os.File, seat snajpagentRecoverySeat) (snajpagentRecoverySeatProofs, error) {
	var proofs snajpagentRecoverySeatProofs
	directory, err := openRetainedSnajpagentFile(folder, seat.Address)
	if err != nil {
		return proofs, sessionlaunch.ErrHeld
	}
	defer directory.Close()
	if !matchesRecoveryDirectory(directory, []string{"ready.json", "anchor.json", "journal.json"}) {
		return proofs, sessionlaunch.ErrHeld
	}
	for _, file := range []struct {
		name, digest string
		proof        *[]byte
	}{
		{"ready.json", seat.ReadySHA256, &proofs.Ready},
		{"anchor.json", seat.AnchorSHA256, &proofs.Anchor},
		{"journal.json", seat.JournalSHA256, &proofs.Journal},
	} {
		if *file.proof, err = readRecoveryProof(directory, file.name, file.digest); err != nil {
			return snajpagentRecoverySeatProofs{}, err
		}
	}
	return proofs, nil
}

func privateRecoveryDirectory(directory *os.File) bool {
	var stat unix.Stat_t
	return unix.Fstat(int(directory.Fd()), &stat) == nil &&
		stat.Mode == unix.S_IFDIR|0o700 && stat.Uid == uint32(os.Geteuid())
}

func matchesRecoveryDirectory(directory *os.File, want []string) bool {
	if !privateRecoveryDirectory(directory) {
		return false
	}
	names, err := directory.Readdirnames(len(want) + 1)
	return err == nil && len(names) == len(want) &&
		slices.Equal(slices.Sorted(slices.Values(names)), slices.Sorted(slices.Values(want)))
}

func readRecoveryProof(directory *os.File, name, digest string) ([]byte, error) {
	if !messageDigestPattern.MatchString(digest) {
		return nil, sessionlaunch.ErrHeld
	}
	file, err := openRetainedSnajpagentFile(directory, name)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	defer file.Close()
	var before, after, named unix.Stat_t
	if unix.Fstat(int(file.Fd()), &before) != nil || before.Nlink != 1 {
		return nil, sessionlaunch.ErrHeld
	}
	raw, err := readSnajpagentPrivateRecord(file, session.MaxManagedCohortLifecycleBytes)
	if err != nil || planDigest(string(raw)) != digest || unix.Fstat(int(file.Fd()), &after) != nil ||
		unix.Fstatat(int(directory.Fd()), name, &named, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		before.Dev != named.Dev || before.Ino != named.Ino || before.Nlink != named.Nlink ||
		before.Ctim != after.Ctim || before.Ctim != named.Ctim {
		return nil, sessionlaunch.ErrHeld
	}
	return raw, nil
}
