package web

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/repository"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

const repositoryDiscoveryTTL = 5 * time.Second
const repositoryReviewCacheBytes = 64 * 1024 * 1024

type reviewCacheEntry struct {
	key   string
	value any
	bytes int
}

type reviewCacheCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	value   any
	err     error
}

// cachedReview stores immutable values only. Callers must not modify returned
// slices or pointers. The conservative charge includes serialized payloads plus
// room for Go object overhead; discarded temporary JSON is not retained.
func cachedReview[T any](ctx context.Context, service *repositoryReviewService, key string, read func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	service.cacheMu.Lock()
	if entry := service.cache[key]; entry != nil {
		service.cacheLRU.MoveToFront(entry)
		value := entry.Value.(reviewCacheEntry).value.(T)
		service.cacheMu.Unlock()
		return value, nil
	}
	call := service.calls[key]
	if call == nil {
		workCtx, cancel := context.WithTimeout(service.lifetime, 15*time.Second)
		call = &reviewCacheCall{done: make(chan struct{}), cancel: cancel}
		service.calls[key] = call
		go func() {
			value, err := read(workCtx)
			encoded, marshalErr := json.Marshal(value)
			charge := len(key) + len(encoded)*2 + 512
			service.cacheMu.Lock()
			call.value, call.err = value, err
			if err == nil && marshalErr == nil && workCtx.Err() == nil && charge <= repositoryReviewCacheBytes {
				for service.cacheBytes+charge > repositoryReviewCacheBytes && service.cacheLRU.Len() > 0 {
					oldest := service.cacheLRU.Back()
					entry := oldest.Value.(reviewCacheEntry)
					delete(service.cache, entry.key)
					service.cacheBytes -= entry.bytes
					service.cacheLRU.Remove(oldest)
				}
				service.cache[key] = service.cacheLRU.PushFront(reviewCacheEntry{key: key, value: value, bytes: charge})
				service.cacheBytes += charge
			}
			if service.calls[key] == call {
				delete(service.calls, key)
			}
			close(call.done)
			service.cacheMu.Unlock()
			cancel()
		}()
	}
	call.waiters++
	service.cacheMu.Unlock()
	defer func() {
		service.cacheMu.Lock()
		call.waiters--
		if call.waiters == 0 {
			call.cancel()
			if service.calls[key] == call {
				delete(service.calls, key)
			}
		}
		service.cacheMu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-call.done:
		if call.err != nil {
			return zero, call.err
		}
		return call.value.(T), nil
	}
}

func (s *Server) discoverRepositories(ctx context.Context, force bool) (map[string][]session.Repository, error) {
	service := s.reviews()
	for {
		service.discoveryMu.Lock()
		if !force && !service.discoveryAt.IsZero() && time.Since(service.discoveryAt) < repositoryDiscoveryTTL {
			value, err := service.discovery, service.discoveryErr
			service.discoveryMu.Unlock()
			return value, err
		}
		if wait := service.discoveryWait; wait != nil {
			service.discoveryMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-wait:
			}
			force = false
			continue
		}
		wait := make(chan struct{})
		service.discoveryWait = wait
		service.discoveryMu.Unlock()
		value, err := session.DiscoverActiveRepositoriesWithLimitContext(ctx, s.config.Workspace, service.reader.Jobs)
		service.discoveryMu.Lock()
		if ctx.Err() == nil {
			service.discovery, service.discoveryErr, service.discoveryAt = value, err, time.Now()
		}
		service.discoveryWait = nil
		close(wait)
		service.discoveryMu.Unlock()
		return value, err
	}
}

func (s *Server) activeRepositories(ctx context.Context, summary *session.Summary) ([]session.Repository, error) {
	discovered, err := s.discoverRepositories(ctx, false)
	result, mergeErr := session.MergeActiveRepositories(summary.Repositories, discovered[summary.Slug])
	return result, errors.Join(err, mergeErr)
}

type checkoutPresence uint8

const (
	checkoutPresent checkoutPresence = iota + 1
	checkoutAbsent
)

