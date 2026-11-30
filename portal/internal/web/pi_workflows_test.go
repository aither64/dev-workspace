package web

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/piproviders"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

type piTeamWorkflowFixture struct{ *piCreationRuntimeFixture }

func (*piTeamWorkflowFixture) ReadMemberAdmission(context.Context, agentbackend.ConversationRef, string, string) (piruntime.ConversationState, piruntime.SubmissionStatus, error) {
	return piruntime.ConversationState{}, piruntime.SubmissionStatus{}, piruntime.ErrUnavailable
}

func TestPiTeamToolRegistrationMatchesNativeOrderedContract(t *testing.T) {
	s, _, runtime := newPiCreationFixture(t)
	s.config.PiCreation.Runtime = &piTeamWorkflowFixture{runtime}
	composition := newPiWorkflowComposition(s)
	if composition == nil || !slices.Equal(composition.tools, []string{"publish_plan", "report_to_lead", "request_user_input_async", "team_message"}) {
		t.Fatalf("native sorted registration: %+v", composition)
	}
	if runtime.creates != 0 || runtime.sends != 0 {
		t.Fatal("registration caused native effects")
	}
}

func piWorkflowGuardFixture(t *testing.T, s *Server) {
	t.Helper()
	piTeamPackageFixture(t, s)
	path := filepath.Join(s.config.PackageRoot, "share/workspace-portal/runtime-contract.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"piQuestionsSchema", "piPlanSchema", "hostCallbacks", "linearLineage", "workflowObservations"} {
		fields[key] = 1
	}
	fields["piToolPolicy"] = map[string]int{"policy": 1, "conversationSchema": 2}
	data, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.requirePiWorkflowGuards(); err != nil {
		t.Fatal(err)
	}
}

