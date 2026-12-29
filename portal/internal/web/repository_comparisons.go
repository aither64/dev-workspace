package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/repository"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"golang.org/x/sys/unix"
)

// Comparison records are additive private portal state, separate from the
// session manifest and lifecycle journals. Old package generations ignore them.
type savedRepositoryComparison struct {
	Schema     int                   `json:"schema"`
	Slug       string                `json:"slug"`
	Repository string                `json:"repository"`
	Pair       repository.ReviewPair `json:"pair"`
	SavedAt    time.Time             `json:"savedAt"`
}

func (s *repositoryReviewService) comparisonPath(slug, repo, head string) string {
	return filepath.Join(s.directory, repository.ReviewID(slug+"\x00"+repo), head+".json")
}
func (s *repositoryReviewService) loadComparison(slug, repo, head string) (*repository.ReviewPair, error) {
	file, err := os.Open(s.comparisonPath(slug, repo, head))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 8193))
	if err != nil {
		return nil, err
	}
	if len(data) > 8192 {
		return nil, errors.New("saved repository comparison is too large")
	}
	var saved savedRepositoryComparison
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&saved); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("saved repository comparison has trailing data")
	}
	if saved.Schema != 1 || saved.Slug != slug || saved.Repository != repo || saved.Pair.Head != head || !repositoryObjectID(saved.Pair.Base) || !repositoryObjectID(saved.Pair.Head) || saved.SavedAt.IsZero() {
		return nil, errors.New("saved repository comparison has an unexpected identity")
	}
	return &saved.Pair, nil
}
func repositoryObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func (s *repositoryReviewService) saveComparison(ctx context.Context, slug, repo string, pair repository.ReviewPair) error {
	if !repositoryObjectID(pair.Base) || !repositoryObjectID(pair.Head) {
		return errors.New("invalid repository comparison")
	}
	target := s.comparisonPath(slug, repo, pair.Head)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(target+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	previous, err := s.loadComparison(slug, repo, pair.Head)
	if err != nil {
		return err
	}
	// The first exact pair for a head is immutable, including its label.
	if previous != nil {
		if *previous == pair {
			return nil
		}
		if previous.Warning == "" {
			if pair.Warning != "" || previous.Base == pair.Base {
				return nil
			}
			return errors.New("a different comparison is already saved for this head")
		}
	}
	data, err := json.Marshal(savedRepositoryComparison{Schema: 1, Slug: slug, Repository: repo, Pair: pair, SavedAt: time.Now().UTC()})
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(target), ".comparison-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), target); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync repository comparison: %w", err)
	}
	return nil
}

// Durable review descriptors are additive private state. They freeze a branch
// comparison without pinning objects or changing canonical session manifests.
type savedRepositoryReview struct {
	Schema     int                   `json:"schema"`
	Slug       string                `json:"slug"`
	Repository string                `json:"repository"`
	Scope      string                `json:"scope"`
	Pair       repository.ReviewPair `json:"pair"`
}

func repositoryIncarnation(summary *session.Summary) string {
	if summary.Backend != nil && summary.Backend.Kind == snajpagentNewBackend {
		return summary.Backend.SessionIncarnation
	}
	return ""
}

func repositoryIncarnationKey(incarnation, key string) string {
	if incarnation == "" {
		return key
	}
	return "snajpagent:" + incarnation + "\x00" + key
}

func repositoryReviewScope(summary *session.Summary, registration session.Repository) (string, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(filepath.Join(summary.Workspace, summary.Root, summary.Slug), &stat); err != nil {
		return "", err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", errors.New("session tracking is not a directory")
	}
	// The tracking directory survives archival by rename. Its ctime changes as
	// artifacts are added, so it is not part of the durable identity. The thread
	// and directory identity reject reuse of a deleted session's slug.
	registration.FinalHeadSHA = ""
	registration.DefaultBranch = ""
	data, err := json.Marshal(struct {
		Device     uint64
		Inode      uint64
		Thread     string
		Repository session.Repository
	}{uint64(stat.Dev), stat.Ino, summary.Codex.ThreadID, registration})
	if err != nil {
		return "", err
	}
	return repository.ReviewID(repositoryIncarnationKey(repositoryIncarnation(summary), string(data))), nil
}

func (s *repositoryReviewService) reviewPath(slug, repo, id string) string {
	return filepath.Join(s.directory, "reviews", repository.ReviewID(slug+"\x00"+repo), id+".json")
}

