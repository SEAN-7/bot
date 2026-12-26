package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A directory with files in it cannot be removed, like a cgroup whose
// processes survive.
func TestKillCgroupGivesUp(t *testing.T) {
	defer func(d time.Duration) { killPause = d }(killPause)
	killPause = time.Millisecond
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), fmt.Appendf(nil, "%d\n", os.Getpid()), 0o644); err != nil {
		t.Fatal(err)
	}
	names, err := killCgroup(dir)
	if err == nil || !slices.Equal(names, []string{"daemon.test"}) {
		t.Fatalf("names %v err %v", names, err)
	}
	if got := fileText(t, filepath.Join(dir, "cgroup.kill")); got != "1" {
		t.Fatalf("cgroup.kill got %q", got)
	}
}

func TestStrayNote(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  string
	}{
		{nil, ""},
		{[]string{"python3"}, "Killed what this command left running: python3."},
		{[]string{"bash", "sleep", "sleep"}, "Killed what this command left running: bash, sleep."},
	} {
		got := strayNote(c.names)
		if c.want == "" {
			if got != "" {
				t.Fatalf("%v: %q", c.names, got)
			}
			continue
		}
		if !strings.HasPrefix(got, c.want+" ") || !strings.Contains(got, "systemd-run --user") {
			t.Fatalf("%v: %q, want it to start %q and name systemd-run --user", c.names, got, c.want)
		}
	}
}
