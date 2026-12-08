package main

import (
	"os"
	"runtime"
	"testing"
)

func TestServeParallelism(t *testing.T) {
	original := runtime.GOMAXPROCS(0)
	t.Cleanup(func() { runtime.GOMAXPROCS(original) })
	for _, tc := range []struct {
		name          string
		initial, want int
		explicit      bool
	}{
		{"large default", 32, 8, false},
		{"small default", 2, 2, false},
		{"explicit override", 16, 16, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOMAXPROCS", "16")
			if !tc.explicit {
				if err := os.Unsetenv("GOMAXPROCS"); err != nil {
					t.Fatal(err)
				}
			}
			runtime.GOMAXPROCS(tc.initial)
			// Exercise serve startup without launching a listener or native work.
			if err := serve([]string{"unexpected-positional"}); err == nil {
				t.Fatal("expected argument refusal")
			}
			if got := runtime.GOMAXPROCS(0); got != tc.want {
				t.Fatalf("parallelism = %d, want %d", got, tc.want)
			}
		})
	}
}
