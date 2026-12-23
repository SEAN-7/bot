package daemon

import (
	"archive/tar"
	"bytes"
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

	"github.com/SEAN-7/bot/internal/journal"
	"github.com/SEAN-7/bot/internal/plugin"
)

// CheckExport reads a whole export and describes it. It changes nothing.
func (c Config) CheckExport(f io.Reader) (string, error) {
	a, err := readArchive(f, c.UserPrefix)
	if err != nil {
		return "", err
	}
	agents := "1 agent"
	if n := len(a.Agents); n != 1 {
		agents = fmt.Sprint(n, " agents")
	}
	return fmt.Sprintf("%s, %d files, copied on %s", agents, len(a.files), a.Made.Format("2 January 2006 at 15:04 MST")), nil
}

// Import creates the agents in an export on a machine that has none, to run on
// the given model. The daemon must be stopped. It checks the whole file before
// it changes anything, and removes what it made if it fails.
//
// The file may be hostile. Everything in it gets an agent's own new user or, for
// journals, root's plain read-only files. It names no other owner, and special
// mode bits are dropped.
func (c Config) Import(f io.ReadSeeker, config plugin.Config) (err error) {
	a, err := readArchive(f, c.UserPrefix)
	if err != nil {
		return err
	}
	if err := c.empty(a); err != nil {
		return err
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(c.Homes, &fs); err != nil {
		return err
	}
	if free, need := int64(fs.Bavail)*fs.Bsize, a.size(); need > free-256<<20 {
		return fmt.Errorf("not enough disk space: it needs %d MB and there are %d", need>>20+256, free>>20)
	}
	im := &importer{Config: c, archive: a, roots: map[string]place{}, crontabs: map[string][]byte{}}
	defer func() {
		im.close()
		if err != nil {
			im.undo()
		}
	}()
	if err := im.prepare(); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := each(f, im.file); err != nil {
		return err
	}
	if err := im.finish(); err != nil {
		return err
	}
	if err := im.start(config); err != nil {
		return err
	}
	for user, data := range im.crontabs { // last, because cron starts them at once
		cmd := exec.Command("crontab", "-u", user, "-")
		cmd.Stdin = bytes.NewReader(data)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("crontab of %s: %v: %s", user, err, out)
		}
	}
	return nil
}

// empty refuses a machine that has agents, or anything left of one.
func (c Config) empty(a *archive) error {
	users, err := c.System.Users(c.UserPrefix)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		return errors.New("this machine already has agents")
	}
	for _, u := range a.Agents {
		for _, path := range []string{c.Home(u.Name), c.Inbox(u.Name), c.JournalDir(u.ID), c.control(u.ID)} {
			if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%s is in the way", path)
			}
		}
	}
	return nil
}

func (c Config) control(id string) string { return filepath.Join(c.RootHome(), "agents", id) }

// place is one of the trees, and who owns what is put there.
type place struct {
	*os.Root
	uid, gid int
}

type importer struct {
	Config
	*archive
	roots    map[string]place // by "home/agent-1" and the like
	crontabs map[string][]byte
}

func (im *importer) close() {
	for _, p := range im.roots {
		p.Close()
	}
}

func (im *importer) undo() {
	for _, u := range im.Agents {
		im.System.RemoveCrontab(u.Name)
		im.System.DeleteUser(u.Name)
		os.RemoveAll(im.Home(u.Name))
		os.RemoveAll(im.Inbox(u.Name))
		if parentID(u.ID) == "" {
			os.RemoveAll(im.JournalDir(u.ID))
			os.RemoveAll(im.control(u.ID))
		}
	}
}

