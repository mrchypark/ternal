//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbe(t *testing.T) {
	for _, tc := range []struct {
		script string
		want   int
	}{
		{"exit 0", 0},
		{"exit 1", 1},
		{"exit 42", 42},
		{"exec sleep 10", 124},
		{"trap '' TERM; exec sleep 10", 124},
	} {
		limit := 5 * time.Second
		if tc.want == 124 {
			limit = 250 * time.Millisecond
		}
		start := time.Now()
		if got := run(t.Context(), limit, 100*time.Millisecond, "/bin/sh", "-c", tc.script); got != tc.want || time.Since(start) >= 5*time.Second {
			t.Fatalf("%q: exit %d after %s, want %d within 5s", tc.script, got, time.Since(start), tc.want)
		}
	}
}

func TestTimeoutTerminatesIgnoringDescendant(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	marker := filepath.Join(dir, "survived")
	script := `sh -c 'trap "" HUP TERM; sleep 1; printf survived > "$1"' child "$2" &
echo $! > "$1"
wait`
	if got := run(t.Context(), 250*time.Millisecond, 100*time.Millisecond, "/bin/sh", "-c", script, "sh", pidFile, marker); got != 124 {
		t.Fatalf("timeout exit = %d, want 124", got)
	}
	time.Sleep(time.Second)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("descendant survived timeout: stat error = %v", err)
	}
}
