package web

import "github.com/aither64/dev-workspace/portal/internal/teamruntime"

type teamMemberView struct {
	DirectKey                                                                                                       string
	Role                                                                                                            string
	Address, State, StateLabel, Thread, URL, Model, Effort, Access, Scope, Generation, SettingsReason, RemoveReason string
	Stats, CanSettings, CanRemove, CanRetry, DeferredModel, ProtectedHistory                                        bool
}
type teamManagementView struct {
	WorkerModels                    []teamWorkerModel
	Rows, Removed                   []teamMemberView
	CanAdd, CanCreate, RetryAddOnly bool
	Description, SettingsHelp       string
	RosterRevision                  uint64
}

func (d pageData) TeamManagement() teamManagementView {
	if d.TeamView != nil {
		return *d.TeamView
	}
	v := teamManagementView{CanAdd: d.Session != nil && d.Session.Interactive, CanCreate: d.Session != nil && d.Session.Interactive && d.DirectTeam == nil, Description: "The lead uses this session's main conversation. Each other member has a separate conversation.", SettingsHelp: "Changes apply to the next turn. Stopped sessions keep the choice until activation."}
	if list := d.PiTeamList(); list != nil {
		v.CanCreate = false
		v.CanAdd = d.ConversationInteractive
		v.SettingsHelp = "Save changes when the session is idle."
		v.Rows = append(v.Rows, teamMemberView{Address: "lead", State: "ready", StateLabel: "root", Stats: true, Model: list.LeadModel, Effort: list.LeadEffort})
		for _, m := range list.Members {
			row := teamMemberView{Address: m.Address, State: m.State, StateLabel: m.State, Model: m.Model, Effort: m.Effort, Access: m.Access, SettingsReason: "This member is not ready.", Stats: m.State == "ready"}
			if m.State == "creating" && m.InitialInputID == "" {
				row.StateLabel = "Awaiting first assignment"
			}
			if m.State == "removed" {
				v.Removed = append(v.Removed, row)
			} else {
				v.Rows = append(v.Rows, row)
			}
		}
		return v
	}
	if d.Session == nil {
		return v
	}
	v.Rows = append(v.Rows, teamMemberView{Address: "lead", State: "ready", StateLabel: "root", Thread: d.Session.Codex.ThreadID, Stats: true, CanSettings: !d.Session.Archived})
	if d.DirectTeam != nil {
		for _, m := range d.DirectTeam.Members {
			if m.State != "removed" {
				row := codexTeamMemberView(m)
				if m.State == "ready" && m.Thread != "" {
					row.URL = "?member=" + m.Address + "#codex"
				}
				v.Rows = append(v.Rows, row)
			}
		}
	}
	for _, m := range d.RemovedMembers {
		v.Removed = append(v.Removed, codexTeamMemberView(m))
	}
	return v
}

// A lead has no roster entry. Seed its row from the same saved selection
// used on activation, so the browser can compare it with native metadata.
func (s *Server) setDeferredLeadSettings(data *pageData) {
	summary := data.Session
	if !summary.RecoveryReady || (summary.Interactive && !summary.ExecutionHeld) {
		return
	}
	thread := summary.Tmux.CodexThreadID
	if thread == "" {
		thread = summary.Codex.ThreadID
		if summary.Codex.BindingSchema >= 3 {
			var err error
			thread, err = s.recoveryCurrentTarget(summary.Slug, thread, "")
			if err != nil {
				return
			}
		}
	}
	saved, err := s.coldSettings(summary.Slug, summary.Codex.ThreadID, thread)
	if err == nil && saved != nil && saved.Model != "" {
		team := data.TeamManagement()
		team.Rows[0].Model, team.Rows[0].Effort, team.Rows[0].DeferredModel = saved.Model, saved.Effort, true
		data.TeamView = &team
	}
}

func codexTeamMemberView(m teamruntime.Member) teamMemberView {
	return teamMemberView{Address: m.Address, State: m.State, StateLabel: m.State, Thread: m.Thread, Model: m.Model, Effort: m.Effort, Access: m.Access, Stats: true, CanSettings: m.State == "ready", CanRemove: m.State == "ready", CanRetry: m.State == "creating"}
}
