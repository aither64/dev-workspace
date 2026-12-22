package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/piproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"golang.org/x/sys/unix"
)

type preparationStatus struct {
	Backend            string `json:"backend,omitempty"`
	RequestID          string `json:"requestId"`
	ReceiptID          string `json:"receiptId"`
	Attempt            int    `json:"attempt"`
	PreparationAttempt int    `json:"preparationAttempt"`
	URL                string `json:"url"`
	Slug               string `json:"slug,omitempty"`
	CanonicalURL       string `json:"canonicalUrl,omitempty"`
	State              string `json:"state"`
	Phase              string `json:"phase"`
	Detail             string `json:"detail,omitempty"`
	Error              string `json:"error,omitempty"`
	InitialRequest     string `json:"initialRequest,omitempty"`
	CanRetry           *bool  `json:"canRetry,omitempty"`
	CanSetName         bool   `json:"canSetName,omitempty"`
	StartedAt          string `json:"startedAt"`
	UpdatedAt          string `json:"updatedAt"`
}

// A pending launch is repaired once in this process. A dispatched worker that
// stops needs explicit retry; confirmation must never dispatch it again.
type preparationWork struct {
	attempt          int
	dispatched       bool
	stopped          bool
	managedProvision *snajpagentProvisionGrant
}

// Published records replace their immutable input snapshots. Capture the record,
// work and existence together so response projection never rereads preparation
// state after confirmation releases its locks.
type preparationStatusSnapshot struct {
	passive bool
	record  sessionPreparation
	work    preparationWork
	exists  bool
	managed *preparationStatus
	release func()
}

var errPreparationPiStale = errors.New("Pi provider settings have changed. Review your selection.")

var errPreparationCatalogStale = errors.New("The starting team catalog changed. Reload the form to review your selection.")

var errPreparationStatusBusy = errors.New("preparation status is busy")

func (s *Server) writePreparationError(w http.ResponseWriter, r *http.Request, id string, status int, err error) {
	if errors.Is(err, errPreparationStatusBusy) {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"requestId": id, "code": "preparation_status_busy", "error": http.StatusText(http.StatusServiceUnavailable),
		})
		return
	}
	if errors.Is(err, errPreparationPersistenceUnconfirmed) || errors.Is(err, uploads.ErrPersistenceUnconfirmed) {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"requestId": id, "code": "preparation_persistence_unconfirmed",
			"error": "The portal could not confirm the saved request. Try again.",
		})
		return
	}
	s.writeError(w, r, status, err.Error())
}

func (s *Server) confirmPreparationStatus(ctx context.Context, id, progressReceipt string, progressPage bool, request ...*http.Request) (preparationStatusSnapshot, error) {
	if len(request) == 1 {
		_, cli := managedNewCLI(ctx)
		if snapshot, handled, err := s.confirmManagedPreparationStatus(request[0], id, progressPage); handled || cli {
			if progressPage && errors.Is(err, errPreparationPersistenceUnconfirmed) {
				err = errors.New("The portal couldn’t load the session status. Reload this page to check again.")
			}
			return snapshot, err
		}
	}
	_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return preparationStatusSnapshot{}, err
	}
	defer unlock()
	if err := s.requireCurrentHostProfile(); err != nil {
		return preparationStatusSnapshot{}, err
	}
	if err := s.uploadCreationMu.Lock(ctx); err != nil {
		return preparationStatusSnapshot{}, err
	}
	defer s.uploadCreationMu.Unlock()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.preparations[id].managedNew() {
		return preparationStatusSnapshot{}, nil
	}
	if err := s.confirmPreparationLocked(id); err != nil {
		return preparationStatusSnapshot{}, err
	}
	record, exists := s.preparations[id]
	foreign := !exists || s.foreignPreparations[id]
	if foreign {
		observed, path, err := s.readConfirmedPreparationUUID(ctx, id, false)
		if err != nil {
			return preparationStatusSnapshot{}, err
		}
		if path == "" || observed.managedNew() {
			return preparationStatusSnapshot{}, nil
		}
		record = observed
	} else if err := s.requirePreparationVersion(record); err != nil {
		return preparationStatusSnapshot{}, err
	}
	work := s.preparationWork[id]
	progress := progressPage || (progressReceipt != "" && progressReceipt == record.ReceiptID)
	if !progress {
		if err := s.requirePreparationUploads(record); err != nil {
			return preparationStatusSnapshot{}, err
		}
	}
	if record.State == "accepting" || (record.State == "running" && !progress &&
		(foreign || work.attempt != record.Attempt || !work.dispatched)) {
		// Directory confirmation cannot establish that an undispatched
		// attempt can be recovered by this process. Keep the saved POST.
		return preparationStatusSnapshot{}, errPreparationPersistenceUnconfirmed
	}
	return preparationStatusSnapshot{record: record, work: work, exists: true, passive: foreign}, nil
}

func looksLikePreparationPath(value *url.URL) bool {
	for _, prefix := range []string{"/creations", "/api/session-creations"} {
		if strings.HasPrefix(value.Path, prefix) || strings.HasPrefix(value.EscapedPath(), prefix) || strings.HasPrefix(path.Clean(value.Path), prefix) {
			return true
		}
	}
	return false
}

func preparationPathID(value *url.URL) (string, string, bool) {
	if value.RawPath != "" || value.EscapedPath() != value.Path {
		return "", "", false
	}
	if strings.HasPrefix(value.Path, "/creations/") {
		id := strings.TrimSuffix(strings.TrimPrefix(value.Path, "/creations/"), "/")
		return id, "", validPreparationID(id) && value.Path == "/creations/"+id+"/"
	}
	rest, ok := strings.CutPrefix(value.Path, "/api/session-creations/")
	if !ok {
		return "", "", false
	}
	id, action, found := strings.Cut(rest, "/")
	validAction := !found || action == "retry" || action == "name"
	return id, action, validPreparationID(id) && validAction
}

func validPreparationPath(value *url.URL) bool { _, _, valid := preparationPathID(value); return valid }

func (s *Server) preparationRoute(w http.ResponseWriter, r *http.Request) {
	id, action, valid := preparationPathID(r.URL)
	if !valid {
		http.NotFound(w, r)
		return
	}
	if _, cli := managedNewCLI(r.Context()); cli && (action != "" || !strings.HasPrefix(r.URL.Path, "/api/")) {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost && action != "" {
		s.withCreationMutation(w, r, func(transition *os.File) {
			if s.mutateManagedPreparation(w, r, transition, id, action) {
				return
			}
			if err := s.requireCurrentHostProfile(); err != nil {
				s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
				return
			}
			if action == "name" {
				s.setPreparationName(w, r, id)
			} else {
				s.retryPreparation(w, r, id)
			}
		})
		return
	}
	if r.Method != http.MethodGet || action != "" {
		http.NotFound(w, r)
		return
	}
	progressPage := !strings.HasPrefix(r.URL.Path, "/api/")
	var progressReceipt string
	if values := r.Header.Values("X-Workspace-Preparation-Receipt"); len(values) == 1 && messageDigestPattern.MatchString(values[0]) {
		progressReceipt = values[0]
	}
	snapshot, err := s.confirmPreparationStatus(r.Context(), id, progressReceipt, progressPage, r)
	if snapshot.release != nil {
		defer snapshot.release()
	}
	if err != nil {
		s.writePreparationError(w, r, id, http.StatusServiceUnavailable, err)
		return
	}
	status, ok := s.preparationStatusFromSnapshot(id, snapshot)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		s.writeJSON(w, http.StatusOK, status)
		return
	}
	s.render(w, "creation", pageData{InitialRequest: status.InitialRequest, Preparation: &status})
}

func (s *Server) preparationStatus(id string) (preparationStatus, bool) {
	s.operationMu.Lock()
	record, ok := s.preparations[id]
	work := s.preparationWork[id]
	foreign := s.foreignPreparations[id]
	s.operationMu.Unlock()
	if !ok || foreign {
		observed, path, err := s.readConfirmedPreparationUUID(s.operationContext, id, false)
		if err != nil || path == "" {
			return preparationStatus{}, false
		}
		return s.preparationStatusFromSnapshot(id, preparationStatusSnapshot{record: observed, exists: true, passive: true})
	}
	return s.preparationStatusFromSnapshot(id, preparationStatusSnapshot{record: record, work: work, exists: ok})
}