type repositoryPanelCard struct {
	repository.Status
	Archived, CheckoutAbsent bool
}

type repositoryPanelSection struct {
	Key                   string
	Title                 string
	CountKnown, Collapsed bool
	Cards                 []repositoryPanelCard
}

// Checkout placement describes the panel only. A present directory does not
// establish that its attached branch matches the registration.
func (s *Server) loadRepositoryCheckoutPresence(data *pageData) {
	if data.Session.Archived || len(data.Repositories) == 0 {
		return
	}
	data.repositoryCheckoutPresence = make(map[string]checkoutPresence, len(data.Repositories))
	entries, err := repositoryCheckoutEntries(s.config.Workspace, data.Session.Slug)
	if err != nil {
		s.config.Logger.Printf("read checkout presence for %s: %v", data.Session.Slug, err)
		return
	}
	service := s.reviews()
	service.discoveryMu.Lock()
	discovered := service.discovery[data.Session.Slug]
	fresh := time.Since(service.discoveryAt) < repositoryDiscoveryTTL
	discoveryKnown := fresh && service.discoveryErr == nil
	service.discoveryMu.Unlock()
	if !fresh {
		discovered = nil
	}
	for _, row := range discovered {
		if entries[row.Name] {
			data.repositoryCheckoutPresence[row.Name] = checkoutPresent
		}
	}
	for _, row := range data.Repositories {
		if _, exists := entries[row.Name]; !exists {
			data.repositoryCheckoutPresence[row.Name] = checkoutAbsent
		}
	}
	data.repositoryCheckoutCountKnown = discoveryKnown
}

// One directory read distinguishes a missing path from an existing path the
// Git discovery did not verify, including detached and foreign checkouts.
func repositoryCheckoutEntries(workspace, slug string) (map[string]bool, error) {
	if !session.ValidSlug(slug) {
		return nil, errors.New("invalid session slug")
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	directory := filepath.Join("worktrees", slug)
	for _, path := range []string{"worktrees", directory} {
		info, err := root.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errors.New("checkout inventory path is not a real directory")
		}
	}
	entries, err := fs.ReadDir(root.FS(), directory)
	if err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(entries))
	for _, entry := range entries {
		present[entry.Name()] = entry.IsDir()
	}
	return present, nil
}

func (data pageData) RepositorySections() []repositoryPanelSection {
	local := repositoryPanelSection{Key: "local", Title: "Local checkouts", CountKnown: data.repositoryCheckoutCountKnown}
	retained := repositoryPanelSection{Key: "retained", Title: "Branches without a local checkout", CountKnown: true, Collapsed: true}
	unverified := repositoryPanelSection{Key: "unverified", Title: "Checkout status unverified"}
	for _, status := range data.Repositories {
		card := repositoryPanelCard{Status: status, Archived: data.Session.Archived}
		switch data.repositoryCheckoutPresence[status.Name] {
		case checkoutPresent:
			local.Cards = append(local.Cards, card)
		case checkoutAbsent:
			card.CheckoutAbsent = true
			card.LocalHeadSHA = ""
			card.PushStatus = repository.PushStatusUnknown
			retained.Cards = append(retained.Cards, card)
		default:
			unverified.Cards = append(unverified.Cards, card)
		}
	}
	if data.Session.Archived || data.repositoryCheckoutPresence == nil {
		return []repositoryPanelSection{{Cards: unverified.Cards}}
	}
	if len(unverified.Cards) != 0 {
		local.CountKnown = false
	}
	sections := []repositoryPanelSection{local}
	if len(unverified.Cards) != 0 {
		sections = append(sections, unverified)
	}
	if len(retained.Cards) != 0 {
		sections = append(sections, retained)
	}
	return sections
}

// The map and list have the same lifetime as the portal; they contain no saved
// credentials, mutable refs, or authorization decisions.
func (service *repositoryReviewService) initializeCache() {
	if service.lifetime == nil {
		service.lifetime = context.Background()
	}
	service.cache = make(map[string]*list.Element)
	service.cacheLRU = list.New()
	service.calls = make(map[string]*reviewCacheCall)
}