func (s *repositoryReviewService) saveReview(slug, repo, scope string, pair repository.ReviewPair) (string, error) {
	if !session.ValidSlug(slug) || !reviewToken(repo) || !reviewToken(scope) || !repositoryObjectID(pair.Base) || !repositoryObjectID(pair.Head) {
		return "", errors.New("invalid durable review identity")
	}
	record := savedRepositoryReview{Schema: 1, Slug: slug, Repository: repo, Scope: scope, Pair: pair}
	data, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	if len(data) > 8192 {
		return "", repository.ErrReviewLimit
	}
	id := repository.ReviewID(string(data))
	path := s.reviewPath(slug, repo, id)
	if _, err := os.Stat(path); err == nil {
		_, err = s.loadReview(slug, repo, scope, id)
		return id, err
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".review-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err != nil {
		file.Close()
		return "", err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		return "", err
	}
	if err = file.Close(); err != nil {
		return "", err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return "", err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if err = dir.Sync(); err != nil {
		return "", err
	}
	return id, nil
}

func (s *repositoryReviewService) loadReview(slug, repo, scope, id string) (*savedRepositoryReview, error) {
	unavailable := reviewError(404, "This comparison link is unavailable or belongs to a different session or repository.")
	if !reviewToken(id) {
		return nil, unavailable
	}
	file, err := os.Open(s.reviewPath(slug, repo, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, unavailable
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 8193))
	if err != nil {
		return nil, err
	}
	if len(data) > 8192 {
		return nil, errors.New("durable review descriptor is too large")
	}
	var record savedRepositoryReview
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("durable review descriptor has trailing data")
	}
	canonical, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	if record.Schema != 1 || record.Slug != slug || record.Repository != repo || record.Scope != scope || !repositoryObjectID(record.Pair.Base) || !repositoryObjectID(record.Pair.Head) || repository.ReviewID(string(canonical)) != id {
		return nil, unavailable
	}
	return &record, nil
}

// latestSavedReview locates a durable branch review only when a retained card
// requests history. The directory is per session and repository, while each
// descriptor carries the exact registration scope.
func (s *repositoryReviewService) latestSavedReview(ctx context.Context, slug, repo, scope string) (string, error) {
	unavailable := reviewError(404, "No saved comparison is available for this branch.")
	dir, err := os.Open(filepath.Dir(s.reviewPath(slug, repo, "")))
	if errors.Is(err, os.ErrNotExist) {
		return "", unavailable
	}
	if err != nil {
		return "", err
	}
	defer dir.Close()

	var latest string
	var savedAt time.Time
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		entries, err := dir.ReadDir(64)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || !entry.Type().IsRegular() || !reviewToken(id) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			modified := info.ModTime()
			if latest != "" && (modified.Before(savedAt) || modified.Equal(savedAt) && id <= latest) {
				continue
			}
			if _, err := s.loadReview(slug, repo, scope, id); err == nil {
				latest, savedAt = id, modified
			}
		}
	}
	if latest == "" {
		return "", unavailable
	}
	return latest, nil
}

type comparisonCommand struct {
	summary      *session.Summary
	registration session.Repository
	service      *repositoryReviewService
	repo         repository.ReviewRepository
	scope        string
}

func openComparisonCommand(ctx context.Context, workspace, stateRoot, slug, name string) (*comparisonCommand, error) {
	summary, err := loadRepositoryCommandTracking(ctx, workspace, stateRoot, slug)
	if err != nil {
		return nil, err
	}
	var registration *session.Repository
	for _, item := range summary.Repositories {
		if item.Name == name {
			copy := item
			registration = &copy
			break
		}
	}
	if registration == nil {
		return nil, errors.New("repository is not registered in this session")
	}
	store, err := newLifecycleOperationStore(workspace, stateRoot)
	if err != nil {
		return nil, err
	}
	service := &repositoryReviewService{directory: filepath.Join(store.directory, "repository-comparisons"), reader: repository.ReviewReader{Workspace: workspace}}
	repo, err := service.reader.Resolve(ctx, slug, *registration, summary.Archived)
	if err != nil {
		return nil, err
	}
	scope, err := repositoryReviewScope(summary, *registration)
	if err != nil {
		return nil, err
	}
	return &comparisonCommand{summary: summary, registration: *registration, service: service, repo: repo, scope: scope}, nil
}

