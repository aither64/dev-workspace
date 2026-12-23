//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"golang.org/x/sys/unix"
)

func TestSnajpagentTeamScopeKeepsManagedUpdateFenced(t *testing.T) {
	workspace, stateRoot, authorityDir := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.Chmod(authorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	scope := SnajpagentReceiptScope{
		WorkspaceName: "fixture", Workspace: workspace, UserStateRoot: stateRoot, Slug: "selected",
	}
	transition, err := os.OpenFile(filepath.Join(stateRoot, "transition.lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	create, err := session.LockRuntimeShared(authorityDir, scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer create.Close()
	runtime, err := session.TryLockExistingRuntimeShared(authorityDir, scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	runtimeFile, err := runtime.DuplicateForChild()
	if err != nil {
		t.Fatal(err)
	}
	defer runtimeFile.Close()
	op := &SnajpagentTeamScope{
		config: SnajpagentTeamConfig{Scope: scope, AuthorityDir: authorityDir,
			Check: func(ctx context.Context, _ *os.File, _ bool) error { return ctx.Err() }},
		transition: transition, runtime: runtimeFile, write: true,
	}
	store, err := newLifecycleOperationStore(workspace, stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	updates := store.restartUpdateStore()
	receipt := restartUpdateFixtureOperation(scope.Slug)
	if err := op.Check(t.Context()); err != nil {
		t.Fatalf("scope before update: %v", err)
	}
	// The outgoing D/H supervisor keeps its own scope checks. An update-aware
	// scope must keep the receipt fence even while both callers can take SH.
	for _, phase := range []string{"starting", "stopping", "complete"} {
		receipt.Phase = phase
		receipt.Options.JournalExpected = phase != "starting"
		if phase == "complete" {
			receipt.State = "complete"
		}
		if err := updates.saveOperation(scope.Slug, &receipt); err != nil {
			t.Fatal(err)
		}
		if err := op.Check(t.Context()); phase == "complete" {
			if err != nil {
				t.Fatalf("scope after update: %v", err)
			}
		} else if !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) {
			t.Fatalf("scope during %s escaped the receipt fence: %v", phase, err)
		}
	}
}

func TestSnajpagentFullClassicAssignmentStopsBeforeDelivery(t *testing.T) {
	workspace, stateRoot, authorityDir := t.TempDir(), t.TempDir(), t.TempDir()
	slug := "2026-12-18-team"
	transition, err := os.OpenFile(filepath.Join(stateRoot, "transition.lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	runtime, err := os.OpenFile(filepath.Join(authorityDir, slug+".lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	config := SnajpagentTeamConfig{
		Scope:        SnajpagentReceiptScope{WorkspaceName: "fixture", Workspace: workspace, Slug: slug, UserStateRoot: stateRoot},
		PackageRoot:  workspace,
		AuthorityDir: authorityDir,
		Catalog:      &agentteams.Catalog{CatalogDigest: strings.Repeat("a", 64)},
		Check:        func(ctx context.Context, _ *os.File, _ bool) error { return ctx.Err() },
	}
	operation := &SnajpagentTeamScope{config: config, transition: transition, runtime: runtime,
		Custody: sessionlaunch.LeadCustody{
			Binding: session.BackendBinding{Workspace: workspace, Slug: slug, SessionIncarnation: strings.Repeat("b", 64)},
			Spec:    sessionlaunch.Spec{Worker: supervisor.WorkerRequest{HostContextSHA256: strings.Repeat("c", 64)}},
		},
		Roster: &teamruntime.SnajpagentRoster{Members: []teamruntime.SnajpagentRosterMember{
			{Selection: teamruntime.MemberSpec{Address: "implementer0"}, PackageRoot: config.PackageRoot, CatalogDigest: config.Catalog.CatalogDigest,
				AddID: "12345678-1234-4234-8234-123456789abc", Incarnation: strings.Repeat("d", 64), Ready: &teamruntime.SnajpagentRosterReady{}},
		}},
	}
	server := &Server{}
	request := teamRequestBody{To: "implementer0", Message: "Private task", MessageID: "12345678-1234-4234-8234-123456789abd"}
	if err := server.assignSnajpagentTeamMember(t.Context(), operation, request); !errors.Is(err, errSnajpagentTeamNativeIRCRequired) ||
		operation.store != nil {
		t.Fatalf("Full assignment crossed the pre-delivery refusal: %v", err)
	}
	for _, invalid := range []teamRequestBody{
		{To: "implementer1", Message: request.Message, MessageID: request.MessageID},
		{To: request.To, Message: "", MessageID: request.MessageID},
		{To: request.To, Message: request.Message, MessageID: request.MessageID, From: "implementer0"},
	} {
		if err := server.assignSnajpagentTeamMember(t.Context(), operation, invalid); !errors.Is(err, teamruntime.ErrSnajpagentTeamPolicy) {
			t.Fatalf("invalid assignment got a capability response: %v", err)
		}
	}
	operation.config.Check = func(context.Context, *os.File, bool) error { return teamruntime.ErrSnajpagentTeamHeld }
	if err := server.assignSnajpagentTeamMember(t.Context(), operation, request); !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) {
		t.Fatalf("withdrawn authority got a capability response: %v", err)
	}
}

func TestSnajpagentTeamThreadDeadline(t *testing.T) {
	for _, tc := range []struct {
		name          string
		archived      bool
		bindingChange func(*session.BackendBinding)
		parentBudget  time.Duration
		want          time.Duration
	}{
		{name: "archived six writers", archived: true, want: 30 * time.Second},
		{name: "live six writers", want: 8 * time.Second},
		{name: "earlier caller", archived: true, parentBudget: 6 * time.Second, want: 6 * time.Second},
		{name: "wrong size", archived: true, want: 8 * time.Second,
			bindingChange: func(b *session.BackendBinding) { b.Conversations = b.Conversations[:5] }},
		{name: "incomplete member", archived: true, want: 8 * time.Second,
			bindingChange: func(b *session.BackendBinding) { b.Conversations[5].State = "creating" }},
		{name: "wrong lead order", archived: true, want: 8 * time.Second,
			bindingChange: func(b *session.BackendBinding) {
				b.Conversations[0], b.Conversations[1] = b.Conversations[1], b.Conversations[0]
			}},
		{name: "wrong backend", archived: true, want: 8 * time.Second,
			bindingChange: func(b *session.BackendBinding) { b.Backend = "pi" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				binding := session.BackendBinding{Backend: "snajpagent", State: "ready", Revision: 13}
				for _, address := range []string{"lead", "implementer1", "implementer2", "implementer3", "implementer4", "implementer5"} {
					binding.Conversations = append(binding.Conversations, session.BackendConversation{Address: address, State: "ready", NativeID: address})
				}
				if tc.bindingChange != nil {
					tc.bindingChange(&binding)
				}
				started := time.Now()
				parent := t.Context()
				if tc.parentBudget != 0 {
					var cancel context.CancelFunc
					parent, cancel = context.WithTimeout(parent, tc.parentBudget)
					defer cancel()
				}
				parent, stop := context.WithCancel(parent)
				defer stop()
				ctx, cancel := snajpagentTeamThreadContext(parent, tc.archived, binding)
				defer cancel()
				if tc.want == 30*time.Second {
					// These are two stopped inspections and one bounded pager.
					time.Sleep(2*2599*time.Millisecond + 8*time.Second)
					if ctx.Err() != nil {
						t.Fatalf("archived member expired before the modeled page: %v", ctx.Err())
					}
					stoppedParent, interrupt := context.WithCancel(parent)
					interrupted, finish := snajpagentTeamThreadContext(stoppedParent, tc.archived, binding)
					defer finish()
					interrupt()
					if !errors.Is(interrupted.Err(), context.Canceled) || ctx.Err() != nil {
						t.Fatal("caller cancellation did not reach the selected read")
					}
				}
				deadline, _ := ctx.Deadline()
				if got := deadline.Sub(started); got != tc.want {
					t.Fatalf("budget = %v, want %v", got, tc.want)
				}
				time.Sleep(time.Until(deadline))
				<-ctx.Done()
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Fatalf("thread deadline error = %v", ctx.Err())
				}
			})
		})
	}
}

func TestSnajpagentTeamOperatorRequiresIndependentTransport(t *testing.T) {
	binding := session.BackendBinding{Backend: "snajpagent", Workspace: t.TempDir(), Slug: "2026-12-13-team",
		State: "ready", Revision: 3, SessionIncarnation: "session", CreationReceiptID: "receipt",
		Conversations: []session.BackendConversation{{Address: "lead", State: "ready", Incarnation: "lead", NativeID: "native"}}}
	scope := SnajpagentTeamScopeKey(binding)
	if scope == "" {
		t.Fatal("original ready lead did not produce scope")
	}
	binding.Revision++
	binding.Conversations = append(binding.Conversations, session.BackendConversation{Address: "implementer0", State: "creating"})
	if SnajpagentTeamScopeKey(binding) != scope {
		t.Fatal("a member reservation rotated the original lead scope")
	}
	binding.CreationReceiptID = "replacement"
	if SnajpagentTeamScopeKey(binding) == scope {
		t.Fatal("a replacement reused the original lead scope")
	}

	type requestIdentity struct{}
	original := context.WithValue(t.Context(), requestIdentity{}, true)
	r := httptest.NewRequestWithContext(original, http.MethodPost, "https://workspace.example/api/sessions/2026-12-13-team/team", nil)
	r.Header.Set("Origin", "https://workspace.example")
	r.Header.Set(SnajpagentTeamScopeHeader, scope)
	s := &Server{config: Config{SnajpagentNew: &SnajpagentNewServices{CheckTeam: func(context.Context) error { return nil }}}}
	if s.checkSnajpagentTeamOperator(t.Context(), r) == nil {
		t.Fatal("package compatibility and caller headers granted operator admission")
	}
	withdrawn := errors.New("fixture transport authority withdrawn")
	s.config.SnajpagentNew.CheckOperator = func(ctx context.Context) error {
		if ctx.Value(requestIdentity{}) != true {
			t.Fatal("operator check did not receive the original request")
		}
		return withdrawn
	}
	if !errors.Is(s.checkSnajpagentTeamOperator(t.Context(), r), withdrawn) {
		t.Fatal("transport withdrawal did not hold the action")
	}
}

func TestSnajpagentIRCGrantRequiresBothCurrentOwners(t *testing.T) {
	lead := sessionlaunch.LeadCustody{Owner: ownerlaunch.Owner{SessionID: strings.Repeat("1", 32), InstanceID: strings.Repeat("2", 32)}}
	member := teamruntime.SnajpagentReadyMember{
		Caller:    teamruntime.SnajpagentTeamCaller{Member: "implementer0", Incarnation: strings.Repeat("a", 64)},
		WorkerRef: supervisor.WorkerRequestRef{AddID: "12345678-1234-4234-8234-123456789012"},
		Worker: supervisor.WorkerReceipt{Owner: ownerlaunch.Owner{SessionID: strings.Repeat("3", 32), InstanceID: strings.Repeat("4", 32)},
			PreviousOwner: ownerlaunch.Owner{SessionID: strings.Repeat("3", 32), InstanceID: strings.Repeat("5", 32)}},
	}
	grant := teamruntime.SnajpagentIRCGrant{LeadSession: lead.Owner.SessionID, LeadInstance: lead.Owner.InstanceID,
		Member: member.Caller.Member, MemberIncarnation: member.Caller.Incarnation, AddID: member.WorkerRef.AddID,
		MemberSession: member.Worker.Owner.SessionID, MemberInstance: member.Worker.Owner.InstanceID}
	if !matchesSnajpagentIRCGrant(grant, lead, member) {
		t.Fatal("the current pair did not match")
	}
	grant.MemberInstance = member.Worker.PreviousOwner.InstanceID
	if matchesSnajpagentIRCGrant(grant, lead, member) {
		t.Fatal("a mixed current and original pair matched")
	}
	grant.MemberInstance, grant.LeadInstance = member.Worker.Owner.InstanceID, strings.Repeat("6", 32)
	if matchesSnajpagentIRCGrant(grant, lead, member) {
		t.Fatal("a replaced lead matched")
	}
}

func TestSnajpagentMemberHistoryScopeRotatesAcrossArchiveAndResume(t *testing.T) {
	s := &Server{snajpagentHistory: &snajpagentHistoryRuntime{}}
	member := teamruntime.SnajpagentRosterMember{AddID: "12345678-1234-4234-8234-123456789012", Incarnation: strings.Repeat("a", 64),
		Ready: &teamruntime.SnajpagentRosterReady{SessionID: strings.Repeat("b", 32), InstanceID: strings.Repeat("c", 32)}}
	roster := &teamruntime.SnajpagentRoster{Workspace: t.TempDir(), Slug: "2026-12-13-example", RootCreationID: strings.Repeat("d", 64), Revision: 2}
	active := s.snajpagentTeamMemberScope(roster, member, strings.Repeat("1", 32))
	archived := s.snajpagentTeamMemberScope(roster, member, strings.Repeat("2", 64))
	resumed := s.snajpagentTeamMemberScope(roster, member, strings.Repeat("3", 32))
	if active == "" || archived == "" || resumed == "" || active == archived || active == resumed || archived == resumed {
		t.Fatal("a replaced custody reused a protected member scope")
	}
}

func TestSnajpagentSelectedMemberThreadUsesQualifiedReaderAndOwnTiming(t *testing.T) {
	ctx := t.Context()
	workspace, stateRoot, authorityDir, writer := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	const slug = "2026-12-18-team"
	openLock := func(path string) *os.File {
		t.Helper()
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	scope := SnajpagentReceiptScope{WorkspaceName: "fixture", Workspace: workspace, Slug: slug, UserStateRoot: stateRoot}
	ref := agentbackend.SessionRef{Workspace: workspace, Slug: slug, Incarnation: planDigest("fixture team")}
	lead := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	grant := &snajpagentHistoryGrant{ctx: ctx, audience: snajpagentHistoryAudience{
		receipt: scope, handle: agentbackend.ExecutionHandle{Generation: lead.InstanceID,
			Conversation: agentbackend.ConversationRef{Session: ref, Member: "lead"}},
	}}
	grant.helpers = history.NewHelperPool()
	t.Cleanup(grant.helpers.Close)
	roster := &teamruntime.SnajpagentRoster{Revision: 4, Workspace: workspace, Slug: slug}
	access := true
	op := &SnajpagentTeamScope{
		config: SnajpagentTeamConfig{Scope: scope, PackageRoot: writer, AuthorityDir: authorityDir,
			Check: func(ctx context.Context, _ *os.File, _ bool) error {
				if !access {
					return teamruntime.ErrSnajpagentTeamHeld
				}
				return ctx.Err()
			}},
		transition: openLock(filepath.Join(stateRoot, "transition.lock")),
		runtime:    openLock(filepath.Join(authorityDir, slug+".lock")),
		Roster:     roster, Custody: sessionlaunch.LeadCustody{Owner: lead},
	}
	services := &snajpagentProtectedHistoryServices{paging: true, turns: true}
	s := &Server{markdown: goldmark.New(), sanitizer: bluemonday.UGCPolicy(), snajpagentHistory: &snajpagentHistoryRuntime{
		key: [32]byte{1}, services: SnajpagentHistoryServices{protected: services},
		grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{scope: grant},
	}}
	bound := history.Watermark{Sequence: 20, End: 6400, SHA256: planDigest("fixture bound")}
	var previousScope string
	var previousCursor backend.HistoryCursor
	for _, current := range []struct {
		address, letter  string
		working, startup bool
	}{
		{"implementer0", "c", false, true},
		{"implementer1", "d", true, true},
		{"implementer2", "e", false, false},
	} {
		member := teamruntime.SnajpagentRosterMember{
			Selection: teamruntime.MemberSpec{Address: current.address}, Incarnation: planDigest(current.address),
			PackageRoot: writer, AddID: current.address, Ready: &teamruntime.SnajpagentRosterReady{
				SessionID: strings.Repeat(current.letter, 32), InstanceID: planDigest(current.address)[:32],
			},
		}
		owner := ownerlaunch.Owner{SessionID: member.Ready.SessionID, InstanceID: member.Ready.InstanceID}
		turn := planDigest(member.Incarnation)[:32]
		startup := sessionview.StartupAnchor{Sequence: 1, End: 240, SHA256: planDigest("startup cut"), ContextSHA256: planDigest("startup context")}
		identity := backend.Identity{BackendID: "snajpagent", ConversationID: owner.SessionID, Generation: owner.InstanceID, Directory: filepath.Join(workspace, current.address)}
		proof := teamruntime.SnajpagentReadyMember{Caller: teamruntime.SnajpagentTeamCaller{
			Session: ref, Member: current.address, Incarnation: member.Incarnation, Identity: identity,
		}, Worker: supervisor.WorkerReceipt{Owner: owner}, Startup: &startup}
		if !current.startup {
			proof.Startup = nil
			proof.FirstInput = sessionview.Receipt{RequestID: strings.Repeat("e", 32), Sequence: 5, Event: "input_received", Status: sessionview.Committed}
		}
		memberScope := s.snajpagentTeamMemberScope(roster, member, lead.InstanceID)
		reader, checks, reads, closes := filepath.Join(workspace, "matched-reader"), 0, 0, 0
		swapReader, moveCut, lostPin, replacedJournal := false, false, false, false
		observes := 0
		var readErr error
		services.activityReader = func(executable string) bool { return executable == reader }
		services.openReader = func(ctx context.Context, executable string) (string, error) {
			checks++
			if executable != filepath.Join(writer, "bin", "snajpagent") {
				t.Fatalf("reader was selected for the wrong writer: %s", executable)
			}
			if swapReader && checks > 1 {
				return reader + "-replacement", nil
			}
			return reader, ctx.Err()
		}
		services.open = func(ctx context.Context, _ *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
			if req.reader != reader || req.ref.Member != current.address || req.ref.NativeID != owner.SessionID || req.owner != owner ||
				req.dotdir != identity.Directory || !req.turns || !req.paging || req.initialID != proof.FirstInput.RequestID ||
				req.initialSequence != proof.FirstInput.Sequence || req.startup.Valid() != current.startup {
				t.Fatalf("member source received a different owner, reader or anchor: %+v", req)
			}
			snapshot := ownerlaunch.JournalSnapshot{
				Dotdir: req.dotdir, Executable: req.executable, Owner: req.owner,
				Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2},
				Journal:   ownerlaunch.JournalFileID{Device: 1, Inode: 3},
				Sequence:  bound.Sequence, End: bound.End, SHA256: bound.SHA256,
			}
			if replacedJournal {
				snapshot.Journal.Inode++
			}
			return snajpagentPinnedHistory{
				bound: bound, snapshot: snapshot, active: current.working, close: func() { closes++ }, recheck: context.Context.Err,
				observe: func(ctx context.Context) (sessionview.State, error) {
					observes++
					if lostPin {
						return sessionview.State{}, history.ErrSourceLost
					}
					state := sessionview.State{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
					if moveCut {
						state.Sequence++
						state.End += 240
						state.SHA256 = planDigest("later cut")
					}
					return state, ctx.Err()
				},
				source: protectedHistorySourceFunc(func(ctx context.Context, request history.PageRequest) (history.NativePage, error) {
					reads++
					newest := request.Before == bound.Sequence+1
					if request.Timing != newest || request.Activity != newest || request.Target != req.ref {
						t.Fatalf("member page requested timing or source from a different scope: %+v", request)
					}
					if readErr != nil {
						return history.NativePage{}, readErr
					}
					page := history.NativePage{Target: request.Target, Watermark: request.Watermark, Rows: []history.Row{
						{ID: turn + "/0", Role: "assistant", Text: "**" + current.address + "** [masked]"},
					}}
					if newest {
						page.More, page.NextBefore = true, 10
						page.Timing = history.TurnTiming{TurnID: turn, StartedAtMS: 100}
						if current.working {
							page.Activity = history.TurnActivity{TurnID: turn, Messages: 1, ToolCalls: 2}
						} else {
							page.Timing.CompletedAtMS = 200
						}
					}
					return page, ctx.Err()
				}),
			}, nil
		}
		requestStep := func(ctx context.Context, cursor backend.HistoryCursor, handle string, before func()) (*protectedHistoryResponse, bool) {
			t.Helper()
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(), before: before}
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/sessions/"+slug+"/team-thread?member="+current.address, nil)
			id := identity
			id.ScopeKey = memberScope
			id.Generation = planDigest(id.Generation)
			request := snajpagentProtectedSourceRequest{
				dotdir: identity.Directory, executable: filepath.Join(writer, "bin", "snajpagent"), owner: owner,
				ref: agentbackend.ConversationRef{Session: ref, Backend: snajpagentNewBackend,
					Member: current.address, Incarnation: member.Incarnation, NativeID: owner.SessionID},
				initialID: proof.FirstInput.RequestID, initialSequence: proof.FirstInput.Sequence,
				paging: true, turns: true,
			}
			if proof.Startup != nil {
				request.startup = *proof.Startup
			}
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				s.serveSnajpagentReadyMemberThread(r.Context(), w, r, op, grant, id, request, cursor, proof, handle)
			})
			return w, recordProtectedHistoryAbort(handler, w, r)
		}
		request := func(cursor backend.HistoryCursor) *protectedHistoryResponse {
			t.Helper()
			w, aborted := requestStep(ctx, cursor, "", nil)
			if aborted {
				t.Fatal("one-shot member request unexpectedly aborted")
			}
			return w
		}
		if previousScope == "" {
			readErr = context.DeadlineExceeded
			unproved := request("")
			if unproved.Code != http.StatusNotFound || unproved.Header().Get("X-Workspace-History-Retry") != "" || observes != 0 {
				t.Fatal("an unpublished member cut allowed retry retention")
			}
			readErr, reads, closes = nil, 0, 0
		}
		w := request("")
		var page struct {
			Member     string
			Transcript backend.TranscriptPage
		}
		if w.Code != http.StatusOK || w.flushes != 1 || checks < 2 || closes != 1 || reads != 1 || observes != 0 ||
			w.Header().Get(snajpagentSendFrontierHeader) != "" || w.Header().Get(snajpagentHistoryMarkdownHeader) != "1" ||
			json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Member != current.address || page.Transcript.ThreadID != memberScope ||
			page.Transcript.Status != "unknown" || page.Transcript.OlderCursor == nil || len(page.Transcript.Entries) != 1 ||
			!strings.Contains(page.Transcript.Entries[0].HTML, "<strong>"+current.address+"</strong> [masked]") {
			t.Fatalf("member scope publication = %d, rows=%d, checks=%d", w.Code, len(page.Transcript.Entries), checks)
		}
		sample := grant.memberTiming.load(roster.Revision, memberScope).timing
		if sample == nil || sample.owner != owner || sample.bound != bound || grant.timing.Load() != nil {
			t.Fatal("member page did not publish an isolated timing sample after flush")
		}
		state := sessionview.State{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256, ActiveTurnID: turn}
		snapshot := backend.ActivitySnapshot{CurrentState: "idle", ObservedAtMS: 350}
		if current.working {
			snapshot.CurrentState, snapshot.CurrentTurnID = "working", turn
			state.Active = true
		}
		counts := sample.apply(&snapshot, owner, state, true)
		if (counts == snajpagentTurnCountsExact) != current.working || current.working && (snapshot.StartedAtMS != 100 || snapshot.ToolCalls != 2) ||
			!current.working && snapshot.StateSinceMS != 200 {
			t.Fatal("sample did not match the selected owner's STATE")
		}
		if earlier := request(*page.Transcript.OlderCursor); earlier.Code != http.StatusOK || grant.memberTiming.load(roster.Revision, memberScope).timing != sample {
			t.Fatal("member Older changed its Newest observation")
		}
		if previousScope != "" {
			if wrong := request(previousCursor); wrong.Code != http.StatusNotFound {
				t.Fatal("another peer's cursor was accepted")
			}
			other := backend.ActivitySnapshot{CurrentState: "working", ObservedAtMS: 350}
			grant.memberTiming.load(roster.Revision, previousScope).timing.apply(&other, owner, state, true)
			if other.StartedAtMS != 0 {
				t.Fatal("previous member's sample reached the current activity")
			}
		}
		readErr = context.DeadlineExceeded
		for _, cursor := range []backend.HistoryCursor{"", *page.Transcript.OlderCursor} {
			priorReads, priorObserves := reads, observes
			retry := request(cursor)
			if retry.Code != http.StatusServiceUnavailable || retry.flushes != 1 || reads != priorReads+1 || observes != priorObserves+3 ||
				retry.Header().Get("X-Workspace-History-Retry") != "1" || strings.TrimSpace(retry.Body.String()) != "{}" ||
				retry.Header().Get(snajpagentSendFrontierHeader) != "" || grant.memberTiming.load(roster.Revision, memberScope).timing != sample {
				t.Fatalf("member timeout response = %d, flushes=%d, reads=%d, observations=%d", retry.Code, retry.flushes, reads-priorReads, observes-priorObserves)
			}
		}

		deniedRetry := func(cause string) {
			t.Helper()
			denied := request("")
			if denied.Code != http.StatusNotFound || denied.Header().Get("X-Workspace-History-Retry") != "" {
				t.Fatalf("member History allowed retry retention after %s: %d", cause, denied.Code)
			}
		}
		access = false
		deniedRetry("access withdrawal")
		access, lostPin = true, true
		deniedRetry("lost pin")
		lostPin, moveCut = false, true
		deniedRetry("changed cut")
		moveCut, replacedJournal = false, true
		deniedRetry("replaced journal")
		replacedJournal = false
		delete(s.snajpagentHistory.grants, scope)
		deniedRetry("grant withdrawal")
		s.snajpagentHistory.grants[scope] = grant
		readErr = history.ErrHelperUnavailable
		deniedRetry("generic helper hold")

		previousScope, previousCursor = memberScope, *page.Transcript.OlderCursor
		readErr = context.DeadlineExceeded
		checks, swapReader = 0, true
		if withdrawn := request(""); withdrawn.Code != http.StatusNotFound || grant.memberTiming.load(roster.Revision, memberScope).timing != sample {
			t.Fatal("changed native reader published rows or a new timing sample")
		}
		if current.address != "implementer0" {
			continue
		}
		swapReader = false
		services.readStepReader = func(path string) bool { return path == reader }
		token := strings.Repeat("a", 64)
		readErr = &history.ReadProgress{Continuation: token}
		w, aborted := requestStep(ctx, "", "1", nil)
		if aborted || w.Code != http.StatusAccepted || w.flushes != 1 ||
			w.Body.String() != `{"continuation":"`+token+`"}`+"\n" ||
			grant.memberTiming.load(roster.Revision, memberScope).timing != sample {
			t.Fatal("member progress changed the terminal page or timing contract")
		}
		for name := range w.Result().Header {
			if strings.HasPrefix(name, "X-Workspace-") {
				t.Fatalf("member progress published scoped terminal metadata: %s", name)
			}
		}
		priorReads := reads
		w, aborted = requestStep(ctx, *page.Transcript.OlderCursor, token, nil)
		if aborted || w.Code != http.StatusNotFound || reads != priorReads || w.flushes != 0 {
			t.Fatal("unbound continuation reached the member source")
		}
		w, aborted = requestStep(ctx, "", "1", func() { access = false })
		access = true
		if !aborted || w.flushes != 0 {
			t.Fatal("member progress was flushed after access withdrawal")
		}
		canceled, cancel := context.WithCancel(ctx)
		w, aborted = requestStep(canceled, "", "1", cancel)
		cancel()
		if !aborted || w.flushes != 0 {
			t.Fatal("canceled member progress reached flush")
		}
		readErr = nil
		w, aborted = requestStep(ctx, "", "1", nil)
		if aborted || w.Code != http.StatusOK || w.flushes != 1 || !strings.Contains(w.Body.String(), "[masked]") {
			t.Fatal("qualified terminal member page changed the one-shot contract")
		}
	}
}

