package ownerlaunch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestManagedStartupWitness(t *testing.T) {
	snapshot := JournalSnapshot{Owner: Owner{SessionID: observeSession, InstanceID: observeInstance},
		Directory: JournalFileID{Device: 1, Inode: 2}, Journal: JournalFileID{Device: 1, Inode: 3},
		Sequence: 4, End: 128, SHA256: observeDigest}
	lock := JournalFileID{Device: 1, Inode: 4}
	record := managedStartupRecord{Schema: 1, Session: snapshot.Owner.SessionID, Instance: snapshot.Owner.InstanceID,
		Directory: managedStartupFileID(snapshot.Directory), Journal: managedStartupFileID(snapshot.Journal), Lock: managedStartupFileID(lock),
		Startup:      sessionview.DirectWatermark{Sequence: 1, End: 64, SHA256: observeDigest},
		AuthRevision: strings.Repeat("d", 32) + ".1.2.3.4"}
	// Keep this independent of the Go decoder's JSON tags. The native writer
	// stores file IDs as decimal strings and startup coordinates as numbers.
	encode := func(value managedStartupRecord) []byte {
		return []byte(fmt.Sprintf(`{"schema":%d,"session":%q,"instance":%q,`+
			`"directory":{"dev":"%d","ino":"%d"},"lock":{"dev":"%d","ino":"%d"},`+
			`"journal":{"dev":"%d","ino":"%d"},"startup":{"seq":%d,"end":%d,"sha256":%q},`+
			`"auth_revision":%q}`+"\n", value.Schema, value.Session, value.Instance,
			value.Directory.Device, value.Directory.Inode, value.Lock.Device, value.Lock.Inode,
			value.Journal.Device, value.Journal.Inode, value.Startup.Sequence, value.Startup.End,
			value.Startup.SHA256, value.AuthRevision))
	}
	resolved, err := decodeManagedStartupWitness(encode(record), snapshot, lock, 2, sessionview.StartupAnchor{}, "")
	digest := sha256.Sum256([]byte(record.AuthRevision))
	if err != nil || resolved.Startup != record.Startup || resolved.AuthRevisionSHA256 != hex.EncodeToString(digest[:]) {
		t.Fatal("original startup did not yield a bound revision digest")
	}
	same := JournalFileID{Device: 1, Inode: 2}
	if resolved.NamedAuthRevisionChanged(same, unix.Timespec{Sec: 3, Nsec: 4}) ||
		!resolved.NamedAuthRevisionChanged(same, unix.Timespec{Sec: 3, Nsec: 5}) ||
		!resolved.NamedAuthRevisionChanged(JournalFileID{Device: 1, Inode: 3}, unix.Timespec{Sec: 3, Nsec: 4}) ||
		resolved.NamedAuthRevisionChanged(JournalFileID{}, unix.Timespec{Sec: 3, Nsec: 4}) {
		t.Fatal("named file must conclusively differ from the startup revision")
	}
	anchor := sessionview.StartupAnchor{
		Sequence: record.Startup.Sequence, End: record.Startup.End, SHA256: record.Startup.SHA256,
		ContextSHA256: observeDigest,
	}
	if peer, err := decodeManagedStartupWitness(encode(record), snapshot, lock, 0, anchor, ""); err != nil || peer != resolved {
		t.Fatal("exact peer startup did not bind the same immutable witness")
	}
	later := record
	later.Startup = sessionview.DirectWatermark{Sequence: 4, End: 128, SHA256: observeDigest}
	if peer, err := decodeManagedStartupWitness(encode(later), snapshot, lock, 0, anchor, ""); err != nil || peer.Startup != later.Startup {
		t.Fatal("later peer auth witness did not retain its distinct pinned startup cut")
	}
	t.Run("successor at exact handoff", func(t *testing.T) {
		cut := "1:2:1:4:1:3:4:128:" + observeDigest + ":2:" + observeInstance + ":" + record.AuthRevision
		read := func(value string, pin JournalSnapshot) error {
			_, err := decodeManagedStartupWitness(encode(later), pin, lock, 0, sessionview.StartupAnchor{}, value)
			return err
		}
		advanced := snapshot
		advanced.Sequence++
		advanced.End += 16
		if read(cut, snapshot) != nil || read(cut, advanced) != nil {
			t.Fatal("resume cut at or before the current head was refused")
		}
		for _, bad := range []string{
			"", "invalid", strings.Replace(cut, "1:2:", "1:7:", 1),
			strings.Replace(cut, "1:4:", "1:7:", 1), strings.Replace(cut, "1:3:", "1:7:", 1),
			strings.Replace(cut, ":128:", ":127:", 1), strings.Replace(cut, observeDigest, strings.Repeat("b", 64), 1),
			strings.TrimSuffix(cut, ":"+record.AuthRevision), cut + "1",
		} {
			if read(bad, advanced) == nil {
				t.Fatal("changed resume evidence was accepted")
			}
		}
		diverged := snapshot
		diverged.SHA256 = strings.Repeat("e", 64)
		if read(cut, diverged) == nil {
			t.Fatal("divergent current head accepted")
		}
	})
	later.Startup.End++
	if _, err := decodeManagedStartupWitness(encode(later), snapshot, lock, 0, anchor, ""); err == nil {
		t.Fatal("auth witness after the pinned tip was accepted")
	}
	anchor.End++
	if _, err := decodeManagedStartupWitness(encode(record), snapshot, lock, 0, anchor, ""); err == nil {
		t.Fatal("different peer startup cut was accepted")
	}
	for _, tc := range []struct {
		name   string
		change func(*managedStartupRecord)
	}{
		{"wrong instance", func(rec *managedStartupRecord) { rec.Instance = rec.Session }},
		{"wrong directory", func(rec *managedStartupRecord) { rec.Directory.Inode++ }},
		{"wrong journal", func(rec *managedStartupRecord) { rec.Journal.Inode++ }},
		{"wrong lock", func(rec *managedStartupRecord) { rec.Lock.Inode++ }},
		{"startup at initial input", func(rec *managedStartupRecord) { rec.Startup.Sequence++ }},
		{"startup past bound", func(rec *managedStartupRecord) { rec.Startup.End = snapshot.End + 1 }},
		{"missing auth revision", func(rec *managedStartupRecord) { rec.AuthRevision = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := record
			tc.change(&changed)
			if _, err := decodeManagedStartupWitness(encode(changed), snapshot, lock, 2, sessionview.StartupAnchor{}, ""); err == nil {
				t.Fatal("ineligible startup evidence admitted")
			}
		})
	}

	t.Run("live lock and names", func(t *testing.T) {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		group, err := workerCgroup(int32(os.Getpid()))
		if err != nil || group == "/" {
			t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
		}
		boot, err := currentBootID()
		if err != nil {
			t.Fatal(err)
		}
		dotdir := t.TempDir()
		directory := filepath.Join(dotdir, "sessions", observeSession)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "journal.bin"), make([]byte, 256), 0o600); err != nil {
			t.Fatal(err)
		}
		owner, _ := startJournalFixture(t, executable, directory, "history stable", boot, 1)
		_, pin, _, err := PinHistoryJournal(t.Context(), dotdir, executable, owner, group)
		if err != nil || pin == nil {
			t.Fatalf("working source was not pinned: %v", err)
		}
		defer pin.Close()
		live, err := pin.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		var stat unix.Stat_t
		if err := unix.Lstat(filepath.Join(directory, "lock"), &stat); err != nil {
			t.Fatal(err)
		}
		dirFile, journalFile, err := pin.EvidenceFiles()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dirFile.Close(); _ = journalFile.Close() })
		dirID, dirErr := privateJournalFD(dirFile, unix.S_IFDIR)
		journalID, journalErr := privateJournalFD(journalFile, unix.S_IFREG)
		if dirErr != nil || journalErr != nil || dirID != live.Directory || journalID != live.Journal {
			t.Fatal("chain proof did not receive the original pinned files")
		}
		record.Directory, record.Journal, record.Lock = managedStartupFileID(live.Directory),
			managedStartupFileID(live.Journal), managedStartupFileID(journalFileID(&stat))
		path := filepath.Join(directory, managedStartupWitnessName)
		if err := os.WriteFile(path, encode(record), 0o600); err != nil {
			t.Fatal(err)
		}
		first, err := pin.ReadManagedStartupWitness(2)
		if err != nil || first.Startup != record.Startup || first.AuthRevisionSHA256 != resolved.AuthRevisionSHA256 {
			t.Fatalf("live private witness did not match startup: %v", err)
		}
		if err := os.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, encode(record), 0o600); err != nil {
			t.Fatal(err)
		}
		second, err := pin.ReadManagedStartupWitness(2)
		if err != nil || second == first || second.AuthRevisionSHA256 != first.AuthRevisionSHA256 {
			t.Fatal("identical data at a replacement name inherited witness identity")
		}
	})
}
