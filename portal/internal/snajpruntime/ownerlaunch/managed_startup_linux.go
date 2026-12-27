package ownerlaunch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const managedStartupWitnessName = ".managed-cold.json"
const managedStartupWitnessLimit = 2048

// ManagedStartupWitness identifies the original writer's private startup
// record. Only a digest of its credential revision leaves this reader.
// A native chain proof must still match Startup to the pinned journal.
type ManagedStartupWitness struct {
	Startup                sessionview.DirectWatermark
	AuthRevisionSHA256     string
	file, lock             JournalFileID
	authFile               JournalFileID
	authSeconds, authNanos uint64
}

// SourceFiles identifies the startup witness and writer lock for a continued read.
func (w ManagedStartupWitness) SourceFiles() [2]JournalFileID {
	return [2]JournalFileID{w.file, w.lock}
}

// NamedAuthRevisionChanged compares only previously sampled file metadata.
// Equality gives the caller no authority to open or use the login.
func (w ManagedStartupWitness) NamedAuthRevisionChanged(file JournalFileID, ctime unix.Timespec) bool {
	return w.authFile.Inode != 0 && file.Inode != 0 && ctime.Sec > 0 && ctime.Nsec >= 0 &&
		(w.authFile != file || w.authSeconds != uint64(ctime.Sec) || w.authNanos != uint64(ctime.Nsec))
}

type managedStartupFileID struct {
	Device uint64 `json:"dev,string"`
	Inode  uint64 `json:"ino,string"`
}

type managedStartupRecord struct {
	Schema       uint8                       `json:"schema"`
	Session      string                      `json:"session"`
	Instance     string                      `json:"instance"`
	Directory    managedStartupFileID        `json:"directory"`
	Lock         managedStartupFileID        `json:"lock"`
	Journal      managedStartupFileID        `json:"journal"`
	Startup      sessionview.DirectWatermark `json:"startup"`
	AuthRevision string                      `json:"auth_revision"`
}

func (pin *JournalPin) ReadManagedStartupWitness(initialSequence uint64) (ManagedStartupWitness, error) {
	return pin.readManagedStartupWitness(initialSequence, sessionview.StartupAnchor{}, "")
}

// ReadManagedPeerStartupWitness reads the original peer's named auth
// witness. Its cut may follow Ready Startup after the initial metadata.
func (pin *JournalPin) ReadManagedPeerStartupWitness(anchor sessionview.StartupAnchor) (ManagedStartupWitness, error) {
	if !anchor.Valid() {
		return ManagedStartupWitness{}, errJournalCustody
	}
	return pin.readManagedStartupWitness(0, anchor, "")
}

// ReadManagedResumeWitness checks the successor's named startup against the
// admitted launch cut. It does not replace the original Submit or peer Startup.
func (pin *JournalPin) ReadManagedResumeWitness(cut string) (ManagedStartupWitness, error) {
	if !ValidResumeCut(cut) || !ResumeCutHasAuthRevision(cut) {
		return ManagedStartupWitness{}, errJournalCustody
	}
	return pin.readManagedStartupWitness(0, sessionview.StartupAnchor{}, cut)
}

func (pin *ActiveJournalPin) ReadManagedResumeWitness(cut string) (ManagedStartupWitness, error) {
	if pin == nil {
		return ManagedStartupWitness{}, errJournalCustody
	}
	return pin.pin.ReadManagedResumeWitness(cut)
}

func (pin *JournalPin) readManagedStartupWitness(initialSequence uint64, anchor sessionview.StartupAnchor, resume string) (ManagedStartupWitness, error) {
	if pin == nil {
		return ManagedStartupWitness{}, errJournalCustody
	}
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.journalSource == nil || !pin.currentNames() {
		return ManagedStartupWitness{}, errJournalCustody
	}
	return pin.journalSource.readManagedStartupWitness(initialSequence, anchor, resume)
}

func (pin *ActiveJournalPin) ReadManagedStartupWitness(initialSequence uint64) (ManagedStartupWitness, error) {
	if pin == nil {
		return ManagedStartupWitness{}, errJournalCustody
	}
	return pin.pin.ReadManagedStartupWitness(initialSequence)
}

func (pin *ActiveJournalPin) ReadManagedPeerStartupWitness(anchor sessionview.StartupAnchor) (ManagedStartupWitness, error) {
	if pin == nil {
		return ManagedStartupWitness{}, errJournalCustody
	}
	return pin.pin.ReadManagedPeerStartupWitness(anchor)
}

