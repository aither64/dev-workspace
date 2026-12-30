//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/google/uuid"
)

const memberSettingsWait = "snajpagent-member-settings"

var errMemberChanged = errors.New("The worker’s settings changed. Reopen settings and try again.")

// Native revisions also change on journal appends. The editor compares
// the selection within the authenticated seat. Dispatch always uses the
// current native revision from the same verified connection.
func memberSettings(state sessionview.State) teamWorkerSettings {
	settings := teamWorkerSettings{Provider: state.Provider, Model: state.Model, Effort: state.Effort}
	if state.SettingsRevision != "" {
		settings.Revision = planDigest(state.Provider + "\x00" + state.Model + "\x00" + state.Effort)
	}
	return settings
}

func retryableMemberRefusal(detail string) bool {
	return detail == "owner is busy" || detail == "owner is busy with foreground work" || detail == "stale primary settings observation"
}

type memberChange struct {
	ID                         string
	Session                    agentbackend.SessionRef
	Address, Incarnation, Lead string
	Owner                      sessionview.Identity
	Original                   string
	Target                     teamWorkerSettings
	WaitIdle, Unconfirmed      bool
	Attempt                    *sessionview.SelectPrimaryRequest
}

func memberSettingsKey(slug, address string) string { return slug + "\x00" + address }

func newMemberChange(op *SnajpagentTeamScope, m teamruntime.SnajpagentRosterMember, observed teamWorkerSettings, r teamRequestBody) memberChange {
	return memberChange{ID: uuid.NewString(), Session: op.Roster.Scope(), Address: m.Selection.Address, Incarnation: m.Incarnation, Lead: op.Custody.Owner.InstanceID,
		Owner: sessionview.Identity{SessionID: m.Ready.SessionID, InstanceID: m.Ready.InstanceID}, Original: observed.Revision,
		Target: teamWorkerSettings{Provider: observed.Provider, Model: r.Model, Effort: r.Effort}}
}

func (w memberChange) matches(op *SnajpagentTeamScope, m teamruntime.SnajpagentRosterMember) bool {
	return m.Ready != nil && w.Session == op.Roster.Scope() && w.Lead == op.Custody.Owner.InstanceID &&
		w.Incarnation == m.Incarnation && w.Address == m.Selection.Address && w.Owner.SessionID == m.Ready.SessionID && w.Owner.InstanceID == m.Ready.InstanceID
}

func (w memberChange) reviewRevision(settings teamWorkerSettings) string {
	return planDigest(w.ID + "\x00" + settings.Revision)
}

func (s *Server) observeMemberChange(op *SnajpagentTeamScope, m teamruntime.SnajpagentRosterMember, settings *teamWorkerSettings) {
	var w memberChange
	if s.loadThreadRecord(memberSettingsWait, memberSettingsKey(op.Roster.Slug, m.Selection.Address), &w) == nil && w.matches(op, m) {
		if w.Unconfirmed {
			settings.Unconfirmed = true
			settings.Revision = w.reviewRevision(*settings)
		} else {
			settings.Pending = &w.Target
		}
	}
}

func (s *Server) resumeMemberSettings() {
	paths, _ := filepath.Glob(filepath.Join(s.operationStore.directory, memberSettingsWait+"-*.json"))
	for _, path := range paths {
		var w memberChange
		data, err := os.ReadFile(path)
		if err == nil && len(data) <= 16384 && json.Unmarshal(data, &w) == nil && !w.Unconfirmed && session.ValidSlug(w.Session.Slug) && w.Session.Workspace == s.config.Workspace && path == s.threadRecordPath(memberSettingsWait, memberSettingsKey(w.Session.Slug, w.Address)) {
			s.watchMemberSettings(w)
		}
	}
}

func (s *Server) watchMemberSettings(w memberChange) {
	s.watchSettings(func(ctx context.Context) bool { return s.advanceMemberSettings(ctx, w) })
}

func (s *Server) advanceMemberSettings(ctx context.Context, original memberChange) bool {
	slug := original.Session.Slug
	key := memberSettingsKey(slug, original.Address)
	config := s.snajpagentTeamConfig(slug)
	if config.Check == nil {
		return false
	}
	check := config.Check
	config.Check = func(ctx context.Context, transition *os.File, write bool) error {
		return errors.Join(s.checkSnajpagentProviderOperator(ctx, true), check(ctx, transition, write))
	}
	op, err := OpenSnajpagentTeamScope(ctx, config, true, false, "", nil)
	if err == nil {
		defer op.Close(ctx)
	}
	lock := s.snajpagentHistory.settingsLock(key)
	lock.Lock()
	defer lock.Unlock()
	var w memberChange
	if loadErr := s.loadThreadRecord(memberSettingsWait, key, &w); loadErr != nil {
		return errors.Is(loadErr, os.ErrNotExist)
	}
	if w.ID != original.ID || w.Unconfirmed {
		return true
	}
	remove := func() bool { return os.Remove(s.threadRecordPath(memberSettingsWait, key)) == nil }
	if err != nil {
		tracking, lookup := session.FindSnajpagentTracking(config.Scope.Workspace, slug)
		if errors.Is(lookup, os.ErrNotExist) || lookup == nil && tracking.Archived {
			return remove()
		}
		return false
	}
	m, ok := op.member(w.Address)
	if !ok || !w.matches(op, m) {
		return remove()
	}
	r := teamRequestBody{Address: w.Address, MemberScope: s.snajpagentTeamMemberScope(op.Roster, m, w.Lead), Model: w.Target.Model, Effort: w.Target.Effort, SettingsRevision: w.Original}
	settings, err := s.applyMemberChange(ctx, op, r, op.Check, &w)
	if errors.Is(err, errTeamWorkerBusy) || errors.Is(err, errTeamWorkerUnavailable) || settings.Pending != nil {
		return false
	}
	if err == nil || errors.Is(err, errMemberChanged) {
		return remove()
	}
	w.Unconfirmed = true
	return s.saveThreadRecord(memberSettingsWait, key, w) == nil
}
