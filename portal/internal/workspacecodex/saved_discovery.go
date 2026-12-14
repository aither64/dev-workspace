package workspacecodex

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aither64/codex-web/codex"
	"golang.org/x/sys/unix"
)

// The shared reader covers the saved-file part only. Require the exact
// same indexed, loaded and submission evidence inside its two samples.
func (c *Client) CheckThreadlessScope(ctx context.Context, cwd string, shared bool) error {
	if !shared {
		return RequireThreadlessConversations(ctx, c, cwd)
	}
	return c.withSavedScope(ctx, cwd, func() error {
		return RequireThreadlessConversations(ctx, indexedObservation{c}, cwd)
	})
}

type indexedObservation struct{ *Client }

func (c indexedObservation) RequireSavedConversationAbsence(ctx context.Context, cwd string) error {
	projects, err := c.checkSavedIndex(ctx, cwd)
	if err != nil {
		return err
	}
	return c.recheckProjects(ctx, projects)
}

// Selected 0.160's bare state-only list can turn an unavailable DB into empty.
// Explicit project selectors and project/list propagate those errors instead.
// Saved headers independently account for imports that have never been indexed.
func (c *Client) RequireSavedConversationAbsence(ctx context.Context, cwd string) error {
	if !canonicalObservationCWD(cwd) {
		return errors.New("conversation absence requires an exact canonical directory")
	}
	projects, err := c.checkSavedIndex(ctx, cwd)
	if err != nil {
		return err
	}
	files, err := c.savedConversationScopes(ctx, cwd)
	if err != nil {
		return err
	}
	if err := c.recheckProjects(ctx, projects); err != nil {
		return err
	}
	return files.recheck(ctx, c)
}

func (c *Client) recheckProjects(ctx context.Context, projects []string) error {
	recheck, cancel := context.WithTimeout(ctx, time.Minute)
	again, err := c.absenceProjects(recheck)
	cancel()
	if err != nil || !slices.Equal(projects, again) {
		return observationFailure("absence_unavailable", "Native projects changed during conversation absence proof.")
	}
	return nil
}

// Bound native calls separately from the local rollout scan. The caller
// can impose a tighter deadline across the entire observation.
func (c *Client) checkSavedIndex(ctx context.Context, cwd string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	projects, err := c.absenceProjects(ctx)
	if err != nil {
		return nil, observationFailure("absence_unavailable", err.Error())
	}
	selectors := []*string{nil}
	for _, project := range projects {
		selectors = append(selectors, &project)
	}
	for _, project := range selectors {
		for _, archived := range []bool{false, true} {
			var page struct {
				Data       *[]codex.ThreadMetadata `json:"data"`
				NextCursor *string                 `json:"nextCursor"`
			}
			err := c.Request(ctx, "thread/list", map[string]any{
				"cwd": cwd, "projectId": project, "archived": archived,
				"sourceKinds": ArchiveDiscoverySourceKinds(), "modelProviders": []string{},
				"useStateDbOnly": true, "sortDirection": "asc", "limit": 1,
			}, &page)
			if err != nil || page.Data == nil {
				return nil, observationFailure("absence_unavailable", "Indexed conversation absence cannot be verified.")
			}
			if len(*page.Data) != 0 || page.NextCursor != nil {
				return nil, observationFailure("conversation_residue", "A conversation or incomplete index contradicts threadless tracking.")
			}
		}
	}
	return projects, nil
}

func (c *Client) absenceProjects(ctx context.Context) ([]string, error) {
	ids, cursors := map[string]bool{}, map[string]bool{}
	cursor := ""
	for pages := 0; pages < 64; pages++ {
		var page struct {
			Data *[]struct {
				ID string `json:"id"`
			} `json:"data"`
			NextCursor *string `json:"nextCursor"`
		}
		params := map[string]any{"limit": 100, "sortKey": "position", "sortDirection": "asc"}
		if cursor != "" {
			params["cursor"] = cursor
		}
		if err := c.Request(ctx, "project/list", params, &page); err != nil {
			return nil, fmt.Errorf("enumerate native projects: %w", err)
		}
		if page.Data == nil || len(*page.Data) > 100 {
			return nil, errors.New("native project discovery has an invalid data array")
		}
		for _, project := range *page.Data {
			if !observationID(project.ID, true) || strings.TrimSpace(project.ID) == "" || ids[project.ID] {
				return nil, errors.New("native project identity is invalid or repeated")
			}
			ids[project.ID] = true
		}
		if page.NextCursor == nil {
			result := make([]string, 0, len(ids))
			for id := range ids {
				result = append(result, id)
			}
			slices.Sort(result)
			return result, nil
		}
		if !observationID(*page.NextCursor, true) || len(*page.NextCursor) > 4096 || cursors[*page.NextCursor] {
			return nil, errors.New("native project discovery has an invalid or repeated cursor")
		}
		cursors[*page.NextCursor], cursor = true, *page.NextCursor
	}
	return nil, errors.New("native project discovery exceeded its page bound")
}

