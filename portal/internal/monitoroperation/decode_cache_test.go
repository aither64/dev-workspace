package monitoroperation

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestOperationDecodeReuseStillReadsCurrentState(t *testing.T) {
	service, _, request, _ := operationFixture(t)
	op, err := service.Start(context.Background(), "lead", request)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := service.Store.path(op.ID)
	read := func() Operation {
		t.Helper()
		value, err := service.Store.read(path)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	first := read()
	first.Source.Argv[0] = "changed by caller"
	if read().Source.Argv[0] != "check" {
		t.Fatal("cached slice escaped")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	warm := testing.AllocsPerRun(10, func() { read() })
	cold := testing.AllocsPerRun(10, func() {
		if _, err := service.Store.decodeOperation(path, data); err != nil {
			t.Fatal(err)
		}
	})
	if warm >= cold/2 {
		t.Fatalf("warm allocations %.0f, decoder %.0f", warm, cold)
	}
	// An atomic replacement must supersede the warm value, including for a new Store.
	op.Launch.Detail = "replacement"
	replacement, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".replacement", replacement, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".replacement", path); err != nil {
		t.Fatal(err)
	}
	second := &Store{directory: service.Store.directory, workspace: service.Store.workspace}
	value, err := second.read(path)
	if err != nil || value.Launch.Detail != "replacement" {
		t.Fatal("second store retained stale content", err)
	}
	if read().Launch.Detail != "replacement" {
		t.Fatal("replacement remained stale")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				value, err := service.Store.read(path)
				if err != nil || value.Launch.Detail != "replacement" {
					t.Errorf("concurrent read: %v", err)
					return
				}
				value.Source.Argv[0] = "private copy"
			}
		}()
	}
	wg.Wait()
	if read().Source.Argv[0] != "check" {
		t.Fatal("concurrent mutation reached cache")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Store.read(path); err == nil {
		t.Fatal("warm permissions bypassed")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	// Same-size in-place edits cannot be hidden behind stat metadata.
	corrupt := strings.Replace(string(replacement), `"schema":1`, `"schema":9`, 1)
	if corrupt == string(replacement) {
		t.Fatal("fixture schema missing")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(corrupt), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Store.read(path); err == nil {
		t.Fatal("warm same-size corruption accepted")
	}
	duplicate := strings.Replace(string(replacement), `"schema":1`, `"schema":1,"schema":1`, 1)
	if err := os.WriteFile(path, []byte(duplicate), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Store.read(path); err == nil {
		t.Fatal("warm duplicate keys accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Store.read(path); !os.IsNotExist(err) {
		t.Fatalf("deleted record returned: %v", err)
	}
}
