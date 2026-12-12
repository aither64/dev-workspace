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
	compacted := store.compact(&data)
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
		if !idPattern.MatchString(id) || record.ID != id || record.Size < 0 || record.Offset < 0 || record.Offset > record.Size || len(record.Checksums) > 4096 {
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
func (store *Store) compact(data *catalog) bool {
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
		if file.State != "uploading" && len(file.Checksums) != 0 {
			file.Checksums = nil
			data.Files[id] = file
			changed = true
		}
		if file.State == "deleted" && !referenced[id] && (data.Scopes[file.Scope].Deleted || store.Now().Sub(file.Updated) >= draftLifetime) {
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
	digest := sha256.Sum256([]byte(wire))
	return store.AdoptInitial(ctx, hex.EncodeToString(digest[:]), slug, thread, epoch)
}

// AdoptInitial also recovers initial uploads when session creation was completed
// by the CLI or an older portal after a rollback.
func (store *Store) AdoptInitial(ctx context.Context, digest, slug, thread, epoch string) error {
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		changed := false
		for key, entry := range data.Submissions {
			hash := sha256.Sum256([]byte(entry.Wire))
			if entry.Kind != "initial" || hex.EncodeToString(hash[:]) != digest {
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
	return conversation.Upload{Attachment: file, Offset: record.Offset, Checksums: append([]string(nil), record.Checksums...)}
}

type Backend struct {
	Store             *Store
	ScopeID           string
	BaseURL           string
	ReadOnly          bool
	InitialInputID    string // Trusted Pi initial receipt identity; never a browser field.
	ConversationScope string // Download links use the same opaque browser scope as events.
	CheckIdle         func(context.Context, []Scope) error
	LockReferences    func(context.Context, []Scope) (func(), error)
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
		record.Checksums = nil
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
	if backend.LockReferences != nil {
		scopes := map[string]Scope{}
		err := store.transaction(ctx, func(data *catalog) (bool, error) {
			if !accessible(data, backend.ScopeID, id) {
				return false, problem(404, "File is unavailable")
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
		if record.State == "deleted" {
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
	return store.reclaim(ctx)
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

// ClaimPreparation atomically freezes one exclusive initial submission. Older
// collectors retain its pending files without understanding its request ID.
func (store *Store) ClaimPreparation(ctx context.Context, requestID, scopeID, text string, ids []string) (string, error) {
	if len(ids) == 0 {
		return strings.TrimSpace(text), nil
	}
	if !idPattern.MatchString(requestID) {
		return "", problem(400, "Invalid session request identity")
	}
	var wire string
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		var changed bool
		var err error
		wire, changed, err = store.preparePreparation(data, requestID, scopeID, text, ids)
		if err == nil && !changed {
			err = store.confirmCatalog()
		}
		return changed, err
	})
	return wire, err
}

// ValidatePreparation checks the same ready-file and exclusive-scope rules
// before an intent is persisted. ClaimPreparation rechecks them atomically.
func (store *Store) ValidatePreparation(ctx context.Context, requestID, scopeID, text string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		// Compaction may save this transaction even when validation reports no
		// changes. Isolate the claim and file timestamps until intent is durable.
		candidate := *data
		candidate.Files = maps.Clone(data.Files)
		candidate.Submissions = maps.Clone(data.Submissions)
		_, _, err := store.preparePreparation(&candidate, requestID, scopeID, text, ids)
		return false, err
	})
}

func (store *Store) preparePreparation(data *catalog, requestID, scopeID, text string, ids []string) (string, bool, error) {
	key := scopeID + "/initial/preparation:" + requestID
	if previous, ok := data.Submissions[key]; ok {
		if err := preparationClaimConflict(data, scopeID, key); err != nil {
			return "", false, err
		}
		if previous.Text != text || !slices.Equal(previous.Files, ids) || (previous.State != "pending" && previous.State != "observed") {
			return "", false, problem(409, "Initial attachment request changed")
		}
		return previous.Wire, false, nil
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
	return store.prepareSubmission(data, scopeID, "initial", "preparation:"+requestID, text, ids, true)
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

func (store *Store) verifyPreparationFiles(ctx context.Context, records map[string]fileRecord, entry submission) (VerifiedPreparationClaim, error) {
	var zero VerifiedPreparationClaim
	files := make([]PreparationFile, 0, len(entry.Files))
	descriptions := make([]attachmentReference, 0, len(entry.Files))
	seen := make(map[string]bool, len(entry.Files))
	if !retainedUploadDirectory(filepath.Join(store.Directory, "files")) {
		return zero, problem(409, "Initial attachment directory is unavailable")
	}
	for _, id := range entry.Files {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		record, ok := records[id]
		if !ok || seen[id] || record.Scope != entry.Scope || record.State != "ready" || record.Offset != record.Size {
			return zero, problem(409, "An initial attachment is unavailable")
		}
		seen[id] = true
		path := store.filePath(record, false)
		info, err := os.Lstat(path)
		if err != nil || info.Mode() != 0400 || !uploadOwned(info) || info.Size() != record.Size ||
			!retainedUploadDirectory(filepath.Dir(path)) {
			return zero, problem(409, "An initial attachment changed")
		}
		files = append(files, PreparationFile{ID: id, Path: path, Size: record.Size})
		descriptions = append(descriptions, attachmentReference{record.Name, record.Size, path})
	}
	if attachmentWire(entry.Text, descriptions) != entry.Wire {
		return zero, problem(409, "Initial attachment paths do not match the saved wire")
	}
	if err := ctx.Err(); err != nil {
		return zero, err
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

func attachmentWire(text string, descriptions []attachmentReference) string {
	encoded, _ := json.MarshalIndent(descriptions, "", "  ")
	return strings.TrimSpace(text + "\n\nAttached local files (inputs; keep these files outside version control):\n" + string(encoded))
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
	return store.reclaim(ctx)
}

// reclaim only unlinks durably obsolete blobs; it never expires another draft.
func (store *Store) reclaim(ctx context.Context) error {
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		filesRoot := filepath.Join(store.Directory, "files")
		entries, err := os.ReadDir(filesRoot)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		for _, entry := range entries {
			if _, known := data.Files[entry.Name()]; !known && idPattern.MatchString(entry.Name()) {
				if err := os.RemoveAll(filepath.Join(filesRoot, entry.Name())); err != nil {
					return false, err
				}
			}
		}
		for _, record := range data.Files {
			if record.State == "deleted" {
				if err := os.RemoveAll(filepath.Dir(store.filePath(record, false))); err != nil {
					return false, err
				}
			}
		}
		return false, nil
	})
}

func (store *Store) RemoveSession(ctx context.Context, slug, thread, epoch string) error {
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		owned := map[string]bool{}
		changed := false
		for id, scope := range data.Scopes {
			if scope.Slug == slug && scope.Epoch == epoch && !scope.Deleted && !scope.Draft && thread == "" {
				return false, errors.New("retired thread identity is required to remove session uploads")
			}
			if scope.Slug == slug && ((scope.Thread == thread || scope.Draft) && scope.Epoch == epoch) && !scope.Deleted {
				scope.Deleted = true
				data.Scopes[id] = scope
				owned[id] = true
				changed = true
			}
		}
		for id, record := range data.Files {
			if owned[record.Scope] {
				record.State = "deleted"
				record.Checksums = nil
				data.Files[id] = record
			}
		}
		for key, sub := range data.Submissions {
			if owned[sub.Scope] {
				delete(data.Submissions, key)
			}
		}
		store.compact(data)
		return changed, nil
	})
	if err != nil {
		return err
	}
	return store.reclaim(ctx)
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

// RetainCreations pins accepted initial prompts before draft expiry. Callers must
// supply all durable creation receipts, including paused and unresolved ones.
func (store *Store) RetainCreations(ctx context.Context, goals map[string]Scope) error {
	return store.transaction(ctx, func(data *catalog) (bool, error) {
		changed := false
		for key, entry := range data.Submissions {
			owner, accepted := goals[entry.Wire]
			if accepted && owner.Deleted && entry.Kind == "initial" && data.Scopes[entry.Scope].Draft {
				scope := data.Scopes[entry.Scope]
				scope.Slug, scope.Epoch = "", ""
				data.Scopes[scope.ID] = scope
				entry.State = "cancelled"
				data.Submissions[key] = entry
				changed = true
				continue
			}
			if entry.Kind == "initial" && entry.State == "prepared" && accepted {
				scope := data.Scopes[entry.Scope]
				if scope.Slug != "" && (scope.Slug != owner.Slug || scope.Epoch != owner.Epoch) {
					return false, problem(409, "Initial files belong to another creation")
				}
				scope.Slug = owner.Slug
				scope.Epoch = owner.Epoch
				data.Scopes[scope.ID] = scope
				entry.State = "pending"
				data.Submissions[key] = entry
				changed = true
			}
		}
		return changed, nil
	})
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