// The native external package cannot import another package's *_test helpers.
// The finite batch exports this one existing validated typed fixture instead of
// copying a catalog generator or adding a production constructor override.
func TestPiWorkflowExportNativeCatalogFixture(t *testing.T) {
	path := os.Getenv("PI_CENTRAL_CATALOG_FIXTURE")
	if path == "" {
		t.Skip("only the finite native composition batch exports its typed fixture")
	}
	preset := piCreationSoloPreset()
	switch mode := os.Getenv("PI_CENTRAL_CATALOG_MODE"); mode {
	case "", "solo":
	case "lead_reviewed":
		preset.ID = "lead_reviewed"
		preset.Members = []teamruntime.MemberSpec{{Role: "reviewer", Address: "reviewer0", Model: "p3-model", Effort: "high", Behavior: "reviewer", Purpose: "review", Access: "read_only"}}
	default:
		t.Fatal("unknown explicit catalog mode", mode)
	}
	preset.LeadModel = "p3-model"
	if preset.ID == "lead_reviewed" && os.Getenv("PI_CENTRAL_APP_ROOT") != "" {
		original, err := piproviders.LoadInstalled(os.Getenv("PI_CENTRAL_APP_ROOT"))
		if err != nil {
			t.Fatal(err)
		}
		selected := original.Default.Chain[0]
		if selected.Thinking != "high" {
			t.Fatal("retained fixture requires its exact high effort")
		}
		preset.LeadModel = selected.ModelID
		preset.Members[0].Model = selected.ModelID
	}
	preset.LeadInstructions = "Lead the fixture.\n/path/to/role.md\nKeep the literal café role.\n"
	installed := piCreationTeamCatalogFixture(t, preset)
	selected, err := teamruntime.FindCatalogPreset(*installed.Catalog, preset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if preset.ID == "lead_reviewed" && (len(selected.Members) != 1 || selected.Members[0].Address != "reviewer0" || selected.Members[0].Role != "reviewer" || selected.Members[0].Access != "read_only" || selected.Members[0].Model != preset.LeadModel || selected.Members[0].Effort != "high" || len(installed.Catalog.NativeAgentConfigs.Roles) != 2) {
		t.Fatal("wrong exact lead/reviewer native fixture", selected)
	}
	data, err := json.Marshal(installed.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPiWorkflowInitialPolicyUsesExactAccessAndFixedCeiling(t *testing.T) {
	tools := []string{"publish_plan", "request_user_input_async"}
	for _, access := range []string{"read_only", "workspace_write"} {
		initial, err := composePiWorkflowPolicy(access, "default", 1, tools)
		if err != nil || piruntime.ValidateToolPolicy(initial) != nil || initial.Revision != 1 || initial.Mode != "default" {
			t.Fatalf("initial %s: %#v %v", access, initial, err)
		}
		plan, err := composePiWorkflowPolicy(access, "plan", 2, tools)
		if err != nil || !slices.Equal(initial.RegisteredCeiling, plan.RegisteredCeiling) || slices.Contains(plan.Active, "bash") || slices.Contains(plan.Active, "edit") || slices.Contains(plan.Active, "write") {
			t.Fatalf("Plan changed its ceiling: %#v %v", plan, err)
		}
		if slices.Contains(initial.Active, "write") != (access == "workspace_write") {
			t.Fatal("saved access inferred or ignored")
		}
		if !slices.Contains(initial.Active, "publish_plan") || !slices.Contains(plan.Active, "request_user_input_async") {
			t.Fatal("bound released factories lost")
		}
	}
	for _, args := range []struct {
		access string
		tools  []string
	}{
		{"", tools}, {"full_access", tools}, {"workspace_write", []string{"publish_plan", "publish_plan"}}, {"workspace_write", []string{"monitor_operation"}},
	} {
		if _, err := composePiWorkflowPolicy(args.access, "default", 1, args.tools); err == nil {
			t.Fatalf("unproved factory/access admitted: %#v", args)
		}
	}
}

func TestPiWorkflowDescriptorNamespaceUsesDurableScopeOnly(t *testing.T) {
	ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: "/workspace", Slug: "example", Incarnation: strings.Repeat("a", 64)}, Backend: agentbackend.Pi, Member: "lead", Incarnation: strings.Repeat("b", 64), NativeID: "private-native-id"}
	namespace := piWorkflowNamespace(ref)
	const want = "pi-workflow-v1:3a6553beb792a8ce9ce1c9183401878aab947344c344f5f41076f2508680e21d"
	if namespace != want || PiConversationScope(ref) != want {
		t.Fatalf("persisted browser scope changed: %q", namespace)
	}
	again := ref
	again.NativeID = "replacement-native-id"
	if namespace != piWorkflowNamespace(again) || strings.Contains(namespace, ref.NativeID) || strings.Contains(namespace, ref.Session.Workspace) {
		t.Fatal("native identity/path leaked into durable storage")
	}
	again.Incarnation = strings.Repeat("c", 64)
	if namespace == piWorkflowNamespace(again) {
		t.Fatal("member incarnation did not isolate browser storage")
	}
	data, err := json.Marshal(piWorkflowDescriptor{Backend: "pi", BasePath: "/api/sessions/example", Member: "lead", Namespace: namespace})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || len(fields) != 4 || fields["backend"] == nil || fields["basePath"] == nil || fields["member"] == nil || fields["namespace"] == nil {
		t.Fatal("descriptor shape changed")
	}
}

func TestPiWorkflowInitialCreateCapturesSameManagerAndExactDefault(t *testing.T) {
	s, receipt, runtime := newPiCreationFixture(t)
	if s.piWorkflows == nil || s.piWorkflows.runtime != runtime {
		t.Fatal("optional ports came from another runtime")
	}
	if runtime.creates != 0 || runtime.sends != 0 || runtime.start != nil {
		t.Fatal("composition had native effects")
	}
	if err := s.initializePiCreation(receipt); err != nil {
		t.Fatal(err)
	}
	policy := runtime.initialPolicy
	expected := []string{"bash", "edit", "find", "grep", "ls", "publish_plan", "read", "request_user_input_async", "write"}
	if policy == nil || policy.Mode != "default" || policy.Revision != 1 || !slices.Equal(policy.Active, expected) || !slices.Equal(policy.RegisteredCeiling, expected) || policy.Digest != piruntime.ToolPolicyDigest(*policy) {
		t.Fatalf("first Create policy: %#v", policy)
	}
}

func TestPiWorkflowInitialCreateRefusesMissingHistoricalAccess(t *testing.T) {
	for _, change := range []func(*Server){
		func(s *Server) { s.installedTeams = nil },
		func(s *Server) { s.installedTeams.Catalog.CatalogDigest = strings.Repeat("f", 64) },
		func(s *Server) {
			team := s.installedTeams.Catalog.Teams["solo"]
			team.TeamDigest = strings.Repeat("f", 64)
			s.installedTeams.Catalog.Teams["solo"] = team
		},
		func(s *Server) { team := s.installedTeams.Catalog.Teams["solo"]; delete(team.Roles, "team_lead") },
		func(s *Server) {
			team := s.installedTeams.Catalog.Teams["solo"]
			lead := team.Roles["team_lead"]
			lead.Access = ""
			team.Roles["team_lead"] = lead
		},
	} {
		s, receipt, runtime := newPiCreationFixture(t)
		change(s)
		if err := s.initializePiCreation(receipt); err == nil || runtime.start != nil || runtime.creates != 0 || runtime.sends != 0 {
			t.Fatalf("missing historical access crossed native boundary: start=%v create=%d send=%d err=%v", runtime.start, runtime.creates, runtime.sends, err)
		}
	}
}

func TestPiWorkflowRoutesAndCarriersRefuseUnknownMemberWithoutNativeRead(t *testing.T) {
	slug := "2026-11-12-workflow"
	s, receipt, native := newPiCreationFixtureForSlug(t, slug)
	if err := s.initializePiCreation(receipt); err != nil {
		t.Fatal(err)
	}
	// Disable demand delivery only for this synchronous GET projection fixture.
	// The real worker producer and native composition have separate fixtures.
	s.displayRefreshWake = nil
	s.config.BaseURL = "https://portal.example"
	summary, err := session.Find(s.config.Workspace, slug)
	if err != nil {
		t.Fatal(err)
	}
	data := pageData{Session: summary}
	if err := s.configurePiSessionPage(context.Background(), &data, nil); err != nil {
		t.Fatal(err)
	}
	s.setWorkflowPageData(&data)
	if data.SessionBackend != "pi" || data.SelectedMember != "lead" || data.SelectedThreadID != native.state.Conversation.NativeID || data.ConversationID != slug || !data.ConversationReady || !data.ConversationInteractive || data.Session.Interactive {
		t.Fatalf("Pi/legacy view scopes: %#v", data)
	}
	if data.PiTeamScope != piWorkflowNamespace(native.state.Conversation) || data.PiTeam == nil {
		t.Fatal("missing admitted team scope/roster")
	}
	var descriptor piWorkflowDescriptor
	if json.Unmarshal([]byte(data.PiWorkflow), &descriptor) != nil || descriptor.Member != "lead" || descriptor.Namespace != piWorkflowNamespace(native.state.Conversation) {
		t.Fatal("missing durable carrier")
	}
	page := httptest.NewRecorder()
	s.render(page, "session", data)
	body := html.UnescapeString(page.Body.String())
	if !strings.Contains(body, `data-session-backend="pi"`) || !strings.Contains(body, `data-thread-id="`+native.state.Conversation.NativeID+`"`) || !strings.Contains(body, `data-pi-workflow="`+data.PiWorkflow+`"`) || !strings.Contains(body, `id="message-form"`) || strings.Contains(body, `id="fork-open"`) {
		t.Fatalf("carrier/form mismatch: %d", page.Code)
	}
	for _, marker := range []string{`<h2>Pi</h2>`, `aria-label="Pi conversation"`, `id="codex-mode"`, `id="codex-mode-status"`, `id="optional-questions"`, `id="plan-actions"`, `id="codex-member"`, `id="interrupt"`, `id="codex-settings-open"`, `id="codex-settings-dialog"`, `id="codex-settings-summary"`, `id="codex-model"`, `id="codex-effort"`, `aria-label="Edit Pi settings"`} {
		if !strings.Contains(body, marker) {
			t.Fatalf("Pi conversation lost its label or shared root: %s", marker)
		}
	}
	for _, marker := range []string{`id="progress-observer"`, `id="communication"`} {
		if strings.Contains(body, marker) {
			t.Fatalf("Pi page offered an unavailable Codex control: %s", marker)
		}
	}
	if err := s.configurePiSessionPage(context.Background(), &data, []string{"missing0"}); err == nil {
		t.Fatal("unknown member fell back to lead")
	}
	if _, err := (piWorkflowPlanHTTP{s.piWorkflows}).Snapshot(context.Background(), native.state.Conversation); err != nil {
		t.Fatal("direct native-free snapshot", err)
	}
	for _, path := range []string{"/api/sessions/" + slug + "/pi-plan", "/api/sessions/" + slug + "/pi-questions"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Workspace-Conversation-Scope", piWorkflowNamespace(native.state.Conversation))
		response := httptest.NewRecorder()
		s.sessionAPI(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("native-free %s: %d %s", path, response.Code, response.Body.String())
		}
		request = httptest.NewRequest(http.MethodGet, path+"?member=missing0", nil)
		request.Header.Set("X-Workspace-Conversation-Scope", piWorkflowNamespace(native.state.Conversation))
		response = httptest.NewRecorder()
		s.sessionAPI(response, request)
		if response.Code == http.StatusOK {
			t.Fatal("route member fallback")
		}
	}
	if native.creates != 1 || native.sends != 1 {
		t.Fatal("GET created or sent native input")
	}
	for _, path := range []string{"/api/sessions/" + slug + "/pi-plan/other", "/api/sessions/" + slug + "/pi-questions/mode", "/api/sessions/" + slug + "/pi-plan/acceptances/no-id", "/api/sessions/" + slug + "/pi-plan//mode", "/api/sessions/" + slug + "/pi-plan/%6dode"} {
		value, _ := url.Parse(path)
		if _, valid := sessionAPIPath(value); valid {
			t.Fatalf("unlisted path admitted: %s", path)
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+slug+"/pi-plan/mode", strings.NewReader(`{}`))
	request.Header.Set("Origin", "https://foreign.invalid")
	request.Header.Set("X-Workspace-Conversation-Scope", piWorkflowNamespace(native.state.Conversation))
	response := httptest.NewRecorder()
	s.sessionAPI(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("wrong origin: %d", response.Code)
	}
	s.trustedOrigins = []string{s.config.BaseURL, "https://alias.example"}
	for _, operation := range []string{"pi-plan/mode", "pi-plan/acceptances", "pi-questions/responses"} {
		for _, origin := range []string{s.config.BaseURL, "https://alias.example", "https://foreign.invalid", ""} {
			request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+slug+"/"+operation, strings.NewReader(`{}`))
			request.Header.Set("Origin", origin)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Workspace-Conversation-Scope", piWorkflowNamespace(native.state.Conversation))
			response := httptest.NewRecorder()
			s.sessionAPI(response, request)
			allowed := origin == s.config.BaseURL || origin == "https://alias.example"
			if allowed && response.Code == http.StatusForbidden || !allowed && response.Code != http.StatusForbidden {
				t.Fatalf("registered-origin/CSRF fence %s %q: %d", operation, origin, response.Code)
			}
		}
	}
}

type piNeutralFixture struct {
	*piCreationRuntimeFixture
	verifies                                int
	ordinarySends, interrupts, observations int
	omitSend                                bool
	sendError                               error
}

func (f *piNeutralFixture) Bind(ctx context.Context, h agentbackend.ExecutionHandle) (backend.Operations, error) {
	if h.Conversation != f.state.Conversation || h.Generation != f.state.Generation {
		return backend.Operations{}, piruntime.ErrScope
	}
	operations := backend.Operations{Verify: f, Interrupt: f}
	if !f.omitSend {
		operations.Send = f
	}
	return operations, nil
}
func (f *piNeutralFixture) Verify(context.Context, backend.Identity) error { f.verifies++; return nil }
func (f *piNeutralFixture) Send(context.Context, backend.Identity, backend.SendRequest) (backend.SendResult, error) {
	f.ordinarySends++
	if f.sendError != nil {
		return backend.SendResult{Outcome: backend.NotSubmitted}, f.sendError
	}
	return backend.SendResult{Outcome: backend.Accepted}, nil
}
func (f *piNeutralFixture) Interrupt(context.Context, backend.Identity) error {
	f.interrupts++
	return nil
}
func (f *piNeutralFixture) ObserveWorkflow(context.Context, agentbackend.ExecutionHandle) (piruntime.WorkflowObservation, error) {
	f.observations++
	return piruntime.WorkflowObservation{}, piruntime.ErrHeld
}

type piInitialReadFixture struct {
	*piNeutralFixture
	verifyError error
	verifyHook  func()
}

func (f *piInitialReadFixture) BindRead(ctx context.Context, h agentbackend.ExecutionHandle) (backend.Operations, bool, error) {
	ops, err := f.Bind(ctx, h)
	ops.Verify = f
	ops.Watch = f
	return ops, false, err
}
func (f *piInitialReadFixture) Verify(ctx context.Context, id backend.Identity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.verifyError != nil {
		return f.verifyError
	}
	if f.verifyHook != nil {
		f.verifyHook()
	}
	return f.piNeutralFixture.Verify(ctx, id)
}
func (f *piInitialReadFixture) Subscribe(context.Context, backend.Identity) (<-chan struct{}, func(), error) {
	return make(chan struct{}), func() {}, nil
}

func TestPiWorkflowNeutralLeaseRetainsRealLocksAndDetachedScope(t *testing.T) {
	s, receipt, native := newPiCreationFixture(t)
	if err := s.initializePiCreation(receipt); err != nil {
		t.Fatal(err)
	}
	fake := &piNeutralFixture{piCreationRuntimeFixture: native}
	s.config.PiCreation.Runtime = fake
	s.piWorkflows.runtime = fake
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), piConversationScopeKey{}, piWorkflowNamespace(native.state.Conversation)))
	target, err := s.resolvePiBackend(ctx, conversation.ResolveRequest{ID: "example", Mutation: true, Operation: "message"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Release()
	held := func() {
		t.Helper()
		wait, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer stop()
		lock, err := session.LockRuntimeSharedContext(wait, s.config.AuthorityDir, "example")
		if lock != nil {
			lock.Close()
			t.Fatal("mutation lease released early")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
	held()
	if err := target.Operations.Verify.Verify(ctx, target.Identity); err != nil {
		t.Fatal(err)
	}
	if err := target.MutationLock.Lock(ctx); err != nil {
		t.Fatal(err)
	}
	held()
	// C's admitted Send detaches browser cancellation; only its passed context
	// and explicit release control this lease, not the original context object.
	cancel()
	if err := target.Operations.Verify.Verify(context.Background(), target.Identity); err != nil {
		t.Fatal("browser cancellation revoked admitted scope", err)
	}
	wrong := target.Identity
	wrong.Generation = strings.Repeat("9", 64)
	if err := target.Operations.Verify.Verify(context.Background(), wrong); err == nil {
		t.Fatal("wrong identity used lease")
	}
	target.MutationLock.Unlock()
	target.Release()
	target.Release()
	if err := target.Operations.Verify.Verify(context.Background(), target.Identity); err == nil {
		t.Fatal("expired lease reused")
	}
	lock, err := session.LockRuntimeSharedContext(context.Background(), s.config.AuthorityDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()

	s.cancelOperations()
	s.displayRefreshWG.Wait()
	s.operationWG.Wait()
	s.piWorkflows = nil
	reader := &piInitialReadFixture{piNeutralFixture: fake}
	s.config.PiCreation.Runtime = reader
	readContext := context.WithValue(context.Background(), piConversationScopeKey{}, piWorkflowNamespace(native.state.Conversation))
	resolveRead := func(ctx context.Context) conversation.BackendTarget {
		t.Helper()
		target, err := s.resolvePiBackend(ctx, conversation.ResolveRequest{ID: "example", Operation: "transcript"})
		if err != nil {
			t.Fatal(err)
		}
		if target.MutationLock != nil {
			t.Fatal("read gained mutation lock")
		}
		return target
	}
	unlocked := func(t *testing.T) {
		t.Helper()
		ctx, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		_, release, err := s.acquireTransitionContext(ctx, unix.LOCK_EX)
		if err != nil {
			t.Fatal("transition admission leaked", err)
		}
		release()
		lock, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, "example")
		if err != nil {
			t.Fatal("runtime admission leaked", err)
		}
		lock.Close()
	}
	t.Run("read_resolution_verify", func(t *testing.T) {
		read := resolveRead(readContext)
		if read.Release != nil {
			defer read.Release()
		}
		ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		started, acquired, done := make(chan struct{}), make(chan error, 1), make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		finish := func() { once.Do(func() { close(release) }); <-done }
		defer finish()
		go func() {
			defer close(done)
			close(started)
			lock, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, "example")
			acquired <- err
			if err == nil {
				<-release
				lock.Close()
			}
		}()
		<-started
		// The old target had no release hook. Give its intervening writer the lock
		// deterministically so the pre-fix control observes the Verify deadline.
		admittedBeforeVerify := read.Release == nil
		if admittedBeforeVerify {
			if err := <-acquired; err != nil {
				t.Fatal(err)
			}
		}
		if !admittedBeforeVerify {
			wait, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			lock, err := session.LockRuntimeExclusiveContext(wait, s.config.AuthorityDir, "example")
			cancel()
			if lock != nil {
				lock.Close()
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("read did not retain runtime admission", err)
			}
			wait, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
			_, releaseTransition, err := s.acquireTransitionContext(wait, unix.LOCK_EX)
			cancel()
			if releaseTransition != nil {
				releaseTransition()
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("read did not retain transition admission", err)
			}
		}
		verify, cancel := context.WithTimeout(readContext, 60*time.Millisecond)
		defer cancel()
		if err := read.Operations.Verify.Verify(verify, read.Identity); err != nil {
			t.Fatalf("initial Verify lost resolution admission (writer entered=%v): %v", admittedBeforeVerify, err)
		}
		if admittedBeforeVerify {
			t.Fatal("writer entered before initial Verify")
		}
		select {
		case err := <-acquired:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("verification did not release contender", ctx.Err())
		}
		consumed, stopConsumed := context.WithTimeout(readContext, 60*time.Millisecond)
		defer stopConsumed()
		if err := read.Operations.Verify.Verify(consumed, read.Identity); !errors.Is(err, piruntime.ErrUnavailable) {
			t.Fatal("consumed verification reacquired admission", err)
		}
		once.Do(func() { close(release) })
		<-done
		read.Release()
		read.Release()
		unlocked(t)
	})
	for _, name := range []string{"wrong_identity", "canceled", "canceled_during_verify", "verify_error", "abandoned", "stale_authority"} {
		t.Run(name, func(t *testing.T) {
			read := resolveRead(readContext)
			if read.Release == nil {
				t.Fatal("missing initial read cleanup")
			}
			defer read.Release()
			id, ctx := read.Identity, readContext
			var restore func()
			switch name {
			case "wrong_identity":
				id.Generation = strings.Repeat("9", 64)
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "canceled_during_verify":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				reader.verifyHook = cancel
				defer func() { reader.verifyHook = nil }()
			case "verify_error":
				reader.verifyError = errors.New("retained verification refused")
				defer func() { reader.verifyError = nil }()
			case "abandoned":
				read.Release()
				read.Release()
			case "stale_authority":
				authority, err := session.LoadPiRuntimeAuthority(s.config.AuthorityDir, "example", s.config.Workspace)
				if err != nil {
					t.Fatal(err)
				}
				old := authority
				authority.Generation = strings.Repeat("9", 64)
				if authority.Generation == old.Generation {
					t.Fatal("stale-authority fixture did not change generation")
				}
				piTeamAuthorityFixture(t, s, authority)
				restore = func() { piTeamAuthorityFixture(t, s, old) }
				defer restore()
			}
			if err := read.Operations.Verify.Verify(ctx, id); err == nil {
				t.Fatal("invalid verification succeeded")
			}
			if err := read.Operations.Verify.Verify(readContext, read.Identity); !errors.Is(err, piruntime.ErrUnavailable) {
				t.Fatal("failed or abandoned verification reused admission", err)
			}
			read.Release()
			read.Release()
			unlocked(t)
		})
	}
	t.Run("invalid_target_abandonment", func(t *testing.T) {
		read := resolveRead(readContext)
		defer read.Release()
		before := fake.verifies
		read.Identity.Directory = "relative"
		handler, err := conversation.NewBackendHandler(conversation.BackendOptions{
			Resolver: conversation.BackendResolverFunc(func(context.Context, conversation.ResolveRequest) (conversation.BackendTarget, error) {
				return read, nil
			}),
			AllowedOrigins: []string{s.config.BaseURL},
			BasePath:       "/codex",
		})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/codex/conversations/example/transcript", nil))
		if response.Code != http.StatusServiceUnavailable || fake.verifies != before {
			t.Fatal("invalid target reached verifier", response.Code, fake.verifies-before)
		}
		unlocked(t)
		if err := read.Operations.Verify.Verify(readContext, read.Identity); !errors.Is(err, piruntime.ErrUnavailable) {
			t.Fatal("handler abandonment reused grant", err)
		}
	})
	t.Run("cleanup_waits_for_verification", func(t *testing.T) {
		read := resolveRead(readContext)
		verifyContext, cancelVerify := context.WithTimeout(readContext, time.Second)
		defer cancelVerify()
		entered, finish := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(finish) }) }
		defer unblock()
		reader.verifyHook = func() {
			close(entered)
			select {
			case <-finish:
			case <-verifyContext.Done():
			}
		}
		defer func() { reader.verifyHook = nil }()
		verified := make(chan error, 1)
		go func() { verified <- read.Operations.Verify.Verify(verifyContext, read.Identity) }()
		select {
		case <-entered:
		case err := <-verified:
			read.Release()
			t.Fatal("verification did not reach bound control", err)
		}
		cleanupStarted, cleaned := make(chan struct{}), make(chan struct{})
		go func() { close(cleanupStarted); read.Release(); close(cleaned) }()
		<-cleanupStarted
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		lock, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, "example")
		cancel()
		unblock()
		verifyErr := <-verified
		<-cleaned
		if lock != nil {
			lock.Close()
		}
		if !errors.Is(err, context.DeadlineExceeded) || verifyErr != nil {
			t.Fatal("cleanup released an active verifier", err, verifyErr)
		}
		read.Release()
		unlocked(t)
	})
	t.Run("stream_and_later_admission", func(t *testing.T) {
		read := resolveRead(readContext)
		if read.Release == nil {
			t.Fatal("missing cleanup")
		}
		defer read.Release()
		if err := read.Operations.Verify.Verify(readContext, read.Identity); err != nil {
			t.Fatal(err)
		}
		events, release, err := read.Operations.Watch.Subscribe(readContext, read.Identity)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if events == nil {
			t.Fatal("missing fixture stream")
		}
		unlocked(t)
		authority, err := session.LoadPiRuntimeAuthority(s.config.AuthorityDir, "example", s.config.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		old := authority
		authority.Generation = strings.Repeat("7", 64)
		piTeamAuthorityFixture(t, s, authority)
		defer piTeamAuthorityFixture(t, s, old)
		if _, _, err := read.Operations.Watch.Subscribe(readContext, read.Identity); err == nil {
			t.Fatal("stream reused stale admission")
		}
	})
	if native.ensures != 1 || native.creates != 1 || native.sends != 1 {
		t.Fatal("read caused extra Ensure/Create/Send", native.ensures, native.creates, native.sends)
	}
}

