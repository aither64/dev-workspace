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
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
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
	options.kind, options.continuation = "archive", true
	scope, err := openSnajpagentArchiveCommand(options)
	if err != nil {
		return err
	}
	defer scope.close()
	pair, err := scope.shutdownPair, scope.shutdownErr
	if errors.Is(err, os.ErrNotExist) {
		sidecar, err := readSnajpagentCompletedArchiveSidecar(options)
		if err != nil {
			return errSnajpagentArchive
		}
		if budget := snajpagentArchiveBudget(options, &sidecar.record); budget > 30*time.Second {
			scope.extendDeadline(budget)
		}
		proof := scope.preflightOptions(nil)
		proof.ArchivedFrom = options.operation
		archived, err := portalweb.ProveSnajpagentArchivedStopped(scope.ctx, proof)
		if err != nil || !reflect.DeepEqual(archived, sidecar.record) {
			return errSnajpagentArchive
		}
		return json.NewEncoder(os.Stdout).Encode(archived)
	}
	if err != nil || scope.check(scope.ctx) != nil {
		return errSnajpagentArchive
	}
	scope.archivePrivacyPending = pair.allowsPendingArchivePrivacy(options)
	if pair.reconcile() != nil {
		return errSnajpagentArchive
	}
	scope.archiveFinalizedAt, _ = pair.journal.value["finalized_at"].(string)
	return continueSnajpagentShutdown(scope, pair)
}

func readSnajpagentCompletedArchiveSidecar(options snajpagentArchiveOptions) (snajpagentArchiveDocument, error) {
	root := filepath.Join(options.workspace, "worktrees", ".locks")
	sidecar, err := readSnajpagentArchiveDocument(filepath.Join(root, options.slug+".archive-cleanup.json"), 5, options)
	if err != nil || sidecar.value["completed"] != true || sidecar.record.Phase != "drained" {
		return snajpagentArchiveDocument{}, errSnajpagentArchive
	}
	return sidecar, nil
}

func (pair *snajpagentArchivePair) allowsPendingArchivePrivacy(options snajpagentArchiveOptions) bool {
	if options.kind != "archive" || !options.continuation || options.worktree || options.archivedFrom != "" ||
		pair.journal.record.Phase != "drained" || pair.journal.record.OperationID != options.operation ||
		pair.sidecar.value["completed"] != false ||
		!reflect.DeepEqual(pair.journal.record, pair.sidecar.record) {
		return false
	}
	phase := pair.journal.value["phase"]
	return phase == "clusters_released" || phase == "tracking_archived"
}

func continueSnajpagentShutdown(scope *snajpagentArchiveCommandScope, pair *snajpagentArchivePair) error {
	options := scope.options
	// The caller holds exclusive lifecycle authority. No remote run must
	// finish before we retire the recipient.
	monitors := monitoroperation.ManagedStore{Root: options.stateRoot, Workspace: options.workspace}
	if err := monitors.Detach(scope.ctx, options.slug); err != nil {
		return err
	}
	record := pair.journal.record
	if record.Cohort != nil {
		return continueSnajpagentCohortShutdown(scope, pair)
	}
	if record.Phase == "sampled" && record.CompletedResume != nil && !archiveCohortFitsTerminalPair(pair) {
		return errSnajpagentArchive
	}
	if options.archivedFrom != "" {
		if record.Phase != "drained" || scope.recoverDrain(record) != nil {
			return errSnajpagentArchive
		}
		return json.NewEncoder(os.Stdout).Encode(record)
	}
	if record.Sample.CommunicationSHA256 != "" && record.Phase == "sampled" {
		record.Phase = "quiescing"
		if err := pair.persist(record); err != nil {
			return err
		}
	}
	if record.Phase == "quiescing" {
		if err := scope.quiesceCommunication(record); err != nil {
			return err
		}
	}
	fresh := false
	if record.Phase == "sampled" || record.Phase == "quiescing" || record.Phase == "bound" {
		sample, err := scope.preflight(&record)
		if err != nil || sample != record.Sample {
			return errSnajpagentArchive
		}
		if err := prepareSnajpagentSolo(scope.ctx, pair, scope.check, ownerlaunch.PrepareShutdown); err != nil {
			return err
		}
		record = pair.journal.record
		fresh = true
	}
	if record.Phase == "rejected" {
		return errSnajpagentArchive
	}
	if record.Phase == "prepared" {
		proof := scope.preflightOptions(&record.Sample)
		proof.ExpectedRecord = &record
		if portalweb.DrainSnajpagentArchive(scope.ctx, proof, fresh) != nil || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
		record.Phase, record.Drained = "drained", &record.Sample.Target
		if err := pair.persist(record); err != nil {
			return errSnajpagentArchive
		}
	}
	if record.Phase != "drained" || !record.Valid(options.operation, options.workspace, options.slug) ||
		scope.recoverDrain(record) != nil || scope.check(scope.ctx) != nil {
		return errSnajpagentArchive
	}
	return json.NewEncoder(os.Stdout).Encode(record)
}