func (s *Server) preparationStatusFromSnapshot(id string, snapshot preparationStatusSnapshot) (preparationStatus, bool) {
	if snapshot.managed != nil {
		return *snapshot.managed, true
	}
	if !snapshot.exists || snapshot.record.managedNew() {
		return preparationStatus{}, false
	}
	record, work := snapshot.record, snapshot.work
	status := preparationStatus{RequestID: id, ReceiptID: record.ReceiptID, Attempt: record.Attempt, PreparationAttempt: record.Attempt,
		URL: "/creations/" + id + "/", State: record.State, Phase: record.Phase, Error: record.Error,
		StartedAt: record.StartedAt, UpdatedAt: record.UpdatedAt}
	if record.Schema >= 2 {
		status.Backend = "pi"
	}
	if record.Snapshot != nil {
		status.InitialRequest = record.Snapshot.Input.RawPrompt
	}
	if record.State == "running" && work.attempt == record.Attempt && (!work.dispatched || work.stopped) {
		status.State, status.Phase = "paused", "stopped"
		status.Error = "Session preparation stopped. Retry to continue."
	}
	status.CanSetName = canSetPreparationName(record, status.State)
	if record.Slug == "" {
		return status, true
	}
	if record.State == "terminal" {
		epoch, err := session.CompletedRemovalHistory(s.config.Workspace, record.Slug, s.config.UserStateRoot)
		status.State = record.Terminal
		if err != nil || epoch != record.Epoch {
			status.State = "gone"
			status.Error = "The original session is no longer available."
			return status, true
		}
		if record.Terminal == "ready" {
			if _, err := session.Find(s.config.Workspace, record.Slug); err != nil {
				status.State, status.Error = "gone", "The original session is no longer available."
				return status, true
			}
			s.operationMu.Lock()
			current, exists := s.creations[record.Slug]
			s.operationMu.Unlock()
			if exists && current.ReceiptID != record.ReceiptID {
				status.State = "gone"
				status.Error = "The recorded session was replaced."
				return status, true
			}
			status.Slug, status.CanonicalURL = record.Slug, "/"+record.Slug+"/"
		}
		return status, true
	}
	var receipt creationReceipt
	var exists bool
	if snapshot.passive {
		if current, err := s.readConfirmedCreation(record.Slug); err == nil && current != nil {
			receipt, exists = *current, true
		}
	} else {
		receipt, exists = s.currentCreation(record.Slug)
	}
	if exists && preparationReceiptMatches(record, receipt) {
		status.Slug, status.CanonicalURL = record.Slug, "/"+record.Slug+"/"
		status.State, status.Phase, status.Detail = receipt.State, "initializing", receipt.Phase
		status.Attempt, status.UpdatedAt, status.Error = receipt.Attempt, receipt.UpdatedAt, receipt.Error
		if receipt.State == "conflict" || receipt.State == "cancelled" {
			status.CanonicalURL = ""
		}
	} else if record.State == "handed_off" {
		status.State, status.Error = "conflict", "The recorded session creation identity changed."
	}
	return status, true
}

func preparationCreationRequest(record sessionPreparation) creationRequest {
	input := record.Snapshot.Input
	request := creationRequest{Backend: input.Backend, BrowserNotificationsEnabled: input.BrowserNotificationsEnabled, AutomaticGoals: input.AutomaticGoals, Kind: "new", Slug: record.Slug, Goal: record.Snapshot.Goal, Sensitive: input.Sensitive, Daybreak: input.Daybreak,
		Model: strings.TrimSpace(input.Model.Value), Effort: strings.TrimSpace(input.Effort.Value), Provider: input.Provider}
	if record.Snapshot.Preset != nil {
		request.Team, request.CatalogDigest = record.Snapshot.Preset.ID, record.Snapshot.Preset.CatalogDigest
		request.directTeam = record.Snapshot.Preset
	}
	return request
}

func preparationReceiptMatches(record sessionPreparation, receipt creationReceipt) bool {
	if record.Snapshot == nil || record.Handoff == nil {
		return false
	}
	request := preparationCreationRequest(record)
	expectedSchema := 1
	if request.directTeam != nil {
		expectedSchema = 3
	}
	if record.Schema >= 2 {
		expectedSchema = 4
		intent, err := receipt.piIntent()
		if err != nil || request.directTeam == nil || record.Snapshot.Pi == nil || intent.ProviderSelection.CatalogDigest != record.Snapshot.Pi.CatalogDigest || intent.ProviderSelection.SubscriptionAccountProof != record.Snapshot.Pi.SubscriptionAccountProof {
			return false
		}
		frozen := record.Snapshot.Pi.Default
		if request.Provider != "" {
			frozen.Subscription = piRequestedSubscription(request.Provider, request.Daybreak)
		}
		policy := intent.ProviderSelection.Policy
		if len(frozen.Chain) == 0 || len(intent.Conversations) != len(request.directTeam.Members)+1 || len(policy.Overrides) != len(intent.Conversations) ||
			!reflect.DeepEqual(policy.Default, piproviders.VersionedSelection{Revision: 1, Selection: frozen}) {
			return false
		}
		for index, conversation := range intent.Conversations {
			model, effort := request.directTeam.LeadModel, request.directTeam.LeadEffort
			if index > 0 {
				member := request.directTeam.Members[index-1]
				if conversation.Address != member.Address {
					return false
				}
				model, effort = member.Model, member.Effort
			}
			expected := copyPiSelection(frozen)
			expected.Chain[0].ModelID, expected.Chain[0].Thinking = model, effort
			override := piproviders.Override{Member: piproviders.MemberKey{Address: conversation.Address, Incarnation: conversation.Incarnation}, Value: piproviders.VersionedSelection{Revision: 1, Selection: expected}}
			if !reflect.DeepEqual(policy.Overrides[index], override) {
				return false
			}
		}
	}
	return receipt.Schema == expectedSchema && receipt.Workspace == record.Workspace && receipt.ReceiptID == record.ReceiptID &&
		receipt.DeletionHistorySHA256 == record.Epoch && sameCreationRequest(receipt.Request, request) &&
		reflect.DeepEqual(receipt.DirectTeam, request.directTeam) &&
		(request.directTeam == nil || (receipt.Model == request.directTeam.LeadModel && receipt.Effort == request.directTeam.LeadEffort))
}

