package web

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

// readSnajpagentRetainedRecoveryLaunches reads only the known original named
// worker records, stages and configs. All other archive entries stay opaque.
func readSnajpagentRetainedRecoveryLaunches(ctx context.Context, attempt *os.File, record snajpagentStoppedRecovery,
	parts map[string]string, original sessionlaunch.LeadCustody, cut sessionlaunch.ManagedResumeCutProof,
	check func(context.Context) error,
) (func(string, int64) ([]byte, error), error) {
	if check == nil || check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	expected := make(map[string]bool)
	for _, seat := range append([]sessionlaunch.SealedResumeWriter{cut.Lead}, cut.Members...) {
		worker := seat.Worker.Worker
		dir := filepath.Join(original.Spec.InstanceDirectory, "members", worker.Member)
		expected[filepath.Join(dir, "worker-launch.json")] = true
		expected[filepath.Join(dir, "requests", worker.RequestID+".json")] = true
		expected[filepath.Join(dir, "config-"+worker.RequestID+".ini")] = true
	}
	names, paths := make(map[string]string), make(map[string]bool)
	for key, logical := range parts {
		if !expected[logical] {
			continue
		}
		if key == "." || !filepath.IsLocal(key) || filepath.Clean(key) != key || paths[logical] {
			return nil, sessionlaunch.ErrHeld
		}
		names[key], paths[logical] = logical, true
	}
	if len(names) != len(expected) {
		return nil, sessionlaunch.ErrHeld
	}
	return readSnajpagentRecoveryLaunchArchive(ctx, attempt, record, names, check)
}

// Original selections contain precisely the three retained leaves per seat.
// The retained decoder requests each name using the independently read Ready ID.
func readSnajpagentOriginalRecoveryLaunches(ctx context.Context, attempt *os.File, record snajpagentStoppedRecovery,
	names map[string]string, instance string, check func(context.Context) error,
) (func(string, int64) ([]byte, error), error) {
	if check == nil || check(ctx) != nil || len(names) != 3*len(record.Seats) {
		return nil, sessionlaunch.ErrHeld
	}
	for name, logical := range names {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name || !strings.HasPrefix(name, "members/") ||
			logical != filepath.Join(instance, name) {
			return nil, sessionlaunch.ErrHeld
		}
	}
	return readSnajpagentRecoveryLaunchArchive(ctx, attempt, record, names, check)
}

func readSnajpagentRecoveryLaunchArchive(ctx context.Context, attempt *os.File, record snajpagentStoppedRecovery,
	names map[string]string, check func(context.Context) error,
) (func(string, int64) ([]byte, error), error) {
	backup, err := openRetainedSnajpagentFile(attempt, "backup")
	if err != nil {
		return nil, err
	}
	defer backup.Close()
	if !privateRecoveryDirectory(backup) {
		return nil, sessionlaunch.ErrHeld
	}
	manifest, err := readRecoveryProof(backup, "backup.json", record.PreservationSHA256)
	var preserved snajpagentOutgoingPreservation
	if err != nil || decodeCreationJSON(manifest, &preserved) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	raw, err := readRecoveryProof(backup, "inventory.json", preserved.InventorySHA256)
	inventory := make(map[string][]json.RawMessage)
	if err != nil || decodeCreationJSON(raw, &inventory) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	file, err := openRetainedSnajpagentFile(backup, "files.tar")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stamp := func(want unix.Stat_t) bool {
		var fd, named unix.Stat_t
		if unix.Fstat(int(file.Fd()), &fd) != nil ||
			unix.Fstatat(int(backup.Fd()), "files.tar", &named, unix.AT_SYMLINK_NOFOLLOW) != nil {
			return false
		}
		fd.Atim, named.Atim = want.Atim, want.Atim
		return want == fd && want == named
	}
	var info unix.Stat_t
	if unix.Fstat(int(file.Fd()), &info) != nil || info.Mode != unix.S_IFREG|0600 || info.Nlink != 1 ||
		info.Uid != uint32(os.Geteuid()) || info.Size <= 0 {
		return nil, sessionlaunch.ErrHeld
	}
	digest := sha256.New()
	body := io.TeeReader(io.NewSectionReader(file, 0, info.Size), digest)
	reader, records := tar.NewReader(body), make(map[string][]byte)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		head, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		logical, wanted := names[head.Name]
		if !wanted {
			continue
		}
		row := inventory[head.Name]
		var saved [9]int64
		var kind, hash string
		if len(row) != 3 || json.Unmarshal(row[0], &saved) != nil || json.Unmarshal(row[1], &kind) != nil ||
			json.Unmarshal(row[2], &hash) != nil || kind != "0" || head.Typeflag != tar.TypeReg ||
			head.Size <= 0 || head.Size > 1<<20 || head.Size != saved[5] ||
			saved[2] != unix.S_IFREG|0600 || saved[3] != int64(os.Geteuid()) ||
			head.Mode != 0600 || head.Uid != os.Geteuid() || records[logical] != nil {
			return nil, sessionlaunch.ErrHeld
		}
		contents, err := io.ReadAll(reader)
		if err != nil || int64(len(contents)) != head.Size || planDigest(string(contents)) != hash {
			return nil, sessionlaunch.ErrHeld
		}
		records[logical] = contents
	}
	if _, err := io.Copy(io.Discard, body); err != nil || len(records) != len(names) ||
		hex.EncodeToString(digest.Sum(nil)) != preserved.FilesSHA256 || !stamp(info) || check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	return func(logical string, limit int64) ([]byte, error) {
		value := records[logical]
		if len(value) == 0 || int64(len(value)) > limit || ctx.Err() != nil {
			return nil, sessionlaunch.ErrHeld
		}
		return value, nil
	}, nil
}