func TestSnajpagentMemberActivityPublishesWithoutLateOffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		offer := snajpagentSampleMemberOffer(ctx, func(offerCtx context.Context) string {
			<-offerCtx.Done()
			// A timed-out enrollment subprocess can still be draining.
			time.Sleep(100 * time.Millisecond)
			return "expired-offer"
		})
		deadline, _ := ctx.Deadline()
		if offer != "" || time.Until(deadline) != snajpagentMemberOfferRefreshReserve+snajpagentTeamPublishReserve {
			t.Fatalf("late offer = %q, publication budget = %s", offer, time.Until(deadline))
		}
		var server Server
		row := teamActivity{Address: "implementer0", Snapshot: &backend.ActivitySnapshot{
			CurrentState: "idle", StateSinceMS: 100, ObservedAtMS: 101,
		}}
		response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		server.publishSnajpagentMemberActivity(ctx, response, row, "0", offer, "", context.Context.Err, nil)
		var body struct{ Members []teamActivity }
		if response.Code != http.StatusOK || response.flushes != 1 ||
			response.Result().Header.Get(snajpagentSendFrontierHeader) != "" ||
			json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Members) != 1 ||
			body.Members[0].Snapshot == nil || body.Members[0].Snapshot.StateSinceMS != 100 {
			t.Fatalf("late optional proof lost Idle timing: %d %s", response.Code, response.Body)
		}

		response = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		func() {
			defer func() {
				if got := recover(); got != http.ErrAbortHandler {
					t.Fatalf("withdrawn authority did not abort publication: %v", got)
				}
			}()
			server.publishSnajpagentMemberActivity(ctx, response, row, "0", "withdrawn-offer", snajpagentTurnCountsSampled,
				func(context.Context) error { return sessionlaunch.ErrHeld }, nil)
		}()
		if response.Header().Get(snajpagentSendFrontierHeader) != "" || response.flushes != 0 || response.Body.Len() != 0 {
			t.Fatal("withdrawn authority published headers or body")
		}

		cancel()
		response = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		server.publishSnajpagentMemberActivity(ctx, response, row, "0", "canceled-offer", snajpagentTurnCountsExact, context.Context.Err, nil)
		if response.Code != http.StatusServiceUnavailable || response.Result().Header.Get(snajpagentSendFrontierHeader) != "" {
			t.Fatal("canceled publication did not withhold the offer")
		}
	})
}

