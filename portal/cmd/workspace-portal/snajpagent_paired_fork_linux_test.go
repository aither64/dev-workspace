package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestSnajpagentPairedWholeForkPermission(t *testing.T) {
	const grant = `{"schema":1,"workspace_name":"fixture","workspace_root":"/fixture","destination_app":"/nix/store/fresh","fork_transfer":true}`
	authority := snajpagentNewAuthority{WorkspaceName: "fixture", WorkspaceRoot: "/fixture", GatewayTurns: "read"}
	content := ""
	load := func() ([]byte, error) {
		if content == "" {
			return nil, os.ErrNotExist
		}
		return []byte(content), nil
	}
	pair := &portalweb.SnajpagentPairedWriter{PackageRoot: "/nix/store/fresh", Check: func(ctx context.Context) error { return ctx.Err() }}
	bindSnajpagentPairedFork(pair, authority, load)
	if pair.CheckWholeFork != nil {
		t.Fatal("read authority acquired a Fork permission")
	}
	authority.GatewayTurns = "write"
	bindSnajpagentPairedFork(pair, authority, load)
	for _, invalid := range []string{
		"",
		strings.Replace(grant, `"schema":1`, `"schema":2`, 1),
		strings.Replace(grant, `"fixture"`, `"another"`, 1),
		strings.Replace(grant, `"/fixture"`, `"/another"`, 1),
		strings.Replace(grant, `"/nix/store/fresh"`, `"/nix/store/retained"`, 1),
		strings.Replace(grant, `true`, `false`, 1),
		strings.Replace(grant, `true`, `null`, 1),
		strings.Replace(grant, `,"fork_transfer":true`, "", 1),
		strings.Replace(grant, `true`, `false,"fork_transfer":true`, 1),
		strings.Replace(grant, `true`, `true,"extra":false`, 1),
	} {
		content = invalid
		if pair.CheckWholeFork(t.Context()) == nil {
			t.Errorf("accepted invalid companion %q", invalid)
		}
	}
	content = grant
	if err := pair.CheckWholeFork(t.Context()); err != nil {
		t.Fatal(err)
	}
	content = ""
	if pair.CheckWholeFork(t.Context()) == nil {
		t.Fatal("permission survived companion withdrawal")
	}
	content = grant
	pair.Check = func(context.Context) error { return errPortalServingSelection }
	if err := pair.CheckWholeFork(t.Context()); !errors.Is(err, errPortalServingSelection) {
		t.Fatalf("changed pair was not rechecked: %v", err)
	}
}
