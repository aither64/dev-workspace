package teamruntime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/creationprogress"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type testClient struct {
	beforeBootstrap    func(string) error
	creatingResumes    []workspacecodex.CreatingMemberResume
	boundForks         []workspacecodex.AcceptedBoundFork
	forkChecks         []string
	mu                 sync.Mutex
	next               int
	sends              []string
	messageIDs         []string
	options            []codex.TurnOptions
	compactPrefixes    []string
	compactError       error
	clearedThreads     []string
	clearError         error
	ledgerEvents       []string
	unresolvedAttempts map[string]bool
	attemptChecks      []string
	starts             []codex.ThreadSettings
	projects           map[string]codex.ProjectMetadata
	projectCreates     int
	projectEntered     chan struct{}
	releaseProject     <-chan struct{}
	lostProjectCreate  bool
	projectReadError   error
	resumes            []codex.ThreadSettings
	forkEnvs           []map[string]string
	forkSettings       []codex.ThreadSettings
	threads            []codex.ThreadMetadata
	unmaterialized     map[string]bool
	materializedChecks map[string]int
	disappearOnCheck   map[string]int
	bootstrapCalls     []string
	bootstrapError     error
	deleted            []string
	deleteError        error
	deleteResponseLost bool
	readError          error
	archived           map[string]bool
	freshThreads       map[string]bool
	archiveAfter       func()
	archiveResultError error
	listPageSize       int
	listCalls          int
	listOptions        []codex.ThreadListOptions
	emptyNextCursor    bool
	ignoreListCwd      bool
	lostStart          bool
	lostFork           bool
	hideThreads        bool
	hideLoadedThreads  bool
	nameFailure        bool
	idleError          error
	idleErrors         map[string]error
	idleChecks         []string
	archiveIdleAfter   func(string)
	verifyError        error
	verified           []string
	activeTurn         string
	interrupts         []string
	turnChecks         int
	busyChecks         int
	archives           []string
	sendEntered        chan struct{}
	releaseSend        chan struct{}
}

func (client *testClient) ForkAcceptedBoundSource(ctx context.Context, proof workspacecodex.AcceptedBoundFork, environment map[string]string, settings codex.ThreadSettings) (string, error) {
	client.boundForks = append(client.boundForks, proof)
	return client.ForkThread(ctx, proof.SourceThreadID, filepath.Join(proof.SourceKey.Workspace, "work", proof.DestinationSlug), environment, settings)
}

func (client *testClient) ListQueue(context.Context, string) ([]codex.QueueEntry, error) {
	return nil, nil
}

func (client *testClient) OriginalSendOptions(string, string, string, string) (codex.TurnOptions, bool, error) {
	return codex.TurnOptions{}, false, nil
}

func (client *testClient) ReconcileSendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, bool, error) {
	return codex.SendReceipt{}, false, nil
}

func (client *testClient) CreateProject(_ context.Context, name, key string) (codex.ProjectMetadata, error) {
	if client.projectEntered != nil {
		select {
		case client.projectEntered <- struct{}{}:
		default:
		}
		<-client.releaseProject
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.projectCreates++
	if client.projects == nil {
		client.projects = make(map[string]codex.ProjectMetadata)
	}
	project, ok := client.projects[key]
	if !ok {
		project = codex.ProjectMetadata{ID: fmt.Sprintf("00000000-0000-7000-8000-%012x", len(client.projects)+1), Name: name}
		client.projects[key] = project
	}
	if client.lostProjectCreate {
		client.lostProjectCreate = false
		return codex.ProjectMetadata{}, errors.New("lost project/create response")
	}
	return project, nil
}

func (client *testClient) ReadProject(_ context.Context, id string) (codex.ProjectMetadata, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.projectReadError != nil {
		return codex.ProjectMetadata{}, client.projectReadError
	}
	for _, project := range client.projects {
		if project.ID == id {
			return project, nil
		}
	}
	return codex.ProjectMetadata{}, &codex.ProjectNotFoundError{ProjectID: id}
}

func (client *testClient) StartThreadWithSettings(_ context.Context, cwd string, _ map[string]string, settings codex.ThreadSettings) (string, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.next++
	client.starts = append(client.starts, settings)
	id := fmt.Sprintf("thread-%d", client.next)
	thread := codex.ThreadMetadata{ID: id, Cwd: cwd, ProjectID: &settings.ProjectID, Model: settings.Model, ReasoningEffort: settings.ReasoningEffort}
	if settings.Daybreak != "" {
		on := settings.Daybreak == "on"
		thread.DaybreakEnabled = &on
	}
	client.threads = append(client.threads, thread)
	if client.lostStart {
		return "", errors.New("lost response")
	}
	return id, nil
}
func (client *testClient) ListThreads(_ context.Context, options codex.ThreadListOptions) ([]codex.ThreadMetadata, *string, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.listCalls++
	options.SourceKinds = append([]string(nil), options.SourceKinds...)
	client.listOptions = append(client.listOptions, options)
	if client.hideThreads {
		return nil, nil, nil
	}
	var found []codex.ThreadMetadata
	for _, thread := range client.threads {
		if !client.ignoreListCwd && options.Cwd != "" && thread.Cwd != options.Cwd {
			continue
		}
		if options.ProjectID != "" && (thread.ProjectID == nil || *thread.ProjectID != options.ProjectID) {
			continue
		}
		if options.Archived != nil && client.archived[thread.ID] != *options.Archived {
			continue
		}
		found = append(found, thread)
	}
	if client.listPageSize > 0 {
		start := 0
		if options.Cursor != "" {
			var err error
			start, err = strconv.Atoi(options.Cursor)
			if err != nil || start < 0 || start > len(found) {
				return nil, nil, errors.New("invalid test cursor")
			}
		}
		end := min(start+client.listPageSize, len(found))
		if end < len(found) {
			if client.emptyNextCursor {
				empty := ""
				return found[start:end], &empty, nil
			}
			next := strconv.Itoa(end)
			return found[start:end], &next, nil
		}
		return found[start:end], nil, nil
	}
	return found, nil, nil
}
func (client *testClient) ReadThreadMetadata(_ context.Context, threadID string, _ bool) (codex.ThreadMetadata, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.readError != nil {
		return codex.ThreadMetadata{}, client.readError
	}
	for _, thread := range client.threads {
		if thread.ID == threadID {
			return thread, nil
		}
	}
	return codex.ThreadMetadata{}, &codex.ThreadNotFoundError{ThreadID: threadID}
}
func (client *testClient) LoadedThreadIDs(_ context.Context) ([]string, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	ids := []string{}
	if client.hideLoadedThreads {
		return ids, nil
	}
	for _, thread := range client.threads {
		if !client.archived[thread.ID] {
			ids = append(ids, thread.ID)
		}
	}
	return ids, nil
}
func (client *testClient) ProveArchivedThread(_ context.Context, threadID, cwd, projectID string) (workspacecodex.ArchiveState, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.readError != nil {
		return workspacecodex.ArchiveUnknown, client.readError
	}
	for _, thread := range client.threads {
		if thread.ID != threadID {
			continue
		}
		if thread.Cwd != cwd || projectID != "" && (thread.ProjectID == nil || *thread.ProjectID != projectID) {
			return workspacecodex.ArchiveUnknown, errors.New("archived member identity changed")
		}
		if client.archived[threadID] {
			return workspacecodex.ArchiveArchived, nil
		}
		if client.freshThreads[threadID] {
			return workspacecodex.ArchiveFresh, nil
		}
		return workspacecodex.ArchiveActive, nil
	}
	return workspacecodex.ArchiveUnknown, &codex.ThreadNotFoundError{ThreadID: threadID}
}
func (client *testClient) ProveMaterializedActiveThread(_ context.Context, threadID, cwd string) (workspacecodex.ArchiveState, error) {
	for _, thread := range client.threads {
		if thread.ID == threadID && thread.Cwd == cwd && !client.archived[threadID] && !client.unmaterialized[threadID] {
			return workspacecodex.ArchiveActive, nil
		}
	}
	return workspacecodex.ArchiveUnknown, errors.New("legacy retained member is not materialized")
}
func (client *testClient) ProveArchivedRootThread(ctx context.Context, id, cwd string) (workspacecodex.ArchiveState, error) {
	metadata, err := client.ReadThreadMetadata(ctx, id, true)
	if err != nil {
		return workspacecodex.ArchiveUnknown, err
	}
	if metadata.Source != "vscode" {
		return workspacecodex.ArchiveUnknown, errors.New("wrong root source")
	}
	return client.ProveArchivedThread(ctx, id, cwd, "")
}
func (client *testClient) RequireRootArchiveReady(ctx context.Context, threadID, cwd string) (workspacecodex.ArchiveState, error) {
	state, err := client.ProveArchivedThread(ctx, threadID, cwd, "")
	if err != nil {
		return workspacecodex.ArchiveUnknown, err
	}
	metadata, err := client.ReadThreadMetadata(ctx, threadID, false)
	if err != nil || metadata.Source != "vscode" {
		return workspacecodex.ArchiveUnknown, errors.New("wrong root source")
	}
	if err := client.RequireSubmissionAttemptsResolved(ctx, threadID); err != nil {
		return workspacecodex.ArchiveUnknown, err
	}
	if err := client.RequireArchiveThreadIdle(ctx, threadID, cwd, state); err != nil {
		return workspacecodex.ArchiveUnknown, err
	}
	return state, nil
}
func (client *testClient) RequireArchiveThreadIdle(ctx context.Context, threadID, cwd string, _ workspacecodex.ArchiveState) error {
	if err := client.RequireThreadIdle(ctx, threadID, cwd); err != nil {
		return err
	}
	if err := client.RequireSubmissionAttemptsResolved(ctx, threadID); err != nil {
		return err
	}
	if client.archiveIdleAfter != nil {
		client.archiveIdleAfter(threadID)
	}
	return nil
}
func (client *testClient) ResumeThreadWithSettings(_ context.Context, thread, _ string, _ map[string]string, settings codex.ThreadSettings) (string, error) {
	client.resumes = append(client.resumes, settings)
	return thread, nil
}
func (client *testClient) ForkThread(_ context.Context, source, cwd string, environment map[string]string, settings codex.ThreadSettings) (string, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.next++
	client.forkEnvs = append(client.forkEnvs, environment)
	client.forkSettings = append(client.forkSettings, settings)
	id := fmt.Sprintf("thread-%d", client.next)
	client.threads = append(client.threads, codex.ThreadMetadata{ID: id, Cwd: cwd, ForkedFromID: source})
	if client.lostFork {
		return "", errors.New("lost response")
	}
	return id, nil
}
func (client *testClient) ArchiveThread(_ context.Context, thread string) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.archived[thread] {
		return errors.New("thread is already archived")
	}
	if client.archived == nil {
		client.archived = make(map[string]bool)
	}
	client.archived[thread] = true
	client.archives = append(client.archives, thread)
	if client.archiveAfter != nil {
		client.archiveAfter()
	}
	return client.archiveResultError
}
func (client *testClient) RequireThreadIdle(_ context.Context, thread, cwd string) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.idleChecks = append(client.idleChecks, thread+":"+cwd)
	if err := client.idleErrors[thread]; err != nil {
		return err
	}
	return client.idleError
}
func (client *testClient) RequireSubmissionAttemptsResolved(_ context.Context, thread string) error {
	client.attemptChecks = append(client.attemptChecks, thread)
	if client.unresolvedAttempts[thread] {
		return errors.New("unresolved message attempt")
	}
	return nil
}
func (client *testClient) VerifyThread(_ context.Context, thread, cwd string) error {
	client.verified = append(client.verified, thread+":"+cwd)
	return client.verifyError
}
func (client *testClient) ActiveTurnID(_ context.Context, _ string) (string, error) {
	return client.activeTurn, nil
}
func (client *testClient) Interrupt(_ context.Context, thread string) error {
	client.interrupts = append(client.interrupts, thread)
	client.activeTurn = ""
	return nil
}
func (client *testClient) RequireThreadTurnsIdle(_ context.Context, _ string) error {
	client.turnChecks++
	if client.busyChecks > 0 {
		client.busyChecks--
		return errors.New("turn still active")
	}
	return nil
}
func (client *testClient) UnarchiveThread(context.Context, string) (codex.ThreadMetadata, error) {
	return codex.ThreadMetadata{}, nil
}
func (client *testClient) SetName(context.Context, string, string) error {
	if client.nameFailure {
		client.nameFailure = false
		return errors.New("temporary name failure")
	}
	return nil
}
func (client *testClient) HeadlessThreadMaterialized(_ context.Context, thread, _, _ string) (bool, error) {
	if client.disappearOnCheck != nil {
		if client.materializedChecks == nil {
			client.materializedChecks = make(map[string]int)
		}
		client.materializedChecks[thread]++
		if at := client.disappearOnCheck[thread]; at > 0 && client.materializedChecks[thread] >= at {
			return false, nil
		}
	}
	for _, item := range client.threads {
		if item.ID == thread {
			return !client.unmaterialized[thread], nil
		}
	}
	return false, errors.New("thread not found")
}
func (client *testClient) ForkedHeadlessThreadMaterialized(_ context.Context, thread, _, source string) (bool, error) {
	client.forkChecks = append(client.forkChecks, thread+":"+source)
	return !client.unmaterialized[thread], nil
}
func (client *testClient) BootstrapHeadlessThread(_ context.Context, thread, _, _, marker string) error {
	if client.beforeBootstrap != nil {
		if err := client.beforeBootstrap(thread); err != nil {
			return err
		}
	}
	client.bootstrapCalls = append(client.bootstrapCalls, thread+":"+marker)
	if client.bootstrapError != nil {
		return client.bootstrapError
	}
	delete(client.unmaterialized, thread)
	return nil
}
func (client *testClient) ResumeRegisteredCreatingThread(ctx context.Context, proof workspacecodex.CreatingMemberResume, environment map[string]string, settings codex.ThreadSettings) (string, error) {
	client.creatingResumes = append(client.creatingResumes, proof)
	return client.ResumeThreadWithSettings(ctx, proof.Key.OriginalThreadID, filepath.Join(proof.Key.Workspace, "work", proof.Key.Slug), environment, settings)
}
func (client *testClient) BootstrapForkedHeadlessThread(ctx context.Context, thread, cwd, source, marker string) error {
	return client.BootstrapHeadlessThread(ctx, thread, cwd, source, marker)
}
func (client *testClient) VerifyHeadlessBootstrap(_ context.Context, thread, _, _, _ string) error {
	if client.unmaterialized[thread] {
		return errors.New("bootstrap marker is absent")
	}
	return nil
}
func (client *testClient) VerifyForkedHeadlessBootstrap(ctx context.Context, thread, cwd, source, marker string) error {
	client.forkChecks = append(client.forkChecks, thread+":"+source)
	return client.VerifyHeadlessBootstrap(ctx, thread, cwd, source, marker)
}
func (client *testClient) DeleteFreshHeadlessThread(_ context.Context, thread, _, _ string) error {
	if client.deleteError != nil {
		return client.deleteError
	}
	if !client.unmaterialized[thread] {
		return errors.New("thread has materialized history")
	}
	for index, item := range client.threads {
		if item.ID == thread {
			client.deleted = append(client.deleted, thread)
			client.threads = append(client.threads[:index], client.threads[index+1:]...)
			delete(client.unmaterialized, thread)
			if client.deleteResponseLost {
				return errors.New("lost thread/delete response")
			}
			return nil
		}
	}
	return &codex.ThreadNotFoundError{ThreadID: thread}
}
func (client *testClient) SendWithOptions(_ context.Context, thread, text, messageID string, _ string, options codex.TurnOptions) (codex.SendReceipt, error) {
	if client.sendEntered != nil {
		close(client.sendEntered)
		<-client.releaseSend
	}
	// This mutex protects recording only, never the serialization handshake.
	client.mu.Lock()
	defer client.mu.Unlock()
	client.sends = append(client.sends, thread+"\n"+text)
	client.messageIDs = append(client.messageIDs, messageID)
	client.options = append(client.options, options)
	client.ledgerEvents = append(client.ledgerEvents, "send")
	return codex.SendReceipt{TurnID: "turn"}, nil
}

func (client *testClient) CompactAcceptedSendOptions(prefix string) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.compactPrefixes = append(client.compactPrefixes, prefix)
	client.ledgerEvents = append(client.ledgerEvents, "compact")
	return client.compactError
}

func (client *testClient) QuiesceExplicitArchive(_ context.Context, thread, _ string) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.ledgerEvents = append(client.ledgerEvents, "preserve:"+thread)
	client.interrupts = append(client.interrupts, thread)
	client.activeTurn = ""
	return nil
}
func (client *testClient) QuiesceHistoricalArchive(ctx context.Context, thread, cwd string) error {
	return client.QuiesceExplicitArchive(ctx, thread, cwd)
}
func (client *testClient) QuiesceNativeDescendants(_ context.Context, thread, _ string) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.ledgerEvents = append(client.ledgerEvents, "descendants:"+thread)
	return nil
}

func (client *testClient) ClearRetiredThreadAttempts(threadID string) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.clearedThreads = append(client.clearedThreads, threadID)
	client.ledgerEvents = append(client.ledgerEvents, "clear")
	return client.clearError
}

