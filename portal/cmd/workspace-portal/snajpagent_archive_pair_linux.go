//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const snajpagentArchivePairLimit = 1 << 20

type snajpagentArchiveDocument struct {
	path   string
	file   ownerlaunch.JournalFileID
	value  map[string]any
	record snajpagentArchiveRecord
}

type snajpagentArchivePair struct {
	journal, sidecar snajpagentArchiveDocument
}

func handleSnajpagentArchiveContinue(args []string) error {
	options, err := parseSnajpagentArchive(args)
	if err != nil {
		return err
	}
	scope, err := openSnajpagentArchiveCommand(options)
	if err != nil {
		return err
	}
	defer scope.close()
	pair, err := readSnajpagentArchivePair(options)
	if err != nil {
		return errSnajpagentArchive
	}
	record := pair.journal.record
	sample, err := scope.preflight(nil)
	if err != nil || !reflect.DeepEqual(sample, record.Sample) {
		return errSnajpagentArchive
	}
	if record.Phase == "sampled" || record.Phase == "bound" {
		fresh := record.Phase == "sampled"
		request, receipt, err := ownerlaunch.PrepareShutdown(scope.ctx, record.Sample.Journal.JournalSnapshot,
			record.Sample.ControlGroup, record.Request, fresh,
			func(ctx context.Context, request sessionview.PrepareShutdownRequest) error {
				if !fresh || ctx.Err() != nil || scope.check(ctx) != nil {
					return errSnajpagentArchive
				}
				record.Phase, record.Request = "bound", request
				return pair.persist(record)
			})
		record.Request = request
		if err != nil || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
		switch receipt.Status {
		case sessionview.Prepared:
			record.Phase, record.Receipt = "prepared", &receipt
		case sessionview.Rejected:
			record.Phase, record.Receipt = "rejected", &receipt
		default:
			return errSnajpagentArchive
		}
		if err := pair.persist(record); err != nil {
			return errSnajpagentArchive
		}
	}
	if record.Phase == "rejected" {
		return errSnajpagentArchive
	}
	if record.Phase == "prepared" {
		sample, err := scope.preflight(&record.Sample.Target)
		if err != nil {
			if scope.recoverDrain(record.Sample) != nil {
				return errSnajpagentArchive
			}
		} else if !reflect.DeepEqual(sample, record.Sample) {
			return errSnajpagentArchive
		}
		record.Phase, record.Drained = "drained", &record.Sample.Target
		if err := pair.persist(record); err != nil {
			return errSnajpagentArchive
		}
	}
	if record.Phase != "drained" || !record.Valid(options.operation, options.workspace, options.slug) || scope.check(scope.ctx) != nil {
		return errSnajpagentArchive
	}
	return json.NewEncoder(os.Stdout).Encode(record)
}

func readSnajpagentArchivePair(options snajpagentArchiveOptions) (*snajpagentArchivePair, error) {
	root := filepath.Join(options.workspace, "worktrees", ".locks")
	pair := &snajpagentArchivePair{}
	var err error
	pair.journal, err = readSnajpagentArchiveDocument(filepath.Join(root, options.slug+".archive.json"), 6, options)
	if err != nil {
		return nil, err
	}
	pair.sidecar, err = readSnajpagentArchiveDocument(filepath.Join(root, options.slug+".archive-cleanup.json"), 5, options)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"workspace", "slug", "operation_id", "mode", "finalized_at", "target_tracking_sha256", "retained_thread_id", "codex_targets"} {
		left, lok := pair.journal.value[key]
		right, rok := pair.sidecar.value[key]
		if lok != rok || !reflect.DeepEqual(left, right) {
			return nil, errSnajpagentArchive
		}
	}
	if reflect.DeepEqual(pair.journal.record, pair.sidecar.record) {
		return pair, nil
	}
	if !archiveRecordNext(pair.journal.record, pair.sidecar.record) {
		return nil, errSnajpagentArchive
	}
	// Publication is sidecar first. If the caller was interrupted between the
	// two renames, complete only that already validated transition.
	pair.journal.record = pair.sidecar.record
	if err := writeSnajpagentArchiveDocument(&pair.journal, pair.sidecar.record); err != nil {
		return nil, err
	}
	return pair, nil
}