func TestPiWorkflowExpectedScopeTransportsRemainPreconditions(t *testing.T) {
	ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: "/workspace", Slug: "2026-11-12-scope", Incarnation: strings.Repeat("a", 64)}, Backend: agentbackend.Pi, Member: "lead", Incarnation: strings.Repeat("b", 64), NativeID: "native"}
	scope := piWorkflowNamespace(ref)
	for _, test := range []struct {
		header        []string
		query         string
		events, valid bool
	}{
		{[]string{scope}, "", false, true}, {nil, "conversationScope=" + url.QueryEscape(scope) + "&cursor=saved", true, true},
		{[]string{scope}, "conversationScope=" + url.QueryEscape(scope), true, true},
		{nil, "", true, false}, {[]string{scope, scope}, "", false, false},
		{[]string{scope}, "conversationScope=" + url.QueryEscape(scope) + "&conversationScope=" + url.QueryEscape(scope), true, false},
		{[]string{scope}, "conversationScope=" + url.QueryEscape(scope), false, false},
		{[]string{""}, "conversationScope=" + url.QueryEscape(scope), true, false},
		{[]string{scope}, "conversationScope=pi-workflow-v1%3A" + strings.Repeat("f", 64), true, false},
	} {
		request := httptest.NewRequest("GET", "/codex/conversations/2026-11-12-scope/events?"+test.query, nil)
		for _, value := range test.header {
			request.Header.Add("X-Workspace-Conversation-Scope", value)
		}
		scoped, err := scopedPiConversationRequest(request, test.events)
		if (err == nil) != test.valid {
			t.Fatalf("scope %v %q: %v", test.header, test.query, err)
		}
		if err == nil {
			if err := checkExpectedPiScope(scoped.Context(), ref); err != nil {
				t.Fatal(err)
			}
			if scoped.URL.Query().Has("conversationScope") {
				t.Fatal("EventSource scope leaked into C query parser")
			}
			if strings.Contains(test.query, "cursor=saved") && scoped.URL.Query().Get("cursor") != "saved" {
				t.Fatal("unrelated C query dropped")
			}
			replacement := ref
			replacement.Incarnation = strings.Repeat("c", 64)
			if checkExpectedPiScope(scoped.Context(), replacement) == nil {
				t.Fatal("old page retargeted replacement incarnation")
			}
		}
	}
	if checkExpectedPiScope(context.Background(), ref) == nil {
		t.Fatal("missing expectation accepted")
	}
}