func (s *Server) freezePreparationPreset(input preparationInput) (*teamruntime.Preset, error) {
	if !input.Team.Present && !input.Catalog.Present {
		if input.DaybreakPreset != "" {
			return nil, errPreparationDaybreakPreset
		}
		if s.installedTeams != nil && s.installedTeams.Managed {
			return nil, errors.New("select a starting team and reload the form")
		}
		if err := validateCreationSettings(strings.TrimSpace(input.Model.Value), strings.TrimSpace(input.Effort.Value)); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if !input.Team.Present || !input.Catalog.Present || input.Model.Present != input.Effort.Present ||
		s.installedTeams == nil || !s.installedTeams.Managed || s.installedTeams.Catalog == nil {
		return nil, errors.New("invalid starting team selection")
	}
	if input.Catalog.Value != s.installedTeams.Catalog.CatalogDigest {
		return nil, errPreparationCatalogStale
	}
	preset, err := teamruntime.FindCatalogPreset(*s.installedTeams.Catalog, strings.TrimSpace(input.Team.Value))
	if err != nil {
		return nil, err
	}
	if input.Backend == "pi" {
		preset, err = teamruntime.ProjectPiPreset(preset)
		if err != nil {
			return nil, err
		}
	}
	if input.DaybreakPreset != "" {
		if err := s.requireDaybreakStartingPreset(input); err != nil {
			return nil, err
		}
		preset, err = teamruntime.ProjectDaybreakPreset(preset, input.DaybreakPreset)
		if err != nil {
			return nil, err
		}
	}
	model, effort := strings.TrimSpace(input.Model.Value), strings.TrimSpace(input.Effort.Value)
	if model != "" || effort != "" {
		if model == "" || effort == "" || validateCreationSettings(model, effort) != nil {
			return nil, errors.New("select a Codex model and reasoning effort together")
		}
		preset.LeadModel, preset.LeadEffort = model, effort
	}
	if err := validDirectTeamPreset(preset); err != nil {
		return nil, err
	}
	if err := preset.ValidateCreationSize(); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(preset)
	if err != nil {
		return nil, err
	}
	var frozen teamruntime.Preset
	if err := json.Unmarshal(encoded, &frozen); err != nil {
		return nil, err
	}
	return &frozen, nil
}

func preparationForm(r *http.Request) (string, preparationInput, error) {
	return preparationFormWithFiles(r, false, false)
}

func preparationFormWithFiles(r *http.Request, allowManagedFiles, suggestName bool) (string, preparationInput, error) {
	var input preparationInput
	for key, values := range r.Form {
		if key != "attachmentIds" && len(values) != 1 {
			return "", input, errors.New("duplicate session request field")
		}
		switch key {
		case "backend", "piProviderDigest", "clientRequestId", "goal", "creation_date", "name", "uploadScope", "attachmentIds", "team", "catalogDigest", "model", "effort", "sensitive", "daybreak", "daybreakPreset", "browserNotificationsEnabled", "automaticGoals", "provider":
		default:
			return "", input, errors.New("unknown session request field")
		}
	}
	backend := r.FormValue("backend")
	if backend == "codex" {
		backend = ""
	}
	_, piTokenPresent := r.Form["piProviderDigest"]
	if (backend != "" && backend != "pi" && backend != snajpagentNewBackend) || (backend != "pi" && piTokenPresent) {
		return "", input, errors.New("invalid session backend selection")
	}
	id := r.FormValue("clientRequestId")
	if !validPreparationID(id) {
		return "", input, errors.New("invalid session request ID")
	}
	present := func(key string) preparationValue { _, ok := r.Form[key]; return preparationValue{ok, r.FormValue(key)} }
	if value := r.FormValue("sensitive"); value != "" && value != "true" {
		return "", input, errors.New("invalid session sensitivity")
	}
	daybreak, err := creationDaybreak(r)
	if err != nil {
		return "", input, err
	}
	input = preparationInput{Daybreak: daybreak, DaybreakPreset: r.FormValue("daybreakPreset"), Backend: backend, PiProviderDigest: r.FormValue("piProviderDigest"), Sensitive: r.FormValue("sensitive") == "true", RawPrompt: r.FormValue("goal"), Date: r.FormValue("creation_date"), CustomName: strings.TrimSpace(r.FormValue("name")),
		UploadScope: r.FormValue("uploadScope"), Attachments: append([]string{}, r.Form["attachmentIds"]...),
		Team: present("team"), Catalog: present("catalogDigest"), Model: present("model"), Effort: present("effort"), Provider: r.FormValue("provider")}
	if _, present := r.Form["daybreakPreset"]; present && !validDaybreakPresetInput(input) {
		return "", preparationInput{}, errPreparationDaybreakPreset
	}
	if value, found := r.Form["browserNotificationsEnabled"]; found {
		if len(value) != 1 || (value[0] != "true" && value[0] != "false") {
			return "", input, errors.New("invalid browser notification preference")
		}
		enabled := value[0] == "true"
		input.BrowserNotificationsEnabled = &enabled
	}
	if values, found := r.Form["automaticGoals"]; found {
		if input.Backend == "pi" || len(values) != 1 || (values[0] != "true" && values[0] != "false") {
			return "", input, errors.New("invalid automatic goal preference")
		}
		enabled := values[0] == "true"
		input.AutomaticGoals = &enabled
	}
	if backend == snajpagentNewBackend {
		if _, ok := managedNewInput(input); !ok || input.CustomName != r.FormValue("name") ||
			!allowManagedFiles && len(input.Attachments) != 0 {
			return "", preparationInput{}, errors.New("invalid session request")
		}
		for _, key := range []string{"uploadScope", "name", "goal", "creation_date", "model", "effort", "provider"} {
			if _, present := r.Form[key]; !present {
				return "", preparationInput{}, errors.New("invalid session request")
			}
		}
		name := input.CustomName
		if suggestName && name == "" {
			name = "session" // Validate the date before a short name is selected.
		}
		if _, err := creationDestination(name, input.Date); err != nil {
			return "", preparationInput{}, errors.New("invalid session request")
		}
	}
	return id, input, nil
}

func newDaybreakRejectionMessage(err error, models []codex.Model) string {
	var failure *teamruntime.DaybreakWorkerError
	if errors.Is(err, codex.ErrAccessProgramUnavailable) && errors.As(err, &failure) {
		for _, model := range models {
			if model.Model == failure.Model && model.AvailableAccessPrograms != nil &&
				model.AvailableAccessPrograms.DaybreakAvailability == "unavailableForModel" {
				return fmt.Sprintf("The selected provider doesn't offer Daybreak for %s's model %q. Turn off Daybreak or choose a model and starting team that support it.", failure.Worker, failure.Model)
			}
		}
	}
	return err.Error()
}

func (s *Server) createPreparation(w http.ResponseWriter, r *http.Request) {
	id, input, err := preparationForm(r)
	if err == nil && input.Backend == snajpagentNewBackend {
		err = errors.New("invalid session backend selection")
	}
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if len(input.Attachments) == 0 {
		if err := s.uploadStore.ValidateInitialText(input.RawPrompt); err != nil {
			s.writePreparationError(w, r, id, http.StatusConflict, err)
			return
		}
	}
	// Legacy Codex retains its validation order. Blue and Pi replay identify
	// their saved input before consulting current composition.
	if input.Backend == "" && input.DaybreakPreset != teamruntime.DaybreakBluePreset {
		if err := s.validateCreationProvider(input.Provider); err != nil {
			s.writeError(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	// Saved IDs replay their frozen input. A concurrent POST may accept this
	// ID during discovery, so decide replay and admission under the locks below.
	var providerModels []codex.Model
	var discoveryErr error
	codexDaybreak := input.Backend == "" && input.Daybreak
	codexDirect := input.Backend == "" && input.Provider == "openai" &&
		(input.Team.Present || strings.TrimSpace(input.Model.Value) != "")
	if codexDaybreak || codexDirect {
		s.operationMu.Lock()
		_, saved := s.preparations[id]
		s.operationMu.Unlock()
		if !saved {
			_, path, err := s.readPreparationUUID(id)
			if err == nil && path == "" {
				provider := input.Provider
				if input.DaybreakPreset != "" {
					discoveryErr = s.requireDaybreakStartingPreset(input)
					provider = "openai"
				}
				if discoveryErr == nil {
					providerModels, discoveryErr = s.creationProviderModels(r.Context(), provider)
				}
			} else {
				discoveryErr = err
			}
		}
	}
	unlockUploads, err := s.lockCreationUploads(r.Context())
	if err != nil {
		s.writeError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer unlockUploads()
	s.operationMu.Lock()
	record, exists := s.preparations[id]
	catalogRejected, piRejected, codexSelectionRejected, piDirectRejected := false, false, false, false
	digest := inputPreparationDigest(input)
	var observed sessionPreparation
	observe := func() (bool, error) {
		winner, path, err := s.readConfirmedPreparationUUID(r.Context(), id, true)
		if path != "" && (winner.managedNew() || winner.InputDigest != versionedPreparationDigest(input, winner.InputVersion)) {
			return false, errors.New("Session request ID was reused with different input.")
		}
		if err != nil || path == "" {
			return false, err
		}
		if winner.State == "accepting" || winner.State == "running" {
			return false, errPreparationPersistenceUnconfirmed
		}
		observed = winner
		return true, nil
	}
	foreign := false
	if !exists || s.foreignPreparations[id] {
		exists = false
		foreign, err = observe()
	}
	if exists {
		digest = versionedPreparationDigest(input, record.InputVersion)
		if record.InputDigest != digest {
			s.operationMu.Unlock()
			s.writeError(w, r, http.StatusConflict, "Session request ID was reused with different input.")
			return
		}
		err = s.confirmPreparationLocked(id)
		if err == nil {
			err = s.requirePreparationVersion(record)
		}
		if err == nil && record.State != "accepting" {
			err = s.confirmPreparationAdmission(r.Context(), record, false)
		}

		if work := s.preparationWork[id]; err == nil && s.closing && work.attempt == record.Attempt && !work.dispatched {
			err = errors.New("portal is stopping")
		}
		if err == nil && record.State == "accepting" {
			if s.closing {
				err = errors.New("portal is stopping")
			} else {
				err = s.finishAcceptingPreparationLocked(r.Context(), &record)
			}
		}
		if err == nil && !s.closing {
			s.launchPreparationLocked(s.preparations[id])
		}
	} else if err == nil && !foreign {
		err = s.requireCreationWriter()
		if s.closing {
			err = errors.New("portal is stopping")
		}
		var preset *teamruntime.Preset
		var pi *preparationPi
		if err == nil {
			preset, err = s.freezePreparationPreset(input)
			catalogRejected = errors.Is(err, errPreparationCatalogStale)
		}
		if err == nil && (codexDaybreak || codexDirect) {
			err = discoveryErr
			if err == nil {
				lead := codex.ThreadSettings{Model: strings.TrimSpace(input.Model.Value), ReasoningEffort: strings.TrimSpace(input.Effort.Value)}
				if input.DaybreakPreset == teamruntime.DaybreakBluePreset {
					lead.Model, lead.ReasoningEffort = preset.LeadModel, preset.LeadEffort
					err = teamruntime.ValidateDaybreakBlueWorkers(providerModels, lead, preset.Members)
				} else if codexDaybreak {
					err = validateDaybreakCreationModels(providerModels, lead, preset)
				} else {
					err = validateDirectCreationModels(providerModels, lead, preset)
				}
			}
			codexSelectionRejected = err != nil
		}
		if err == nil && input.Backend == "pi" {
			pi, err = s.freezePiPreparation(input, preset)
			piRejected = errors.Is(err, errPreparationPiStale)
			piDirectRejected = input.Provider == "openai" && err != nil && !piRejected
		}
		if err == nil {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			record = sessionPreparation{Schema: 1, Workspace: s.config.Workspace, RequestID: id, InputVersion: 1, InputDigest: digest,
				Attempt: 1, State: "accepting", Phase: "accepting", StartedAt: now, UpdatedAt: now,
				Snapshot: &preparationSnapshot{Input: input, Preset: preset, Pi: pi}}
			if input.Backend == "pi" {
				record.Schema, record.InputVersion = 3, 3
			}
			record.SnapshotDigest = preparationDigest(record.Snapshot)
			if err == nil {
				err = s.uploadStore.ValidatePreparation(r.Context(), id, input.UploadScope, input.RawPrompt, input.Attachments)
			}
			if err == nil {
				err = s.publishOrdinaryPreparation(&record)
				if published, ok := s.preparations[id]; ok && published.ReceiptID == record.ReceiptID {
					s.pendingPreparationLocked(published)
				}
				if errors.Is(err, os.ErrExist) {
					foreign, err = observe()
					if err == nil && !foreign {
						err = creationIdentityHeld
					}
				}
			}
			if err == nil && !foreign {
				err = s.finishAcceptingPreparationLocked(r.Context(), &record)
			}
			if err == nil && !foreign {
				s.launchPreparationLocked(record)
			}
		}
	}
	if err == nil && !foreign {
		current := s.preparations[id]
		work := s.preparationWork[id]
		if current.State == "accepting" || (current.State == "running" && (work.attempt != current.Attempt || !work.dispatched)) {
			err = errPreparationPersistenceUnconfirmed
		}
	}

	s.operationMu.Unlock()
	if err != nil {
		if errors.Is(err, errPreparationDaybreakPreset) {
			s.writeJSON(w, http.StatusConflict, map[string]string{"requestId": id, "code": "preparation_daybreak_rejected", "error": err.Error()})
			return
		}
		if codexSelectionRejected {
			code := "preparation_provider_rejected"
			message := err.Error()
			if codexDaybreak {
				code = "preparation_daybreak_rejected"
				message = newDaybreakRejectionMessage(err, providerModels)
			}
			s.writeJSON(w, http.StatusConflict, map[string]string{"requestId": id, "code": code, "error": message})
			return
		}
		if piDirectRejected {
			s.writeJSON(w, http.StatusConflict, map[string]string{"requestId": id, "code": "preparation_provider_rejected", "error": err.Error()})
			return
		}
		if piRejected {
			s.writeJSON(w, http.StatusConflict, map[string]string{"requestId": id, "code": "preparation_pi_settings_stale", "piProviderDigest": input.PiProviderDigest, "error": err.Error()})
			return
		}
		if catalogRejected {
			// Only this branch proves rejection before any receipt or upload
			// claim. Existing and uncertain requests keep exact-byte recovery.
			s.writeJSON(w, http.StatusConflict, map[string]string{"requestId": id,
				"code": "preparation_catalog_stale", "catalogDigest": input.Catalog.Value, "error": err.Error()})
			return
		}
		s.writePreparationError(w, r, id, http.StatusConflict, err)
		return
	}
	status, _ := s.preparationStatus(id)
	if foreign {
		status, _ = s.preparationStatusFromSnapshot(id, preparationStatusSnapshot{record: observed, exists: true, passive: true})
	}
	if r.Header.Get("Accept") == "application/json" {
		s.writeJSON(w, http.StatusAccepted, status)
	} else {
		http.Redirect(w, r, status.URL, http.StatusSeeOther)
	}
}

func (s *Server) finishAcceptingPreparationLocked(ctx context.Context, record *sessionPreparation) error {
	if s.requireCreationWriter() != nil || s.foreignPreparations[record.RequestID] {
		return creationAdmissionHeld
	}
	if err := s.confirmPreparationLocked(record.RequestID); err != nil {
		return err
	}
	if err := s.requirePreparationVersion(*record); err != nil {
		return err
	}
	if err := s.requirePreparationUploads(*record); err != nil {
		return err
	}
	input := record.Snapshot.Input
	if record.Schema >= 2 {
		if err := s.validatePiPreparation(record.Snapshot); err != nil {
			return err
		}
	}
	if len(input.Attachments) != 0 {
		if err := s.retainCreationUploads(ctx); err != nil {
			return err
		}
	}
	goal, err := s.uploadStore.ClaimPreparation(ctx, record.RequestID, input.UploadScope, input.RawPrompt, input.Attachments)
	if err != nil {
		return err
	}
	if record.Snapshot.Goal != "" && record.Snapshot.Goal != goal {
		return errors.New("Accepted attachment goal changed.")
	}
	snapshot := *record.Snapshot
	snapshot.Goal = goal
	record.Snapshot, record.SnapshotDigest = &snapshot, preparationDigest(&snapshot)
	record.State, record.Phase = "running", "naming"
	record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return s.savePreparationForDispatchLocked(*record)
}

func (s *Server) savePreparationForDispatchLocked(record sessionPreparation) error {
	err := s.savePreparation(record)
	if published, ok := s.preparations[record.RequestID]; ok && published.Attempt == record.Attempt &&
		(published.State == "accepting" || published.State == "running") {
		s.pendingPreparationLocked(published)
	}
	return err
}

func (s *Server) pendingPreparationLocked(record sessionPreparation) {
	if s.preparationWork == nil {
		s.preparationWork = make(map[string]preparationWork)
	}
	work := s.preparationWork[record.RequestID]
	if work.attempt != record.Attempt {
		s.preparationWork[record.RequestID] = preparationWork{attempt: record.Attempt}
	}
}

func (s *Server) launchPreparationLocked(record sessionPreparation) {
	work := s.preparationWork[record.RequestID]
	if s.closing || s.requireCreationWriter() != nil || s.foreignPreparations[record.RequestID] || record.managedNew() || record.State != "running" || work.attempt != record.Attempt || work.dispatched || s.preparationUnconfirmed[record.RequestID] != "" {
		return
	}
	if s.requirePreparationVersion(record) != nil || s.requirePreparationUploads(record) != nil {
		return
	}
	work.dispatched = true
	s.preparationWork[record.RequestID] = work
	s.operationWG.Add(1)
	go s.runPreparation(record.RequestID, record.Attempt)
}

// Every worker mutation reacquires the package-transition lock, then upload
// coordination and operationMu. No model call runs under these locks.
func (s *Server) mutatePreparation(ctx context.Context, id string, attempt int, mutate func(*sessionPreparation) error) error {
	_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.requireCurrentHostProfile(); err != nil {
		return err
	}
	unlockUploads, err := s.lockCreationUploads(ctx)
	if err != nil {
		return err
	}
	defer unlockUploads()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	record, ok := s.preparations[id]
	if !ok || record.managedNew() || record.Attempt != attempt || record.State == "terminal" || s.closing || s.requireCreationWriter() != nil || s.foreignPreparations[id] {
		return errors.New("session preparation attempt changed or stopped")
	}
	if err := s.confirmPreparationLocked(id); err != nil {
		return err
	}
	if err := s.requirePreparationVersion(record); err != nil {
		return err
	}
	if record.Snapshot.Goal != "" {
		if err := s.confirmPreparationAdmission(ctx, record, false); err != nil {
			return err
		}
	}
	if err := mutate(&record); err != nil {
		return err
	}
	record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return s.savePreparation(record)
}

func (s *Server) runPreparation(id string, attempt int) {
	defer s.operationWG.Done()
	defer func() {
		s.operationMu.Lock()
		work := s.preparationWork[id]
		if work.attempt == attempt {
			work.stopped = true
			s.preparationWork[id] = work
		}
		s.operationMu.Unlock()
	}()
	s.operationMu.Lock()
	record := s.preparations[id]
	err := s.requirePreparationVersion(record)
	s.operationMu.Unlock()
	var namingOutcome string
	if err == nil && record.Snapshot.Goal == "" {
		err = s.mutatePreparation(s.operationContext, id, attempt, func(current *sessionPreparation) error {
			return s.finishAcceptingPreparationLocked(s.operationContext, current)
		})
		s.operationMu.Lock()
		record = s.preparations[id]
		s.operationMu.Unlock()
	}
	if err == nil && record.Base == "" {
		err = s.confirmPreparationAdmission(s.operationContext, record, false)
	}
	if err == nil && record.Base == "" {
		base, outcome := record.Snapshot.Input.CustomName, "custom"
		if base == "" {
			base, outcome, err = s.namePreparation(s.operationContext, record.Snapshot.Input.RawPrompt, record.Snapshot.Input.Provider)
			namingOutcome = outcome
		}
		if err == nil {
			err = s.mutatePreparation(s.operationContext, id, attempt, func(current *sessionPreparation) error {
				current.Base, current.NamingOutcome, current.Phase = base, outcome, "reserving"
				return nil
			})
		}
	}
	if err == nil {
		err = s.mutatePreparation(s.operationContext, id, attempt, s.reservePreparationLocked)
	}
	if err != nil {
		// Shutdown leaves the last durable running record for startup to pause.
		// A superseded package never gets a separate unguarded outcome write.
		if s.operationContext.Err() != nil {
			return
		}
		_ = s.mutatePreparation(s.operationContext, id, attempt, func(current *sessionPreparation) error {
			current.State, current.Phase, current.Error = "failed", "stopped", err.Error()
			if namingOutcome != "" && current.Base == "" {
				current.NamingOutcome = namingOutcome
			}
			if len(current.Error) > 4096 {
				current.Error = current.Error[:4096]
			}
			return nil
		})
	}
}

func (s *Server) reservePreparationLocked(record *sessionPreparation) error {
	if err := s.reclaimCreationCapacity(record.Slug); err != nil {
		return err
	}
	bySlug := make(map[string]map[string]sessionPreparation)
	if record.Slug == "" {
		records, err := s.scanCreationReservations(s.operationContext)
		if err != nil {
			return err
		}
		bySlug = indexCreationReservations(records)
	}
	for number := 1; number <= maxPreparationMappings+1; number++ {
		slug := record.Slug
		if slug == "" {
			slug = record.Snapshot.Input.Date + "-" + suffixedSessionName(record.Base, number)
		}
		records := bySlug[slug]
		if records == nil {
			// An empty snapshot carries evidence that the directory was
			// checked. A nil snapshot asks the reader to scan it again.
			records = map[string]sessionPreparation{}
		}
		err := s.reservePreparationCandidateLocked(record, slug, records)
		if errors.Is(err, errPreparationOccupied) && record.Slug == "" && record.Snapshot.Input.CustomName == "" && record.NamingOutcome != "custom" {
			continue
		}
		return err
	}
	return errors.New("session name collision limit reached")
}

func indexCreationReservations(records map[string]sessionPreparation) map[string]map[string]sessionPreparation {
	bySlug := make(map[string]map[string]sessionPreparation)
	for id, record := range records {
		if record.Slug == "" || record.State == "terminal" {
			continue
		}
		if bySlug[record.Slug] == nil {
			bySlug[record.Slug] = make(map[string]sessionPreparation)
		}
		bySlug[record.Slug][id] = record
	}
	return bySlug
}

func (s *Server) reservePreparationCandidateLocked(record *sessionPreparation, slug string, records map[string]sessionPreparation) error {
	// An attributable collision can be skipped while its runtime is shared.
	// An ambiguous or busy candidate never selects a different destination.
	if record.Slug == "" {
		occupancy, err := s.readCreationOccupancyFrom(s.operationContext, slug, nil, s.admitOrdinaryCreation, records)
		if err != nil {
			return err
		}
		if occupancy.State == creationOccupied {
			return errPreparationOccupied
		}
	}
	_, err := s.withCreationDestination(slug, func() (creationReceipt, error) {
		return creationReceipt{}, s.handoffPreparationLocked(record, slug)
	})
	return err
}

var errPreparationOccupied = errors.New("session name already exists")

func (s *Server) handoffPreparationLocked(record *sessionPreparation, slug string) error {
	var expected *sessionPreparation
	if record.Slug != "" {
		expected = record
	}
	if expected != nil && record.Schema == 1 {
		_, accepted, err := s.observeOrdinaryCreation(preparationCreationRequest(*record), expected, nil)
		if err != nil {
			return err
		}
		if accepted {
			if err := s.confirmPreparationAdmission(s.operationContext, *record, true); err != nil {
				return err
			}
			record.State, record.Phase, record.Error = "handed_off", "initializing", ""
			return nil
		}
	}
	occupancy, err := s.readCreationOccupancy(s.operationContext, slug, expected, s.admitOrdinaryCreation)
	if err != nil {
		return err
	}
	if record.Slug == "" {
		if occupancy.State != creationFree {
			return errPreparationOccupied
		}
	} else if occupancy.State != creationSameReservation {
		return creationIdentityHeld
	}
	if err := s.requirePreparationVersion(*record); err != nil {
		return err
	}
	if previous := occupancy.OrdinaryReceipt; previous != nil {
		if !preparationReceiptMatches(*record, *previous) {
			return creationIdentityHeld
		}
		if err := s.confirmPreparationAdmission(s.operationContext, *record, true); err != nil {
			return err
		}
		record.State, record.Phase, record.Error = "handed_off", "initializing", ""
		return nil
	}
	if err := s.confirmPreparationAdmission(s.operationContext, *record, false); err != nil {
		return err
	}
	if record.Schema >= 2 {
		if err := s.validatePiPreparation(record.Snapshot); err != nil {
			return err
		}
	}
	if record.Slug == "" {
		record.Slug, record.Epoch = slug, occupancy.Epoch
		request := preparationCreationRequest(*record)
		record.Handoff = &request
		if err := s.savePreparation(*record); err != nil {
			return err
		}
	}
	if err := s.withCreationMetadata(s.requireCreationCapacityLocked); err != nil {
		return err
	}
	input := record.Snapshot.Input
	if len(input.Attachments) > 0 {
		if err := s.uploadStore.BindPreparation(s.operationContext, record.RequestID, input.UploadScope, record.Snapshot.Goal, record.Slug, record.Epoch); err != nil {
			return err
		}
	}
	request := preparationCreationRequest(*record)
	if _, err := s.installCreationLocked(request, record.ReceiptID, record.Epoch, true); err != nil {
		return err
	}
	record.State, record.Phase, record.Error = "handed_off", "initializing", ""
	return nil
}

func (s *Server) retryPreparation(w http.ResponseWriter, r *http.Request, id string) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		ReceiptID string `json:"receiptId"`
		Attempt   int    `json:"attempt"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	unlockUploads, err := s.lockCreationUploads(r.Context())
	if err != nil {
		s.writeError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer unlockUploads()
	s.operationMu.Lock()
	record, ok := s.preparations[id]
	if !ok || record.managedNew() {
		s.operationMu.Unlock()
		http.NotFound(w, r)
		return
	}
	if s.requireCreationWriter() != nil || s.foreignPreparations[id] {
		s.operationMu.Unlock()
		s.writePreparationError(w, r, id, http.StatusConflict, creationAdmissionHeld)
		return
	}
	if err := s.confirmPreparationLocked(id); err != nil {
		s.operationMu.Unlock()
		s.writePreparationError(w, r, id, http.StatusServiceUnavailable, err)
		return
	}
	if err := s.requirePreparationVersion(record); err != nil {
		s.operationMu.Unlock()
		s.writePreparationError(w, r, id, http.StatusConflict, err)
		return
	}
	// An interrupted first acceptance may still need to publish its claim.
	// Only the authorized retry can validate that selection for acceptance.
	if record.Snapshot != nil && record.Snapshot.Goal == "" && len(record.Snapshot.Input.Attachments) != 0 {
		input := record.Snapshot.Input
		err = s.uploadStore.ValidatePreparation(r.Context(), record.RequestID, input.UploadScope, input.RawPrompt, input.Attachments)
	} else {
		err = s.confirmPreparationAdmission(r.Context(), record, false)
	}
	if err != nil {
		s.operationMu.Unlock()
		s.writePreparationError(w, r, id, http.StatusConflict, err)
		return
	}
	if record.State == "handed_off" {
		receipt, exists := s.creations[record.Slug]
		if !exists || !preparationReceiptMatches(record, receipt) {
			s.operationMu.Unlock()
			s.writeError(w, r, http.StatusConflict, "Session creation identity changed.")
			return
		}
		s.operationMu.Unlock()
		// The ordinary endpoint retains sole ownership of attempts after handoff.
		_, statusCode, err := s.retryCreationReceipt(r.Context(), record.Slug, body.ReceiptID, body.Attempt)
		if err != nil {
			s.writeError(w, r, statusCode, err.Error())
			return
		}
		status, _ := s.preparationStatus(id)
		s.writeJSON(w, statusCode, status)
		return
	}
	if body.ReceiptID != record.ReceiptID || body.Attempt != record.Attempt {
		s.operationMu.Unlock()
		s.writeError(w, r, http.StatusConflict, "Creation status changed. Reload before retrying.")
		return
	}
	work := s.preparationWork[id]
	if s.closing && work.attempt == record.Attempt && !work.dispatched {
		s.operationMu.Unlock()
		s.writeError(w, r, http.StatusServiceUnavailable, "Portal is stopping.")
		return
	}
	if record.State == "terminal" {
		s.operationMu.Unlock()
		status, _ := s.preparationStatus(id)
		code := http.StatusAccepted
		if status.State != "ready" {
			code = http.StatusConflict
		}
		s.writeJSON(w, code, status)
		return
	}
	if record.State == "running" && !(work.attempt == record.Attempt && work.stopped) {
		if !s.closing {
			s.launchPreparationLocked(record)
		}
		s.operationMu.Unlock()
		status, _ := s.preparationStatus(id)
		s.writeJSON(w, http.StatusAccepted, status)
		return
	}
	if s.closing {
		s.operationMu.Unlock()
		s.writeError(w, r, http.StatusServiceUnavailable, "Portal is stopping.")
		return
	}
	record.Attempt++
	record.State, record.Error = "running", ""
	if record.Snapshot.Goal == "" {
		record.Phase = "accepting"
	} else {
		record.Phase = "naming"
	}
	if record.Slug == "" {
		err = s.savePreparationForDispatchLocked(record)
	} else {
		_, err = s.withCreationDestination(record.Slug, func() (creationReceipt, error) {
			expected := s.preparations[id]
			occupancy, err := s.readCreationOccupancy(r.Context(), record.Slug, &expected, s.admitOrdinaryCreation)
			if err != nil {
				return creationReceipt{}, err
			}
			if occupancy.State != creationSameReservation {
				return creationReceipt{}, creationIdentityHeld
			}
			if err := s.confirmPreparationAdmission(r.Context(), expected, false); err != nil {
				return creationReceipt{}, err
			}
			return creationReceipt{}, s.savePreparationForDispatchLocked(record)
		})
	}
	if err == nil {
		s.launchPreparationLocked(record)
	}
	s.operationMu.Unlock()
	if err != nil {
		s.writePreparationError(w, r, id, http.StatusInternalServerError, err)
		return
	}
	status, _ := s.preparationStatus(id)
	s.writeJSON(w, http.StatusAccepted, status)
}

func canSetPreparationName(record sessionPreparation, state string) bool {
	return (state == "failed" || state == "paused") && record.Snapshot != nil &&
		record.Snapshot.Goal != "" && record.Snapshot.Input.CustomName == "" &&
		record.Slug == "" && record.Handoff == nil &&
		(record.Base == "" || record.NamingOutcome == "custom")
}

func (s *Server) setPreparationName(w http.ResponseWriter, r *http.Request, id string) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		ReceiptID string `json:"receiptId"`
		Attempt   int    `json:"attempt"`
		Name      string `json:"name"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if _, err := creationDestination(body.Name, "2000-01-01"); err != nil || body.Attempt < 1 {
		s.writeError(w, r, http.StatusBadRequest, "Enter a valid short session name.")
		return
	}
	unlockUploads, err := s.lockCreationUploads(r.Context())
	if err != nil {
		s.writeError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer unlockUploads()
	s.operationMu.Lock()
	record, ok := s.preparations[id]
	if !ok || record.managedNew() {
		s.operationMu.Unlock()
		http.NotFound(w, r)
		return
	}
	if s.requireCreationWriter() != nil || s.foreignPreparations[id] {
		s.operationMu.Unlock()
		s.writePreparationError(w, r, id, http.StatusConflict, creationAdmissionHeld)
		return
	}
	if err := s.confirmPreparationLocked(id); err != nil {
		s.operationMu.Unlock()
		s.writePreparationError(w, r, id, http.StatusServiceUnavailable, err)
		return
	}
	if err := s.requirePreparationVersion(record); err != nil {
		s.operationMu.Unlock()
		s.writePreparationError(w, r, id, http.StatusConflict, err)
		return
	}
	// A lost response can replay the immediately preceding accepted selection.
	// Completed mappings retain the exact custom slug after Base is compacted.
	selected := record.Base
	if record.State == "terminal" && len(record.Slug) > 11 {
		selected = record.Slug[11:]
	}
	replay := body.ReceiptID == record.ReceiptID && record.Attempt == body.Attempt+1 &&
		record.NamingOutcome == "custom" && selected == body.Name
	work := s.preparationWork[id]
	state := record.State
	if state == "running" && work.attempt == record.Attempt && (!work.dispatched || work.stopped) {
		state = "paused"
	}
	if !replay && (body.ReceiptID != record.ReceiptID || body.Attempt != record.Attempt || !canSetPreparationName(record, state)) {
		s.operationMu.Unlock()
		s.writeError(w, r, http.StatusConflict, "Creation status changed. Reload before choosing a name.")
		return
	}
	if err := s.confirmPreparationAdmission(r.Context(), record, false); err != nil {
		s.operationMu.Unlock()
		s.writePreparationError(w, r, id, http.StatusConflict, err)
		return
	}
	if s.closing {
		s.operationMu.Unlock()
		s.writeError(w, r, http.StatusServiceUnavailable, "Portal is stopping.")
		return
	}
	if !replay {
		record.Base, record.NamingOutcome = body.Name, "custom"
		record.Attempt++
		record.State, record.Phase, record.Error = "running", "reserving", ""
		record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		err = s.savePreparationForDispatchLocked(record)
	}
	if err == nil {
		s.launchPreparationLocked(record)
	}
	s.operationMu.Unlock()
	if err != nil {
		s.writePreparationError(w, r, id, http.StatusInternalServerError, err)
		return
	}
	status, _ := s.preparationStatus(id)
	s.writeJSON(w, http.StatusAccepted, status)
}

// This admission permits only bookkeeping of an already durable preparation.
// In particular an unnamed preparation has no scope exemption from a reservation.
func (s *Server) requireSavedPreparationBookkeeping(record sessionPreparation) error {
	identity, err := readHostProfileIdentity(s.config.HostProfile)
	if err != nil || identity != s.hostProfile || record.Workspace != s.config.Workspace {
		return errors.New("saved preparation package or workspace changed")
	}
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if err != nil {
		return s.requireCurrentHostProfile()
	}
	state, err := codexproviders.ReadBindingState(s.config.UserStateRoot, s.config.WorkspaceName, s.config.Workspace, s.config.CodexSocket, catalog)
	if err != nil || state.Schema < 3 {
		return s.requireCurrentHostProfile()
	}
	selected, err := filepath.EvalSymlinks(s.config.HostProfile)
	if err != nil || selected != s.config.PackageRoot {
		return errors.New("saved preparation package generation changed")
	}
	data, err := os.ReadFile(filepath.Join(selected, "share", "workspace-portal", "runtime-contract.json"))
	var contract map[string]json.RawMessage
	if err != nil || session.DecodePiCreationJSON(data, &contract, 64<<10) != nil || !supportsProviderContract(contract, state.Schema) {
		return errors.New("saved preparation consumers are unavailable")
	}
	if record.Slug == "" && state.Operation.Reserved() || state.BlocksSession(record.Slug, "") {
		return errors.New("saved preparation provider scope is fenced")
	}
	return nil
}

func (s *Server) reconcilePreparations(ctx context.Context) error {
	_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlock()
	unlockUploads, err := s.lockCreationUploads(ctx)
	if err != nil {
		return err
	}
	defer unlockUploads()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.creationColdAuthority && len(s.preparations) != 0 {
		if err := s.withExistingCreationMetadataContext(ctx, func() error {
			for _, completed := range []bool{false, true} {
				directory := s.preparationDirectory(completed)
				if err := privatePreparationDirectory(directory); errors.Is(err, os.ErrNotExist) {
					continue
				} else if err != nil {
					return err
				}
				if err := s.confirmObservedPreparation(directory); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return s.reconcilePreparationsLocked(ctx)
}

func (s *Server) reconcilePreparationsLocked(ctx context.Context) error {
	if err := s.requireCreationWriter(); err != nil {
		return err
	}
	var unavailable map[string]error
	ready := make(map[string]creationReceipt)
	if s.creationColdAuthority {
		var claims []uploads.PreparationClaim
		for _, record := range s.preparations {
			if record.managedNew() || s.foreignPreparations[record.RequestID] || record.Snapshot == nil || record.Snapshot.Goal == "" {
				continue
			}
			claim, err := observedPreparationClaim(record)
			if err != nil {
				return err
			}
			if claim.RequestID != "" {
				if receipt, exists := s.creations[record.Slug]; exists && preparedReadyHandoff(record, receipt) {
					proof, err := s.readCreationProof(receipt)
					if err != nil {
						return err
					}
					// Check either exact catalog shape. Tracking can move
					// while this observer waits for the catalog snapshot.
					claim.RequireBound = true
					claim.RemovalThread = proof.ThreadID
					ready[record.RequestID] = receipt
				}
				claims = append(claims, claim)
			}
		}
		var err error
		unavailable, err = s.uploadStore.InspectPreparationPayloads(ctx, claims)
		if err != nil {
			return err
		}
	}
	for _, record := range s.preparations {
		if err := ctx.Err(); err != nil {
			return err
		}
		if record.managedNew() || s.foreignPreparations[record.RequestID] {
			continue
		}
		work := s.preparationWork[record.RequestID]
		pending := work.attempt == record.Attempt && !work.dispatched
		if !s.creationColdAuthority && !pending && s.preparationUnconfirmed[record.RequestID] == "" {
			// Active collection verifies already accepted claims as a batch.
			// Only cold recovery replays saved claim transactions.
			continue
		}
		if err := s.requirePreparationUploads(record); err != nil {
			if s.creationColdAuthority {
				// Retain the old record for observation without laying
				// claim to the upload footer it captured as plain text.
				continue
			}
			return err
		}
		if err := s.confirmPreparationLocked(record.RequestID); err != nil {
			return err
		}
		if record.State == "terminal" {
			if _, err := os.Lstat(s.preparationPath(record.RequestID, false)); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
		}
		if err := s.requirePreparationVersion(record); err != nil {
			return err
		}
		if err := s.requireSavedPreparationBookkeeping(record); err != nil {
			return err
		}
		if receipt, exists := ready[record.RequestID]; exists {
			if err := s.reconcileColdReadyPreparation(ctx, record, receipt, unavailable[record.RequestID]); err != nil {
				return err
			}
			continue
		}
		if err := unavailable[record.RequestID]; err != nil {
			if err := s.holdUnavailablePreparation(record, err); err != nil {
				return err
			}
			continue
		}
		if pending {
			// A published intent alone does not retain attachments. Finish the
			// claim (or abort collection) without consuming its pending launch.
			if record.State == "accepting" || record.State == "running" && record.Snapshot.Goal == "" {
				if err := s.finishAcceptingPreparationLocked(ctx, &record); err != nil {
					return err
				}
			}
			continue
		}
		if !s.creationColdAuthority {
			continue
		}
		if record.State == "terminal" {
			if err := s.savePreparation(record); err != nil {
				return err
			}
			continue
		}
		if s.creationColdAuthority && record.State == "running" && work.attempt == 0 {
			record.State, record.Phase = "paused", "stopped"
			record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			if err := s.savePreparation(record); err != nil {
				return err
			}
		}
		if record.State == "accepting" {
			if err := s.finishAcceptingPreparationLocked(ctx, &record); err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return err
				}
				if errors.Is(err, errPreparationPersistenceUnconfirmed) || errors.Is(err, uploads.ErrPersistenceUnconfirmed) {
					return err
				}
				var payload *uploads.InitialUploadPayloadError
				if errors.As(err, &payload) {
					s.config.Logger.Printf("cold preparation %s held: %v", record.RequestID, err)
					continue
				}
				record.Error = err.Error()
			}
			record.State, record.Phase = "paused", "stopped"
			if err := s.savePreparation(record); err != nil {
				return err
			}
		}
		if record.Handoff != nil {
			if receipt, exists := s.creations[record.Slug]; exists {
				if !preparationReceiptMatches(record, receipt) {
					record.State, record.Phase, record.Error = "failed", "stopped", "Session receipt identity changed."
				} else if receipt.State == "ready" || receipt.State == "conflict" || receipt.State == "cancelled" {
					if err := s.compactPreparationsLocked(ctx, receipt); err != nil {
						var payload *uploads.InitialUploadPayloadError
						if !errors.As(err, &payload) {
							return err
						}
						s.config.Logger.Printf("cold preparation %s held: %v", record.RequestID, err)
					}
					continue
				} else {
					record.State, record.Phase = "handed_off", "initializing"
				}
				if err := s.savePreparation(record); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Server) holdUnavailablePreparation(record sessionPreparation, unavailable error) error {
	receipt, exists := s.creations[record.Slug]
	var payload *uploads.InitialUploadPayloadError
	var deletedThread string
	if errors.As(unavailable, &payload) {
		deletedThread = payload.DeletedThread
	}
	if deletedThread != "" && (!exists || !preparedReadyHandoff(record, receipt)) {
		return creationIdentityHeld
	}
	if record.Handoff != nil && exists {
		if !preparationReceiptMatches(record, receipt) {
			return creationIdentityHeld
		}
		if err := s.requireCreationReceiptVersion(receipt); err != nil {
			return err
		}
		if receipt.State == "ready" {
			if err := s.proveCreation(receipt); err != nil {
				return err
			}
			if deletedThread != "" {
				if err := s.creationReceiptAdmission(receipt); err != nil {
					return err
				}
				summary, err := session.Find(s.config.Workspace, record.Slug)
				if err != nil || summary.Codex.ThreadID != deletedThread || summary.Creation.GoalSHA256 != creationGoalDigest(receipt.Request.Goal) {
					return creationIdentityHeld
				}
			}
		}
	}
	s.config.Logger.Printf("cold preparation %s held: %v", record.RequestID, unavailable)
	return nil
}

func preparedReadyHandoff(record sessionPreparation, receipt creationReceipt) bool {
	return record.Schema == 1 && record.Snapshot != nil && len(record.Snapshot.Input.Attachments) > 0 &&
		record.Handoff != nil && receipt.Request.Kind == "new" && receipt.State == "ready" && receipt.Validated &&
		receipt.Goal == record.Snapshot.Goal && preparationReceiptMatches(record, receipt)
}

func (s *Server) preparationTrackingRoot(slug string) (string, error) {
	for _, kind := range []string{"work", "archive"} {
		if _, err := os.Lstat(filepath.Join(s.config.Workspace, kind, slug)); err == nil {
			return kind, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

func (s *Server) inspectRemovedPreparation(ctx context.Context, record sessionPreparation, receipt creationReceipt, liveTracking, deletedThread string, catalogRemoved bool) (bool, error) {
	if !preparedReadyHandoff(record, receipt) {
		return false, creationIdentityHeld
	}
	if err := s.requirePreparationVersion(record); err != nil {
		return false, err
	}
	if err := s.requireCreationReceiptVersion(receipt); err != nil {
		return false, err
	}
	if liveTracking == "" {
		if _, err := os.Lstat(filepath.Join(s.config.AuthorityDir, record.Slug+".json")); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return false, err
			}
			return false, creationIdentityHeld
		}
	}
	proof, err := s.readCreationProof(receipt)
	if err != nil {
		return false, err
	}
	if deletedThread != "" && proof.ThreadID != deletedThread {
		return false, creationIdentityHeld
	}
	original := session.RemovedPreparationIdentity{
		ThreadID: proof.ThreadID, GoalSHA256: proof.GoalSHA256, Epoch: record.Epoch,
		TrackingDevice: proof.TrackingDevice, TrackingInode: proof.TrackingInode, Sensitive: receipt.Request.Sensitive,
		LiveTracking: liveTracking,
	}
	if deletedThread != "" {
		original.CheckPreparedTargets = func(targets *session.CodexTargets) error {
			return s.validatePreparedRemovalTargets(ctx, record.Workspace, record.Slug, proof.ThreadID, targets)
		}
	}
	return session.InspectRemovedPreparation(ctx, record.Workspace, record.Slug, s.config.UserStateRoot, original, catalogRemoved)
}

// The caller holds runtime SH for this live original tracking.
func (s *Server) validatePreparedRemovalTargets(ctx context.Context, workspace, slug, thread string, targets *session.CodexTargets) error {
	if targets == nil {
		return nil // An accepted legacy Delete has no capture.
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, workspace)
	if err != nil {
		return err
	}
	release, err := store.LockOperationShared(ctx, slug)
	if err != nil {
		return err
	}
	defer release()
	return store.ValidateLifecycleSelection(slug, thread, teamruntime.LifecycleSelection{Operation: "delete", Targets: targets})
}

// Reconcile a verified ready handoff only under current runtime admission.
// A busy owner keeps the preparation and uploads unchanged.
func (s *Server) reconcileColdReadyPreparation(ctx context.Context, record sessionPreparation, receipt creationReceipt, unavailable error) error {
	if err := s.requireCreationReceiptVersion(receipt); err != nil {
		return err
	}
	runtime, err := session.LockRuntimeShared(s.config.AuthorityDir, record.Slug)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	liveTracking, err := s.preparationTrackingRoot(record.Slug)
	if err != nil {
		runtime.Close()
		return err
	}
	catalogRemoved := errors.Is(unavailable, uploads.ErrPreparationSelectionRemoved)
	if liveTracking != "" {
		defer runtime.Close()
		if catalogRemoved {
			return creationIdentityHeld
		}
		var payload *uploads.InitialUploadPayloadError
		var deletedThread string
		if errors.As(unavailable, &payload) {
			deletedThread = payload.DeletedThread
		}
		if unavailable != nil && deletedThread == "" {
			return s.holdUnavailablePreparation(record, unavailable)
		}
		locks := filepath.Join(record.Workspace, "worktrees", ".locks")
		if _, err := os.Lstat(filepath.Join(locks, record.Slug+".removal.json")); err == nil {
			if err := s.requireCodexSessionBackend(record.Slug); err != nil {
				return err
			}
			for _, suffix := range []string{".start.json", ".fork.json"} {
				if _, err := os.Lstat(filepath.Join(locks, record.Slug+suffix)); !errors.Is(err, os.ErrNotExist) {
					if err != nil {
						return err
					}
					return creationIdentityHeld
				}
			}
			// Cold catalog inspection already proved that an observed
			// tombstone still belongs to the bound original claim.
			_, err := s.inspectRemovedPreparation(ctx, record, receipt, liveTracking, deletedThread, false)
			return err
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if unavailable != nil {
			// With no journal, ordinary Ready proof is still available.
			// Only this proved tombstone can observe a lone first marker.
			if err := s.proveCreation(receipt); err != nil {
				return err
			}
			if err := s.requireCurrentHostProfileFor(record.Slug); err != nil {
				return err
			}
			_, err := s.inspectRemovedPreparation(ctx, record, receipt, liveTracking, deletedThread, false)
			return err
		}
		err = s.compactPreparationsLocked(ctx, receipt)
		if errors.As(err, &payload) {
			return s.holdUnavailablePreparation(record, err)
		}
		return err
	}

	complete, err := s.inspectRemovedPreparation(ctx, record, receipt, "", "", catalogRemoved)
	runtime.Close()
	if err != nil || !complete || !catalogRemoved {
		// Even completed removal cannot settle this UUID from an older,
		// intact catalog snapshot. Leave the original for a fresh read.
		return err
	}
	_, err = s.withCreationDestination(record.Slug, func() (creationReceipt, error) {
		// Confirm any visible journal unlink before making settlement durable.
		if err := syncPreparationDirectory(filepath.Join(record.Workspace, "worktrees", ".locks")); err != nil {
			return creationReceipt{}, err
		}
		complete, err := s.inspectRemovedPreparation(ctx, record, receipt, "", "", catalogRemoved)
		if err != nil || !complete {
			return creationReceipt{}, err
		}
		return creationReceipt{}, s.saveSettledPreparation(record, receipt)
	})
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil
	}
	return err
}

func (s *Server) compactPreparationsLocked(ctx context.Context, receipt creationReceipt) error {
	if receipt.State != "ready" && receipt.State != "conflict" && receipt.State != "cancelled" {
		return nil
	}
	related := false
	for _, record := range s.preparations {
		if s.foreignPreparations[record.RequestID] {
			continue
		}
		if record.ReceiptID == receipt.ReceiptID && record.Slug == receipt.Request.Slug {
			related = true
			break
		}
	}
	if !related {
		return nil
	}
	admission, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	_, unlock, err := s.acquireTransitionContext(admission, unix.LOCK_SH)
	cancel()
	if err != nil {
		return err
	}
	defer unlock()
	if receipt.Request.SourceFork != nil {
		if _, err := s.acceptedForkOperation(receipt); err != nil {
			return err
		}
	}
	for _, record := range s.preparations {
		if s.foreignPreparations[record.RequestID] {
			continue
		}
		if record.ReceiptID == receipt.ReceiptID && record.Slug == receipt.Request.Slug {
			if err := s.confirmPreparationLocked(record.RequestID); err != nil {
				return err
			}
			if err := s.requireSavedPreparationBookkeeping(record); err != nil {
				return err
			}
		}
		if record.State == "terminal" || !preparationReceiptMatches(record, receipt) {
			continue
		}
		if err := s.requirePreparationVersion(record); err != nil {
			return err
		}
		if receipt.State == "ready" {
			if err := s.requirePreparationUploads(record); err != nil {
				return err
			}
			if s.uploadStore == nil {
				return errors.New("preparation compaction waits for upload reconciliation")
			}
			if err := s.proveCreation(receipt); err != nil {
				return err
			}
			if err := s.bindCreationUploads(ctx, receipt); err != nil {
				return err
			}
		} else if err := s.confirmPreparationAdmission(ctx, record, true); err != nil {
			return err
		}
		if err := s.saveSettledPreparation(record, receipt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) saveSettledPreparation(record sessionPreparation, receipt creationReceipt) error {
	record.State, record.Terminal, record.Phase = "terminal", receipt.State, "initializing"
	// Keep selection replay identity independent of initialization retries.
	record.Error = receipt.Error
	if len(record.Error) > 512 {
		record.Error = record.Error[:512]
	}
	record.Snapshot, record.Handoff, record.Base, record.SnapshotDigest = nil, nil, "", ""
	record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return s.savePreparation(record)
}

func (s *Server) pausePreparationsOnClose() {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return
	}
	defer unlock()
	if s.requireCurrentHostProfile() != nil {
		return
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	for _, record := range s.preparations {
		if record.managedNew() || record.State != "running" || s.preparationWork[record.RequestID].attempt != record.Attempt ||
			s.foreignPreparations[record.RequestID] || s.requireCreationWriter() != nil {
			continue
		}
		record.State, record.Phase = "paused", "stopped"
		record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := s.savePreparation(record); err != nil {
			s.config.Logger.Printf("pause preparation %s: %v", record.RequestID, err)
		}
	}
}