func TestWarmMemberOfferFitsSelectedActivityRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		var offer string
		err := withSnajpagentMemberActivitySample(ctx, func(ctx context.Context) (teamruntime.SnajpagentReadyMember, error) {
			time.Sleep(2 * time.Second)
			return teamruntime.SnajpagentReadyMember{}, ctx.Err()
		}, func(native context.Context, _ teamruntime.SnajpagentReadyMember) error {
			time.Sleep(150 * time.Millisecond)
			if err := native.Err(); err != nil {
				return err
			}
			offer = snajpagentSampleMemberOffer(ctx, func(ctx context.Context) string {
				select {
				case <-time.After(time.Second):
					return "verified-offer"
				case <-ctx.Done():
					return ""
				}
			})
			return nil
		})
		if err != nil || offer != "verified-offer" || ctx.Err() != nil {
			t.Fatalf("offer=%q sample=%v request=%v", offer, err, ctx.Err())
		}
	})
}

func TestSnajpagentMemberActivitySamplesAfterSelectedProof(t *testing.T) {
	for _, mode := range []string{"delayed proof", "caller cancelled", "proof withdrawn"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), snajpagentTeamReadTimeout)
			defer cancel()
			owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
			proof := teamruntime.SnajpagentReadyMember{
				Caller: teamruntime.SnajpagentTeamCaller{Member: "implementer0"},
				Worker: supervisor.WorkerReceipt{Owner: owner},
			}
			verified, sampled := 0, 0
			err := withSnajpagentMemberActivitySample(ctx, func(parent context.Context) (teamruntime.SnajpagentReadyMember, error) {
				verified++
				switch mode {
				case "caller cancelled":
					cancel()
				case "proof withdrawn":
					return proof, teamruntime.ErrSnajpagentTeamHeld
				default:
					return proof, delayProtectedHostInspect(parent)
				}
				return proof, nil
			}, func(native context.Context, selected teamruntime.SnajpagentReadyMember) error {
				sampled++
				parentDeadline, _ := ctx.Deadline()
				deadline, ok := native.Deadline()
				if !ok || !deadline.Before(parentDeadline) || selected.Caller.Member != proof.Caller.Member || selected.Worker.Owner != owner {
					t.Fatal("native selected member escaped the Team proof or its shorter sample budget")
				}
				socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					if err := w.hello(owner.SessionID, owner.InstanceID); err != nil {
						return err
					}
					if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
						"seq": 2, "end": 200, "sha256": planDigest("member-cut"), "schema": 4,
						"active": false, "managed_new_off_v1": 1,
						"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
					}}); err != nil {
						return err
					}
					return w.closed()
				})
				defer awaitInitialInputPeer(t, done)
				client, err := sessionview.Dial(native, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
				if err != nil {
					return err
				}
				defer client.Close()
				recheck := func(ctx context.Context) error { return ctx.Err() }
				snapshot, state, _, err := readSnajpagentMemberActivity(native, client, recheck, "", "", selected.Worker.Owner, "", "selected-member-scope")
				if err != nil || snapshot.ThreadID != "selected-member-scope" || snapshot.CurrentState != "idle" || state.Sequence != 2 || state.SHA256 != planDigest("member-cut") {
					t.Fatalf("read selected-member activity = %+v, %v", snapshot, err)
				}
				return recheck(native)
			})
			if mode == "delayed proof" {
				if err != nil || verified != 1 || sampled != 1 {
					t.Fatalf("delayed selected proof = %v, proof calls %d, native samples %d", err, verified, sampled)
				}
			} else if err == nil || verified != 1 || sampled != 0 {
				t.Fatalf("failed selected proof = %v, proof calls %d, native samples %d", err, verified, sampled)
			}
		})
	}
}