type piBadInitialPolicyFixture struct {
	*piCreationRuntimeFixture
	mutate      func(*piruntime.ToolPolicyProof)
	inspections int
}

func (f *piBadInitialPolicyFixture) InspectToolPolicy(ctx context.Context, h agentbackend.ExecutionHandle) (piruntime.ToolPolicyProof, error) {
	f.inspections++
	proof, err := f.piCreationRuntimeFixture.InspectToolPolicy(ctx, h)
	if err == nil {
		f.mutate(&proof)
	}
	return proof, err
}
func TestPiWorkflowFirstSendRequiresExactCreatedPolicyAndRetryOnlyLooksUp(t *testing.T) {
	for name, mutate := range map[string]func(*piruntime.ToolPolicyProof){
		"unapplied":        func(p *piruntime.ToolPolicyProof) { p.Applied = false },
		"wrong-generation": func(p *piruntime.ToolPolicyProof) { p.Generation = strings.Repeat("f", 64) },
		"advanced-policy":  func(p *piruntime.ToolPolicyProof) { p.Policy.Revision++ },
		"partial-registry": func(p *piruntime.ToolPolicyProof) { p.Registered = p.Registered[:len(p.Registered)-1] },
	} {
		t.Run(name, func(t *testing.T) {
			s, receipt, native := newPiCreationFixture(t)
			wrapper := &piBadInitialPolicyFixture{piCreationRuntimeFixture: native, mutate: mutate}
			s.config.PiCreation.Runtime = wrapper
			s.piWorkflows.runtime = wrapper
			if err := s.initializePiCreation(receipt); err == nil || native.creates != 1 || native.sends != 0 || wrapper.inspections != 1 {
				t.Fatalf("bad proof crossed firstSend: %v %d/%d/%d", err, native.creates, native.sends, wrapper.inspections)
			}
			if err := s.initializePiCreation(receipt); err == nil || native.creates != 1 || native.sends != 0 || wrapper.inspections != 1 {
				t.Fatalf("retry gained new proof/send opportunity: %v %d/%d/%d", err, native.creates, native.sends, wrapper.inspections)
			}
		})
	}
}

