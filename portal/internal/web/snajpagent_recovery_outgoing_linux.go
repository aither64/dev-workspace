package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

// The caller assembles this evidence from the admitted original, checked
// native stopped pins, and the preservation proof verified under the same
// holder. In particular, Seats supplies the original Ready and anchors in
// lead-first roster order. The resume decoder's ReadySHA256 binds the full
// admitted launch and Ready, independently of the worker receipt on disk.
type snajpagentOutgoingRecoveryEvidence struct {
	Attempt        *os.File
	Slug           string
	RosterRevision uint64
	DeliverySHA256 string // From the independently approved plan.
	Cut            sessionlaunch.ManagedResumeCutProof
	Seats          []snajpagentOutgoingSeatEvidence
	Recheck        func(context.Context) error
	// For the installed Stock adapter only, pass the independently pinned
	// plan and adapter from this same attempt. Original intents omit both.
	StockPlanSHA256, StockAdapterSHA256 string
}

type snajpagentOutgoingSeatEvidence struct {
	Ready      supervisor.WorkerReceipt
	LeadAnchor snajpagentOutgoingLeadAnchor // Lead only.
	Startup    sessionview.StartupAnchor    // Startup only.
}

type snajpagentOutgoingLeadAnchor struct {
	Input   sessionview.Receipt         `json:"input"`
	Through sessionview.DirectWatermark `json:"through"`
}

type snajpagentOutgoingScope struct {
	Slug           string                       `json:"slug"`
	Selection      json.RawMessage              `json:"selection"`
	Predecessor    hostcontroller.InvocationRef `json:"predecessor"`
	RosterRevision uint64                       `json:"roster_revision"`
	RoomBefore     string                       `json:"room_before"`
	RoomNow        string                       `json:"room_now"`
	SourceApp      string                       `json:"source_app"`
	TargetApp      string                       `json:"target_app"`
}

type snajpagentOutgoingIntent struct {
	Slug          string                       `json:"slug"`
	RoomState     string                       `json:"roomState"`
	Host          hostcontroller.InvocationRef `json:"host"`
	Operation     string                       `json:"operation"`
	TargetSHA256  string                       `json:"target_sha256"`
	BackupSHA256  string                       `json:"backupSHA256"`
	Seats         []string                     `json:"seats"`
	PlanSHA256    json.RawMessage              `json:"planSHA256"`
	AdapterSHA256 json.RawMessage              `json:"adapterSHA256"`
}

type snajpagentOutgoingRetirement struct {
	Kind         string `json:"kind"`
	IntentSHA256 string `json:"intentSHA256"`
	Terminal     struct {
		Host               hostcontroller.InvocationRef           `json:"host"`
		BackupSHA256       string                                 `json:"backupSHA256"`
		OriginalBirthsGone int                                    `json:"originalBirthsGone"`
		WriterLocksFree    int                                    `json:"writerLocksFree"`
		FinalCuts          map[string]sessionview.DirectWatermark `json:"finalCuts"`
		DurableDrain       bool                                   `json:"durableDrain"`
		EmptyUnit          bool                                   `json:"emptyUnit"`
		JobAbsent          bool                                   `json:"jobAbsent"`
		ListenersAbsent    bool                                   `json:"listenersAbsent"`
		PrefixesPreserved  bool                                   `json:"prefixesPreserved"`
		SuffixExplained    bool                                   `json:"suffixExplained"`
		DeliveryPreserved  bool                                   `json:"deliveryPreserved"`
	} `json:"terminal"`
}

type snajpagentOutgoingPreservation struct {
	FilesSHA256     string `json:"filesSHA256"`
	InventorySHA256 string `json:"inventorySHA256"`
	DeliverySHA256  string `json:"deliverySHA256"`
}

type snajpagentOutgoingDeliveries struct {
	Slug              string `json:"slug"`
	Operation         string `json:"operation"`
	ManagedRowsSHA256 string `json:"managed_rows_sha256"`
}