type savedScopeFile struct {
	cwd, fallbackID string
	info            os.FileInfo
	prefixHash      [sha256.Size]byte
	metadata        *codex.ThreadMetadata // exact public fallback, only when the header cannot prove scope
}
type savedScopeDirectory struct {
	info  os.FileInfo
	names []string
}
type savedScopes struct {
	directories       map[string]savedScopeDirectory
	files             map[string]savedScopeFile
	metadataRemaining time.Duration
}

// Compressed or incomplete headers can require a native read per file.
// Charge both passes to one allowance, excluding local filesystem work.
func (proof *savedScopes) savedMetadata(ctx context.Context, c *Client, id string) (codex.ThreadMetadata, error) {
	if proof.metadataRemaining <= 0 {
		return codex.ThreadMetadata{}, context.DeadlineExceeded
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, proof.metadataRemaining)
	defer cancel()
	metadata, err := c.ReadThreadMetadata(ctx, id, false)
	proof.metadataRemaining -= time.Since(start)
	return metadata, err
}

func ownedSavedInfo(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid()) && info.Mode()&os.ModeSymlink == 0
}

func savedInventoryChanged() error {
	return observationFailure("saved_inventory_changed", "The saved conversation list changed during discovery.")
}

func (c *Client) savedConversationScopes(ctx context.Context, cwd string) (*savedScopes, error) {
	home, err := filepath.EvalSymlinks(c.CodexHome)
	info, statErr := os.Lstat(c.CodexHome)
	if err != nil || statErr != nil || !canonicalArchivePath(c.CodexHome) || home != c.CodexHome || !info.IsDir() || !ownedSavedInfo(info) {
		return nil, observationFailure("absence_unavailable", "Saved conversation home cannot be verified.")
	}
	proof := &savedScopes{
		directories: map[string]savedScopeDirectory{}, files: map[string]savedScopeFile{},
		metadataRemaining: time.Minute,
	}
	proof.directories[home] = savedScopeDirectory{info: info} // home identity, not unrelated home contents
	for _, root := range []string{filepath.Join(home, "sessions"), filepath.Join(home, "archived_sessions")} {
		if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
			proof.directories[root] = savedScopeDirectory{}
			continue
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if walkErr != nil {
				return walkErr
			}
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				return savedInventoryChanged()
			}
			if err != nil || !ownedSavedInfo(info) {
				return errors.New("saved path ownership or identity is unavailable")
			}
			if info.IsDir() {
				entries, err := os.ReadDir(path)
				if err != nil {
					return err
				}
				names := make([]string, 0, len(entries))
				for _, child := range entries {
					names = append(names, child.Name())
				}
				proof.directories[path] = savedScopeDirectory{info: info, names: names}
				return nil
			}
			file, err := classifySavedFile(path, info)
			if err != nil {
				return err
			}
			if file.fallbackID != "" {
				metadata, err := proof.resolveSavedFile(ctx, c, path, file.fallbackID)
				if err != nil {
					return err
				}
				file.metadata = &metadata
				file.cwd = metadata.Cwd
			}
			if file.cwd == cwd {
				return savedConflict()
			}
			proof.files[path] = file
			return nil
		})
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, savedInventoryChanged()
			}
			var refused *ObservationError
			if errors.As(err, &refused) {
				return nil, err
			}
			return nil, observationFailure("absence_unavailable", err.Error())
		}
	}
	return proof, nil
}

func savedConflict() error {
	return observationFailure("conversation_residue", "A saved conversation uses the session directory.")
}

func (proof *savedScopes) resolveSavedFile(ctx context.Context, c *Client, path, id string) (codex.ThreadMetadata, error) {
	metadata, err := proof.savedMetadata(ctx, c, id)
	if err != nil || metadata.ID != id || !canonicalObservationCWD(metadata.Cwd) || metadata.Path == nil || !sameSavedSpelling(path, *metadata.Path) {
		return codex.ThreadMetadata{}, errors.New("saved conversation scope cannot be positively verified")
	}
	return metadata, nil
}