func prepareSnajpagentSolo(ctx context.Context, pair *snajpagentArchivePair, check func(context.Context) error, prepare prepareSnajpagentWriter) error {
	record := pair.journal.record
	fresh := record.Phase != "bound"
	var bind func(context.Context, sessionview.PrepareShutdownRequest) error
	if fresh {
		bind = func(ctx context.Context, request sessionview.PrepareShutdownRequest) error {
			if ctx.Err() != nil || check(ctx) != nil {
				return errSnajpagentArchive
			}
			record.Phase, record.Request = "bound", request
			return pair.persist(record)
		}
	}
	request, receipt, err := prepare(ctx, record.Sample.Journal.JournalSnapshot, record.Sample.ControlGroup, record.Request, fresh, bind)
	if err != nil || check(ctx) != nil || request != pair.journal.record.Request {
		return errSnajpagentArchive
	}
	switch receipt.Status {
	case sessionview.Prepared:
		record.Phase = "prepared"
	case sessionview.Rejected:
		record.Phase = "rejected"
	default:
		return errSnajpagentArchive
	}
	record.Receipt = &receipt
	if !record.Valid(record.OperationID, record.Sample.Target.Session.Workspace, record.Sample.Target.Session.Slug) ||
		pair.persist(record) != nil {
		return errSnajpagentArchive
	}
	return nil
}

func loadSnajpagentShutdownPair(options snajpagentArchiveOptions) (*snajpagentArchivePair, error) {
	if options.kind == "delete" {
		return loadSnajpagentDeletePair(options)
	}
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
	if err := pair.checkAgreement([]string{"workspace", "slug", "operation_id", "mode", "finalized_at", "target_tracking_sha256", "retained_thread_id", "codex_targets"}); err != nil {
		return nil, err
	}
	return pair, nil
}

func (pair *snajpagentArchivePair) checkAgreement(keys []string) error {
	for _, key := range keys {
		left, lok := pair.journal.value[key]
		right, rok := pair.sidecar.value[key]
		if lok != rok || !reflect.DeepEqual(left, right) {
			return errSnajpagentArchive
		}
	}
	if !reflect.DeepEqual(pair.journal.record, pair.sidecar.record) && !archiveRecordNext(pair.journal.record, pair.sidecar.record) {
		return errSnajpagentArchive
	}
	return nil
}