// Host-composition proof only: P3's existing schema/policy/barrier/receipt tests
// own native behavior. No layout or Default proof is invented by a Bind result.
func TestPiWorkflowOrdinaryP1IndependentOfOptionalP6AndPropagatesNativeRefusal(t *testing.T) {
	s, receipt, native := newPiCreationFixtureForSlug(t, "2026-11-12-ordinary")
	if err := s.initializePiCreation(receipt); err != nil {
		t.Fatal(err)
	}
	s.cancelOperations()
	s.displayRefreshWG.Wait()
	s.operationWG.Wait()
	fake := &piNeutralFixture{piCreationRuntimeFixture: native}
	s.config.PiCreation.Runtime = fake
	composition := s.piWorkflows
	composition.runtime = fake
	s.piWorkflows = nil // Keep required immutable package maps; only P6 ports absent.
	summary, err := session.Find(s.config.Workspace, receipt.Request.Slug)
	if err != nil {
		t.Fatal(err)
	}
	data := pageData{Session: summary}
	if err := s.configurePiSessionPage(context.Background(), &data, nil); err != nil {
		t.Fatal(err)
	}
	s.setWorkflowPageData(&data)
	if !data.ConversationInteractive || data.PiWorkflow != "" || data.ConversationScope == "" {
		t.Fatal("P6 absence disabled generic conversation or fabricated descriptor")
	}
	ctx := context.WithValue(context.Background(), piConversationScopeKey{}, data.ConversationScope)
	acquire := func(operation string) conversation.BackendTarget {
		t.Helper()
		target, err := s.resolvePiBackend(ctx, conversation.ResolveRequest{ID: receipt.Request.Slug, Mutation: true, Operation: operation})
		if err != nil {
			t.Fatal(err)
		}
		if err := target.MutationLock.Lock(ctx); err != nil {
			target.Release()
			t.Fatal(err)
		}
		return target
	}
	release := func(target conversation.BackendTarget) { target.MutationLock.Unlock(); target.Release() }
	target := acquire("message")
	result, err := target.Operations.Send.Send(ctx, target.Identity, backend.SendRequest{Message: "ordinary input", ClientUserMessageID: "77777777-7777-4777-8777-777777777777"})
	release(target)
	if err != nil || result.Outcome != backend.Accepted || fake.ordinarySends != 1 || fake.observations != 0 {
		t.Fatal("ordinary P1 required P6 proof", result, err)
	}
	fake.sendError = piruntime.ErrHeld
	// Restore a live attachment owner for the composed half of the fixture.
	// The uncomposed half above intentionally had no workflow ports.
	s.operationContext, s.cancelOperations = context.WithCancel(context.Background())
	s.piWorkflows = composition
	ref := native.state.Conversation
	composition.observations.counters[ref] = 7
	composition.observations.entries[ref] = piWorkflowSnapshot{counter: 7}
	target = acquire("message")
	_, err = target.Operations.Send.Send(ctx, target.Identity, backend.SendRequest{Message: "held policy/sticky attachment"})
	release(target)
	if !errors.Is(err, piruntime.ErrHeld) || fake.ordinarySends != 2 || fake.observations != 0 {
		t.Fatal("native failure downgraded or P6 observation became a generic gate", err)
	}
	if _, present := composition.observations.entries[ref]; present || composition.observations.counters[ref] <= 7 {
		t.Fatal("composed observation survived ordinary effect")
	}
	fake.omitSend = true
	target = acquire("message")
	if target.Operations.Send != nil || target.Capabilities.Send {
		t.Fatal("missing actual operation advertised")
	}
	release(target)
	target = acquire("interrupt")
	err = target.Operations.Interrupt.Interrupt(ctx, target.Identity)
	release(target)
	if err != nil || fake.interrupts != 1 || fake.ordinarySends != 2 || fake.observations != 0 {
		t.Fatal("busy interrupt acquired Send/P6 prerequisites", err)
	}
}

