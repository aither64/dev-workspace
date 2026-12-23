package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestPortalServingUpdateRejectsSavedOrdinaryBinding(t *testing.T) {
	saved := &portalweb.SnajpagentPairedWriter{PackageRoot: "/saved-ordinary"}
	services := &portalweb.SnajpagentNewServices{
		SavedOrdinaryWriters: []*portalweb.SnajpagentPairedWriter{saved},
		SavedNWriter:         &portalweb.SnajpagentPairedWriter{PackageRoot: "/saved-n"},
	}
	// A contradictory proposed binding must fail before reading authority or
	// writing UpdateWriter into the shared receipt lookup.
	selection := &portalServingSelection{savedN: "/saved-n", updatePackage: saved.PackageRoot, updateWriter: "/native", updateReader: "/reader"}
	if err := bindSnajpagentPairedUpdate(t.Context(), serveOptions{}, selection, services); !errors.Is(err, errPortalServingSelection) || services.UpdateWriter != nil {
		t.Fatalf("saved owner shadowed by Update: %v", err)
	}
	if !services.CanBindUpdateWriter("/distinct-target") || services.CanBindUpdateWriter(saved.PackageRoot) {
		t.Fatal("Update target availability ignored saved owner identity")
	}
}

func TestPortalServingUpdateRoutesLiteralAppBeforeSharedRWriter(t *testing.T) {
	root := t.TempDir()
	native := filepath.Join(root, "native")
	if err := os.WriteFile(native, nil, 0700); err != nil {
		t.Fatal(err)
	}
	link := func(app string) string {
		t.Helper()
		bin := filepath.Join(app, "bin")
		if err := os.MkdirAll(bin, 0700); err != nil {
			t.Fatal(err)
		}
		writer := filepath.Join(bin, "snajpagent")
		if err := os.Symlink(native, writer); err != nil {
			t.Fatal(err)
		}
		return writer
	}
	update, savedR := filepath.Join(root, "update"), filepath.Join(root, "saved-r")
	updateLink, rLink := link(update), link(savedR)
	alias := link(filepath.Join(root, "alias"))
	selection := portalServingSelection{
		declaredPrimary: "/head", reader: "/ordinary", savedN: "/saved-n", savedR: savedR, savedRWriter: native,
		savedRReader: "/r-reader", savedRFailedDirectReader: "/r-reader", updatePackage: update,
		updateWriter: native, updateReader: "/update-reader", check: func() error { return nil },
	}
	oldReader := portalServingSavedRReader
	portalServingSavedRReader = selection.savedRReader
	t.Cleanup(func() { portalServingSavedRReader = oldReader })
	for _, tc := range []struct{ path, reader string }{
		{updateLink, selection.updateReader}, {rLink, selection.savedRReader}, {alias, ""},
	} {
		reader, err := selection.openHistoryReader(t.Context(), tc.path)
		if reader != tc.reader || (err != nil) != (tc.reader == "") {
			t.Errorf("reader for %s = %q, %v", tc.path, reader, err)
		}
	}
	if selection.failedDirectReaderMode(updateLink, selection.savedRReader) != 0 {
		t.Fatal("Update inherited the saved R Failed Direct proof")
	}
	for _, marker := range []struct {
		sources []string
		reader  string
		want    bool
	}{
		{[]string{selection.savedN}, selection.savedRReader, true},
		{[]string{selection.savedR}, selection.savedRReader, false},
		{[]string{selection.savedN, selection.savedR}, selection.savedRReader, false},
		{[]string{selection.savedN}, "/foreign-reader", false},
	} {
		if selection.matchesUpdateMarker(supervisor.GracefulUpdateMarker{Sources: marker.sources, Reader: marker.reader}) != marker.want {
			t.Errorf("wrong Update marker admission for %+v", marker)
		}
	}
	selection.check = func() error { return errPortalServingSelection }
	if reader, err := selection.openHistoryReader(t.Context(), updateLink); reader != "" || !errors.Is(err, errPortalServingSelection) {
		t.Fatalf("stale selection kept Update History: %q, %v", reader, err)
	}
}