func (source *journalSource) readManagedStartupWitness(initialSequence uint64, anchor sessionview.StartupAnchor, resume string) (ManagedStartupWitness, error) {
	var empty ManagedStartupWitness
	file, err := openStoppedAt(source.directory, managedStartupWitnessName, unix.O_NONBLOCK)
	if err != nil {
		return empty, errJournalCustody
	}
	defer file.Close()
	lock, err := openStoppedAt(source.directory, "lock", unix.O_NONBLOCK)
	if err != nil {
		return empty, errJournalCustody
	}
	defer lock.Close()
	lockID, err := privateJournalFD(lock, unix.S_IFREG)
	claim := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if err != nil || unix.FcntlFlock(lock.Fd(), unix.F_GETLK, &claim) != nil ||
		claim.Type != unix.F_WRLCK || claim.Pid != source.snapshot.Owner.PID {
		return empty, errJournalCustody
	}
	var before, after, namedLock unix.Stat_t
	if unix.Fstat(int(file.Fd()), &before) != nil || !privateJournalStat(&before, unix.S_IFREG) ||
		before.Nlink != 1 || before.Size <= 0 || before.Size > managedStartupWitnessLimit {
		return empty, errJournalCustody
	}
	data, err := io.ReadAll(io.LimitReader(file, managedStartupWitnessLimit+1))
	if err != nil || int64(len(data)) != before.Size ||
		unix.Fstatat(int(source.directory.Fd()), managedStartupWitnessName, &after, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		journalFileID(&before) != journalFileID(&after) || before.Ctim != after.Ctim || before.Mtim != after.Mtim ||
		before.Size != after.Size || before.Nlink != after.Nlink ||
		unix.Fstatat(int(source.directory.Fd()), "lock", &namedLock, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		!privateJournalStat(&namedLock, unix.S_IFREG) || journalFileID(&namedLock) != lockID || !source.currentNames() {
		return empty, errJournalCustody
	}
	witness, err := decodeManagedStartupWitness(data, source.snapshot, lockID, initialSequence, anchor, resume)
	witness.file = journalFileID(&before)
	return witness, err
}

func decodeManagedStartupWitness(data []byte, snapshot JournalSnapshot, lock JournalFileID, initialSequence uint64, anchor sessionview.StartupAnchor, resume string) (ManagedStartupWitness, error) {
	var raw managedStartupRecord
	var empty ManagedStartupWitness
	if json.Unmarshal(data, &raw) != nil || raw.Schema != 1 || raw.Session != snapshot.Owner.SessionID ||
		raw.Instance != snapshot.Owner.InstanceID || JournalFileID(raw.Directory) != snapshot.Directory ||
		JournalFileID(raw.Journal) != snapshot.Journal || JournalFileID(raw.Lock) != lock ||
		!validAuthRevision(raw.AuthRevision) || !lowerHex(raw.Startup.SHA256, 64) ||
		raw.Startup.Sequence == 0 ||
		raw.Startup.End == 0 {
		return empty, errJournalCustody
	}
	if resume != "" {
		parts := strings.Split(resume, ":")
		if !ValidResumeCut(resume) || raw.Startup != ResumeCutWatermark(resume) || raw.AuthRevision != parts[len(parts)-1] ||
			(JournalFileID{Device: parseResumeUint(parts[0]), Inode: parseResumeUint(parts[1])}) != snapshot.Directory ||
			(JournalFileID{Device: parseResumeUint(parts[2]), Inode: parseResumeUint(parts[3])}) != lock ||
			(JournalFileID{Device: parseResumeUint(parts[4]), Inode: parseResumeUint(parts[5])}) != snapshot.Journal {
			return empty, errJournalCustody
		}
	}
	if anchor.Valid() || resume != "" {
		bound := sessionview.DirectWatermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256}
		if resume == "" && !anchor.Matches(raw.Startup) || raw.Startup != bound &&
			(raw.Startup.Sequence >= bound.Sequence || raw.Startup.End >= bound.End) {
			return empty, errJournalCustody
		}
	} else if raw.Startup.Sequence >= initialSequence || initialSequence > snapshot.Sequence || raw.Startup.End >= snapshot.End {
		return empty, errJournalCustody
	}
	canonical, err := json.Marshal(raw)
	if err != nil || !bytes.Equal(append(canonical, '\n'), data) {
		return empty, errJournalCustody
	}
	digest := sha256.Sum256([]byte(raw.AuthRevision))
	parts := strings.Split(raw.AuthRevision, ".")
	return ManagedStartupWitness{
		Startup: raw.Startup, AuthRevisionSHA256: hex.EncodeToString(digest[:]), lock: lock,
		authFile:    JournalFileID{Device: parseResumeUint(parts[1]), Inode: parseResumeUint(parts[2])},
		authSeconds: parseResumeUint(parts[3]), authNanos: parseResumeUint(parts[4]),
	}, nil
}
