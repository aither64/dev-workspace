package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"

	"github.com/aither64/dev-workspace/portal/internal/session"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

var errSnajpagentWorktree = errors.New("managed session worktree admission is unavailable")

func handleSnajpagentWorktree(args []string) error {
	if len(args) == 0 {
		return errSnajpagentWorktree
	}
	action := args[0]
	flags := flag.NewFlagSet("snajpagent worktree", flag.ContinueOnError)
	name := flags.String("name", "", "registered repository")
	base := flags.String("base", "", "exact base commit")
	head := flags.String("head", "", "exact head commit")
	clear := flags.Bool("clear", false, "restore automatic base selection")
	// The package and lock arguments use the same exact parser as lifecycle
	// commands. A delimiter keeps operation options out of that proof.
	index := 1
	for index < len(args) && args[index] != "--" {
		index++
	}
	if index == len(args) || flags.Parse(args[index+1:]) != nil || flags.NArg() != 0 {
		return errSnajpagentWorktree
	}
	switch action {
	case "check":
		if index+1 != len(args) {
			return errSnajpagentWorktree
		}
	case "show-comparison":
		if !session.ValidSlug(*name) || flags.NFlag() != 1 {
			return errSnajpagentWorktree
		}
	case "capture-comparison":
		if !session.ValidSlug(*name) || *clear || (*base == "") != (*head == "") {
			return errSnajpagentWorktree
		}
	case "review-base":
		if !session.ValidSlug(*name) || *head != "" || *base != "" && *clear {
			return errSnajpagentWorktree
		}
	default:
		return errSnajpagentWorktree
	}
	options, err := parseSnajpagentRuntimeLocks(args[1:index], true)
	if err != nil {
		return errSnajpagentWorktree
	}
	scope, err := openSnajpagentArchiveCommand(options)
	if err != nil {
		return errSnajpagentWorktree
	}
	defer scope.close()

	check := func(ctx context.Context) error {
		if scope.check(ctx) != nil || scope.config.SnajpagentNew.CheckAuthority(ctx) != nil {
			return errSnajpagentWorktree
		}
		return nil
	}
	var result any
	err = portalweb.WithSnajpagentWorktree(scope.ctx, scope.config, scope.runtime, options.slug, check, func(ctx context.Context) error {
		var err error
		switch action {
		case "show-comparison":
			result, err = portalweb.ShowRepositoryComparison(ctx, options.workspace, options.stateRoot, options.slug, *name)
		case "capture-comparison":
			result, err = portalweb.CaptureRepositoryComparison(ctx, options.workspace, options.stateRoot, options.slug, *name, *base, *head)
		case "review-base":
			result, err = portalweb.RepositoryReviewBase(ctx, options.workspace, options.stateRoot, options.slug, *name, *base, *clear)
		}
		return err
	})
	if err != nil {
		return err
	}
	if action == "check" {
		_, err := io.WriteString(os.Stdout, "ready\n")
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
