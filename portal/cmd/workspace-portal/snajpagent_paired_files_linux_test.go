package main

import (
	"context"
	"os"
	"strings"
	"testing"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestSnajpagentPairedFilePermissions(t *testing.T) {
	const all = `{"schema":1,"workspace_name":"fixture","workspace_root":"/fixture","direct_upload":true,"recovery":true,"download":true}`
	authority := snajpagentNewAuthority{WorkspaceName: "fixture", WorkspaceRoot: "/fixture", GatewayTurns: "write"}
	pairCurrent := true
	pair := &portalweb.SnajpagentPairedWriter{Check: func(ctx context.Context) error {
		if !pairCurrent {
			return errPortalServingSelection
		}
		return ctx.Err()
	}}
	var content string
	bindSnajpagentPairedFiles(pair, authority, func() ([]byte, error) {
		if content == "" {
			return nil, os.ErrNotExist
		}
		return []byte(content), nil
	})
	check := func(want [3]bool) {
		t.Helper()
		got := [3]bool{pair.CheckDirectUpload(t.Context()) == nil, pair.CheckFileRecovery(t.Context()) == nil,
			pair.CheckFileDownload(t.Context()) == nil}
		if got != want {
			t.Fatalf("paired file rights = %v, want %v", got, want)
		}
	}
	check([3]bool{})
	content = all
	check([3]bool{true, true, true})
	content = strings.ReplaceAll(all, `"direct_upload":true`, `"direct_upload":false`)
	check([3]bool{false, true, true})
	content = strings.ReplaceAll(all, `"recovery":true`, `"recovery":false`)
	check([3]bool{true, false, true})
	content = strings.ReplaceAll(all, `"download":true`, `"download":false`)
	check([3]bool{true, true, false})
	for _, denied := range []string{
		strings.ReplaceAll(all, `"schema":1`, `"schema":2`),
		strings.ReplaceAll(all, `"workspace_name":"fixture"`, `"workspace_name":"other"`),
		strings.ReplaceAll(all, `"workspace_root":"/fixture"`, `"workspace_root":"/other"`),
		strings.ReplaceAll(all, `"recovery":true,`, ""),
		strings.ReplaceAll(all, `"recovery":true`, `"recovery":null`),
		strings.ReplaceAll(all, `"recovery":true`, `"recovery":1`),
		strings.ReplaceAll(all, `"recovery":true`, `"recovery":true,"recovery":false`),
		strings.ReplaceAll(all, `"recovery":true`, `"recovery":true,"extra":true`),
		all + `{}`,
	} {
		content = denied
		check([3]bool{})
	}
	pairCurrent = false
	content = all
	check([3]bool{})
}
