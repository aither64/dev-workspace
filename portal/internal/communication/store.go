// Package communication owns user-approved exchanges between session leads.
package communication

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	maxStateBytes   = 16 * 1024 * 1024
	maxOptionsBytes = 64 * 1024
	maxReceiptBytes = 4 * 1024
	transitionBytes = 512
)

type Store struct {
	directory, workspace string
	pendingMu            sync.Mutex
	pendingStamp         communicationStamp
	pendingValid         bool
	pending              []PiMessageRecord
	pendingReads         uint64
	// Schema2Write is central package/runtime admission, entered before locks.
	// Missing wiring refuses all schema-2 mutations, including legacy delivery.
	Schema2Write func(context.Context, func() error) error
	recordReads  atomic.Uint64
}

type state struct {
	Pi        *PiCommunicationState `json:"-"`
	Schema    int                   `json:"schema"`
	Workspace string                `json:"workspace"`
	Grants    []Grant               `json:"grants"`
	Messages  []Message             `json:"messages"`
}

// ValidateCommunicationRecord delegates to the retained union decoder and
// validator without opening a store or taking a lock. Callers check file/path
// ownership separately; DecodePiCommunication supplies typed Pi endpoints.
func ValidateCommunicationRecord(data []byte, workspace string) error {
	if len(data) > maxStateBytes {
		return errors.New("invalid communication state file")
	}
	var value state
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if (value.Schema != 1 && value.Schema != 2) || value.Workspace != workspace {
		return errors.New("unsupported communication state")
	}
	return value.validate()
}

func NewStore(root, workspace string) (*Store, error) {
	if !filepath.IsAbs(root) || !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace {
		return nil, errors.New("communication requires absolute state and workspace paths")
	}
	return &Store{directory: filepath.Join(root, "session-communication", fmt.Sprintf("%x", sha256.Sum256([]byte(workspace)))), workspace: workspace}, nil
}

