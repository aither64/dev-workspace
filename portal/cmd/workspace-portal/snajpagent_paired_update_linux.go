package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func (s *portalServingSelection) checkUpdateTarget() error {
	// Only the detached application can acquire the Update role.
	writer, marker, err := readSnajpagentUpdateTarget(s.updatePackage)
	if err != nil || !s.matchesUpdateMarker(marker) || marker.Primary == "" && writer != s.savedRWriter ||
		marker.Primary != "" && writer != s.primaryWriter {
		return errPortalServingSelection
	}
	if marker.Primary != "" {
		s.updateSources = slices.Clone(marker.Sources)
	}
	s.updateWriter, s.updateReader = writer, marker.Reader
	return nil
}

func readSnajpagentUpdateTarget(app string) (string, supervisor.GracefulUpdateMarker, error) {
	marker, err := supervisor.ReadGracefulUpdateMarker(app)
	if err != nil {
		return "", marker, err
	}
	writer, err := snajpagentReadNative(app)
	if err != nil {
		return "", marker, errPortalServingSelection
	}
	expected := rebasedWriterSHA256
	if marker.Primary != "" {
		primary, err := snajpagentReadNative(marker.Primary)
		if err != nil || primary != writer {
			return "", marker, errPortalServingSelection
		}
		expected = portalServingOrdinaryWriterSHA256
	}
	if expected == "" || snajpagentDirectWriterDigest(writer) != expected {
		return "", marker, errPortalServingSelection
	}
	if _, err := os.Lstat(filepath.Join(app, "share/dev-workspace/portal-serving.json")); !os.IsNotExist(err) {
		return "", marker, errPortalServingSelection
	}
	for _, command := range []string{"workspace-portal", "dev-session"} {
		if checkPortalServingReader(filepath.Join(app, "bin", command), writer) != nil {
			return "", marker, errPortalServingSelection
		}
	}
	if checkPortalServingReader(marker.Reader, writer) != nil {
		return "", marker, errPortalServingSelection
	}
	for _, source := range marker.Sources {
		if checkSnajpagentUpdateCapabilities(source, app) != nil {
			return "", marker, errPortalServingSelection
		}
	}
	return writer, marker, nil
}

func (s *portalServingSelection) matchesUpdateMarker(marker supervisor.GracefulUpdateMarker) bool {
	if marker.Primary != "" {
		return marker.Primary == s.primaryPackage() && marker.Reader != "" && marker.Reader == s.primaryReader && s.qualifiedUpdateSources(marker.Sources)
	}
	return s.savedN != "" && marker.Reader != "" && marker.Reader == s.savedRReader &&
		slices.Equal(marker.Sources, []string{s.savedN})
}

func (s *portalServingSelection) qualifiedUpdateSources(sources []string) bool {
	if len(sources) == 0 {
		return false
	}
	for _, source := range sources {
		if s.ordinaryPredecessor(source) == nil {
			return false
		}
	}
	return true
}

// Preserve the capabilities of each qualified source independently.
func checkSnajpagentUpdateCapabilities(source, target string) error {
	markers := []func(string) (bool, error){
		supervisor.ReadManagedSessionMarker, supervisor.ReadNativeTeamMarker,
		supervisor.ReadNativeTeamFallbackMarker, supervisor.ReadNativeTeamGoalsMarker,
		supervisor.ReadNativeDirectMarker, supervisor.ReadFixedPrimarySelectionMarker,
		supervisor.ReadNativeFileContinuityMarker, supervisor.ReadNativeWholeForkMarker,
		supervisor.ReadNativeWholeForkDirectV1Marker, supervisor.ReadTeamProviderMarker, supervisor.ReadPeerSelectionMarker,
	}
	for _, marker := range markers {
		before, beforeErr := marker(source)
		after, afterErr := marker(target)
		if beforeErr != nil || afterErr != nil || before && !after {
			return errPortalServingSelection
		}
	}
	return nil
}

func bindSnajpagentPairedUpdate(ctx context.Context, options serveOptions, selection *portalServingSelection,
	services *portalweb.SnajpagentNewServices) error {
	if selection.updatePackage == "" {
		return nil
	}
	// Validate the app before registering UpdateWriter, which is also consulted
	// outside Update admission for existing receipts and lifecycle commands.
	targetApp := selection.updatePackage
	if selection.includesPairedPackage(targetApp) || services.SavedNWriter == nil ||
		services.SavedNWriter.PackageRoot != selection.savedN || !services.CanBindUpdateWriter(targetApp) ||
		selection.updateWriter == "" || selection.updateReader == "" {
		return errPortalServingSelection
	}
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil {
		return err
	}
	target, err := preparePairedSnajpagentWriter(ctx, options, authority, selection, targetApp)
	if err != nil {
		return err
	}
	bindSnajpagentPairedFiles(target, authority, func() ([]byte, error) {
		return readSnajpagentAuthorityFile(snajpagentPairedFilesPath, 0)
	})
	services.UpdateWriter = target
	if selection.updateHost == "" || checkPortalServingReader(selection.updateHost, authority.HostHelper) != nil {
		return nil
	}
	sources := selection.updateSources
	if len(sources) == 0 {
		sources = []string{selection.savedN}
	}
	policyPath := filepath.Join(filepath.Dir(filepath.Dir(selection.updateHost)), "share/dev-workspace/snajpagent-update-policy.json")
	policy, err := readSnajpagentAuthorityFile(policyPath, 0)
	if err != nil || checkSnajpagentHostUpdatePolicy(policy, authority, target.PackageRoot, sources) != nil {
		// An older helper must leave update unavailable without taking
		// ordinary serving offline.
		return nil
	}
	services.UpdateSources = slices.Clone(selection.updateSources)
	services.UpdateHostHelper = selection.updateHost
	services.CheckUpdate = func(ctx context.Context, sourceApp, targetApp string) error {
		if targetApp != target.PackageRoot || !slices.Contains(sources, sourceApp) ||
			services.GatewayTurns != portalweb.GatewayTurnsWrite || !services.ManagedSessionV1 ||
			services.CheckHistoryPair == nil || services.CheckHistoryPair(ctx) != nil || target.Check(ctx) != nil {
			return errPortalServingSelection
		}
		source := services.SavedNWriter
		if len(selection.updateSources) != 0 {
			source = nil
			for _, w := range services.SavedOrdinaryWriters {
				if w != nil && w.PackageRoot == sourceApp {
					source = w
					break
				}
			}
		}
		if source == nil || source.PackageRoot != sourceApp || source.Check == nil || source.Check(ctx) != nil {
			return errPortalServingSelection
		}
		return ctx.Err()
	}
	program, digest := portalServingUpdateRoomVerifier, portalServingUpdateRoomVerifierSHA256
	if program != "" || digest != "" {
		services.OpenUpdateRoomVerifier = func(ctx context.Context, sourceApp, targetApp string) (string, error) {
			if err := services.CheckUpdate(ctx, sourceApp, targetApp); err != nil {
				return "", err
			}
			if !snajpagentStoreProgram(program, "snajpagent") || !validSnajpagentUpdateVerifierDigest(digest) ||
				checkPortalServingReader(program, selection.updateWriter) != nil || snajpagentDirectWriterDigest(program) != digest {
				return "", errPortalServingSelection
			}
			return program, ctx.Err()
		}
	}
	return nil
}

func validSnajpagentUpdateVerifierDigest(digest string) bool {
	return len(digest) == 64 && strings.Trim(digest, "0123456789abcdef") == ""
}
