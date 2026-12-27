//go:build !linux

package web

import "github.com/aither64/dev-workspace/portal/internal/session"

func matchesLegacyDrainEvidence(string, string, session.LifecycleProgress, string) bool { return false }