func TestPiWorkflowDetailsAndInvalidBackendStayScopedAndNativeFree(t *testing.T) {
	slug := "2026-11-12-details"
	s, receipt, native := newPiCreationFixtureForSlug(t, slug)
	if err := s.initializePiCreation(receipt); err != nil {
		t.Fatal(err)
	}
	s.cancelOperations()
	s.displayRefreshWG.Wait()
	s.operationWG.Wait()
	// The isolated initializer does not run the outer creation coordinator.
	// Its completed journal/authority now own the ordinary page, not the test's
	// original in-memory running-receipt overlay.
	s.operationMu.Lock()
	delete(s.creations, slug)
	s.operationMu.Unlock()
	s.piWorkflows = nil
	scope := piWorkflowNamespace(native.state.Conversation)
	request := func(path string, scopes []string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		for _, value := range scopes {
			r.Header.Add("X-Workspace-Conversation-Scope", value)
		}
		response := httptest.NewRecorder()
		s.sessionAPI(response, r)
		return response
	}
	// Exercise the actual initial controller, not injected template identity.
	initial := httptest.NewRecorder()
	s.Handler().ServeHTTP(initial, httptest.NewRequest(http.MethodGet, "/"+slug+"/", nil))
	if initial.Code != http.StatusOK || !strings.Contains(initial.Body.String(), `data-thread-id="`+native.state.Conversation.NativeID+`"`) || !strings.Contains(initial.Body.String(), `data-conversation-scope="`+scope+`"`) {
		t.Fatalf("initial Pi identity: %d %s", initial.Code, initial.Body.String())
	}
	path := "/api/sessions/" + slug + "/details"
	response := request(path, []string{scope})
	var details map[string]any
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &details) != nil {
		t.Fatalf("Pi details %d: %s", response.Code, response.Body.String())
	}
	if details["sessionBackend"] != "pi" || details["conversationScope"] != scope || details["conversationInteractive"] != true || details["conversationHeld"] != false || details["interactive"] != false {
		t.Fatalf("generic/P6/legacy flags mixed: %#v", details)
	}
	teamHTML, _ := details["teamHTML"].(string)
	if !strings.Contains(teamHTML, "Saved model/reasoning") || strings.Contains(teamHTML, `data-action="assign"`) || strings.Contains(teamHTML, "Loading settings") || !strings.Contains(teamHTML, "data-team-settings") {
		t.Fatalf("Pi refresh selected Codex team controls: %s", teamHTML)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("scoped details may be cached")
	}
	for _, test := range []struct {
		path   string
		scopes []string
	}{
		{path, nil},
		{path, []string{scope, scope}},
		{path, []string{"pi-workflow-v1:" + strings.Repeat("f", 64)}},
		{path + "?member=missing0", []string{scope}},
		{path + "?member=lead&member=lead", []string{scope}},
	} {
		if response := request(test.path, test.scopes); response.Code != http.StatusConflict {
			t.Fatalf("details retargeted missing/stale selection: %s %v: %d", test.path, test.scopes, response.Code)
		}
	}
	if native.creates != 1 || native.sends != 1 {
		t.Fatal("details created or sent native input")
	}
	legacyCalls := 0
	dispatcher, err := s.piConversationHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		legacyCalls++
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.conversation = dispatcher
	store := session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	binding, err := store.Load(slug)
	if err != nil {
		t.Fatal(err)
	}
	binding.Backend = "unknown"
	encoded, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(s.config.UserStateRoot, "session-backends", "*", slug+".json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("exact fixture binding: %v %v", paths, err)
	}
	if err := os.WriteFile(paths[0], encoded, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{path, "/api/sessions/" + slug + "/thread", "/codex/conversations/" + slug + "/thread", "/" + slug + "/"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-Workspace-Conversation-Scope", scope)
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, r)
		if response.Code != http.StatusConflict {
			t.Fatalf("unknown backend was normalized: %s %d", path, response.Code)
		}
	}
	if legacyCalls != 0 || native.creates != 1 || native.sends != 1 {
		t.Fatal("unknown backend entered Codex or native execution")
	}
}

func TestPiWorkflowReadyMemberPageAndDetailsUseAdmittedIdentity(t *testing.T) {
	f, bindings := newMemberPublicationFixture(t)
	s := f.server
	ctx := context.Background()
	if result, err := s.PublishMemberReady(ctx, 2, f.handle, f.proof.CreationID, f.admission.Submission.OperationID); err != nil || !result.Complete {
		t.Fatal(result, err)
	}
	s.cancelOperations()
	s.displayRefreshWG.Wait()
	s.operationWG.Wait()
	s.operationMu.Lock()
	delete(s.creations, "example")
	s.operationMu.Unlock()
	s.piWorkflows = nil
	var current piSessionAdmission
	if err := s.withPiSessionRead(ctx, f.handle.Conversation.Session, func(value piSessionAdmission) error { current = value; return nil }); err != nil {
		t.Fatal(err)
	}
	proof := piRosterReadyProof{Handle: f.handle, CreationID: f.proof.CreationID, OperationID: f.admission.Submission.OperationID, Expected: f.admission, Proof: f.proof}
	admission, err := newPiRosterWriteAdmission(s, current, []piRosterReadyProof{proof})
	if err != nil {
		t.Fatal(err)
	}
	spec := current.intent.DirectTeam.Members[0]
	now := time.Now().UTC()
	roster := teamruntime.PiRoster{Schema: 2, Workspace: s.config.Workspace, Slug: "example", Revision: 1, CreatedAt: now, UpdatedAt: now, Backend: "pi", BackendContract: 1,
		SessionIncarnation: current.intent.SessionIncarnation, LeadIncarnation: current.intent.Conversations[0].Incarnation,
		PresetID: current.intent.DirectTeam.ID, CatalogDigest: current.intent.DirectTeam.CatalogDigest, TeamDigest: current.intent.DirectTeam.TeamDigest,
		LeadModel: current.intent.DirectTeam.LeadModel, LeadEffort: current.intent.DirectTeam.LeadEffort, LeadInstructions: current.intent.DirectTeam.LeadInstructions,
		Members: []teamruntime.PiRosterMember{{Address: spec.Address, Role: spec.Role, Model: spec.Model, Effort: spec.Effort, Behavior: spec.Behavior, Purpose: spec.Purpose, Instructions: spec.Instructions, Access: spec.Access,
			State: "ready", AddedAt: now, Incarnation: f.handle.Conversation.Incarnation, CreationID: f.proof.CreationID, InitialInputID: f.admission.Submission.OperationID}}}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SavePi(ctx, admission, current.Authority.Generation, 0, roster, admission); err != nil {
		t.Fatal(err)
	}
	binding, err := bindings.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	lead, err := binding.Resolve("lead")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []agentbackend.ConversationRef{lead, f.handle.Conversation} {
		t.Run(ref.Member, func(t *testing.T) {
			query := "?member=" + ref.Member
			page := httptest.NewRecorder()
			s.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/example/"+query, nil))
			body := page.Body.String()
			if page.Code != http.StatusOK || !strings.Contains(body, `data-thread-id="`+ref.NativeID+`"`) || !strings.Contains(body, `data-conversation-scope="`+piWorkflowNamespace(ref)+`"`) || !strings.Contains(body, `data-selected-member="`+ref.Member+`"`) {
				t.Fatalf("selected native carrier: %d %s", page.Code, body)
			}
			request := httptest.NewRequest(http.MethodGet, "/api/sessions/example/details"+query, nil)
			request.Header.Set("X-Workspace-Conversation-Scope", piWorkflowNamespace(ref))
			details := httptest.NewRecorder()
			s.Handler().ServeHTTP(details, request)
			var payload struct {
				TeamHTML string `json:"teamHTML"`
				Scope    string `json:"conversationScope"`
			}
			if details.Code != http.StatusOK || json.Unmarshal(details.Body.Bytes(), &payload) != nil || payload.Scope != piWorkflowNamespace(ref) || !strings.Contains(payload.TeamHTML, spec.Address) || !strings.Contains(payload.TeamHTML, "Saved model/reasoning") || strings.Contains(payload.TeamHTML, "Loading settings") || !strings.Contains(payload.TeamHTML, "data-team-settings") {
				t.Fatalf("selected Pi partial: %d %s", details.Code, details.Body.String())
			}
		})
	}
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/example/details?member="+spec.Address, nil)
	request.Header.Set("X-Workspace-Conversation-Scope", piWorkflowNamespace(lead))
	refused := httptest.NewRecorder()
	s.Handler().ServeHTTP(refused, request)
	if refused.Code != http.StatusConflict {
		t.Fatal("lead scope authorized member details", refused.Code)
	}
}

