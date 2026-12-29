package web

import (
	"encoding/json"
	"fmt"
	"html"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
)

const monitorOutcomePrefix = "Monitoring operation outcome (runtime-owned):\n\n"

var monitorTranscriptID = regexp.MustCompile(`^(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

type monitorTranscriptView struct {
	summary, body, outcome, url string
}

// This exact envelope is a presentation hint, not authenticated provenance.
// A pasted valid envelope is indistinguishable here. Parsing grants no runtime
// permission, and never reads a monitor store or changes the canonical input.
func parseMonitorTranscript(text string) (monitorTranscriptView, bool) {
	var empty monitorTranscriptView
	if len(text) > 40*1024 || !utf8.ValidString(text) || strings.ContainsRune(text, 0) || !strings.HasPrefix(text, monitorOutcomePrefix) {
		return empty, false
	}
	body := strings.TrimPrefix(text, monitorOutcomePrefix)
	if len(body) == 0 || body[0] != '{' {
		return empty, false
	}
	var envelope struct {
		OperationID string                   `json:"operationId"`
		Source      *monitoroperation.Source `json:"source"`
		Report      *struct {
			Slot          string   `json:"slot"`
			Outcome       string   `json:"outcome"`
			ExitStatus    *int     `json:"exitStatus"`
			Conclusion    string   `json:"conclusion"`
			ElapsedMillis *int64   `json:"elapsedMillis"`
			Evidence      []string `json:"evidence"`
			StillRunning  string   `json:"stillRunning"`
			Detail        string   `json:"detail"`
		} `json:"report"`
	}
	if json.Unmarshal([]byte(body), &envelope) != nil || !monitorTranscriptID.MatchString(envelope.OperationID) || envelope.Source == nil || envelope.Report == nil {
		return empty, false
	}
	source, report := envelope.Source, envelope.Report
	if report.Slot != "terminal" && report.Slot != "escalation" || report.Outcome != "passed" && report.Outcome != "failed" && report.Outcome != "incomplete" ||
		report.ElapsedMillis == nil || *report.ElapsedMillis < 0 || !monitorTranscriptBounded(report.Conclusion, 256) || !monitorTranscriptBounded(report.Detail, 4096) || !monitorTranscriptBounded(report.StillRunning, 4096) || len(report.Evidence) > 16 {
		return empty, false
	}
	for _, evidence := range report.Evidence {
		if !monitorTranscriptBounded(evidence, 1024) {
			return empty, false
		}
	}
	if report.Slot == "escalation" && (report.Outcome != "incomplete" || report.Detail == "" || report.StillRunning == "") ||
		report.Outcome == "incomplete" && report.Detail == "" || report.Outcome != "incomplete" && report.ExitStatus == nil && report.Conclusion == "" ||
		report.Outcome == "passed" && (report.ExitStatus != nil && *report.ExitStatus != 0 || report.Conclusion != "" && report.Conclusion != "success") ||
		report.Outcome == "failed" && (report.ExitStatus != nil && *report.ExitStatus == 0 || report.Conclusion == "success") {
		return empty, false
	}
	encodedSource, _ := json.Marshal(source)
	if len(encodedSource) > 16*1024 {
		return empty, false
	}
	for _, field := range []string{source.InputIdentity, source.Revision, source.Provider, source.Repository, source.WorkflowID, source.RunID, source.Commit} {
		if !monitorTranscriptBounded(field, 4096) {
			return empty, false
		}
	}
	for _, arg := range source.Argv {
		if !monitorTranscriptBounded(arg, 4096) {
			return empty, false
		}
	}
	view := monitorTranscriptView{outcome: report.Outcome}
	var lines []string
	if report.Slot == "escalation" {
		lines = append(lines, "Update")
	}
	switch source.Kind {
	case "local":
		if len(source.Argv) == 0 || strings.TrimSpace(source.Argv[0]) == "" || source.Cwd == "" || source.InputIdentity == "" || source.Revision == "" || source.InvocationID == "" {
			return empty, false
		}
		view.summary = "Local command monitor"
		lines = append(lines, path.Base(source.Argv[0]))
	case "ci":
		if source.Provider == "" || source.Repository == "" || source.WorkflowID == "" || source.RunID == "" || source.RunAttempt < 1 || source.Commit == "" {
			return empty, false
		}
		view.summary = "CI monitor"
		if source.Provider == "github" {
			view.summary = "GitHub Actions monitor"
		} else {
			lines = append(lines, source.Provider)
		}
		lines = append(lines, fmt.Sprintf("%s · run %s · attempt %d", source.Repository, source.RunID, source.RunAttempt))
		if monitoroperation.ValidateDirectCISource(*source) == nil {
			view.url = fmt.Sprintf("https://github.com/%s/actions/runs/%s/attempts/%d", source.Repository, source.RunID, source.RunAttempt)
		}
	default:
		return empty, false
	}
	if report.Conclusion != "" {
		lines = append(lines, "Conclusion: "+report.Conclusion)
	}
	if report.ExitStatus != nil {
		lines = append(lines, fmt.Sprintf("Exit status: %d", *report.ExitStatus))
	}
	// Zero is also the runtime-CI producer's unreported default. It is not
	// evidence of a measured duration, and no other clock is substituted here.
	if *report.ElapsedMillis > 0 {
		seconds := *report.ElapsedMillis / 1000
		lines = append(lines, fmt.Sprintf("Reported duration: %dm %ds", seconds/60, seconds%60))
	}
	if report.Outcome == "incomplete" || report.Slot == "escalation" {
		if report.Detail != "" {
			lines = append(lines, "Report: "+monitorTranscriptExcerpt(report.Detail))
		}
		if report.StillRunning != "" {
			lines = append(lines, "Reported as running: "+monitorTranscriptExcerpt(report.StillRunning))
		}
	}
	view.body = strings.Join(lines, "\n")
	return view, true
}

func monitorTranscriptBounded(text string, limit int) bool {
	return len(text) <= limit && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

func monitorTranscriptExcerpt(text string) string {
	line := strings.SplitN(text, "\n", 2)[0]
	runes := []rune(line)
	if len(runes) > 256 {
		return string(runes[:256]) + "…"
	}
	return line
}

func presentMonitorTranscriptEntry(entry *codex.TranscriptEntry) {
	if entry.Kind != "userMessage" || entry.Communication != nil || entry.Activity != nil || entry.DisplayText != nil || entry.Summary != "" || entry.Details != "" || entry.HTML != "" && entry.HTML != html.EscapeString(entry.Text) || len(entry.Questions) != 0 || len(entry.QuestionReplies) != 0 {
		return
	}
	if view, ok := parseMonitorTranscript(entry.Text); ok {
		entry.Summary, entry.DisplayText, entry.Details = view.summary, &view.body, entry.Text
		entry.Activity = &codex.TranscriptActivity{Action: "monitorOutcome", Status: view.outcome}
		if view.url != "" {
			entry.Activity.Links = []codex.ActivityLink{{URL: view.url, Title: "View workflow run"}}
		}
	}
}

func presentBackendMonitorTranscriptEntry(entry *backend.TranscriptEntry) {
	if entry.Kind != "userMessage" || entry.Communication != nil || entry.Activity != nil || entry.DisplayText != nil || entry.Summary != "" || entry.Details != "" || entry.HTML != "" && entry.HTML != html.EscapeString(entry.Text) || len(entry.Questions) != 0 || len(entry.QuestionReplies) != 0 {
		return
	}
	if view, ok := parseMonitorTranscript(entry.Text); ok {
		entry.Summary, entry.DisplayText, entry.Details = view.summary, &view.body, entry.Text
		entry.Activity = &backend.TranscriptActivity{Action: "monitorOutcome", Status: view.outcome}
		if view.url != "" {
			entry.Activity.Links = []backend.ActivityLink{{URL: view.url, Title: "View workflow run"}}
		}
	}
}
