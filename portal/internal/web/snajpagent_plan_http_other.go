//go:build !linux

package web

import "net/http"

func (s *Server) snajpagentImplementPlan(http.ResponseWriter, *http.Request, string) bool {
	return false
}