func TestSnajpagentLiveRoomRecoveryGeneration(t *testing.T) {
	generation := strings.Repeat("a", 32)
	id := strings.Repeat("b", 32)
	for _, test := range []struct {
		action, address, message, handle string
		retained, want                   bool
	}{
		{action: "irc-status", address: "lead", want: true},
		{action: "irc-read", address: "lead", want: true},
		{action: "irc-send", address: "lead", message: id, want: true},
		{action: "irc-lookup", address: "lead", message: id, want: true},
		{action: "irc-read", address: "lead", message: id},
		{action: "irc-read", address: "lead", handle: "read-step"},
		{action: "irc-lookup", address: "lead", message: "inexact"},
		{action: "irc-status", address: "peer"},
		{action: "irc-read", address: "lead", retained: true},
		{action: "irc-enable", address: "lead"},
		{action: "irc-disable", address: "lead"},
		{action: "assign", address: "lead", message: id},
	} {
		request := teamRequestBody{Action: test.action, Address: test.address, MessageID: test.message,
			IRC: &teamIRCRequest{Generation: generation, Retained: test.retained}}
		got := snajpagentLiveRoomRecoveryGeneration(request, test.handle)
		if (test.want && got != generation) || (!test.want && got != "") {
			t.Errorf("%+v: authorized generation %q", test, got)
		}
		request.IRC.Generation = "inexact"
		if got := snajpagentLiveRoomRecoveryGeneration(request, test.handle); got != "" {
			t.Errorf("%+v: accepted inexact generation %q", test, got)
		}
	}
}

