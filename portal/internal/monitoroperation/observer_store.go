package monitoroperation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

func (s *Store) observerPath(id string) (string, error) {
	if !validID(id) {
		return "", errors.New("invalid monitor observer identity")
	}
	return filepath.Join(s.directory, "observers", id+".json"), nil
}

// Native and observer records share the original per-ID lock to reject collisions.
type observerTransaction struct {
	record *ObserverRecord
	native *Operation
	before *ObserverRecord
	store  *Store
	file   *os.File
}

func (tx *observerTransaction) close() {
	if tx.file != nil {
		_ = tx.file.Close()
		tx.file = nil
	}
}

func (s *Store) lockObserver(ctx context.Context, id string, create bool) (*observerTransaction, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	observerPath, _ := s.observerPath(id)
	if create {
		if err := os.MkdirAll(s.directory, 0700); err != nil {
			return nil, err
		}
	} else if _, err := os.Lstat(observerPath); err != nil {
		return nil, err
	}
	f, err := lockFile(ctx, path+".lock")
	if err != nil {
		return nil, err
	}
	tx := &observerTransaction{store: s, file: f}
	if op, err := s.read(path); err == nil {
		tx.native = &op
	} else if !errors.Is(err, os.ErrNotExist) {
		tx.close()
		return nil, err
	}
	if record, err := s.readObserver(observerPath); err == nil {
		tx.record = &record
		copy := cloneObserver(record)
		tx.before = &copy
	} else if !errors.Is(err, os.ErrNotExist) {
		tx.close()
		return nil, err
	}
	if tx.record != nil {
		if err := validateObserverPair(tx.native, *tx.record); err != nil {
			tx.close()
			return nil, err
		}
	} else if !create {
		tx.close()
		return nil, os.ErrNotExist
	}
	return tx, nil
}

func validateObserverPair(native *Operation, record ObserverRecord) error {
	if native != nil {
		return errors.New("duplicate native and direct monitor identity")
	}
	return nil
}

func (s *Store) GetObserver(ctx context.Context, id string) (ObserverRecord, error) {
	tx, err := s.lockObserver(ctx, id, false)
	if err != nil {
		return ObserverRecord{}, err
	}
	defer tx.close()
	return cloneObserver(*tx.record), nil
}

func (s *Store) ListObservers(ctx context.Context, slug string) ([]ObserverRecord, error) {
	return s.listObservers(ctx, slug, s.readObserver)
}

func (s *Store) listObservers(ctx context.Context, slug string, read func(string) (ObserverRecord, error)) ([]ObserverRecord, error) {
	return s.listObserversWithNative(ctx, slug, read, s.read)
}

