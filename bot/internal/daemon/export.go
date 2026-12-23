package daemon

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/SEAN-7/bot/internal/version"
)

// Variables so tests can shorten them.
var (
	pauseWait  = 11 * time.Minute // longer than a command may take
	pauseLimit = 2 * time.Minute  // and then a slow reader fails, not the agents
)

var (
	cgroups   = "/sys/fs/cgroup/user.slice"
	mountinfo = "/proc/self/mountinfo"
)

// hold keeps an export from copying while a command runs. The returned function
// lets go. The kernel does too if this process dies.
func (c Config) hold(how int) (func(), error) {
	f, err := os.Open(c.Lib)
	if err != nil {
		return nil, err
	}
	for {
		if err = syscall.Flock(int(f.Fd()), how); err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// pause waits until no agent's command runs and lets none start, then stops the
// agents' own background jobs where they are. Everything goes on after
// pauseLimit, or if this process dies. resume reports whether it had not yet.
func (c Config) pause(ctx context.Context, users []User) (resume func() bool, err error) {
	var free func()
	for until := time.Now().Add(pauseWait); ; {
		if free, err = c.hold(syscall.LOCK_EX | syscall.LOCK_NB); err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(until) {
			return nil, fmt.Errorf("wait for the agents' commands: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	args := []string{"-c", `trap "" TERM INT HUP; cat; for f; do echo 0 >"$f"; done`, "sh"}
	var slices []string
	for _, u := range users {
		cred, err := c.LookupUser(u.Name)
		if err != nil || cred == nil {
			continue
		}
		dir := fmt.Sprintf("%s/user-%d.slice", cgroups, cred.Uid)
		if _, err := os.Stat(dir + "/cgroup.freeze"); err == nil {
			slices, args = append(slices, dir), append(args, dir+"/cgroup.freeze")
		}
	}
	// It outlives this process if that is killed, and then thaws them.
	thaw := exec.Command("/bin/sh", args...)
	in, err := thaw.StdinPipe()
	if err == nil {
		err = thaw.Start()
	}
	if err != nil {
		free()
		return nil, err
	}
	late := time.AfterFunc(pauseLimit, func() { in.Close(); thaw.Wait(); free() })
	resume = func() bool {
		if !late.Stop() {
			return false
		}
		in.Close()
		thaw.Wait()
		free()
		return true
	}
	for _, dir := range slices {
		if err := freeze(dir); err != nil {
			resume()
			return nil, err
		}
	}
	return resume, nil
}

func freeze(dir string) error {
	if err := os.WriteFile(dir+"/cgroup.freeze", []byte("1"), 0); err != nil {
		return err
	}
	for range 500 {
		events, err := os.ReadFile(dir + "/cgroup.events")
		if err != nil || strings.Contains(string(events), "frozen 1") {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("%s did not stop", dir)
}

// Export writes everything the agents have to w, as a tar. They work on while
// most of it is copied, and pause only for what changed meanwhile.
//
// It leaves out what is root's: the provider's keys, settings.json, LAWS.md and
// each OWNER.md.
func (c Config) Export(ctx context.Context, w io.Writer) error {
	x := &exporter{Config: c, tar: tar.NewWriter(w), sent: map[string]sent{}}
	users, err := x.agents()
	if err != nil {
		return err
	}
	for range 4 {
		before := x.bytes
		if err := x.pass(ctx, users); err != nil {
			return err
		}
		if x.bytes-before < 8<<20 {
			break
		}
	}
	resume, err := c.pause(ctx, users)
	if err != nil {
		return err
	}
	defer resume()
	if users, err = x.agents(); err != nil {
		return err
	}
	for try := 0; ; try++ {
		x.torn = ""
		if err := x.pass(ctx, users); err != nil {
			return err
		}
		if x.torn == "" {
			break
		}
		if try == 5 {
			return fmt.Errorf("%s keeps changing", x.torn)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, u := range users {
		out, err := exec.Command("crontab", "-l", "-u", u.Name).Output()
		if err != nil {
			continue // it has none
		}
		if err := x.data(entry{Path: raw("cron/" + u.Name), Mode: 0o600}, out); err != nil {
			return err
		}
	}
	made := contents{Format: format, Version: version.Version, Made: time.Now().UTC(), Zone: zone(), Agents: users}
	for _, s := range x.sent {
		made.Files = append(made.Files, s.entry)
	}
	if !resume() {
		return errors.New("the copy was read too slowly")
	}
	slices.SortFunc(made.Files, func(a, b entry) int { return strings.Compare(string(a.Path), string(b.Path)) })
	list, err := json.Marshal(made)
	if err == nil {
		err = x.data(entry{Path: contentsName, Mode: 0o600}, list)
	}
	if err != nil {
		return err
	}
	return x.tar.Close()
}

func zone() string {
	name, err := filepath.EvalSymlinks("/etc/localtime")
	if err != nil {
		return "UTC"
	}
	if _, after, ok := strings.Cut(name, "zoneinfo/"); ok {
		name = after
	}
	return strings.TrimPrefix(name, "Etc/")
}

// sent is a copied file, and what it looked like then.
type sent struct {
	entry
	was   syscall.Stat_t
	fresh bool // changed so lately that a later change could look the same
	pass  int
}

type exporter struct {
	Config
	tar   *tar.Writer
	sent  map[string]sent
	n     int   // of the pass
	bytes int64 // copied so far
	torn  string
	// where something is mounted
	mounts map[string]bool
}

func (x *exporter) agents() ([]User, error) {
	all, err := x.System.Users(x.UserPrefix)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(u User) bool { return u.ID == "" || strings.HasPrefix(u.ID, removedMark) })
	if len(all) == 0 {
		return nil, errors.New("no agents here")
	}
	return all, nil
}

// pass copies what is new or has changed since the last one, and forgets what
// has gone.
func (x *exporter) pass(ctx context.Context, users []User) error {
	x.n++
	if err := x.findMounts(); err != nil {
		return err
	}
	for _, u := range users {
		if err := x.tree(ctx, "home/"+u.Name, x.Home(u.Name), true); err != nil {
			return err
		}
		if err := x.tree(ctx, "inbox/"+u.Name, x.Inbox(u.Name), false); err != nil {
			return err
		}
		if parentID(u.ID) == "" { // a subagent's journals are below its parent's
			if err := x.tree(ctx, "log/"+u.ID, x.JournalDir(u.ID), false); err != nil {
				return err
			}
		}
	}
	for name, s := range x.sent {
		if s.pass != x.n {
			delete(x.sent, name)
		}
	}
	return nil
}

// findMounts notes where another file system begins. What is mounted in a home is
// not the agent's, and root may be refused there or wait for ever.
func (x *exporter) findMounts() error {
	data, err := os.ReadFile(mountinfo)
	x.mounts = map[string]bool{}
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) > 4 {
			x.mounts[strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(f[4])] = true
		}
	}
	return err
}

// tree copies a directory. The agent can change it at any moment, so root reads
// it only through an os.Root, which no planted link leads out of.
func (x *exporter) tree(ctx context.Context, name, dir string, links bool) error {
	if info, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil
	} else if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var walk func(rel string) error
	walk = func(rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if rel != "." && x.mounts[filepath.Join(dir, rel)] {
			return nil
		}
		info, err := root.Lstat(rel)
		if err != nil {
			return err
		}
		st := *info.Sys().(*syscall.Stat_t)
		e := entry{Path: raw(filepath.Join(name, rel)), Mode: info.Mode().Perm(), Time: info.ModTime().Unix()}
		old, ok := x.sent[string(e.Path)]
		same := ok && !old.fresh && alike(old.was, st)
		switch {
		case info.IsDir():
			if !same {
				if err := x.add(e, st); err != nil {
					return err
				}
			}
			d, err := root.Open(rel)
			if err != nil {
				return err
			}
			names, err := d.Readdirnames(-1)
			d.Close()
			if err != nil {
				return err
			}
			for _, n := range names {
				if err := walk(filepath.Join(rel, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return fmt.Errorf("%s: %w", n, err)
				}
			}
		case info.Mode()&fs.ModeSymlink != 0 && links:
			target, err := root.Readlink(rel)
			if err != nil {
				return err
			}
			if e.Link = raw(target); !same {
				if err := x.add(e, st); err != nil {
					return err
				}
			}
		case info.Mode().IsRegular():
			if !same {
				return x.file(root, rel, e)
			}
		default:
			return nil // a socket, pipe or device
		}
		if same {
			old.pass = x.n
			x.sent[string(e.Path)] = old
		}
		return nil
	}
	return walk(".")
}

func alike(a, b syscall.Stat_t) bool {
	return a.Ino == b.Ino && a.Ctim == b.Ctim && a.Size == b.Size && a.Mode == b.Mode
}

func (x *exporter) add(e entry, st syscall.Stat_t) error {
	x.sent[string(e.Path)] = sent{entry: e, was: st, fresh: time.Since(time.Unix(st.Ctim.Unix())) < time.Second, pass: x.n}
	return x.tar.WriteHeader(e.header())
}

func (x *exporter) data(e entry, data []byte) error {
	sum := sha256.Sum256(data)
	e.Size, e.Sum = int64(len(data)), hex.EncodeToString(sum[:])
	x.sent[string(e.Path)] = sent{entry: e, pass: x.n}
	if err := x.tar.WriteHeader(e.header()); err != nil {
		return err
	}
	_, err := x.tar.Write(data)
	return err
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func (x *exporter) file(root *os.Root, rel string, e entry) error {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0) // it may be a pipe by now
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	before := *info.Sys().(*syscall.Stat_t)
	e.Size, e.Sum = info.Size(), "later"
	if err := x.add(e, before); err != nil {
		return err
	}
	hash := sha256.New()
	// The size is promised: a file that shrinks meanwhile is filled up, and
	// copied again.
	if _, err := io.CopyN(io.MultiWriter(x.tar, hash), io.MultiReader(f, zeros{}), e.Size); err != nil {
		return err
	}
	x.bytes += e.Size
	if info, err = f.Stat(); err != nil {
		return err
	}
	s := x.sent[string(e.Path)]
	s.Sum = hex.EncodeToString(hash.Sum(nil))
	if !alike(before, *info.Sys().(*syscall.Stat_t)) {
		s.fresh, x.torn = true, string(e.Path)
	}
	x.sent[string(e.Path)] = s
	return nil
}