func TestSnajpagentRetainedIRCRejectsMutationFieldsBeforeAdmission(t *testing.T) {
	for _, test := range []teamRequestBody{
		{Action: "irc-send", IRC: &teamIRCRequest{Retained: true}},
		{Action: "irc-lookup", IRC: &teamIRCRequest{Retained: true}},
		{Action: "irc-read", IRC: &teamIRCRequest{Retained: true, Generation: "live"}},
		{Action: "irc-read", Role: "agent", IRC: &teamIRCRequest{Retained: true}},
		{Action: "irc-read", From: "lead", IRC: &teamIRCRequest{Retained: true}},
		{Action: "irc-read", MessageID: "original", IRC: &teamIRCRequest{Retained: true}},
		{Action: "irc-status", IRC: &teamIRCRequest{Retained: true, Before: 9}},
		{Action: "irc-status", IRC: &teamIRCRequest{Retained: true, Route: "live"}},
	} {
		s := &Server{}
		if err := s.snajpagentIRCAction(t.Context(), nil, SnajpagentTeamConfig{}, test, ""); err != teamruntime.ErrSnajpagentTeamPolicy {
			t.Fatalf("%s reached retained admission: %v", test.Action, err)
		}
	}
}

func TestSnajpagentRetainedIRCSelectorBindsOriginalSeatAndPage(t *testing.T) {
	s := &Server{snajpagentHistory: &snajpagentHistoryRuntime{key: [32]byte{1}}}
	roster := teamruntime.SnajpagentRoster{Workspace: t.TempDir(), Slug: "2026-12-16-team",
		SessionIncarnation: "session", RootCreationID: "root"}
	caller := teamruntime.SnajpagentTeamCaller{Session: roster.Scope(), Member: "lead", Incarnation: "lead"}
	owner := ownerlaunch.Owner{SessionID: "native", InstanceID: "writer"}
	route := sessionview.IRCObservation{Endpoint: snajpagentTeamIRCEndpoint(roster),
		Route: sessionview.IRCRoute{Connection: "connection", Conversation: "first", Identity: "operator", Generation: 1, Peer: "agent_peer"}}
	cut := sessionview.DirectWatermark{Sequence: 11, End: 4000, SHA256: "cut"}
	base := s.snajpagentRetainedIRCView(snajpagentRetainedIRCSeat(caller, roster.RootCreationID, "", owner), route, cut)
	if base.Key == base.Token || base.Peer != "agent_peer" || base.Identity != "operator" || base.CanSend || base.Connected {
		t.Fatalf("retained route projection = %+v", base)
	}
	for _, name := range []string{"workspace", "slug", "incarnation", "root", "seat", "Add", "native session", "successor",
		"same peer second conversation", "generation", "endpoint", "current boundary", "connectivity"} {
		t.Run(name, func(t *testing.T) {
			next, original, addID, writer, query, watermark := caller, roster.RootCreationID, "", owner, route, cut
			switch name {
			case "workspace":
				next.Session.Workspace = t.TempDir()
			case "slug":
				next.Session.Slug = "2026-12-16-fork"
			case "incarnation":
				next.Session.Incarnation = "replacement"
			case "root":
				original = "different"
			case "seat":
				next.Member, next.Incarnation = "implementer0", "member"
			case "Add":
				addID = "member-add"
			case "native session":
				writer.SessionID = "other"
			case "successor":
				writer.InstanceID = "verified-successor"
			case "same peer second conversation":
				query.Route.Conversation = "second"
			case "generation":
				query.Route.Generation++
			case "endpoint":
				query.Endpoint = "team/another"
			case "current boundary":
				watermark.Sequence++
			case "connectivity":
				query.Connected = true
			}
			got := s.snajpagentRetainedIRCView(snajpagentRetainedIRCSeat(next, original, addID, writer), query, watermark)
			if (got.Token == base.Token) != (name == "connectivity") ||
				(got.Key == base.Key) != (name == "connectivity" || name == "current boundary") ||
				got.CanSend || got.Connected {
				t.Fatalf("retained selector did not preserve the expected scope for %s", name)
			}
		})
	}
}