type snajpagentOutgoingJournal struct {
	Address     string                      `json:"address"`
	Session     string                      `json:"session"`
	Predecessor string                      `json:"predecessor"`
	Role        string                      `json:"role"`
	Cut         sessionview.DirectWatermark `json:"cut"`
	Lock        struct {
		Device *uint64 `json:"device"`
		Inode  uint64  `json:"inode"`
		Nlink  int     `json:"nlink"`
		Bytes  *uint64 `json:"bytes"`
	} `json:"lock"`
}

// prove is a snajpagentRecoverySourceProof. readSnajpagentStoppedRecovery
// already bound the component and seat bytes to record. This check joins
// those bytes to the separately proved cut and preservation without opening
// native channels, retaking locks, or copying or extracting the backup.
func (want snajpagentOutgoingRecoveryEvidence) prove(ctx context.Context, record snajpagentStoppedRecovery,
	proofs snajpagentRecoveryProofs,
) (sessionlaunch.ManagedResumeCutProof, error) {
	var zero sessionlaunch.ManagedResumeCutProof
	count := len(record.Seats)
	if ctx.Err() != nil || want.Attempt == nil || want.Recheck == nil || want.Slug == "" ||
		want.RosterRevision == 0 || !sessionlaunch.ValidRecoveryMemberCount(count-1) ||
		len(proofs.Seats) != count || len(want.Seats) != count || len(want.Cut.Members)+1 != count {
		return zero, sessionlaunch.ErrHeld
	}
	var scope snajpagentOutgoingScope
	if decodeCreationJSON(proofs.Scope, &scope) != nil || scope.Slug != want.Slug ||
		scope.RosterRevision != want.RosterRevision || scope.RoomBefore != "enabled" || scope.RoomNow != "closing" ||
		scope.Predecessor != record.Predecessor || scope.SourceApp != record.SourceApp || scope.TargetApp != record.TargetApp ||
		len(scope.Selection) == 0 || scope.Selection[0] != '{' ||
		planDigest(string(scope.Selection)+"\n") != record.TargetSHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	var preserved snajpagentOutgoingPreservation
	var deliveries snajpagentOutgoingDeliveries
	if decodeCreationJSON(proofs.Preservation, &preserved) != nil ||
		!messageDigestPattern.MatchString(preserved.FilesSHA256) ||
		!messageDigestPattern.MatchString(preserved.InventorySHA256) ||
		!messageDigestPattern.MatchString(want.DeliverySHA256) || preserved.DeliverySHA256 != want.DeliverySHA256 ||
		decodeCreationJSON(proofs.Deliveries, &deliveries) != nil || deliveries.Slug != want.Slug ||
		deliveries.Operation != record.Operation || deliveries.ManagedRowsSHA256 != want.DeliverySHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	var retired snajpagentOutgoingRetirement
	if decodeCreationJSON(proofs.Retirement, &retired) != nil || retired.Kind != "sysinfo-original-retired" {
		return zero, sessionlaunch.ErrHeld
	}
	terminal := retired.Terminal
	if terminal.Host != record.Predecessor || terminal.BackupSHA256 != record.PreservationSHA256 ||
		terminal.OriginalBirthsGone != count+1 || terminal.WriterLocksFree != count || len(terminal.FinalCuts) != count ||
		!terminal.DurableDrain || !terminal.EmptyUnit || !terminal.JobAbsent || !terminal.ListenersAbsent ||
		!terminal.PrefixesPreserved || !terminal.SuffixExplained || !terminal.DeliveryPreserved {
		return zero, sessionlaunch.ErrHeld
	}
	addresses := make([]string, count)
	for i, seat := range record.Seats {
		addresses[i] = seat.Address
		writer := want.Cut.Lead
		if i > 0 {
			writer = want.Cut.Members[i-1]
		}
		if terminal.FinalCuts[seat.Address] != seat.Cut || writer.Journal.Owner.BootID != record.Predecessor.BootID ||
			!matchSnajpagentOutgoingSeat(seat, proofs.Seats[i], want.Seats[i], writer) {
			return zero, sessionlaunch.ErrHeld
		}
	}
	if !want.matchesIssue(record, retired.IntentSHA256, addresses) ||
		!matchSnajpagentOutgoingBackup(ctx, want.Attempt, record.PreservationSHA256, proofs.Preservation, preserved) ||
		want.Recheck(ctx) != nil || ctx.Err() != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return want.Cut, nil
}

