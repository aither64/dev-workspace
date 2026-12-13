//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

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