func TestStoreUpdateRejectsOversizeForkSnapshotWithoutLosingRoster(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	makeSnapshot := func(target int) *ForkSourceSnapshot {
		snapshot := &ForkSourceSnapshot{Workspace: workspace, Slug: "source", RootThreadID: "root-source",
			Revision: 1, Digest: strings.Repeat("a", 64), Members: make([]ForkSourceMember, 70)}
		for i := range snapshot.Members {
			snapshot.Members[i] = ForkSourceMember{Address: fmt.Sprintf("analyst%d", i), Role: "analyst",
				Index: uint64(i), Thread: fmt.Sprintf("thread-%d", i), Model: "model", Effort: "high",
				Behavior: "general", Purpose: "general", Instructions: strings.Repeat("x", 4096),
				Access: "read_only", State: "ready"}
		}
		now := time.Now().UTC()
		candidate := Roster{Schema: schema, Workspace: workspace, Slug: "target", RootThreadID: "root-target",
			Revision: 2, CreatedAt: now, UpdatedAt: now, ForkSource: snapshot, Members: []Member{}}
		encoded, err := json.MarshalIndent(candidate, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		trim := len(encoded) + 1 - target
		if trim <= 0 {
			t.Fatal("fork snapshot fixture did not reach the roster size boundary")
		}
		for i := range snapshot.Members {
			available := len(snapshot.Members[i].Instructions) - 1
			if available > trim {
				available = trim
			}
			snapshot.Members[i].Instructions = snapshot.Members[i].Instructions[:len(snapshot.Members[i].Instructions)-available]
			trim -= available
			if trim == 0 {
				break
			}
		}
		if trim != 0 {
			t.Fatalf("fork snapshot fixture could not reach %d bytes", target)
		}
		return snapshot
	}
	_, err = store.Update(context.Background(), "target", "root-target", true, func(roster *Roster) error {
		roster.Members = []Member{}
		roster.ForkSource = makeSnapshot(maxRosterBytes - 128)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(store.path("target"))
	if err != nil || before.Size() > maxRosterBytes || before.Size() < maxRosterBytes-256 {
		t.Fatalf("near-boundary roster size = %v, %v", before, err)
	}
	_, err = store.Update(context.Background(), "target", "root-target", false, func(roster *Roster) error {
		roster.ForkSource = makeSnapshot(maxRosterBytes + 128)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds 256 KiB") {
		t.Fatalf("oversize fork snapshot update = %v", err)
	}
	after, err := os.Stat(store.path("target"))
	if err != nil || after.Size() != before.Size() {
		t.Fatalf("rejected update changed roster file: before %v, after %v, error %v", before, after, err)
	}
	if _, err := store.Load("target", "root-target"); err != nil {
		t.Fatalf("rejected update left unreadable roster: %v", err)
	}
}

func TestRosterRejectsMemberThreadSharedWithRootOrAnotherMember(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	roster := Roster{Schema: schema, Workspace: workspace, Slug: "one", RootThreadID: "root-one",
		Revision: 1, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		Members: []Member{
			{Address: "architect0", Role: "architect", Thread: "thread-one", State: "ready", AddedAt: time.Now().UTC()},
			{Address: "reviewer0", Role: "reviewer", Thread: "thread-two", State: "ready", AddedAt: time.Now().UTC()},
		},
	}
	if err := roster.Validate(workspace, "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	roster.Members[1].Thread = "root-one"
	if err := roster.Validate(workspace, "one", "root-one"); err == nil || !strings.Contains(err.Error(), "root thread") {
		t.Fatalf("root thread collision = %v", err)
	}
	roster.Members[1].Thread = "thread-one"
	if err := roster.Validate(workspace, "one", "root-one"); err == nil || !strings.Contains(err.Error(), "duplicate member thread") {
		t.Fatalf("member thread collision = %v", err)
	}
}

func TestAddSkipsAddressUsedByAnotherRoleEvenWhenRemoved(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	_, err = store.Update(context.Background(), "one", "root-one", true, func(roster *Roster) error {
		for i := 0; i < 10; i++ {
			roster.Members = append(roster.Members, Member{Address: fmt.Sprintf("analyst%d", i), Role: "analyst",
				Index: uint64(i), Behavior: "general", Purpose: "general", Instructions: "Analyze.",
				Access: "read_only", State: "removed", AddedAt: now})
		}
		roster.Members = append(roster.Members, Member{Address: "analyst10", Role: "analyst1", Index: 0,
			Behavior: "general", Purpose: "general", Instructions: "Analyze.", Access: "read_only",
			State: "removed", AddedAt: now})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog := &agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"custom": {Roles: map[string]agentteams.Role{
			"analyst":  {Behavior: "general", Purpose: "general", Instructions: "Analyze.", Access: "read_only"},
			"analyst1": {Behavior: "general", Purpose: "general", Instructions: "Analyze.", Access: "read_only"},
		}},
	}}
	service := Service{Store: store, Client: &testClient{}, Workspace: workspace, Catalog: catalog}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"analyst", "model", "high")
	if err != nil || member.Address != "analyst11" || member.Index != 11 {
		t.Fatalf("member after cross-role collision = %#v, %v", member, err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || len(roster.Members) != 12 || roster.Members[10].Address != "analyst10" ||
		roster.Members[11].Address != "analyst11" {
		t.Fatalf("retained cross-role addresses = %#v, %v", roster, err)
	}
}

func TestAddResolvesRolePairBeforeCreatingMember(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	development := "development"
	catalog := &agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1),
		DefaultDevelopmentTeam: &development, DefaultTeam: "general", Teams: map[string]agentteams.Team{
			"development": {Roles: map[string]agentteams.Role{"implementer": {
				Model: "development-model", Effort: "high", Behavior: "implementer", Access: "workspace_write",
			}}},
			"general": {Roles: map[string]agentteams.Role{"implementer": {
				Model: "general-model", Effort: "low", Behavior: "implementer", Access: "workspace_write",
			}}},
		}}
	validated := 0
	service := Service{Store: store, Client: &testClient{}, Workspace: workspace, Catalog: catalog,
		ValidateSettings: func(_ context.Context, settings codex.ThreadSettings) error {
			validated++
			if settings.Model != "development-model" || settings.ReasoningEffort != "high" {
				return errors.New("wrong role pair")
			}
			return nil
		}}
	role, err := ResolveRole(catalog, "", "implementer", false)
	if err != nil || role.Source != development || role.Model != "development-model" {
		t.Fatalf("role = %#v, %v", role, err)
	}
	for _, pair := range [][2]string{{"development-model", ""}, {"", "high"}} {
		if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
			"implementer", pair[0], pair[1]); err == nil {
			t.Fatalf("partial pair %#v accepted", pair)
		}
	}
	if _, err := store.Load("one", "root-one"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial pair wrote roster: %v", err)
	}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"implementer", "", "")
	if err != nil || member.Model != "development-model" || member.Effort != "high" || validated != 1 {
		t.Fatalf("default member = %#v, validated = %d, error = %v", member, validated, err)
	}
	stored, err := store.Load("one", "root-one")
	if err != nil || stored.Members[0].Model != member.Model || stored.Members[0].Effort != member.Effort {
		t.Fatalf("saved role pair = %#v, %v", stored, err)
	}
}

func TestRoleFallbackRejectsModelDisagreement(t *testing.T) {
	catalog := &agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"one": {Roles: map[string]agentteams.Role{"analyst": {Model: "first", Effort: "high", Behavior: "general", Purpose: "general", Instructions: "Analyze.", Access: "read_only"}}},
		"two": {Roles: map[string]agentteams.Role{"analyst": {Model: "second", Effort: "high", Behavior: "general", Purpose: "general", Instructions: "Analyze.", Access: "read_only"}}},
	}}
	_, err := ResolveRole(catalog, "", "analyst", false)
	if err == nil || !strings.Contains(err.Error(), "conflicting catalog policies") {
		t.Fatalf("role conflict = %v", err)
	}
}

func TestAssignmentUsesConfiguredMemberSettings(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-5.6-sol", "xhigh"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Assign(context.Background(), "one", "root-one", "lead", "implementer0", "work", "", "", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if len(client.options) != 1 || client.options[0].Model != "gpt-5.6-sol" || client.options[0].ReasoningEffort != "xhigh" {
		t.Fatalf("assignment settings = %#v", client.options)
	}
	bound := client.options[0].ThreadPolicy
	if client.starts[0].Policy.Sandbox != "workspace-write" || client.starts[0].Policy.MCPServer != nil ||
		bound.Sandbox != client.starts[0].Policy.Sandbox || bound.DeveloperInstructions != client.starts[0].Policy.DeveloperInstructions ||
		bound.MCPServer != nil {
		t.Fatalf("member report policy = starts %#v, assignment %#v", client.starts, client.options)
	}
	if len(client.sends) != 1 || !strings.Contains(client.sends[0], "report_to_lead") ||
		!strings.Contains(client.sends[0], "new message_id for each message") || strings.Contains(client.sends[0], "dev-session team assign") {
		t.Fatalf("assignment report instruction = %#v", client.sends)
	}
}