func (s *Store) locked(ctx context.Context, write bool, run func(*state) error) error {
	return s.lockedAdmitted(ctx, write, false, run)
}
func (s *Store) lockedAdmitted(ctx context.Context, write, admitted bool, run func(*state) error) error {
	if write && !admitted {
		value, err := s.read()
		if err != nil {
			return err
		}
		if value.Schema == 2 {
			if s.Schema2Write == nil {
				return errors.New("Pi communication writer admission unavailable")
			}
			called := false
			var callbackErr error
			err := s.Schema2Write(ctx, func() error {
				if called {
					callbackErr = errors.New("duplicate Pi communication writer callback")
					return callbackErr
				}
				called = true
				callbackErr = s.lockedAdmitted(ctx, true, true, run)
				return callbackErr
			})
			if callbackErr != nil {
				return callbackErr
			}
			if err == nil && !called {
				return errors.New("Pi communication writer admission unavailable")
			}
			return err
		}
	}
	if write {
		if err := os.MkdirAll(s.directory, 0700); err != nil {
			return err
		}
	}
	flags := os.O_RDWR
	if write {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(filepath.Join(s.directory, "state.lock"), flags, 0600)
	if errors.Is(err, os.ErrNotExist) && !write {
		return run(&state{Schema: 1, Workspace: s.workspace})
	}
	if err != nil {
		return err
	}
	defer f.Close()
	mode := unix.LOCK_SH
	if write {
		mode = unix.LOCK_EX
	}
	for {
		err = unix.Flock(int(f.Fd()), mode|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	value, err := s.read()
	if err != nil {
		return err
	}
	if write && value.Schema == 2 && !admitted {
		return errors.New("Pi communication changed while waiting for writer admission")
	}
	return run(value)
}

func (s *Store) read() (*state, error) {
	value := &state{Schema: 1, Workspace: s.workspace, Grants: []Grant{}, Messages: []Message{}}
	f, err := os.Open(filepath.Join(s.directory, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return value, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > maxStateBytes {
		return nil, errors.New("invalid communication state file")
	}
	s.recordReads.Add(1)
	data, err := readCommunicationBytes(f, info.Size())
	if err != nil {
		return nil, err
	}
	if len(data) > maxStateBytes {
		return nil, errors.New("invalid communication state file")
	}
	if p, hit, err := decodeCommunicationWireHit(data); hit {
		if err != nil {
			return nil, err
		}
		value.assignPi(p)
	} else {
		// Preserve the original strict framing/header/legacy path on a miss.
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if err := d.Decode(value); err != nil {
			return nil, err
		}
		if d.Decode(new(any)) != io.EOF {
			return nil, errors.New("unsupported communication state")
		}
	}
	if (value.Schema != 1 && value.Schema != 2) || value.Workspace != s.workspace {
		return nil, errors.New("unsupported communication state")
	}
	if err := value.validate(); err != nil {
		return nil, err
	}
	return value, nil
}

// save is called under the store lock, including immediately before an RPC.
func (s *Store) save(value *state) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > maxStateBytes {
		return errors.New("communication history is full; no message was submitted")
	}
	f, err := os.CreateTemp(s.directory, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(s.directory, "state.json")); err != nil {
		return err
	}
	dir, err := os.Open(s.directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Admission budgets the maximum remaining growth of every live record. Ordinary
// delivery and lifecycle writes may use that capacity after admission is full.
func (s *Store) admit(value *state) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	budget := len(data)
	for _, grant := range value.Grants {
		if grant.RevokedAt == nil {
			budget += transitionBytes
		}
	}
	for _, message := range value.Messages {
		if message.Status == "delivered" || message.Status == "canceled" {
			continue
		}
		budget += transitionBytes + maxReceiptBytes
		if message.Options == nil {
			budget += maxOptionsBytes
		}
	}
	if value.Schema == 2 {
		for _, g := range value.Pi.Grants {
			if (g.A.Pi != nil || g.B.Pi != nil || g.nativeContact() || g.LeadExchange() || g.FullCodexReport(s.workspace)) && g.RevokedAt == nil {
				budget += transitionBytes
			}
		}
		grants := fullCodexReportGrants(s.workspace, value.Pi.Grants)
		for _, g := range value.Pi.Grants {
			if g.LeadExchange() {
				grants[g.ID] = g
			}
		}
		for _, m := range value.Pi.Messages {
			if m.From.Pi == nil && m.To.Pi == nil && grants[m.GrantID].ID == "" || m.Status == "delivered" || m.Status == "canceled" {
				continue
			}
			budget += transitionBytes + maxReceiptBytes
			if m.To.Pi != nil && m.PiDelivery == nil {
				budget += 64 * 1024
			} else if m.To.Codex != nil && m.Options == nil {
				budget += maxOptionsBytes
			}
		}
	}
	if budget > maxStateBytes {
		return errors.New("communication history is full; capacity is reserved for delivery and revocation")
	}
	return s.save(value)
}

type communicationStamp struct {
	present         bool
	dev, ino, nlink uint64
	mode, uid, gid  uint32
	size            int64
	mtime, ctime    syscall.Timespec
}

func (s *Store) communicationStamp() (communicationStamp, error) {
	info, err := os.Lstat(filepath.Join(s.directory, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return communicationStamp{}, nil
	}
	if err != nil {
		return communicationStamp{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > maxStateBytes {
		return communicationStamp{}, errors.New("invalid communication scheduling state")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return communicationStamp{}, errors.New("communication file identity unavailable")
	}
	return communicationStamp{true, uint64(st.Dev), st.Ino, uint64(st.Nlink), st.Mode, st.Uid, st.Gid, st.Size, st.Mtim, st.Ctim}, nil
}

// withPendingSelection owns the actionable view through projection. Projections
// must detach their results; Dispatch retains its fresh admission and reads.
func (s *Store) withPendingSelection(ctx context.Context, project func([]PiMessageRecord) error) error {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	f, err := os.OpenFile(filepath.Join(s.directory, "state.lock"), os.O_RDWR, 0600)
	if errors.Is(err, os.ErrNotExist) {
		s.pendingValid = false
		s.pending = nil
		return project(nil)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err = unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	before, err := s.communicationStamp()
	if err != nil {
		return err
	}
	if !s.pendingValid || before != s.pendingStamp {
		value, err := s.read()
		s.pendingReads++
		if err != nil {
			return err
		}
		after, err := s.communicationStamp()
		if err != nil {
			return err
		}
		if before != after {
			return errors.New("communication scheduling state changed while reading")
		}
		pending := []PiMessageRecord{}
		aggregate := value.aggregate()
		reportGrants := fullCodexReportGrants(s.workspace, aggregate.Grants)
		exchanges := map[string]bool{}
		for _, g := range aggregate.Grants {
			if g.LeadExchange() {
				exchanges[g.ID] = true
			}
		}
		for _, m := range aggregate.Messages {
			if !exchanges[m.GrantID] && (m.From.Snajpagent != nil || m.To.Snajpagent != nil) && m.SnajpagentDelivery == nil && m.PiDelivery == nil && m.Options == nil && !matchesFullCodexReport(reportGrants[m.GrantID], m) {
				continue
			}
			if m.SnajpagentDelivery != nil && m.SnajpagentDelivery.Outcome == "refused" {
				continue
			}
			if (m.Status == "pending" || m.Status == "held" || m.Status == "submitting") && (m.PiDelivery == nil || m.PiDelivery.Outcome != "accepted" && m.PiDelivery.Outcome != "not_submitted") {
				pending = append(pending, m)
			}
		}
		s.pendingStamp, s.pending, s.pendingValid = after, pending, true
	}
	if len(s.pending) == 0 {
		return project(nil)
	}
	return project(s.pending)
}

func (s *Store) pendingMessages(ctx context.Context) ([]PiMessageRecord, error) {
	var result []PiMessageRecord
	// Eligibility is retried even without a file change: recipient readiness is
	// external. Detach the returned messages from the private selection view.
	err := s.withPendingSelection(ctx, func(pending []PiMessageRecord) error {
		if len(pending) == 0 {
			return nil
		}
		data, err := json.Marshal(pending)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &result)
	})
	return result, err
}

func (s *Store) pendingMessageIDs(ctx context.Context) ([]string, error) {
	var ids []string
	err := s.withPendingSelection(ctx, func(pending []PiMessageRecord) error {
		if len(pending) == 0 {
			return nil
		}
		ids = make([]string, len(pending))
		for i, message := range pending {
			ids[i] = message.ID
		}
		return nil
	})
	return ids, err
}

// RecordReads counts real ledger decoder reads, including authoritative actions.
func (s *Store) RecordReads() uint64 { return s.recordReads.Load() }
