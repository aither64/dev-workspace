package web

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/repository"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestShowRepositoryComparisonMatchesFreshHistory(t *testing.T) {
	for _, source := range []string{"merge-base", "explicit", "saved", "initial-base"} {
		t.Run(source, func(t *testing.T) {
			s, bare, wt, base := reviewWebFixture(t)
			ctx := t.Context()
			workspace, state := s.config.Workspace, s.config.UserStateRoot
			middle := strings.TrimSpace(webGitOutput(t, "-C", wt, "rev-parse", "HEAD"))
			runWebGit(t, "-C", wt, "commit", "--allow-empty", "-m", "tip")
			head := strings.TrimSpace(webGitOutput(t, "-C", wt, "rev-parse", "HEAD"))
			if source != "initial-base" {
				// Deliberately capture a narrower range than the automatic merge base.
				if _, err := CaptureRepositoryComparison(ctx, workspace, state, "example", "project", middle, head); err != nil {
					t.Fatal(err)
				}
			}
			switch source {
			case "explicit":
				if _, err := RepositoryReviewBase(ctx, workspace, state, "example", "project", head, false); err != nil {
					t.Fatal(err)
				}
			case "saved":
				runWebGit(t, "--git-dir="+bare, "update-ref", "refs/remotes/origin/master", head)
			case "initial-base":
				runWebGit(t, "--git-dir="+bare, "update-ref", "-d", "refs/remotes/origin/master")
			}
			got, err := ShowRepositoryComparison(ctx, workspace, state, "example", "project")
			if err != nil {
				t.Fatal(err)
			}
			id := repository.ReviewID("project")
			if got.Repository != id || got.Source != source || got.Pair.Head != head || got.ComparisonVersion == "" {
				t.Fatalf("selection: %#v", got)
			}
			if source == "merge-base" && got.Pair.Base != base || source == "initial-base" && !strings.Contains(got.Pair.Warning, "unavailable locally") {
				t.Fatalf("unexpected pair: %#v", got.Pair)
			}
			var want reviewHistoryResponse
			decodeReview(t, reviewRequest(t, s, "GET", "/api/sessions/example/repository-history?repository="+id, "", 200), &want)
			if got.Pair != want.Pair || got.ComparisonVersion != want.ComparisonVersion || !reflect.DeepEqual(got.History, want.History) {
				t.Fatalf("command %#v differs from history %#v", got, want)
			}
		})
	}
}

func TestShowRepositoryComparisonReadOnlyAndScope(t *testing.T) {
	s, _, wt, _ := reviewWebFixture(t)
	dir := s.reviews().directory
	show := func(ctx context.Context, slug, name string) error {
		_, err := ShowRepositoryComparison(ctx, s.config.Workspace, s.config.UserStateRoot, slug, name)
		return err
	}
	if err := show(t.Context(), "example", "project"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][2]string{{"other", "project"}, {"example", "other"}, {"example", "../project"}} {
		if err := show(t.Context(), args[0], args[1]); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	reads := 0
	changed := context.WithValue(t.Context(), repositoryCommandTrackingKey{}, func(ctx context.Context, workspace, state, slug string) (*session.Summary, error) {
		reads++
		if reads == 2 {
			runWebGit(t, "-C", wt, "commit", "--allow-empty", "-m", "concurrent change")
		}
		return session.Find(workspace, slug)
	})
	if err := show(changed, "example", "project"); err == nil || !strings.Contains(err.Error(), "changed during inspection") {
		t.Fatalf("concurrent change: %v", err)
	}
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err == nil && !d.IsDir() {
			t.Errorf("inspection wrote %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