func readSnajpagentArchiveDocument(path string, schema int, options snajpagentArchiveOptions) (snajpagentArchiveDocument, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return snajpagentArchiveDocument{}, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o777 != 0o600 ||
		stat.Uid != uint32(os.Geteuid()) || stat.Size <= 0 || stat.Size > snajpagentArchivePairLimit {
		return snajpagentArchiveDocument{}, errSnajpagentArchive
	}
	data, err := io.ReadAll(io.LimitReader(file, snajpagentArchivePairLimit+1))
	if err != nil || len(data) > snajpagentArchivePairLimit {
		return snajpagentArchiveDocument{}, errSnajpagentArchive
	}
	value, err := decodeUniqueArchiveJSON(data)
	if err != nil {
		return snajpagentArchiveDocument{}, err
	}
	document, ok := value.(map[string]any)
	if !ok || document["schema"] != json.Number(fmt.Sprint(schema)) || document["workspace"] != options.workspace ||
		document["slug"] != options.slug || document["operation_id"] != options.operation || document["mode"] != "archived" ||
		document["phase"] != "prepared" {
		return snajpagentArchiveDocument{}, errSnajpagentArchive
	}
	raw, err := json.Marshal(document["snajpagent"])
	if err != nil {
		return snajpagentArchiveDocument{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var record snajpagentArchiveRecord
	if decoder.Decode(&record) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
		!record.Valid(options.operation, options.workspace, options.slug) {
		return snajpagentArchiveDocument{}, errSnajpagentArchive
	}
	return snajpagentArchiveDocument{path: path, file: ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino},
		value: document, record: record}, nil
}

func archiveRecordNext(before, after snajpagentArchiveRecord) bool {
	if before.Schema != after.Schema || before.OperationID != after.OperationID || before.Sample != after.Sample ||
		before.Request.Owner != after.Request.Owner || before.Request.RequestID != after.Request.RequestID ||
		before.Request.Watermark != after.Request.Watermark {
		return false
	}
	return before.Phase == "sampled" && after.Phase == "bound" ||
		before.Phase == "bound" && (after.Phase == "prepared" || after.Phase == "rejected") ||
		before.Phase == "prepared" && after.Phase == "drained"
}

func (p *snajpagentArchivePair) persist(record snajpagentArchiveRecord) error {
	if !archiveRecordNext(p.journal.record, record) && !reflect.DeepEqual(p.journal.record, record) {
		return errSnajpagentArchive
	}
	if err := writeSnajpagentArchiveDocument(&p.sidecar, record); err != nil {
		return err
	}
	if err := writeSnajpagentArchiveDocument(&p.journal, record); err != nil {
		return err
	}
	p.sidecar.record, p.journal.record = record, record
	return nil
}

func writeSnajpagentArchiveDocument(document *snajpagentArchiveDocument, record snajpagentArchiveRecord) error {
	var current unix.Stat_t
	if err := unix.Lstat(document.path, &current); err != nil || current.Mode&unix.S_IFMT != unix.S_IFREG ||
		current.Mode&0o777 != 0o600 || current.Uid != uint32(os.Geteuid()) ||
		(ownerlaunch.JournalFileID{Device: uint64(current.Dev), Inode: current.Ino}) != document.file {
		return errSnajpagentArchive
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	value, err := decodeUniqueArchiveJSON(raw)
	if err != nil {
		return err
	}
	document.value["snajpagent"] = value
	data, err := json.Marshal(document.value)
	if err != nil || len(data)+1 > snajpagentArchivePairLimit {
		return errSnajpagentArchive
	}
	data = append(data, '\n')
	directory := filepath.Dir(document.path)
	temporary, err := os.CreateTemp(directory, ".snajpagent-archive-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := errors.Join(temporary.Sync(), temporary.Close()); err != nil {
		return err
	}
	if err := os.Rename(name, document.path); err != nil {
		return err
	}
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	err = errors.Join(dir.Sync(), dir.Close())
	if err != nil {
		return err
	}
	var updated unix.Stat_t
	if err := unix.Lstat(document.path, &updated); err != nil {
		return err
	}
	document.file = ownerlaunch.JournalFileID{Device: uint64(updated.Dev), Inode: updated.Ino}
	document.record = record
	return nil
}

func decodeUniqueArchiveJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bufio.NewReader(bytes.NewReader(data)))
	decoder.UseNumber()
	value, err := decodeUniqueArchiveValue(decoder)
	if err != nil {
		return nil, err
	}
	if token, err := decoder.Token(); err != io.EOF || token != nil {
		return nil, errSnajpagentArchive
	}
	return value, nil
}

func decodeUniqueArchiveValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return token, nil
	}
	switch delimiter {
	case '{':
		result := map[string]any{}
		for decoder.More() {
			name, err := decoder.Token()
			key, ok := name.(string)
			if err != nil || !ok {
				return nil, errSnajpagentArchive
			}
			if _, present := result[key]; present {
				return nil, errSnajpagentArchive
			}
			value, err := decodeUniqueArchiveValue(decoder)
			if err != nil {
				return nil, err
			}
			result[key] = value
		}
		if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
			return nil, errSnajpagentArchive
		}
		return result, nil
	case '[':
		var result []any
		for decoder.More() {
			value, err := decodeUniqueArchiveValue(decoder)
			if err != nil {
				return nil, err
			}
			result = append(result, value)
		}
		if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
			return nil, errSnajpagentArchive
		}
		return result, nil
	default:
		return nil, errSnajpagentArchive
	}
}