// Both the one-shot scanner and the change reader use the same strict
// classification. Never cache an identity obtained through native fallback.
func classifySavedFile(path string, info os.FileInfo) (savedScopeFile, error) {
	file := savedScopeFile{info: info}
	if !ownedSavedInfo(info) || !info.Mode().IsRegular() {
		return file, errors.New("saved rollout is not a regular owned file")
	}
	match := archiveRolloutPattern.FindStringSubmatch(strings.TrimSuffix(filepath.Base(path), ".zst"))
	if len(match) != 2 {
		return file, errors.New("saved rollout filename has no exact thread identity")
	}
	if strings.HasSuffix(path, ".zst") {
		if sibling, err := os.Lstat(strings.TrimSuffix(path, ".zst")); err == nil {
			if !sibling.Mode().IsRegular() || !ownedSavedInfo(sibling) {
				return file, errors.New("plain rollout sibling is invalid")
			}
			return file, nil // native plain-first convention
		} else if !errors.Is(err, os.ErrNotExist) {
			return file, err
		}
	} else {
		prefix, err := savedPrefix(path, info)
		if err != nil {
			return file, err
		}
		file.prefixHash = sha256.Sum256(prefix)
		if len(prefix) > archiveHeaderLimit {
			return file, errors.New("saved first metadata record exceeds its bound")
		}
		header, err := decodeArchiveHeader(prefix)
		if err == nil && header.ID != match[1] {
			return file, errors.New("saved header contradicts its filename identity")
		}
		if err == nil && header.Cwd != nil && canonicalObservationCWD(*header.Cwd) {
			file.cwd = *header.Cwd
			return file, nil
		}
	}
	file.fallbackID = match[1]
	return file, nil
}

func sameSavedSpelling(path, metadataPath string) bool {
	return canonicalArchivePath(metadataPath) && strings.TrimSuffix(path, ".zst") == strings.TrimSuffix(metadataPath, ".zst")
}

func savedPrefix(path string, before os.FileInfo) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() {
		return nil, errors.New("saved rollout changed while opening")
	}
	return readArchivePrefix(file)
}

func (proof *savedScopes) recheck(ctx context.Context, c *Client) error {
	unknown := func() error {
		return observationFailure("absence_unavailable", "Saved conversation scope changed during absence proof.")
	}
	for path, directory := range proof.directories {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if directory.info == nil {
			if err == nil {
				return savedInventoryChanged()
			}
			if !errors.Is(err, os.ErrNotExist) {
				return unknown()
			}
			continue
		}
		if directory.names != nil && errors.Is(err, os.ErrNotExist) {
			return savedInventoryChanged()
		}
		if err != nil || !info.IsDir() || !ownedSavedInfo(info) || !os.SameFile(info, directory.info) {
			return unknown()
		}
		if directory.names != nil {
			entries, err := os.ReadDir(path)
			if errors.Is(err, os.ErrNotExist) {
				return savedInventoryChanged()
			}
			if err != nil {
				return unknown()
			}
			names := make([]string, 0, len(entries))
			for _, child := range entries {
				names = append(names, child.Name())
			}
			if !slices.Equal(names, directory.names) {
				return savedInventoryChanged()
			}
		}
	}
	for path, file := range proof.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return savedInventoryChanged()
		}
		if err != nil || !info.Mode().IsRegular() || !ownedSavedInfo(info) || !os.SameFile(info, file.info) {
			return unknown()
		}
		if !strings.HasSuffix(path, ".zst") {
			// Re-read the same bounded bytes. A second JSON decode cannot
			// strengthen the identity proved by the first pass.
			prefix, err := savedPrefix(path, info)
			if errors.Is(err, os.ErrNotExist) {
				return savedInventoryChanged()
			}
			if err != nil || sha256.Sum256(prefix) != file.prefixHash {
				return unknown()
			}
		}
		if file.metadata != nil {
			metadata, err := proof.savedMetadata(ctx, c, file.metadata.ID)
			if err != nil || !reflect.DeepEqual(metadata, *file.metadata) {
				return unknown()
			}
		}
		current, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return savedInventoryChanged()
		}
		if err != nil || !os.SameFile(info, current) {
			return unknown()
		}
	}
	return nil
}