// Uses the real copied-package dispatcher, request lock, state writer and
// authority primitive. Native creation/bootstrap/name and the unchanged catalog
// subprocess are doubled; the real paired binding codec validates its state.
func TestBoundMemberRegistrationComposition(t *testing.T) {
	for _, fault := range []string{"none", "worker-default", "lost-ack", "state-before-authority", "stale-roster", "changed-proof", "wrong-package", "capability-off", "committing-fence", "missing-resume-owner"} {
		t.Run(fault, func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			statePath, authorityPath := boundReportingFixture(t, store)
			for _, name := range []string{"repos", "worktrees"} {
				if err := os.MkdirAll(filepath.Join(store.workspace, name), 0700); err != nil {
					t.Fatal(err)
				}
			}
			_, err = store.Update(context.Background(), "bound", "origin-root", false, func(r *Roster) error {
				r.Members = append(r.Members, Member{Address: "implementer1", Role: "implementer", Index: 1, Thread: "known-member", State: "creating", CreateAttempted: true, ProjectID: "22222222-2222-2222-2222-222222222222", AddedAt: time.Now().UTC(), Behavior: "implementer", Access: "workspace_write"})
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			stateBytes, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			var original codexproviders.State
			if err := json.Unmarshal(stateBytes, &original); err != nil {
				t.Fatal(err)
			}
			if fault == "worker-default" {
				original.Schema = 4
				original.Workers = map[string]codexproviders.WorkerSelection{}
				binding := original.Bindings["bound"]
				lead := binding.Conversations["origin-root"]
				lead.Provider = "pool"
				binding.Conversations["origin-root"] = lead
				original.Bindings["bound"] = binding
				key := codexproviders.BindingKey{Workspace: store.workspace, Slug: "bound", Incarnation: binding.Incarnation, RootThreadID: "origin-root", Member: "lead", OriginalThreadID: "origin-root"}
				original.Workers[codexproviders.WorkerSelectionID(key)] = codexproviders.WorkerSelection{Key: key, Provider: "pool"}
				data, _ := json.Marshal(original)
				if err := os.WriteFile(statePath, data, 0600); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(store.workspace, "work", "bound", "portal.yml")
				data, _ = os.ReadFile(path)
				text := strings.Replace(string(data), "schema: 6", "schema: 7", 1)
				text = strings.Replace(text, "binding_schema: 3", "binding_schema: 4", 1)
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
				data, _ = os.ReadFile(authorityPath)
				var a session.RuntimeAuthority
				json.Unmarshal(data, &a)
				a.Schema = 4
				data, _ = json.Marshal(a)
				if err := os.WriteFile(authorityPath, data, 0600); err != nil {
					t.Fatal(err)
				}
				data = []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"},{"id":"pool","label":"Pool","kind":"codex-lb","baseURL":"https://pool.invalid/v1","tokenFile":"/private/token"}]}`)
				if err := os.WriteFile(os.Getenv("DEV_WORKSPACES_CODEX_PROVIDERS"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "committing-fence" {
				original.Operation = &codexproviders.Operation{ID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Target: "openai", CatalogDigest: strings.Repeat("d", 64), Strategy: "fork-v1", Phase: "applying", Stage: "committing", Sessions: []string{"other"}, Roots: map[string]string{"other": "other-root"}, Blockers: []string{}, CreatedAt: "2026-11-25T00:00:00Z", UpdatedAt: "2026-11-25T00:00:00Z"}
				b, _ := json.Marshal(original)
				if err := os.WriteFile(statePath, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			pkg := filepath.Join(t.TempDir(), "package")
			for _, dir := range []string{"bin", "libexec", "share/workspace-portal", "portal/internal/session"} {
				if err := os.MkdirAll(filepath.Join(pkg, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			repository, err := filepath.Abs("../../..")
			if err != nil {
				t.Fatal(err)
			}
			files, err := filepath.Glob(filepath.Join(repository, "libexec", "*.rb"))
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, filepath.Join(repository, "libexec/workspace-host"), filepath.Join(repository, "libexec/dev-session"))
			for _, file := range files {
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pkg, "libexec", filepath.Base(file)), b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			b, err := os.ReadFile(filepath.Join(repository, "portal/internal/session/runtime-contract.json"))
			if err != nil {
				t.Fatal(err)
			}
			var contract map[string]any
			if err := json.Unmarshal(b, &contract); err != nil {
				t.Fatal(err)
			}
			if fault == "capability-off" {
				delete(contract, "codexProviderBindingStateSchema")
				delete(contract, "codexProviderForkTransitionPolicy")
				delete(contract, "codexRuntimeAuthoritySchema")
			} else {
				contract["codexProviderBindingStateSchema"] = 4
				contract["codexProviderForkTransitionPolicy"] = 2
				contract["codexRuntimeAuthoritySchema"] = 4
			}
			b, _ = json.Marshal(contract)
			if err := os.WriteFile(filepath.Join(pkg, "share/workspace-portal/runtime-contract.json"), b, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pkg, "portal/internal/session/runtime-contract.json"), b, 0600); err != nil {
				t.Fatal(err)
			}
			ruby, err := exec.LookPath("ruby")
			if err != nil {
				t.Fatal(err)
			}
			script := `$PROGRAM_NAME='member-registration-fixture'
STDERR.reopen(ENV.fetch('MEMBER_TEST_ERRORS'),'a');STDERR.sync=true
load File.expand_path('../libexec/workspace-host',__dir__)
class MemberRegistrationHost < DevWorkspaceHost::Host
 private
 def provider_catalog
  bytes=File.binread(ENV.fetch('DEV_WORKSPACES_CODEX_PROVIDERS'))
  {'digest'=>Digest::SHA256.hexdigest(bytes),'catalog'=>JSON.parse(bytes)}
 end
 def provider_bind_member(entry,args)
  JSON.parse(ENV.fetch('MEMBER_TEST_LOCKS')).each { |path| File.open(path,File::RDWR) { |f| raise 'creation lock escaped' if f.flock(File::LOCK_EX|File::LOCK_NB) } }
  if ENV['MEMBER_TEST_FAULT']=='stale-roster'
   proof=JSON.parse(@input.string);path=File.join(@state,'codex-teams',File.basename(entry['root'])+'-'+Digest::SHA256.hexdigest(entry['root'])[0,16],args[0]+'.json');File.open(path,'a') { |f| f.puts ' ' }
  elsif ENV['MEMBER_TEST_FAULT']=='changed-proof'
   @input=StringIO.new(@input.string+' ')
  end
  super
  exit! 23 if ENV['MEMBER_TEST_FAULT']=='lost-ack' && !File.exist?(ENV.fetch('MEMBER_TEST_ONCE')) && File.write(ENV.fetch('MEMBER_TEST_ONCE'),'lost')
 end
 def atomic_private_file(path,data)
  super
  if ENV['MEMBER_TEST_FAULT']=='state-before-authority' && path.end_with?('/state.json') && !File.exist?(ENV.fetch('MEMBER_TEST_ONCE'))
   File.write(ENV.fetch('MEMBER_TEST_ONCE'),'state');raise DevWorkspaceHost::Error,'injected state-before-authority interruption'
  end
 end
end
require 'stringio'
h=MemberRegistrationHost.new(input:StringIO.new(STDIN.read),err:File.open(ENV.fetch('MEMBER_TEST_ERRORS'),'a'))
r=h.send(:registry);name=ARGV[2];root=ENV.fetch('MEMBER_TEST_ROOT');r.register(name:name,root:root,hostname:'fixture.example.test',aliases:[],replace:false) unless r.find(name)
exit h.run('workspace-host',ARGV)
`
			host := filepath.Join(pkg, "bin/workspace-host")
			if err := os.WriteFile(host, []byte("#!"+ruby+"\n"+script), 0700); err != nil {
				t.Fatal(err)
			}
			profile := filepath.Join(t.TempDir(), "profile")
			if err := os.Symlink(pkg, profile); err != nil {
				t.Fatal(err)
			}
			locks, _ := json.Marshal([]string{filepath.Join(filepath.Dir(authorityPath), "bound.lock"), store.operationLockPath("bound")})
			t.Setenv("MEMBER_TEST_LOCKS", string(locks))
			t.Setenv("MEMBER_TEST_ROOT", store.workspace)
			t.Setenv("MEMBER_TEST_FAULT", fault)
			t.Setenv("MEMBER_TEST_ONCE", filepath.Join(t.TempDir(), "once"))
			errorPath := filepath.Join(t.TempDir(), "host-errors")
			t.Setenv("MEMBER_TEST_ERRORS", errorPath)
			t.Setenv("DEV_WORKSPACES_CONFIG", filepath.Join(t.TempDir(), "registry.json"))
			t.Setenv("DEV_WORKSPACES_RUNTIME_DIR", filepath.Dir(filepath.Dir(original.Socket)))
			if fault == "wrong-package" {
				old := filepath.Join(t.TempDir(), "wrong")
				if err := os.MkdirAll(old, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(profile); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(old, profile); err != nil {
					t.Fatal(err)
				}
			}
			client := &testClient{threads: []codex.ThreadMetadata{{ID: "known-member"}}, unmaterialized: map[string]bool{"known-member": true}}
			client.beforeBootstrap = func(thread string) error {
				raw, e := os.ReadFile(statePath)
				if e != nil {
					return e
				}
				var state codexproviders.State
				if e = json.Unmarshal(raw, &state); e != nil {
					return e
				}
				authority, e := session.LoadRuntimeAuthority(filepath.Dir(authorityPath), "bound", store.workspace)
				if e != nil {
					return e
				}
				if state.Bindings["bound"].Conversations[thread].ThreadID != thread || authority.CodexBindingRevision != state.Bindings["bound"].Revision {
					return errors.New("bootstrap preceded durable registration")
				}
				if _, e := store.ResolveConversation("bound", "origin-root", "implementer1", thread); e == nil {
					return errors.New("creating member obtained send authority")
				}
				if _, e := store.ResolveReporter(thread); e == nil {
					return errors.New("creating member obtained reporting authority")
				}
				return nil
			}
			service := Service{Store: store, Client: client, Workspace: store.workspace, HostProfile: profile}
			if fault == "missing-resume-owner" {
				service.Client = struct{ Client }{client}
			}
			run := func() error {
				lock, e := session.LockRuntimeShared(filepath.Dir(authorityPath), "bound")
				if e != nil {
					return e
				}
				defer lock.Close()
				_, e = service.RetryCreating(context.Background(), "bound", "origin-root", filepath.Join(store.workspace, "work", "bound"), nil, "implementer1")
				return e
			}
			err = run()
			if err != nil {
				if b, e := os.ReadFile(errorPath); e == nil {
					t.Log(string(b))
				}
			}
			recoverable := fault == "lost-ack" || fault == "state-before-authority"
			if fault != "none" && fault != "worker-default" {
				if err == nil || len(client.bootstrapCalls) != 0 {
					t.Fatalf("fault dispatched bootstrap: %v %#v", err, client.bootstrapCalls)
				}
				roster, e := store.Load("bound", "origin-root")
				if e != nil {
					t.Fatal(e)
				}
				if roster.Members[1].Thread != "known-member" || roster.Members[1].BootstrapAttempted || len(client.deleted) != 0 || len(client.starts) != 0 {
					t.Fatal("registration fault changed known creation", roster, client)
				}
				if !recoverable {
					return
				}
				if err = run(); err != nil {
					t.Fatal("same known registration did not recover", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			after, e := os.ReadFile(statePath)
			if e != nil {
				t.Fatal(e)
			}
			var state codexproviders.State
			if e = json.Unmarshal(after, &state); e != nil {
				t.Fatal(e)
			}
			if state.BindingRevision != 3 || state.Bindings["bound"].Revision != 3 || !reflect.DeepEqual(state.Sessions, original.Sessions) || state.Active != original.Active || !reflect.DeepEqual(state.Bindings["bound"].Conversations["origin-root"], original.Bindings["bound"].Conversations["origin-root"]) {
				t.Fatal("registration changed selection/root or incremented twice", state)
			}
			roster, e := store.Load("bound", "origin-root")
			if e != nil || roster.Members[1].State != "ready" || len(client.bootstrapCalls) != 1 || len(client.starts) != 0 || len(client.deleted) != 0 {
				t.Fatal("known creation ordering failed", roster, e, client)
			}
			if _, e = store.ResolveConversation("bound", "origin-root", "implementer1", "known-member"); e != nil {
				t.Fatal("ready registered member unavailable", e)
			}
			if fault == "worker-default" && (state.Bindings["bound"].Conversations["known-member"].Provider != "openai" || client.creatingResumes[0].Provider != "openai" || len(state.Workers) != 1) {
				t.Fatal("new worker inherited lead individual choice", state, client.creatingResumes)
			}
			if len(client.creatingResumes) != 1 || client.creatingResumes[0].RosterRevision != roster.Revision-1 || client.creatingResumes[0].ExpectedRevision != 3 || client.creatingResumes[0].Key.OriginalThreadID != "known-member" {
				t.Fatal("creating resume reused pre-bootstrap roster proof", client.creatingResumes, roster)
			}
		})
	}
}

// This narrow control enforces the selected client's distinct fresh/fork contracts.
// Other native calls keep the existing test client's behavior.
type memberOriginTestClient struct {
	*testClient
	cwd, project string
	parents      map[string]string
	checks       []string
	refuse       string
}

func (client *memberOriginTestClient) HeadlessThreadMaterialized(ctx context.Context, id, cwd, project string) (bool, error) {
	if id == "origin-member" || client.parents[id] != "" {
		client.checks = append(client.checks, "fresh:"+id)
		if id != "origin-member" || cwd != client.cwd || project != client.project {
			return false, errors.New("wrong fresh member origin")
		}
	}
	return client.testClient.HeadlessThreadMaterialized(ctx, id, cwd, project)
}

func (client *memberOriginTestClient) ForkedHeadlessThreadMaterialized(ctx context.Context, id, cwd, parent string) (bool, error) {
	if expected, ok := client.parents[id]; ok {
		client.checks = append(client.checks, "fork:"+id+":"+parent)
		if cwd != client.cwd || parent != expected || id == client.refuse {
			return false, errors.New("wrong or refused fork member origin")
		}
		return client.testClient.HeadlessThreadMaterialized(ctx, id, cwd, "")
	}
	return client.testClient.ForkedHeadlessThreadMaterialized(ctx, id, cwd, parent)
}

func TestBoundAssignmentRoutesCurrentTargetsWithoutChangingRoster(t *testing.T) {
	for _, hops := range []int{1, 2} {
		t.Run(fmt.Sprint(hops), func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			statePath, _ := boundLineageFixture(t, store, hops)
			if _, err := store.Update(context.Background(), "bound", "origin-root", false, func(r *Roster) error {
				r.Members[0].Model = "source-model"
				r.Members[0].Effort = "low"
				r.Members[0].Behavior = "general"
				r.Members[0].Purpose = "general"
				r.Members[0].Instructions = "Follow the assigned general task."
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			cwd := filepath.Join(store.workspace, "work", "bound")
			parent := "origin-member"
			if hops == 2 {
				parent = "middle-origin-member"
			}
			client := &memberOriginTestClient{testClient: &testClient{threads: []codex.ThreadMetadata{{ID: "current-member"}}}, cwd: cwd,
				project: "11111111-1111-1111-1111-111111111111", parents: map[string]string{"current-member": parent}}
			beforeRoster, _ := os.ReadFile(store.path("bound"))
			beforeProof, _ := os.ReadFile(statePath)
			service := Service{Store: store, Client: client, Workspace: store.workspace}
			if _, err := service.Assign(context.Background(), "bound", "origin-root", "lead", "implementer0", "new task", "", "", "0123456789abcdef0123456789abcdef"); err != nil {
				t.Fatal(err)
			}
			if len(client.sends) != 1 || !strings.HasPrefix(client.sends[0], "current-member\n") {
				t.Fatal("assignment used ancestor target", client.sends)
			}
			if !reflect.DeepEqual(client.checks, []string{"fork:current-member:" + parent}) || client.options[0].Model != "source-model" || client.options[0].ReasoningEffort != "low" {
				t.Fatal("wrong materialization or retained settings", client.checks, client.options)
			}
			afterRoster, _ := os.ReadFile(store.path("bound"))
			afterProof, _ := os.ReadFile(statePath)
			if !bytes.Equal(beforeRoster, afterRoster) || !bytes.Equal(beforeProof, afterProof) {
				t.Fatal("assignment changed roster or proof")
			}
			service.ExpectedReporterThread = "current-member"
			if _, err := service.Assign(context.Background(), "bound", "origin-root", "implementer0", "lead", "result", "", "", "1123456789abcdef0123456789abcdef"); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(client.sends[1], "current-root\n") {
				t.Fatal("report used ancestor lead", client.sends)
			}
			roster, err := store.Load("bound", "origin-root")
			if err != nil || roster.Members[0].Thread != "origin-member" {
				t.Fatal("routing changed original roster", roster, err)
			}
			if _, err := service.Configure(context.Background(), "bound", "origin-root", "implementer0", "retained-model", "high"); err != nil {
				t.Fatal(err)
			}
			if _, err := service.UpdateAccess(context.Background(), "bound", "origin-root", "implementer0", "read_only"); err != nil {
				t.Fatal(err)
			}
			if len(client.idleChecks) == 0 || client.idleChecks[len(client.idleChecks)-1] != "current-member:"+filepath.Join(store.workspace, "work", "bound") {
				t.Fatal("access check used ancestor", client.idleChecks)
			}
			roster, err = store.Load("bound", "origin-root")
			if err != nil || roster.Members[0].Thread != "origin-member" || roster.Members[0].Model != "retained-model" || roster.Members[0].Effort != "high" {
				t.Fatal("settings lost original member identity", roster, err)
			}
			service.ExpectedReporterThread = "origin-member"
			if _, err := service.Assign(context.Background(), "bound", "origin-root", "implementer0", "lead", "stale result", "", "", "2123456789abcdef0123456789abcdef"); err == nil {
				t.Fatal("ancestor caller sent report")
			}
			service.ExpectedReporterThread = ""
			client.threads = nil
			if _, err := service.Assign(context.Background(), "bound", "origin-root", "lead", "implementer0", "missing child", "", "", "3123456789abcdef0123456789abcdef"); err == nil {
				t.Fatal("missing current child entered replacement")
			}
			if client.projectCreates != 0 || len(client.starts) != 0 || len(client.deleted) != 0 || len(client.bootstrapCalls) != 0 || len(client.sends) != 2 {
				t.Fatal("known binding failure created/replayed native work", client)
			}

		})
	}
}

func TestBoundAssignmentRefusesUnprovedOrUnmaterializedOrigin(t *testing.T) {
	for _, fault := range []string{"missing-proof", "tampered-proof", "validator"} {
		t.Run(fault, func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			statePath, _ := boundLineageFixture(t, store, 2)
			proof := filepath.Join(filepath.Dir(statePath), "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb.snapshot.json.evidence")
			if fault == "missing-proof" {
				if err := os.Remove(proof); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "tampered-proof" {
				if err := os.WriteFile(proof, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			client := &memberOriginTestClient{testClient: &testClient{threads: []codex.ThreadMetadata{{ID: "current-member"}}}, cwd: filepath.Join(store.workspace, "work", "bound"), project: "11111111-1111-1111-1111-111111111111", parents: map[string]string{"current-member": "middle-origin-member"}, refuse: "current-member"}
			before, _ := os.ReadFile(store.path("bound"))
			proofBefore, _ := os.ReadFile(statePath)
			service := Service{Store: store, Client: client, Workspace: store.workspace}
			if _, err := service.Assign(context.Background(), "bound", "origin-root", "lead", "implementer0", "work", "", "", "0123456789abcdef0123456789abcdef"); err == nil {
				t.Fatal("unproved member sent")
			}
			after, _ := os.ReadFile(store.path("bound"))
			proofAfter, _ := os.ReadFile(statePath)
			if len(client.sends) != 0 || client.projectCreates != 0 || len(client.starts) != 0 || len(client.deleted) != 0 || len(client.bootstrapCalls) != 0 || !bytes.Equal(before, after) || !bytes.Equal(proofBefore, proofAfter) {
				t.Fatal("refusal changed retained work")
			}
			if fault == "validator" && !reflect.DeepEqual(client.checks, []string{"fork:current-member:middle-origin-member"}) {
				t.Fatal("wrong refusal boundary", client.checks)
			}
			if fault != "validator" && len(client.checks) != 0 {
				t.Fatal("validator reached without sealed proof", client.checks)
			}
		})
	}
}

func TestBoundRetainedMaterializationUsesEachImmediateOrigin(t *testing.T) {
	for _, fault := range []string{"none", "validator", "project", "no-authority"} {
		t.Run(fault, func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			statePath, authorityPath := boundLineageFixture(t, store, 2)
			cwd, project := filepath.Join(store.workspace, "work", "bound"), "11111111-1111-1111-1111-111111111111"
			base := &testClient{}
			for _, id := range []string{"current-root", "middle-origin-root", "origin-root", "current-member", "middle-origin-member", "origin-member"} {
				thread := codex.ThreadMetadata{ID: id, Cwd: cwd, Source: "vscode"}
				if strings.Contains(id, "member") {
					thread.Source = "appServer"
					thread.ProjectID = &project
				}
				base.threads = append(base.threads, thread)
			}
			client := &memberOriginTestClient{testClient: base, cwd: cwd, project: project, parents: map[string]string{"current-member": "middle-origin-member", "middle-origin-member": "origin-member"}}
			if fault == "validator" {
				client.refuse = "middle-origin-member"
			}
			if fault == "project" {
				base.threads[3].ProjectID = nil
			}
			if fault == "no-authority" {
				if err := os.Remove(authorityPath); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(store.path("bound"))
			proofBefore, _ := os.ReadFile(statePath)
			service := Service{Store: store, Client: client, Workspace: store.workspace}
			err = service.RequireArchiveIdentitiesAll(context.Background(), "bound", "origin-root")
			if fault == "none" || fault == "no-authority" {
				if err != nil {
					t.Fatal(err)
				}
				want := []string{"fork:current-member:middle-origin-member", "fork:middle-origin-member:origin-member", "fresh:origin-member"}
				if !reflect.DeepEqual(client.checks, want) {
					t.Fatal("wrong retained origins", client.checks)
				}
			} else if err == nil {
				t.Fatal("unproved retained origin accepted")
			}
			if fault == "no-authority" {
				if _, err := store.ResolveConversation("bound", "origin-root", "implementer0", "origin-member"); err == nil {
					t.Fatal("history granted execution authority")
				}
			}
			after, _ := os.ReadFile(store.path("bound"))
			proofAfter, _ := os.ReadFile(statePath)
			if !bytes.Equal(before, after) || !bytes.Equal(proofBefore, proofAfter) || len(base.sends) != 0 || len(base.starts) != 0 || len(base.archives) != 0 || len(base.deleted) != 0 || len(base.bootstrapCalls) != 0 {
				t.Fatal("retained proof mutated work")
			}
		})
	}
}

func TestAssignmentCompactsAcceptedTeamOptionsBeforeEachSend(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdef0123456789abcdef"
	client.compactError = errors.New("ledger unavailable")
	if _, err := service.Assign(context.Background(), "one", "root-one", "lead", "implementer0", "work", "", "", id); err == nil ||
		!strings.Contains(err.Error(), "compact accepted team assignments") {
		t.Fatalf("compaction failure = %v", err)
	}
	if len(client.sends) != 0 {
		t.Fatalf("assignment sent before compaction: %#v", client.sends)
	}
	client.compactError = nil
	for i := 0; i < 2; i++ {
		if _, err := service.Assign(context.Background(), "one", "root-one", "lead", "implementer0", "work", "", "", id); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(client.compactPrefixes, []string{"team:", "team:", "team:"}) ||
		!reflect.DeepEqual(client.ledgerEvents, []string{"compact", "compact", "send", "compact", "send"}) ||
		!reflect.DeepEqual(client.messageIDs, []string{id, id}) || !reflect.DeepEqual(client.options[0], client.options[1]) {
		t.Fatalf("retry order and identity: prefixes=%#v events=%#v IDs=%#v options=%#v",
			client.compactPrefixes, client.ledgerEvents, client.messageIDs, client.options)
	}
}

func TestUpdateAccessRetainsThreadAndRebindsNextTurn(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	before, err := store.Update(context.Background(), "one", "root-one", true, func(roster *Roster) error {
		roster.Members = append(roster.Members, Member{Address: "architect0", Role: "architect", Index: 0,
			Thread: "thread-1", Model: "gpt-6-sol", Effort: "xhigh", Behavior: "designer", Purpose: "design",
			Instructions: legacyBehaviorInstructions["designer"], Access: "read_only",
			PolicyCatalogDigest: strings.Repeat("a", 64), State: "ready",
			AddedAt: time.Now().UTC()})
		roster.Members = append(roster.Members, Member{Address: "reviewer0", Role: "reviewer", Index: 0,
			Thread: "thread-2", Model: "gpt-6-sol", Effort: "xhigh", Behavior: "reviewer", Purpose: "review",
			Instructions: legacyBehaviorInstructions["reviewer"], Access: "read_only", State: "ready",
			AddedAt: time.Now().UTC()})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateAccess(context.Background(), "one", "root-one", "reviewer0", "workspace_write"); err == nil ||
		!strings.Contains(err.Error(), "incompatible access") {
		t.Fatalf("reviewer write access = %v", err)
	}
	updated, err := service.UpdateAccess(context.Background(), "one", "root-one", "architect0", "workspace_write")
	if err != nil {
		t.Fatal(err)
	}
	member := updated.Members[0]
	if updated.Revision != before.Revision+1 || member.Thread != "thread-1" || member.Address != "architect0" ||
		member.Model != "gpt-6-sol" || member.Effort != "xhigh" || member.Access != "workspace_write" ||
		member.Instructions != legacyBehaviorInstructions["designer"] || member.PolicyCatalogDigest != "" ||
		updated.Members[1].Access != "read_only" {
		t.Fatalf("updated roster = %#v", updated)
	}
	if want := "thread-1:" + filepath.Join(workspace, "work", "one"); !reflect.DeepEqual(client.idleChecks, []string{want}) {
		t.Fatalf("idle checks = %#v, want %q", client.idleChecks, want)
	}
	if _, err := service.Assign(context.Background(), "one", "root-one", "lead", "architect0", "draft design", "", "", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if len(client.options) != 1 || client.options[0].ThreadPolicy.Sandbox != "workspace-write" ||
		!strings.Contains(client.options[0].ThreadPolicy.DeveloperInstructions, legacyBehaviorInstructions["designer"]) {
		t.Fatalf("next turn policy = %#v", client.options)
	}
	noChange, err := service.UpdateAccess(context.Background(), "one", "root-one", "architect0", "workspace_write")
	if err != nil || noChange.Revision != updated.Revision {
		t.Fatalf("unchanged access updated roster: %#v, %v", noChange, err)
	}
	client.idleError = errors.New("turn in progress")
	if _, err := service.UpdateAccess(context.Background(), "one", "root-one", "architect0", "read_only"); err == nil ||
		!strings.Contains(err.Error(), "not idle") {
		t.Fatalf("busy access update = %v", err)
	}
	retained, err := store.Load("one", "root-one")
	if err != nil || retained.Revision != updated.Revision {
		t.Fatalf("busy access update changed roster: %#v, %v", retained, err)
	}
	if _, err := service.UpdateAccess(context.Background(), "one", "root-one", "architect0", "invalid"); err == nil ||
		!strings.Contains(err.Error(), "read_only or workspace_write") {
		t.Fatalf("invalid access = %v", err)
	}
}

func TestMemberPolicyDoesNotInsertLateMCPOnWarmThreads(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	service := Service{Store: store, Workspace: workspace}
	member := Member{Role: "reviewer", Behavior: "reviewer", Access: "read_only", Address: "reviewer0", Thread: "member-one"}
	first, err := service.memberTurnPolicy("one", "root-one", member)
	if err != nil || first.MCPServer != nil || first.Sandbox != "read-only" {
		t.Fatalf("warm policy %#v %v", first, err)
	}
	member.Thread = "member-two"
	second, err := service.memberTurnPolicy("one", "root-one", member)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("replacement changed saved policy %#v %v", second, err)
	}
	member.Thread = ""
	if _, err := service.memberTurnPolicy("one", "root-one", member); err == nil {
		t.Fatal("accepted missing identity")
	}
}

func TestAssignmentReplacesOnlyUniqueUnmaterializedMember(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	member, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	messageID := "0123456789abcdef0123456789abcdef"
	if _, err := service.Assign(context.Background(), "one", "root-one", "lead", member.Address, "check", "", "", messageID); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if len(roster.Members) != 1 || roster.Members[0].Address != member.Address ||
		roster.Members[0].ProjectID != member.ProjectID || roster.Members[0].Thread == member.Thread ||
		roster.Members[0].State != "ready" || len(client.deleted) != 1 || client.deleted[0] != member.Thread ||
		len(client.messageIDs) != 1 || client.messageIDs[0] != messageID ||
		len(client.bootstrapCalls) != 2 {
		t.Fatalf("recovered member = %#v, deleted = %#v, messages = %#v, bootstraps = %#v", roster.Members, client.deleted, client.messageIDs, client.bootstrapCalls)
	}
}

func TestAssignmentReplacesFreshMemberHiddenFromThreadList(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	member, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	client.hideThreads = true // A no-rollout thread can be absent from thread/list.
	if _, err := service.Assign(context.Background(), "one", "root-one", "lead", member.Address,
		"check", "", "", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Members[0].Thread == member.Thread || len(client.deleted) != 1 ||
		client.deleted[0] != member.Thread || len(client.sends) != 1 {
		t.Fatalf("hidden fresh thread recovery = %#v, deleted = %#v, sends = %#v", roster.Members, client.deleted, client.sends)
	}
}

func TestAssignmentRefusesAmbiguousUnmaterializedMember(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	member, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	client.threads = append(client.threads, codex.ThreadMetadata{ID: "other-thread", Cwd: cwd, ProjectID: &member.ProjectID})
	_, err = service.Assign(context.Background(), "one", "root-one", "lead", member.Address, "check", "", "", "0123456789abcdef0123456789abcdef")
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || len(client.deleted) != 0 || len(client.sends) != 0 {
		t.Fatalf("ambiguous recovery = %v, deleted = %#v, sends = %#v", err, client.deleted, client.sends)
	}
}

func TestRetryCreatingReplacesUnmaterializedBootstrap(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{nameFailure: true, unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "architect", "gpt-6-sol", "xhigh"); err == nil {
		t.Fatal("expected interrupted member creation")
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	old := roster.Members[0]
	if old.State != "creating" || !old.BootstrapAttempted {
		t.Fatalf("interrupted bootstrap = %#v", old)
	}
	client.unmaterialized[old.Thread] = true
	member, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, old.Address)
	if err != nil {
		t.Fatal(err)
	}
	if member.Thread == old.Thread || member.Address != old.Address || member.ProjectID != old.ProjectID ||
		member.State != "ready" || len(client.deleted) != 1 || client.deleted[0] != old.Thread {
		t.Fatalf("retry recovery = %#v, deleted = %#v", member, client.deleted)
	}
}

func TestArchiveReplacesUnmaterializedMemberBeforeArchiving(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	if err := service.RequireIdleAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if len(client.deleted) != 1 || client.deleted[0] != member.Thread ||
		len(client.archives) != 1 || client.archives[0] == member.Thread ||
		roster.Members[0].Thread != client.archives[0] || roster.Members[0].State != "archived" {
		t.Fatalf("archive recovery = %#v, deleted = %#v, archives = %#v", roster.Members, client.deleted, client.archives)
	}
}

func TestArchiveRetainedAllCompletesMixedAndArchivedReadyRoster(t *testing.T) {
	for _, allArchived := range []bool{false, true} {
		workspace := filepath.Join(t.TempDir(), "workspace")
		store, err := NewStore(t.TempDir(), workspace)
		if err != nil {
			t.Fatal(err)
		}
		client := &testClient{}
		service := Service{Store: store, Client: client, Workspace: workspace}
		cwd := filepath.Join(workspace, "work", "one")
		var members []Member
		for _, role := range []string{"architect", "implementer", "reviewer"} {
			member, err := service.Add(context.Background(), "one", "root-one", cwd, nil, role, "gpt-6-sol", "high")
			if err != nil {
				t.Fatal(err)
			}
			members = append(members, member)
		}
		client.archived = map[string]bool{members[0].Thread: true}
		if allArchived {
			for _, member := range members {
				client.archived[member.Thread] = true
			}
		}
		client.hideThreads = true
		listedBefore := client.listCalls
		if err := service.ArchiveRetainedAll(context.Background(), "one", "root-one"); err != nil {
			t.Fatal(err)
		}
		roster, err := store.Load("one", "root-one")
		if err != nil {
			t.Fatal(err)
		}
		for i, member := range roster.Members {
			if member.State != "archived" || member.Thread != members[i].Thread || member.ProjectID != members[i].ProjectID {
				t.Fatalf("retained identity changed: %#v", member)
			}
		}
		wantArchives := []string{members[1].Thread, members[2].Thread}
		if allArchived {
			wantArchives = nil
		}
		if !reflect.DeepEqual(client.archives, wantArchives) || len(client.starts) != 3 ||
			len(client.resumes) != 0 || len(client.deleted) != 0 || client.listCalls != listedBefore {
			t.Fatalf("retained archive side effects: archives=%#v starts=%d resumes=%d deleted=%d lists=%d",
				client.archives, len(client.starts), len(client.resumes), len(client.deleted), client.listCalls)
		}
		if err := service.ArchiveRetainedAll(context.Background(), "one", "root-one"); err != nil || len(client.archives) != len(wantArchives) {
			t.Fatalf("retained archive retry: %v archives=%#v", err, client.archives)
		}
	}
}

func TestArchiveRetainedAllPrevalidatesBeforeMutation(t *testing.T) {
	for _, failure := range []string{"unmaterialized", "identity", "attempts", "busy", "intent"} {
		t.Run(failure, func(t *testing.T) {
			workspace := filepath.Join(t.TempDir(), "workspace")
			store, err := NewStore(t.TempDir(), workspace)
			if err != nil {
				t.Fatal(err)
			}
			client := &testClient{}
			service := Service{Store: store, Client: client, Workspace: workspace}
			cwd := filepath.Join(workspace, "work", "one")
			first, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "architect", "gpt-6-sol", "high")
			if err != nil {
				t.Fatal(err)
			}
			second, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "gpt-6-sol", "high")
			if err != nil {
				t.Fatal(err)
			}
			switch failure {
			case "unmaterialized":
				client.unmaterialized = map[string]bool{second.Thread: true}
			case "identity":
				client.threads[1].Cwd = filepath.Join(workspace, "work", "other")
			case "attempts":
				client.archived = map[string]bool{second.Thread: true}
				client.unresolvedAttempts = map[string]bool{second.Thread: true}
			case "busy":
				client.idleError = errors.New("busy")
			case "intent":
				_, err = store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error {
					roster.Members[1].RetireIntent = "replace"
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := service.ArchiveRetainedAll(context.Background(), "one", "root-one"); err == nil {
				t.Fatal("invalid retained roster passed")
			}
			roster, err := store.Load("one", "root-one")
			if err != nil || roster.Members[0].State != "ready" || roster.Members[0].Thread != first.Thread ||
				len(client.archives) != 0 || len(client.deleted) != 0 || len(client.resumes) != 0 {
				t.Fatalf("prevalidation mutated first member: roster=%#v err=%v archives=%#v", roster, err, client.archives)
			}
		})
	}
}

func TestArchiveRetainedAllRetriesAfterLostResponseAndCleanupFailure(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	client.archiveResultError = errors.New("lost archive response")
	client.clearError = errors.New("cleanup interrupted")
	if err := service.ArchiveRetainedAll(context.Background(), "one", "root-one"); err == nil {
		t.Fatal("interrupted cleanup passed")
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "ready" || !client.archived[member.Thread] || len(client.archives) != 1 {
		t.Fatalf("interrupted retained archive = %#v, %v, %#v", roster, err, client.archives)
	}
	client.clearError = nil
	if err := service.ArchiveRetainedAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	roster, err = store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "archived" || roster.Members[0].Thread != member.Thread ||
		len(client.archives) != 1 {
		t.Fatalf("retained retry = %#v, %v, %#v", roster, err, client.archives)
	}
}

func TestArchiveRetainedAllRefusesMaterializationLostBeforeArchive(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	client.materializedChecks = nil
	client.disappearOnCheck = map[string]int{member.Thread: 3}
	if err := service.ArchiveRetainedAll(context.Background(), "one", "root-one"); err == nil {
		t.Fatal("retained member disappeared before archive")
	}
	if len(client.archives) != 0 || len(client.deleted) != 0 || len(client.resumes) != 0 || len(client.starts) != 1 {
		t.Fatalf("disappearance activated fresh recovery: archives=%#v deleted=%#v starts=%d",
			client.archives, client.deleted, len(client.starts))
	}
}

func TestRequireArchivedAllUsesRetainedIdentityWithoutDiscovery(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	member, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	client.hideThreads = true
	client.archived = map[string]bool{member.Thread: true}
	listedBefore := client.listCalls
	if err := service.RequireArchivedAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatalf("omitted archived listing blocked exact preflight: %v", err)
	}
	if client.listCalls != listedBefore {
		t.Fatal("archive preflight called thread/list")
	}
	if len(client.archives) != 0 || len(client.resumes) != 0 || len(client.clearedThreads) != 0 {
		t.Fatalf("read-only preflight mutated a member: archives=%#v resumes=%#v cleared=%#v",
			client.archives, client.resumes, client.clearedThreads)
	}
	client.unresolvedAttempts = map[string]bool{member.Thread: true}
	if err := service.RequireArchivedAll(context.Background(), "one", "root-one"); err == nil {
		t.Fatal("archived member's unresolved submission passed exact preflight")
	}
	delete(client.unresolvedAttempts, member.Thread)
	client.archived[member.Thread] = false
	if err := service.RequireArchivedAll(context.Background(), "one", "root-one"); err == nil {
		t.Fatal("active retained member passed archive preflight")
	}
	client.readError = errors.New("metadata unavailable")
	if err := service.RequireArchivedAll(context.Background(), "one", "root-one"); err == nil ||
		!strings.Contains(err.Error(), "metadata unavailable") {
		t.Fatalf("unavailable metadata passed archive preflight: %v", err)
	}
}

func TestRequireArchivedAllRechecksArchivedRosterIdentity(t *testing.T) {
	for _, failure := range []string{"active", "missing", "wrong cwd", "wrong project"} {
		t.Run(failure, func(t *testing.T) {
			workspace := filepath.Join(t.TempDir(), "workspace")
			store, err := NewStore(t.TempDir(), workspace)
			if err != nil {
				t.Fatal(err)
			}
			client := &testClient{}
			service := Service{Store: store, Client: client, Workspace: workspace}
			cwd := filepath.Join(workspace, "work", "one")
			member, err := service.Add(context.Background(), "one", "root-one", cwd, nil,
				"implementer", "gpt-6-sol", "high")
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error {
				roster.Members[0].State = "archived"
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			client.archived = map[string]bool{member.Thread: true}
			client.hideThreads = true
			listedBefore := client.listCalls
			if err := service.RequireArchivedAll(context.Background(), "one", "root-one"); err != nil {
				t.Fatalf("exact archived member was refused: %v", err)
			}
			switch failure {
			case "active":
				client.archived[member.Thread] = false
			case "missing":
				client.threads = nil
			case "wrong cwd":
				client.threads[0].Cwd = filepath.Join(workspace, "work", "other")
			case "wrong project":
				wrong := "00000000-0000-7000-8000-000000000999"
				client.threads[0].ProjectID = &wrong
			}
			if err := service.RequireArchivedAll(context.Background(), "one", "root-one"); err == nil {
				t.Fatal("archived roster entry passed without exact archive evidence")
			}
			if client.listCalls != listedBefore {
				t.Fatal("archived roster proof used thread/list discovery")
			}
		})
	}
}

func TestRequireArchivedAllKeepsRemovedAndRootOnlySemantics(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if err := service.RequireArchivedAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatalf("root-only session: %v", err)
	}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error {
		now := time.Now().UTC()
		roster.Members[0].State = "removed"
		roster.Members[0].RemovedAt = &now
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client.threads = nil
	if err := service.RequireArchivedAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatalf("removed member %s changed final proof semantics: %v", member.Address, err)
	}
}

func TestRemoveDeletesOnlyEmptyUnmaterializedMember(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if len(client.deleted) != 1 || client.deleted[0] != member.Thread || len(client.archives) != 0 ||
		roster.Members[0].State != "removed" || roster.Members[0].Thread != member.Thread ||
		!reflect.DeepEqual(client.clearedThreads, []string{member.Thread}) {
		t.Fatalf("remove recovery = %#v, deleted = %#v, archives = %#v", roster.Members, client.deleted, client.archives)
	}
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err != nil ||
		!reflect.DeepEqual(client.clearedThreads, []string{member.Thread, member.Thread}) {
		t.Fatalf("deleted member cleanup retry = %v, cleared %#v", err, client.clearedThreads)
	}
}

func TestMemberRemovalRetriesCleanupAfterExactArchive(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{clearError: errors.New("ledger write failed")}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err == nil ||
		!strings.Contains(err.Error(), "clear retired") {
		t.Fatalf("cleanup failure = %v", err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "ready" || !client.archived[member.Thread] ||
		!reflect.DeepEqual(client.clearedThreads, []string{member.Thread}) {
		t.Fatalf("interrupted removal = %#v, error %v, archived %#v, cleared %#v",
			roster, err, client.archived, client.clearedThreads)
	}
	client.clearError = nil
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err != nil {
		t.Fatal(err)
	}
	roster, err = store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "removed" || len(client.archives) != 1 ||
		!reflect.DeepEqual(client.clearedThreads, []string{member.Thread, member.Thread}) {
		t.Fatalf("removal retry = %#v, error %v, archives %#v, cleared %#v",
			roster, err, client.archives, client.clearedThreads)
	}
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err != nil ||
		!reflect.DeepEqual(client.clearedThreads, []string{member.Thread, member.Thread, member.Thread}) {
		t.Fatalf("terminal removal retry = %v, cleared %#v", err, client.clearedThreads)
	}
	client.archived[member.Thread] = false
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err == nil ||
		len(client.clearedThreads) != 3 {
		t.Fatalf("active retired-thread identity = %v, cleared %#v", err, client.clearedThreads)
	}
}

func TestMemberRemovalIgnoresIncompleteArchivedListing(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	client.hideThreads = true
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err != nil {
		t.Fatalf("exact archive proof failed with omitted listing: %v", err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "removed" || len(client.clearedThreads) != 1 {
		t.Fatalf("exactly proved removal = %#v, error %v, cleared %#v", roster, err, client.clearedThreads)
	}
}

func TestAssignmentCompletesReservedDeletionAfterRosterWriteWasLost(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error {
		roster.Members[0].RetireIntent = "replace"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	client.threads = nil // thread/delete committed before the roster replacement write.
	messageID := "0123456789abcdef0123456789abcdef"
	if _, err := service.Assign(context.Background(), "one", "root-one", "lead", member.Address, "check", "", "", messageID); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Members[0].Thread == member.Thread || roster.Members[0].RetireIntent != "" ||
		roster.Members[0].State != "ready" || len(client.messageIDs) != 1 || client.messageIDs[0] != messageID {
		t.Fatalf("lost roster write recovery = %#v, messages = %#v", roster.Members, client.messageIDs)
	}
}

func TestRemoveCompletesReservedDeletionAfterRosterWriteWasLost(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error {
		roster.Members[0].RetireIntent = "remove"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	client.threads = nil
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Members[0].State != "removed" || roster.Members[0].RetireIntent != "" ||
		roster.Members[0].Thread != member.Thread {
		t.Fatalf("lost removal write recovery = %#v", roster.Members)
	}
}

func TestRemoveReconcilesLostDeleteResponseByExactThreadRead(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	client.hideThreads = true
	client.deleteResponseLost = true
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Members[0].State != "removed" || len(client.deleted) != 1 || client.deleted[0] != member.Thread {
		t.Fatalf("lost delete response = %#v, deleted = %#v", roster.Members, client.deleted)
	}
}

func TestRemoveRefusesNotLoadedBeforeFreshDelete(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	client.hideThreads = true
	client.readError = errors.New("Codex RPC -32600: thread not loaded: " + member.Thread)
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err == nil ||
		!strings.Contains(err.Error(), "thread not loaded") {
		t.Fatalf("unknown exact-read state = %v", err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Members[0].State != "ready" || len(client.deleted) != 0 {
		t.Fatalf("unknown read mutated member = %#v, deleted = %#v", roster.Members, client.deleted)
	}
}

func TestRemoveDoesNotAcceptNotLoadedAfterLostDeleteResponse(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	client.hideThreads = true
	client.deleteResponseLost = true
	client.readError = errors.New("Codex RPC -32600: thread not loaded: " + member.Thread)
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err == nil ||
		!strings.Contains(err.Error(), "thread not loaded") {
		t.Fatalf("uncertain delete with not-loaded read = %v", err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Members[0].State != "ready" || roster.Members[0].RetireIntent != "" || len(client.deleted) != 0 {
		t.Fatalf("retained uncertain member = %#v", roster.Members)
	}
}

func TestRemoveRefusesWhenExactThreadStillExists(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	client.hideThreads = true
	client.deleteError = errors.New("lost response before deletion")
	if err := service.Remove(context.Background(), "one", "root-one", member.Address); err == nil ||
		!strings.Contains(err.Error(), "retired member thread still exists") {
		t.Fatalf("removal after failed deletion = %v", err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if roster.Members[0].State != "ready" || len(client.deleted) != 0 {
		t.Fatalf("retained member = %#v, deleted = %#v", roster.Members, client.deleted)
	}
}

func TestRetryCreatingKeepsThreadWhenBootstrapMaterializesAfterRetireReservation(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{nameFailure: true, unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "architect", "gpt-6-sol", "xhigh"); err == nil {
		t.Fatal("expected interrupted creation")
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	old := roster.Members[0]
	if _, err := store.Update(context.Background(), "one", "root-one", false, func(updated *Roster) error {
		updated.Members[0].RetireIntent = "replace"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The inject response was delayed; its exact marker appeared after the
	// retirement reservation but before deletion.
	member, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, old.Address)
	if err != nil {
		t.Fatal(err)
	}
	if member.Thread != old.Thread || member.State != "ready" || member.RetireIntent != "" ||
		len(client.deleted) != 0 || client.next != 1 {
		t.Fatalf("late bootstrap recovery = %#v, deleted = %#v", member, client.deleted)
	}
}

func TestMemberLifecycleRefusesBusyThreadBeforeArchiving(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	client.idleError = errors.New("pending request")
	if err := service.RequireIdleAll(context.Background(), "one", "root-one"); err == nil || !strings.Contains(err.Error(), "implementer0") {
		t.Fatalf("idle check = %v", err)
	}
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err == nil {
		t.Fatal("busy member was archived")
	}
	if len(client.archives) != 0 {
		t.Fatalf("archived busy threads: %#v", client.archives)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "ready" {
		t.Fatalf("busy roster = %#v, %v", roster, err)
	}
	client.idleError = nil
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	if len(client.archives) != 1 {
		t.Fatalf("archives = %#v", client.archives)
	}
}

func TestMemberArchiveRecoversWhenRosterUpdateWasLost(t *testing.T) {
	for _, force := range []bool{false, true} {
		name := "ordinary"
		if force {
			name = "forced"
		}
		t.Run(name, func(t *testing.T) {
			workspace := filepath.Join(t.TempDir(), "workspace")
			store, err := NewStore(t.TempDir(), workspace)
			if err != nil {
				t.Fatal(err)
			}
			client := &testClient{listPageSize: 1}
			service := Service{Store: store, Client: client, Workspace: workspace}
			cwd := filepath.Join(workspace, "work", "one")
			if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "gpt-6-sol", "high"); err != nil {
				t.Fatal(err)
			}
			// The unrelated archived thread fills the first page. A forked member
			// may have no project ID in App Server metadata.
			client.threads[0].ProjectID = nil
			if _, err := store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error {
				roster.Members[0].ProjectID = ""
				roster.Members[0].CreateAttempted = false
				roster.Members[0].BootstrapAttempted = false
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			client.threads = append([]codex.ThreadMetadata{{ID: "other", Cwd: cwd}}, client.threads...)
			client.archived = map[string]bool{"other": true}
			original, err := os.ReadFile(store.path("one"))
			if err != nil {
				t.Fatal(err)
			}
			client.archiveAfter = func() {
				if err := os.WriteFile(store.path("one"), []byte("{"), 0o600); err != nil {
					t.Errorf("simulate failed roster update: %v", err)
				}
			}
			archive := service.ArchiveAll
			if force {
				archive = service.RetireAll
			}
			if err := archive(context.Background(), "one", "root-one"); err == nil {
				t.Fatal("roster update unexpectedly succeeded")
			}
			if len(client.archives) != 1 || !client.archived["thread-1"] {
				t.Fatalf("App Server archive did not succeed: %#v", client.archives)
			}
			if err := os.WriteFile(store.path("one"), original, 0o600); err != nil {
				t.Fatal(err)
			}
			client.archiveAfter = nil
			client.idleError = errors.New("archived thread has no pending-request interface")
			if err := service.RequireIdleAll(context.Background(), "one", "root-one"); err != nil {
				t.Fatalf("already archived member should pass idle gate: %v", err)
			}
			idleChecks, verified, turnChecks := len(client.idleChecks), len(client.verified), client.turnChecks
			if err := archive(context.Background(), "one", "root-one"); err != nil {
				t.Fatalf("archive retry = %v", err)
			}
			if len(client.archives) != 1 || len(client.idleChecks) != idleChecks || len(client.verified) != verified || client.turnChecks != turnChecks {
				t.Fatalf("already archived thread was reprocessed: archives=%#v idle=%#v verified=%#v turnChecks=%d", client.archives, client.idleChecks, client.verified, client.turnChecks)
			}
			roster, err := store.Load("one", "root-one")
			if err != nil || roster.Members[0].State != "archived" {
				t.Fatalf("reconciled roster = %#v, %v", roster, err)
			}
		})
	}
}

func TestMemberArchiveReconcilesLostAppServerResponse(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{archiveResultError: errors.New("archive response lost")}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatalf("lost archive response was not reconciled: %v", err)
	}
	if len(client.archives) != 1 || !reflect.DeepEqual(client.clearedThreads, []string{"thread-1"}) {
		t.Fatalf("archive was repeated or cleanup missed: archives %#v, cleared %#v", client.archives, client.clearedThreads)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "archived" {
		t.Fatalf("reconciled roster = %#v, %v", roster, err)
	}
}

func TestMemberArchiveRetriesCleanupBeforeTerminalRosterState(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{clearError: errors.New("ledger write failed")}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err == nil ||
		!strings.Contains(err.Error(), "clear retired") {
		t.Fatalf("cleanup failure = %v", err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "ready" || !client.archived[member.Thread] {
		t.Fatalf("interrupted archive = %#v, error %v", roster, err)
	}
	client.clearError = nil
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	roster, err = store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "archived" || len(client.archives) != 1 ||
		!reflect.DeepEqual(client.clearedThreads, []string{member.Thread, member.Thread}) {
		t.Fatalf("archive retry = %#v, error %v, archives %#v, cleared %#v",
			roster, err, client.archives, client.clearedThreads)
	}
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err != nil ||
		!reflect.DeepEqual(client.clearedThreads, []string{member.Thread, member.Thread, member.Thread}) {
		t.Fatalf("terminal archive retry = %v, cleared %#v", err, client.clearedThreads)
	}
	client.archived[member.Thread] = false
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err == nil ||
		len(client.clearedThreads) != 3 {
		t.Fatalf("active archived-thread identity = %v, cleared %#v", err, client.clearedThreads)
	}
}

func TestArchivedMemberKeepsUnresolvedAttemptsAcrossOrdinaryRetirement(t *testing.T) {
	cases := []struct {
		name       string
		startState string
		operation  string
		wantState  string
	}{
		{name: "archive ready", startState: "ready", operation: "archive", wantState: "archived"},
		{name: "remove ready", startState: "ready", operation: "remove", wantState: "removed"},
		{name: "archive terminal retry", startState: "archived", operation: "archive", wantState: "archived"},
		{name: "remove terminal retry", startState: "removed", operation: "remove", wantState: "removed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workspace := filepath.Join(t.TempDir(), "workspace")
			store, err := NewStore(t.TempDir(), workspace)
			if err != nil {
				t.Fatal(err)
			}
			client := &testClient{unresolvedAttempts: make(map[string]bool)}
			service := Service{Store: store, Client: client, Workspace: workspace}
			member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
				"implementer", "gpt-6-sol", "high")
			if err != nil {
				t.Fatal(err)
			}
			id := "0123456789abcdef0123456789abcdef"
			for i := 0; i < 2; i++ {
				if _, err := service.Assign(context.Background(), "one", "root-one", "lead", member.Address,
					"same assignment", "", "", id); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(client.messageIDs, []string{id, id}) || !reflect.DeepEqual(client.options[0], client.options[1]) {
				t.Fatalf("same-ID assignment changed: IDs %#v, options %#v", client.messageIDs, client.options)
			}
			if tc.startState != "ready" {
				if _, err := store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error {
					roster.Members[0].State = tc.startState
					if tc.startState == "removed" {
						now := time.Now().UTC()
						roster.Members[0].RemovedAt = &now
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			client.archived = map[string]bool{member.Thread: true}
			client.unresolvedAttempts[member.Thread] = true
			retire := func() error {
				if tc.operation == "remove" {
					return service.Remove(context.Background(), "one", "root-one", member.Address)
				}
				return service.ArchiveAll(context.Background(), "one", "root-one")
			}
			if err := retire(); err == nil || !strings.Contains(err.Error(), "unresolved message attempt") {
				t.Fatalf("unresolved retirement = %v", err)
			}
			roster, err := store.Load("one", "root-one")
			if err != nil || roster.Members[0].State != tc.startState || len(client.clearedThreads) != 0 ||
				len(client.archives) != 0 || len(client.attemptChecks) == 0 {
				t.Fatalf("unresolved attempts were lost: roster %#v, error %v, cleared %#v, archived %#v, checks %#v",
					roster, err, client.clearedThreads, client.archives, client.attemptChecks)
			}
			client.unresolvedAttempts[member.Thread] = false
			if err := retire(); err != nil {
				t.Fatal(err)
			}
			roster, err = store.Load("one", "root-one")
			if err != nil || roster.Members[0].State != tc.wantState ||
				!reflect.DeepEqual(client.clearedThreads, []string{member.Thread}) || len(client.archives) != 0 {
				t.Fatalf("resolved retirement = %#v, error %v, cleared %#v, archived %#v",
					roster, err, client.clearedThreads, client.archives)
			}
		})
	}
}

func TestArchivedMemberReconciliationRejectsWrongIdentity(t *testing.T) {
	for _, wrongCwd := range []bool{false, true} {
		name := "wrong project"
		if wrongCwd {
			name = "wrong directory"
		}
		t.Run(name, func(t *testing.T) {
			workspace := filepath.Join(t.TempDir(), "workspace")
			store, err := NewStore(t.TempDir(), workspace)
			if err != nil {
				t.Fatal(err)
			}
			client := &testClient{listPageSize: 1, ignoreListCwd: true}
			service := Service{Store: store, Client: client, Workspace: workspace}
			cwd := filepath.Join(workspace, "work", "one")
			if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "gpt-6-sol", "high"); err != nil {
				t.Fatal(err)
			}
			client.archived = map[string]bool{"thread-1": true}
			if wrongCwd {
				client.threads[0].Cwd = filepath.Join(workspace, "work", "other")
			} else {
				wrong := "00000000-0000-7000-8000-000000000999"
				client.threads[0].ProjectID = &wrong
			}
			if err := service.RequireIdleAll(context.Background(), "one", "root-one"); err == nil {
				t.Fatal("invalid archived identity passed the idle gate")
			}
			if err := service.RetireAll(context.Background(), "one", "root-one"); err == nil {
				t.Fatal("invalid archived identity passed forced retirement")
			}
			if len(client.archives) != 0 || len(client.interrupts) != 0 {
				t.Fatalf("invalid identity was touched: archives=%#v interrupts=%#v", client.archives, client.interrupts)
			}
		})
	}
}

func TestArchivedMemberReconciliationDoesNotUseListingCursor(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{listPageSize: 1, emptyNextCursor: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	client.threads = append(client.threads, codex.ThreadMetadata{ID: "other", Cwd: cwd})
	client.archived = map[string]bool{"thread-1": true, "other": true}
	if err := service.RequireIdleAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatalf("exact archive proof depended on listing cursor: %v", err)
	}
}

func TestForcedMemberRetirementInterruptsAndWaitsBeforeArchiving(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{idleError: errors.New("pending request"), activeTurn: "turn-1", busyChecks: 2}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	if err := service.RetireAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	if len(client.interrupts) != 1 || client.interrupts[0] != "thread-1" || client.turnChecks != 3 || len(client.archives) != 1 || client.archives[0] != "thread-1" {
		t.Fatalf("retirement: interrupts=%#v checks=%d archives=%#v", client.interrupts, client.turnChecks, client.archives)
	}
	if len(client.idleChecks) != 0 || len(client.verified) != 1 || client.verified[0] != "thread-1:"+filepath.Join(workspace, "work", "one") {
		t.Fatalf("forced retirement identity checks: idle=%#v verified=%#v", client.idleChecks, client.verified)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "archived" {
		t.Fatalf("retired roster = %#v, %v", roster, err)
	}
	if err := service.RetireAll(context.Background(), "one", "root-one"); err != nil || len(client.archives) != 1 {
		t.Fatalf("retirement retry = %v, archives %#v", err, client.archives)
	}
}

func TestForcedMemberRetirementStopsAtContextDeadline(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{activeTurn: "turn-1", busyChecks: 100}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := service.RetireAll(ctx, "one", "root-one"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("retirement deadline = %v", err)
	}
	// The deadline may expire during inventory, before interruption is reached.
	if len(client.interrupts) > 1 || len(client.archives) != 0 {
		t.Fatalf("retirement after deadline: interrupts=%#v archives=%#v", client.interrupts, client.archives)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "ready" {
		t.Fatalf("unretired roster = %#v, %v", roster, err)
	}
}

func TestForcedMemberRetirementArchivesConfirmedCreatingThread(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{nameFailure: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err == nil {
		t.Fatal("member creation should stop after recording the confirmed thread")
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || roster.Members[0].State != "creating" || roster.Members[0].Thread != "thread-1" {
		t.Fatalf("confirmed creating thread = %#v, %v", roster, err)
	}
	if err := service.RetireAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	if len(client.archives) != 1 || client.archives[0] != "thread-1" {
		t.Fatalf("archives = %#v", client.archives)
	}
}

func TestForcedMemberRetirementRejectsThreadFromAnotherDirectory(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{activeTurn: "turn-1", verifyError: errors.New("Codex thread does not match the trusted working directory")}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	if err := service.RetireAll(context.Background(), "one", "root-one"); err == nil || !strings.Contains(err.Error(), "verify member implementer0 thread") {
		t.Fatalf("wrong-directory retirement = %v", err)
	}
	if len(client.interrupts) != 0 || len(client.archives) != 0 {
		t.Fatalf("wrong-directory thread was touched: interrupts=%#v archives=%#v", client.interrupts, client.archives)
	}
}

func TestAssignmentSerializesWithMemberRemoval(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	client.sendEntered, client.releaseSend = make(chan struct{}), make(chan struct{})
	assigned := make(chan error, 1)
	go func() {
		_, err := service.Assign(context.Background(), "one", "root-one", "lead", "implementer0", "work", "", "", "0123456789abcdef0123456789abcdef")
		assigned <- err
	}()
	<-client.sendEntered
	removed := make(chan error, 1)
	go func() { removed <- service.Remove(context.Background(), "one", "root-one", "implementer0") }()
	select {
	case err := <-removed:
		t.Fatalf("removal raced active assignment: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	close(client.releaseSend)
	if err := <-assigned; err != nil {
		t.Fatal(err)
	}
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if len(client.archives) != 1 {
		t.Fatalf("archives = %#v", client.archives)
	}
}

func TestRosterAddressesAndAssignmentsAreSessionScoped(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	environment := map[string]string{"DEV_SESSION_SLUG": "one"}
	first, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), environment, "implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Add(context.Background(), "two", "root-two", filepath.Join(workspace, "work", "two"), environment, "implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	if first.Address != "implementer0" || second.Address != "implementer0" || first.Thread == second.Thread {
		t.Fatalf("session-scoped member identities = %#v, %#v", first, second)
	}
	if _, err := service.Assign(context.Background(), "one", "root-one", "lead", "implementer0", "work", "", "", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if len(client.sends) != 1 || client.sends[0][:len(first.Thread)] != first.Thread {
		t.Fatalf("assignment did not resolve the current session member: %#v", client.sends)
	}
	if _, err := service.Assign(context.Background(), "one", "root-one", "implementer9", "implementer0", "work", "", "", "0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatal("outside sender was accepted")
	}
}

func TestRemovedMemberStaysRemovedAcrossLifecycleAndFork(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "source", "root-source", filepath.Join(workspace, "work", "source"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	if err := service.Remove(context.Background(), "source", "root-source", "implementer0"); err != nil {
		t.Fatal(err)
	}
	if err := service.ArchiveAll(context.Background(), "source", "root-source"); err != nil {
		t.Fatal(err)
	}
	if err := service.ReviveAll(context.Background(), "source", "root-source"); err != nil {
		t.Fatal(err)
	}
	source, err := store.Load("source", "root-source")
	if err != nil || source.Members[0].State != "removed" {
		t.Fatalf("removed source member = %#v, %v", source, err)
	}
	destination, err := service.Fork(context.Background(), source, "target", "root-target", filepath.Join(workspace, "work", "target"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(destination.Members) != 1 || destination.Members[0].State != "removed" || destination.Members[0].Thread != "" {
		t.Fatalf("removed destination member = %#v", destination.Members)
	}
	if _, err := service.Add(context.Background(), "target", "root-target", filepath.Join(workspace, "work", "target"), nil, "implementer", "gpt-6-sol", "high"); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Load("target", "root-target")
	if err != nil || updated.Members[1].Address != "implementer1" {
		t.Fatalf("replacement address = %#v, %v", updated, err)
	}
}

func TestPresetDoesNotAppendMembersToExistingTeam(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	service := Service{Store: store, Client: &testClient{}, Workspace: workspace}
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "delivery", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "full", "", ""); err == nil {
		t.Fatal("preset appended to an existing team")
	}
	cwd := filepath.Join(workspace, "work", "two")
	if _, err := service.Add(context.Background(), "two", "root-two", cwd, nil, "implementer", "model-1", "high"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ApplyPreset(context.Background(), "two", "root-two", cwd, nil, "delivery", "model-1", "high"); err == nil {
		t.Fatal("preset expanded an all-ready manual prefix")
	}
}

func TestUnmanagedPresetReservesAllMembersBeforeStartingThreads(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	client := &testClient{projectEntered: entered, releaseProject: release}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	type outcome struct {
		members []Member
		err     error
	}
	results := make(chan outcome, 2)
	apply := func() {
		members, err := service.ApplyPreset(context.Background(), "one", "root-one", cwd, nil, "delivery", "model-1", "high")
		results <- outcome{members: members, err: err}
	}
	go apply()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("preset did not start its first member")
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || len(roster.Members) != 2 || roster.Members[0].Address != "implementer0" ||
		roster.Members[1].Address != "reviewer0" || roster.Members[0].State != "creating" || roster.Members[1].State != "creating" {
		t.Fatalf("preset reservation = %#v, %v", roster, err)
	}
	go apply()
	close(release)
	var succeeded int
	for range 2 {
		select {
		case result := <-results:
			if result.err == nil {
				succeeded++
				if len(result.members) != 2 {
					t.Fatalf("completed preset members = %#v", result.members)
				}
			} else if !strings.Contains(result.err.Error(), "a preset can only create an empty team") {
				t.Fatalf("concurrent preset = %v", result.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent preset did not finish")
		}
	}
	roster, err = store.Load("one", "root-one")
	if succeeded == 0 || err != nil || len(roster.Members) != 2 ||
		roster.Members[0].State != "ready" || roster.Members[1].State != "ready" || client.next != 2 {
		t.Fatalf("concurrent preset result = successes %d, roster %#v, starts %d, error %v", succeeded, roster, client.next, err)
	}
}

func TestUnmanagedPresetRetryResumesPartialCreation(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{nameFailure: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", cwd, nil, "delivery", "model-1", "high"); err == nil {
		t.Fatal("expected injected member name failure")
	}
	partial, err := store.Load("one", "root-one")
	if err != nil || len(partial.Members) != 2 || partial.Members[0].State != "creating" ||
		partial.Members[0].Thread != "thread-1" || partial.Members[1].State != "creating" || partial.Members[1].Thread != "" {
		t.Fatalf("retained partial preset = %#v, %v", partial, err)
	}
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", cwd, nil, "full", "model-1", "high"); err == nil {
		t.Fatal("different preset changed the partial reservation")
	}
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", cwd, nil, "delivery", "model-1", "medium"); err == nil {
		t.Fatal("changed settings reused the partial reservation")
	}
	ready, err := service.ApplyPreset(context.Background(), "one", "root-one", cwd, nil, "delivery", "model-1", "high")
	if err != nil || len(ready) != 2 || ready[0].Address != "implementer0" || ready[1].Address != "reviewer0" || client.next != 2 {
		t.Fatalf("resumed preset = %#v, starts %d, error %v", ready, client.next, err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || len(roster.Members) != 2 || roster.Members[0].State != "ready" || roster.Members[1].State != "ready" {
		t.Fatalf("ready preset roster = %#v, %v", roster, err)
	}
}

func TestUnmanagedPresetRejectsOldSequentialPrefix(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{nameFailure: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "model-1", "high"); err == nil {
		t.Fatal("expected injected member name failure")
	}
	partial, err := store.Load("one", "root-one")
	if err != nil || len(partial.Members) != 1 || partial.Members[0].State != "creating" {
		t.Fatalf("old sequential prefix = %#v, %v", partial, err)
	}
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", cwd, nil, "delivery", "model-1", "high"); err == nil {
		t.Fatal("preset expanded an old sequential prefix")
	}
	retained, err := store.Load("one", "root-one")
	if err != nil || len(retained.Members) != 1 || retained.Members[0].Address != "implementer0" || client.next != 1 {
		t.Fatalf("old prefix changed = %#v, starts %d, error %v", retained, client.next, err)
	}
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", cwd, nil, "solo", "", ""); err == nil {
		t.Fatal("solo accepted a nonempty team")
	}
}

func TestUnmanagedPresetRejectsManualCreatingPrefix(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := store.Update(context.Background(), "one", "root-one", true, func(roster *Roster) error {
		roster.Members = append(roster.Members, Member{Address: "implementer0", Role: "implementer", Model: "model-1",
			Effort: "high", Behavior: "implementer", Access: "workspace_write", State: "creating", AddedAt: time.Now().UTC()})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil,
		"delivery", "model-1", "high"); err == nil {
		t.Fatal("preset expanded a manual creating prefix")
	}
	roster, err := store.Load("one", "root-one")
	if err != nil || len(roster.Members) != 1 || roster.Members[0].Address != "implementer0" || client.next != 0 {
		t.Fatalf("manual creating prefix changed = %#v, starts %d, error %v", roster, client.next, err)
	}
}

func TestUnmanagedSoloChecksRosterUnderOperationLock(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	service := Service{Store: store, Client: &testClient{}, Workspace: workspace}
	release, err := store.LockOperation(context.Background(), "one")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = service.ApplyPreset(ctx, "one", "root-one", "", nil, "solo", "", "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("solo bypassed a concurrent team operation: %v", err)
	}
	release()
	if _, err := service.ApplyPreset(context.Background(), "one", "root-one", "", nil, "solo", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("one", "root-one"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("solo created a persistent reservation: %v", err)
	}
}

func TestCatalogPresetUsesExplicitSiteSettingsAndArchitectAddress(t *testing.T) {
	catalog := agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"delegated": {Description: "Separate design and review", TeamDigest: fmt.Sprintf("%064x", 2), Roles: map[string]agentteams.Role{
			"team_lead":   {Model: "gpt-6-sol", Effort: "high", Purpose: "lead", Instructions: "Coordinate this team."},
			"designer":    {Model: "gpt-6-sol", Effort: "xhigh", Behavior: "designer", Purpose: "design", Instructions: "Design the change.", Access: "read_only"},
			"implementer": {Model: "gpt-6-sol", Effort: "xhigh", Behavior: "implementer", Purpose: "implementation", Instructions: "Implement the change.", Access: "workspace_write"},
			"reviewer":    {Model: "gpt-6-sol", Effort: "xhigh", Behavior: "reviewer", Purpose: "review", Instructions: "Review the change.", Access: "read_only"},
		}},
	}}
	preset, err := FindCatalogPreset(catalog, "delegated")
	if err != nil {
		t.Fatal(err)
	}
	if preset.Name != "Full team (1 implementer)" || preset.LeadModel != "gpt-6-sol" || preset.LeadEffort != "high" ||
		preset.LeadInstructions != "Coordinate this team." ||
		len(preset.Members) != 3 || preset.Members[0].Address != "architect0" ||
		preset.Members[0].Model != "gpt-6-sol" || preset.Members[0].Effort != "xhigh" ||
		preset.Members[0].Purpose != "design" || preset.Members[0].Instructions != "Design the change." {
		t.Fatalf("catalog projection = %#v", preset)
	}
	if preset.MemberCount() != 4 || preset.RoleSummary() != "1 lead, 1 architect, 1 implementer, 1 reviewer" {
		t.Fatalf("catalog role summary = %d %q", preset.MemberCount(), preset.RoleSummary())
	}
}

func TestCatalogPresetProjectsLeadOwnedDevelopmentWithoutDesigner(t *testing.T) {
	catalog := agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"lead_designed": {DesignOwner: "team_lead", MaxOpenAgents: 2, Mode: "development", TeamDigest: fmt.Sprintf("%064x", 2), Roles: map[string]agentteams.Role{
			"team_lead":   {Model: "model-lead", Effort: "xhigh", Purpose: "lead", Instructions: "Write the design brief and delegate implementation."},
			"implementer": {Model: "model-implementer", Effort: "xhigh", Behavior: "implementer", Purpose: "implementation", Instructions: "Follow the lead-owned brief.", Access: "workspace_write"},
			"reviewer":    {Model: "model-reviewer", Effort: "xhigh", Behavior: "reviewer", Purpose: "review", Instructions: "Review the completed deliverable.", Access: "read_only"},
		}},
	}}
	preset, err := FindCatalogPreset(catalog, "lead_designed")
	if err != nil {
		t.Fatal(err)
	}
	if preset.Name != "Lead-designed team" || preset.MemberCount() != 3 ||
		preset.RoleSummary() != "1 lead, 1 implementer, 1 reviewer" ||
		!reflect.DeepEqual(preset.Roles, []string{"lead", "implementer0", "reviewer0"}) ||
		preset.LeadModel != "model-lead" || preset.LeadEffort != "xhigh" ||
		preset.LeadInstructions != catalog.Teams["lead_designed"].Roles["team_lead"].Instructions {
		t.Fatalf("lead-owned preset projection = %#v", preset)
	}
	if preset.Members[0].Instructions != "Follow the lead-owned brief." ||
		preset.Members[0].Access != "workspace_write" || preset.Members[1].Access != "read_only" {
		t.Fatalf("lead-owned member policies = %#v", preset.Members)
	}
}

func TestDaybreakWorkerAvailability(t *testing.T) {
	models := []codex.Model{
		{Model: "lead-model", SupportedReasoningEfforts: []codex.ReasoningEffortOption{{ReasoningEffort: "high"}}, AvailableAccessPrograms: &codex.ModelAccessPrograms{Cyber: []string{"daybreakBlue"}}},
		{Model: "review-model", SupportedReasoningEfforts: []codex.ReasoningEffortOption{{ReasoningEffort: "xhigh"}}, AvailableAccessPrograms: &codex.ModelAccessPrograms{Cyber: []string{"daybreakRed"}}},
	}
	lead := codex.ThreadSettings{Model: "lead-model", ReasoningEffort: "high"}
	members := []MemberSpec{{Address: "reviewer0", Model: "review-model", Effort: "xhigh"}}
	if err := ValidateDaybreakWorkers(models, lead, members); err != nil {
		t.Fatal(err)
	}
	for _, unavailable := range []string{"enrollmentRequired", "unavailableForModel"} {
		models[1].AvailableAccessPrograms.DaybreakAvailability = unavailable
		if err := ValidateDaybreakWorkers(models, lead, members); err == nil || !strings.Contains(err.Error(), "reviewer0") {
			t.Fatalf("%s: %v", unavailable, err)
		}
	}
	models[1].AvailableAccessPrograms = nil
	if err := ValidateDaybreakWorkers(models, lead, members); err == nil {
		t.Fatal("accepted member with no advertised Daybreak program")
	}
}

func TestCatalogPresetCreatesLeadAndReviewerOnly(t *testing.T) {
	catalog := agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"lead_reviewed": {Description: "Lead implements; reviewer reviews.", DesignOwner: "team_lead", MaxOpenAgents: 1, Mode: "development", TeamDigest: fmt.Sprintf("%064x", 2), Roles: map[string]agentteams.Role{
			"team_lead": {Model: "gpt-6.1-sol", Effort: "xhigh", Purpose: "lead", Instructions: "Own design and implementation."},
			"reviewer":  {Model: "gpt-6-astra", Effort: "xhigh", Behavior: "reviewer", Purpose: "review", Instructions: "Review independently.", Access: "read_only", FreshContext: true},
		}},
	}}
	preset, err := FindCatalogPreset(catalog, "lead_reviewed")
	if err != nil {
		t.Fatal(err)
	}
	if preset.Name != "Lead and reviewer" || preset.MemberCount() != 2 ||
		preset.RoleSummary() != "1 lead, 1 reviewer" || !reflect.DeepEqual(preset.Roles, []string{"lead", "reviewer0"}) ||
		preset.LeadModel != "gpt-6.1-sol" || preset.LeadEffort != "xhigh" {
		t.Fatalf("lead and reviewer projection = %#v", preset)
	}
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{lostStart: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	ready, err := service.ApplyPresetSpec(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, preset, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(ready.Members) != 1 || ready.Members[0].Address != "reviewer0" || ready.Members[0].State != "ready" ||
		ready.LeadInstructions != preset.LeadInstructions || len(client.starts) != 1 ||
		client.starts[0].Model != "gpt-6-astra" || client.starts[0].ReasoningEffort != "xhigh" ||
		!ready.Members[0].InitialDaybreak || client.starts[0].Daybreak != "on" || client.starts[0].Policy.Sandbox != "read-only" ||
		!strings.HasSuffix(client.starts[0].Policy.DeveloperInstructions, "Review independently.") {
		t.Fatalf("created team = %#v, starts = %#v", ready, client.starts)
	}
}

func TestCatalogPresetProjectsCustomRole(t *testing.T) {
	catalog := agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"custom": {TeamDigest: fmt.Sprintf("%064x", 2), Roles: map[string]agentteams.Role{
			"team_lead": {Model: "gpt-6-sol", Effort: "high", Purpose: "lead", Instructions: "Coordinate the work."},
			"analyst": {Model: "gpt-6-sol", Effort: "xhigh", Behavior: "general", Purpose: "general",
				Instructions: "Analyze the assigned evidence.", Access: "read_only"},
		}},
	}}
	preset, err := FindCatalogPreset(catalog, "custom")
	if err != nil {
		t.Fatal(err)
	}
	if len(preset.Members) != 1 || preset.Members[0].Address != "analyst0" ||
		preset.Members[0].Purpose != "general" || preset.Members[0].Instructions != "Analyze the assigned evidence." ||
		preset.RoleSummary() != "1 lead, 1 analyst" {
		t.Fatalf("custom role projection = %#v", preset)
	}
}

func TestMemberPolicyBindsSessionAndRetainsInstructions(t *testing.T) {
	member := Member{Role: "analyst", Address: "analyst0", Behavior: "general", Purpose: "general",
		Instructions: "Analyze the assigned evidence.", Access: "read_only"}
	policy, err := memberPolicy("/srv/workspace", "2026-09-24-example", member)
	if err != nil {
		t.Fatal(err)
	}
	if policy.Sandbox != "read-only" || !strings.Contains(policy.DeveloperInstructions, "2026-09-24-example") ||
		!strings.Contains(policy.DeveloperInstructions, "/srv/workspace") ||
		!strings.Contains(policy.DeveloperInstructions, "analyst0") ||
		!strings.Contains(policy.DeveloperInstructions, workspacecodex.CoordinationInstructions) ||
		!strings.Contains(policy.DeveloperInstructions, session.CrossSessionReadInstructions) ||
		strings.Contains(policy.DeveloperInstructions, "claims for catalog-covered mutations") ||
		!strings.HasSuffix(policy.DeveloperInstructions, member.Instructions) {
		t.Fatalf("member policy = %#v", policy)
	}

	legacy := Member{Role: "reviewer", Address: "reviewer0", Behavior: "reviewer", Access: "read_only"}
	legacyPolicy, err := memberPolicy("/srv/workspace", "2026-09-24-example", legacy)
	if err != nil || !strings.HasSuffix(legacyPolicy.DeveloperInstructions, legacyBehaviorInstructions["reviewer"]) {
		t.Fatalf("legacy member instructions = %#v, %v", legacyPolicy, err)
	}
	for _, text := range []string{policy.DeveloperInstructions, legacyPolicy.DeveloperInstructions} {
		for _, required := range []string{"Promptly release every deployed physical machine", "deployment and its effects are verified",
			"complete deployed feature lineage is integrated into approved remote defaults", "Do not wait for separate UI acceptance or release direction",
			"exact claim owned by this session", "reconcile unfinished or uncertain command effects", "verify its resulting state",
			"Integration needs separate explicit approval", "does not authorize archiving, deleting, stopping or cleaning a session",
			"before CI, records or cleanup"} {
			if !strings.Contains(text, required) {
				t.Errorf("member policy missing %q", required)
			}
		}
		for _, obsolete := range []string{"user accepts the resulting UI/behavior", "user explicitly directs its release", "verify all three conditions"} {
			if strings.Contains(text, obsolete) {
				t.Errorf("member policy retained obsolete gate %q", obsolete)
			}
		}
	}
	for _, invalid := range []string{"", "bad\x00prompt", string([]byte{0xff})} {
		member.Instructions = invalid
		if _, err := memberPolicy("/srv/workspace", "2026-09-24-example", member); err == nil {
			t.Fatalf("accepted invalid custom instructions %q", invalid)
		}
	}
}

func TestPresetRoleSummaryCountsRepeatedRoles(t *testing.T) {
	preset := Preset{Members: []MemberSpec{{Role: "reviewer"}, {Role: "reviewer"}, {Role: "implementer"}}}
	if preset.MemberCount() != 4 || preset.RoleSummary() != "1 lead, 1 implementer, 2 reviewers" {
		t.Fatalf("role summary = %d %q", preset.MemberCount(), preset.RoleSummary())
	}
}

func TestUnmanagedPresetRoleSummaryUsesRoles(t *testing.T) {
	preset, ok := FindPreset("full")
	if !ok || preset.MemberCount() != 4 || preset.RoleSummary() != "1 lead, 1 architect, 1 implementer, 1 reviewer" {
		t.Fatalf("unmanaged preset summary = %d %q, found %t", preset.MemberCount(), preset.RoleSummary(), ok)
	}
}

func TestSoloCatalogPresetSerializesEmptyMembers(t *testing.T) {
	catalog := agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"solo": {TeamDigest: fmt.Sprintf("%064x", 2), Roles: map[string]agentteams.Role{
			"team_lead": {Model: "gpt-6-sol", Effort: "high", Purpose: "lead", Instructions: "Lead the work."},
		}},
	}}
	preset, err := FindCatalogPreset(catalog, "solo")
	if err != nil {
		t.Fatal(err)
	}
	if preset.MemberCount() != 1 || preset.RoleSummary() != "1 lead" ||
		!reflect.DeepEqual(preset.Roles, []string{"lead"}) {
		t.Fatalf("solo role projection = %#v", preset)
	}
	data, err := json.Marshal(preset)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	if members, ok := payload["members"].([]any); !ok || len(members) != 0 {
		t.Fatalf("solo preset members = %#v", payload["members"])
	}
}

func TestCatalogPresetRejectsInstructionDigestDrift(t *testing.T) {
	catalog := agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"delegated": {TeamDigest: fmt.Sprintf("%064x", 2), Roles: map[string]agentteams.Role{
			"team_lead": {Model: "gpt-6-sol", Effort: "high", Purpose: "lead", Instructions: "Lead the work."},
			"reviewer":  {Model: "gpt-6-sol", Effort: "xhigh", Behavior: "reviewer", Purpose: "review", Instructions: "Review the work.", Access: "read_only"},
		}},
	}, NativeAgentConfigs: agentteams.NativeAgentConfigs{Roles: []agentteams.NativeRoleConfig{
		{Team: "delegated", Role: "reviewer", Effort: "xhigh", Identity: agentteams.NativeIdentity{BehaviorDigest: fmt.Sprintf("%064x", 9)}},
	}}}
	if _, err := FindCatalogPreset(catalog, "delegated"); err == nil {
		t.Fatal("catalog with different generated role instructions was accepted")
	}
}

func TestSoloCanAddCatalogSpecialistAfterCatalogUpdate(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	oldDigest := fmt.Sprintf("%064x", 1)
	preset := Preset{ID: "solo", CatalogDigest: oldDigest, TeamDigest: fmt.Sprintf("%064x", 2),
		LeadModel: "gpt-6-sol", LeadEffort: "high"}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.ApplyPresetSpec(context.Background(), "one", "root-one", cwd, nil, preset, false); err != nil {
		t.Fatal(err)
	}
	currentDigest := fmt.Sprintf("%064x", 3)
	service.Catalog = &agentteams.Catalog{CatalogDigest: currentDigest, Teams: map[string]agentteams.Team{
		"delegated": {Roles: map[string]agentteams.Role{
			"implementer": {Behavior: "implementer", Access: "workspace_write"},
		}},
	}}
	member, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "gpt-6-sol", "xhigh")
	if err != nil || member.PolicyCatalogDigest != currentDigest || member.Behavior != "implementer" ||
		client.starts[0].Policy.Sandbox != "workspace-write" {
		t.Fatalf("added specialist = %#v, settings %#v, error %v", member, client.starts, err)
	}
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "custom", "gpt-6-sol", "xhigh"); err == nil {
		t.Fatal("custom role without pinned catalog policy was accepted")
	}
}

func TestCatalogPresetRetryReusesPersistedThreadAndDoesNotAppend(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{nameFailure: true}
	var events []creationprogress.Event
	service := Service{Store: store, Client: client, Workspace: workspace, Progress: func(event creationprogress.Event) { events = append(events, event) }}
	preset := Preset{ID: "delivery", CatalogDigest: fmt.Sprintf("%064x", 1), TeamDigest: fmt.Sprintf("%064x", 2),
		LeadModel: "gpt-6-sol", LeadEffort: "xhigh", LeadInstructions: "Coordinate the delivery.", Members: []MemberSpec{
			{Role: "implementer", Address: "implementer0", Model: "gpt-6-sol", Effort: "xhigh", Behavior: "implementer",
				Purpose: "implementation", Instructions: "Implement this assignment.", Access: "workspace_write"},
		}}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.ApplyPresetSpec(context.Background(), "one", "root-one", cwd, nil, preset, false); err == nil {
		t.Fatal("expected injected name failure")
	}
	partial, err := store.Load("one", "root-one")
	if err != nil || len(partial.Members) != 1 || partial.Members[0].State != "creating" || partial.Members[0].Thread != "thread-1" ||
		partial.LeadInstructions != preset.LeadInstructions || partial.Members[0].Instructions != preset.Members[0].Instructions {
		t.Fatalf("retained partial member = %#v, %v", partial, err)
	}
	ready, err := service.ApplyPresetSpec(context.Background(), "one", "root-one", cwd, nil, preset, false)
	if err != nil || len(ready.Members) != 1 || ready.Members[0].State != "ready" || client.next != 1 {
		t.Fatalf("resumed preset = %#v, starts %d, error %v", ready, client.next, err)
	}
	if len(events) != 3 || events[0].Event != "begin" || events[1].Event != "begin" || events[2].Event != "finish" || events[2].Member != "implementer0" {
		t.Fatalf("partial preset progress = %#v", events)
	}
	if len(client.starts) != 1 || client.starts[0].Model != "gpt-6-sol" || client.starts[0].ReasoningEffort != "xhigh" {
		t.Fatalf("member settings = %#v", client.starts)
	}
	if !strings.HasSuffix(client.starts[0].Policy.DeveloperInstructions, "Implement this assignment.") {
		t.Fatalf("member did not start with retained instructions: %#v", client.starts[0].Policy)
	}
	if len(client.resumes) != 1 || client.resumes[0].Policy.Sandbox != client.starts[0].Policy.Sandbox ||
		client.resumes[0].Policy.DeveloperInstructions != client.starts[0].Policy.DeveloperInstructions ||
		client.starts[0].Policy.MCPServer != nil || client.resumes[0].Policy.MCPServer != nil {
		t.Fatalf("retry did not restore retained policy: starts %#v, resumes %#v", client.starts, client.resumes)
	}
	service.Catalog = &agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 3), Teams: map[string]agentteams.Team{
		"delegated": {Roles: map[string]agentteams.Role{
			"implementer": {Behavior: "implementer", Access: "workspace_write"},
		}},
	}}
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "gpt-6-sol", "xhigh"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ApplyPresetSpec(context.Background(), "one", "root-one", cwd, nil, preset, false); err == nil {
		t.Fatal("reapplication changed an edited team")
	}
}

func TestSoloPresetRetainsSelectionWithoutSpecialistThread(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	preset := Preset{ID: "solo", CatalogDigest: fmt.Sprintf("%064x", 1), TeamDigest: fmt.Sprintf("%064x", 2),
		LeadModel: "gpt-6-sol", LeadEffort: "high"}
	roster, err := service.ApplyPresetSpec(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, preset, false)
	if err != nil || roster.PresetID != "solo" || len(roster.Members) != 0 || client.next != 0 {
		t.Fatalf("solo roster = %#v, starts %d, error %v", roster, client.next, err)
	}
}

func TestPresetRejectsInvalidRetainedLeadInstructions(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	service := Service{Store: store, Client: &testClient{}, Workspace: workspace}
	preset := Preset{ID: "solo", CatalogDigest: fmt.Sprintf("%064x", 1), TeamDigest: fmt.Sprintf("%064x", 2),
		LeadModel: "gpt-6-sol", LeadEffort: "high", LeadInstructions: "bad\x00prompt"}
	if _, err := service.ApplyPresetSpec(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, preset, false); err == nil {
		t.Fatal("invalid lead instructions were retained")
	}
}

func TestRetryCreatingReconcilesLostResponseWithoutSecondStart(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{lostStart: true, hideThreads: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "implementer", "gpt-6-sol", "xhigh"); err == nil || !strings.Contains(err.Error(), "uncertain") {
		t.Fatalf("lost start response = %v", err)
	}
	partial, err := store.Load("one", "root-one")
	if err != nil || partial.Members[0].Thread != "" || !partial.Members[0].CreateAttempted || partial.Members[0].ProjectID == "" {
		t.Fatalf("durable start attempt = %#v, %v", partial, err)
	}
	if err := service.Remove(context.Background(), "one", "root-one", "implementer0"); err == nil {
		t.Fatal("removed member with an unresolved start")
	}
	if err := service.ArchiveAll(context.Background(), "one", "root-one"); err == nil {
		t.Fatal("archived member with an unresolved start")
	}
	if _, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, "implementer0"); err == nil {
		t.Fatal("zero-result reconciliation allocated or accepted another start")
	}
	client.hideThreads = false
	member, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, "implementer0")
	if err != nil || member.Thread != "thread-1" || member.State != "ready" || client.next != 1 {
		t.Fatalf("reconciled member = %#v, starts %d, error %v", member, client.next, err)
	}
	if client.starts[0].ProjectID != member.ProjectID ||
		member.ProjectID == memberProjectKey(workspace, "one", "different-root", "implementer0") {
		t.Fatalf("project identity was not bound to the root: %#v", member)
	}
}

func TestRetryCreatingReplaysLostProjectRegistrationBeforeStarting(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{lostProjectCreate: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "architect", "gpt-6-sol", "xhigh"); err == nil {
		t.Fatal("lost project/create response unexpectedly completed member start")
	}
	partial, err := store.Load("one", "root-one")
	if err != nil || partial.Members[0].ProjectID != "" || partial.Members[0].CreateAttempted || len(client.starts) != 0 {
		t.Fatalf("project reservation = %#v, starts %d, error %v", partial, len(client.starts), err)
	}
	member, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, "architect0")
	if err != nil || member.State != "ready" || len(client.projects) != 1 || client.projectCreates != 2 || len(client.starts) != 1 ||
		client.starts[0].ProjectID != member.ProjectID {
		t.Fatalf("registered member = %#v, projects %#v, creates %d, starts %#v, error %v",
			member, client.projects, client.projectCreates, client.starts, err)
	}
}

func TestRetryCreatingRequiresRegisteredProject(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{projectReadError: errors.New("project not found")}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "reviewer", "gpt-6-sol", "xhigh"); err == nil ||
		!strings.Contains(err.Error(), "verify reviewer0 project") {
		t.Fatalf("missing project verification = %v", err)
	}
	partial, err := store.Load("one", "root-one")
	if err != nil || !projectUUIDPattern.MatchString(partial.Members[0].ProjectID) || partial.Members[0].CreateAttempted || len(client.starts) != 0 {
		t.Fatalf("unstarted member = %#v, starts %d, error %v", partial, len(client.starts), err)
	}
	client.projectReadError = nil
	if _, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, "reviewer0"); err != nil || len(client.starts) != 1 {
		t.Fatalf("verified project retry = %v, starts %d", err, len(client.starts))
	}
}

func TestRetryCreatingRejectsProjectKeyBoundToDifferentName(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	key := memberProjectKey(workspace, "one", "root-one", "reviewer0")
	client := &testClient{projects: map[string]codex.ProjectMetadata{
		key: {ID: "00000000-0000-7000-8000-000000000001", Name: "another member"},
	}}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	if _, err := service.Add(context.Background(), "one", "root-one", cwd, nil, "reviewer", "gpt-6-sol", "xhigh"); err == nil ||
		!strings.Contains(err.Error(), "different identity") || len(client.starts) != 0 {
		t.Fatalf("wrong-name project = %v, starts %d", err, len(client.starts))
	}
}

func TestRetryCreatingRepairsOnlyMissingLegacyProject(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	_, err = store.Update(context.Background(), "one", "root-one", true, func(roster *Roster) error {
		roster.Members = append(roster.Members, Member{Address: "architect0", Role: "architect", State: "creating",
			Model: "gpt-6-sol", Effort: "xhigh", Behavior: "designer", Access: "read_only",
			ProjectID: memberProjectKey(workspace, "one", "root-one", "architect0"), CreateAttempted: true, AddedAt: time.Now().UTC()})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client.projectReadError = errors.New("project lookup unavailable")
	if _, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, "architect0"); err == nil ||
		!strings.Contains(err.Error(), "needs project reconciliation") || len(client.starts) != 0 || client.projectCreates != 0 {
		t.Fatalf("uncertain legacy reservation = %v, starts %d, projects %d", err, len(client.starts), client.projectCreates)
	}
	client.projectReadError = nil
	member, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, "architect0")
	if err != nil || member.State != "ready" || !projectUUIDPattern.MatchString(member.ProjectID) ||
		len(client.starts) != 1 || client.projectCreates != 1 {
		t.Fatalf("reconciled legacy reservation = %#v, starts %d, projects %d, error %v",
			member, len(client.starts), client.projectCreates, err)
	}
}

func TestRetryCreatingRejectsAmbiguousProjectIdentity(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{lostStart: true, hideThreads: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	_, _ = service.Add(context.Background(), "one", "root-one", cwd, nil, "reviewer", "gpt-6-sol", "xhigh")
	client.hideThreads = false
	client.threads = append(client.threads, codex.ThreadMetadata{ID: "duplicate", Cwd: cwd, ProjectID: client.threads[0].ProjectID})
	if _, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, "reviewer0"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous start recovery = %v", err)
	}
	if client.next != 1 {
		t.Fatalf("started %d threads", client.next)
	}
}

func TestConcurrentRetryCreatingStartsOnce(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	cwd := filepath.Join(workspace, "work", "one")
	_, err = store.Update(context.Background(), "one", "root-one", true, func(roster *Roster) error {
		roster.Members = append(roster.Members, Member{Address: "reviewer0", Role: "reviewer", State: "creating",
			Model: "gpt-6-sol", Effort: "xhigh", Behavior: "reviewer", Access: "read_only",
			AddedAt: time.Now().UTC()})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := service.RetryCreating(context.Background(), "one", "root-one", cwd, nil, "reviewer0")
			results <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if client.next != 1 {
		t.Fatalf("concurrent retries started %d threads", client.next)
	}
}

func TestAssignRequiresStableCallerMessageID(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	_, err = service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "reviewer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "random", "ABCDEF0123456789ABCDEF0123456789"} {
		if _, err := service.Assign(context.Background(), "one", "root-one", "lead", "reviewer0", "check", "", "", bad); err == nil {
			t.Fatalf("accepted invalid message ID %q", bad)
		}
	}
	id := "12345678-1234-1234-1234-123456789abc"
	for i := 0; i < 2; i++ {
		if _, err := service.Assign(context.Background(), "one", "root-one", "lead", "reviewer0", "check", "", "", id); err != nil {
			t.Fatal(err)
		}
	}
	if len(client.messageIDs) != 2 || client.messageIDs[0] != id || client.messageIDs[1] != id {
		t.Fatalf("assignment IDs = %#v", client.messageIDs)
	}
}

func TestBoundForkCaptureFreezesOriginalAndNativeSources(t *testing.T) {
	for _, fault := range []string{"none", "second-hop", "source-refusal", "runtime-busy", "team-busy", "drift", "unknown", "saved-known", "saved-unknown", "saved-unattempted", "saved-bootstrap-unknown", "saved-ready", "saved-mixed", "saved-missing-snapshot"} {
		t.Run(fault, func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			hops := 1
			if fault == "second-hop" || fault == "source-refusal" {
				hops = 2
			}
			statePath, authorityPath := boundLineageFixture(t, store, hops)
			data, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			var bindingState codexproviders.State
			if err := json.Unmarshal(data, &bindingState); err != nil {
				t.Fatal(err)
			}
			binding := bindingState.Bindings["bound"]
			if fault == "saved-mixed" {
				binding.Conversations["origin-member-2"] = codexproviders.ConversationBinding{Member: "implementer1", ThreadID: "current-member-2", Provider: bindingState.Active, OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", EvidenceDigest: strings.Repeat("c", 64)}
				if _, err := store.Update(context.Background(), "bound", "origin-root", false, func(roster *Roster) error {
					member := roster.Members[0]
					member.Index = 1
					member.Address = "implementer1"
					member.Thread = "origin-member-2"
					member.ProjectID = "22222222-2222-2222-2222-222222222222"
					roster.Members = append(roster.Members, member)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "saved-mixed" {
				evidence := codexproviders.BindingEvidence{Schema: 1, OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Workspace: "registered", Root: store.workspace, Socket: bindingState.Socket, PreviousBindingRevision: 1, CommittedBindingRevision: 2, SnapshotDigest: strings.Repeat("e", 64)}
				for original, conversation := range binding.Conversations {
					evidence.Participants = append(evidence.Participants, codexproviders.BindingParticipant{Key: codexproviders.BindingKey{Workspace: store.workspace, Slug: "bound", RootThreadID: binding.RootThreadID, Incarnation: binding.Incarnation, Member: conversation.Member, OriginalThreadID: original}, OldThreadID: original, NewThreadID: conversation.ThreadID, OldProvider: "openai", NewProvider: conversation.Provider})
				}
				sealed, _ := json.Marshal(evidence)
				sum := sha256.Sum256(sealed)
				for original, conversation := range binding.Conversations {
					conversation.EvidenceDigest = hex.EncodeToString(sum[:])
					binding.Conversations[original] = conversation
				}
				bindingState.Bindings["bound"] = binding
				data, _ = json.Marshal(bindingState)
				if err := os.WriteFile(statePath, data, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(statePath), evidence.OperationID+".snapshot.json.evidence"), sealed, 0600); err != nil {
					t.Fatal(err)
				}
			}

			manifestPath := filepath.Join(store.workspace, "work", "bound", "portal.yml")
			manifest, err := os.ReadFile(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			manifest = append(manifest, []byte("artifacts: []\n")...)
			if err := os.WriteFile(manifestPath, manifest, 0600); err != nil {
				t.Fatal(err)
			}
			source, err := store.Load("bound", "origin-root")
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(store.path("bound"))
			if err != nil {
				t.Fatal(err)
			}
			runtime, err := session.LockRuntimeShared(filepath.Dir(authorityPath), "bound")
			if err != nil {
				t.Fatal(err)
			}
			release, err := store.LockOperation(context.Background(), "bound")
			if err != nil {
				t.Fatal(err)
			}
			capture, err := store.CaptureSourceFork("bound", "origin-root")
			release()
			runtime.Close()
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(before)
			wantMembers := 1
			if fault == "saved-mixed" {
				wantMembers = 2
			}
			if capture.ThreadID != "current-root" || capture.Revision != uint64(hops+1) || capture.RosterDigest == nil || *capture.RosterDigest != hex.EncodeToString(digest[:]) || len(capture.Members) != wantMembers || capture.Members[0] != (SourceForkMember{Member: "implementer0", OriginalThreadID: "origin-member", ThreadID: "current-member"}) {
				t.Fatal("incoherent capture", capture)
			}
			var unlock func()
			switch fault {
			case "runtime-busy":
				lock, err := session.LockRuntimeExclusive(filepath.Dir(authorityPath), "bound")
				if err != nil {
					t.Fatal(err)
				}
				unlock = func() { lock.Close() }
			case "team-busy":
				unlock, err = store.LockOperation(context.Background(), "bound")
				if err != nil {
					t.Fatal(err)
				}
			case "drift":
				data, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				data = []byte(strings.Replace(string(data), `"threadId":"current-member"`, `"threadId":"changed-member"`, 1))
				if err := os.WriteFile(statePath, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if unlock != nil {
				defer unlock()
			}
			client := &testClient{lostFork: fault == "unknown" || fault == "saved-unknown", threads: []codex.ThreadMetadata{{ID: "current-member", Cwd: filepath.Join(store.workspace, "work", "bound")}}}
			if fault == "saved-mixed" {
				client.threads = append(client.threads, codex.ThreadMetadata{ID: "current-member-2", Cwd: filepath.Join(store.workspace, "work", "bound")})
			}
			journal := map[string]any{"slug": "destination", "source_slug": "bound", "source_thread_id": "origin-root", "tmux_identity": strings.Repeat("d", 64), "state": "creating", "source_fork": capture, "root_fork": map[string]string{"state": "known", "threadId": "destination-root"}}
			journalBytes, _ := json.Marshal(journal)
			journalPath := filepath.Join(store.workspace, "worktrees", ".locks", "destination.fork.json")
			if err := os.MkdirAll(filepath.Dir(journalPath), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(journalPath, journalBytes, 0600); err != nil {
				t.Fatal(err)
			}
			parent := "origin-member"
			if hops == 2 {
				parent = "middle-origin-member"
			}
			strict := &memberOriginTestClient{testClient: client, cwd: filepath.Join(store.workspace, "work", "bound"), project: source.Members[0].ProjectID, parents: map[string]string{"current-member": parent}}
			if fault == "source-refusal" {
				strict.refuse = "current-member"
			}
			service := Service{Store: store, Client: strict, Workspace: store.workspace, HostProfile: t.TempDir()}
			contract := filepath.Join(service.HostProfile, "share/workspace-portal/runtime-contract.json")
			if err := os.MkdirAll(filepath.Dir(contract), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(contract, []byte(`{"codexProviderBindingStateSchema":4,"codexProviderForkTransitionPolicy":2,"codexRuntimeAuthoritySchema":4}`), 0600); err != nil {
				t.Fatal(err)
			}
			destinationCwd := filepath.Join(store.workspace, "work", "destination")
			if err := os.MkdirAll(destinationCwd, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(destinationCwd, "portal.yml"), []byte("schema: 1\nslug: destination\nrepositories: []\ncodex:\n  thread_id: destination-root\n  socket_path: "+bindingState.Socket+"\n  client_version: 0.172.0\ncreation:\n  state: ready\n  initial_goal_sent: true\n"), 0600); err != nil {
				t.Fatal(err)
			}
			for path, body := range map[string]string{"plan.md": "Saved fork\n", "state.md": "---\nlifecycle: active\n---\n"} {
				if err := os.WriteFile(filepath.Join(destinationCwd, path), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			destination, err := service.Fork(context.Background(), source, "destination", "destination-root", filepath.Join(store.workspace, "work", "destination"), nil, capture)
			if fault == "source-refusal" {
				if err == nil || len(client.forkEnvs) != 0 || len(client.bootstrapCalls) != 0 || len(client.sends) != 0 || len(client.starts) != 0 || len(client.deleted) != 0 || client.projectCreates != 0 {
					t.Fatal("source refusal dispatched work", err)
				}
				after, _ := os.ReadFile(store.path("bound"))
				if !bytes.Equal(before, after) {
					t.Fatal("source refusal changed roster")
				}
				if !reflect.DeepEqual(strict.checks, []string{"fork:current-member:" + parent}) {
					t.Fatal("wrong source refusal boundary", strict.checks)
				}
				if _, err := store.Load("destination", "destination-root"); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("source refusal reserved destination", err)
				}
				return
			}
			if strings.HasPrefix(fault, "saved-") {
				if fault == "saved-unknown" {
					if err == nil {
						t.Fatal("lost member result became known")
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if fault != "saved-unknown" && fault != "saved-ready" && fault != "saved-missing-snapshot" {
					_, err = store.Update(context.Background(), "destination", "destination-root", false, func(roster *Roster) error {
						index := 0
						if fault == "saved-mixed" {
							index = 1
						}
						member := &roster.Members[index]
						member.State = "creating"
						if fault == "saved-unattempted" || fault == "saved-mixed" {
							member.Thread = ""
							member.CreateAttempted = false
							member.BootstrapAttempted = false
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				if fault == "saved-missing-snapshot" {
					bytes, err := os.ReadFile(store.path("destination"))
					if err != nil {
						t.Fatal(err)
					}
					var raw map[string]json.RawMessage
					if err := json.Unmarshal(bytes, &raw); err != nil {
						t.Fatal(err)
					}
					delete(raw, "forkSource")
					bytes, err = json.Marshal(raw)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(store.path("destination"), bytes, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if fault == "saved-bootstrap-unknown" {
					client.unmaterialized = map[string]bool{"thread-1": true}
				}
				raw, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(statePath, bytes.Replace(raw, []byte(`"threadId":"current-member"`), []byte(`"threadId":"later-member"`), 1), 0600); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{store.path("bound"), authorityPath} {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.RemoveAll(filepath.Join(store.workspace, "work", "bound")); err != nil {
					t.Fatal(err)
				}
				runtime, err := session.LockRuntimeExclusive(filepath.Dir(authorityPath), "bound")
				if err != nil {
					t.Fatal(err)
				}
				defer runtime.Close()
				release, err := store.TryLockOperation("bound")
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				before, err := os.ReadFile(store.path("destination"))
				if err != nil {
					t.Fatal(err)
				}
				calls, bootstraps, checks := len(client.forkEnvs), len(client.bootstrapCalls), len(client.forkChecks)
				recovered, err := service.Fork(context.Background(), nil, "destination", "destination-root", destinationCwd, nil, capture)
				success := fault == "saved-known" || fault == "saved-ready"
				if success && (err != nil || recovered.Members[0].State != "ready") || !success && err == nil {
					t.Fatal("saved-only recovery result", fault, recovered, err)
				}
				if !success {
					want := map[string]string{"saved-unknown": "outcome is unknown", "saved-unattempted": "requires its source", "saved-bootstrap-unknown": "bootstrap outcome is uncertain", "saved-mixed": "requires its source", "saved-missing-snapshot": "attempt without a project identity"}[fault]
					if !strings.Contains(err.Error(), want) {
						t.Fatal("saved refusal had wrong cause", fault, err)
					}
				}
				if len(client.forkEnvs) != calls || len(client.bootstrapCalls) != bootstraps {
					t.Fatal("saved recovery dispatched a new effect", fault)
				}
				for _, check := range client.forkChecks[checks:] {
					if check != "thread-1:current-member" {
						t.Fatal("saved native parent changed", check)
					}
				}
				if !success || fault == "saved-ready" {
					after, err := os.ReadFile(store.path("destination"))
					if err != nil || !bytes.Equal(before, after) {
						t.Fatal("saved refusal/read rewrote roster", err)
					}
				}
				return
			}
			if fault == "runtime-busy" || fault == "team-busy" || fault == "drift" {
				if err == nil || len(client.forkEnvs) != 0 {
					t.Fatal("unsafe fork reached intent", fault, err)
				}
				if _, err := store.Load("destination", "destination-root"); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("source refusal reserved destination", err)
				}
				return
			}
			if fault == "unknown" {
				if err == nil || len(client.forkEnvs) != 1 {
					t.Fatal("unknown result not retained", err)
				}
				if _, err := service.Fork(context.Background(), source, "destination", "destination-root", filepath.Join(store.workspace, "work", "destination"), nil, capture); err == nil || len(client.forkEnvs) != 1 {
					t.Fatal("unknown member fork repeated", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			original, err := snapshotSource(source)
			if err != nil {
				t.Fatal(err)
			}
			frozen := destination.ForkSource
			if frozen.RootThreadID != "origin-root" || frozen.SourceNativeThreadID != "current-root" || frozen.Digest != original.Digest || frozen.Members[0].Thread != "origin-member" || frozen.Members[0].SourceNativeThreadID != "current-member" {
				t.Fatal("frozen provenance changed", frozen)
			}
			if !reflect.DeepEqual(strict.checks, []string{"fork:current-member:" + parent}) {
				t.Fatal("captured source did not validate exact parent", strict.checks)
			}
			if len(client.threads) != 2 || client.threads[1].ForkedFromID != "current-member" {
				t.Fatal("wrong native member source", client.threads)
			}
			if len(client.boundForks) != 1 || client.boundForks[0].SourceKey.OriginalThreadID != "origin-member" || client.boundForks[0].SourceRevision != capture.Revision || client.boundForks[0].DestinationRootThreadID != "destination-root" {
				t.Fatal("member fork did not use exact accepted provider purpose", client.boundForks)
			}
			after, err := os.ReadFile(store.path("bound"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("source roster changed", err)
			}
		})
	}
}

func TestAcceptedSourceForkStrictShapeAndLegacyAbsence(t *testing.T) {
	good := `{"incarnation":"` + strings.Repeat("a", 64) + `","revision":2,"threadId":"current-root","rosterDigest":null,"members":[]}`
	var capture SourceFork
	if err := json.Unmarshal([]byte(good), &capture); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"null", `{}`, strings.Replace(good, `"revision":2`, `"revision":2.0`, 1), strings.Replace(good, `"members":[]`, `"members":null`, 1), strings.Replace(good, `"threadId":"current-root"`, `"threadId":""`, 1), strings.Replace(good, `"rosterDigest":null,`, "", 1), strings.Replace(good, `"members":[]`, `"members":[],"alias":true`, 1)} {
		if json.Unmarshal([]byte(bad), &capture) == nil {
			t.Fatal("invalid source capture admitted", bad)
		}
	}
	legacy := ForkSourceMember{Thread: "original"}
	if legacy.SourceNativeThreadID != "" {
		t.Fatal("legacy target fabricated")
	}
}

func TestForkUsesDestinationMemberAddressInEachThreadEnvironment(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	var events []creationprogress.Event
	service := Service{Store: store, Client: client, Workspace: workspace, Progress: func(event creationprogress.Event) { events = append(events, event) }}
	sourceCwd := filepath.Join(workspace, "work", "source")
	for _, role := range []string{"architect", "reviewer"} {
		if _, err := service.Add(context.Background(), "source", "root-source", sourceCwd, nil, role, "gpt-6-sol", "xhigh"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Update(context.Background(), "source", "root-source", false, func(roster *Roster) error {
		roster.Members[0].Purpose = "design"
		roster.Members[0].Instructions = "Design only this branch."
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	source, err := store.Load("source", "root-source")
	if err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{"DEV_SESSION_SLUG": "target", "DEV_SESSION_MEMBER_ADDRESS": "lead"}
	if _, err := service.Fork(context.Background(), source, "target", "root-target", filepath.Join(workspace, "work", "target"), environment); err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].Member != "architect0" || events[0].Event != "begin" || events[1].Event != "finish" || events[2].Member != "reviewer0" || events[2].Event != "begin" || events[3].Event != "finish" {
		t.Fatalf("sequential fork progress = %#v", events)
	}
	if len(client.forkEnvs) != 2 || client.forkEnvs[0]["DEV_SESSION_MEMBER_ADDRESS"] != "architect0" ||
		client.forkEnvs[1]["DEV_SESSION_MEMBER_ADDRESS"] != "reviewer0" {
		t.Fatalf("fork member environments = %#v", client.forkEnvs)
	}
	for _, forkEnvironment := range client.forkEnvs {
		if forkEnvironment["DEV_SESSION_SLUG"] != "target" {
			t.Fatalf("fork lost shared destination environment: %#v", forkEnvironment)
		}
	}
	if environment["DEV_SESSION_MEMBER_ADDRESS"] != "lead" {
		t.Fatalf("fork changed caller environment: %#v", environment)
	}
	if len(client.bootstrapCalls) != 4 || !strings.Contains(client.bootstrapCalls[2], "thread-3") ||
		!strings.Contains(client.bootstrapCalls[3], "thread-4") {
		t.Fatalf("forked members were not bootstrapped: %#v", client.bootstrapCalls)
	}
	if len(client.forkSettings) != 2 || client.forkSettings[0].Policy.MCPServer != nil || client.forkSettings[1].Policy.MCPServer != nil {
		t.Fatalf("fork exposed a report tool before destination thread identity: %#v", client.forkSettings)
	}
	if !strings.Contains(client.forkSettings[0].Policy.DeveloperInstructions, "session \"target\"") ||
		!strings.HasSuffix(client.forkSettings[0].Policy.DeveloperInstructions, "Design only this branch.") {
		t.Fatalf("fork did not retain instructions with destination identity: %#v", client.forkSettings[0].Policy)
	}
	destination, err := store.Load("target", "root-target")
	if err != nil || destination.Members[0].Purpose != "design" || destination.Members[0].Instructions != "Design only this branch." {
		t.Fatalf("forked retained policy = %#v, %v", destination, err)
	}
	if _, err := service.Assign(context.Background(), "target", "root-target", "lead", "architect0", "Review the design", "", "", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if len(client.options) != 1 || client.options[0].ThreadPolicy.MCPServer != nil ||
		client.options[0].ThreadPolicy.DeveloperInstructions != client.forkSettings[0].Policy.DeveloperInstructions {
		t.Fatalf("forked member assignment did not bind its destination thread: %#v", client.options)
	}
}

func TestForkRejectsUnmaterializedSourceBeforeDestinationReservation(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{unmaterialized: make(map[string]bool)}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "source", "root-source", filepath.Join(workspace, "work", "source"), nil, "architect", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	client.unmaterialized[member.Thread] = true
	source, err := store.Load("source", "root-source")
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.Fork(context.Background(), source, "target", "root-target", filepath.Join(workspace, "work", "target"), nil)
	if err == nil || !strings.Contains(err.Error(), "no persisted rollout") || len(client.forkEnvs) != 0 {
		t.Fatalf("unmaterialized source fork = %v, forks = %#v", err, client.forkEnvs)
	}
	if _, err := store.Load("target", "root-target"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fork reserved destination despite missing source rollout: %v", err)
	}
}

func TestForkRejectsCreatingSourceBeforeDestinationRosterOrThread(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	if _, err := service.Add(context.Background(), "source", "root-source", filepath.Join(workspace, "work", "source"), nil,
		"architect", "gpt-6-sol", "xhigh"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "source", "root-source", false, func(roster *Roster) error {
		roster.Members = append(roster.Members, Member{Address: "reviewer0", Role: "reviewer", State: "creating",
			Model: "gpt-6-sol", Effort: "xhigh", Behavior: "reviewer", Access: "read_only", AddedAt: time.Now().UTC()})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	source, err := store.Load("source", "root-source")
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.Fork(context.Background(), source, "target", "root-target", filepath.Join(workspace, "work", "target"), nil)
	if err == nil || !strings.Contains(err.Error(), "reviewer0 is still creating") {
		t.Fatalf("creating source member was forked: %v", err)
	}
	if _, err := store.Load("target", "root-target"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fork reserved a destination roster: %v", err)
	}
	if client.next != 1 || len(client.forkEnvs) != 0 {
		t.Fatalf("fork created destination threads: starts=%d forks=%d", client.next, len(client.forkEnvs))
	}
}

func TestForkRetryUsesFrozenSourceAndRejectsMutation(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	_, err = service.Add(context.Background(), "source", "root-source", filepath.Join(workspace, "work", "source"), nil, "reviewer", "gpt-6-sol", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.Load("source", "root-source")
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(workspace, "work", "target")
	client.lostFork, client.hideThreads = true, true
	if _, err := service.Fork(context.Background(), source, "target", "root-target", cwd, nil); err == nil {
		t.Fatal("accepted uncertain fork")
	}
	partial, err := store.Load("target", "root-target")
	if err != nil || partial.ForkSource == nil || partial.ForkSource.Members[0].Thread != source.Members[0].Thread || !partial.Members[0].CreateAttempted {
		t.Fatalf("frozen fork = %#v, %v", partial, err)
	}
	client.hideThreads = false // Even a plausible list match is not unique across slug recreation.
	if _, err := service.Fork(context.Background(), source, "target", "root-target", cwd, nil); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("uncertain fork retry was not refused: %v", err)
	}
	if _, err := store.Update(context.Background(), "source", "root-source", false, func(roster *Roster) error {
		roster.Members[0].Model = "changed"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	client.hideThreads = false
	if _, err := service.Fork(context.Background(), source, "target", "root-target", cwd, nil); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("source mutation was not refused: %v", err)
	}
	if client.next != 2 {
		t.Fatalf("fork retry made another thread: %d", client.next)
	}
}

func TestForkKnownThreadRetryUsesFrozenSnapshot(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	preset := Preset{ID: "lead_designed", CatalogDigest: fmt.Sprintf("%064x", 1), TeamDigest: fmt.Sprintf("%064x", 2),
		LeadModel: "model-lead", LeadEffort: "xhigh", LeadInstructions: "Original architect-led instructions.", Members: []MemberSpec{
			{Role: "architect", Address: "architect0", Model: "model-design", Effort: "xhigh", Behavior: "designer", Purpose: "design", Instructions: "Original design brief.", Access: "workspace_write"},
			{Role: "implementer", Address: "implementer0", Model: "model-implementation", Effort: "xhigh", Behavior: "implementer", Purpose: "implementation", Instructions: "Follow the architect brief.", Access: "workspace_write"},
			{Role: "reviewer", Address: "reviewer0", Model: "model-review", Effort: "xhigh", Behavior: "reviewer", Purpose: "review", Instructions: "Original review instructions.", Access: "read_only"},
		}}
	_, err = service.ApplyPresetSpec(context.Background(), "source", "root-source", filepath.Join(workspace, "work", "source"), nil, preset, false)
	if err != nil {
		t.Fatal(err)
	}
	client.nameFailure = true
	source, err := store.Load("source", "root-source")
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(workspace, "work", "target")
	if _, err := service.Fork(context.Background(), source, "target", "root-target", cwd, nil); err == nil {
		t.Fatal("expected name failure")
	}
	partial, err := store.Load("target", "root-target")
	if err != nil || partial.Members[0].Thread != "thread-4" || partial.Members[0].State != "creating" {
		t.Fatalf("partial fork = %#v, %v", partial, err)
	}
	service.Catalog = &agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 3), Teams: map[string]agentteams.Team{
		"lead_designed": {DesignOwner: "team_lead", Roles: map[string]agentteams.Role{
			"team_lead":   {Instructions: "New lead-owned instructions."},
			"implementer": {Instructions: "Follow the lead brief."}, "reviewer": {Instructions: "New review instructions."},
		}},
	}}
	ready, err := service.Fork(context.Background(), source, "target", "root-target", cwd, nil)
	if err != nil || ready.Members[0].State != "ready" || client.next != 6 || len(ready.Members) != 3 ||
		ready.PresetID != "lead_designed" || ready.LeadInstructions != source.LeadInstructions ||
		ready.ForkSource.Members[0].Model != "model-design" {
		t.Fatalf("known-thread fork retry = %#v, starts %d, error %v", ready, client.next, err)
	}
	for i, member := range ready.Members {
		original := source.Members[i]
		if member.Address != original.Address || member.Instructions != original.Instructions ||
			member.Model != original.Model || member.Effort != original.Effort || member.Access != original.Access {
			t.Fatalf("fork changed retained member policy: %#v, source %#v", member, original)
		}
	}
}

func TestArchiveExplicitAllPreservesPromptsAndRetainedMemberWithoutRecreation(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	starts := len(client.starts)
	client.activeTurn = "active-turn"
	if err := service.ArchiveExplicitAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	roster, err := store.Load("one", "root-one")
	if err != nil {
		t.Fatal(err)
	}
	if len(client.starts) != starts || len(roster.Members) != 1 || roster.Members[0].Thread != member.Thread || roster.Members[0].State != "archived" {
		t.Fatalf("retained member was changed or recreated: %#v", roster)
	}
	events := client.ledgerEvents
	preserve, clear := -1, -1
	for i, event := range events {
		if event == "preserve:"+member.Thread {
			preserve = i
		}
		if event == "clear" {
			clear = i
		}
	}
	if preserve < 0 || clear <= preserve {
		t.Fatalf("member prompt recovery did not precede receipt cleanup: %v", events)
	}
	if err := service.ArchiveExplicitAll(context.Background(), "one", "root-one"); err != nil {
		t.Fatal(err)
	}
	if len(client.starts) != starts {
		t.Fatal("retry recreated archived member")
	}
}

func TestRepeatedImplementerPresetRetryForkAndAdd(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{nameFailure: true}
	service := Service{Store: store, Client: client, Workspace: workspace}
	catalog := agentteams.Catalog{CatalogDigest: fmt.Sprintf("%064x", 1), Teams: map[string]agentteams.Team{
		"delegated": {Description: "Two implementers", InitialMemberCounts: map[string]int{"implementer": 2},
			TeamDigest: fmt.Sprintf("%064x", 2), Roles: map[string]agentteams.Role{
				"team_lead":   {Model: "lead-model", Effort: "high", Purpose: "lead", Instructions: "Coordinate."},
				"implementer": {Model: "implementation-model", Effort: "xhigh", Behavior: "implementer", Purpose: "implementation", Instructions: "Own the package.", Access: "workspace_write"},
			}},
	}}
	preset, err := FindCatalogPreset(catalog, "delegated")
	if err != nil {
		t.Fatal(err)
	}
	if preset.MemberCount() != 3 || preset.RoleSummary() != "1 lead, 2 implementers" || preset.Members[1].Address != "implementer1" {
		t.Fatalf("projection: %#v", preset)
	}
	cwd := filepath.Join(workspace, "work", "source")
	if _, err := service.ApplyPresetSpec(context.Background(), "source", "root-source", cwd, nil, preset, false); err == nil {
		t.Fatal("expected interrupted creation")
	}
	partial, err := store.Load("source", "root-source")
	if err != nil || len(partial.Members) != 2 || partial.Members[1].Index != 1 {
		t.Fatalf("partial: %#v, %v", partial, err)
	}
	ready, err := service.ApplyPresetSpec(context.Background(), "source", "root-source", cwd, nil, preset, false)
	if err != nil || client.next != 2 {
		t.Fatalf("retry: %#v, starts %d, %v", ready, client.next, err)
	}
	if ready, err = service.ApplyPresetSpec(context.Background(), "source", "root-source", cwd, nil, preset, false); err != nil || client.next != 2 {
		t.Fatalf("idempotent retry: %v", err)
	}
	fork, err := service.Fork(context.Background(), ready, "target", "root-target", filepath.Join(workspace, "work", "target"), nil)
	if err != nil || len(fork.Members) != 2 || fork.Members[1].Address != "implementer1" || fork.Members[1].Index != 1 || fork.Members[1].Instructions != preset.Members[1].Instructions {
		t.Fatalf("fork: %#v, %v", fork, err)
	}
	service.Catalog = &catalog
	member, err := service.Add(context.Background(), "source", "root-source", cwd, nil, "implementer", "model-1", "xhigh")
	if err != nil || member.Address != "implementer2" || member.Index != 2 {
		t.Fatalf("add: %#v, %v", member, err)
	}
}

func TestPreviousUnmanagedFullPresetRetryKeepsAcceptedMembers(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace}
	// The complete reservation made by schema-4-era ApplyPreset("full").
	_, err = store.Update(context.Background(), "source", "root-source", true, func(roster *Roster) error {
		for _, role := range []string{"architect", "implementer", "reviewer"} {
			policy, err := catalogRole(nil, "", role, false)
			if err != nil {
				return err
			}
			roster.Members = append(roster.Members, Member{Address: role + "0", Role: role, Index: 0,
				Model: "model-1", Effort: "high", Behavior: policy.Behavior, Purpose: policy.Purpose,
				Instructions: policy.Instructions, Access: policy.Access, State: "creating", AddedAt: time.Now().UTC()})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	members, err := service.ApplyPreset(context.Background(), "source", "root-source",
		filepath.Join(workspace, "work", "source"), nil, "full", "model-1", "high")
	if err != nil {
		t.Fatalf("retry of preceding full preset failed: %v", err)
	}
	if len(members) != 3 {
		t.Fatalf("retry changed saved member count: %d", len(members))
	}
}

func TestFreshPresetSizeIncludesEscapingAndJournalEnvelope(t *testing.T) {
	preset := Preset{ID: "delegated", Name: "Full team", Description: "Expanded team", CatalogDigest: strings.Repeat("a", 64), TeamDigest: strings.Repeat("b", 64), LeadModel: "model-1", LeadEffort: "high", LeadInstructions: "Coordinate.", Roles: []string{"lead"}}
	for i := 0; i < 16; i++ {
		address := fmt.Sprintf("implementer%d", i)
		preset.Roles = append(preset.Roles, address)
		preset.Members = append(preset.Members, MemberSpec{Role: "implementer", Address: address, Model: "model-1", Effort: "high", Behavior: "implementer", Purpose: "implementation", Instructions: strings.Repeat("x", 4096), Access: "workspace_write"})
	}
	if err := preset.ValidateCreationSize(); err == nil {
		t.Fatal("accepted oversized expanded journal")
	}
	preset.Members = preset.Members[:14]
	preset.Roles = preset.Roles[:15]
	if err := preset.ValidateCreationSize(); err != nil {
		t.Fatalf("fitting team: %v", err)
	}
	for i := range preset.Members {
		preset.Members[i].Instructions = strings.Repeat("\"", 4096)
	}
	if err := preset.ValidateCreationSize(); err == nil {
		t.Fatal("ignored JSON escaping expansion")
	}
	// Use a short actual slug to prove a permitted selection remains readable.
	for i := range preset.Members {
		preset.Members[i].Instructions = strings.Repeat("x", 4096)
	}
	journal := map[string]any{"schema": 3, "slug": "example", "goal_sha256": strings.Repeat("c", 64), "run_codex": true, "state": "creating", "tmux_identity": strings.Repeat("d", 64), "model": preset.LeadModel, "effort": preset.LeadEffort, "direct_team": preset}
	data, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentteams.DecodeCreationJournal(append(data, '\n'), "example"); err != nil {
		t.Fatalf("permitted journal unreadable: %v", err)
	}
}

func TestPersistedExpandedJournalAtExactBoundRemainsReadable(t *testing.T) {
	preset := Preset{ID: "delegated", Name: "Full team", Description: "Expanded", CatalogDigest: strings.Repeat("a", 64), TeamDigest: strings.Repeat("b", 64), LeadModel: "model-1", LeadEffort: "high", LeadInstructions: "Coordinate.", Roles: []string{"lead"}}
	for i := 0; i < 16; i++ {
		address := fmt.Sprintf("implementer%d", i)
		preset.Roles = append(preset.Roles, address)
		preset.Members = append(preset.Members, MemberSpec{Role: "implementer", Address: address, Model: "model-1", Effort: "high", Behavior: "implementer", Purpose: "implementation", Instructions: strings.Repeat("x", 4096), Access: "workspace_write"})
	}
	journal := map[string]any{"schema": 3, "slug": "example", "goal_sha256": strings.Repeat("c", 64), "run_codex": true, "state": "creating", "tmux_identity": strings.Repeat("d", 64), "model": preset.LeadModel, "effort": preset.LeadEffort, "direct_team": preset}
	data, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	excess := len(data) + 1 - agentteams.MaxCreationJournalBytes
	if excess <= 0 {
		t.Fatal("fixture no longer exceeds the persisted bound")
	}
	for i := range preset.Members {
		amount := min(excess, len(preset.Members[i].Instructions)-1)
		preset.Members[i].Instructions = preset.Members[i].Instructions[:len(preset.Members[i].Instructions)-amount]
		excess -= amount
		if excess == 0 {
			break
		}
	}
	data, err = json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if len(data) != agentteams.MaxCreationJournalBytes {
		t.Fatalf("boundary fixture size %d", len(data))
	}
	if _, err := agentteams.DecodeCreationJournal(data, "example"); err != nil {
		t.Fatal(err)
	}
	if _, err := agentteams.DecodeCreationJournal(append(data, ' '), "example"); err == nil {
		t.Fatal("accepted an oversized persisted file")
	}
}

func TestFullExecutionAccessOverridesRetainedRoleSandboxes(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	store, err := NewStore(t.TempDir(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{}
	service := Service{Store: store, Client: client, Workspace: workspace,
		Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	before, err := store.Update(context.Background(), "one", "root-one", true, func(roster *Roster) error {
		for i, role := range []string{"architect", "implementer", "reviewer"} {
			behavior := map[string]string{"architect": "designer", "implementer": "implementer", "reviewer": "reviewer"}[role]
			access := "read_only"
			if role == "implementer" {
				access = "workspace_write"
			}
			roster.Members = append(roster.Members, Member{Address: role + "0", Role: role, Thread: fmt.Sprintf("member-%d", i),
				Behavior: behavior, Access: access, Model: "saved-model", Effort: "xhigh", State: "ready", AddedAt: time.Now().UTC()})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range before.Members {
		policy, err := service.MemberTurnPolicy("one", "root-one", member)
		if err != nil || policy.Sandbox != "danger-full-access" || policy.ApprovalPolicy != "never" ||
			!strings.HasSuffix(policy.DeveloperInstructions, legacyBehaviorInstructions[member.Behavior]) {
			t.Fatalf("%s policy: %#v, %v", member.Address, policy, err)
		}
	}
	// Peer delivery follows the recipient's effective execution policy.
	for i, pair := range [][2]string{{"architect0", "implementer0"}, {"implementer0", "reviewer0"}, {"reviewer0", "architect0"}} {
		if _, err := service.Assign(context.Background(), "one", "root-one", pair[0], pair[1], "peer message", "", "", fmt.Sprintf("%032x", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	for _, options := range client.options {
		if options.ThreadPolicy.Sandbox != "danger-full-access" || options.ThreadPolicy.ApprovalPolicy != "never" || options.Model != "saved-model" || options.ReasoningEffort != "xhigh" {
			t.Fatalf("peer options: %#v", options)
		}
	}
	after, err := store.Load("one", "root-one")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("execution override changed roster: %#v, %v", after, err)
	}
	service.Catalog = &agentteams.Catalog{SchemaVersion: 5}
	policy, err := service.MemberTurnPolicy("one", "root-one", before.Members[0])
	if err != nil || policy.Sandbox != "read-only" || policy.ApprovalPolicy != "" {
		t.Fatalf("legacy policy changed: %#v, %v", policy, err)
	}
}

func TestFullTeamFamilyNamesCountsAddressesAndCreationJournal(t *testing.T) {
	for count := 2; count <= 6; count++ {
		id := "delegated"
		if count > 2 {
			id = fmt.Sprintf("delegated_%d", count)
		}
		roles := map[string]agentteams.Role{
			"team_lead":   {Model: "gpt-6.1-sol", Effort: "xhigh", Purpose: "lead", Instructions: strings.Repeat("l", 4096)},
			"designer":    {Model: "gpt-6-astra", Effort: "xhigh", Behavior: "designer", Purpose: "design", Access: "workspace_write", Instructions: "Design."},
			"implementer": {Model: "gpt-6.1-sol", Effort: "xhigh", Behavior: "implementer", Purpose: "implementation", Access: "workspace_write", Instructions: strings.Repeat("i", 4096)},
			"reviewer":    {Model: "gpt-6.1-sol", Effort: "xhigh", Behavior: "reviewer", Purpose: "review", Access: "read_only", Instructions: "Review."},
		}
		team := agentteams.Team{Description: "Full team", TeamDigest: strings.Repeat("b", 64), Roles: roles, InitialMemberCounts: map[string]int{"implementer": count}}
		catalog := agentteams.Catalog{CatalogDigest: strings.Repeat("a", 64), Teams: map[string]agentteams.Team{id: team}}
		preset, err := FindCatalogPreset(catalog, id)
		if err != nil {
			t.Fatal(err)
		}
		if preset.Name != fmt.Sprintf("Full team (%d implementers)", count) || preset.MemberCount() != count+3 {
			t.Fatalf("projection: %#v", preset)
		}
		want := []string{"architect0"}
		for i := 0; i < count; i++ {
			want = append(want, fmt.Sprintf("implementer%d", i))
		}
		want = append(want, "reviewer0")
		for i, address := range want {
			if preset.Members[i].Address != address || preset.Members[i].Effort != "xhigh" {
				t.Fatalf("member: %#v", preset.Members[i])
			}
		}
		if err := preset.ValidateCreationSize(); err != nil {
			t.Fatal(err)
		}
		journal := map[string]any{"schema": 3, "slug": "example", "goal_sha256": strings.Repeat("c", 64), "run_codex": true, "state": "creating", "tmux_identity": strings.Repeat("d", 64), "model": preset.LeadModel, "effort": preset.LeadEffort, "direct_team": preset}
		data, err := json.Marshal(journal)
		if err != nil {
			t.Fatal(err)
		}
		if len(data)+1 > agentteams.MaxCreationJournalBytes {
			t.Fatal("largest family exceeds creation journal bound")
		}
		if _, err := agentteams.DecodeCreationJournal(append(data, '\n'), "example"); err != nil {
			t.Fatal(err)
		}
		// Suffixes are presentation-family hints, never the source of member counts.
		catalog.Teams = map[string]agentteams.Team{"delegated_99": team, "unrelated": team}
		projected, err := PresetsFromCatalog(catalog)
		if err != nil {
			t.Fatal(err)
		}
		if projected[0].Name != preset.Name || projected[1].Name != "Unrelated" {
			t.Fatalf("family/fallback names: %#v", projected)
		}
		team.InitialMemberCounts = nil
		catalog.Teams = map[string]agentteams.Team{"delegated": team}
		older, err := FindCatalogPreset(catalog, "delegated")
		if err != nil || older.Name != "Full team (1 implementer)" || older.MemberCount() != 4 {
			t.Fatalf("older count: %#v %v", older, err)
		}
	}
}

// Keep lifecycle idle and transition execution proof as distinct contracts.
type transitionTestClient struct {
	*testClient
	execution []string
	storage   []string
}

func (c *transitionTestClient) RequireThreadExecutionIdle(_ context.Context, thread, _ string) error {
	c.execution = append(c.execution, thread)
	return c.idleError
}
func (c *transitionTestClient) RequireTransitionStorage(_ context.Context, thread string) error {
	c.storage = append(c.storage, thread)
	return nil
}
func TestTransitionExecutionIdleRetainsRosterAndRetirementFences(t *testing.T) {
	for _, scenario := range []string{"ready", "busy", "retiring", "creating", "archived native", "archived", "removed"} {
		t.Run(scenario, func(t *testing.T) {
			workspace := t.TempDir()
			store, err := NewStore(t.TempDir(), workspace)
			if err != nil {
				t.Fatal(err)
			}
			client := &transitionTestClient{testClient: &testClient{}}
			service := Service{Store: store, Client: client, Workspace: workspace}
			member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(workspace, "work", "one"), nil, "architect", "gpt-6-sol", "xhigh")
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "busy" {
				client.idleError = errors.New("native active")
			}
			if scenario == "archived native" {
				client.archived = map[string]bool{member.Thread: true}
			}
			if _, err := store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error {
				if scenario == "retiring" {
					roster.Members[0].RetireIntent = "remove"
				}
				if scenario == "creating" || scenario == "archived" || scenario == "removed" {
					roster.Members[0].State = scenario
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			err = service.RequireExecutionIdleAll(context.Background(), "one", "root-one")
			want := scenario == "ready" || scenario == "archived native" || scenario == "archived" || scenario == "removed"
			if (err == nil) != want {
				t.Fatalf("transition result %v, want %t", err, want)
			}
			if scenario == "ready" && len(client.execution) != 1 {
				t.Fatal("ready member not checked")
			}
			if scenario == "archived native" && (len(client.storage) != 1 || len(client.execution) != 0) {
				t.Fatal("archived member loaded or storage unvalidated")
			}
		})
	}
}