type RepositoryComparison struct {
	Repository        string                   `json:"repository"`
	ComparisonVersion string                   `json:"comparisonVersion"`
	Source            string                   `json:"source"`
	Pair              repository.ReviewPair    `json:"pair"`
	History           repository.ReviewHistory `json:"history"`
}

// ShowRepositoryComparison follows a fresh branch card through page zero,
// without creating a review link, snapshot or automatic comparison.
func ShowRepositoryComparison(ctx context.Context, workspace, stateRoot, slug, name string) (RepositoryComparison, error) {
	var result RepositoryComparison
	open := func() (*comparisonCommand, reviewSelection, error) {
		c, err := openComparisonCommand(ctx, workspace, stateRoot, slug, name)
		if err != nil {
			return nil, reviewSelection{}, err
		}
		selection, err := c.service.selection(ctx, slug, c.scope, c.repo, repositoryIncarnation(c.summary))
		return c, selection, err
	}
	c, selection, err := open()
	if err != nil {
		return result, err
	}
	selected, err := c.service.selectedPair(ctx, slug, c.repo, selection)
	if err != nil {
		return result, err
	}
	history, err := c.service.reader.History(ctx, c.repo, selected.ReviewPair, 0)
	if err != nil {
		return result, err
	}
	current, latest, err := open()
	if err != nil {
		return result, err
	}
	if latest.Version != selection.Version || current.repo.Archived != c.repo.Archived {
		return result, errors.New("repository comparison changed during inspection; retry")
	}
	return RepositoryComparison{Repository: c.repo.ID, ComparisonVersion: selection.Version, Source: selected.Source, Pair: selected.ReviewPair, History: history}, nil
}

// CaptureRepositoryComparison is the CLI entry point for the portal-owned store.
// Both CLI captures and browser observations use the same validation and writer.
func CaptureRepositoryComparison(ctx context.Context, workspace, stateRoot, slug, name, base, head string) (repository.ReviewPair, error) {
	c, err := openComparisonCommand(ctx, workspace, stateRoot, slug, name)
	if err != nil {
		return repository.ReviewPair{}, err
	}
	summary, registration, service, repo, scope := c.summary, c.registration, c.service, c.repo, c.scope
	var selection reviewSelection
	if base == "" {
		selection, err = service.selection(ctx, slug, scope, repo, repositoryIncarnation(summary))
		if err != nil {
			return repository.ReviewPair{}, err
		}
	}
	var pair repository.ReviewPair
	if base == "" && selection.Base != "" {
		var selected repository.SelectedPair
		selected, err = service.selectedPair(ctx, slug, repo, selection)
		pair = selected.ReviewPair
	} else {
		pair, err = service.reader.CapturePair(ctx, repo, base, head)
	}
	if err != nil {
		return pair, err
	}
	// Reopen managed tracking under the inherited locks before naming the pair.
	if repositoryIncarnation(summary) != "" {
		if _, err := loadRepositoryCommandTracking(ctx, workspace, stateRoot, slug); err != nil {
			return pair, err
		}
	}
	// Recheck after resolving the pair so a concurrent rebase cannot label another head.
	current, err := service.reader.Resolve(ctx, slug, registration, summary.Archived)
	if err != nil {
		return pair, err
	}
	if current.Head != repo.Head {
		return pair, errors.New("repository head changed during comparison capture; retry")
	}
	if base == "" && selection.Base != "" {
		_, err := service.saveReview(slug, repo.ID, scope, pair)
		return pair, err
	}
	return pair, service.saveComparison(ctx, slug, repositoryIncarnationKey(repositoryIncarnation(summary), repo.ID), pair)
}

func (s *repositoryReviewService) observeComparison(ctx context.Context, slug, scope string, repo repository.ReviewRepository) error {
	selection, err := s.selection(ctx, slug, scope, repo, "")
	if err != nil {
		return err
	}
	// Explicit bases persist independently and need no automatic capture.
	if selection.Base != "" {
		return nil
	}
	selected, err := s.selectedPair(ctx, slug, repo, selection)
	pair := selected.ReviewPair
	if err != nil {
		return err
	}
	if pair.Warning != "" || strings.Contains(pair.BaseLabel, "fallback") || pair.Base == pair.Head {
		return nil
	}
	return s.saveComparison(ctx, slug, repo.ID, pair)
}