// prepare makes the users and every directory, all closed to them for now.
func (im *importer) prepare() error {
	if err := os.MkdirAll(im.Inboxes(), 0o711); err != nil {
		return err
	}
	open := func(name, dir string, uid, gid int) error {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		root, err := os.OpenRoot(dir)
		im.roots[name] = place{root, uid, gid}
		return err
	}
	for _, u := range im.Agents {
		if err := im.System.AddUser(u.Name, u.ID, im.Home(u.Name)); err != nil {
			return err
		}
		cred, err := im.LookupUser(u.Name)
		if err != nil {
			return err
		}
		uid, gid := -1, -1
		if cred != nil {
			uid, gid = int(cred.Uid), int(cred.Gid)
		}
		err = errors.Join(open("home/"+u.Name, im.Home(u.Name), uid, gid), open("inbox/"+u.Name, im.Inbox(u.Name), uid, gid))
		if err == nil && parentID(u.ID) == "" {
			err = open("log/"+u.ID, im.JournalDir(u.ID), -1, gid)
		}
		if err != nil {
			return err
		}
	}
	for _, name := range im.names() {
		if e := im.files[name]; e.Sum == "" && e.Link == "" {
			if p, rel := im.find(name); rel != "." {
				if err := p.Mkdir(rel, 0o700); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (im *importer) find(name string) (place, string) {
	i := strings.Index(name, "/") + 1
	if j := strings.Index(name[i:], "/"); j >= 0 {
		return im.roots[name[:i+j]], name[i+j+1:]
	}
	return im.roots[name], "."
}

// file writes one file from the tar. There are no links yet to follow.
func (im *importer) file(n int, _ *tar.Header, r io.Reader) error {
	name, ok := im.at[n]
	if !ok || im.files[name].Sum == "" {
		return nil // a later one took its place
	}
	e, hash := im.files[name], sha256.New()
	r = io.TeeReader(r, hash)
	if user, ok := strings.CutPrefix(name, "cron/"); ok {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		im.crontabs[user] = data
		return nil
	}
	p, rel := im.find(name)
	f, err := p.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil && hex.EncodeToString(hash.Sum(nil)) != e.Sum {
		err = errDamaged // it changed since it was checked
	}
	when := time.Unix(e.Time, 0)
	return errors.Join(err, f.Chown(p.uid, p.gid), f.Chmod(e.Mode.Perm()), f.Close(), p.Chtimes(rel, when, when))
}

// finish adds the links, which it never follows, and opens the directories,
// innermost first.
func (im *importer) finish() error {
	names := im.names()
	for _, name := range names {
		if e := im.files[name]; e.Link != "" {
			p, rel := im.find(name)
			if err := errors.Join(p.Symlink(string(e.Link), rel), p.Lchown(rel, p.uid, p.gid)); err != nil {
				return err
			}
		}
	}
	for _, name := range slices.Backward(names) {
		if e := im.files[name]; e.Sum == "" && e.Link == "" {
			p, rel := im.find(name)
			when := time.Unix(e.Time, 0)
			if err := errors.Join(p.Chown(rel, p.uid, p.gid), p.Chmod(rel, e.Mode.Perm()), p.Chtimes(rel, when, when)); err != nil {
				return err
			}
		}
	}
	return nil
}

// start gives each agent its model, and each of root's a control directory and a
// note. The daemon does the rest when it finds the users.
func (im *importer) start(config plugin.Config) error {
	settings, err := json.Marshal(config)
	if err != nil {
		return err
	}
	put := func(p place, rel string, data []byte) error {
		if err := p.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		f, err := p.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		return errors.Join(err, f.Chown(p.uid, p.gid), f.Close())
	}
	note := fmt.Sprintf(MsgMovedFmt, im.Made.Format(time.RFC3339), im.Zone, zone(), config.Provider, config.Model)
	for _, u := range im.Agents {
		if err := put(im.roots["home/"+u.Name], "config.json", append(settings, '\n')); err != nil {
			return err
		}
		if parentID(u.ID) != "" {
			continue
		}
		if err := put(im.roots["inbox/"+u.Name], noteName("moved", time.Now()), []byte(note+"\n")); err != nil {
			return err
		}
		if err := journal.SecureTree(im.JournalDir(u.ID), im.roots["log/"+u.ID].gid); err != nil {
			return err
		}
		if err := os.MkdirAll(im.control(u.ID), 0o700); err != nil {
			return err
		}
	}
	return nil
}