func TestSnajpagentRetainedIRCPolicyLossSuppressesPublication(t *testing.T) {
	s := &Server{}
	rec := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	defer func() {
		if recovered := recover(); recovered != http.ErrAbortHandler || rec.Body.Len() != 0 || rec.flushes != 0 {
			t.Fatalf("private page crossed the publication boundary: abort %v, bytes %d, flushes %d",
				recovered, rec.Body.Len(), rec.flushes)
		}
	}()
	s.publishSnajpagentTeamJSON(t.Context(), rec, map[string]string{"text": "synthetic private row"},
		func(context.Context) error { return teamruntime.ErrSnajpagentTeamPolicy })
}

func TestSnajpagentPrimaryMemberDisplayScope(t *testing.T) {
	const primary, retained = "/primary", "/retained"
	installed := &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{PackageRoot: primary},
		RetainedPairedWriter: &SnajpagentPairedWriter{PackageRoot: retained}}
	s := &Server{}
	s.config.SnajpagentNew = installed
	const address = "implementer0"
	startup := sessionview.StartupAnchor{Sequence: 1, End: 240, SHA256: planDigest("startup"), ContextSHA256: planDigest("context")}
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	ready := teamruntime.SnajpagentReadyMember{Caller: teamruntime.SnajpagentTeamCaller{Member: address},
		Startup: &startup, Worker: supervisor.WorkerReceipt{Owner: owner}}
	member := teamruntime.SnajpagentRosterMember{Selection: teamruntime.MemberSpec{Address: address}, PackageRoot: primary,
		Ready: &teamruntime.SnajpagentRosterReady{SessionID: owner.SessionID, InstanceID: owner.InstanceID, Startup: &startup}}
	roster := &teamruntime.SnajpagentRoster{Revision: 4, Members: []teamruntime.SnajpagentRosterMember{member},
		RoomIRC: &teamruntime.SnajpagentIRCRoom{State: "enabled", RosterRevision: 4, Owners: []teamruntime.SnajpagentIRCRoomOwner{{
			Address: address, WorkerSHA256: inputdelivery.Digest(ready.WorkerRef), Session: owner.SessionID, Instance: owner.InstanceID,
		}}}}
	op := &SnajpagentTeamScope{config: SnajpagentTeamConfig{PackageRoot: primary}, Roster: roster}
	op.Custody.Spec.Descriptor.AppStorePath = primary
	op.Custody.Spec.Worker = supervisor.WorkerRequest{Action: supervisor.WorkerStart, FixedPrimarySelection: true, NativeTeamFallback: true}
	request := snajpagentProtectedSourceRequest{startup: startup, owner: owner, reader: "/reader", ref: agentbackend.ConversationRef{Member: address}}
	pin := snajpagentPinnedHistory{state: sessionview.State{Startup: startup}, observe: func(context.Context) (sessionview.State, error) {
		return sessionview.State{}, nil
	}}
	if _, ok := s.qualifiedSnajpagentMemberStartup(op, ready, request, pin, true); !ok {
		t.Fatal("original primary Startup member was excluded from display")
	}
	if _, ok := s.qualifiedSnajpagentMemberStartup(op, ready, request, pin, false); ok || installed.isRetainedPairedWriter(primary) {
		t.Fatal("display qualification expanded the retained action scope")
	}
	// The production Newest route takes the display pin first. A failed
	// receipt proof must stop there even though the strict source is readable.
	strictReads, opens := 0, 0
	pin.close, pin.recheck = func() {}, context.Context.Err
	pin.source = protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
		strictReads++
		return history.NativePage{Target: req.Target, Watermark: req.Watermark}, nil
	})
	s.snajpagentHistory = &snajpagentHistoryRuntime{services: SnajpagentHistoryServices{protected: &snajpagentProtectedHistoryServices{
		open: func(_ context.Context, _ *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
			opens++
			if req.memberDirect != nil {
				t.Fatal("primary Newest sent the strict evidence callback to the display pin")
			}
			return pin, nil
		},
	}}}
	request.memberDirect = func(context.Context, uint64) (*history.MemberDirectInputs, error) { return nil, nil }
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/sessions/fixture/team-thread?member="+address, nil)
	s.serveSnajpagentReadyMemberThread(t.Context(), w, r, op, &snajpagentHistoryGrant{}, backend.Identity{ScopeKey: "fixture"}, request, "", ready, "")
	if opens != 1 || strictReads != 0 || w.Code != http.StatusNotFound || w.Header().Get(snajpagentPublicHistoryHeader) != "" {
		t.Fatalf("primary selector published through an unproved receipt: opens=%d, strict=%d, status=%d", opens, strictReads, w.Code)
	}
	installed.PreviousPrimaryWriter = installed.PairedWriter
	installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: "/fresh"}
	installed.CheckOperator = context.Context.Err
	request.paging, request.turns = true, true
	for _, parked := range []bool{false, true} {
		original := installed.PreviousPrimaryWriter
		if parked {
			installed.SavedPrimaryWriter, installed.PreviousPrimaryWriter = original, nil
		}
		prefer := s.prefersSnajpagentPrimaryMemberDisplay(op, ready, request)
		if s.canRecoverSnajpagentMemberStrict(op, request, prefer, snajpagentMemberHistorySample{}) {
			t.Fatal("an unrelated writer was admitted to renewal recovery")
		}
		original.EarlierHistory = true
		if !s.canRecoverSnajpagentMemberStrict(op, request, prefer, snajpagentMemberHistorySample{}) ||
			s.canRecoverSnajpagentMemberStrict(op, request, false, snajpagentMemberHistorySample{}) ||
			s.canRecoverSnajpagentMemberStrict(op, request, prefer, snajpagentMemberHistorySample{display: &snajpagentPublicHistoryReader{}}) {
			t.Fatal("renewal recovery lost fresh, unselected D/H Newest scope")
		}
		original.EarlierHistory = false
	}
	if _, ok := s.qualifiedSnajpagentMemberStartup(op, ready, request, pin, true); !ok {
		t.Fatal("previous primary Startup member was excluded from display")
	}
	roster.Members[0].PackageRoot = installed.PairedWriter.PackageRoot
	if _, ok := s.qualifiedSnajpagentMemberStartup(op, ready, request, pin, true); ok {
		t.Fatal("previous primary display accepted a member from the fresh writer")
	}
	roster.Members[0].PackageRoot = primary
	roster.RoomIRC = nil
	if _, ok := s.qualifiedSnajpagentMemberStartup(op, ready, request, pin, true); ok {
		t.Fatal("primary display accepted an unproved Room")
	}
	op.Custody.Spec.Descriptor.AppStorePath, op.config.PackageRoot = retained, retained
	roster.Members[0].PackageRoot = retained
	for _, forDisplay := range []bool{false, true} {
		if _, ok := s.qualifiedSnajpagentMemberStartup(op, ready, request, pin, forDisplay); !ok {
			t.Fatal("retained reader qualification changed")
		}
	}
}

