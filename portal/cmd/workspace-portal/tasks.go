package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/tasks"
)

// The installed dev-session wrapper supplies the workspace and role. Agents
// normally use the native tool, which derives these from the active caller.
func tasksCommand(args []string) error {
	var c tasks.Caller
	flags := flag.NewFlagSet("tasks", flag.ContinueOnError)
	flags.StringVar(&c.Workspace, "workspace", "", "canonical workspace")
	flags.StringVar(&c.Root, "user-state-root", "", "workspace state")
	flags.StringVar(&c.Slug, "session-slug", "", "current session")
	flags.StringVar(&c.AuthorityDir, "authority-dir", "", "session runtime locks")
	flags.StringVar(&c.Actor, "actor", "", "local actor")
	profile := flags.String("host-profile", "", "selected profile")
	adopt := flags.String("adopt", "", "goal digest of the retained creation")
	cleanup := flags.Bool("cleanup", false, "remove deleted session data")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !canonicalAbsolutePath(c.Workspace) || !canonicalAbsolutePath(c.Root) || !session.ValidSlug(c.Slug) {
		return tasks.ErrDenied
	}
	ctx := context.Background()
	if *adopt != "" && !*cleanup {
		return tasks.Adopt(ctx, c.Root, c.Workspace, c.Slug, *adopt)
	}
	if *cleanup && *adopt == "" {
		for _, root := range []string{"work", "archive"} {
			if _, err := os.Lstat(filepath.Join(c.Workspace, root, c.Slug)); !errors.Is(err, os.ErrNotExist) {
				return tasks.ErrDenied
			}
		}
		return tasks.Delete(ctx, c.Root, c.Workspace, c.Slug)
	}
	if canonicalAbsolutePath(*profile) {
		c.HostProfile = *profile
		c.DevSession = filepath.Join(*profile, "bin", "dev-session")
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 128<<10+1))
	if err != nil {
		return err
	}
	r, err := tasks.Decode(data)
	if err != nil {
		return err
	}
	result, err := c.Execute(ctx, r, "")
	if err != nil {
		return errors.New(tasks.PublicError(err))
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
