// Package uploads owns private workspace inputs. Its catalog is independent of
// session manifests and Codex receipts so older package generations can ignore it.
package uploads

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	conversationbackend "github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const maxCatalogBytes = 16 << 20
const maxRecords = 10000
const maxUploadChecksums = 4096
const draftLifetime = 7 * 24 * time.Hour

// DefaultPromptFiles bounds ordinary prompts and durable session preparations.
const DefaultPromptFiles = 50

var idPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func DefaultLimits() conversation.UploadLimits {
	return conversation.UploadLimits{FileBytes: 1 << 30, PromptBytes: 2 << 30, SessionBytes: 10 << 30, WorkspaceBytes: 100 << 30, ChunkBytes: 4 << 20, Files: DefaultPromptFiles}
}

type Store struct {
	Directory          string
	Workspace          string
	UploadLimits       conversation.UploadLimits
	MinFreeBytes       uint64
	Now                func() time.Time
	catalogUnconfirmed atomic.Bool // Decisions are made under the catalog lock.
	directorySync      func(string) error
}

var ErrPersistenceUnconfirmed = errors.New("upload catalog persistence is unconfirmed")

func (store *Store) syncCatalogDirectory() error {
	if store.directorySync != nil {
		return store.directorySync(store.Directory)
	}
	dir, err := os.Open(store.Directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Called inside the catalog transaction, including unchanged claim replay.
func (store *Store) confirmCatalog() error {
	file, err := os.OpenFile(filepath.Join(store.Directory, "catalog.json"), os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err == nil {
		err = file.Sync()
		file.Close()
	}
	if err == nil {
		err = store.syncCatalogDirectory()
	}
	store.catalogUnconfirmed.Store(err != nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPersistenceUnconfirmed, err)
	}
	return nil
}

type Scope struct {
	ID      string    `json:"id"`
	Slug    string    `json:"slug,omitempty"`
	Thread  string    `json:"thread,omitempty"`
	Epoch   string    `json:"epoch,omitempty"`
	Draft   bool      `json:"draft"`
	Deleted bool      `json:"deleted,omitempty"`
	Created time.Time `json:"created"`
}

type fileRecord struct {
	ID        string    `json:"id"`
	ClientID  string    `json:"clientId"`
	Scope     string    `json:"scope"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	Offset    int64     `json:"offset"`
	Checksums []string  `json:"checksums,omitempty"`
	State     string    `json:"state"`
	Updated   time.Time `json:"updated"`
}

type submission struct {
	Scope   string   `json:"scope"`
	Kind    string   `json:"kind"`
	Attempt string   `json:"attempt"`
	Text    string   `json:"text"`
	Wire    string   `json:"wire"`
	Files   []string `json:"files"`
	State   string   `json:"state"`
	QueueID string   `json:"queueId,omitempty"`
	ItemID  string   `json:"itemId,omitempty"`
}

type catalog struct {
	Schema      int                   `json:"schema"`
	Workspace   string                `json:"workspace"`
	Scopes      map[string]Scope      `json:"scopes"`
	Files       map[string]fileRecord `json:"files"`
	Submissions map[string]submission `json:"submissions"`
}

func New(directory, workspace string) (*Store, error) {
	directory = filepath.Clean(directory)
	if !filepath.IsAbs(directory) || !filepath.IsAbs(workspace) || directory == workspace || strings.HasPrefix(directory, workspace+string(filepath.Separator)) {
		return nil, errors.New("upload storage must be an absolute private path outside the workspace")
	}
	return &Store{Directory: directory, Workspace: workspace, UploadLimits: DefaultLimits(), MinFreeBytes: 1 << 30, Now: time.Now}, nil
}

func problem(status int, message string) error {
	return &conversation.UploadError{Status: status, Message: message}
}
func newID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

func (store *Store) transaction(ctx context.Context, fn func(*catalog) (bool, error)) error {
	if err := os.MkdirAll(store.Directory, 0700); err != nil {
		return err
	}
	lock, err := store.lockCatalog(ctx, false)
	if err != nil {
		return err
	}
	defer lock.Close()
	data, err := store.readCatalog(false)
	if err != nil {
		return err
	}
	path := filepath.Join(store.Directory, "catalog.json")
	if store.catalogUnconfirmed.Load() {
		if err := store.confirmCatalog(); err != nil {
			return err
		}
	}
	originalRecords, originalChunks := catalogSize(&data)
	compacted := store.compact(&data, nil)
	changed, err := fn(&data)
	if err != nil || (!changed && !compacted) {
		return err
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	records, chunks := catalogSize(&data)
	// Keep headroom for cancellation, receipt observation and tombstone updates.
	if len(encoded) > maxCatalogBytes || (len(encoded) > maxCatalogBytes-(1<<20) && (records > originalRecords || chunks > originalChunks)) {
		return problem(507, "Upload history is full; delete unused sessions or wait for unused drafts to expire")
	}
	temp, err := os.CreateTemp(store.Directory, ".catalog-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(encoded); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(temp.Name(), path); err != nil {
		return err
	}
	store.catalogUnconfirmed.Store(true)
	return store.confirmCatalog()
}

func (store *Store) lockCatalog(ctx context.Context, retained bool) (*os.File, error) {
	info, err := os.Lstat(store.Directory)
	if err != nil {
		return nil, err
	}
	if !privateUploadDirectory(info) || (retained && !uploadOwned(info)) {
		return nil, errors.New("upload directory must be private")
	}
	flags, mode := os.O_CREATE|os.O_RDWR, unix.LOCK_EX
	if retained {
		flags, mode = os.O_RDONLY|unix.O_NONBLOCK, unix.LOCK_SH
	}
	lock, err := os.OpenFile(filepath.Join(store.Directory, "catalog.lock"), flags|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if retained {
		info, err := lock.Stat()
		if err != nil || info.Mode() != 0600 || !uploadOwned(info) {
			lock.Close()
			return nil, errors.New("retained upload catalog lock must be private")
		}
	}
	for {
		err = unix.Flock(int(lock.Fd()), mode|unix.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			lock.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			lock.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func privateUploadDirectory(info os.FileInfo) bool {
	return info.IsDir() && info.Mode().Perm()&0077 == 0
}

func uploadOwned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func (store *Store) readCatalog(retained bool) (catalog, error) {
	data := catalog{Schema: 1, Workspace: store.Workspace, Scopes: map[string]Scope{}, Files: map[string]fileRecord{}, Submissions: map[string]submission{}}
	path := filepath.Join(store.Directory, "catalog.json")
	flags := os.O_RDONLY | unix.O_NOFOLLOW
	if retained {
		flags |= unix.O_NONBLOCK
	}
	file, err := os.OpenFile(path, flags, 0)
	if err == nil {
		defer file.Close()
		if retained {
			info, err := file.Stat()
			if err != nil || info.Mode() != 0600 || !uploadOwned(info) {
				return catalog{}, errors.New("retained upload catalog must be private")
			}
		}
		encoded, readErr := io.ReadAll(io.LimitReader(file, maxCatalogBytes+1))
		if readErr != nil {
			return catalog{}, readErr
		}
		if len(encoded) > maxCatalogBytes {
			return catalog{}, errors.New("upload catalog is too large")
		}
		decoder := json.NewDecoder(bytes.NewReader(encoded))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&data); err != nil {
			return catalog{}, err
		}
		if decoder.Decode(&struct{}{}) != io.EOF {
			return catalog{}, errors.New("upload catalog has trailing data")
		}
	} else if retained || !errors.Is(err, os.ErrNotExist) {
		return catalog{}, err
	}
	if data.Schema != 1 || data.Workspace != store.Workspace || data.Scopes == nil || data.Files == nil || data.Submissions == nil {
		return catalog{}, errors.New("upload catalog has the wrong identity")
	}
	if len(data.Files) > maxRecords || len(data.Scopes) > maxRecords || len(data.Submissions) > maxRecords {
		return catalog{}, errors.New("upload catalog exceeds its record limit")
	}
	for id, record := range data.Files {
		if !idPattern.MatchString(id) || record.ID != id || record.Size < 0 || record.Offset < 0 || record.Offset > record.Size || len(record.Checksums) > maxUploadChecksums {
			return catalog{}, errors.New("invalid upload record")
		}
	}
	return data, nil
}

func catalogSize(data *catalog) (records, chunks int) {
	records = len(data.Files) + len(data.Scopes) + len(data.Submissions)
	for _, file := range data.Files {
		chunks += len(file.Checksums)
	}
	return
}

// compact reclaims metadata whose retry and history obligations have ended.
// File expiry itself stays in Collect, after the caller reconciles creation receipts.
func (store *Store) compact(data *catalog, reclaimed map[string]bool) bool {
	changed := false
	for key, sub := range data.Submissions {
		obsolete := data.Scopes[sub.Scope].Deleted
		if sub.State == "prepared" || sub.State == "cancelled" {
			obsolete = true
			for _, id := range sub.Files {
				if file, exists := data.Files[id]; exists && file.State != "deleted" {
					obsolete = false
				}
			}
		}
		if obsolete {
			delete(data.Submissions, key)
			changed = true
		}
	}
	referenced := map[string]bool{}
	occupied := map[string]bool{}
	for _, sub := range data.Submissions {
		occupied[sub.Scope] = true
		for _, id := range sub.Files {
			referenced[id] = true
		}
	}
	for id, file := range data.Files {
		if file.State != "uploading" && file.State != "ready" && len(file.Checksums) != 0 {
			file.Checksums = nil
			data.Files[id] = file
			changed = true
		}
		if file.State == "deleted" && reclaimed[id] && !referenced[id] && (data.Scopes[file.Scope].Deleted || store.Now().Sub(file.Updated) >= draftLifetime) {
			delete(data.Files, id)
			changed = true
		} else {
			occupied[file.Scope] = true
		}
	}
	for id, scope := range data.Scopes {
		if !occupied[id] && (scope.Deleted || store.Now().Sub(scope.Created) >= draftLifetime) {
			delete(data.Scopes, id)
			changed = true
		}
	}
	return changed
}

func (store *Store) NewDraft(ctx context.Context) (Scope, error) {
	var result Scope
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		if len(data.Scopes) >= maxRecords {
			return false, problem(507, "Too many upload drafts")
		}
		id, err := newID()
		if err != nil {
			return false, err
		}
		result = Scope{ID: id, Draft: true, Created: store.Now()}
		data.Scopes[id] = result
		return true, nil
	})
	return result, err
}

func (store *Store) SessionScope(ctx context.Context, slug, thread, epoch string) (Scope, error) {
	var result Scope
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		for _, scope := range data.Scopes {
			if !scope.Deleted && !scope.Draft && scope.Slug == slug && scope.Thread == thread && scope.Epoch == epoch {
				result = scope
				return false, nil
			}
		}
		if len(data.Scopes) >= maxRecords {
			return false, problem(507, "Too many upload scopes")
		}
		id, err := newID()
		if err != nil {
			return false, err
		}
		result = Scope{ID: id, Slug: slug, Thread: thread, Epoch: epoch, Created: store.Now()}
		data.Scopes[id] = result
		return true, nil
	})
	return result, err
}

// ExistingSessionScope reads an exact bound scope without allocating one.
func (store *Store) ExistingSessionScope(ctx context.Context, slug, thread, epoch string) (Scope, error) {
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return Scope{}, err
	}
	defer lock.Close()
	data, err := store.readCatalog(true)
	if err != nil {
		return Scope{}, err
	}
	var found Scope
	for _, scope := range data.Scopes {
		if !scope.Deleted && !scope.Draft && scope.Slug == slug && scope.Thread == thread && scope.Epoch == epoch {
			if found.ID != "" {
				return Scope{}, ErrUploadCustody
			}
			found = scope
		}
	}
	if found.ID == "" {
		return Scope{}, os.ErrNotExist
	}
	return found, ctx.Err()
}

func (store *Store) Scope(ctx context.Context, id string) (Scope, error) {
	var result Scope
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		var ok bool
		result, ok = data.Scopes[id]
		if !ok || result.Deleted {
			return false, problem(404, "Upload scope is unavailable")
		}
		return false, nil
	})
	return result, err
}

func (store *Store) BindCreation(ctx context.Context, wire, slug, thread, epoch string) error {
	if !store.ReferencesInitialUploads(wire) {
		return nil
	}
	digest := sha256.Sum256([]byte(wire))
	return store.adoptInitial(ctx, hex.EncodeToString(digest[:]), slug, thread, epoch, true)
}

// AdoptInitial also recovers initial uploads when session creation was completed
// by the CLI or an older portal after a rollback.
func (store *Store) AdoptInitial(ctx context.Context, digest, slug, thread, epoch string) error {
	return store.adoptInitial(ctx, digest, slug, thread, epoch, false)
}

func (store *Store) adoptInitial(ctx context.Context, digest, slug, thread, epoch string, requireBound bool) error {
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		changed := false
		for key, entry := range data.Submissions {
			hash := sha256.Sum256([]byte(entry.Wire))
			if entry.Kind != "initial" || hex.EncodeToString(hash[:]) != digest {
				continue
			}
			if requireBound && entry.State == "cancelled" {
				continue
			}
			// Forks retain the initial submission as a reference. Only the
			// scope that owns its files can adopt the original creation draft.
			ownsFiles := true
			for _, id := range entry.Files {
				if data.Files[id].Scope != entry.Scope {
					ownsFiles = false
					break
				}
			}
			if !ownsFiles {
				continue
			}
			scope := data.Scopes[entry.Scope]
			if strings.HasPrefix(entry.Attempt, "preparation:") {
				if err := preparationClaimConflict(data, entry.Scope, key); err != nil {
					return false, err
				}
			}
			if requireBound {
				if changed || scope.Slug != slug || scope.Epoch != epoch || (entry.State != "pending" && entry.State != "observed") {
					return false, problem(409, "Initial attachment ownership changed")
				}
				if _, err := store.verifyPreparationFiles(ctx, data.Files, entry); err != nil {
					return false, err
				}
			}
			if scope.Deleted || (scope.Slug != "" && (scope.Slug != slug || scope.Epoch != epoch)) || (!scope.Draft && scope.Thread != thread) {
				return false, problem(409, "Initial attachment ownership changed")
			}
			scope.Draft = false
			scope.Slug = slug
			scope.Thread = thread
			scope.Epoch = epoch
			data.Scopes[scope.ID] = scope
			entry.State = "observed"
			data.Submissions[key] = entry
			changed = true
		}
		if requireBound && !changed {
			return false, problem(409, "Initial attachment submission is unavailable")
		}
		return changed, nil
	})
}

func (store *Store) filePath(record fileRecord, partial bool) string {
	extension := filepath.Ext(record.Name)
	if len(extension) > 16 || strings.IndexFunc(extension, func(r rune) bool {
		return !(r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) >= 0 {
		extension = ""
	}
	name := "file" + extension
	if partial {
		name = "partial"
	}
	return filepath.Join(store.Directory, "files", record.ID, name)
}

func accessible(data *catalog, scopeID, fileID string) bool {
	scope, ok := data.Scopes[scopeID]
	if !ok || scope.Deleted {
		return false
	}
	file, ok := data.Files[fileID]
	if !ok {
		return false
	}
	if file.Scope == scopeID {
		return true
	}
	for _, entry := range data.Submissions {
		if entry.Scope == scopeID && slices.Contains(entry.Files, fileID) {
			return true
		}
	}
	return false
}

func (store *Store) view(data *catalog, record fileRecord, scopeID, baseURL string) conversation.Upload {
	file := codex.Attachment{ID: record.ID, Name: record.Name, Size: record.Size, State: record.State}
	if record.State == "ready" {
		file.DownloadURL = baseURL + "/" + record.ID + "/content"
		file.DeleteURL = baseURL + "/" + record.ID
	}
	refs := map[string]bool{}
	for _, entry := range data.Submissions {
		if slices.Contains(entry.Files, record.ID) && entry.State != "cancelled" {
			scope := data.Scopes[entry.Scope]
			if !scope.Deleted && scope.Slug != "" {
				refs[scope.Slug] = true
			}
		}
	}
	for slug := range refs {
		file.References = append(file.References, slug)
	}
	sort.Strings(file.References)
	result := conversation.Upload{Attachment: file, Offset: record.Offset}
	if record.State == "uploading" {
		result.Checksums = append([]string(nil), record.Checksums...)
	}
	return result
}

type Backend struct {
	Store               *Store
	ScopeID             string
	BaseURL             string
	ReadOnly            bool
	InitialInputID      string // Trusted Pi initial receipt identity; never a browser field.
	ConversationScope   string // Download links use the same opaque browser scope as events.
	CheckIdle           func(context.Context, []Scope) error
	LockReferences      func(context.Context, []Scope) (func(), error)
	CheckPreparedDelete func(context.Context, Scope, string, string) error
}

func (backend *Backend) view(data *catalog, record fileRecord) conversation.Upload {
	file := backend.Store.view(data, record, backend.ScopeID, backend.BaseURL)
	if backend.ConversationScope != "" && file.DownloadURL != "" {
		file.DownloadURL += "?conversationScope=" + url.QueryEscape(backend.ConversationScope)
	}
	return file
}

func (backend *Backend) Limits() conversation.UploadLimits { return backend.Store.UploadLimits }
func (backend *Backend) List(ctx context.Context) ([]conversation.Upload, error) {
	result := []conversation.Upload{}
	err := backend.Store.transaction(ctx, func(data *catalog) (bool, error) {
		for id, record := range data.Files {
			if accessible(data, backend.ScopeID, id) {
				view := backend.view(data, record)
				if backend.ReadOnly {
					view.DeleteURL = ""
				}
				result = append(result, view)
			}
		}
		return false, nil
	})
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, err
}
func (backend *Backend) Status(ctx context.Context, id string) (conversation.Upload, error) {
	var result conversation.Upload
	err := backend.Store.transaction(ctx, func(data *catalog) (bool, error) {
		if !accessible(data, backend.ScopeID, id) {
			return false, problem(404, "File is unavailable")
		}
		result = backend.view(data, data.Files[id])
		if backend.ReadOnly {
			result.DeleteURL = ""
		}
		return false, nil
	})
	return result, err
}
func (backend *Backend) Create(ctx context.Context, request conversation.UploadRequest) (conversation.Upload, error) {
	var result conversation.Upload
	store := backend.Store
	if !idPattern.MatchString(request.ClientID) {
		return result, problem(400, "Invalid upload identity; remove the file and select it again")
	}
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		scope, ok := data.Scopes[backend.ScopeID]
		if !ok || scope.Deleted {
			return false, problem(404, "Upload scope is unavailable")
		}
		var workspaceBytes, scopeBytes int64
		var count int
		for _, record := range data.Files {
			if record.Scope == backend.ScopeID && record.ClientID == request.ClientID {
				if record.Name != request.Name || record.Size != request.Size {
					return false, problem(409, "Upload identity was reused for a different file")
				}
				result = backend.view(data, record)
				return false, nil
			}
			if record.State == "deleted" {
				continue
			}
			workspaceBytes += record.Size
			if record.Scope == backend.ScopeID {
				scopeBytes += record.Size
				count++
			}
		}
		// Recover an existing client identity before applying current admission
		// rules: older versions may have accepted names we now reject.
		if err := preparationMutation(data, backend.ScopeID); err != nil {
			return false, err
		}
		// Names are display metadata. filePath derives storage paths from a generated
		// ID and a restricted extension, even when a name contains path separators.
		if request.Name == "" {
			return false, problem(400, "Filename must not be empty")
		}
		if !utf8.ValidString(request.Name) {
			return false, problem(400, "Filename must be valid UTF-8")
		}
		if len(request.Name) > 255 {
			return false, problem(400, "Filename exceeds 255 UTF-8 bytes; shorten it and select the file again")
		}
		if strings.IndexFunc(request.Name, unicode.IsControl) >= 0 {
			return false, problem(400, "Filename contains control characters; rename the file and select it again")
		}
		if request.Size < 0 {
			return false, problem(400, "File size must not be negative")
		}
		if request.Size > store.UploadLimits.FileBytes {
			return false, problem(413, "File exceeds the upload size limit")
		}
		limit := store.UploadLimits.SessionBytes
		if scope.Draft {
			limit = store.UploadLimits.PromptBytes
		}
		if request.Size > limit-scopeBytes || request.Size > store.UploadLimits.WorkspaceBytes-workspaceBytes || count >= 1000 || len(data.Files) >= maxRecords {
			return false, problem(413, "Upload storage limit reached; remove unused files")
		}
		var disk unix.Statfs_t
		if err := unix.Statfs(store.Directory, &disk); err != nil {
			return false, err
		}
		reserved := uint64(0)
		for _, record := range data.Files {
			if record.State == "uploading" {
				reserved += uint64(record.Size - record.Offset)
			}
		}
		free := disk.Bavail * uint64(disk.Bsize)
		needed := store.MinFreeBytes + reserved + uint64(request.Size)
		if free < needed {
			return false, problem(507, "Not enough free disk space for this upload")
		}
		id, err := newID()
		if err != nil {
			return false, err
		}
		record := fileRecord{ID: id, ClientID: request.ClientID, Scope: backend.ScopeID, Name: request.Name, Size: request.Size, State: "uploading", Updated: store.Now()}
		if err = os.MkdirAll(filepath.Dir(store.filePath(record, true)), 0700); err != nil {
			return false, err
		}
		file, err := os.OpenFile(store.filePath(record, true), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return false, err
		}
		if err = file.Sync(); err != nil {
			file.Close()
			return false, err
		}
		file.Close()
		data.Files[id] = record
		result = backend.view(data, record)
		return true, nil
	})
	return result, err
}
func (backend *Backend) Append(ctx context.Context, id string, offset int64, checksum string, reader io.Reader) (conversation.Upload, error) {
	var result conversation.Upload
	store := backend.Store
	bytes, err := io.ReadAll(io.LimitReader(reader, store.UploadLimits.ChunkBytes+1))
	if err != nil {
		return result, err
	}
	digest := sha256.Sum256(bytes)
	if len(bytes) == 0 || int64(len(bytes)) > store.UploadLimits.ChunkBytes || hex.EncodeToString(digest[:]) != checksum {
		return result, problem(400, "Upload chunk size or checksum is invalid")
	}
	err = store.transaction(ctx, func(data *catalog) (bool, error) {
		if err := preparationMutation(data, backend.ScopeID); err != nil {
			return false, err
		}
		record, ok := data.Files[id]
		if !ok || record.Scope != backend.ScopeID {
			return false, problem(404, "File is unavailable")
		}
		if record.State != "uploading" || record.Offset != offset {
			return false, problem(409, "Upload progress changed; check its current offset")
		}
		expected := min(store.UploadLimits.ChunkBytes, record.Size-offset)
		if int64(len(bytes)) != expected {
			return false, problem(400, "Upload chunk has the wrong length")
		}
		if len(record.Checksums) >= maxUploadChecksums {
			return false, problem(507, "Upload history is full; delete unused sessions or wait for unused drafts to expire")
		}
		file, err := os.OpenFile(store.filePath(record, true), os.O_WRONLY|unix.O_NOFOLLOW, 0600)
		if err != nil {
			return false, err
		}
		defer file.Close()
		if err = file.Truncate(offset); err != nil {
			return false, err
		}
		if _, err = file.WriteAt(bytes, offset); err != nil {
			return false, err
		}
		if err = file.Sync(); err != nil {
			return false, err
		}
		record.Offset += int64(len(bytes))
		record.Checksums = append(record.Checksums, checksum)
		record.Updated = store.Now()
		data.Files[id] = record
		result = backend.view(data, record)
		return true, nil
	})
	return result, err
}
func (backend *Backend) Complete(ctx context.Context, id string) (conversation.Upload, error) {
	var result conversation.Upload
	store := backend.Store
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		if err := preparationMutation(data, backend.ScopeID); err != nil {
			return false, err
		}
		record, ok := data.Files[id]
		if !ok || record.Scope != backend.ScopeID {
			return false, problem(404, "File is unavailable")
		}
		if record.State == "deleted" || record.Offset != record.Size {
			return false, problem(409, "Upload is incomplete or removed")
		}
		if record.State == "ready" {
			result = backend.view(data, record)
			return false, nil
		}
		final := store.filePath(record, false)
		if err := os.Rename(store.filePath(record, true), final); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
			info, statErr := os.Stat(final)
			if statErr != nil || info.Size() != record.Size {
				return false, err
			}
		}
		if err := os.Chmod(final, 0400); err != nil {
			return false, err
		}
		dir, err := os.Open(filepath.Dir(final))
		if err != nil {
			return false, err
		}
		err = dir.Sync()
		dir.Close()
		if err != nil {
			return false, err
		}
		record.State = "ready"
		record.Updated = store.Now()
		data.Files[id] = record
		result = backend.view(data, record)
		return true, nil
	})
	return result, err
}
func (backend *Backend) Open(ctx context.Context, id string) (conversation.UploadContent, error) {
	var result conversation.UploadContent
	store := backend.Store
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		record, ok := data.Files[id]
		if !ok || !accessible(data, backend.ScopeID, id) || record.State != "ready" {
			return false, problem(404, "File is unavailable")
		}
		file, err := os.OpenFile(store.filePath(record, false), os.O_RDONLY|unix.O_NOFOLLOW, 0)
		if err != nil {
			return false, err
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != record.Size {
			file.Close()
			return false, errors.New("uploaded file changed")
		}
		result = conversation.UploadContent{File: file, Name: record.Name, Modified: record.Updated}
		return false, nil
	})
	return result, err
}
func (backend *Backend) Delete(ctx context.Context, id string, confirmed bool) error {
	store := backend.Store

	lockedScopes := map[string]bool{}
	var lockedOwner Scope
	var lockedPreparation submission
	if backend.LockReferences != nil {
		scopes := map[string]Scope{}
		err := store.transaction(ctx, func(data *catalog) (bool, error) {
			if !accessible(data, backend.ScopeID, id) {
				return false, problem(404, "File is unavailable")
			}
			if backend.CheckPreparedDelete != nil {
				lockedOwner = data.Scopes[data.Files[id].Scope]
				var err error
				lockedPreparation, err = originalPreparationForDelete(data, id, data.Files[id].Scope)
				if err != nil {
					return false, err
				}
			}
			scopes[backend.ScopeID] = data.Scopes[backend.ScopeID]
			for _, sub := range data.Submissions {
				if slices.Contains(sub.Files, id) && sub.State != "cancelled" && sub.State != "prepared" {
					scopes[sub.Scope] = data.Scopes[sub.Scope]
				}
			}
			return false, nil
		})
		if err != nil {
			return err
		}
		refs := []Scope{}
		for scopeID, scope := range scopes {
			lockedScopes[scopeID] = true
			refs = append(refs, scope)
		}
		release, err := backend.LockReferences(ctx, refs)
		if err != nil {
			return err
		}
		defer release()
	}
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		if err := preparationMutation(data, backend.ScopeID); err != nil {
			return false, err
		}
		record, ok := data.Files[id]
		if !ok || !accessible(data, backend.ScopeID, id) {
			return false, problem(404, "File is unavailable")
		}
		var prepared submission
		var owner Scope
		if backend.CheckPreparedDelete != nil {
			owner = data.Scopes[record.Scope]
			var err error
			prepared, err = originalPreparationForDelete(data, id, record.Scope)
			if err != nil {
				return false, err
			}
			if backend.LockReferences != nil && (prepared.Attempt != "" || lockedPreparation.Attempt != "") &&
				(owner != lockedOwner || prepared.Scope != lockedPreparation.Scope || prepared.Attempt != lockedPreparation.Attempt ||
					prepared.State != lockedPreparation.State || prepared.Text != lockedPreparation.Text || prepared.Wire != lockedPreparation.Wire ||
					!slices.Equal(prepared.Files, lockedPreparation.Files)) {
				return false, problem(409, "File references changed; retry deletion")
			}
		}
		if record.State == "deleted" && prepared.Attempt == "" {
			return false, nil
		}
		scopes := map[string]Scope{}
		for _, entry := range data.Submissions {
			if !slices.Contains(entry.Files, id) || (entry.State == "cancelled" || entry.State == "prepared") {
				continue
			}
			if entry.State == "pending" || entry.State == "queued" {
				return false, problem(409, "This file is referenced by a queued or unresolved submission")
			}
			if backend.LockReferences != nil && !lockedScopes[entry.Scope] {
				return false, problem(409, "File references changed; retry deletion")
			}
			scopes[entry.Scope] = data.Scopes[entry.Scope]
		}
		if len(scopes) > 0 {
			if !confirmed {
				return false, problem(409, "Confirm deletion of the submitted file")
			}
			refs := []Scope{}
			for _, scope := range scopes {
				if !scope.Deleted {
					refs = append(refs, scope)
				}
			}
			if backend.CheckIdle == nil {
				return false, problem(409, "Unable to verify that referencing sessions are idle")
			}
			if err := backend.CheckIdle(ctx, refs); err != nil {
				return false, err
			}
		}
		if prepared.Attempt != "" {
			if prepared.State != "observed" || owner.ID != record.Scope || owner.Draft || owner.Deleted || owner.Thread == "" {
				return false, problem(409, "Initial files belong to an accepted session request")
			}
			if _, err := store.preparationFileMetadata(ctx, data.Files, prepared, true); err != nil {
				return false, err
			}
			requestID := strings.TrimPrefix(prepared.Attempt, "preparation:")
			if err := backend.CheckPreparedDelete(ctx, owner, requestID, prepared.Wire); err != nil {
				return false, err
			}
			if record.State == "deleted" {
				return false, nil
			}
		}
		// Persist the tombstone before reclaiming bytes. Repeated deletion and startup
		// collection finish cleanup if unlink is interrupted.
		record.State = "deleted"
		record.Checksums = nil
		record.Updated = store.Now()
		data.Files[id] = record
		return true, nil
	})
	if err != nil {
		return err
	}
	// This request authorized only the selected file. The collector owns
	// reconciliation and reclamation of any other tombstones.
	return store.reclaim(ctx, func(_ *catalog, file fileRecord) bool { return file.ID == id })
}

// Forks can observe a reference, but only the scope that owns the file can
// supply the original preparation claim for deletion.
func originalPreparationForDelete(data *catalog, fileID, owner string) (submission, error) {
	var original submission
	var referenced bool
	for key, entry := range data.Submissions {
		if entry.Kind != "initial" || entry.State == "cancelled" || !strings.HasPrefix(entry.Attempt, "preparation:") || !slices.Contains(entry.Files, fileID) {
			continue
		}
		if key != entry.Scope+"/initial/"+entry.Attempt {
			return submission{}, problem(409, "File references changed; retry deletion")
		}
		referenced = true
		if entry.Scope != owner {
			continue
		}
		if original.Attempt != "" {
			return submission{}, problem(409, "File references changed; retry deletion")
		}
		original = entry
	}
	if referenced && original.Attempt == "" {
		return submission{}, problem(409, "File references changed; retry deletion")
	}
	return original, nil
}

// preparationMutation is checked inside the catalog transaction, after any
// caller-side lock. Pending request ownership uses existing schema-1 fields.
func preparationMutation(data *catalog, scopeID string) error {
	if !data.Scopes[scopeID].Draft {
		return nil
	}
	for _, entry := range data.Submissions {
		if entry.Scope == scopeID && entry.Kind == "initial" &&
			strings.HasPrefix(entry.Attempt, "preparation:") && entry.State == "pending" {
			return problem(409, "Initial files belong to an accepted session request")
		}
	}
	return nil
}

func (backend *Backend) Prepare(ctx context.Context, kind, attempt, text string, ids []string) (string, error) {
	var wire string
	err := backend.Store.transaction(ctx, func(data *catalog) (bool, error) {
		if err := preparationMutation(data, backend.ScopeID); err != nil {
			return false, err
		}
		var changed bool
		var err error
		wire, changed, err = backend.Store.prepareSubmission(data, backend.ScopeID, kind, attempt, strings.TrimSpace(text), ids, false)
		return changed, err
	})
	return wire, err
}

// ReadBoundSend returns the exact wire prompt of an already bound Send.
// An absent binding is distinct from a crossed attempt. Neither permits
// allocating a binding through this read.
func (backend *Backend) ReadBoundSend(ctx context.Context, attempt, text string, ids []string) (string, bool, error) {
	lock, err := backend.Store.lockCatalog(ctx, true)
	if err != nil {
		return "", false, err
	}
	defer lock.Close()
	if backend.Store.catalogUnconfirmed.Load() {
		return "", false, ErrPersistenceUnconfirmed
	}
	data, err := backend.Store.readCatalog(true)
	if err != nil {
		return "", false, err
	}
	entry, found := data.Submissions[backend.ScopeID+"/send/"+attempt]
	if !found {
		return "", false, ctx.Err()
	}
	if (entry.State != "pending" && entry.State != "observed") || entry.Text != text || !slices.Equal(entry.Files, ids) {
		return "", false, problem(409, "Submission identity was reused with different attachments or text")
	}
	return entry.Wire, true, ctx.Err()
}

// DirectCreationAttempt preserves the original digest of text and ordered IDs.
func DirectCreationAttempt(text string, ids []string) string {
	data, _ := json.Marshal([]any{text, ids})
	return digestText(string(data))
}

// ReadDirectCreationUpload checks the original direct form submission. An
// accepted draft or adopted session must already carry its confirmed binding.
func (store *Store) ReadDirectCreationUpload(ctx context.Context, scopeID, slug, epoch, attempt, text, wire string, ids []string) (string, error) {
	if !idPattern.MatchString(scopeID) || !session.ValidSlug(slug) || !validPreparationEpoch(epoch) ||
		attempt != DirectCreationAttempt(text, ids) || len(ids) == 0 || !validPreparationText(wire) || wire == "" {
		return "", problem(409, "Initial files do not match the accepted creation")
	}
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	data, err := store.readCatalog(true)
	if err != nil {
		return "", err
	}
	entry, err := initialUploadByWire(&data, wire)
	if err != nil {
		return "", err
	}
	if entry.Scope != scopeID || entry.Attempt != attempt || entry.Text != strings.TrimSpace(text) || !slices.Equal(entry.Files, ids) {
		return "", problem(409, "Initial files do not match the accepted creation")
	}
	if err := store.confirmInitialUpload(ctx, &data, entry, slug, epoch, wire); err != nil {
		return "", err
	}
	return wire, nil
}

// ReferencesInitialUploads recognizes the canonical file footer made by this
// store. A receipt can contain ordinary text without any catalog record, but
// a receipt referring to files in this store cannot execute with missing proof.
func (store *Store) ReferencesInitialUploads(wire string) bool {
	index := strings.LastIndex(wire, initialAttachmentHeading)
	if index < 0 {
		return false
	}
	text := wire[:index]
	if text != "" {
		var separated bool
		text, separated = strings.CutSuffix(text, "\n\n")
		if !separated {
			return false
		}
	}
	var files []attachmentReference
	if err := json.Unmarshal([]byte(wire[index+len(initialAttachmentHeading):]), &files); err != nil ||
		len(files) == 0 || attachmentWire(text, files) != wire {
		return false
	}
	root := filepath.Join(store.Directory, "files")
	for _, file := range files {
		rel, err := filepath.Rel(root, file.Path)
		id, name, ok := strings.Cut(rel, string(filepath.Separator))
		if err != nil || !ok || !idPattern.MatchString(id) || strings.ContainsRune(name, filepath.Separator) {
			return false
		}
	}
	return true
}

// ValidateInitialText rejects a generated upload wire supplied without its
// claim. Ordinary text may mention attachments without reproducing the footer.
func (store *Store) ValidateInitialText(text string) error {
	if store.ReferencesInitialUploads(strings.TrimSpace(text)) {
		return problem(409, "initial attachment selection is missing")
	}
	return nil
}

// ConfirmCreationUploads passively verifies the original direct submission
// or exact prepared claim at the bound slug and epoch. Inherited fork
// references do not own their payloads and cannot satisfy this check.
func (store *Store) ConfirmCreationUploads(ctx context.Context, wire, slug, epoch string, claim *PreparationClaim) error {
	if !store.ReferencesInitialUploads(wire) {
		return nil
	}
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return err
	}
	defer lock.Close()
	data, err := store.readCatalog(true)
	if err != nil {
		return err
	}
	entry, err := initialUploadByWire(&data, wire)
	if err != nil {
		return err
	}
	if claim == nil {
		if entry.Attempt != DirectCreationAttempt(entry.Text, entry.Files) {
			return problem(409, "Initial attachment ownership changed")
		}
	} else if entry.Attempt != "preparation:"+claim.RequestID || entry.Scope != claim.ScopeID ||
		entry.Text != claim.OriginalText || entry.Wire != claim.Wire || claim.Slug != slug ||
		claim.Epoch != epoch || !slices.Equal(entry.Files, claim.FileIDs) {
		return problem(409, "Initial attachment ownership changed")
	}
	return store.confirmInitialUpload(ctx, &data, entry, slug, epoch, wire)
}

func (store *Store) confirmInitialUpload(ctx context.Context, data *catalog, entry submission, slug, epoch, wire string) error {
	scope := data.Scopes[entry.Scope]
	if scope.ID == "" || scope.Deleted || scope.Slug != slug || scope.Epoch != epoch ||
		entry.Kind != "initial" || (entry.State != "pending" && entry.State != "observed") || entry.Wire != wire {
		return problem(409, "Initial attachment ownership changed")
	}
	if scope.Draft && activeDraftClaims(data)[scope.ID] != 1 {
		return problem(409, "Initial files have a competing submission")
	}
	_, err := store.verifyPreparationFiles(ctx, data.Files, entry)
	var payload *InitialUploadPayloadError
	if err != nil && !errors.As(err, &payload) {
		return err
	}
	if confirmErr := store.confirmUploadDirectory(); confirmErr != nil {
		return confirmErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}

func (store *Store) confirmUploadDirectory() error {
	if err := store.syncCatalogDirectory(); err != nil {
		return fmt.Errorf("%w: %v", ErrPersistenceUnconfirmed, err)
	}
	return nil
}

func initialUploadByWire(data *catalog, wire string) (submission, error) {
	var found submission
	for _, entry := range data.Submissions {
		if entry.Wire != wire || entry.State == "cancelled" || !ownsInitialUpload(data, entry) {
			continue
		}
		if found.Scope != "" {
			return submission{}, problem(409, "Initial attachments have competing submissions")
		}
		found = entry
	}
	if found.Scope == "" {
		return submission{}, problem(409, "Initial attachment submission is unavailable")
	}
	return found, nil
}

func activeDraftClaims(data *catalog) map[string]int {
	counts := make(map[string]int)
	for _, entry := range data.Submissions {
		if data.Scopes[entry.Scope].Draft && entry.State != "cancelled" && entry.State != "prepared" {
			counts[entry.Scope]++
		}
	}
	return counts
}

func ownsInitialUpload(data *catalog, entry submission) bool {
	if entry.Kind != "initial" || len(entry.Files) == 0 {
		return false
	}
	for _, id := range entry.Files {
		if data.Files[id].Scope != entry.Scope {
			return false
		}
	}
	return true
}

// ClaimPreparation atomically freezes one exclusive initial submission. Older
// collectors retain its pending files without understanding its request ID.
func (store *Store) ClaimPreparation(ctx context.Context, requestID, scopeID, text string, ids []string) (string, error) {
	if len(ids) == 0 {
		if err := store.ValidateInitialText(text); err != nil {
			return "", err
		}
		return strings.TrimSpace(text), nil
	}
	if !idPattern.MatchString(requestID) {
		return "", problem(400, "Invalid session request identity")
	}
	var wire string
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		var changed bool
		var err error
		wire, changed, err = store.preparePreparation(ctx, data, requestID, scopeID, text, ids)
		var unavailable *InitialUploadPayloadError
		if !changed && (err == nil || errors.As(err, &unavailable)) {
			if confirmErr := store.confirmCatalog(); confirmErr != nil {
				return false, confirmErr
			}
		}
		return changed, err
	})
	return wire, err
}

// PreviewPreparation renders the candidate wire from an existing draft
// without writing a claim, timestamps or a compacted catalog.
func (store *Store) PreviewPreparation(ctx context.Context, requestID, scopeID, text string, ids []string) (string, PromptProjection, error) {
	if !idPattern.MatchString(requestID) || !idPattern.MatchString(scopeID) || len(ids) == 0 ||
		store.ValidateInitialText(text) != nil {
		return "", PromptProjection{}, ErrUploadCustody
	}
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return "", PromptProjection{}, err
	}
	defer lock.Close()
	if store.catalogUnconfirmed.Load() {
		return "", PromptProjection{}, ErrPersistenceUnconfirmed
	}
	data, err := store.readCatalog(true)
	if err != nil {
		return "", PromptProjection{}, err
	}
	wire, _, err := store.preparePreparation(ctx, &data, requestID, scopeID, text, ids)
	if err := errors.Join(err, ctx.Err()); err != nil {
		return "", PromptProjection{}, err
	}
	return wire, store.projectClaim(text, ids, data.Files), nil
}

// ValidatePreparation checks the same ready-file and exclusive-scope rules
// before an intent is persisted. ClaimPreparation rechecks them atomically.
func (store *Store) ValidatePreparation(ctx context.Context, requestID, scopeID, text string, ids []string) error {
	if len(ids) == 0 {
		return store.ValidateInitialText(text)
	}
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		// Compaction may save this transaction even when validation reports no
		// changes. Isolate the claim and file timestamps until intent is durable.
		candidate := *data
		candidate.Files = maps.Clone(data.Files)
		candidate.Submissions = maps.Clone(data.Submissions)
		_, _, err := store.preparePreparation(ctx, &candidate, requestID, scopeID, text, ids)
		return false, err
	})
}

func (store *Store) preparePreparation(ctx context.Context, data *catalog, requestID, scopeID, text string, ids []string) (string, bool, error) {
	key := scopeID + "/initial/preparation:" + requestID
	if previous, ok := data.Submissions[key]; ok {
		if err := preparationClaimConflict(data, scopeID, key); err != nil {
			return "", false, err
		}
		if previous.Scope != scopeID || previous.Kind != "initial" || previous.Attempt != "preparation:"+requestID ||
			previous.Text != text || !slices.Equal(previous.Files, ids) || (previous.State != "pending" && previous.State != "observed") {
			return "", false, problem(409, "Initial attachment request changed")
		}
		verified, err := store.verifyPreparationFiles(ctx, data.Files, previous)
		return verified.Wire, false, err
	}
	scope, ok := data.Scopes[scopeID]
	if !ok || scope.Deleted || !scope.Draft || scope.Slug != "" {
		return "", false, problem(409, "Initial attachment scope is unavailable")
	}
	if err := preparationMutation(data, scopeID); err != nil {
		return "", false, err
	}
	for _, sub := range data.Submissions {
		if sub.Scope == scopeID && sub.State != "cancelled" {
			return "", false, problem(409, "Initial files already belong to another submission")
		}
	}
	wire, changed, err := store.prepareSubmission(data, scopeID, "initial", "preparation:"+requestID, text, ids, true)
	if err == nil {
		_, err = store.verifyPreparationFiles(ctx, data.Files, data.Submissions[key])
	}
	return wire, changed, err
}

func preparationClaimConflict(data *catalog, scopeID, ownerKey string) error {
	scope, ok := data.Scopes[scopeID]
	if !ok || scope.Deleted {
		return problem(409, "Initial attachment ownership changed")
	}
	if scope.Draft {
		for key, sub := range data.Submissions {
			if key != ownerKey && sub.Scope == scopeID && sub.State != "cancelled" {
				return problem(409, "Initial files have a competing submission")
			}
		}
	}
	return nil
}

func (store *Store) BindPreparation(ctx context.Context, requestID, scopeID, wire, slug, epoch string) error {
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		key := scopeID + "/initial/preparation:" + requestID
		if err := preparationClaimConflict(data, scopeID, key); err != nil {
			return false, err
		}
		entry, ok := data.Submissions[key]
		scope := data.Scopes[scopeID]
		if !ok || entry.Wire != wire || (entry.State != "pending" && entry.State != "observed") || scope.Deleted ||
			(scope.Slug != "" && (scope.Slug != slug || scope.Epoch != epoch)) {
			return false, problem(409, "Initial attachment ownership changed")
		}
		if _, err := store.verifyPreparationFiles(ctx, data.Files, entry); err != nil {
			return false, err
		}
		scope.Slug, scope.Epoch = slug, epoch
		data.Scopes[scopeID] = scope
		return true, nil
	})
}

// PreparationClaim identifies one original bound preparation. OriginalText
// is the exact raw text captured by ClaimPreparation. Wire is the frozen
// rendered text from the caller's accepted preparation.
type PreparationClaim struct {
	RequestID, ScopeID string
	OriginalText, Wire string
	FileIDs            []string
	Slug, Epoch        string
	RequireBound       bool
	// RemovalThread permits inspection of exact deleted remnants. Only a
	// separate cold lifecycle proof may establish removal of the owner.
	RemovalThread string
}

type PreparationFile struct {
	ID   string
	Path string
	Size int64
}

// VerifiedPreparationClaim carries the original wire and ordered locally
// verified file paths. The caller retains destination and upload custody and
// verifies worker-namespace access to these paths before using the wire.
type VerifiedPreparationClaim struct {
	Wire  string
	Files []PreparationFile
}

// AdoptManagedPreparation converts exactly the original bound claim after its
// input receipt has been proved. A lost payload cannot undo an issued input.
// The caller owns the destination and current read authority.
func (store *Store) AdoptManagedPreparation(ctx context.Context, claim PreparationClaim, thread string) error {
	if !idPattern.MatchString(claim.RequestID) || !idPattern.MatchString(claim.ScopeID) ||
		!session.ValidSlug(claim.Slug) || !validPreparationEpoch(claim.Epoch) || thread == "" || len(claim.FileIDs) == 0 {
		return ErrUploadCustody
	}
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		attempt := "preparation:" + claim.RequestID
		key := claim.ScopeID + "/initial/" + attempt
		scope, entry := data.Scopes[claim.ScopeID], data.Submissions[key]
		if scope.ID != claim.ScopeID || scope.Deleted || scope.Slug != claim.Slug || scope.Epoch != claim.Epoch ||
			entry.Scope != scope.ID || entry.Kind != "initial" || entry.Attempt != attempt ||
			entry.Text != claim.OriginalText || entry.Wire != claim.Wire || !slices.Equal(entry.Files, claim.FileIDs) ||
			preparationClaimConflict(data, scope.ID, key) != nil {
			return false, ErrUploadCustody
		}
		if !scope.Draft && scope.Thread == thread && entry.State == "observed" {
			return false, store.confirmCatalog()
		}
		if !scope.Draft || scope.Thread != "" || entry.State != "pending" {
			return false, ErrUploadCustody
		}
		scope.Draft, scope.Thread, entry.State = false, thread, "observed"
		data.Scopes[scope.ID], data.Submissions[key] = scope, entry
		return true, nil
	})
}

// ConfirmPreparationAcceptance proves the frozen claim and current files in
// one catalog read. This path never creates, renews or binds an upload claim.
func (store *Store) ConfirmPreparationAcceptance(ctx context.Context, claims []PreparationClaim) error {
	unavailable, err := store.inspectPreparationAcceptance(ctx, claims, true, false)
	if err != nil {
		return err
	}
	for _, err := range unavailable {
		return err
	}
	return nil
}

// ObservePreparationAcceptance confirms metadata durability for passive
// progress. It does not confer permission to use the files.
func (store *Store) ObservePreparationAcceptance(ctx context.Context, claims []PreparationClaim) error {
	_, err := store.inspectPreparationAcceptance(ctx, claims, false, false)
	return err
}

// InspectPreparationPayloads identifies only local payload failures by their
// original request ID, after the whole batch passes ownership and durability
// checks. Only the sole cold opener may defer these failures.
func (store *Store) InspectPreparationPayloads(ctx context.Context, claims []PreparationClaim) (map[string]error, error) {
	return store.inspectPreparationAcceptance(ctx, claims, true, true)
}

// ErrPreparationSelectionRemoved means the catalog matches the removal
// helper's deleted shape. It does not prove a lifecycle operation happened.
var ErrPreparationSelectionRemoved = errors.New("initial attachment selection is unavailable")

func (store *Store) inspectPreparationAcceptance(ctx context.Context, claims []PreparationClaim, checkFiles, coldInspection bool) (map[string]error, error) {
	if len(claims) == 0 {
		return nil, nil
	}
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	data, err := store.readCatalog(true)
	if err != nil {
		return nil, err
	}
	// A draft can have only the one accepted live submission. Index those
	// counts once for this catalog view rather than scanning per claim.
	counts := make(map[string]int, len(claims))
	for _, claim := range claims {
		counts[claim.ScopeID] = 0
	}
	for _, entry := range data.Submissions {
		if _, relevant := counts[entry.Scope]; relevant && entry.State != "cancelled" {
			counts[entry.Scope]++
		}
	}
	var unavailable map[string]error
	var removed []PreparationClaim
	for _, claim := range claims {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		attempt := "preparation:" + claim.RequestID
		key := claim.ScopeID + "/initial/" + attempt
		scope := data.Scopes[claim.ScopeID]
		entry := data.Submissions[key]
		if coldInspection && claim.RemovalThread != "" && (scope.ID == "" || scope.Deleted) {
			removed = append(removed, claim)
			continue
		}
		if scope.ID == "" || scope.ID != claim.ScopeID || scope.Deleted ||
			(scope.Draft && counts[scope.ID] != 1) ||
			(scope.Slug == "" && (claim.RequireBound || !scope.Draft || scope.Epoch != "")) ||
			(scope.Slug != "" && (scope.Slug != claim.Slug || scope.Epoch != claim.Epoch)) ||
			entry.Scope != scope.ID || entry.Kind != "initial" || entry.Attempt != attempt ||
			(entry.State != "pending" && entry.State != "observed") ||
			entry.Text != claim.OriginalText || entry.Wire != claim.Wire || !slices.Equal(entry.Files, claim.FileIDs) {
			return nil, problem(409, "Initial attachment ownership changed")
		}
		if coldInspection && claim.RemovalThread != "" && (scope.Draft || scope.Thread != claim.RemovalThread || entry.State != "observed") {
			return nil, problem(409, "Initial attachment ownership changed")
		}
		if checkFiles {
			var tombstoneThread string
			if coldInspection && claim.RequireBound && !scope.Draft && entry.State == "observed" {
				tombstoneThread = scope.Thread
			}
			if _, err := store.inspectPreparationFiles(ctx, data.Files, entry, tombstoneThread); err != nil {
				var payload *InitialUploadPayloadError
				if !errors.As(err, &payload) {
					return nil, err
				}
				if unavailable == nil {
					unavailable = make(map[string]error)
				}
				unavailable[claim.RequestID] = payload
			}
		}
	}
	if len(removed) != 0 {
		if err := store.inspectRemovedPreparationClaims(ctx, data, removed); err != nil {
			return nil, err
		}
		if unavailable == nil {
			unavailable = make(map[string]error)
		}
		for _, claim := range removed {
			unavailable[claim.RequestID] = ErrPreparationSelectionRemoved
		}
	}
	if err := store.confirmUploadDirectory(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return unavailable, nil
}

func (store *Store) inspectRemovedPreparationClaims(ctx context.Context, data catalog, claims []PreparationClaim) error {
	held := problem(409, "Initial attachment ownership changed")
	type destination struct{ slug, epoch string }
	scopes := make(map[string]bool, len(claims))
	destinations := make(map[destination]bool, len(claims))
	attempts := make(map[string]PreparationClaim, len(claims))
	for _, claim := range claims {
		if err := ctx.Err(); err != nil {
			return err
		}
		scope, hasScope := data.Scopes[claim.ScopeID]
		if scopes[claim.ScopeID] || (hasScope && (scope.ID != claim.ScopeID || !scope.Deleted || scope.Draft || scope.Slug != claim.Slug ||
			scope.Epoch != claim.Epoch || scope.Thread != claim.RemovalThread)) {
			return held
		}
		if err := store.inspectRemovedPreparationFiles(data, claim, hasScope); err != nil {
			return err
		}
		scopes[claim.ScopeID] = true
		destinations[destination{claim.Slug, claim.Epoch}] = true
		attempts["preparation:"+claim.RequestID] = claim
	}
	for _, other := range data.Scopes {
		if !other.Deleted && destinations[destination{other.Slug, other.Epoch}] {
			return held
		}
	}
	for _, entry := range data.Submissions {
		if scopes[entry.Scope] {
			return held
		}
		// Inherited references can remain only as references to the same
		// original selection. They do not prove ownership of its files.
		if claim, found := attempts[entry.Attempt]; found && (entry.Kind != "initial" || entry.State != "observed" ||
			entry.Text != claim.OriginalText || entry.Wire != claim.Wire || !slices.Equal(entry.Files, claim.FileIDs)) {
			return held
		}
	}
	return nil
}

func (store *Store) inspectRemovedPreparationFiles(data catalog, claim PreparationClaim, hasScope bool) error {
	held := problem(409, "Initial attachment ownership changed")
	index := strings.LastIndex(claim.Wire, initialAttachmentHeading)
	var files []attachmentReference
	if index < 0 || json.Unmarshal([]byte(claim.Wire[index+len(initialAttachmentHeading):]), &files) != nil ||
		len(files) == 0 || len(files) != len(claim.FileIDs) || attachmentWire(claim.OriginalText, files) != claim.Wire {
		return held
	}
	seen := make(map[string]bool, len(files))
	for i, id := range claim.FileIDs {
		file := files[i]
		if !idPattern.MatchString(id) || seen[id] || file.Size < 0 || file.Path != store.filePath(fileRecord{ID: id, Name: file.Name}, false) {
			return held
		}
		seen[id] = true
		if record, ok := data.Files[id]; ok && (!hasScope || record.ID != id || record.Scope != claim.ScopeID || record.State != "deleted" ||
			record.Name != file.Name || record.Size != file.Size || record.Offset != record.Size || len(record.Checksums) != 0) {
			return held
		}
	}
	return nil
}

// ReadPreparationClaim verifies the original claim under a shared catalog
// lock. The caller supplies the authorized preparation and confirms its
// binding through the existing BindPreparation operation. This read neither
// creates an upload claim nor confirms uncertain catalog writes.
func (store *Store) ReadPreparationClaim(ctx context.Context, claim PreparationClaim) (VerifiedPreparationClaim, error) {
	var zero VerifiedPreparationClaim
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if !idPattern.MatchString(claim.RequestID) || !session.ValidSlug(claim.Slug) ||
		!validPreparationEpoch(claim.Epoch) ||
		(claim.ScopeID != "" && !idPattern.MatchString(claim.ScopeID)) ||
		!validPreparationText(claim.OriginalText) || !validPreparationText(claim.Wire) || claim.Wire == "" ||
		len(claim.FileIDs) > DefaultPromptFiles {
		return zero, problem(400, "Invalid accepted preparation claim")
	}
	if len(claim.FileIDs) == 0 {
		// Text-only ClaimPreparation saves no upload record.
		if strings.TrimSpace(claim.OriginalText) != claim.Wire {
			return zero, problem(409, "Initial preparation wire changed")
		}
		if err := store.ValidateInitialText(claim.Wire); err != nil {
			return zero, err
		}
		return VerifiedPreparationClaim{Wire: claim.Wire}, nil
	}
	if claim.ScopeID == "" {
		return zero, problem(400, "Missing initial attachment scope")
	}
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return zero, err
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if store.catalogUnconfirmed.Load() {
		return zero, ErrPersistenceUnconfirmed
	}
	data, err := store.readCatalog(true)
	if err != nil {
		return zero, err
	}
	attempt := "preparation:" + claim.RequestID
	key := claim.ScopeID + "/initial/" + attempt
	if err := preparationClaimConflict(&data, claim.ScopeID, key); err != nil {
		return zero, err
	}
	scope := data.Scopes[claim.ScopeID]
	entry, ok := data.Submissions[key]
	if !ok || scope.ID != claim.ScopeID || !scope.Draft || scope.Thread != "" ||
		scope.Slug != claim.Slug || scope.Epoch != claim.Epoch ||
		entry.Scope != scope.ID || entry.Kind != "initial" || entry.Attempt != attempt || entry.State != "pending" ||
		entry.QueueID != "" || entry.ItemID != "" || entry.Text != claim.OriginalText || entry.Wire != claim.Wire ||
		!slices.Equal(entry.Files, claim.FileIDs) {
		return zero, problem(409, "Initial attachment ownership changed")
	}
	return store.verifyPreparationFiles(ctx, data.Files, entry)
}

// ErrUploadCustody holds managed use when the original claim or payload
// cannot be verified. Ordinary upload and historical reads use their
// existing contracts.
var ErrUploadCustody = errors.New("upload custody could not be verified")

// SendClaim identifies the pending submission already saved by Prepare.
// Text is the exact normalized text retained in that submission.
type SendClaim struct {
	ScopeID, Attempt, Slug, Thread, Epoch string
	Text, Wire                            string
	FileIDs                               []string
}

// UploadClaimFile is the exact file verified by the retained chunk proof.
// A caller can use this identity to establish visibility in a worker mount.
type UploadClaimFile struct {
	Path          string
	Device, Inode uint64
	Size          int64
}

// PromptProjection comes from an ordered managed upload selection. Its
// literals are generated from the same catalog paths used by the wire renderer.
type PromptProjection struct {
	VisibleBytes int
	Literals     []string
}

func (store *Store) projectClaim(text string, ids []string, records map[string]fileRecord) PromptProjection {
	projection := PromptProjection{VisibleBytes: len(strings.TrimSpace(text)), Literals: make([]string, 0, 2*len(ids))}
	seen := make(map[string]bool, 2*len(ids))
	for _, id := range ids {
		path := store.filePath(records[id], false)
		encoded, _ := json.Marshal(path)
		for _, literal := range []string{path, string(encoded[1 : len(encoded)-1])} {
			if !seen[literal] {
				projection.Literals = append(projection.Literals, literal)
				seen[literal] = true
			}
		}
	}
	return projection
}

type UploadClaimProof struct {
	Files      []UploadClaimFile
	Projection PromptProjection
	Recheck    func(context.Context) error
}

// VerifyPreparationClaim proves the original bound draft when thread is
// empty, or the same observed submission for its exact adopted thread.
// The proof and its metadata recheck confirm the retained catalog directory.
// The caller retains its existing exclusions through use and calls the
// returned proof's metadata check after waits and immediately before use.
func (store *Store) VerifyPreparationClaim(ctx context.Context, claim PreparationClaim, thread string) (*UploadClaimProof, error) {
	if !idPattern.MatchString(claim.RequestID) || claim.RemovalThread != "" {
		return nil, ErrUploadCustody
	}
	state := "pending"
	if thread != "" {
		state = "observed"
	}
	return store.verifyUploadClaim(ctx,
		Scope{ID: claim.ScopeID, Slug: claim.Slug, Thread: thread, Epoch: claim.Epoch, Draft: thread == ""},
		submission{Scope: claim.ScopeID, Kind: "initial", Attempt: "preparation:" + claim.RequestID,
			Text: claim.OriginalText, Wire: claim.Wire, Files: claim.FileIDs, State: state})
}

// ClaimSend freezes a managed attachment selection in the exact existing
// conversation scope. The caller has already checked its delivery key under
// destination exclusion. A lost claim acknowledgement can reopen this claim.
func (store *Store) ClaimSend(ctx context.Context, claim SendClaim) (string, PromptProjection, error) {
	if !idPattern.MatchString(claim.ScopeID) || !idPattern.MatchString(claim.Attempt) ||
		!session.ValidSlug(claim.Slug) || claim.Thread == "" || !validPreparationEpoch(claim.Epoch) ||
		len(claim.FileIDs) == 0 || store.ValidateInitialText(claim.Text) != nil {
		return "", PromptProjection{}, ErrUploadCustody
	}
	var wire string
	var projection PromptProjection
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		scope := data.Scopes[claim.ScopeID]
		if scope.ID != claim.ScopeID || scope.Deleted || scope.Draft || scope.Slug != claim.Slug ||
			scope.Thread != claim.Thread || scope.Epoch != claim.Epoch {
			return false, ErrUploadCustody
		}
		key := claim.ScopeID + "/send/" + claim.Attempt
		if prior, ok := data.Submissions[key]; ok && prior.State != "pending" {
			return false, ErrUploadCustody
		}
		var changed bool
		var err error
		wire, changed, err = store.prepareSubmission(data, scope.ID, "send", claim.Attempt, claim.Text, claim.FileIDs, true)
		if err != nil {
			return false, err
		}
		if _, err := store.preparationFileMetadata(ctx, data.Files, data.Submissions[key], false); err != nil {
			return false, err
		}
		projection = store.projectClaim(claim.Text, claim.FileIDs, data.Files)
		return changed, nil
	})
	return wire, projection, err
}

// SettleSendClaim records the original proved input item, or ends a claim
// proved refused before input (empty item). It checks only the retained claim,
// so passive receipt recovery works after loss of the file payload.
func (store *Store) SettleSendClaim(ctx context.Context, claim SendClaim, item string) error {
	return store.settleSendClaim(ctx, claim, item, false)
}

// SettleSteerClaim can also prove nonissue before an upload claim was acquired.
func (store *Store) SettleSteerClaim(ctx context.Context, claim SendClaim, item string) error {
	return store.settleSendClaim(ctx, claim, item, item == "")
}

func (store *Store) settleSendClaim(ctx context.Context, claim SendClaim, item string, allowAbsent bool) error {
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		scope := data.Scopes[claim.ScopeID]
		key := claim.ScopeID + "/send/" + claim.Attempt
		entry, ok := data.Submissions[key]
		if !ok && allowAbsent {
			return false, nil
		}
		if !ok || scope.ID != claim.ScopeID || scope.Deleted || scope.Draft || scope.Slug != claim.Slug ||
			scope.Thread != claim.Thread || scope.Epoch != claim.Epoch || entry.Scope != scope.ID ||
			entry.Kind != "send" || entry.Attempt != claim.Attempt || entry.QueueID != "" ||
			entry.Text != claim.Text || entry.Wire != claim.Wire || !slices.Equal(entry.Files, claim.FileIDs) {
			return false, ErrUploadCustody
		}
		state := "observed"
		if item == "" {
			state = "cancelled"
		}
		if entry.State == state && entry.ItemID == item {
			return false, nil
		}
		if entry.State != "pending" || entry.ItemID != "" {
			return false, ErrUploadCustody
		}
		entry.State, entry.ItemID = state, item
		data.Submissions[key] = entry
		return true, nil
	})
}

// HistoryClaim identifies a retained submission joined to a proved input row.
type HistoryClaim struct {
	ScopeID, Kind, Attempt, ItemID string
	TextSHA256, Wire               string
	FileIDs                        []string
}

// HistoryAttachments returns presentation metadata and the projection derived
// from the retained wire. It owns neither transcript nor file permission.
type HistoryAttachments struct {
	Files      []conversationbackend.Attachment
	Projection PromptProjection
}

// ReadHistoryClaims checks a page's original claims against one catalog view.
// It does not open payloads, mutate submissions or confirm an uncertain write.
func (backend *Backend) ReadHistoryClaims(ctx context.Context, slug, thread, epoch string, claims []HistoryClaim) ([]HistoryAttachments, error) {
	store := backend.Store
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if store.catalogUnconfirmed.Load() {
		return nil, ErrPersistenceUnconfirmed
	}
	data, err := store.readCatalog(true)
	if err != nil {
		return nil, err
	}
	resolved := make([]HistoryAttachments, len(claims))
	for i, claim := range claims {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		scope := data.Scopes[claim.ScopeID]
		entry := data.Submissions[claim.ScopeID+"/"+claim.Kind+"/"+claim.Attempt]
		if scope.ID == "" || scope.ID != claim.ScopeID || scope.Deleted || scope.Draft ||
			scope.Slug != slug || scope.Thread != thread || scope.Epoch != epoch ||
			entry.Scope != scope.ID || entry.Kind != claim.Kind || entry.Attempt != claim.Attempt ||
			entry.Wire != claim.Wire || digestText(entry.Text) != claim.TextSHA256 ||
			entry.QueueID != "" || !slices.Equal(entry.Files, claim.FileIDs) || len(entry.Files) == 0 {
			continue
		}
		switch claim.Kind {
		case "initial":
			if entry.State != "observed" || entry.ItemID != "" {
				continue
			}
		case "send":
			if !(entry.State == "pending" && entry.ItemID == "" || entry.State == "observed" && entry.ItemID == claim.ItemID) {
				continue
			}
		default:
			continue
		}
		if _, err := store.preparationFileMetadata(ctx, data.Files, entry, false); err != nil {
			continue
		}
		files := make([]conversationbackend.Attachment, 0, len(entry.Files))
		for _, id := range entry.Files {
			record := data.Files[id]
			link := backend.BaseURL + "/" + id + "/content?conversationScope=" + url.QueryEscape(backend.ConversationScope)
			files = append(files, conversationbackend.Attachment{ID: id, Name: record.Name, Size: record.Size, State: record.State, DownloadURL: link})
		}
		resolved[i] = HistoryAttachments{Files: files, Projection: store.projectClaim(entry.Text, entry.Files, data.Files)}
	}
	return resolved, ctx.Err()
}

// VerifySendClaim proves the exact pending Send without preparing or
// renewing it. The proof and its metadata recheck confirm the retained
// catalog directory. The caller retains its existing exclusions through
// use and calls the returned proof's metadata check after waits and before use.
func (store *Store) VerifySendClaim(ctx context.Context, claim SendClaim) (*UploadClaimProof, error) {
	if !idPattern.MatchString(claim.Attempt) || claim.Thread == "" {
		return nil, ErrUploadCustody
	}
	return store.verifyUploadClaim(ctx, Scope{ID: claim.ScopeID, Slug: claim.Slug, Thread: claim.Thread, Epoch: claim.Epoch},
		submission{Scope: claim.ScopeID, Kind: "send", Attempt: claim.Attempt,
			Text: claim.Text, Wire: claim.Wire, Files: claim.FileIDs, State: "pending"})
}

// VerifyRetainedSendClaim reopens the original claim of a proved direct input.
// The input receipt can lead the upload catalog's pending-to-observed update.
func (store *Store) VerifyRetainedSendClaim(ctx context.Context, slug, thread, epoch string, proof HistoryClaim) (*UploadClaimProof, error) {
	if proof.Kind != "send" || !idPattern.MatchString(proof.Attempt) || proof.ItemID == "" {
		return nil, ErrUploadCustody
	}
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return nil, err
	}
	data, readErr := store.readCatalog(true)
	lock.Close()
	if readErr != nil || store.catalogUnconfirmed.Load() {
		return nil, ErrUploadCustody
	}
	current := data.Submissions[proof.ScopeID+"/send/"+proof.Attempt]
	if digestText(current.Text) != proof.TextSHA256 ||
		!(current.State == "observed" && current.ItemID == proof.ItemID || current.State == "pending" && current.ItemID == "") {
		return nil, ErrUploadCustody
	}
	return store.verifyUploadClaim(ctx,
		Scope{ID: proof.ScopeID, Slug: slug, Thread: thread, Epoch: epoch},
		submission{Scope: proof.ScopeID, Kind: "send", Attempt: proof.Attempt, Text: current.Text,
			Wire: proof.Wire, Files: proof.FileIDs, State: current.State, ItemID: current.ItemID})
}

func (store *Store) verifyUploadClaim(ctx context.Context, scope Scope, claim submission) (*UploadClaimProof, error) {
	limits := store.UploadLimits
	if !idPattern.MatchString(scope.ID) || !session.ValidSlug(scope.Slug) || !validPreparationEpoch(scope.Epoch) ||
		!validPreparationText(scope.Thread) || !validPreparationText(claim.Text) || !validPreparationText(claim.Wire) ||
		claim.Wire == "" || len(claim.Files) == 0 || len(claim.Files) > min(limits.Files, DefaultPromptFiles) ||
		limits.ChunkBytes <= 0 {
		return nil, ErrUploadCustody
	}
	claim.Files = slices.Clone(claim.Files)
	var records []fileRecord
	var projection PromptProjection
	if err := store.readUploadClaim(ctx, scope, claim, func(found []fileRecord) error {
		records = found
		// The catalog has already matched its exact ordered selection and wire.
		paths := make(map[string]fileRecord, len(records))
		for _, record := range records {
			paths[record.ID] = record
		}
		projection = store.projectClaim(claim.Text, claim.Files, paths)
		return nil
	}); err != nil {
		return nil, err
	}

	var total int64
	for _, record := range records {
		if record.Size > limits.FileBytes || record.Size > limits.PromptBytes-total {
			return nil, ErrUploadCustody
		}
		total += record.Size
		count := int64(0)
		if record.Size != 0 {
			count = (record.Size-1)/limits.ChunkBytes + 1
		}
		if count != int64(len(record.Checksums)) {
			return nil, ErrUploadCustody
		}
	}

	files, err := store.openUploadFilesDirectory()
	if err != nil {
		return nil, err
	}
	defer unix.Close(files)
	pins := make([]unix.Stat_t, len(records))
	buffer := make([]byte, 64<<10)
	for i, record := range records {
		pins[i], err = store.verifyUploadFile(ctx, files, record, limits.ChunkBytes, buffer)
		if err != nil {
			return nil, err
		}
	}

	// Reopen only the selected evidence. A caller can use the same check
	// at its final admitted cut without reading payload bytes again.
	recheck := func(ctx context.Context) error {
		if store.UploadLimits != limits {
			return ErrUploadCustody
		}
		return store.readUploadClaim(ctx, scope, claim, func(current []fileRecord) error {
			if !reflect.DeepEqual(records, current) {
				return ErrUploadCustody
			}
			files, err := store.openUploadFilesDirectory()
			if err != nil {
				return err
			}
			defer unix.Close(files)
			for i, record := range current {
				if err := ctx.Err(); err != nil {
					return err
				}
				parent, err := openPrivateUploadDirectoryAt(files, record.ID)
				if err != nil {
					return err
				}
				info, err := uploadFileInfoAt(parent, filepath.Base(store.filePath(record, false)))
				unix.Close(parent)
				if err != nil || !sameUploadFile(pins[i], info) {
					return ErrUploadCustody
				}
			}
			return ctx.Err()
		})
	}
	if err := recheck(ctx); err != nil {
		return nil, err
	}
	identities := make([]UploadClaimFile, len(records))
	for i, record := range records {
		identities[i] = UploadClaimFile{Path: store.filePath(record, false), Device: pins[i].Dev, Inode: pins[i].Ino, Size: pins[i].Size}
	}
	return &UploadClaimProof{Files: identities, Projection: projection, Recheck: recheck}, nil
}

func (store *Store) readUploadClaim(ctx context.Context, scope Scope, claim submission, use func([]fileRecord) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return ErrUploadCustody
	}
	defer lock.Close()
	if store.catalogUnconfirmed.Load() {
		return ErrPersistenceUnconfirmed
	}
	data, err := store.readCatalog(true)
	if err != nil {
		return ErrUploadCustody
	}
	key := claim.Scope + "/" + claim.Kind + "/" + claim.Attempt
	current, entry := data.Scopes[scope.ID], data.Submissions[key]
	if current.ID != scope.ID || current.Deleted || current.Draft != scope.Draft || current.Slug != scope.Slug ||
		current.Thread != scope.Thread || current.Epoch != scope.Epoch ||
		entry.Scope != claim.Scope || entry.Kind != claim.Kind || entry.Attempt != claim.Attempt ||
		entry.State != claim.State || entry.QueueID != "" ||
		(entry.State == "pending" && entry.ItemID != "" || claim.Kind == "send" && entry.ItemID != claim.ItemID) ||
		entry.Text != claim.Text || entry.Wire != claim.Wire || !slices.Equal(entry.Files, claim.Files) {
		return ErrUploadCustody
	}
	if scope.Draft && preparationClaimConflict(&data, scope.ID, key) != nil {
		return ErrUploadCustody
	}
	if _, err := store.preparationFileMetadata(ctx, data.Files, entry, false); err != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return ErrUploadCustody
	}
	records := make([]fileRecord, 0, len(entry.Files))
	for _, id := range entry.Files {
		records = append(records, data.Files[id])
	}
	// A cold reader can see a rename the writer failed to confirm. The
	// catalog contents were synced before rename. Confirm the directory
	// under the shared lock before checking the final named identities.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := store.confirmUploadDirectory(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return use(records)
}

func openPrivateUploadDirectoryAt(parent int, name string) (int, error) {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, ErrUploadCustody
	}
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil || info.Uid != uint32(os.Geteuid()) || info.Mode&0077 != 0 {
		unix.Close(fd)
		return -1, ErrUploadCustody
	}
	return fd, nil
}

func (store *Store) openUploadFilesDirectory() (int, error) {
	root, err := openPrivateUploadDirectoryAt(unix.AT_FDCWD, store.Directory)
	if err != nil {
		return -1, err
	}
	defer unix.Close(root)
	return openPrivateUploadDirectoryAt(root, "files")
}

func uploadFileInfoAt(parent int, name string) (unix.Stat_t, error) {
	var info unix.Stat_t
	if err := unix.Fstatat(parent, name, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return info, ErrUploadCustody
	}
	return info, nil
}

func sameUploadFile(before, after unix.Stat_t) bool {
	return before.Dev == after.Dev && before.Ino == after.Ino && before.Uid == after.Uid &&
		before.Mode == after.Mode && before.Size == after.Size && before.Ctim == after.Ctim && before.Mtim == after.Mtim
}

func (store *Store) verifyUploadFile(ctx context.Context, files int, record fileRecord, chunkBytes int64, buffer []byte) (unix.Stat_t, error) {
	var before, after unix.Stat_t
	parent, err := openPrivateUploadDirectoryAt(files, record.ID)
	if err != nil {
		return before, err
	}
	defer unix.Close(parent)
	name := filepath.Base(store.filePath(record, false))
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return before, ErrUploadCustody
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	named, err := uploadFileInfoAt(parent, name)
	if err != nil || unix.Fstat(fd, &before) != nil || before.Mode != unix.S_IFREG|0400 ||
		before.Uid != uint32(os.Geteuid()) || before.Size != record.Size || !sameUploadFile(before, named) {
		return before, ErrUploadCustody
	}
	if err := verifyUploadChunks(ctx, file, record, chunkBytes, buffer); err != nil {
		return before, err
	}
	named, err = uploadFileInfoAt(parent, name)
	if err != nil || unix.Fstat(fd, &after) != nil || !sameUploadFile(before, after) || !sameUploadFile(before, named) {
		return before, ErrUploadCustody
	}
	return before, ctx.Err()
}

func verifyUploadChunks(ctx context.Context, file io.Reader, record fileRecord, chunkBytes int64, buffer []byte) error {
	hash := sha256.New()
	var sum [sha256.Size]byte
	left := record.Size
	for _, checksum := range record.Checksums {
		hash.Reset()
		chunk := min(left, chunkBytes)
		left -= chunk
		for chunk > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(chunk, int64(len(buffer)))
			if _, err := io.ReadFull(file, buffer[:n]); err != nil {
				return ErrUploadCustody
			}
			hash.Write(buffer[:n])
			chunk -= n
		}
		if hex.EncodeToString(hash.Sum(sum[:0])) != checksum {
			return ErrUploadCustody
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var extra [1]byte
	if n, err := file.Read(extra[:]); n != 0 || err != io.EOF {
		return ErrUploadCustody
	}
	return nil
}

func validPreparationText(value string) bool {
	return len(value) <= session.MaxMessageBytes && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func validPreparationEpoch(epoch string) bool {
	if len(epoch) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(epoch)
	return err == nil && strings.ToLower(epoch) == epoch
}

// InitialUploadPayloadError identifies a changed individual file after its
// catalog identity, frozen wire and private directory have been checked.
type InitialUploadPayloadError struct {
	*conversation.UploadError
	// Nonempty only for a valid observed tombstone found in cold inspection.
	DeletedThread string
}

func (e *InitialUploadPayloadError) Unwrap() error { return e.UploadError }

func (store *Store) verifyPreparationFiles(ctx context.Context, records map[string]fileRecord, entry submission) (VerifiedPreparationClaim, error) {
	return store.inspectPreparationFiles(ctx, records, entry, "")
}

func (store *Store) preparationFileMetadata(ctx context.Context, records map[string]fileRecord, entry submission, allowDeleted bool) ([]PreparationFile, error) {
	files := make([]PreparationFile, 0, len(entry.Files))
	descriptions := make([]attachmentReference, 0, len(entry.Files))
	seen := make(map[string]bool, len(entry.Files))
	for _, id := range entry.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		record, ok := records[id]
		completed := record.State == "ready" || (allowDeleted && record.State == "deleted" && len(record.Checksums) == 0)
		if !ok || seen[id] || record.Scope != entry.Scope || !completed || record.Offset != record.Size {
			return nil, problem(409, "An initial attachment is unavailable")
		}
		seen[id] = true
		path := store.filePath(record, false)
		files = append(files, PreparationFile{ID: id, Path: path, Size: record.Size})
		descriptions = append(descriptions, attachmentReference{record.Name, record.Size, path})
	}
	if attachmentWire(entry.Text, descriptions) != entry.Wire {
		return nil, problem(409, "Initial attachment paths do not match the saved wire")
	}
	return files, nil
}

func (store *Store) inspectPreparationFiles(ctx context.Context, records map[string]fileRecord, entry submission, tombstoneThread string) (VerifiedPreparationClaim, error) {
	var zero VerifiedPreparationClaim
	files, err := store.preparationFileMetadata(ctx, records, entry, tombstoneThread != "")
	if err != nil {
		return zero, err
	}
	if !retainedUploadDirectory(store.Directory) || !retainedUploadDirectory(filepath.Join(store.Directory, "files")) {
		return zero, problem(409, "Initial attachment directory is unavailable")
	}
	var missingOrChanged, deleted bool
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		tombstone := records[file.ID].State == "deleted"
		directory := filepath.Dir(file.Path)
		if !retainedUploadDirectory(directory) {
			if tombstone {
				if _, err := os.Lstat(directory); errors.Is(err, os.ErrNotExist) {
					deleted = true
					continue
				}
			}
			return zero, problem(409, "An initial attachment changed")
		}
		info, err := os.Lstat(file.Path)
		if errors.Is(err, os.ErrNotExist) {
			if tombstone {
				deleted = true
			} else {
				missingOrChanged = true
			}
			continue
		}
		if err != nil || !info.Mode().IsRegular() || !uploadOwned(info) {
			return zero, problem(409, "An initial attachment changed")
		}
		if info.Mode() != 0400 || info.Size() != file.Size {
			if tombstone {
				return zero, problem(409, "An initial attachment changed")
			}
			missingOrChanged = true
		}
		deleted = deleted || tombstone
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if missingOrChanged || deleted {
		payload := &InitialUploadPayloadError{UploadError: &conversation.UploadError{Status: 409, Message: "An initial attachment changed"}}
		if deleted {
			payload.DeletedThread = tombstoneThread
		}
		return zero, payload
	}
	return VerifiedPreparationClaim{Wire: entry.Wire, Files: files}, nil
}

func retainedUploadDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && privateUploadDirectory(info) && uploadOwned(info)
}

type attachmentReference struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Path string `json:"path"`
}

const initialAttachmentHeading = "Attached local files (inputs; keep these files outside version control):\n"

func attachmentWire(text string, descriptions []attachmentReference) string {
	encoded, _ := json.MarshalIndent(descriptions, "", "  ")
	return strings.TrimSpace(text + "\n\n" + initialAttachmentHeading + string(encoded))
}

func (store *Store) prepareSubmission(data *catalog, scopeID, kind, attempt, text string, ids []string, pending bool) (wire string, changed bool, err error) {
	if len(ids) > store.UploadLimits.Files {
		return "", false, problem(400, "Too many files for one prompt")
	}
	key := scopeID + "/" + kind + "/" + attempt
	if previous, ok := data.Submissions[key]; ok {
		if previous.Text != text || !slices.Equal(previous.Files, ids) {
			return "", false, problem(409, "Submission identity was reused with different attachments or text")
		}
		if previous.State != "prepared" && previous.State != "cancelled" {
			wire = previous.Wire
			return wire, false, nil
		}
	}
	if len(ids) == 0 {
		wire = strings.TrimSpace(text)
		return wire, false, nil
	}
	if len(data.Submissions) >= maxRecords {
		return "", false, problem(507, "Too many stored attachment submissions")
	}
	descriptions := make([]attachmentReference, 0, len(ids))
	var total int64
	seen := map[string]bool{}
	for _, id := range ids {
		record, ok := data.Files[id]
		if !ok || !accessible(data, scopeID, id) || record.State != "ready" || seen[id] {
			return "", false, problem(400, "An attachment is unavailable, incomplete or repeated")
		}
		seen[id] = true
		total += record.Size
		if total > store.UploadLimits.PromptBytes {
			return "", false, problem(413, "Attachments exceed the prompt size limit")
		}
		info, err := os.Lstat(store.filePath(record, false))
		if err != nil || !info.Mode().IsRegular() || info.Size() != record.Size {
			return "", false, problem(409, "An uploaded file is unavailable")
		}
		descriptions = append(descriptions, attachmentReference{record.Name, record.Size, store.filePath(record, false)})
	}
	wire = attachmentWire(text, descriptions)
	if len(wire) > session.MaxMessageBytes {
		return "", false, problem(413, "Message and attachment references exceed the prompt limit")
	}
	data.Submissions[key] = submission{Scope: scopeID, Kind: kind, Attempt: attempt, Text: text, Wire: wire, Files: append([]string(nil), ids...), State: "pending"}
	if kind == "initial" && !pending {
		entry := data.Submissions[key]
		entry.State = "prepared"
		data.Submissions[key] = entry
	}
	for _, id := range ids {
		record := data.Files[id]
		record.Updated = store.Now()
		data.Files[id] = record
	}
	return wire, true, nil
}

func backendAttachment(file codex.Attachment) conversationbackend.Attachment {
	return conversationbackend.Attachment{ID: file.ID, Name: file.Name, Size: file.Size, State: file.State, DownloadURL: file.DownloadURL, DeleteURL: file.DeleteURL, References: file.References}
}
func digestText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// The Codex API is a thin caller of the same catalog observer as Pi.
func (backend *Backend) ObserveTranscript(ctx context.Context, transcript *codex.Transcript) error {
	neutral := conversationbackend.Transcript{}
	for _, entry := range transcript.Entries {
		neutral.Entries = append(neutral.Entries, conversationbackend.TranscriptEntry{Kind: entry.Kind, Text: entry.Text, ItemID: entry.ItemID, ClientUserMessageID: entry.ClientUserMessageID, ClientUserMessageDigest: entry.ClientUserMessageDigest})
	}
	if err := backend.ObserveNeutralTranscript(ctx, &neutral); err != nil {
		return err
	}
	for i, entry := range neutral.Entries {
		if entry.DisplayText == nil {
			continue
		}
		transcript.Entries[i].DisplayText = entry.DisplayText
		for _, file := range entry.Attachments {
			transcript.Entries[i].Attachments = append(transcript.Entries[i].Attachments, codex.Attachment{ID: file.ID, Name: file.Name, Size: file.Size, State: file.State, DownloadURL: file.DownloadURL, DeleteURL: file.DeleteURL, References: file.References})
		}
	}
	return nil
}

func (backend *Backend) ObserveNeutralTranscript(ctx context.Context, transcript *conversationbackend.Transcript) error {
	return backend.Store.transaction(ctx, func(data *catalog) (bool, error) {
		changed := false
		for index := range transcript.Entries {
			entry := &transcript.Entries[index]
			if entry.Kind != "userMessage" {
				continue
			}
			if backend.ConversationScope != "" && (entry.ClientUserMessageID == "" || entry.ClientUserMessageDigest != digestText(entry.Text)) {
				continue
			}
			for key, sub := range data.Submissions {
				if sub.Scope != backend.ScopeID || sub.Wire != entry.Text || (sub.Kind != "initial" && sub.Attempt != entry.ClientUserMessageID && sub.ItemID != entry.ItemID) {
					continue
				}
				if sub.Kind == "initial" && ((sub.ItemID != "" && sub.ItemID != entry.ItemID) || backend.InitialInputID != "" && (entry.ClientUserMessageID != backend.InitialInputID || entry.ClientUserMessageDigest != digestText(entry.Text))) {
					continue
				}
				display := sub.Text
				entry.DisplayText = &display
				for _, id := range sub.Files {
					file := backend.view(data, data.Files[id]).Attachment
					if backend.ReadOnly {
						file.DeleteURL = ""
					}
					entry.Attachments = append(entry.Attachments, backendAttachment(file))
				}
				if sub.State != "observed" || sub.ItemID != entry.ItemID {
					sub.State = "observed"
					sub.ItemID = entry.ItemID
					data.Submissions[key] = sub
					changed = true
				}
				break
			}
		}
		return changed, nil
	})
}
func (backend *Backend) ObserveQueue(ctx context.Context, queue []codex.QueueEntry) error {
	return backend.Store.transaction(ctx, func(data *catalog) (bool, error) {
		changed := false
		for index := range queue {
			entry := &queue[index]
			for key, sub := range data.Submissions {
				if sub.Scope != backend.ScopeID || sub.Kind != "queue" || sub.Attempt != entry.ClientUserMessageID || sub.Wire != entry.Text {
					continue
				}
				display := sub.Text
				entry.DisplayText = &display
				for _, id := range sub.Files {
					entry.Attachments = append(entry.Attachments, backend.view(data, data.Files[id]).Attachment)
				}
				if (sub.State == "pending" || sub.State == "queued") && (sub.State != "queued" || sub.QueueID != entry.ID) {
					sub.State = "queued"
					sub.QueueID = entry.ID
					data.Submissions[key] = sub
					changed = true
				}
				break
			}
		}
		return changed, nil
	})
}

// ReleaseRefusedQueue settles a pending binding after the native queue proved
// this exact input was never submitted. A queued or observed binding must stay.
func (backend *Backend) ReleaseRefusedQueue(ctx context.Context, attempt, wire string) error {
	return backend.Store.transaction(ctx, func(data *catalog) (bool, error) {
		key := backend.ScopeID + "/queue/" + attempt
		entry, ok := data.Submissions[key]
		if !ok || entry.Wire != wire || (entry.State != "pending" && entry.State != "cancelled") {
			return false, problem(409, "The queued attachment reference changed")
		}
		if entry.State == "cancelled" {
			return false, nil
		}
		entry.State = "cancelled"
		data.Submissions[key] = entry
		return true, nil
	})
}

func (backend *Backend) QueueDeleted(ctx context.Context, id string) error {
	return backend.Store.transaction(ctx, func(data *catalog) (bool, error) {
		changed := false
		for key, entry := range data.Submissions {
			if entry.Scope == backend.ScopeID && entry.QueueID == id && entry.State != "observed" {
				entry.State = "cancelled"
				data.Submissions[key] = entry
				changed = true
			}
		}
		return changed, nil
	})
}

// Collect only expires unsubmitted files. Session removal requires explicit
// completed deletion evidence supplied through RemoveSession.
func (store *Store) Collect(ctx context.Context) error {
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		pinned := map[string]bool{}
		for _, entry := range data.Submissions {
			if entry.State != "cancelled" && entry.State != "prepared" {
				for _, id := range entry.Files {
					pinned[id] = true
				}
			}
		}
		changed := false
		for id, record := range data.Files {
			if record.State != "deleted" && !pinned[id] && store.Now().Sub(record.Updated) >= draftLifetime {
				record.State = "deleted"
				record.Checksums = nil
				data.Files[id] = record
				changed = true
			}
		}
		return changed, nil
	})
	if err != nil {
		return err
	}
	return store.reclaim(ctx, nil)
}

// Only the collector passes a nil selection and may sweep unrecorded blobs.
// An explicit delete repeats the exact ownership predicate in this transaction.
func (store *Store) reclaim(ctx context.Context, selectFile func(*catalog, fileRecord) bool) error {
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		filesRoot := filepath.Join(store.Directory, "files")
		selected := make(map[string]bool)
		if selectFile == nil {
			entries, err := os.ReadDir(filesRoot)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
			for _, entry := range entries {
				if _, known := data.Files[entry.Name()]; !known && idPattern.MatchString(entry.Name()) {
					selected[entry.Name()] = true
				}
			}
		}
		for _, record := range data.Files {
			if record.State == "deleted" && (selectFile == nil || selectFile(data, record)) {
				selected[record.ID] = true
			}
		}
		if len(selected) == 0 {
			return false, nil
		}
		// A different process may have observed a rename whose directory
		// sync failed. Confirm the current catalog before removing any bytes.
		if err := store.confirmCatalog(); err != nil {
			return false, err
		}
		for id := range selected {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if err := os.RemoveAll(filepath.Join(filesRoot, id)); err != nil {
				return false, err
			}
		}
		dir, err := os.Open(filesRoot)
		if err == nil {
			err = dir.Sync()
			dir.Close()
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		return store.compact(data, selected), nil
	})
}

func (store *Store) RemoveSession(ctx context.Context, slug, thread, epoch string) error {
	owned := func(scope Scope) bool {
		return scope.Slug == slug && scope.Epoch == epoch && (scope.Draft || scope.Thread == thread)
	}
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		changed := false
		for id, scope := range data.Scopes {
			if scope.Slug == slug && scope.Epoch == epoch && !scope.Draft && thread == "" {
				return false, errors.New("retired thread identity is required to remove session uploads")
			}
			if owned(scope) && !scope.Deleted {
				scope.Deleted = true
				data.Scopes[id] = scope
				changed = true
			}
		}
		for id, record := range data.Files {
			if owned(data.Scopes[record.Scope]) && record.State != "deleted" {
				record.State = "deleted"
				record.Checksums = nil
				data.Files[id] = record
				changed = true
			}
		}
		for key, sub := range data.Submissions {
			if owned(data.Scopes[sub.Scope]) {
				delete(data.Submissions, key)
				changed = true
			}
		}
		return changed, nil
	})
	if err != nil {
		return err
	}
	return store.reclaim(ctx, func(data *catalog, record fileRecord) bool {
		scope := data.Scopes[record.Scope]
		return scope.Deleted && owned(scope)
	})
}

// Fork derives inherited references from the actual fork transcript, including
// submissions whose acknowledgement was lost before the source was observed.
func (store *Store) Fork(ctx context.Context, sourceThread string, target Scope, entries []codex.TranscriptEntry) error {
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		changed := false
		for _, sub := range data.Submissions {
			scope := data.Scopes[sub.Scope]
			if scope.Thread != sourceThread || sub.State == "cancelled" {
				continue
			}
			for _, entry := range entries {
				if entry.Kind != "userMessage" || entry.Text != sub.Wire {
					continue
				}
				sub.Scope = target.ID
				sub.State = "observed"
				sub.ItemID = entry.ItemID
				key := target.ID + "/" + sub.Kind + "/" + sub.Attempt
				if _, exists := data.Submissions[key]; !exists {
					data.Submissions[key] = sub
					changed = true
				}
				break
			}
		}
		return changed, nil
	})
}

func (store *Store) Scopes(ctx context.Context) ([]Scope, error) {
	var result []Scope
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		for _, scope := range data.Scopes {
			result = append(result, scope)
		}
		return false, nil
	})
	return result, err
}

var _ conversation.UploadStore = (*Backend)(nil)
var _ conversation.AttachmentProvider = (*Backend)(nil)

// CreationUploadOwner identifies a retained receipt, independent of the two
// goal fields that can project the same immutable wire.
type CreationUploadOwner struct {
	ReceiptID, Slug, Epoch, PreparationID string
	Deleted, Unfinished                   bool
}

// RetainCreations joins actual initial uploads to confirmed receipts before
// allowing claims or cleanup. Repeated plain text creates no upload owner.
func (store *Store) RetainCreations(ctx context.Context, goals map[string][]CreationUploadOwner) error {
	if len(goals) == 0 {
		return nil
	}
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		changed, matched := false, false
		var payloadErr error
		wires := make(map[string]bool)
		claims := activeDraftClaims(data)
		for key, entry := range data.Submissions {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			owners := goals[entry.Wire]
			if len(owners) == 0 || entry.State == "cancelled" || !ownsInitialUpload(data, entry) {
				continue
			}
			if wires[entry.Wire] {
				return false, problem(409, "Initial attachments have competing submissions")
			}
			wires[entry.Wire] = true
			owner, err := chooseCreationUploadOwner(owners)
			if err != nil {
				return false, err
			}
			if strings.HasPrefix(entry.Attempt, "preparation:") {
				// Preparation claims retain their UUID and binding protocol.
				if owner.PreparationID != "" && entry.Attempt != "preparation:"+owner.PreparationID {
					return false, problem(409, "Initial attachment ownership changed")
				}
				continue
			}
			if owner.PreparationID != "" {
				return false, problem(409, "Initial attachment ownership changed")
			}
			if entry.Attempt != DirectCreationAttempt(entry.Text, entry.Files) {
				return false, problem(409, "Direct creation attachment identity changed")
			}
			scope := data.Scopes[entry.Scope]
			if owner.ReceiptID == "" {
				// A conflict can only release its own still-bound draft.
				for _, retired := range owners {
					if retired.Deleted && scope.Draft && scope.Slug == retired.Slug && scope.Epoch == retired.Epoch {
						scope.Slug, scope.Epoch = "", ""
						data.Scopes[scope.ID] = scope
						entry.State = "cancelled"
						data.Submissions[key] = entry
						changed = true
						break
					}
				}
				continue
			}
			if scope.ID != entry.Scope || scope.Deleted ||
				(scope.Slug == "" && (!scope.Draft || scope.Epoch != "" || entry.State != "prepared")) ||
				(scope.Slug != "" && (scope.Slug != owner.Slug || scope.Epoch != owner.Epoch)) {
				return false, problem(409, "Initial files belong to another creation")
			}
			if scope.Draft {
				ownClaim := 0
				if entry.State != "prepared" {
					ownClaim = 1
				}
				if claims[scope.ID] != ownClaim {
					return false, problem(409, "Initial files have a competing submission")
				}
			}
			matched = true
			if entry.State == "observed" {
				continue
			}
			if entry.State != "prepared" && entry.State != "pending" {
				return false, problem(409, "Initial attachment ownership changed")
			}
			if _, err := store.verifyPreparationFiles(ctx, data.Files, entry); err != nil {
				var unavailable *InitialUploadPayloadError
				if !errors.As(err, &unavailable) {
					return false, err
				}
				payloadErr = err
			}
			if entry.State == "prepared" {
				scope.Slug, scope.Epoch = owner.Slug, owner.Epoch
				entry.State = "pending"
				data.Scopes[entry.Scope], data.Submissions[key] = scope, entry
				claims[scope.ID]++
				changed = true
			}
		}
		for wire, owners := range goals {
			if wires[wire] {
				continue
			}
			for _, owner := range owners {
				if !owner.Deleted && owner.Unfinished {
					return false, problem(409, "Initial attachment submission is unavailable")
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if payloadErr != nil {
			// Report a local payload failure only after all other claims are
			// checked and the existing catalog is durably observable.
			if err := store.confirmUploadDirectory(); err != nil {
				return false, err
			}
			return false, payloadErr
		}
		if matched && !changed {
			return false, store.confirmUploadDirectory()
		}
		return changed, nil
	})
}

func chooseCreationUploadOwner(candidates []CreationUploadOwner) (CreationUploadOwner, error) {
	var owner CreationUploadOwner
	for _, candidate := range candidates {
		if candidate.Deleted {
			continue
		}
		if owner.ReceiptID != "" && owner != candidate {
			return CreationUploadOwner{}, problem(409, "Initial files match multiple accepted creations")
		}
		owner = candidate
	}
	return owner, nil
}

func (store *Store) HasThread(ctx context.Context, thread string) (bool, error) {
	found := false
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		for _, sub := range data.Submissions {
			if data.Scopes[sub.Scope].Thread == thread {
				found = true
				break
			}
		}
		return false, nil
	})
	return found, err
}

func ForWorkspace(workspace, stateRoot string) (*Store, error) {
	if !filepath.IsAbs(workspace) || !filepath.IsAbs(stateRoot) {
		return nil, errors.New("workspace and user state root must be absolute")
	}
	return New(filepath.Join(userstate.WorkspaceDirectory(stateRoot, "portal", workspace), "uploads"), workspace)
}