func TestSnajpagentMemberPublicProjectionPublication(t *testing.T) {
	scope := SnajpagentReceiptScope{Slug: "2026-12-18-team"}
	grant := &snajpagentHistoryGrant{audience: snajpagentHistoryAudience{receipt: scope}}
	s := &Server{snajpagentHistory: &snajpagentHistoryRuntime{grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{scope: grant}}}
	chosen := snajpagentMemberProjection{revision: 4, reader: snajpagentPublicHistoryReader{executable: "/original-reader"}}
	page := backend.TranscriptPage{Transcript: backend.Transcript{ThreadID: "member-scope", Status: "unknown"}}
	check := func(ctx context.Context) error { return ctx.Err() }
	publish := func(check func(context.Context) error, projection *snajpagentMemberProjection) *protectedHistoryResponse {
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		s.publishSnajpagentMemberPage(t.Context(), w, grant, "implementer0", page, check, nil, nil, projection)
		return w
	}
	denied := publish(func(context.Context) error { return history.ErrSourceLost }, &chosen)
	if denied.Code != http.StatusNotFound || denied.Header().Get(snajpagentPublicHistoryHeader) != "" ||
		grant.memberTiming.load(4, page.ThreadID).display != nil {
		t.Fatal("publication selected display without current proof")
	}
	accepted := publish(check, &chosen)
	if accepted.Code != http.StatusOK || accepted.flushes != 1 || accepted.Header().Get(snajpagentPublicHistoryHeader) != snajpagentPublicHistoryVersion {
		t.Fatal("member display projection was not confirmed through publication")
	}
	got := grant.memberTiming.load(4, page.ThreadID).display
	if got == nil || *got != chosen.reader || grant.memberTiming.load(4, "other-scope").display != nil || grant.publicReader.Load() != nil {
		t.Fatal("member display selection crossed its scope or affected lead")
	}
	wrong := chosen.reader
	wrong.executable += "-replacement"
	if grant.memberTiming.selectDisplay(4, page.ThreadID, wrong) || grant.memberTiming.selectDisplay(3, page.ThreadID, chosen.reader) {
		t.Fatal("member display selection accepted a changed reader or stale roster")
	}
	if grant.memberTiming.selectStrict(4, page.ThreadID, &wrong) {
		t.Fatal("strict return retired another witness")
	}
	strict := snajpagentMemberProjection{revision: 4, strict: true, prior: got}
	denied = publish(func(context.Context) error { return history.ErrSourceLost }, &strict)
	if denied.Code != http.StatusNotFound || grant.memberTiming.load(4, page.ThreadID).display != got {
		t.Fatal("denied strict Newest retired the display")
	}
	returned := publish(check, &strict)
	if latest := grant.memberTiming.load(4, page.ThreadID); returned.Code != http.StatusOK || returned.flushes != 1 ||
		returned.Header().Get(snajpagentPublicHistoryHeader) != snajpagentStrictHistoryVersion || latest.display != nil || !latest.strict {
		t.Fatal("proved strict Newest did not retire the display through publication")
	}
	if grant.memberTiming.selectStrictFrom(4, page.ThreadID, nil, true) {
		t.Fatal("a competing selection admitted renewal recovery")
	}
	grant.memberTiming.remember(4, page.ThreadID, snajpagentMemberHistorySample{
		timing: &snajpagentHistoryTiming{}, proof: snajpagentMemberHistoryProof{display: chosen.reader},
	})
	if grant.memberTiming.selectDisplay(4, page.ThreadID, chosen.reader) || grant.memberTiming.load(4, page.ThreadID).timing != nil {
		t.Fatal("late public response reinstated the retired reader or timing")
	}
}

