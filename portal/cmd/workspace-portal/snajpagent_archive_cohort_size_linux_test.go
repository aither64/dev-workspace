//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestArchiveCohortReservesBothOuterDocuments(t *testing.T) {
	// Use the measured compact sampled record and immutable completed Resume
	// widths for the same five preset shapes as the outer-reader tests.
	for _, tc := range []struct {
		writers, sampled, completedResume int
	}{
		{6, 17333, 41021}, {7, 19755, 46790}, {8, 22181, 52587}, {9, 24607, 58412}, {10, 27027, 64265},
	} {
		t.Run(fmt.Sprint(tc.writers), func(t *testing.T) {
			for _, outer := range []string{"archive", "delete"} {
				samples := &portalweb.SnajpagentArchiveCohort{
					RosterSHA256: strings.Repeat("a", 64), RoomIRC: &teamruntime.SnajpagentIRCRoom{Generation: strings.Repeat("b", 32)},
					Members: make([]portalweb.SnajpagentArchiveMemberSeal, tc.writers-1),
				}
				for i := range samples.Members {
					samples.Members[i].Startup = sessionview.StartupAnchor{
						Sequence: 1, End: 1954, SHA256: strings.Repeat("c", 64), ContextSHA256: strings.Repeat("d", 64),
					}
				}
				record := snajpagentArchiveRecord{Schema: 4, Phase: "sampled", Cohort: samples}
				minimum, err := json.Marshal(record)
				if err != nil || len(minimum) >= tc.sampled {
					t.Fatalf("sample fixture size %d: %v", len(minimum), err)
				}
				// Recreate the aggregate native size with synthetic journal paths.
				record.Sample.Journal.Dotdir = strings.Repeat("x", tc.sampled-len(minimum)-1)
				schemas := [2]json.Number{"6", "5"}
				if outer == "delete" {
					schemas = [2]json.Number{"3", "3"}
				}
				pair := &snajpagentArchivePair{
					journal: snajpagentArchiveDocument{path: "journal", value: map[string]any{"schema": schemas[0]}, record: record},
					sidecar: snajpagentArchiveDocument{path: "sidecar", value: map[string]any{"schema": schemas[1]}, record: record},
				}
				if !archiveCohortFitsTerminalPair(pair) {
					t.Errorf("first %s refused the terminal reservation", outer)
				}
				arm := &sessionlaunch.ManagedResumeRecord{Phase: sessionlaunch.Ready}
				arm.Request.Cohort = &sessionlaunch.ManagedResumeCohort{Members: make([]sessionlaunch.ManagedResumeMemberSpec, tc.writers-1)}
				arm.Members = make([]sessionlaunch.ManagedResumeMemberProgress, tc.writers-1)
				minimum, err = json.Marshal(arm)
				if err != nil || len(minimum) >= tc.completedResume {
					t.Fatalf("completed fixture size %d: %v", len(minimum), err)
				}
				arm.Request.Spec.Worker.HostContext = strings.Repeat("x", tc.completedResume-len(minimum)-len(`,"host_context":""`))
				record.Schema, record.CompletedResume = 5, arm
				pair.journal.record, pair.sidecar.record = record, record
				if !archiveCohortFitsTerminalPair(pair) {
					t.Errorf("second %s refused the terminal reservation", outer)
				}
				pair.journal.value["schema"] = json.Number("2")
				if archiveCohortFitsTerminalPair(pair) {
					t.Errorf("%s enlarged the unrelated journal limit", outer)
				}
				pair.journal.value["schema"] = schemas[0]
				pair.sidecar.value["metadata"] = strings.Repeat("x", 1<<20)
				if archiveCohortFitsTerminalPair(pair) {
					t.Errorf("%s ignored the second document's growth limit", outer)
				}
			}
		})
	}
}
