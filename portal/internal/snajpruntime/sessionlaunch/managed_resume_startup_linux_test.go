//go:build linux

package sessionlaunch

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestManagedResumeStartupCutAcrossTwoTransfers(t *testing.T) {
	for _, mode := range []string{"legacy", "enrolled"} {
		t.Run(mode, func(t *testing.T) {
			_, spec, peers := fixture(t)
			host := peers.supervisor
			packet, contextSHA, err := supervisor.TeamHostContext("Implement the task.", []string{"lead", "implementer0"})
			if err != nil {
				t.Fatal(err)
			}
			previous := supervisor.WorkerRequest{
				ID: "22222222-2222-4222-8222-cccccccccccc", Action: supervisor.WorkerStart,
				Member: "implementer0", Name: "fixture/implementer0", WorkingDirectory: spec.Worker.WorkingDirectory,
				ConfigDigest: spec.Worker.ConfigDigest, MemberIncarnation: strings.Repeat("d", 64),
				AddID: "22222222-2222-4222-8222-dddddddddddd", IRCControl: true, IRCStartupPeer: true,
				HostContext: packet, HostContextSHA256: contextSHA, NativeTeamFallback: mode == "enrolled",
			}
			predecessor := peers.owner
			predecessor.SessionID, predecessor.InstanceID = strings.Repeat("c", 32), strings.Repeat("d", 32)
			anchor := sessionview.StartupAnchor{
				Sequence: 1, End: 100, SHA256: strings.Repeat("a", 64), ContextSHA256: contextSHA,
			}
			binding := session.BackendBinding{Revision: 5}
			for transfer := 1; transfer <= 2; transfer++ {
				prior, err := supervisor.MemberStageRef(host, previous)
				if err != nil {
					t.Fatal(err)
				}
				auth := ""
				if mode == "enrolled" {
					auth = fmt.Sprintf(":%s.7.8.9.%d", strings.Repeat("e", 32), transfer+10)
				}
				leadCut := "1:2:1:3:1:4:42:8192:" + strings.Repeat("a", 64) + ":1:" + spec.InitialOperationID + auth
				end := uint64(8192 + transfer)
				peerCut := fmt.Sprintf("1:5:1:6:1:7:41:%d:%s:peer:100:%s:%s%s",
					end, strings.Repeat("b", 64), anchor.SHA256, anchor.ContextSHA256, auth)
				worker := previous
				worker.ID = fmt.Sprintf("22222222-2222-4222-8222-%012d", transfer)
				worker.Action, worker.Name = supervisor.WorkerResume, ""
				worker.SessionID, worker.PreviousRequestID = predecessor.SessionID, previous.ID
				worker.ManagedResume = supervisor.ManagedResumeProjection{
					Predecessor: supervisor.ManagedResumePredecessor{
						Host: host, Worker: prior, EnvironmentDigest: strings.Repeat("6", 64),
					},
					Owner: predecessor, ReadySHA256: strings.Repeat("7", 64), Cut: peerCut,
				}
				request := ManagedResumeSpec{Spec: spec, Cohort: &ManagedResumeCohort{
					BindingSHA256: digestValue(binding), RosterSHA256: strings.Repeat("8", 64),
					Members: []ManagedResumeMemberSpec{{Request: worker, Startup: &anchor}},
				}}
				lead := supervisor.ManagedResumeProjection{
					Predecessor: supervisor.ManagedResumePredecessor{Host: host, Worker: peers.worker},
					Owner:       peers.owner, ReadySHA256: strings.Repeat("9", 64), Cut: leadCut,
				}
				request.Spec.Worker.ManagedResume = lead
				leadSeal := ownerlaunch.StoppedJournalSnapshot{}
				archive := ManagedResumeArchive{
					BindingRevision: binding.Revision, BindingSHA256: digestValue(binding),
					OriginSequence: 1, OriginOperation: spec.InitialOperationID,
					Lead: SealedResumeWriter{Worker: lead.Predecessor, Journal: leadSeal, ReadySHA256: lead.ReadySHA256},
					Members: []SealedResumeWriter{{
						Worker: worker.ManagedResume.Predecessor, ReadySHA256: worker.ManagedResume.ReadySHA256,
						Journal: ownerlaunch.StoppedJournalSnapshot{
							JournalSnapshot: ownerlaunch.JournalSnapshot{
								Owner: predecessor, Dotdir: filepath.Join(spec.InstanceDirectory, "members", worker.Member, "dotdir"),
								Executable: filepath.Join(spec.Descriptor.AppStorePath, "bin", "snajpagent"),
								Directory:  ownerlaunch.JournalFileID{Device: 1, Inode: 5},
								Journal:    ownerlaunch.JournalFileID{Device: 1, Inode: 7},
								Sequence:   41, End: end, SHA256: strings.Repeat("b", 64),
							},
							Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 6},
						},
					}},
				}
				record := ManagedResumeRecord{Phase: Accepted, Request: request}
				if err := record.validateMembers(); err != nil {
					t.Fatalf("transfer %d rejected the original startup arm: %v", transfer, err)
				}
				if !archive.matches(request, binding, leadSeal, 1, spec.InitialOperationID) {
					t.Fatalf("transfer %d lost startup writer continuity", transfer)
				}
				bare := strings.TrimSuffix(peerCut, auth)
				for name, changed := range map[string]string{
					"wrong startup end":    strings.Replace(peerCut, ":peer:100:", ":peer:101:", 1),
					"wrong startup digest": strings.Replace(peerCut, anchor.SHA256, strings.Repeat("1", 64), 1),
					"wrong context":        strings.Replace(peerCut, anchor.ContextSHA256, strings.Repeat("2", 64), 1),
					"mismatched revision":  bare + ":" + strings.Repeat("e", 32) + ".7.8.9.99",
					"malformed revision":   bare + ":invalid",
					"extra field":          peerCut + ":extra",
					"wrong origin":         "1:5:1:6:1:7:41:8192:" + strings.Repeat("b", 64) + ":2:" + spec.InitialOperationID + auth,
				} {
					member := &request.Cohort.Members[0]
					member.Request.ManagedResume.Cut = changed
					if err := record.validateMembers(); err == nil || archive.matches(request, binding, leadSeal, 1, spec.InitialOperationID) {
						t.Errorf("transfer %d admitted %s", transfer, name)
					}
				}
				if auth != "" {
					request.Cohort.Members[0].Request.ManagedResume.Cut = bare
					if err := record.validateMembers(); err == nil || archive.matches(request, binding, leadSeal, 1, spec.InitialOperationID) {
						t.Errorf("transfer %d admitted missing authorization", transfer)
					}
				}
				previous = worker
				predecessor.InstanceID, predecessor.PID = strings.Repeat(fmt.Sprint(transfer), 32), predecessor.PID+1
			}
		})
	}
}