// This fixture supplies synthetic transcript values; the recorded click below
// is a contract input, not a native Send or completion witness.
type piAcceptanceReadFixture struct {
	*piCreationRuntimeFixture
	mu                     sync.Mutex
	reads, binds, verifies int
}

func (f *piAcceptanceReadFixture) Bind(_ context.Context, h agentbackend.ExecutionHandle) (backend.Operations, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.binds++
	if h != (agentbackend.ExecutionHandle{Conversation: f.state.Conversation, Generation: f.state.Generation}) {
		return backend.Operations{}, piruntime.ErrScope
	}
	return backend.Operations{Verify: f, Read: f, Send: f.piCreationRuntimeFixture}, nil
}
func (f *piAcceptanceReadFixture) Verify(_ context.Context, id backend.Identity) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifies++
	if id != piruntime.BackendIdentity(agentbackend.ExecutionHandle{Conversation: f.state.Conversation, Generation: f.state.Generation}) {
		return piruntime.ErrScope
	}
	return nil
}
func (f *piAcceptanceReadFixture) Read(_ context.Context, id backend.Identity) (backend.Transcript, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != piruntime.BackendIdentity(agentbackend.ExecutionHandle{Conversation: f.state.Conversation, Generation: f.state.Generation}) {
		return backend.Transcript{}, piruntime.ErrScope
	}
	f.reads++
	result := backend.Transcript{ThreadID: f.state.Conversation.NativeID, Status: "inProgress", Model: "gpt-4o-mini", ReasoningEffort: "off", Entries: []backend.TranscriptEntry{{Kind: "userMessage", Text: "ORIGINAL_PI", TurnID: "initial"}}}
	if f.reads == 2 {
		result.Status = "idle"
		result.LatestTurnID = "followup"
		result.Entries = append(result.Entries, backend.TranscriptEntry{Kind: "userMessage", Text: "FOLLOWUP_PI", TurnID: "followup"}, backend.TranscriptEntry{Kind: "agentMessage", Text: "CREATION_REPLY_pi", TurnID: "followup"})
	}
	return result, nil
}

func TestPiAcceptanceFollowupScope(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("declared Node required:", err)
	}
	slug := "2026-11-14-followup"
	s, receipt, native := newPiCreationFixtureForSlug(t, slug)
	reader := &piAcceptanceReadFixture{piCreationRuntimeFixture: native}
	s.config.PiCreation.Runtime = reader
	s.piWorkflows = newPiWorkflowComposition(s)
	if s.piWorkflows == nil || s.piWorkflows.runtime != reader {
		t.Fatal("different runtime composition")
	}
	if err := s.initializePiCreation(receipt); err != nil {
		t.Fatal(err)
	}
	s.cancelOperations()
	s.displayRefreshWG.Wait()
	s.operationWG.Wait()
	s.operationMu.Lock()
	delete(s.creations, slug)
	s.operationMu.Unlock()
	if native.ensures != 1 || native.creates != 1 || native.sends != 1 {
		t.Fatalf("initializer baseline: %d/%d/%d", native.ensures, native.creates, native.sends)
	}
	scope := piWorkflowNamespace(native.state.Conversation)
	dispatcher, err := s.piConversationHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected Codex fallback: %s", r.URL.Path)
		w.WriteHeader(500)
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.conversation = dispatcher
	path := "/api/sessions/" + slug + "/thread"
	var mu sync.Mutex
	requests, unexpected := 0, 0
	serve := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		values := r.Header.Values("X-Workspace-Conversation-Scope")
		t.Logf("HTTP_BEFORE_GUARD method=%s path=%s scopePresent=%t scopeMatch=%t scopeCount=%d", r.Method, r.URL.RequestURI(), len(values) > 0, len(values) == 1 && values[0] == scope, len(values))
		if r.Method != http.MethodGet || r.URL.Path != path {
			mu.Lock()
			unexpected++
			mu.Unlock()
			http.Error(w, "unexpected fixture route", 500)
			return
		}
		response := httptest.NewRecorder()
		s.sessionAPI(response, r)
		t.Logf("HTTP_AFTER_GUARD status=%d body=%s", response.Code, func() string {
			if response.Code == 200 {
				return "controlled transcript"
			}
			return strings.TrimSpace(response.Body.String())
		}())
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}
	host := httptest.NewServer(http.HandlerFunc(serve))
	defer host.Close()
	t.Logf("FIXTURE_LISTENER %s PID=%d fakeEnsure/Create/Send=1/1/1", host.URL, os.Getpid())
	reset := func() {
		reader.mu.Lock()
		reader.reads = 0
		reader.binds = 0
		reader.verifies = 0
		reader.mu.Unlock()
		mu.Lock()
		requests = 0
		mu.Unlock()
	}
	evidence := func() (int, int, int) {
		t.Helper()
		reader.mu.Lock()
		reads, binds, verifies := reader.reads, reader.binds, reader.verifies
		reader.mu.Unlock()
		mu.Lock()
		count, bad := requests, unexpected
		mu.Unlock()
		t.Logf("AFTER_CONTROL requests=%d transcriptReads=%d binds=%d verifies=%d fakeEnsure/Create/Send=%d/%d/%d unexpected=%d", count, reads, binds, verifies, native.ensures, native.creates, native.sends, bad)
		if native.ensures != 1 || native.creates != 1 || native.sends != 1 || bad != 0 {
			t.Fatal("read/refusal had native or unlisted effects")
		}
		return count, reads, binds
	}
	for _, mode := range []string{"valid_scope", "matching_reconnect", "mismatching_saved_scope", "stale_page_scope", "unscoped_get_no_leak"} {
		t.Run(mode, func(t *testing.T) {
			reset()
			input, _ := json.Marshal(map[string]string{"origin": host.URL, "slug": slug, "scope": scope, "nativeId": native.state.Conversation.NativeID, "mode": mode})
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, node, "pi_acceptance_followup_contract_test.cjs", string(input))
			output, runErr := command.CombinedOutput()
			t.Logf("ACTUAL_SOURCE_CONTROL\n%s", output)
			count, reads, _ := evidence()
			if runErr != nil {
				t.Fatalf("actual helper contract: %v", runErr)
			}
			switch mode {
			case "valid_scope", "matching_reconnect":
				if count != 2 || reads != 2 {
					t.Fatalf("expected exactly two original-scope reads: %d/%d", count, reads)
				}
			case "stale_page_scope":
				if count != 1 || reads != 0 {
					t.Fatalf("stale exchange retried/read: %d/%d", count, reads)
				}
			default:
				if count != 0 || reads != 0 {
					t.Fatalf("precondition/no-leak entered server: %d/%d", count, reads)
				}
			}
		})
	}
	for _, test := range []struct {
		name    string
		headers []string
		query   string
		status  int
	}{
		{"missing", nil, "", 409}, {"malformed", []string{"malformed"}, "", 409}, {"duplicate", []string{scope, scope}, "", 409},
		{"non_event_query", []string{scope}, "?conversationScope=" + url.QueryEscape(scope), 409},
		{"stale", []string{"pi-workflow-v1:" + strings.Repeat("f", 64)}, "", 404},
	} {
		t.Run("guard_"+test.name, func(t *testing.T) {
			reset()
			r := httptest.NewRequest(http.MethodGet, path+test.query, nil)
			for _, v := range test.headers {
				r.Header.Add("X-Workspace-Conversation-Scope", v)
			}
			response := httptest.NewRecorder()
			serve(response, r)
			count, reads, binds := evidence()
			if response.Code != test.status || count != 1 || reads != 0 || binds != 0 {
				t.Fatalf("guard: status=%d requests=%d reads=%d binds=%d body=%s", response.Code, count, reads, binds, response.Body.String())
			}
			expected := "The selected Pi conversation changed. Reload the session."
			if test.status == 404 {
				expected = "conversation is unavailable"
			}
			if !strings.Contains(response.Body.String(), expected) {
				t.Fatal("wrong refusal", response.Body.String())
			}
		})
	}
}

