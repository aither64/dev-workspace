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
	// The target may share only the exact R writer, with a different app root.
	writer, marker, err := readSnajpagentUpdateTarget(s.updatePackage)
	if err != nil || writer != s.savedRWriter || !s.matchesUpdateMarker(marker) {
		return errPortalServingSelection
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
	if err != nil || snajpagentDirectWriterDigest(writer) != rebasedWriterSHA256 {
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
	if checkPortalServingReader(marker.Reader, writer) != nil || checkSnajpagentUpdateCapabilities(marker.Sources[0], app) != nil {
		return "", marker, errPortalServingSelection
	}
	return writer, marker, nil
}

func (s *portalServingSelection) matchesUpdateMarker(marker supervisor.GracefulUpdateMarker) bool {
	return s.savedN != "" && marker.Reader != "" && marker.Reader == s.savedRReader &&
		slices.Equal(marker.Sources, []string{s.savedN})
}

// Preserve the capabilities of each qualified source independently.
func checkSnajpagentUpdateCapabilities(source, target string) error {
	markers := []func(string) (bool, error){
		supervisor.ReadManagedSessionMarker, supervisor.ReadNativeTeamMarker,
		supervisor.ReadNativeTeamFallbackMarker, supervisor.ReadNativeTeamGoalsMarker,
		supervisor.ReadNativeDirectMarker, supervisor.ReadFixedPrimarySelectionMarker,
		supervisor.ReadNativeFileContinuityMarker, supervisor.ReadNativeWholeForkMarker,
		supervisor.ReadNativeWholeForkDirectV1Marker,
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
	sources := []string{selection.savedN}
	policyPath := filepath.Join(filepath.Dir(filepath.Dir(selection.updateHost)), "share/dev-workspace/snajpagent-update-policy.json")
	policy, err := readSnajpagentAuthorityFile(policyPath, 0)
	if err != nil || checkSnajpagentHostUpdatePolicy(policy, authority, target.PackageRoot, sources) != nil {
		// An older helper must leave update unavailable without taking
		// ordinary serving offline.
		return nil
	}
	services.UpdateHostHelper = selection.updateHost
	services.CheckUpdate = func(ctx context.Context, sourceApp, targetApp string) error {
		if targetApp != target.PackageRoot || !slices.Contains(sources, sourceApp) ||
			services.GatewayTurns != portalweb.GatewayTurnsWrite || !services.ManagedSessionV1 ||
			services.CheckHistoryPair == nil || services.CheckHistoryPair(ctx) != nil || target.Check(ctx) != nil {
			return errPortalServingSelection
		}
		source := services.SavedNWriter
		if source == nil || source.PackageRoot != sourceApp || source.Check(ctx) != nil {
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
