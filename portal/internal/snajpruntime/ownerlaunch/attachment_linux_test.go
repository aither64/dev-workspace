package ownerlaunch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestAttachmentVisibilityPreservesOriginalObject(t *testing.T) {
	name := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(name, []byte("hello"), 0400); err != nil {
		t.Fatal(err)
	}
	var info unix.Stat_t
	if err := unix.Stat(name, &info); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	if int(int32(pid)) != pid {
		t.Fatal("invalid fixture PID")
	}
	owner := Owner{PID: int32(pid)}
	file := AttachmentFile{Path: name, Device: info.Dev, Inode: info.Ino, Size: info.Size}
	calls := 0
	check := func(ctx context.Context) error {
		calls++
		return ctx.Err()
	}
	if err := VerifyAttachmentVisibility(t.Context(), owner, []AttachmentFile{file}, check); err != nil || calls != 2 {
		t.Fatalf("same object = %v, %d peer checks", err, calls)
	}
	if err := os.Rename(name, name+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("hello"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := VerifyAttachmentVisibility(t.Context(), owner, []AttachmentFile{file}, check); err == nil || calls != 3 {
		t.Fatalf("replacement = %v, %d peer checks", err, calls)
	}
	file.Path = name + ".old"
	lost := errors.New("owner withdrawn")
	check = func(context.Context) error {
		calls++
		if calls == 5 {
			return lost
		}
		return nil
	}
	if err := VerifyAttachmentVisibility(t.Context(), owner, []AttachmentFile{file}, check); !errors.Is(err, lost) || calls != 5 {
		t.Fatalf("late withdrawal = %v, %d peer checks", err, calls)
	}
}
