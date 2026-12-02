package codexproviders

import (
	"context"
	"github.com/aither64/codex-web/codex"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProviderModelHelperHiddenScope(t *testing.T) {
	profile := t.TempDir()
	if err := os.Mkdir(filepath.Join(profile, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	argsPath := filepath.Join(profile, "arguments")
	quoted := "'" + strings.ReplaceAll(argsPath, "'", "'\\''") + "'"
	script := "#!" + sh + "\nprintf '%s\\n' \"$@\" > " + quoted + "\nprintf '%s\\n' '[{\"model\":\"gpt-daybreak-blue-latest\"}]'\n"
	if err := os.WriteFile(filepath.Join(profile, "bin/workspace-host"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []bool{false, true} {
		var models []codex.Model
		if hidden {
			models, err = ReadModelsWithOptions(context.Background(), profile, profile, "work", "pool", codex.ModelListOptions{ModelProvider: "pool", IncludeHidden: true})
		} else {
			models, err = ReadModels(context.Background(), profile, profile, "work", "pool")
		}
		if err != nil || len(models) != 1 || models[0].Model != "gpt-daybreak-blue-latest" {
			t.Fatalf("models=%+v err=%v", models, err)
		}
		data, err := os.ReadFile(argsPath)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"provider", "models", "work", "pool"}
		if hidden {
			want = append(want, "--include-hidden")
		}
		if got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !reflect.DeepEqual(got, want) {
			t.Fatalf("helper arguments=%q want=%q", got, want)
		}
	}
	if _, err := ReadModelsWithOptions(context.Background(), profile, profile, "work", "pool", codex.ModelListOptions{ModelProvider: "openai", IncludeHidden: true}); err == nil {
		t.Fatal("mismatched provider scope accepted")
	}
}
