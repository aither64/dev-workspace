//go:build !linux

package web

import (
	"context"
	"errors"
	"net/http"

	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func (s *Server) snajpagentTeamAPI(http.ResponseWriter, *http.Request, *session.Summary) bool {
	return false
}
func (s *Server) snajpagentTeamThreadAPI(http.ResponseWriter, *http.Request, *session.Summary) bool {
	return false
}
func (s *Server) snajpagentTeamStatsAPI(http.ResponseWriter, *http.Request, *session.Summary) bool {
	return false
}

func (s *Server) checkSnajpagentTeamOperator(context.Context, *http.Request) error {
	return errors.New("Team operator is unavailable")
}

func (s *Server) bindSnajpagentCommunication(*communication.Service) {}

func (s *Server) borrowSnajpagentCommunicationLocks(*communication.Service, *piPackageInvocation, *http.Request) {
}

func (s *Server) checkSnajpagentCommunicationCandidate(context.Context, communication.EndpointRecord) error {
	return communication.ErrSnajpagentNativeContact
}

func (s *Server) holdSnajpagentCommunicationRead(context.Context, communication.EndpointRecord) (func(), error) {
	return nil, errors.New("communication backend is unavailable")
}

func (s *Server) snajpagentTeamLifecycleControls(context.Context, session.BackendBindingStore, session.BackendBinding) bool {
	return false
}

func (s *Server) dispatchSnajpagentArchivedTeamRead(http.ResponseWriter, *http.Request, []string) bool {
	return false
}

func (s *Server) checkReportCandidate(context.Context, communication.EndpointRecord) error {
	return communication.ErrSnajpagentNativeContact
}
