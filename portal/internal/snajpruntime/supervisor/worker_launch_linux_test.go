//go:build linux

package supervisor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

func TestReadRetainedWorkerLaunch(t *testing.T) {
	for _, seat := range []string{"lead", "implementer0"} {
		t.Run(seat, func(t *testing.T) {
			scope, request, directory := workerFixture(t)
			scope.Executable = filepath.Join(scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")
			scope.managedNew, scope.managedSessionV1 = true, true
			request.ManagedNewV1 = strings.Repeat("a", 64)
			var ref WorkerRequestRef
			if seat == "lead" {
				if err := os.Mkdir(filepath.Join(directory, "requests"), 0o700); err != nil {
					t.Fatal(err)
				}
				var err error
				ref, err = StageWorker(scope.InstanceDirectory, scope.Host, request)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var wire WorkerWireRequest
				request, wire, directory = stageMemberOutcomeFixture(t, scope, request, seat, resumeID, laterID)
				ref = wire.Worker
				if err := os.Mkdir(filepath.Join(directory, "dotdir"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			owner := workerIdentity(scope)
			receipt, err := launchWorker(t.Context(), scope, request,
				func(context.Context, ownerlaunch.Request) (ownerlaunch.Owner, error) { return owner, nil }, prohibitVerify(t))
			if err != nil || receipt.State != WorkerReady {
				t.Fatal(receipt.State, err)
			}
			want, err := ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, ref, owner, scope.Executable, scope.AuthDirectory)
			if err != nil {
				t.Fatal(err)
			}
			recordPath := filepath.Join(directory, workerRecordName)
			stagePath := filepath.Join(directory, "requests", ref.RequestID+".json")
			configPath := configSnapshot(directory, ref.RequestID)
			limits := map[string]int64{recordPath: workerRecordLimit, stagePath: workerStageLimit, configPath: workerConfigLimit}
			retained := make(map[string][]byte, len(limits))
			seals := make(map[string]string, len(limits))
			for path := range limits {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				retained[path], seals[path] = data, sumHex(data)
			}

			original, err := decodeWorkerAttempt(retained[recordPath])
			if err != nil {
				t.Fatal(err)
			}
			replacement := original
			replacement.Request.ID, replacement.Owner.InstanceID = startID, strings.Repeat("e", 32)
			if seat == "lead" {
				replacement.Request.ID = resumeID
			}
			if err := writeWorkerAttempt(directory, replacement, syncWorkerDirectory); err != nil {
				t.Fatal(err)
			}
			_, err = ReadWorkerLaunch(scope.InstanceDirectory, scope.Host, ref, owner, scope.Executable, scope.AuthDirectory)
			if err == nil {
				t.Fatal("fresh reader accepted the replaced worker record")
			}

			changed := errors.New("retained inventory entry changed")
			var reads []string
			checked := func(path string, limit int64) ([]byte, error) {
				reads = append(reads, path)
				data, ok := retained[path]
				if !ok || limit != limits[path] || int64(len(data)) > limit || sumHex(data) != seals[path] {
					return nil, changed
				}
				return data, nil
			}
			readLaunch := func(ref WorkerRequestRef, owner ownerlaunch.Owner,
				read func(string, int64) ([]byte, error),
			) (WorkerLaunchProjection, error) {
				return ReadRetainedWorkerLaunch(scope.InstanceDirectory, scope.Host, ref, owner, scope.Executable, scope.AuthDirectory, read)
			}
			got, err := readLaunch(ref, owner, checked)
			if err != nil || !reflect.DeepEqual(got, want) ||
				!reflect.DeepEqual(reads, []string{recordPath, stagePath, configPath}) {
				t.Fatal("retained projection differs from original Ready launch or read set", err)
			}
			if _, err := readLaunch(ref, replacement.Owner, checked); err == nil {
				t.Fatal("retained reader accepted the replacement owner")
			}
			wrongRef := ref
			wrongRef.RequestID = replacement.Request.ID
			if _, err := readLaunch(wrongRef, owner, checked); err == nil {
				t.Fatal("retained reader accepted a different request")
			}

			crossed := original
			crossed.Binding.InstanceDirectory = filepath.Join("/other", "instances", scope.Host.Descriptor.InstanceID)
			crossedRecord, err := encodeWorkerAttempt(crossed)
			if err != nil {
				t.Fatal(err)
			}
			crossed = original
			crossed.Request.Member = "implementer99"
			crossedRole, err := encodeWorkerAttempt(crossed)
			if err != nil {
				t.Fatal(err)
			}
			for _, test := range []struct {
				name, path string
				data       []byte
			}{
				{"crossed source", recordPath, crossedRecord},
				{"crossed role", recordPath, crossedRole},
				{"noncanonical record", recordPath, append([]byte(" "), retained[recordPath]...)},
				{"different stage", stagePath, bytes.Replace(retained[stagePath], []byte(ref.RequestID), []byte(replacement.Request.ID), 1)},
				{"different config", configPath, []byte("[agent]\nmodel = changed\n")},
			} {
				t.Run(test.name, func(t *testing.T) {
					prior, priorSeal := retained[test.path], seals[test.path]
					retained[test.path] = test.data
					t.Cleanup(func() { retained[test.path], seals[test.path] = prior, priorSeal })
					if _, err := readLaunch(ref, owner, checked); !errors.Is(err, changed) {
						t.Fatal("retained reader did not propagate inventory refusal", err)
					}
					seals[test.path] = sumHex(test.data)
					if _, err := readLaunch(ref, owner, checked); err == nil || errors.Is(err, changed) {
						t.Fatal("retained reader did not independently refuse crossed bytes", err)
					}
				})
			}
			if _, err := readLaunch(ref, owner, nil); err == nil {
				t.Fatal("retained reader admitted a missing checked source")
			}
		})
	}
}
