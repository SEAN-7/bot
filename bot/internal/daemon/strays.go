package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/SEAN-7/bot/internal/shell"
)

// A command's processes end with it. Anything it leaves running would stay
// in the daemon's service and die unannounced at the next restart, so it is
// killed as soon as the command finishes, and the agent is told. Work meant
// to keep running belongs in the agent's own systemd (systemd-run --user),
// whose processes are in another cgroup and never touched here.

// serviceCgroup prepares the daemon's own cgroup to hold one for each
// agent's command, once in a process, and returns its directory. The daemon
// moves into a cgroup beside them, since one that shares out the processor
// can hold no processes itself; however many processes a command starts,
// they then get no more of it than the daemon, and shell.Run can limit them.
var serviceCgroup = sync.OnceValues(func() (string, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	_, path, _ := strings.Cut("\n"+string(data), "\n0::")
	dir := filepath.Join("/sys/fs/cgroup", strings.TrimSpace(path))
	own := filepath.Join(dir, "daemon")
	if err := os.Mkdir(own, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(own, "cgroup.procs"), []byte("0"), 0); err != nil {
		return "", err
	}
	for _, share := range []string{"+cpu", "+pids"} {
		// ENOENT: a container was given none to divide.
		err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte(share), 0)
		if err != nil && !errors.Is(err, syscall.ENOENT) {
			return "", err
		}
	}
	return dir, nil
})

// killCgroup kills every process in the cgroup dir at once, so that none can
// fork its way out, removes it and returns the names of those it found.
func killCgroup(dir string) ([]string, error) {
	pids, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // the command never started
	}
	var names []string
	for _, pid := range strings.Fields(string(pids)) {
		if name, err := os.ReadFile(filepath.Join("/proc", pid, "comm")); err == nil {
			names = append(names, strings.TrimSpace(string(name)))
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.kill"), []byte("1"), 0o600); err != nil {
		return names, err
	}
	for range killTries {
		if err = os.Remove(dir); err == nil {
			return names, nil
		}
		time.Sleep(killPause)
	}
	return names, err
}

// CheckCgroup does once what the daemon does for each command, so that the
// installer can refuse a machine where it fails.
func CheckCgroup() error {
	dir, err := serviceCgroup()
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "check")
	_, err = shell.Run(context.Background(), "setsid sleep 60 >/dev/null 2>&1 &", shell.Options{Dir: "/", Timeout: time.Minute, Cgroup: dir})
	_, killErr := killCgroup(dir)
	return errors.Join(err, killErr)
}

// strayNote tells the agent what was killed: each name once.
func strayNote(names []string) string {
	if len(names) == 0 {
		return ""
	}
	distinct := slices.Compact(slices.Sorted(slices.Values(names)))
	return fmt.Sprintf(MsgStraysFmt, strings.Join(distinct, ", "))
}
