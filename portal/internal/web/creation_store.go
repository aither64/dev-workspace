package web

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
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

// Creation requests are intentionally separate from strict lifecycle journals.
// Old packages ignore these private files; the existing CLI journals retain
// their original format and continue to own runtime initialization.
type creationRequest struct {
	SelectedMember              string                  `json:"selectedMember,omitempty"`
	Backend                     string                  `json:"backend,omitempty"`
	Daybreak                    bool                    `json:"daybreak,omitempty"`
	Sensitive                   bool                    `json:"sensitive,omitempty"`
	Kind                        string                  `json:"kind"`
	Slug                        string                  `json:"slug"`
	Goal                        string                  `json:"goal,omitempty"`
	Model                       string                  `json:"model,omitempty"`
	Effort                      string                  `json:"effort,omitempty"`
	Provider                    string                  `json:"provider,omitempty"`
	DestinationSettings         bool                    `json:"destinationSettings,omitempty"`
	Source                      string                  `json:"source,omitempty"`
	SourceThreadID              string                  `json:"sourceThreadId,omitempty"`
	SourceFork                  *teamruntime.SourceFork `json:"sourceFork,omitempty"`
	SourceIdentity              string                  `json:"sourceIdentity,omitempty"`
	PlanTurnID                  string                  `json:"planTurnId,omitempty"`
	PlanSHA256                  string                  `json:"planSha256,omitempty"`
	PlanText                    string                  `json:"planText,omitempty"`
	BrowserNotificationsEnabled *bool                   `json:"browserNotificationsEnabled,omitempty"`
	AutomaticGoals              *bool                   `json:"automaticGoals,omitempty"`
	// Team and CatalogDigest identify a schema-2 virtual receipt or a schema-3
	// direct-thread receipt. Schema 3 retains its exact resolved roster below.
	// Empty advanced model/effort fields remain absent via omitempty.
	Team          string `json:"team,omitempty"`
	CatalogDigest string `json:"catalogDigest,omitempty"`

	directTeam      *teamruntime.Preset
	teamSubmitted   bool
	digestSubmitted bool
	modelSubmitted  bool
	effortSubmitted bool
	// Validated browser scope is admission input, not a persisted request field.
	piForkSource *agentbackend.ConversationRef
}