func TestSnajpagentMemberPublicTimeoutRequiresPublishedProof(t *testing.T) {
	for _, loss := range []string{"none", "gateway key", "login", "access", "witness", "grant", "cut"} {
		t.Run(loss, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			config, gateway, login := filepath.Join(dir, "config.ini"), filepath.Join(dir, "key"), filepath.Join(dir, "codex.chatgpt.json")
			for _, name := range []string{config, gateway, login} {
				if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var auth unix.Stat_t
			if err := unix.Stat(dir, &auth); err != nil {
				t.Fatal(err)
			}
			files, err := sampleSnajpagentPublicHistoryFiles(config, gateway, dir, sessionview.ManagedAuthDirectory{
				Device: uint64(auth.Dev), Inode: auth.Ino,
			})
			if err != nil {
				t.Fatal(err)
			}
			scope := SnajpagentReceiptScope{Slug: "2026-12-18-team"}
			grant := &snajpagentHistoryGrant{audience: snajpagentHistoryAudience{receipt: scope}}
			s := &Server{snajpagentHistory: &snajpagentHistoryRuntime{grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{scope: grant}}}
			const revision = 4
			identity := backend.Identity{ScopeKey: "member-scope"}
			bound := history.Watermark{Sequence: 4, End: 640, SHA256: planDigest("verified cut")}
			display := snajpagentPublicHistoryReader{executable: "/paired-reader",
				witness: snajpagentPublicHistoryWitness{Schema: 1, AuthRevisionSHA256: planDigest("original revision")}}
			strict := snajpagentMemberHistoryProof{identity: identity, reader: display.executable,
				snapshot: ownerlaunch.JournalSnapshot{
					Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2}, Journal: ownerlaunch.JournalFileID{Device: 1, Inode: 3},
					Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256,
				},
			}
			proof := strict
			proof.display, proof.files = display, files
			witness := display.witness
			allowed := true
			observed := sessionview.State{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
			observe := func(ctx context.Context) (sessionview.State, error) {
				if !allowed || witness != display.witness || !files.unchanged() {
					return sessionview.State{}, history.ErrSourceLost
				}
				return observed, ctx.Err()
			}
			retry := func(proof snajpagentMemberHistoryProof) (*protectedHistoryResponse, bool) {
				w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
				return w, s.retrySnajpagentMemberPage(ctx, w, grant, revision, proof, bound, observe)
			}
			timing := &snajpagentHistoryTiming{bound: bound}
			grant.memberTiming.remember(revision, identity.ScopeKey, snajpagentMemberHistorySample{timing: timing, proof: strict})
			if _, ok := retry(proof); ok {
				t.Fatal("strict publication qualified a public retry")
			}
			if !grant.memberTiming.selectDisplay(revision, identity.ScopeKey, display) {
				t.Fatal("fixture could not reserve the public selection")
			}
			if _, ok := retry(proof); ok {
				t.Fatal("selected display qualified before public publication")
			}

			page := backend.TranscriptPage{Transcript: backend.Transcript{ThreadID: identity.ScopeKey, Status: "unknown"}}
			published := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			s.publishSnajpagentMemberPage(ctx, published, grant, "implementer0", page,
				func(ctx context.Context) error { _, err := observe(ctx); return err }, nil,
				func() {
					grant.memberTiming.remember(revision, identity.ScopeKey, snajpagentMemberHistorySample{timing: timing, proof: proof})
				}, &snajpagentMemberProjection{revision: revision, reader: display})
			if published.Code != http.StatusOK || published.flushes != 1 {
				t.Fatal("fixture could not publish the exact public cut")
			}
			if _, ok := retry(strict); ok {
				t.Fatal("public selection accepted the strict proof")
			}
			switch loss {
			case "gateway key", "login":
				name := gateway
				if loss == "login" {
					name = login
				}
				if err := os.WriteFile(name, []byte("changed fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			case "access":
				allowed = false
			case "witness":
				witness.AuthRevisionSHA256 = planDigest("different revision")
			case "grant":
				delete(s.snajpagentHistory.grants, scope)
			case "cut":
				observed.Sequence++
				observed.End++
			}
			reply, ok := retry(proof)
			if loss != "none" {
				if ok || reply.Header().Get("X-Workspace-History-Retry") != "" {
					t.Fatalf("public retry allowed after %s changed", loss)
				}
				return
			}
			if !ok || reply.Code != http.StatusServiceUnavailable || reply.flushes != 1 ||
				reply.Header().Get("X-Workspace-History-Retry") != "1" || reply.Header().Get(snajpagentPublicHistoryHeader) != "" ||
				strings.TrimSpace(reply.Body.String()) != "{}" || reply.Header().Get(snajpagentSendFrontierHeader) != "" {
				t.Fatalf("public retry was not empty and scoped: status=%d, flushes=%d", reply.Code, reply.flushes)
			}
		})
	}
}