func (pair *snajpagentArchivePair) reconcile() error {
	if reflect.DeepEqual(pair.journal.record, pair.sidecar.record) {
		return nil
	}
	// Publication is sidecar first. If the caller was interrupted between the
	// two renames, complete only that already validated transition.
	if err := writeSnajpagentArchiveDocument(&pair.journal, pair.sidecar.record); err != nil {
		return err
	}
	pair.journal.record = pair.sidecar.record
	return nil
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
		document["slug"] != options.slug || document["operation_id"] != options.operation {
		return snajpagentArchiveDocument{}, errSnajpagentArchive
	}
	recordOperation := options.operation
	if options.kind == "delete" {
		if (document["phase"] != "thread_retiring" && document["phase"] != "thread_retired" && document["phase"] != "clusters_released") ||
			document["state"] != "prepared" || document["codex_targets"] != nil ||
			(document["tracking"] != "work" || document["snajpagent_archive_operation"] != nil) &&
				(document["tracking"] != "archive" || options.archivedFrom == "" || document["snajpagent_archive_operation"] != options.archivedFrom) {
			return snajpagentArchiveDocument{}, errSnajpagentArchive
		}
		if options.archivedFrom != "" {
			recordOperation = options.archivedFrom
		}
	} else {
		finalized, _ := document["finalized_at"].(string)
		_, timeErr := time.Parse(time.RFC3339, finalized)
		_, rootRecorded := document["retained_thread_id"]
		phase, hasPhase := document["phase"]
		if document["mode"] != "archived" || timeErr != nil || !rootRecorded || document["retained_thread_id"] != nil {
			return snajpagentArchiveDocument{}, errSnajpagentArchive
		}
		if schema == 5 {
			if _, completed := document["completed"].(bool); hasPhase || document["sealed"] != true || !completed {
				return snajpagentArchiveDocument{}, errSnajpagentArchive
			}
		} else if named, ok := phase.(string); !ok || !session.ValidLifecyclePhase("archive", named) {
			return snajpagentArchiveDocument{}, errSnajpagentArchive
		}
	}
	raw, err := json.Marshal(document["snajpagent"])
	if err != nil {
		return snajpagentArchiveDocument{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var record snajpagentArchiveRecord
	if decoder.Decode(&record) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
		!record.Valid(recordOperation, options.workspace, options.slug) {
		return snajpagentArchiveDocument{}, errSnajpagentArchive
	}
	advanced := document["phase"] != "prepared"
	if options.kind == "delete" {
		advanced = document["phase"] != "thread_retiring"
	} else if schema == 5 {
		advanced = document["completed"] == true
	}
	if advanced && record.Phase != "drained" {
		return snajpagentArchiveDocument{}, errSnajpagentArchive
	}
	return snajpagentArchiveDocument{path: path, file: ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino},
		value: document, record: record}, nil
}

func handleSnajpagentDelete(args []string, continuation bool) error {
	if len(args) < 1 {
		return errSnajpagentArchive
	}
	archivedFrom := args[0]
	if archivedFrom != "-" && !snajpagentArchiveID.MatchString(archivedFrom) {
		return errSnajpagentArchive
	}
	options, err := parseSnajpagentArchive(args[1:])
	if err != nil {
		return err
	}
	options.kind = "delete"
	if archivedFrom != "-" {
		options.archivedFrom = archivedFrom
	}
	if !continuation {
		return writeSnajpagentShutdownSample(options)
	}
	options.continuation = true
	scope, err := openSnajpagentArchiveCommand(options)
	if err != nil {
		return err
	}
	defer scope.close()
	pair := scope.shutdownPair
	if scope.shutdownErr != nil || scope.check(scope.ctx) != nil || pair.reconcile() != nil {
		return errSnajpagentArchive
	}
	return continueSnajpagentShutdown(scope, pair)
}

func loadSnajpagentDeletePair(options snajpagentArchiveOptions) (*snajpagentArchivePair, error) {
	journal, err := readSnajpagentArchiveDocument(filepath.Join(options.workspace, "worktrees", ".locks", options.slug+".removal.json"), 3, options)
	if err != nil {
		return nil, errSnajpagentArchive
	}
	recovery, ok := journal.value["recovery"].(string)
	root := userstate.WorkspaceDirectory(options.stateRoot, "removed", options.workspace)
	if !ok || filepath.Dir(recovery) != root || !strings.Contains(filepath.Base(recovery), "-"+options.slug+"-") {
		return nil, errSnajpagentArchive
	}
	var directory unix.Stat_t
	if unix.Lstat(recovery, &directory) != nil || directory.Mode&unix.S_IFMT != unix.S_IFDIR ||
		directory.Mode&0o777 != 0o700 || directory.Uid != uint32(os.Geteuid()) {
		return nil, errSnajpagentArchive
	}
	metadata, err := readSnajpagentArchiveDocument(filepath.Join(recovery, "recovery.json"), 3, options)
	if err != nil {
		return nil, errSnajpagentArchive
	}
	pair := &snajpagentArchivePair{journal: journal, sidecar: metadata}
	if err := pair.checkAgreement([]string{"workspace", "slug", "operation_id", "state", "phase", "tracking", "force",
		"recovery", "created_at", "snajpagent_archive_operation", "snajpagent_selectors", "snajpagent_tracking"}); err != nil {
		return nil, errSnajpagentArchive
	}
	return pair, nil
}

func archiveRecordNext(before, after snajpagentArchiveRecord) bool {
	if before.Cohort != nil || after.Cohort != nil {
		return after.AdvancesCohort(before)
	}
	if before.Schema != after.Schema || before.OperationID != after.OperationID || before.Sample != after.Sample ||
		!reflect.DeepEqual(before.CompletedResume, after.CompletedResume) ||
		before.Request.Owner != after.Request.Owner || before.Request.RequestID != after.Request.RequestID ||
		before.Request.Watermark != after.Request.Watermark ||
		before.Request.Generation != 0 && before.Request.Generation != after.Request.Generation ||
		before.Receipt != nil && !reflect.DeepEqual(before.Receipt, after.Receipt) {
		return false
	}
	communication := before.Sample.CommunicationSHA256 != ""
	return before.Phase == "sampled" && ((!communication && after.Phase == "bound") || (communication && after.Phase == "quiescing")) ||
		communication && before.Phase == "quiescing" && after.Phase == "bound" ||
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
		result := []any{}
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