type creationReceipt struct {
	Pi                    *piCreationIdentity `json:"pi,omitempty"`
	Schema                int                 `json:"schema"`
	Workspace             string              `json:"workspace"`
	Request               creationRequest     `json:"request"`
	ReceiptID             string              `json:"receiptId"`
	DeletionHistorySHA256 string              `json:"deletionHistorySha256"`
	Attempt               int                 `json:"attempt"`
	State                 string              `json:"state"`
	Phase                 string              `json:"phase"`
	Error                 string              `json:"error,omitempty"`
	StartedAt             string              `json:"startedAt"`
	UpdatedAt             string              `json:"updatedAt"`
	// Resolved settings and goal are immutable once validation has succeeded.
	Validated bool   `json:"validated"`
	Goal      string `json:"goal,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	// Schema 2 binds the receipt to the canonical, opaque selection token.
	// The token never appears in completion evidence.
	AgentTeamBinding       string              `json:"agentTeamBinding,omitempty"`
	AgentTeamBindingDigest string              `json:"agentTeamBindingDigest,omitempty"`
	DirectTeam             *teamruntime.Preset `json:"directTeam,omitempty"`

	// Set only on the goroutine's receipt copy after accepting explicit Retry.
	explicitRetry bool
}

type creationStatus struct {
	Sensitive      bool   `json:"sensitive,omitempty"`
	InitialRequest string `json:"initialRequest,omitempty"`
	StartedAt      string `json:"startedAt"`
	UpdatedAt      string `json:"updatedAt"`
	SourceURL      string `json:"sourceUrl,omitempty"`
	CanonicalURL   string `json:"canonicalUrl,omitempty"`

	Slug      string `json:"slug"`
	URL       string `json:"url"`
	ReceiptID string `json:"receiptId"`
	Attempt   int    `json:"attempt"`
	State     string `json:"state"`
	Phase     string `json:"phase"`
	Error     string `json:"error,omitempty"`
}

func (receipt creationReceipt) status() creationStatus {
	sourceURL := ""
	if receipt.Request.Source != "" {
		sourceURL = "/" + receipt.Request.Source + "/"
	}
	canonicalURL := ""
	// Conflict means a separate canonical destination exists. Cancelled means
	// pre-effect plan validation stopped before any destination existed.
	if receipt.State == "conflict" {
		canonicalURL = "/" + receipt.Request.Slug + "/"
	}
	goal := receipt.Goal
	if goal == "" {
		goal = receipt.Request.Goal
	}
	if goal == "" && receipt.Request.Kind == "plan" && receipt.Request.PlanText != "" {
		goal = planCreationGoal(receipt.Request.Source, receipt.Request.PlanText)
	}
	return creationStatus{Sensitive: receipt.Request.Sensitive, InitialRequest: goal, CanonicalURL: canonicalURL, Slug: receipt.Request.Slug, URL: receipt.destinationURL(), ReceiptID: receipt.ReceiptID,
		Attempt: receipt.Attempt, State: receipt.State, Phase: receipt.Phase, Error: receipt.Error,
		StartedAt: receipt.StartedAt, UpdatedAt: receipt.UpdatedAt, SourceURL: sourceURL}
}

func (s *Server) creationDirectory() string {
	return filepath.Join(s.operationStore.directory, "creations")
}
func (s *Server) creationPath(slug string) string {
	return filepath.Join(s.creationDirectory(), slug+".json")
}
func (s *Server) creationEvidencePath(receipt creationReceipt) string {
	return filepath.Join(s.creationDirectory(), receipt.Request.Slug+"."+receipt.ReceiptID+".complete.json")
}

// The accepted and resolved message snapshots may each use six JSON bytes
// per input byte (control characters or HTML escaping).
const maxCreationReceiptBytes = 12*session.MaxMessageBytes + 16384
const maxCreationReceipts = 512

// Serialize short metadata publication after the caller's admission locks.
// The existing private store directory is the common lock inode. Callbacks
// must not acquire outer locks or perform provider or runtime work.
func (s *Server) withCreationMetadata(write func() error) error {
	directory := s.operationStore.directory
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	return s.withExistingCreationMetadata(write)
}

func (s *Server) withExistingCreationMetadata(run func() error) error {
	return s.withExistingCreationMetadataContext(context.Background(), run)
}

func (s *Server) withExistingCreationMetadataContext(ctx context.Context, run func() error) error {
	file, err := openCreationDirectory(s.operationStore.directory)
	if err != nil {
		return err
	}
	defer file.Close()
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := flockCreationDirectory(wait, file, unix.LOCK_EX); err != nil {
		return err
	}
	return run()
}

func openCreationDirectory(directory string) (*os.File, error) {
	file, err := os.OpenFile(directory, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || info.Mode() != os.ModeDir|0700 {
		file.Close()
		return nil, creationFilesHeld
	}
	return file, nil
}

func flockCreationDirectory(ctx context.Context, file *os.File, mode int) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := unix.Flock(int(file.Fd()), mode|unix.LOCK_NB)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || mode&unix.LOCK_NB != 0 {
			return err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func openCreationWriter(ctx context.Context, directory string) (*os.File, bool, error) {
	file, err := openCreationDirectory(directory)
	if err != nil {
		return nil, false, err
	}
	if err := flockCreationDirectory(ctx, file, unix.LOCK_EX|unix.LOCK_NB); err == nil {
		return file, true, nil
	} else if !errors.Is(err, unix.EWOULDBLOCK) {
		file.Close()
		return nil, false, err
	}
	if err := flockCreationDirectory(ctx, file, unix.LOCK_SH); err != nil {
		file.Close()
		return nil, false, err
	}
	return file, false, nil
}

func (s *Server) requireCreationWriter() error {
	if s.creationWriter == nil {
		return creationAdmissionHeld
	}
	opened, err := s.creationWriter.Stat()
	if err != nil {
		return creationAdmissionHeld
	}
	current, err := os.Lstat(s.config.AuthorityDir)
	if err != nil || current.Mode() != os.ModeDir|0700 || !os.SameFile(opened, current) {
		return creationAdmissionHeld
	}
	return nil
}

// Terminal receipts are a bounded retry cache. Conflict records describe a
// separate canonical session; they never prove the request was completed.
func (s *Server) retireReadyCreations(reserve int) error {
	deficit, err := s.creationReceiptDeficit(reserve)
	if err != nil || deficit <= 0 {
		return err
	}
	// A CLI deletion may finish without another request for that slug.
	// Reclaim only as many exact local receipts as the disk budget requires.
	for slug, receipt := range s.creations {
		if receipt.State != "paused" && receipt.State != "failed" {
			continue
		}
		if err := s.retireAbsentCreation(slug); err != nil {
			return err
		}
		if _, retained := s.creations[slug]; !retained {
			deficit--
			if deficit == 0 {
				break
			}
		}
	}
	var terminal []creationReceipt
	if deficit > 0 {
		for _, receipt := range s.creations {
			slug := receipt.Request.Slug
			if s.foreignCreations[slug] || s.creationUnconfirmed[slug] ||
				(receipt.State != "ready" && receipt.State != "conflict" && receipt.State != "cancelled") {
				continue
			}
			terminal = append(terminal, receipt)
		}
	}
	sort.Slice(terminal, func(i, j int) bool {
		if terminal[i].UpdatedAt == terminal[j].UpdatedAt {
			return terminal[i].Request.Slug < terminal[j].Request.Slug
		}
		return terminal[i].UpdatedAt < terminal[j].UpdatedAt
	})
	for _, receipt := range terminal {
		if err := s.retireIdleCreation(receipt); err != nil {
			return err
		}
		if _, retained := s.creations[receipt.Request.Slug]; !retained {
			deficit--
			if deficit == 0 {
				break
			}
		}
	}
	// Another portal can consume a newly free slot. Keep the final count
	// authoritative and repeat it inside the publisher's mutation lock.
	deficit, err = s.creationReceiptDeficit(reserve)
	if err == nil && deficit > 0 {
		return errCreationCapacity
	}
	return err
}

func (s *Server) creationReceiptDeficit(reserve int) (int, error) {
	var count int
	err := s.withExistingCreationMetadata(func() error {
		var err error
		count, err = s.visitCreationSlots(nil)
		return err
	})
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return count + reserve - maxCreationReceipts, err
}

func (s *Server) retireIdleCreation(receipt creationReceipt) error {
	lock, err := session.LockRuntimeShared(s.config.AuthorityDir, receipt.Request.Slug)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil
	} else if err != nil {
		return err
	}
	defer lock.Close()
	pending, err := s.creationJournalPresent(receipt.Request.Slug, false)
	if err != nil || pending {
		return err
	}
	return s.retireCreation(receipt)
}

// Call with operationMu held. Removing the receipt last keeps an interrupted
// retirement recoverable; a ready receipt no longer needs CLI binding evidence.
func (s *Server) retireCreation(receipt creationReceipt) error {
	if receipt.Schema == 4 || receipt.Schema == 5 {
		return s.retirePiCreation(receipt)
	}
	if receipt.Schema < 1 || receipt.Schema > 3 {
		return errors.New("complete Pi creation validation is unavailable")
	}
	if err := s.requireCodexSessionBackend(receipt.Request.Slug); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.requireCurrentHostProfile(); err != nil {
		return err
	}
	if err := s.requireCreationReceiptVersion(receipt); err != nil {
		return err
	}
	if err := s.compactPreparationsLocked(s.operationContext, receipt); err != nil {
		return err
	}
	return s.removeCreationReceipt(receipt, true)
}

func (s *Server) removeCreationReceipt(receipt creationReceipt, removeEvidence bool) error {
	return s.withCreationMetadata(func() error {
		if err := s.requireCreationReceiptVersion(receipt); err != nil {
			return err
		}
		var paths []string
		if removeEvidence {
			paths = []string{s.creationEvidencePath(receipt) + ".request", s.creationEvidencePath(receipt)}
		}
		for _, path := range append(paths, s.creationPath(receipt.Request.Slug)) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("retire creation receipt: %w", err)
			}
		}
		if err := syncPreparationDirectory(s.creationDirectory()); err != nil {
			return err
		}
		if cached, ok := s.creations[receipt.Request.Slug]; ok && sameCreationReceiptOwner(cached, receipt) {
			delete(s.creations, receipt.Request.Slug)
			delete(s.creationUnconfirmed, receipt.Request.Slug)
			delete(s.creationStopped, receipt.Request.Slug)
		}
		return nil
	})
}

// Completed deletion releases a slug even when the retry cache is not full.
// Existing tracking, authority and journals preserve the old identity until
// their owning lifecycle operation has finished.
func (s *Server) retireAbsentCreation(slug string) error {
	receipt, ok := s.creations[slug]
	// A cancelled schema-2 plan has no destination to keep this receipt alive,
	// but it remains the user-visible record of the failed request. Capacity
	// eviction through retireReadyCreations reclaims it later.
	if !ok || s.foreignCreations[slug] || s.creationUnconfirmed[slug] || (receipt.Schema == 4 || receipt.Schema == 5) || receipt.State == "running" || receipt.State == "cancelled" {
		return nil
	}
	lock, err := session.LockRuntimeShared(s.config.AuthorityDir, slug)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil
	} else if err != nil {
		return err
	}
	defer lock.Close()
	return s.retireAbsentCreationLocked(receipt)
}

// Reuse a caller's exclusive runtime lock during destination admission.
func (s *Server) retireAbsentCreationLocked(receipt creationReceipt) error {
	slug := receipt.Request.Slug
	if cached, ok := s.creations[slug]; s.foreignCreations[slug] || !ok || preparationDigest(receipt) != preparationDigest(cached) {
		return nil
	}
	if receipt.Schema < 1 || receipt.Schema > 3 || receipt.State == "running" || receipt.State == "cancelled" {
		return nil
	}
	if err := session.RequireNoPendingRemoval(s.config.Workspace, slug, s.config.UserStateRoot); err != nil {
		// Recovery owns a pending removal. Startup and status may leave this
		// receipt in place while fresh destination admission holds it.
		return nil
	}
	paths := []string{filepath.Join(s.config.AuthorityDir, slug+".json")}
	for _, root := range []string{"work", "archive", "worktrees"} {
		paths = append(paths, filepath.Join(s.config.Workspace, root, slug))
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	pending, err := s.creationJournalPresent(slug, true)
	if err != nil || pending {
		return err
	}
	if receipt.State != "ready" && receipt.State != "conflict" {
		history, err := session.CompletedRemovalHistory(s.config.Workspace, slug, s.config.UserStateRoot)
		if err != nil || history == receipt.DeletionHistorySHA256 {
			return err
		}
	}
	reservation, err := s.readCreationReservation(s.operationContext, slug, nil, nil)
	if err != nil || reservation != nil {
		return err
	}

	return s.retireCreation(receipt)
}

func (s *Server) creationJournalPresent(slug string, includeCompleted bool) (bool, error) {
	owner, err := session.PendingLifecycle(s.config.Workspace, slug)
	if err != nil || owner != "" {
		return owner != "", err
	}
	for _, suffix := range []string{".start.json", ".fork.json"} {
		_, err := os.Lstat(filepath.Join(s.config.Workspace, "worktrees", ".locks", slug+suffix))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	journal, present, err := agentteams.ReadCreationJournal(s.config.Workspace, slug)
	if err != nil {
		return true, err
	}
	if !present {
		return false, nil
	}
	return includeCompleted || journal.State != "ready", nil
}

// completedCreationJournal keeps the existing receipt tests on the shared
// strict journal decoder. A malformed record cannot look completed, while a
// ready record remains terminal for every supported schema.
func completedCreationJournal(raw map[string]json.RawMessage, slug string) (bool, error) {
	data, err := json.Marshal(raw)
	if err != nil {
		return false, errors.New("creation journal has an invalid shape")
	}
	journal, err := agentteams.DecodeCreationJournal(data, slug)
	if err != nil {
		return false, err
	}
	return journal.State == "ready", nil
}

func readCreationJSON(path string, target any) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 ||
		stat.Uid != uint32(os.Geteuid()) || info.Size() < 1 || info.Size() > maxCreationReceiptBytes {
		return errors.New("creation state must be a private bounded regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(data) > maxCreationReceiptBytes {
		return errors.New("creation state exceeds bounds")
	}
	return decodeCreationJSON(data, target)
}

func decodeCreationJSON(data []byte, target any) error {
	if err := rejectDuplicateCreationJSONKeys(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("creation state has trailing data")
	}
	return nil
}

// Repeated reads of a creation receipt check exactly the same JSON tree.
// Retain only successful syntax checks. The caller still decodes the current
// bytes and checks the scope and all of the receipt's typed fields.
var uniqueCreationKeys = struct {
	sync.Mutex
	valid map[[sha256.Size]byte]struct{}
}{valid: make(map[[sha256.Size]byte]struct{})}

func rejectDuplicateCreationJSONKeys(data []byte) error {
	digest := sha256.Sum256(data)
	uniqueCreationKeys.Lock()
	_, ok := uniqueCreationKeys.valid[digest]
	uniqueCreationKeys.Unlock()
	if ok {
		return nil
	}
	if err := checkCreationJSONKeys(data); err != nil {
		return err
	}
	uniqueCreationKeys.Lock()
	if len(uniqueCreationKeys.valid) >= 256 {
		for k := range uniqueCreationKeys.valid {
			delete(uniqueCreationKeys.valid, k)
			break
		}
	}
	uniqueCreationKeys.valid[digest] = struct{}{}
	uniqueCreationKeys.Unlock()
	return nil
}

func checkCreationJSONKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var value func() error
	value = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delimiter {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok || seen[name] {
					return errors.New("creation state contains a duplicate JSON key")
				}
				seen[name] = true
				if err := value(); err != nil {
					return err
				}
			}
			_, err := decoder.Token()
			return err
		case '[':
			for decoder.More() {
				if err := value(); err != nil {
					return err
				}
			}
			_, err := decoder.Token()
			return err
		default:
			return errors.New("creation state has an invalid JSON delimiter")
		}
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("creation state has trailing data")
	}
	return nil
}

func rawCreationObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, errors.New("creation state value must be a JSON object")
	}
	return object, nil
}

func rejectCreationNulls(object map[string]json.RawMessage, fields ...string) error {
	for _, field := range fields {
		if value, ok := object[field]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("creation state %s must be omitted instead of null", field)
		}
	}
	return nil
}

func validateCreationReceiptShape(raw map[string]json.RawMessage) error {
	var schemaHeader int
	if json.Unmarshal(raw["schema"], &schemaHeader) == nil && (schemaHeader == 4 || schemaHeader == 5) {
		return validatePiCreationReceiptShape(raw)
	}
	allowed := map[string]bool{}
	for _, field := range []string{
		"schema", "workspace", "request", "receiptId", "deletionHistorySha256", "attempt", "state", "phase", "error", "startedAt", "updatedAt", "validated", "goal", "model", "effort", "agentTeamBinding", "agentTeamBindingDigest", "directTeam",
	} {
		allowed[field] = true
	}
	for field := range raw {
		if !allowed[field] {
			return fmt.Errorf("creation receipt has an unknown field %q", field)
		}
	}
	for _, field := range []string{"schema", "workspace", "request", "receiptId", "deletionHistorySha256", "attempt", "state", "phase", "startedAt", "updatedAt", "validated"} {
		if _, ok := raw[field]; !ok {
			return fmt.Errorf("creation receipt lacks %q", field)
		}
	}
	if err := rejectCreationNulls(raw, "schema", "workspace", "request", "receiptId", "deletionHistorySha256", "attempt", "state", "phase", "error", "startedAt", "updatedAt", "validated", "goal", "model", "effort", "agentTeamBinding", "agentTeamBindingDigest", "directTeam"); err != nil {
		return err
	}
	var schema int
	if err := json.Unmarshal(raw["schema"], &schema); err != nil || (schema != 1 && schema != 2 && schema != 3) {
		return errors.New("creation receipt has an unsupported schema")
	}
	request, err := rawCreationObject(raw["request"])
	if err != nil {
		return err
	}
	if value, exists := request["destinationSettings"]; exists {
		var kind string
		if string(value) != "true" || json.Unmarshal(request["kind"], &kind) != nil || kind != "plan" {
			return errors.New("invalid destination model selection")
		}
	}

	if rawProvider, exists := request["provider"]; exists {
		var provider string
		if json.Unmarshal(rawProvider, &provider) != nil || !codexproviders.ValidID(provider) {
			return errors.New("creation receipt has an invalid provider")
		}
	}
	if selection, ok := request["daybreak"]; ok && (string(selection) != "true" || string(request["kind"]) != `"new"` || (schema != 1 && schema != 3)) {
		return errors.New("invalid Daybreak selection in creation request")
	}
	if marker, ok := request["sensitive"]; ok && string(marker) != "true" {
		return errors.New("sensitive must be true when present")
	}
	if err := validateBrowserNotificationPreference(request); err != nil {
		return err
	}
	if raw, ok := request["sourceFork"]; ok {
		var source teamruntime.SourceFork
		if json.Unmarshal(raw, &source) != nil || string(request["kind"]) != `"fork"` {
			return errors.New("invalid accepted native fork capture")
		}
	}
	if schema == 1 {
		requestAllowed := map[string]bool{}
		for _, field := range []string{"kind", "slug", "goal", "model", "effort", "provider", "destinationSettings", "source", "sourceThreadId", "sourceFork", "sourceIdentity", "planTurnId", "planSha256", "planText", "team", "catalogDigest", "sensitive", "daybreak", "browserNotificationsEnabled", "automaticGoals"} {
			requestAllowed[field] = true
		}
		for field := range request {
			if !requestAllowed[field] {
				return fmt.Errorf("creation receipt request has an unknown field %q", field)
			}
		}
		for _, field := range []string{"kind", "slug"} {
			if _, ok := request[field]; !ok {
				return fmt.Errorf("creation receipt request lacks %q", field)
			}
		}
		if err := rejectCreationNulls(request, "kind", "slug", "goal", "model", "effort", "source", "sourceThreadId", "sourceIdentity", "planTurnId", "planSha256", "planText", "team", "catalogDigest", "browserNotificationsEnabled", "automaticGoals"); err != nil {
			return err
		}
		if _, ok := raw["agentTeamBinding"]; ok {
			return errors.New("schema-1 receipt has a managed binding")
		}
		if _, ok := raw["agentTeamBindingDigest"]; ok {
			return errors.New("schema-1 receipt has a managed binding digest")
		}
		if _, ok := raw["directTeam"]; ok {
			return errors.New("schema-1 receipt has a direct team")
		}
		if _, ok := request["team"]; ok {
			return errors.New("schema-1 receipt has a team")
		}
		if _, ok := request["catalogDigest"]; ok {
			return errors.New("schema-1 receipt has a catalog digest")
		}
		return nil
	}
	if schema == 3 {
		if _, ok := raw["agentTeamBinding"]; ok {
			return errors.New("schema-3 receipt has a virtual binding")
		}
		if _, ok := raw["agentTeamBindingDigest"]; ok {
			return errors.New("schema-3 receipt has a virtual binding digest")
		}
		presetRaw, ok := raw["directTeam"]
		if !ok {
			return errors.New("schema-3 receipt lacks a direct team")
		}
		if err := validateDirectPresetShape(presetRaw); err != nil {
			return fmt.Errorf("schema-3 receipt has an invalid direct team: %w", err)
		}
		var preset teamruntime.Preset
		decoder := json.NewDecoder(bytes.NewReader(presetRaw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&preset); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
			return errors.New("schema-3 receipt has an invalid direct team")
		}
		if err := validDirectTeamPreset(preset); err != nil {
			return fmt.Errorf("schema-3 receipt has an invalid direct team: %w", err)
		}
		for _, field := range []string{"team", "catalogDigest"} {
			if _, ok := request[field]; !ok {
				return fmt.Errorf("schema-3 request lacks %q", field)
			}
		}
		if err := validateManagedCreationRequestShape(request); err != nil {
			return err
		}
		return nil
	}
	if _, ok := raw["directTeam"]; ok {
		return errors.New("schema-2 receipt has a direct team")
	}
	for _, field := range []string{"agentTeamBinding", "agentTeamBindingDigest"} {
		if _, ok := raw[field]; !ok {
			return fmt.Errorf("schema-2 receipt lacks %q", field)
		}
	}
	for _, field := range []string{"team", "catalogDigest"} {
		if _, ok := request[field]; !ok {
			return fmt.Errorf("schema-2 request lacks %q", field)
		}
	}
	return validateManagedCreationRequestShape(request)
}

func validateDirectPresetShape(data json.RawMessage) error {
	team, err := rawCreationObject(data)
	if err != nil {
		return err
	}
	fields := []string{"id", "name", "description", "roles", "catalogDigest", "teamDigest", "leadModel", "leadEffort", "members"}
	_, withInstructions := team["leadInstructions"]
	if withInstructions {
		fields = append(fields, "leadInstructions")
		var leadInstructions string
		if err := json.Unmarshal(team["leadInstructions"], &leadInstructions); err != nil ||
			!validDirectInstructions(leadInstructions) {
			return errors.New("direct team lead instructions are invalid")
		}
	}
	if !exactDirectPresetFields(team, fields) {
		return errors.New("direct team has missing or unknown fields")
	}
	var members []json.RawMessage
	if err := json.Unmarshal(team["members"], &members); err != nil || members == nil {
		return errors.New("direct team members are invalid")
	}
	memberFields := []string{"role", "address", "model", "reasoningEffort", "behavior", "access"}
	if withInstructions {
		memberFields = append(memberFields, "purpose", "instructions")
	}
	for _, data := range members {
		member, err := rawCreationObject(data)
		if err != nil || !exactDirectPresetFields(member, memberFields) {
			return errors.New("direct team member has missing or unknown fields")
		}
	}
	return nil
}

func exactDirectPresetFields(object map[string]json.RawMessage, fields []string) bool {
	if len(object) != len(fields) {
		return false
	}
	for _, field := range fields {
		if _, ok := object[field]; !ok {
			return false
		}
	}
	return true
}

// Schema-2 request records are a durable, policy-bearing replay contract. They
// intentionally do not share a permissive union: a new creation must never
// acquire source or plan provenance, and a plan cannot acquire a new-session
// goal. Schema 1 retains its existing unmanaged reader above.
func validateManagedCreationRequestShape(request map[string]json.RawMessage) error {
	kind, err := creationRequestString(request, "kind", 16)
	if err != nil {
		return err
	}

	var required, optional []string
	switch kind {
	case "new":
		required = []string{"kind", "slug", "goal", "team", "catalogDigest"}
		optional = []string{"model", "effort", "sensitive", "daybreak"}
	case "plan":
		required = []string{"kind", "slug", "source", "sourceThreadId", "sourceIdentity", "planTurnId", "planSha256", "team", "catalogDigest"}
		optional = []string{"planText", "model", "effort", "sensitive"}
	default:
		return errors.New("schema-2 creation request has an invalid kind")
	}
	optional = append(optional, "browserNotificationsEnabled", "automaticGoals", "provider")
	if kind == "plan" {
		optional = append(optional, "destinationSettings")
	}
	if err := validateBrowserNotificationPreference(request); err != nil {
		return err
	}
	if err := exactCreationRequestFields(request, required, optional); err != nil {
		return err
	}

	slug, err := creationRequestString(request, "slug", 256)
	if err != nil || !session.ValidSlug(slug) {
		return errors.New("schema-2 creation request has an invalid slug")
	}
	team, err := creationRequestString(request, "team", 63)
	if err != nil || !validManagedCreationTeam(team) {
		return errors.New("schema-2 creation request has an invalid team")
	}
	catalogDigest, err := creationRequestString(request, "catalogDigest", 64)
	if err != nil || !messageDigestPattern.MatchString(catalogDigest) {
		return errors.New("schema-2 creation request has an invalid catalog digest")
	}
	model, err := optionalCreationRequestString(request, "model", session.MaxAgentTeamPersistedScalarBytes)
	if err != nil {
		return err
	}
	effort, err := optionalCreationRequestString(request, "effort", session.MaxAgentTeamPersistedScalarBytes)
	if err != nil {
		return err
	}
	for _, value := range []string{model, effort} {
		if err := validateCreationSettingValue(value); err != nil {
			return fmt.Errorf("schema-2 creation request has invalid model settings: %w", err)
		}
	}

	if kind == "new" {
		goal, err := creationRequestString(request, "goal", session.MaxMessageBytes)
		if err != nil || !validCreationRequestText(goal, session.MaxMessageBytes) {
			return errors.New("schema-2 new creation request has an invalid goal")
		}
		return nil
	}

	source, err := creationRequestString(request, "source", 256)
	if err != nil || !session.ValidSlug(source) {
		return errors.New("schema-2 plan creation request has an invalid source")
	}
	for _, field := range []string{"sourceThreadId", "planTurnId"} {
		value, err := creationRequestString(request, field, 256)
		if err != nil || !validCreationOpaqueID(value, 256) {
			return fmt.Errorf("schema-2 plan creation request has an invalid %s", field)
		}
	}
	sourceIdentity, err := creationRequestString(request, "sourceIdentity", 64)
	if err != nil || !messageDigestPattern.MatchString(sourceIdentity) {
		return errors.New("schema-2 plan creation request has an invalid source identity")
	}
	planDigest, err := creationRequestString(request, "planSha256", 64)
	if err != nil || !messageDigestPattern.MatchString(planDigest) {
		return errors.New("schema-2 plan creation request has an invalid plan digest")
	}
	if plan, err := optionalCreationRequestString(request, "planText", session.MaxMessageBytes); err != nil ||
		(plan != "" && !validCreationRequestText(plan, session.MaxMessageBytes)) {
		return errors.New("schema-2 plan creation request has an invalid plan text")
	}
	return nil
}

func exactCreationRequestFields(request map[string]json.RawMessage, required, optional []string) error {
	allowed := make(map[string]bool, len(required)+len(optional))
	for _, field := range append(append([]string{}, required...), optional...) {
		allowed[field] = true
	}
	for field := range request {
		if !allowed[field] {
			return fmt.Errorf("schema-2 creation request has an invalid field %q", field)
		}
	}
	for _, field := range required {
		if _, ok := request[field]; !ok {
			return fmt.Errorf("schema-2 creation request lacks %q", field)
		}
	}
	return rejectCreationNulls(request, append(required, optional...)...)
}

func creationRequestString(request map[string]json.RawMessage, field string, maximum int) (string, error) {
	raw, ok := request[field]
	if !ok {
		return "", fmt.Errorf("schema-2 creation request lacks %q", field)
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", fmt.Errorf("schema-2 creation request %q must be omitted instead of null", field)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !validCreationRequestText(value, maximum) {
		return "", fmt.Errorf("schema-2 creation request has an invalid %q", field)
	}
	return value, nil
}

func optionalCreationRequestString(request map[string]json.RawMessage, field string, maximum int) (string, error) {
	if _, ok := request[field]; !ok {
		return "", nil
	}
	return creationRequestString(request, field, maximum)
}

func validCreationRequestText(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}

func validCreationOpaqueID(value string, maximum int) bool {
	if !validCreationRequestText(value, maximum) {
		return false
	}
	for _, character := range value {
		if character <= 0x1f || character == 0x7f {
			return false
		}
	}
	return true
}

func validManagedCreationTeam(value string) bool {
	if len(value) == 0 || len(value) > 63 || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for index := 1; index < len(value); index++ {
		character := value[index]
		if !(character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '_') {
			return false
		}
	}
	return true
}

// Schema 6 reserves the slug before either a native binding or legacy creation
// map entry exists. The managed owner separately validates the exact receipt.
func (s *Server) loadCreations() error {
	records, err := s.readCreationReceipts()
	if err != nil {
		return err
	}
	s.creations = records
	s.foreignCreations = make(map[string]bool)
	s.creationUnconfirmed = make(map[string]bool)
	s.creationStopped = make(map[string]string)
	if !s.creationColdAuthority {
		for slug := range records {
			s.foreignCreations[slug] = true
		}
	}
	return nil
}

// Call under the metadata flock for consistent snapshots. Foreign loads never
// rewrite a receipt or derive retry permission from a cached state.
func (s *Server) readCreationReceipts() (map[string]creationReceipt, error) {
	records := make(map[string]creationReceipt)
	_, err := s.visitCreationSlots(func(slug string) error {
		slot, err := s.readCreationSlot(slug)
		if err != nil {
			return err
		}
		if slot.managed != nil && (runtime.GOOS != "linux" || !s.config.EnableInternalSnajpagentCreation) {
			return errors.New("managed New creation requires its compatible portal")
		}
		if slot.ordinary != nil {
			records[slug] = *slot.ordinary
		}
		return nil
	})
	return records, err
}

// Evidence sidecars are outside the receipt budget. Iterate directory pages
// so a large evidence directory need not be materialized for each admission.
func (s *Server) visitCreationSlots(visit func(string) error) (int, error) {
	file, err := openCreationDirectory(s.creationDirectory())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer file.Close()
	count := 0
	for {
		names, err := file.Readdirnames(128)
		for _, name := range names {
			slug, ok := strings.CutSuffix(name, ".json")
			if !ok || !session.ValidSlug(slug) {
				continue
			}
			count++
			if visit != nil {
				if err := visit(slug); err != nil {
					return 0, fmt.Errorf("load creation %s: %w", slug, err)
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return count, nil
		}
		if err != nil {
			return 0, err
		}
	}
}

func (s *Server) requireCreationCapacityLocked() error {
	count, err := s.visitCreationSlots(nil)
	if err != nil {
		return err
	}
	if count >= maxCreationReceipts {
		return errCreationCapacity
	}
	return nil
}

var errCreationCapacity = errors.New("too many unfinished session creations")

// Only the exclusive startup opener can turn a persisted running attempt
// into an interrupted attempt. Save the exact CAS before allowing explicit
// retry. An observer or later writer must leave the running receipt alone.
func (s *Server) recoverCreations() error {
	if len(s.creations) != 0 {
		if err := s.withExistingCreationMetadata(s.confirmCreationDirectories); err != nil {
			return err
		}
	}
	for slug, receipt := range s.creations {
		if receipt.State == "running" {
			if err := s.creationReceiptAdmission(receipt); err != nil {
				if s.foreignCreations == nil {
					s.foreignCreations = make(map[string]bool)
				}
				s.foreignCreations[slug] = true
				continue
			}
			receipt.State = "paused"
			receipt.Phase = "Initialization was interrupted. Retry to continue."
			receipt.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			if err := s.replaceCreation(receipt); err != nil {
				return err
			}
			s.creations[slug] = receipt
		}
		if receipt.State == "paused" || receipt.State == "failed" {
			if err := s.retireAbsentCreation(slug); err != nil {
				return err
			}
		}
	}
	return s.retireReadyCreations(0)
}

func validateOrdinaryCreationReceipt(receipt creationReceipt, workspace, slug string) error {
	if (receipt.Schema != 1 && receipt.Schema != 2 && receipt.Schema != 3 && receipt.Schema != 4 && receipt.Schema != 5) || receipt.Workspace != workspace || receipt.Request.Slug != slug ||
		!messageDigestPattern.MatchString(receipt.ReceiptID) || !messageDigestPattern.MatchString(receipt.DeletionHistorySHA256) || receipt.Attempt < 1 ||
		(receipt.Request.Kind != "new" && receipt.Request.Kind != "fork" && receipt.Request.Kind != "plan") ||
		(receipt.State != "running" && receipt.State != "paused" && receipt.State != "failed" && receipt.State != "ready" && receipt.State != "conflict" && receipt.State != "cancelled") ||
		(receipt.State == "cancelled" && (receipt.Schema != 2 || receipt.Request.Kind != "plan" || receipt.Validated)) ||
		(receipt.Schema == 1 && (receipt.Request.Team != "" || receipt.Request.CatalogDigest != "" || receipt.AgentTeamBinding != "" || receipt.AgentTeamBindingDigest != "" || receipt.DirectTeam != nil)) ||
		(receipt.Schema == 2 && ((receipt.Request.Kind != "new" && receipt.Request.Kind != "plan") || receipt.Request.Team == "" || !messageDigestPattern.MatchString(receipt.Request.CatalogDigest) || receipt.AgentTeamBinding == "" || !messageDigestPattern.MatchString(receipt.AgentTeamBindingDigest) || receipt.Model == "" || receipt.Effort == "")) {
		return fmt.Errorf("invalid session creation receipt for %s", slug)
	}
	if receipt.Schema == 2 {
		if err := validateCreationSettings(receipt.Model, receipt.Effort); err != nil ||
			!validCreationRequestText(receipt.Model, session.MaxAgentTeamPersistedScalarBytes) || !validCreationRequestText(receipt.Effort, session.MaxAgentTeamPersistedScalarBytes) {
			return fmt.Errorf("invalid managed session creation settings for %s", slug)
		}
		// Schema-2 receipts are retained only for an explicit failure on
		// retry. Their virtual binding no longer grants launch authority.
	}
	if receipt.Schema == 3 {
		if (receipt.Request.Kind != "new" && receipt.Request.Kind != "plan") || receipt.DirectTeam == nil ||
			receipt.AgentTeamBinding != "" || receipt.AgentTeamBindingDigest != "" || receipt.Request.Team != receipt.DirectTeam.ID ||
			receipt.Request.CatalogDigest != receipt.DirectTeam.CatalogDigest || receipt.Model != receipt.DirectTeam.LeadModel ||
			receipt.Effort != receipt.DirectTeam.LeadEffort || validDirectTeamPreset(*receipt.DirectTeam) != nil ||
			validateCreationSettings(receipt.Model, receipt.Effort) != nil {
			return fmt.Errorf("invalid direct session creation receipt for %s", slug)
		}
	}
	return nil
}

var errCreationPersistenceUnconfirmed = errors.New("creation receipt persistence is unconfirmed")

func (s *Server) publishCreation(receipt creationReceipt) error {
	return s.withCreationMetadata(func() error {
		if err := s.requireCreationCapacityLocked(); err != nil {
			return err
		}
		err := s.writeCreationReceipt(receipt, false)
		if errors.Is(err, errCreationPersistenceUnconfirmed) {
			s.rememberUnconfirmedCreation(receipt)
			s.creationStopped[receipt.Request.Slug] = err.Error()
		}
		return err
	})
}

func (s *Server) replaceCreation(receipt creationReceipt) error {
	slug := receipt.Request.Slug
	previous, ok := s.creations[slug]
	if !ok || s.foreignCreations[slug] || !sameCreationReceiptOwner(previous, receipt) ||
		(receipt.Attempt != previous.Attempt && receipt.Attempt != previous.Attempt+1) {
		return creationIdentityHeld
	}
	return s.withCreationMetadata(func() error {
		if err := s.requireCreationReceiptVersion(previous); err != nil {
			return err
		}
		if s.creationUnconfirmed[slug] {
			if err := s.confirmCreationDirectories(); err != nil {
				return err
			}
			delete(s.creationUnconfirmed, slug)
		}
		err := s.writeCreationReceipt(receipt, true)
		if errors.Is(err, errCreationPersistenceUnconfirmed) {
			s.rememberUnconfirmedCreation(receipt)
			if receipt.Attempt != previous.Attempt {
				s.creationStopped[slug] = err.Error()
			}
		}
		return err
	})
}

func (s *Server) rememberUnconfirmedCreation(receipt creationReceipt) {
	slug := receipt.Request.Slug
	s.creations[slug] = receipt
	s.creationUnconfirmed[slug] = true
}

func sameCreationReceiptOwner(left, right creationReceipt) bool {
	return left.Schema == right.Schema && left.Workspace == right.Workspace &&
		left.Request.Slug == right.Request.Slug && left.ReceiptID == right.ReceiptID &&
		left.DeletionHistorySHA256 == right.DeletionHistorySHA256
}

func (s *Server) requireCreationReceiptVersion(previous creationReceipt) error {
	slot, err := s.readCreationSlot(previous.Request.Slug)
	if err != nil {
		return err
	}
	if slot.ordinary == nil || preparationDigest(*slot.ordinary) != preparationDigest(previous) {
		return creationIdentityHeld
	}
	return nil
}

func (s *Server) confirmCreationDirectories() error {
	for _, path := range []string{s.operationStore.directory, s.creationDirectory()} {
		if err := s.syncPreparationDirectory(path); err != nil {
			return fmt.Errorf("%w: %v", errCreationPersistenceUnconfirmed, err)
		}
	}
	return nil
}

func (s *Server) readConfirmedCreation(slug string) (*creationReceipt, error) {
	var receipt *creationReceipt
	err := s.withExistingCreationMetadata(func() error {
		slot, err := s.readCreationSlot(slug)
		if err != nil || slot.ordinary == nil {
			return err
		}
		if err := s.confirmCreationDirectories(); err != nil {
			return err
		}
		receipt = slot.ordinary
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return receipt, err
}

func (s *Server) writeCreationReceipt(receipt creationReceipt, replace bool) error {
	if receipt.Schema == 4 || receipt.Schema == 5 {
		data, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		var raw map[string]json.RawMessage
		if err = json.Unmarshal(data, &raw); err != nil {
			return err
		}
		if err = validatePiCreationReceiptShape(raw); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(s.creationDirectory(), 0700); err != nil {
		return err
	}
	if err := privatePreparationDirectory(s.creationDirectory()); err != nil {
		return err
	}
	if err := syncPreparationDirectory(s.operationStore.directory); err != nil {
		return err
	}
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if len(data) > maxCreationReceiptBytes {
		return errors.New("session creation receipt is too large")
	}
	file, err := os.CreateTemp(s.creationDirectory(), ".creation-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	publish := os.Link
	if replace {
		publish = os.Rename
	}
	if err := publish(file.Name(), s.creationPath(receipt.Request.Slug)); err != nil {
		return err
	}
	if err := s.syncPreparationDirectory(s.creationDirectory()); err != nil {
		return fmt.Errorf("%w: %v", errCreationPersistenceUnconfirmed, err)
	}
	return nil
}

func validateBrowserNotificationPreference(request map[string]json.RawMessage) error {
	if raw, present := request["automaticGoals"]; present {
		if string(bytes.TrimSpace(raw)) != "true" && string(bytes.TrimSpace(raw)) != "false" {
			return errors.New("automatic goal preference must be a boolean")
		}
	}
	if raw, present := request["browserNotificationsEnabled"]; present {
		if string(bytes.TrimSpace(raw)) != "true" && string(bytes.TrimSpace(raw)) != "false" {
			return errors.New("browser notification preference must be a boolean")
		}
	}
	return nil
}

func (r creationReceipt) destinationURL() string {
	path := "/" + r.Request.Slug + "/"
	if r.Pi != nil && r.Pi.Fork != nil && r.Pi.Fork.SelectedMember != "lead" {
		return path + "?member=" + r.Pi.Fork.SelectedMember
	}
	return path
}