func TestPiTranscriptUsesSharedSanitizedMarkdownForFullPageAndLive(t *testing.T) {
	s := newTestServer(t)
	defer s.Close()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("declared Node required:", err)
	}
	asset := httptest.NewRecorder()
	s.Handler().ServeHTTP(asset, httptest.NewRequest(http.MethodGet, "/codex/assets/conversation.js", nil))
	if asset.Code != http.StatusOK {
		t.Fatal("shared transcript module unavailable")
	}
	text := "Hi!\n\n- first\n- second\n\n<script>alert(1)</script>"
	ci, _ := monitorTranscriptSources()
	monitor := monitorTranscriptEnvelope(t, ci, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", Conclusion: "success"})
	for _, id := range []string{"completed", "pi-stream"} {
		envelope := "Team assignment from implementer0 to lead:\n\nExact **report**."
		preserved := &backend.TranscriptCommunication{Kind: "team", From: "architect0", To: "reviewer0"}
		transcript := backend.Transcript{Entries: []backend.TranscriptEntry{
			{Kind: "agentMessage", ItemID: id, Text: text, HTML: html.EscapeString(text)},
			{Kind: "userMessage", ItemID: "team", Text: envelope, ClientUserMessageID: "original", ClientUserMessageDigest: piruntime.MessageDigest(envelope)},
			{Kind: "userMessage", ItemID: "preclassified", Text: envelope, Communication: preserved},
			{Kind: "userMessage", ItemID: "user", Text: "Discuss Team assignment from implementer0 to lead:\n\nwithout an envelope."},
			{Kind: "toolCall", ItemID: "report", Communication: &backend.TranscriptCommunication{Kind: "team", To: "lead"}},
			{Kind: "thinking", ItemID: "thinking"}, {Kind: "toolResult", ItemID: "tool"}, {Kind: "error", ItemID: "error"},
			{Kind: "userMessage", ItemID: "monitor", Text: monitor, ClientUserMessageID: "monitor-input", ClientUserMessageDigest: piruntime.MessageDigest(monitor)},
		}}
		s.presentPiTranscript(&transcript)
		got := transcript.Entries[0]
		if got.Text != text || !strings.Contains(got.HTML, "<p>Hi!</p>") || !strings.Contains(got.HTML, "<ul>") || strings.Contains(got.HTML, "<script>") {
			t.Fatalf("shared Markdown: %#v", got)
		}
		team := transcript.Entries[1]
		if team.Communication == nil || *team.Communication != (backend.TranscriptCommunication{Kind: "team", From: "implementer0", To: "lead"}) || team.Text != envelope || team.ClientUserMessageID != "original" || team.ClientUserMessageDigest != piruntime.MessageDigest(envelope) || !strings.Contains(team.HTML, "<strong>report</strong>") {
			t.Fatal("team presentation changed canonical input or lost metadata", team)
		}
		if transcript.Entries[2].Communication != preserved || preserved.From != "architect0" || transcript.Entries[3].Communication != nil {
			t.Fatal("existing metadata or ordinary message changed")
		}
		projectedMonitor := transcript.Entries[len(transcript.Entries)-1]
		if projectedMonitor.Activity == nil || projectedMonitor.Activity.Action != "monitorOutcome" || projectedMonitor.Activity.Status != "passed" || projectedMonitor.Text != monitor || projectedMonitor.ClientUserMessageDigest != piruntime.MessageDigest(monitor) || projectedMonitor.DisplayText == nil || projectedMonitor.Details != monitor {
			t.Fatal("Pi full/live monitor projection lost identity or presentation")
		}
		input, err := json.Marshal(map[string]any{"source": asset.Body.String(), "entries": transcript.Entries})
		if err != nil {
			t.Fatal(err)
		}
		// Consume the real shared filter functions with the actual Pi projection.
		script := `import assert from "node:assert/strict"; import fs from "node:fs";
const {source,entries}=JSON.parse(fs.readFileSync(0,"utf8"));
const start=source.indexOf("export function transcriptEntryPresentation("), end=source.indexOf("// This is display text",start);
assert(start>=0&&end>start);
const shared=await import("data:text/javascript,"+encodeURIComponent(source.slice(start,end)));
const ids=filter=>entries.filter(e=>shared.transcriptEntryVisible(e,filter)).map(e=>e.itemId);
assert.deepEqual(ids("messages"),[entries[0].itemId,"user","error"]);
assert.deepEqual(ids("team"),["team","preclassified","report","error"]);
assert.deepEqual(ids("activity"),["thinking","tool","error","monitor"]);
assert.deepEqual(ids("all"),entries.map(e=>e.itemId));
assert.equal(shared.transcriptEntryPresentation(entries[1]).label,"implementer0 → lead");`
		command := exec.Command(node, "--input-type=module", "-e", script)
		command.Stdin = strings.NewReader(string(input))
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("shared Pi filters: %v\n%s", err, output)
		}
	}
}

func TestPiUploadOwnerRubyProjectionMatchesGoEscaping(t *testing.T) {
	ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: "/workspace/<>&\u2028\u2029雪", Slug: "example", Incarnation: strings.Repeat("a", 64)}, Backend: agentbackend.Pi, Member: "lead", Incarnation: strings.Repeat("b", 64)}
	member := ref
	member.Member = "implementer0"
	member.Incarnation = strings.Repeat("c", 64)
	capture := map[string]any{"binding": map[string]any{"workspace": ref.Session.Workspace, "slug": ref.Session.Slug, "session_incarnation": ref.Session.Incarnation}, "members": []any{map[string]any{"Slot": map[string]any{"Member": ref.Member, "Incarnation": ref.Incarnation}}, map[string]any{"Slot": map[string]any{"Member": member.Member, "Incarnation": member.Incarnation}}}}
	encoded, _ := json.Marshal(capture)
	script := `require ARGV[0]; puts JSON.generate(WorkspaceSessionBackends.pi_upload_threads(JSON.parse(STDIN.read)))`
	source, _ := filepath.Abs("../../../libexec/workspace-session-backends.rb")
	command := exec.Command("ruby", "-e", script, source)
	command.Stdin = strings.NewReader(string(encoded))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("Ruby projection: %v %s", err, output)
	}
	var got []string
	if json.Unmarshal(output, &got) != nil || !slices.Equal(got, []string{piUploadThread(ref), piUploadThread(member)}) {
		t.Fatalf("owner encoding mismatch: %s", output)
	}
}