func (s *Store) listObserversWithNative(ctx context.Context, slug string, read func(string) (ObserverRecord, error), readNative func(string) (Operation, error)) ([]ObserverRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root := filepath.Join(s.directory, "observers")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return []ObserverRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("monitor observer directory is invalid")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	result := []ObserverRecord{}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".observer-") && entry.Type().IsRegular() {
			continue
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			return nil, errors.New("invalid monitor observer entry")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		nativePath, err := s.path(id)
		if err != nil {
			return nil, err
		}
		// Writers publish complete records by atomic rename. Discovery must not
		// wait on their external calls; mutators still lock and revalidate.
		// This snapshot alone does not prove that an admitted effect settled.
		var native *Operation
		if op, err := readNative(nativePath); err == nil {
			native = &op
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		observerPath, _ := s.observerPath(id)
		record, err := read(observerPath)
		if err != nil {
			return nil, err
		}
		if err := validateObserverPair(native, record); err != nil {
			return nil, err
		}
		if slug == "" || record.Owner.Slug == slug {
			result = append(result, record)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func cloneObserver(record ObserverRecord) ObserverRecord {
	data, _ := json.Marshal(record)
	var copy ObserverRecord
	_ = json.Unmarshal(data, &copy)
	return copy
}

// observerView belongs to one maintenance proof, never to the shared Store.
// Every scan discovers entries, checks collisions and reads bounded current bytes.
// Only the strict decode of an identical file's identical bytes can be reused.
type observerView struct {
	store          *Store
	retention      *maintenanceViewCapacity
	validated      map[string]validatedObserver
	reads, decodes uint64
}
type validatedObserver struct {
	info   os.FileInfo
	data   []byte
	record ObserverRecord
}

func newObserverView(store *Store) *observerView {
	return &observerView{store: store, validated: make(map[string]validatedObserver)}
}
func (v *observerView) list(ctx context.Context, slug string) ([]ObserverRecord, error) {
	return v.store.listObservers(ctx, slug, v.read)
}
func (v *observerView) read(path string) (ObserverRecord, error) {
	return v.readContext(context.Background(), path)
}
func (v *observerView) readContext(ctx context.Context, path string) (ObserverRecord, error) {
	if err := ctx.Err(); err != nil {
		return ObserverRecord{}, err
	}
	data, info, err := v.store.readObserverBytes(path)
	if err != nil {
		return ObserverRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObserverRecord{}, err
	}
	v.reads++
	if prior, ok := v.validated[path]; ok && os.SameFile(prior.info, info) && bytes.Equal(prior.data, data) {
		return copyObserverSnapshot(prior.record), nil
	}
	v.decodes++
	record, err := v.store.decodeObserver(path, data)
	if err != nil {
		return ObserverRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObserverRecord{}, err
	}
	// The returned record never aliases the private validated snapshot.
	if _, exists := v.validated[path]; v.retention == nil || !exists && v.retention.keep(len(data)) {
		v.validated[path] = validatedObserver{info: info, data: data, record: copyObserverSnapshot(record)}
	}
	return record, nil
}
func (s *Store) readObserver(path string) (ObserverRecord, error) {
	data, _, err := s.readObserverBytes(path)
	if err != nil {
		return ObserverRecord{}, err
	}
	return s.decodeObserver(path, data)
}
func (s *Store) readObserverBytes(path string) ([]byte, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > maxOperationBytes {
		return nil, nil, errors.New("observer must be a bounded private regular file")
	}
	s.recordReads.Add(1)
	data, err := io.ReadAll(io.LimitReader(f, maxOperationBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxOperationBytes {
		return nil, nil, errors.New("monitor observer exceeds bound")
	}
	return data, info, nil
}
func (s *Store) decodeObserver(path string, data []byte) (ObserverRecord, error) {
	record, err := DecodeObserverRecord(data)
	if err != nil {
		return record, err
	}
	if record.Workspace != s.workspace || filepath.Base(path) != record.ID+".json" {
		return record, errors.New("observer storage identity differs")
	}
	return record, nil
}

// Snapshot copies avoid another JSON decode and do not expose cached pointers.
func observerSnapshotPointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	value := *p
	return &value
}
func copyObserverSnapshot(record ObserverRecord) ObserverRecord {
	record.Source.Argv = slices.Clone(record.Source.Argv)
	record.Source.EnvironmentReferences = slices.Clone(record.Source.EnvironmentReferences)
	record.Remote = observerSnapshotPointer(record.Remote)
	record.Poll = observerSnapshotPointer(record.Poll)
	if record.Poll != nil {
		record.Poll.FinishedAt = observerSnapshotPointer(record.Poll.FinishedAt)
		record.Poll.ExitStatus = observerSnapshotPointer(record.Poll.ExitStatus)
	}
	record.Archive = observerSnapshotPointer(record.Archive)
	record.LocalProof = observerSnapshotPointer(record.LocalProof)
	if record.LocalProof != nil {
		record.LocalProof.Evidence = slices.Clone(record.LocalProof.Evidence)
	}
	record.CanceledAt = observerSnapshotPointer(record.CanceledAt)
	record.Events = copyMonitorEvents(record.Events)
	return record
}

func copyMonitorEvents(events []Event) []Event {
	events = slices.Clone(events)
	for i := range events {
		event := &events[i]
		event.Report.ExitStatus = observerSnapshotPointer(event.Report.ExitStatus)
		event.Report.Evidence = slices.Clone(event.Report.Evidence)
		event.Delivery.Receipt = observerSnapshotPointer(event.Delivery.Receipt)
		event.Delivery.Options = observerSnapshotPointer(event.Delivery.Options)
		if event.Delivery.Options != nil {
			options := event.Delivery.Options
			options.AdditionalContext = maps.Clone(options.AdditionalContext)
			options.ThreadPolicy.MCPServer = observerSnapshotPointer(options.ThreadPolicy.MCPServer)
			if options.ThreadPolicy.MCPServer != nil {
				options.ThreadPolicy.MCPServer.Args = slices.Clone(options.ThreadPolicy.MCPServer.Args)
			}
		}
	}
	return events
}

// DecodeObserverRecord validates retained observer bytes without storage or locks.
func DecodeObserverRecord(data []byte) (ObserverRecord, error) {
	var record ObserverRecord
	if len(data) > maxOperationBytes {
		return record, errors.New("monitor observer exceeds bound")
	}
	if err := uniqueJSONKeys(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return record, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&record); err != nil {
		return record, err
	}
	if d.Decode(new(any)) != io.EOF {
		return record, errors.New("observer has trailing data")
	}
	return record, validateObserver(record)
}

func (tx *observerTransaction) save() error {
	if tx.file == nil || tx.record == nil {
		return errors.New("observer transaction is closed")
	}
	if err := validateObserver(*tx.record); err != nil {
		return err
	}
	if err := validateObserverPair(tx.native, *tx.record); err != nil {
		return err
	}
	if tx.before != nil {
		a, b := *tx.before, *tx.record
		if a.ID != b.ID || a.Schema != b.Schema || a.Workspace != b.Workspace || !reflect.DeepEqual(a.Owner, b.Owner) ||
			a.Driver != b.Driver || a.RequestDigest != b.RequestDigest || a.SourceDigest != b.SourceDigest ||
			!reflect.DeepEqual(a.Source, b.Source) || !a.CreatedAt.Equal(b.CreatedAt) || b.Revision != a.Revision+1 || b.UpdatedAt.Before(a.UpdatedAt) {
			return errors.New("observer immutable identity/revision changed")
		}
		if a.Archive != nil && !reflect.DeepEqual(a.Archive, b.Archive) || a.LocalProof != nil && !reflect.DeepEqual(a.LocalProof, b.LocalProof) ||
			a.CanceledAt != nil && !reflect.DeepEqual(a.CanceledAt, b.CanceledAt) {
			return errors.New("observer proof or revocation is immutable")
		}
		allowed := a.Phase == b.Phase || a.Phase == "observing" && b.Phase == "quiescing" || a.Phase == "quiescing" && b.Phase == "detached"
		if !allowed {
			return errors.New("invalid observer phase transition")
		}
		// Share the existing immutable event/report/accepted-receipt contract.
		if err := validateTransition(Operation{Events: a.Events}, Operation{Events: b.Events}); err != nil {
			return err
		}
	} else if tx.record.Revision != 1 {
		return errors.New("new observer revision must be one")
	}
	path, _ := tx.store.observerPath(tx.record.ID)
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	parent, err := os.Open(tx.store.directory)
	if err != nil {
		return err
	}
	err = parent.Sync()
	_ = parent.Close()
	if err != nil {
		return err
	}
	data, err := json.Marshal(tx.record)
	if err != nil {
		return err
	}
	if len(data)+1 > maxOperationBytes {
		return errors.New("monitor observer exceeds reserved capacity")
	}
	f, err := os.CreateTemp(directory, ".observer-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	err = dir.Sync()
	_ = dir.Close()
	if err == nil {
		copy := cloneObserver(*tx.record)
		tx.before = &copy
	}
	return err
}
