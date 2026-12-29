package monitoroperation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/google/uuid"
)

// Managed records have no Codex thread, utility or socket epoch. A worker
// restart preserves the conversation, but a fork gets a different recipient.
type Managed struct {
	Schema       int
	Recipient    agentbackend.ConversationRef
	Turn         string
	StopID       string
	Request      StartRequest
	Created      time.Time
	Next         time.Time
	Observed     time.Time
	Started      time.Time
	Launch       time.Time
	Result       *ReportRequest `json:",omitempty"`
	Finished     time.Time
	Notification string
	Attempt      int
	CIError      string
	CIFailures   int
	LastPoll     time.Time
	Retire       bool
	Detached     bool
	Canceled     *time.Time `json:",omitempty"`
}

type ManagedStore struct {
	Root, Workspace string
	StopID          string
	HasHandoff      func(context.Context, string) (bool, error)
}
type ManagedKey struct{ Slug, ID string }
type ManagedCall struct {
	Action string `json:"action"`
	ID     string `json:"id"`
	Brief  string `json:"brief,omitempty"`
	Source Source `json:"source,omitempty"`
}

const ManagedDescription = "Monitor a long local check or an existing GitHub Actions attempt. Use action start with a fresh lowercase UUID id, brief and source. Local source requires kind local, absolute cwd, argv array, revision, inputIdentity and invocationId equal to id. Runs once as a registered session service with the user manager environment. No credentials in arguments. CI source requires kind ci, provider github, repository owner/repo, workflowId, runId, runAttempt and full commit. On registration continue other work or end your turn. The result automatically resumes you. Use status or cancel with the same id. Cancel suppresses pending work and notification before handoff, never kills running commands or cancels remote CI. Never repeat an uncertain start with a different id."

func ManagedSchema() map[string]any {
	str := map[string]any{"type": "string"}
	src := map[string]any{"argv": map[string]any{"type": "array", "items": str}, "runAttempt": map[string]any{"type": "integer"}}
	for _, k := range strings.Fields("kind cwd revision inputIdentity invocationId provider repository workflowId runId commit") {
		src[k] = str
	}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"action", "id"}, "properties": map[string]any{
		"action": map[string]any{"type": "string", "enum": []string{"start", "status", "cancel"}}, "id": str, "brief": str, "source": map[string]any{"type": "object", "properties": src, "additionalProperties": false, "required": []string{"kind"}}}}
}

func (s ManagedStore) dir() string {
	return filepath.Join(s.Root, "managed-monitors-v1", digest(s.Workspace))
}
func (s ManagedStore) path(k ManagedKey) string { return filepath.Join(s.dir(), k.Slug, k.ID+".json") }
func (s ManagedStore) active(k ManagedKey) string {
	return filepath.Join(s.dir(), "active", k.Slug+"."+k.ID)
}
func (s ManagedStore) Log(k ManagedKey) string { return s.path(k) + ".log" }
func (m Managed) Key() ManagedKey              { return ManagedKey{m.Recipient.Session.Slug, m.Request.ID} }
func (m Managed) ID(purpose string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(digest([]any{m.Recipient, m.Request.ID, purpose}))).String()
}
func (m Managed) MessageID() string { return m.ID(fmt.Sprintf("outcome-%d", m.Attempt)) }
func (m Managed) Envelope() (string, error) {
	op := Operation{ID: m.Request.ID, Source: m.Request.Source}
	if err := AddEvent(&op, *m.Result, m.Finished); err != nil {
		return "", err
	}
	return op.Events[0].Delivery.Envelope, nil
}
func (m Managed) Done() bool {
	return m.Canceled != nil || m.Notification == "accepted" || m.Notification == "canceled" || m.Notification == "held"
}
func (m *Managed) Complete(report ReportRequest, now time.Time) error {
	if m.Result != nil || report.Slot != "terminal" {
		return errors.New("invalid monitor completion")
	}
	m.Result = &report
	m.Finished = now
	m.Notification = "pending"
	if m.Canceled != nil {
		m.Notification = "canceled"
	}
	_, err := m.Envelope()
	return err
}
func validManagedRequest(r StartRequest) bool {
	return ValidateStart(r) == nil && len(r.Source.EnvironmentReferences) == 0 && (r.Source.Kind != "ci" || ValidateDirectCISource(r.Source) == nil)
}
func (s ManagedStore) load(k ManagedKey) (Managed, error) {
	var m Managed
	if err := ReadPiRecord(s.path(k), &m, 65536); err != nil {
		return m, err
	}
	if m.Schema != 1 || m.Key() != k || m.Recipient.Session.Workspace != s.Workspace || m.Recipient.Member != "lead" || m.Recipient.Backend != "snajpagent" || !validManagedRequest(m.Request) || m.Created.IsZero() {
		return Managed{}, errors.New("invalid managed monitor record")
	}
	return m, nil
}