func matchSnajpagentOutgoingSeat(seat snajpagentRecoverySeat, proof snajpagentRecoverySeatProofs,
	want snajpagentOutgoingSeatEvidence, writer sessionlaunch.SealedResumeWriter,
) bool {
	j := writer.Journal
	var ready supervisor.WorkerReceipt
	if !messageDigestPattern.MatchString(writer.ReadySHA256) ||
		decodeCreationJSON(proof.Ready, &ready) != nil || ready != want.Ready || ready.State != supervisor.WorkerReady ||
		ready.Owner != j.Owner || ready.RequestID == "" || ready.RequestID != writer.Worker.Worker.RequestID ||
		j.Owner.SessionID != seat.Session || j.Owner.InstanceID != seat.Predecessor || writer.Worker.Worker.Member != seat.Address ||
		j.Sequence != seat.Cut.Sequence || j.End != seat.Cut.End || j.SHA256 != seat.Cut.SHA256 {
		return false
	}
	if seat.Role == "lead" {
		var anchor snajpagentOutgoingLeadAnchor
		if decodeCreationJSON(proof.Anchor, &anchor) != nil || anchor != want.LeadAnchor ||
			anchor.Input.Status != sessionview.Committed || anchor.Input.Event != "input_received" ||
			!recoveryNativeID.MatchString(anchor.Input.RequestID) ||
			anchor.Through.Sequence == 0 || anchor.Through.Sequence != anchor.Input.Sequence || anchor.Through.End == 0 ||
			!messageDigestPattern.MatchString(anchor.Through.SHA256) ||
			!(anchor.Through == seat.Cut || anchor.Through.Sequence < seat.Cut.Sequence && anchor.Through.End < seat.Cut.End) {
			return false
		}
	} else {
		var anchor sessionview.StartupAnchor
		if decodeCreationJSON(proof.Anchor, &anchor) != nil || anchor != want.Startup || !anchor.Matches(seat.Cut) {
			return false
		}
	}
	var journal snajpagentOutgoingJournal
	return decodeCreationJSON(proof.Journal, &journal) == nil &&
		journal.Address == seat.Address && journal.Session == seat.Session && journal.Predecessor == seat.Predecessor &&
		journal.Role == seat.Role && journal.Cut == seat.Cut &&
		journal.Lock.Device != nil && *journal.Lock.Device == j.Lock.Device && j.Lock.Inode != 0 && journal.Lock.Inode == j.Lock.Inode &&
		journal.Lock.Nlink == 1 && journal.Lock.Bytes != nil && *journal.Lock.Bytes == 0
}

