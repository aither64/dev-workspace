package web

import (
	"container/list"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/repository"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

type repositoryReviewSnapshot struct {
	ID, Review, Slug, Scope, CommitSHA string
	Incarnation                        string
	Repo                               repository.ReviewRepository
	Pair                               repository.ReviewPair
	Created                            time.Time
	mu                                 sync.Mutex
	Commits                            map[string]string
	Branch                             bool
	ExplicitBase                       bool
	ComparisonVersion                  string
	LegacyFiles                        bool
	Worktree                           *repository.WorktreeCapture
	Readers                            int
}

func (snapshot *repositoryReviewSnapshot) canSaveAutomaticComparison() bool {
	return snapshot.Branch && !snapshot.ExplicitBase && snapshot.Repo.Worktree != ""
}

type repositoryReviewService struct {
	reader                repository.ReviewReader
	lifetime              context.Context
	directory             string
	mu                    sync.Mutex
	snapshots             map[string]*repositoryReviewSnapshot
	worktreeBytes         int64
	reservedWorktreeBytes int64
	requests              chan struct{}
	cacheMu               sync.Mutex
	cache                 map[string]*list.Element
	cacheLRU              *list.List
	cacheBytes            int
	calls                 map[string]*reviewCacheCall
	discoveryMu           sync.Mutex
	discovery             map[string][]session.Repository
	discoveryErr          error
	discoveryAt           time.Time
	discoveryWait         chan struct{}
}

func (s *Server) reviews() *repositoryReviewService {
	s.reviewOnce.Do(func() {
		service := &repositoryReviewService{lifetime: s.operationContext, reader: repository.ReviewReader{Workspace: s.config.Workspace, Jobs: make(chan struct{}, 4)}, directory: filepath.Join(s.operationStore.directory, "repository-comparisons"), snapshots: make(map[string]*repositoryReviewSnapshot), requests: make(chan struct{}, 4)}
		service.initializeCache()
		s.reviewService = service
	})
	return s.reviewService
}
func (s *repositoryReviewService) put(snapshot *repositoryReviewSnapshot) (*repositoryReviewSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.snapshots {
		if existing.Worktree == nil && existing.Review == snapshot.Review && existing.Scope == snapshot.Scope && existing.CommitSHA == snapshot.CommitSHA && existing.LegacyFiles == snapshot.LegacyFiles && existing.ComparisonVersion == snapshot.ComparisonVersion {
			existing.Created = time.Now()
			return existing, nil
		}
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	snapshot.ID = hex.EncodeToString(token[:])
	snapshot.Created = time.Now()
	snapshot.Commits = make(map[string]string)
	if len(s.snapshots) >= 32 {
		var oldest *repositoryReviewSnapshot
		for _, item := range s.snapshots {
			if item.Readers == 0 && (oldest == nil || item.Created.Before(oldest.Created)) {
				oldest = item
			}
		}
		if oldest == nil {
			return nil, repository.ErrReviewLimit
		}
		delete(s.snapshots, oldest.ID)
		if oldest.Worktree != nil {
			s.worktreeBytes -= oldest.Worktree.RawBytes
		}
	}
	s.snapshots[snapshot.ID] = snapshot
	return snapshot, nil
}
func (s *repositoryReviewService) get(id, slug, repo, scope string) *repositoryReviewSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := s.snapshots[id]
	if snapshot == nil || snapshot.Slug != slug || snapshot.Repo.ID != repo || snapshot.Scope != scope {
		return nil
	}
	snapshot.Created = time.Now()
	return snapshot
}
func reviewToken(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func (s *Server) reviewRegistration(ctx context.Context, summary *session.Summary, id string) (session.Repository, bool) {
	if !reviewToken(id) {
		return session.Repository{}, false
	}
	// Explicit registrations do not depend on unrelated repositories. Resolve
	// verifies their canonical identity when opening or refreshing a new view.
	for _, item := range summary.Repositories {
		if repository.ReviewID(item.Name) == id {
			return item, true
		}
	}
	if summary.Archived {
		return session.Repository{}, false
	}
	service := s.reviews()
	service.discoveryMu.Lock()
	cached := !service.discoveryAt.IsZero() && time.Since(service.discoveryAt) < 5*time.Second
	service.discoveryMu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		discovered, err := s.discoverRepositories(ctx, attempt > 0)
		if err != nil {
			return session.Repository{}, false
		}
		merged, err := session.MergeActiveRepositories(summary.Repositories, discovered[summary.Slug])
		if err != nil {
			return session.Repository{}, false
		}
		for _, item := range merged {
			if repository.ReviewID(item.Name) == id {
				// A cached discovery entry is not authorization for a removed or retargeted
				// worktree. Check only this worktree, preserving discovered-only visibility.
				if _, err := service.reader.Resolve(ctx, summary.Slug, item, false); err != nil {
					return session.Repository{}, false
				}
				return item, true
			}
		}
		if !cached {
			break
		}
	}
	return session.Repository{}, false
}

type reviewAPIError struct {
	status  int
	message string
}

func (e *reviewAPIError) Error() string { return e.message }
func reviewError(status int, message string) error {
	return &reviewAPIError{status: status, message: message}
}
func reviewErrorMessage(err error) (int, string) {
	var api *reviewAPIError
	if errors.As(err, &api) {
		return api.status, api.message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "Repository reading timed out. Refresh to try again."
	}
	if errors.Is(err, context.Canceled) {
		return http.StatusRequestTimeout, "The repository request was cancelled. Refresh to try again."
	}
	if errors.Is(err, repository.ErrReviewBaseMissing) {
		return http.StatusUnprocessableEntity, "No comparison base is recorded. Select a verified base with dev-session worktree review-base."
	}
	if errors.Is(err, repository.ErrReviewBaseUnavailable) {
		return http.StatusUnprocessableEntity, "The review base commit is unavailable locally. Restore it or select an available base."
	}
	if errors.Is(err, repository.ErrReviewBaseAncestry) {
		return http.StatusConflict, "The review base is no longer an ancestor of this branch. Check the base after the rebase."
	}
	if errors.Is(err, repository.ErrReviewLimit) {
		return http.StatusUnprocessableEntity, "This comparison exceeds the review limit. Review a smaller commit locally."
	}
	return http.StatusUnprocessableEntity, "This comparison is unavailable. Check that its repository and Git objects are still present locally."
}
func (s *Server) writeReviewError(w http.ResponseWriter, summary *session.Summary, err error) {
	status, message := reviewErrorMessage(err)
	s.config.Logger.Printf("repository review %s: %v", summary.Slug, err)
	payload := map[string]string{"error": message}
	if errors.Is(err, repository.ErrReviewLimit) {
		payload["code"] = "review_limit"
	}
	s.writeJSON(w, status, payload)
}

type reviewHistoryResponse struct {
	Repository        string                   `json:"repository,omitempty"`
	ComparisonVersion string                   `json:"comparisonVersion,omitempty"`
	Origin            *repository.Origin       `json:"origin,omitempty"`
	Review            string                   `json:"review"`
	Snapshot          string                   `json:"snapshot"`
	Pair              repository.ReviewPair    `json:"pair"`
	History           repository.ReviewHistory `json:"history"`
	Summary           *reviewHistorySummary    `json:"summary,omitempty"`
	SummaryError      string                   `json:"summaryError,omitempty"`
	SummaryDeferred   bool                     `json:"summaryDeferred,omitempty"`
}
type reviewFileCounts struct {
	ID        string `json:"id"`
	Additions *int64 `json:"additions"`
	Deletions *int64 `json:"deletions"`
}
type reviewCountsResponse struct {
	Files []reviewFileCounts     `json:"files"`
	Stats repository.ReviewStats `json:"stats"`
}

type reviewHistorySummary struct {
	CommitCount int64                  `json:"commitCount"`
	Stats       repository.ReviewStats `json:"stats"`
}
type reviewPreview struct {
	File    string                   `json:"file"`
	Content repository.ReviewContent `json:"content"`
}
type reviewComparisonResponse struct {
	Origin               *repository.Origin             `json:"origin,omitempty"`
	Review               string                         `json:"review"`
	Snapshot             string                         `json:"snapshot"`
	Kind                 string                         `json:"kind,omitempty"`
	CapturedAt           *time.Time                     `json:"capturedAt,omitempty"`
	Ephemeral            bool                           `json:"ephemeral,omitempty"`
	SourceHead           string                         `json:"sourceHead,omitempty"`
	UnverifiedSubmodules []repository.WorktreeSubmodule `json:"unverifiedSubmodules,omitempty"`
	HistoryHead          string                         `json:"historyHead"`
	Pair                 repository.ReviewPair          `json:"pair"`
	Name                 string                         `json:"name"`
	Commit               *repository.ReviewCommit       `json:"commit"`
	Stats                repository.ReviewStats         `json:"stats"`
	Files                []repository.ReviewFile        `json:"files"`
	Preview              *reviewPreview                 `json:"preview"`
	PreviewError         string                         `json:"previewError,omitempty"`
	RenameNotice         string                         `json:"renameNotice,omitempty"`
}

func (s *Server) repositoryReviewAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary, parts []string) bool {
	if len(parts) != 2 {
		return false
	}
	operation := parts[1]
	switch operation {
	case "repository-history", "repository-histories", "repository-summary", "repository-counts", "repository-comparison", "repository-file", "repository-files", "repository-state", "repository-states":
	default:
		return false
	}
	allow := "GET"
	if operation == "repository-comparison" {
		allow = "GET, POST"
	}
	if r.Method != http.MethodGet && !(operation == "repository-comparison" && r.Method == http.MethodPost) {
		w.Header().Set("Allow", allow)
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Unsupported review request method"})
		return true
	}
	// A GET without a durable review ID was not a comparison operation before
	// durable links; retain its old method response for existing clients.
	if operation == "repository-comparison" && r.Method == http.MethodGet && r.URL.Query().Get("review") == "" && r.URL.Query().Get("snapshot") == "" {
		w.Header().Set("Allow", "POST")
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "A comparison link requires a review ID."})
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	select {
	case s.reviews().requests <- struct{}{}:
		defer func() { <-s.reviews().requests }()
	case <-ctx.Done():
		s.writeReviewError(w, summary, ctx.Err())
		return true
	}
	if operation == "repository-histories" || operation == "repository-states" {
		s.repositoryReviewBatch(w, r.WithContext(ctx), summary, operation)
		return true
	}
	repoID := r.URL.Query().Get("repository")
	registration, ok := s.reviewRegistration(ctx, summary, repoID)
	if !ok {
		s.writeReviewError(w, summary, reviewError(404, "Repository is not registered in this session"))
		return true
	}
	scope, err := repositoryReviewScope(summary, registration)
	if err != nil {
		s.writeReviewError(w, summary, err)
		return true
	}
	service := s.reviews()
	if operation == "repository-state" {
		repo, err := service.reader.Resolve(ctx, summary.Slug, registration, summary.Archived)
		if err != nil {
			s.writeReviewError(w, summary, err)
		} else {
			s.writeJSON(w, 200, service.state(ctx, summary.Slug, scope, repo, repositoryIncarnation(summary)))
		}
		return true
	}
	if operation == "repository-history" {
		page := 0
		if raw := r.URL.Query().Get("page"); raw != "" {
			parsed, e := strconv.Atoi(raw)
			if e != nil || parsed < 0 || parsed > 2000 {
				s.writeReviewError(w, summary, reviewError(400, "Invalid history page"))
				return true
			}
			page = parsed
		}
		payload, err := s.reviewHistory(ctx, summary, registration, scope, r.URL.Query().Get("snapshot"), page, r.URL.Query().Get("saved") == "1")
		if err != nil {
			s.writeReviewError(w, summary, err)
		} else {
			s.writeJSON(w, 200, payload)
		}
		return true
	}
	lookup := func(id string) *repositoryReviewSnapshot {
		return service.getForSession(id, summary, repoID, scope)
	}
	snapshot := lookup(r.URL.Query().Get("snapshot"))
	if operation == "repository-counts" {
		if snapshot == nil || snapshot.Worktree != nil {
			s.writeReviewError(w, summary, reviewError(409, "This review expired. Reopen its comparison link."))
			return true
		}
		files, err := service.countedComparisonFiles(ctx, snapshot)
		if err != nil {
			s.writeReviewError(w, summary, err)
		} else {
			result := make([]reviewFileCounts, 0, len(files))
			for _, file := range files {
				result = append(result, reviewFileCounts{ID: file.ID, Additions: file.Additions, Deletions: file.Deletions})
			}
			s.writeJSON(w, 200, reviewCountsResponse{Files: result, Stats: repository.FileStats(files)})
		}
		return true
	}
	if operation == "repository-summary" {
		if snapshot == nil || snapshot.Worktree != nil {
			s.writeReviewError(w, summary, reviewError(409, "This review expired. Refresh the repository history."))
			return true
		}
		payload, err := service.reviewSummary(ctx, snapshot)
		if err != nil {
			s.writeReviewError(w, summary, err)
		} else {
			s.writeJSON(w, 200, payload)
		}
		return true
	}
	if operation == "repository-file" || operation == "repository-files" {
		if snapshot == nil {
			s.writeReviewError(w, summary, reviewError(409, "This review expired. Reopen its comparison link."))
			return true
		}
		if snapshot.Worktree != nil {
			if err := s.authorizeWorktreeSnapshot(ctx, summary, registration, snapshot); err != nil {
				s.writeReviewError(w, summary, err)
				return true
			}
			if !service.leaseWorktree(snapshot) {
				s.writeReviewError(w, summary, expiredWorktreeReview())
				return true
			}
			defer service.releaseWorktree(snapshot)
		}
		if operation == "repository-files" {
			s.repositoryFilesBatch(w, r.WithContext(ctx), summary, snapshot)
			return true
		}
		content, err := service.fileContent(ctx, snapshot, r.URL.Query().Get("file"))
		if err != nil {
			s.writeReviewError(w, summary, err)
		} else {
			s.writeJSON(w, 200, content)
		}
		return true
	}
	var commitSHA, fileID string
	if r.Method == http.MethodPost {
		var body struct {
			Snapshot string          `json:"snapshot"`
			Commit   string          `json:"commit,omitempty"`
			File     string          `json:"file,omitempty"`
			Kind     json.RawMessage `json:"kind,omitempty"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			s.writeReviewError(w, summary, reviewError(400, "Invalid comparison request"))
			return true
		}
		if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			s.writeReviewError(w, summary, reviewError(400, "Invalid comparison request"))
			return true
		}
		if len(body.Kind) > 0 {
			var kind string
			if json.Unmarshal(body.Kind, &kind) != nil || kind != "staged" && kind != "unstaged" || body.Snapshot != "" || body.Commit != "" || body.File != "" {
				s.writeReviewError(w, summary, reviewError(400, "Invalid worktree comparison request"))
				return true
			}
			snapshot, err = s.captureWorktreeReview(ctx, summary, registration, scope, kind)
			if err != nil {
				s.writeReviewError(w, summary, err)
				return true
			}
			defer service.releaseWorktree(snapshot)
			payload, err := s.reviewComparison(ctx, summary, registration, snapshot, "", "")
			if err != nil {
				s.writeReviewError(w, summary, err)
			} else {
				s.writeJSON(w, 200, payload)
			}
			return true
		}
		snapshot = lookup(body.Snapshot)
		if snapshot == nil {
			s.writeReviewError(w, summary, reviewError(409, "This review expired. Reload the repository history to open it again."))
			return true
		}
		if snapshot.Worktree != nil {
			s.writeReviewError(w, summary, reviewError(400, "Use the snapshot URL to reopen working changes"))
			return true
		}
		if body.Commit != "" {
			snapshot.mu.Lock()
			commitSHA = snapshot.Commits[body.Commit]
			snapshot.mu.Unlock()
			if commitSHA == "" {
				s.writeReviewError(w, summary, reviewError(400, "Commit was not listed in this review"))
				return true
			}
		} else {
			commitSHA = snapshot.CommitSHA
		}
		fileID = body.File
	} else if token := r.URL.Query().Get("snapshot"); token != "" {
		if r.URL.Query().Get("review") != "" || r.URL.Query().Get("commit") != "" {
			s.writeReviewError(w, summary, reviewError(400, "Invalid worktree comparison link"))
			return true
		}
		snapshot = lookup(token)
		if snapshot == nil || snapshot.Worktree == nil {
			s.writeReviewError(w, summary, expiredWorktreeReview())
			return true
		}
		if err := s.authorizeWorktreeSnapshot(ctx, summary, registration, snapshot); err != nil {
			s.writeReviewError(w, summary, err)
			return true
		}
		if !service.leaseWorktree(snapshot) {
			s.writeReviewError(w, summary, expiredWorktreeReview())
			return true
		}
		defer service.releaseWorktree(snapshot)
		fileID = r.URL.Query().Get("file")
	} else {
		snapshot, err = s.restoreReview(ctx, summary, registration, scope, r.URL.Query().Get("review"))
		if err != nil {
			s.writeReviewError(w, summary, err)
			return true
		}
		commitSHA = r.URL.Query().Get("commit")
		fileID = r.URL.Query().Get("file")
	}
	payload, err := s.reviewComparison(ctx, summary, registration, snapshot, commitSHA, fileID)
	if err != nil {
		s.writeReviewError(w, summary, err)
	} else {
		s.writeJSON(w, 200, payload)
	}
	return true
}

func (service *repositoryReviewService) getForSession(id string, summary *session.Summary, repo, scope string) *repositoryReviewSnapshot {
	snapshot := service.get(id, summary.Slug, repo, scope)
	if snapshot != nil && summary.Archived && repositoryIncarnation(summary) != "" &&
		(snapshot.Repo.Worktree != "" || snapshot.Worktree != nil) {
		return nil
	}
	return snapshot
}

func (s *Server) reviewHistory(ctx context.Context, summary *session.Summary, registration session.Repository, scope, snapshotID string, page int, savedOnly bool) (reviewHistoryResponse, error) {
	service := s.reviews()
	repoID := repository.ReviewID(registration.Name)
	snapshot := service.getForSession(snapshotID, summary, repoID, scope)
	if snapshot != nil && snapshot.Worktree != nil {
		return reviewHistoryResponse{}, expiredWorktreeReview()
	}
	if savedOnly && snapshot != nil && snapshot.Repo.Worktree != "" {
		return reviewHistoryResponse{}, reviewError(409, "Reload the saved comparison before reading more history.")
	}
	if savedOnly && snapshot == nil && snapshotID == "" {
		id, err := service.latestSavedReview(ctx, summary.Slug, repoID, scope)
		if err != nil {
			return reviewHistoryResponse{}, err
		}
		snapshot, err = s.restoreReview(ctx, summary, registration, scope, id)
		if err != nil {
			return reviewHistoryResponse{}, err
		}
	}
	if snapshot == nil {
		if snapshotID != "" {
			return reviewHistoryResponse{}, reviewError(409, "This review expired. Reload the repository history to open it again.")
		}
		repo, err := service.reader.Resolve(ctx, summary.Slug, registration, summary.Archived)
		if err != nil {
			return reviewHistoryResponse{}, err
		}
		selection, err := service.selection(ctx, summary.Slug, scope, repo, repositoryIncarnation(summary))
		if err != nil {
			return reviewHistoryResponse{}, err
		}
		selected, err := service.selectedPair(ctx, summary.Slug, repo, selection)
		if err != nil {
			return reviewHistoryResponse{}, err
		}
		pair := selected.ReviewPair
		review, err := service.saveReview(summary.Slug, repoID, scope, pair)
		if err != nil {
			return reviewHistoryResponse{}, err
		}
		snapshot, err = service.put(&repositoryReviewSnapshot{Review: review, Slug: summary.Slug, Incarnation: repositoryIncarnation(summary), Scope: scope, Repo: repo, Pair: pair, Branch: true, ExplicitBase: selection.Base != "", ComparisonVersion: selection.Version})
		if err != nil {
			return reviewHistoryResponse{}, err
		}
	}
	history, err := cachedReview(ctx, service, repositoryIncarnationKey(snapshot.Incarnation, fmt.Sprintf("history\x00%s\x00%s\x00%s\x00%s\x00%d", snapshot.Repo.Directory, snapshot.Repo.GitHub, snapshot.Pair.Base, snapshot.Pair.Head, page)), func(ctx context.Context) (repository.ReviewHistory, error) {
		return service.reader.History(ctx, snapshot.Repo, snapshot.Pair, page)
	})
	if err != nil {
		return reviewHistoryResponse{}, err
	}
	if !savedOnly && snapshot.canSaveAutomaticComparison() {
		if err := service.saveComparison(ctx, summary.Slug, repositoryIncarnationKey(snapshot.Incarnation, repoID), snapshot.Pair); err != nil {
			s.config.Logger.Printf("save comparison for %s/%s: %v", summary.Slug, repoID, err)
		}
	}
	snapshot.mu.Lock()
	if len(snapshot.Commits)+len(history.Commits) > 2000 {
		clear(snapshot.Commits)
	}
	for _, commit := range history.Commits {
		snapshot.Commits[commit.ID] = commit.SHA
	}
	snapshot.mu.Unlock()
	return reviewHistoryResponse{ComparisonVersion: snapshot.ComparisonVersion, Review: snapshot.Review, Snapshot: snapshot.ID, Pair: snapshot.Pair, History: history, Origin: snapshot.Repo.Origin, SummaryDeferred: true}, nil
}

func (service *repositoryReviewService) reviewSummary(ctx context.Context, snapshot *repositoryReviewSnapshot) (reviewHistorySummary, error) {
	return cachedReview(ctx, service, repositoryIncarnationKey(snapshot.Incarnation, fmt.Sprintf("summary:%t\x00", snapshot.LegacyFiles)+snapshot.Repo.Directory+"\x00"+snapshot.Pair.Base+"\x00"+snapshot.Pair.Head), func(ctx context.Context) (reviewHistorySummary, error) {
		// Enforce the file limit before walking a potentially years-long commit range.
		files, err := service.countedComparisonFiles(ctx, snapshot)
		if err != nil {
			return reviewHistorySummary{}, err
		}
		count, err := service.reader.CommitCount(ctx, snapshot.Repo, snapshot.Pair)
		if err != nil {
			return reviewHistorySummary{}, err
		}
		return reviewHistorySummary{CommitCount: count, Stats: repository.FileStats(files)}, nil
	})
}

func (s *Server) restoreReview(ctx context.Context, summary *session.Summary, registration session.Repository, scope, id string) (*repositoryReviewSnapshot, error) {
	service := s.reviews()
	saved, err := service.loadReview(summary.Slug, repository.ReviewID(registration.Name), scope, id)
	if err != nil {
		return nil, err
	}
	// Verify saved objects even if a matching memory cache survives a local prune.
	repo, err := service.reader.Restore(ctx, summary.Slug, registration, saved.Pair)
	if err != nil {
		return nil, err
	}
	return service.put(&repositoryReviewSnapshot{Review: id, Slug: summary.Slug, Incarnation: repositoryIncarnation(summary), Scope: scope, Repo: repo, Pair: saved.Pair, Branch: true})
}

func (service *repositoryReviewService) comparisonFiles(ctx context.Context, snapshot *repositoryReviewSnapshot) ([]repository.ReviewFile, error) {
	if snapshot.Worktree != nil {
		return snapshot.Worktree.Files, nil
	}
	return cachedReview(ctx, service, repositoryIncarnationKey(snapshot.Incarnation, fmt.Sprintf("files:%t\x00", snapshot.LegacyFiles)+snapshot.Repo.Directory+"\x00"+snapshot.Pair.Base+"\x00"+snapshot.Pair.Head), func(ctx context.Context) ([]repository.ReviewFile, error) {
		if snapshot.LegacyFiles {
			return service.reader.LegacyFiles(ctx, snapshot.Repo, snapshot.Pair)
		}
		return service.reader.Files(ctx, snapshot.Repo, snapshot.Pair)
	})
}
func (service *repositoryReviewService) countedComparisonFiles(ctx context.Context, snapshot *repositoryReviewSnapshot) ([]repository.ReviewFile, error) {
	return cachedReview(ctx, service, repositoryIncarnationKey(snapshot.Incarnation, fmt.Sprintf("counts:%t\x00", snapshot.LegacyFiles)+snapshot.Repo.Directory+"\x00"+snapshot.Pair.Base+"\x00"+snapshot.Pair.Head), func(ctx context.Context) ([]repository.ReviewFile, error) {
		files, err := service.comparisonFiles(ctx, snapshot)
		if err != nil {
			return nil, err
		}
		return service.reader.CountFiles(ctx, snapshot.Repo, snapshot.Pair, files, snapshot.LegacyFiles)
	})
}

func (service *repositoryReviewService) fileContent(ctx context.Context, snapshot *repositoryReviewSnapshot, id string) (repository.ReviewContent, error) {
	if snapshot.Worktree != nil {
		content, ok := snapshot.Worktree.Contents[id]
		if !ok {
			return repository.ReviewContent{}, reviewError(404, "File is not part of this comparison")
		}
		return content, nil
	}
	files, err := service.comparisonFiles(ctx, snapshot)
	if err != nil {
		return repository.ReviewContent{}, err
	}
	for _, file := range files {
		if file.ID == id {
			key := "content\x00" + snapshot.Repo.Directory + "\x00" + snapshot.Pair.Base + "\x00" + snapshot.Pair.Head + "\x00" + file.ID + "\x00" + file.OldObject + "\x00" + file.NewObject + "\x00" + file.OldMode + "\x00" + file.NewMode
			return cachedReview(ctx, service, repositoryIncarnationKey(snapshot.Incarnation, key), func(ctx context.Context) (repository.ReviewContent, error) {
				return service.reader.Content(ctx, snapshot.Repo, file)
			})
		}
	}
	return repository.ReviewContent{}, reviewError(404, "File is not part of this comparison")
}

func comparisonResponseFiles(files []repository.ReviewFile) []repository.ReviewFile {
	if files == nil {
		return []repository.ReviewFile{}
	}
	return files
}

func (s *Server) reviewComparison(ctx context.Context, summary *session.Summary, registration session.Repository, snapshot *repositoryReviewSnapshot, commitSHA, fileID string) (reviewComparisonResponse, error) {
	service := s.reviews()
	if snapshot.Worktree != nil {
		capture := snapshot.Worktree
		response := reviewComparisonResponse{Snapshot: snapshot.ID, Kind: capture.Kind, CapturedAt: &capture.CapturedAt, Ephemeral: true,
			SourceHead: capture.SourceHead, Name: registration.Name, Pair: snapshot.Pair, Files: comparisonResponseFiles(capture.Files),
			Stats: repository.FileStats(capture.Files), Origin: snapshot.Repo.Origin, UnverifiedSubmodules: capture.UnverifiedSubmodules}
		if fileID == "" && len(capture.Files) > 0 && !capture.Files[0].LargeDiff() {
			fileID = capture.Files[0].ID
		}
		if fileID != "" {
			content, err := service.fileContent(ctx, snapshot, fileID)
			if err != nil {
				return response, err
			}
			response.Preview = &reviewPreview{File: fileID, Content: content}
		}
		return response, nil
	}
	historyHead := snapshot.Pair.Head
	var commit *repository.ReviewCommit
	if commitSHA != "" {
		if !repositoryObjectID(commitSHA) {
			return reviewComparisonResponse{}, reviewError(400, "Invalid comparison commit")
		}
		// Membership is against the durable branch pair, never a moving branch ref.
		saved, err := service.loadReview(summary.Slug, snapshot.Repo.ID, snapshot.Scope, snapshot.Review)
		if err != nil {
			return reviewComparisonResponse{}, err
		}
		historyHead = saved.Pair.Head
		item, err := cachedReview(ctx, service, repositoryIncarnationKey(snapshot.Incarnation, "commit\x00"+snapshot.Repo.Directory+"\x00"+snapshot.Repo.GitHub+"\x00"+saved.Pair.Base+"\x00"+saved.Pair.Head+"\x00"+commitSHA), func(ctx context.Context) (repository.ReviewCommit, error) {
			return service.reader.ComparisonCommit(ctx, snapshot.Repo, saved.Pair, commitSHA)
		})
		if err != nil {
			return reviewComparisonResponse{}, err
		}
		commit = &item
		pair, err := service.reader.CommitPair(ctx, snapshot.Repo, item)
		if err != nil {
			return reviewComparisonResponse{}, err
		}
		snapshot, err = service.put(&repositoryReviewSnapshot{Review: snapshot.Review, Slug: summary.Slug, Incarnation: repositoryIncarnation(summary), Scope: snapshot.Scope, Repo: snapshot.Repo, Pair: pair, CommitSHA: item.SHA})
		if err != nil {
			return reviewComparisonResponse{}, err
		}
	}
	if fileID != "" && !reviewToken(fileID) {
		return reviewComparisonResponse{}, reviewError(400, "Invalid comparison file")
	}
	files, err := service.comparisonFiles(ctx, snapshot)
	// An edited rename occupies two metadata records but one legacy record.
	// A saved link may still fit the legacy limit when the normal view does not.
	if err != nil && !(errors.Is(err, repository.ErrReviewLimit) && fileID != "" && !snapshot.LegacyFiles) {
		return reviewComparisonResponse{}, err
	}
	if fileID != "" {
		contains := func(files []repository.ReviewFile) bool {
			for _, file := range files {
				if file.ID == fileID {
					return true
				}
			}
			return false
		}
		if !contains(files) && !snapshot.LegacyFiles {
			legacy := &repositoryReviewSnapshot{
				Review: snapshot.Review, Slug: snapshot.Slug, Incarnation: snapshot.Incarnation, Scope: snapshot.Scope,
				Repo: snapshot.Repo, Pair: snapshot.Pair, CommitSHA: snapshot.CommitSHA, Branch: snapshot.Branch,
				ExplicitBase: snapshot.ExplicitBase, ComparisonVersion: snapshot.ComparisonVersion, LegacyFiles: true,
			}
			files, err = service.comparisonFiles(ctx, legacy)
			if err != nil {
				return reviewComparisonResponse{}, err
			}
			if !contains(files) {
				return reviewComparisonResponse{}, reviewError(404, "File is not part of this comparison")
			}
			snapshot, err = service.put(legacy)
			if err != nil {
				return reviewComparisonResponse{}, err
			}
		} else if !contains(files) {
			return reviewComparisonResponse{}, reviewError(404, "File is not part of this comparison")
		}
	}

	if snapshot.canSaveAutomaticComparison() {
		if err := service.saveComparison(ctx, summary.Slug, repositoryIncarnationKey(snapshot.Incarnation, snapshot.Repo.ID), snapshot.Pair); err != nil {
			s.config.Logger.Printf("save comparison for %s/%s: %v", summary.Slug, snapshot.Repo.ID, err)
		}
	}
	response := reviewComparisonResponse{Review: snapshot.Review, Snapshot: snapshot.ID, HistoryHead: historyHead, Pair: snapshot.Pair, Name: registration.Name, Commit: commit, Stats: repository.FileStats(files), Files: comparisonResponseFiles(files), Origin: snapshot.Repo.Origin}
	if fileID != "" {
		content, err := service.fileContent(ctx, snapshot, fileID)
		if err != nil {
			_, response.PreviewError = reviewErrorMessage(err)
		} else {
			response.Preview = &reviewPreview{File: fileID, Content: content}
		}
	}
	if !snapshot.LegacyFiles {
		var added, deleted bool
		for _, file := range files {
			added = added || file.Status == "A"
			deleted = deleted || file.Status == "D"
		}
		if added && deleted {
			response.RenameNotice = "Renames are matched by identical content. Files moved and edited appear as separate additions and deletions."
		}
	}

	return response, nil
}