// Publish the active marker first under the same lock as registration. A
// crash can leave an empty marker, never an acknowledged but invisible job.
func (s ManagedStore) Update(ctx context.Context, k ManagedKey, create bool, fn func(*Managed) error) error {
	if !validID(k.ID) || !session.ValidSlug(k.Slug) || !canonicalPath(s.Root) || !canonicalPath(s.Workspace) {
		return errors.New("invalid monitor identity")
	}
	if create {
		for _, dir := range []string{filepath.Dir(s.path(k)), filepath.Dir(s.active(k))} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
		}
	}
	f, err := lockFile(ctx, s.path(k)+".lock")
	if err != nil {
		return err
	}
	defer f.Close()
	m, err := s.load(k)
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !(fresh && create) {
		if fresh {
			_ = os.Remove(s.active(k))
		}
		return err
	}
	before := digest(m)
	wasRetiring := m.Retire
	if err := fn(&m); err != nil {
		return err
	}
	if fresh || m.Retire && !wasRetiring {
		if err := WritePiRecord(s.active(k), k, 1024); err != nil {
			return err
		}
	}
	if digest(m) != before {
		if err := WritePiRecord(s.path(k), m, 65536); err != nil {
			return err
		}
	}
	if m.Done() && !m.Retire {
		if err := os.Remove(s.active(k)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// BeginHandoff is called under the operation lock immediately before
// admission. After a lost commit reply cancel must not claim suppression.
func (s ManagedStore) BeginHandoff(m *Managed) error {
	if m.Notification == "submitting" {
		return nil
	}
	if m.Notification != "pending" || m.Result == nil || m.Done() {
		return errors.New("monitor has no pending result")
	}
	m.Notification = "submitting"
	return WritePiRecord(s.path(m.Key()), m, 65536)
}
func (s ManagedStore) Call(ctx context.Context, ref agentbackend.ConversationRef, turn string, raw json.RawMessage) (json.RawMessage, error) {
	var c ManagedCall
	if ref.Backend != "snajpagent" || ref.Member != "lead" || ref.Session.Workspace != s.Workspace || ref.Session.Incarnation == "" || ref.NativeID == "" || ref.Incarnation == "" || turn == "" ||
		DecodeMixedPiRecord(raw, &c, 32768) != nil || !validID(c.ID) {
		return nil, errors.New("invalid monitor request or lead")
	}
	req := StartRequest{ID: c.ID, Brief: c.Brief, Source: c.Source}
	switch c.Action {
	case "start":
		if !validManagedRequest(req) {
			return nil, errors.New("supply a brief and an exact local command or GitHub run attempt")
		}
	case "status", "cancel":
		if digest(req) != digest(StartRequest{ID: c.ID}) {
			return nil, errors.New("use only action and id")
		}
	default:
		return nil, errors.New("unsupported monitor operation")
	}
	var current Managed
	err := s.Update(ctx, ManagedKey{ref.Session.Slug, c.ID}, c.Action == "start", func(m *Managed) error {
		if m.Schema == 0 {
			*m = Managed{Schema: 1, Recipient: ref, Turn: turn, StopID: s.StopID, Request: req, Created: time.Now().UTC(), Notification: "none"}
		}
		if m.Recipient != ref || c.Action == "start" && digest(m.Request) != digest(req) {
			return errors.New("monitor ID is already bound to another request")
		}
		if c.Action == "cancel" && !m.Done() {
			if m.Notification == "submitting" {
				// The worker holds this same lock across intake admission.
				// A crash between intent and admission can leave no row.
				if s.HasHandoff == nil {
					return errors.New("could not check message delivery")
				}
				sent, err := s.HasHandoff(ctx, m.MessageID())
				if err != nil {
					return errors.New("could not check message delivery")
				}
				if sent {
					return errors.New("notification already handed to message delivery")
				}
			}
			now := time.Now().UTC()
			m.Canceled = &now
			m.Notification = "canceled"
		}
		current = *m
		return nil
	})
	if err != nil {
		return nil, err
	}
	v := current.view()
	out := map[string]any{"id": c.ID, "registered": true, "executionOwner": v.ExecutionOwner, "phase": v.Phase, "notification": current.Notification, "result": current.Result, "observationError": current.CIError}
	if current.Request.Source.Kind == "local" {
		out["log"] = s.Log(current.Key())
		out["serviceId"] = current.ID("service")
	}
	return json.Marshal(out)
}

func (s ManagedStore) Active() ([]ManagedKey, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir(), "active"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var keys []ManagedKey
	for _, e := range entries {
		slug, id, ok := strings.Cut(e.Name(), ".")
		if ok && session.ValidSlug(slug) && validID(id) {
			keys = append(keys, ManagedKey{slug, id})
		}
	}
	return keys, err
}

func (s ManagedStore) Detach(ctx context.Context, slug string) error {
	keys, err := s.Active()
	if err != nil {
		return err
	}
	for _, k := range keys {
		if k.Slug == slug {
			err = s.Update(ctx, k, false, func(m *Managed) error {
				m.Detached, m.Retire = true, false
				if !m.Done() {
					now := time.Now().UTC()
					m.Canceled = &now
					m.Notification = "canceled"
				}
				return nil
			})
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (m Managed) view() View {
	v := baseView(m.Request.ID, m.Request.Source, m.Created, m.Recipient.NativeID, true)
	v.ExecutionOwner = "runtime-" + m.Request.Source.Kind
	v.Phase = "starting"
	v.Health = ViewHealth{Supported: true, State: "pending"}
	if m.Request.Source.Kind == "local" {
		brief := []rune(strings.Join(strings.Fields(m.Request.Brief), " "))
		if len(brief) > 120 {
			brief = append(brief[:119], '…')
		}
		v.Label = filepath.Base(m.Request.Source.Argv[0]) + " · " + string(brief)
	}
	if !m.Observed.IsZero() {
		v.Phase = "observing"
		v.Health.ObservedAt = &m.Observed
		v.Health.State = "current"
		if time.Since(m.Observed) > time.Minute {
			v.Health.State = "stale"
		}
	}
	if !m.LastPoll.IsZero() {
		v.Health.LastAttemptAt = &m.LastPoll
	}
	if m.CIFailures >= 3 {
		v.Health.State = "stale"
		v.Health.Reason = m.CIError
	}
	if m.Canceled != nil {
		v.Phase = "archived"
	}
	if m.Result != nil {
		projectViewEvent(&v, m.Finished, *m.Result, m.Notification)
		v.Result.ElapsedMillis = &m.Result.ElapsedMillis
		v.Result.Detail = m.Result.Detail
	}
	finishView(&v, m.Canceled)
	v.Effective = v.Phase == "observing" && v.Health.State == "current"
	return v
}
func (s ManagedStore) Views(ctx context.Context, ref agentbackend.ConversationRef) ([]View, error) {
	items := []View{}
	if !session.ValidSlug(ref.Session.Slug) {
		return nil, errors.New("invalid monitor session")
	}
	entries, err := os.ReadDir(filepath.Join(s.dir(), ref.Session.Slug))
	if errors.Is(err, os.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !validID(id) {
			continue
		}
		m, err := s.load(ManagedKey{ref.Session.Slug, id})
		if err != nil {
			return nil, err
		}
		if m.Recipient == ref {
			items = append(items, m.view())
		}
	}
	return items, nil
}