func (want snajpagentOutgoingRecoveryEvidence) matchesIssue(record snajpagentStoppedRecovery, intentSHA string, addresses []string) bool {
	raw, err := readRecoveryProof(want.Attempt, "intent.json", intentSHA)
	var intent snajpagentOutgoingIntent
	if err != nil || decodeCreationJSON(raw, &intent) != nil || intent.Slug != want.Slug ||
		intent.RoomState != "closing" || intent.Host != record.Predecessor || intent.Operation != record.Operation ||
		intent.TargetSHA256 != record.TargetSHA256 || intent.BackupSHA256 != record.PreservationSHA256 ||
		!slices.Equal(intent.Seats, addresses) {
		return false
	}
	// The stock producer uses these two literal keys. The struct decoder
	// otherwise accepts case aliases, even beside an exact spelling.
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for key := range fields {
		if key != "planSHA256" && strings.EqualFold(key, "planSHA256") ||
			key != "adapterSHA256" && strings.EqualFold(key, "adapterSHA256") {
			return false
		}
	}
	if want.StockPlanSHA256 == "" && want.StockAdapterSHA256 == "" {
		if intent.PlanSHA256 != nil || intent.AdapterSHA256 != nil {
			return false
		}
	} else if !messageDigestPattern.MatchString(want.StockPlanSHA256) || !messageDigestPattern.MatchString(want.StockAdapterSHA256) ||
		string(intent.PlanSHA256) != `"`+want.StockPlanSHA256+`"` ||
		string(intent.AdapterSHA256) != `"`+want.StockAdapterSHA256+`"` {
		return false
	}
	// The possible-issue marker is the producer's compact, sorted JSON plus LF.
	host := record.Predecessor
	marker, err := json.Marshal(map[string]any{
		"host": map[string]string{
			"BootID": host.BootID, "ControlGroup": host.ControlGroup, "Digest": host.Digest,
			"InstanceID": host.InstanceID, "InvocationID": host.InvocationID, "RequestID": host.RequestID,
		},
		"intentSHA256": intentSHA,
		"kind":         "sysinfo-stop-possible",
	})
	if err != nil {
		return false
	}
	_, err = readRecoveryProof(want.Attempt, "stop.possibly-issued.json", planDigest(string(marker)+"\n"))
	return err == nil
}

func matchSnajpagentOutgoingBackup(ctx context.Context, attempt *os.File, digest string, manifest []byte,
	preserved snajpagentOutgoingPreservation,
) bool {
	backup, err := openRetainedSnajpagentFile(attempt, "backup")
	if err != nil {
		return false
	}
	defer backup.Close()
	var before, named unix.Stat_t
	if unix.Fstat(int(backup.Fd()), &before) != nil ||
		!matchesRecoveryDirectory(backup, []string{"backup.json", "delivery.json", "inventory.json", "files.tar"}) {
		return false
	}
	raw, err := readRecoveryProof(backup, "backup.json", digest)
	if err != nil || !bytes.Equal(raw, manifest) {
		return false
	}
	for _, file := range []struct{ name, digest string }{
		{"delivery.json", preserved.DeliverySHA256},
		{"inventory.json", preserved.InventorySHA256},
		{"files.tar", preserved.FilesSHA256},
	} {
		if ctx.Err() != nil || !matchSnajpagentOutgoingBackupFile(backup, file.name, file.digest) {
			return false
		}
	}
	return unix.Fstatat(int(attempt.Fd()), "backup", &named, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		before.Dev == named.Dev && before.Ino == named.Ino && before.Ctim == named.Ctim
}

// Use one streaming read of each already reopened member. In particular,
// files.tar can exceed the private JSON record limit.
func matchSnajpagentOutgoingBackupFile(directory *os.File, name, digest string) bool {
	file, err := openRetainedSnajpagentFile(directory, name)
	if err != nil {
		return false
	}
	defer file.Close()
	var before, after, named unix.Stat_t
	if unix.Fstat(int(file.Fd()), &before) != nil || before.Mode != unix.S_IFREG|0o600 ||
		before.Uid != uint32(os.Geteuid()) || before.Nlink != 1 || before.Size <= 0 {
		return false
	}
	hash := sha256.New()
	_, err = io.CopyN(hash, file, before.Size)
	return err == nil && hex.EncodeToString(hash.Sum(nil)) == digest &&
		unix.Fstat(int(file.Fd()), &after) == nil &&
		unix.Fstatat(int(directory.Fd()), name, &named, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		before.Dev == named.Dev && before.Ino == named.Ino && before.Ctim == named.Ctim &&
		before.Ctim == after.Ctim && before.Size == after.Size && before.Size == named.Size
}
