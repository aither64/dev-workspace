package web

import (
	"context"
	"net/http"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

func (s *Server) snajpagentProviderLimits(w http.ResponseWriter, r *http.Request, lead *snajpagentHistoryLead) {
	ctx := r.Context()
	unavailable := func() {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Limits unavailable."})
	}
	provider, catalogDigest, credential, err := s.snajpagentLimitsCredential(ctx, lead)
	if err != nil {
		unavailable()
		return
	}
	snapshot, err := s.loadCapturedProviderLimits(ctx, catalogDigest, provider, credential)
	if err != nil {
		unavailable()
		return
	}
	current, digest, key, err := s.snajpagentLimitsCredential(ctx, lead)
	if err != nil || current != provider || digest != catalogDigest || key.CacheIdentity() != credential.CacheIdentity() {
		unavailable()
		return
	}
	s.writeJSON(w, http.StatusOK, snapshot)
}

func (s *Server) snajpagentLimitsCredential(ctx context.Context, lead *snajpagentHistoryLead) (codexproviders.Provider, string, codexproviders.CredentialSnapshot, error) {
	var provider codexproviders.Provider
	var credential codexproviders.CredentialSnapshot
	// The fixed primary is proved by the accepted launch. A freely selectable
	// primary and a native subscription have no gateway-account proof here.
	if lead == nil || lead.custody.Spec.Worker.AllowPrimarySelection || lead.receipt.Request.Profile != providerconfig.Gateway ||
		s.checkSnajpagentProviderOperator(ctx, false) != nil {
		return provider, "", credential, sessionlaunch.ErrHeld
	}
	installed := s.config.SnajpagentNew
	config, err := s.installedSnajpagentSelection(lead.receipt.Request)
	if err != nil || lead.custody.Spec.Worker.ConfigDigest != lead.receipt.Snajpagent.ConfigDigest {
		return provider, "", credential, sessionlaunch.ErrHeld
	}
	if _, err := snajpagentAcceptedProvider(config, lead.receipt, installed.providerMenu(lead.receipt.Snajpagent)); err != nil {
		return provider, "", credential, err
	}
	catalog, err := installed.snajpagentProviderCatalog()
	if err != nil {
		return provider, "", credential, err
	}
	provider, err = catalog.Find(lead.receipt.Request.HostProvider)
	if err != nil || provider.Kind != "codex-lb" || provider.BaseURL != config.GatewayBaseURL || provider.TokenFile != config.GatewayKeyFile {
		return provider, "", credential, sessionlaunch.ErrHeld
	}
	// Native keeps its startup credentials. Linux inode times may use a
	// coarse clock, and the filesystem can round them down. Require the key
	// to predate both the receipt's second and the full preceding second.
	accepted, err := time.Parse(time.RFC3339Nano, lead.receipt.AcceptedAt)
	var before, after unix.Stat_t
	if err != nil || unix.Lstat(provider.TokenFile, &before) != nil ||
		before.Ctim.Sec >= accepted.Unix()-1 {
		return provider, "", credential, sessionlaunch.ErrHeld
	}
	credential, err = codexproviders.CaptureCredential(provider)
	if err != nil || unix.Lstat(provider.TokenFile, &after) != nil ||
		snajpagentPublicHistoryFileOf(before) != snajpagentPublicHistoryFileOf(after) {
		return provider, "", credential, sessionlaunch.ErrHeld
	}
	return provider, catalog.Digest, credential, nil
}
