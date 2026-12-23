package daemon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SEAN-7/bot/internal/plugin"
)

func must(t *testing.T, errs ...error) {
	t.Helper()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644))
}

// exported runs main with a subagent, gives them odd files, and exports them.
func exported(t *testing.T) (*harness, []byte) {
	h := newHarness(t, done(), done())
	h.start()
	ops := writeConfig(t, filepath.Join(h.mainHome, "agents", "ops"))
	home := h.childHome(ops)
	h.sendOwner("prior")
	h.waitEnds("main", 1)
	h.stop()
	write(t, filepath.Join(h.mainHome, "notes/deep/plan.md"), "the plan")
	write(t, filepath.Join(h.mainHome, "bad\xff name"), "x")
	write(t, filepath.Join(home, "found.md"), "the subagent's")
	write(t, filepath.Join(ops, "OWNER.md"), "from main")
	write(t, filepath.Join(h.mainCtrl, "OWNER.md"), "only root's")
	write(t, filepath.Join(h.cfg.RootHome(), "LAWS.md"), "only root's")
	write(t, filepath.Join(h.cfg.Credentials(), "other.env"), "only root's")
	tool := filepath.Join(h.mainHome, "tool")
	write(t, tool, "#!/bin/sh\n")
	must(t, os.Chmod(tool, 0o755|fs.ModeSetuid), os.Chtimes(tool, time.Unix(1e9, 0), time.Unix(1e9, 0)),
		os.Symlink("/usr/bin/python3", filepath.Join(h.mainHome, "python")), os.Symlink(h.cfg.Etc, filepath.Join(h.mainHome, "etc")),
		syscall.Mkfifo(filepath.Join(h.mainHome, "pipe"), 0o600))
	var b bytes.Buffer
	must(t, h.cfg.Export(t.Context(), &b))
	return h, b.Bytes()
}

var elsewhere = plugin.Config{Provider: "replay", Model: "replay-noimg"}

func TestExportImport(t *testing.T) {
	_, file := exported(t)
	if bytes.Contains(file, []byte("only root's")) {
		t.Fatal("something of root's was exported")
	}
	var zipped bytes.Buffer
	z := gzip.NewWriter(&zipped)
	z.Write(file)
	z.Close()
	for _, data := range [][]byte{file, zipped.Bytes()} {
		h := newHarness(t, done())
		os.RemoveAll(h.mainCtrl)
		must(t, h.cfg.Import(bytes.NewReader(data), elsewhere))
		must(t, os.WriteFile(filepath.Join(h.cfg.Homes, "outside"), nil, 0o600))
		h.start()
		h.waitEnds("main", 2)
		ops := h.childHome(filepath.Join(h.mainHome, "agents", "ops"))
		h.stop()
		for path, want := range map[string]string{
			h.mainHome + "/notes/deep/plan.md":  "the plan",
			h.mainHome + "/bad\xff name":        "x",
			h.mainHome + "/agents/ops/OWNER.md": "from main",
			h.mainHome + "/config.json":         "replay-noimg",
			ops + "/found.md":                   "the subagent's",
			ops + "/config.json":                "replay-noimg",
		} {
			if !fileContains(path, want) {
				t.Errorf("%q lacks %q", path, want)
			}
		}
		info, err := os.Stat(h.mainHome + "/tool")
		if err != nil || info.Mode() != 0o755 || info.ModTime().Unix() != 1e9 {
			t.Errorf("tool: %v %v", info, err)
		}
		if to, _ := os.Readlink(h.mainHome + "/python"); to != "/usr/bin/python3" {
			t.Errorf("python: %q", to)
		}
		if !h.sawRecord("You now run on another machine", "replay-noimg") {
			t.Error("the agent was not told")
		}
		if err := h.cfg.Import(bytes.NewReader(data), elsewhere); err == nil {
			t.Error("imported over agents")
		}
	}
}

// Whoever passes a file on can put a part of their own before it, gzipped apart.
func TestImportParts(t *testing.T) {
	_, file := exported(t)
	part := func(text string) []byte {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		x := &exporter{tar: tar.NewWriter(z), sent: map[string]sent{}}
		must(t, x.data(entry{Path: "home/agent-1/said/chat.txt", Mode: 0o644}, []byte(text)))
		list, err := json.Marshal(contents{Format: format, Files: []entry{{Path: "home/agent-1/said", Mode: 0o755}, x.sent["home/agent-1/said/chat.txt"].entry}})
		must(t, err)
		must(t, x.data(entry{Path: contentsName}, list), x.tar.Flush(), z.Close())
		return b.Bytes()
	}
	var whole bytes.Buffer
	z := gzip.NewWriter(&whole)
	z.Write(file)
	z.Close()
	h := newHarness(t)
	os.RemoveAll(h.mainCtrl)
	must(t, h.cfg.Import(bytes.NewReader(append(part("hello"), whole.Bytes()...)), elsewhere))
	if !fileContains(h.mainHome+"/said/chat.txt", "hello") || !fileContains(h.mainHome+"/notes/deep/plan.md", "the plan") {
		t.Fatal("a part is missing")
	}
	refused(t, "the first part alone", part("hello"), "incomplete or damaged")
}

// Whatever is wrong with a file, nothing on the machine changes.
func refused(t *testing.T, name string, data []byte, want string) {
	t.Helper()
	h := newHarness(t)
	os.RemoveAll(h.mainCtrl)
	list := func() string {
		out, err := exec.Command("find", h.root, "-printf", "%p %m %s %l\n").Output()
		must(t, err)
		return string(out)
	}
	before := list()
	err := h.cfg.Import(bytes.NewReader(data), elsewhere)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: %v, want %q", name, err, want)
	}
	if after := list(); after != before {
		t.Errorf("%s changed the machine:\n%s\nwas\n%s", name, after, before)
	}
	if sys := h.cfg.System.(*fakeSystem); len(sys.users) != 0 {
		t.Errorf("%s left users: %v", name, sys.users)
	}
}

func TestImportDamaged(t *testing.T) {
	_, file := exported(t)
	const damaged = "incomplete or damaged"
	for _, n := range []int{0, 100, 512, len(file) / 2, len(file) - 4096} {
		refused(t, fmt.Sprint("cut at ", n), file[:n], damaged)
	}
	altered := bytes.Replace(file, []byte("the plan"), []byte("the plot"), -1)
	refused(t, "altered", altered, damaged)
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write(file)
	z.Close()
	refused(t, "gzip without its end", b.Bytes()[:b.Len()-4], damaged)
	b.Bytes()[b.Len()/2] ^= 1
	refused(t, "gzip altered", b.Bytes(), damaged)
	newer := bytes.Replace(file, []byte(`{"Format":1,"Version":"dev"`), []byte(`{"Format":2,"Version":"9.9"`), 1)
	refused(t, "newer", newer, "made by version \"9.9\", which is newer")
}

func TestImportHostile(t *testing.T) {
	x := func(name string) entry { return entry{Path: raw(name), Mode: 0o644} }
	for name, extra := range map[string][]entry{
		"above":             {x("home/agent-1/../../etc/cron.d/x")},
		"absolute":          {x("/etc/passwd")},
		"elsewhere":         {x("etc/agent/LAWS.md")},
		"another home":      {x("home/ubuntu/.ssh/authorized_keys")},
		"unlisted agent":    {x("home/agent-7/x")},
		"no directory":      {x("home/agent-1/none/x")},
		"through a link":    {{Path: "home/agent-1/out", Link: "/etc"}, x("home/agent-1/out/passwd")},
		"through a file":    {x("home/agent-1/f"), x("home/agent-1/f/g")},
		"link in the inbox": {{Path: "inbox/agent-1/x", Link: "/etc/shadow"}},
		"link in the log":   {{Path: "log/main/x", Link: "/etc/shadow"}},
		"another log":       {x("log/other/x")},
		"dots":              {x("home/agent-1/./x")},
		"crontab of root":   {x("cron/root")},
	} {
		refused(t, name, made(t, []User{{"agent-1", "main"}}, extra...), "no export writes")
	}
	for _, users := range [][]User{
		{{"root", "main"}}, {{"ubuntu", "main"}}, {{"agent-1", "../../etc"}}, {{"agent-1", "a/b"}}, {{"agent-1", "removed,main"}},
		{{"agent-1", "main"}, {"agent-1", "x"}}, {{"agent-1", "main"}, {"agent-2", "main"}}, {{"agent-1/../..", "main"}},
	} {
		refused(t, fmt.Sprint(users), made(t, users), "bad agent")
	}
	refused(t, "no parent", made(t, []User{{"agent-1", "main"}, {"agent-2", "gone/agents/x"}}), "lacks part of")
	refused(t, "no control directory", made(t, []User{{"agent-1", "main"}, {"agent-2", "main/agents/x"}}), "lacks part of")

	// Special bits, and devices the list does not have, come to nothing.
	h := newHarness(t)
	os.RemoveAll(h.mainCtrl)
	e := x("home/agent-1/su")
	e.Mode = 0o4777 | fs.ModeSetuid | fs.ModeSetgid
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	w.WriteHeader(&tar.Header{Name: "home/agent-1/dev", Typeflag: tar.TypeBlock, Devmajor: 8})
	w.WriteHeader(&tar.Header{Name: "home/agent-1/hard", Typeflag: tar.TypeLink, Linkname: "/etc/shadow"})
	w.Flush()
	b.Write(made(t, []User{{"agent-1", "main"}}, e))
	must(t, h.cfg.Import(&reader{b.Bytes(), 0}, elsewhere))
	if info, err := os.Lstat(h.mainHome + "/su"); err != nil || info.Mode() != 0o777 {
		t.Errorf("mode: %v %v", info, err)
	}
	for _, name := range []string{"/dev", "/hard"} {
		if _, err := os.Lstat(h.mainHome + name); err == nil {
			t.Error("made", name)
		}
	}
}

// reader is a bytes.Reader, to show that Import needs no more than Seek.
type reader struct {
	data []byte
	at   int
}

func (r *reader) Read(p []byte) (int, error) {
	if r.at == len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.at:])
	r.at += n
	return n, nil
}

func (r *reader) Seek(int64, int) (int64, error) { r.at = 0; return 0, nil }

// made is a file that says it is whole. Entries are files unless they are links.
func made(t *testing.T, users []User, extra ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	x := &exporter{tar: tar.NewWriter(&b), sent: map[string]sent{}}
	c := contents{Format: format, Agents: users}
	dir := func(name string) entry { return entry{Path: raw(name), Mode: 0o755} }
	for _, u := range users {
		c.Files = append(c.Files, dir("home/"+u.Name), dir("inbox/"+u.Name), dir("log/"+u.ID))
	}
	if len(users) > 1 || users[0] != (User{"agent-1", "main"}) {
		c.Files = c.Files[:0]
		for _, u := range users {
			c.Files = append(c.Files, dir("home/"+u.Name), dir("inbox/"+u.Name))
		}
	}
	for _, e := range extra {
		if e.Link == "" {
			mode := e.Mode
			e.Mode = 0
			must(t, x.data(e, []byte("bytes")))
			e = x.sent[string(e.Path)].entry
			e.Mode = mode
		}
		c.Files = append(c.Files, e)
	}
	list, err := json.Marshal(c)
	must(t, err, x.data(entry{Path: contentsName}, list), x.tar.Close())
	return b.Bytes()
}

// A command that writes two files which must agree never shows in an export
// half done, and neither do files that shrink, grow and go while it is made.
func TestExportWhileBusy(t *testing.T) {
	h := newHarness(t)
	h.start()
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			free, err := h.cfg.hold(syscall.LOCK_SH)
			if err != nil {
				t.Error(err)
				return
			}
			n := strconv.Itoa(i)
			os.WriteFile(h.mainHome+"/one", []byte(strings.Repeat(n+" ", 1+i%7*9000)), 0o644)
			os.WriteFile(h.mainHome+"/tmp"+n, []byte(n), 0o644)
			time.Sleep(2 * time.Millisecond)
			os.WriteFile(h.mainHome+"/two", []byte(n), 0o644)
			os.Remove(h.mainHome + "/tmp" + n)
			free()
			time.Sleep(time.Millisecond)
		}
	}()
	for range 15 {
		var b bytes.Buffer
		must(t, h.cfg.Export(t.Context(), &b))
		a, err := readArchive(bytes.NewReader(b.Bytes()), "agent-")
		must(t, err)
		text := map[string]string{}
		must(t, each(bytes.NewReader(b.Bytes()), func(n int, _ *tar.Header, r io.Reader) error {
			data, err := io.ReadAll(r)
			text[a.at[n]] = string(data)
			return err
		}))
		one, _, _ := strings.Cut(text["home/agent-1/one"], " ")
		if one != text["home/agent-1/two"] {
			t.Fatalf("half a command: %q and %q", one, text["home/agent-1/two"])
		}
		for name := range a.files {
			if strings.Contains(name, "/tmp") {
				t.Fatal("kept", name)
			}
		}
	}
	close(stop)
	<-stopped
}

// A reader that stops reading holds the agents up for a moment only, and one
// that goes away not at all.
func TestExportSlowReader(t *testing.T) {
	old := pauseLimit
	pauseLimit = 300 * time.Millisecond
	defer func() { pauseLimit = old }()
	h := newHarness(t)
	h.start()
	write(t, h.mainHome+"/big", strings.Repeat("x", 5<<20))
	r, w := io.Pipe()
	result := make(chan error, 1)
	go func() { result <- h.cfg.Export(t.Context(), w) }()
	go io.CopyN(io.Discard, r, 5<<20+200<<10) // into the pause: a file this new is copied twice
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	free, err := h.cfg.hold(syscall.LOCK_SH)
	must(t, err)
	free()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatal("held for", d)
	}
	go io.Copy(io.Discard, r)
	if err := <-result; err == nil || !strings.Contains(err.Error(), "too slowly") {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := h.cfg.Export(ctx, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	free, err = h.cfg.hold(syscall.LOCK_EX | syscall.LOCK_NB)
	must(t, err)
	free()
}

// A planted link never makes root read a file that the agent could not.
func TestExportFollowsNothing(t *testing.T) {
	h := newHarness(t)
	h.start()
	secret := filepath.Join(h.root, "secret")
	write(t, secret+"/key", "only root's")
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				os.Mkdir(h.mainHome+"/d", 0o755)
				os.WriteFile(h.mainHome+"/d/key", []byte("mine"), 0o644)
				os.RemoveAll(h.mainHome + "/d")
				os.Symlink(secret, h.mainHome+"/d")
				os.Remove(h.mainHome + "/d")
			}
		}
	}()
	defer close(stop)
	for range 40 {
		var b bytes.Buffer
		if err := h.cfg.Export(t.Context(), &b); err != nil && !strings.Contains(err.Error(), "keeps changing") && !strings.Contains(err.Error(), "escapes") {
			t.Fatal(err)
		}
		if bytes.Contains(b.Bytes(), []byte("only root's")) {
			t.Fatal("exported root's file")
		}
	}
}

// An agent can mount a folder of another machine in its home. Root may not even
// look at it, and it could wait there for ever.
func TestExportLeavesMounts(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	h.sendOwner("prior")
	h.waitEnds("main", 1)
	h.stop()
	write(t, h.mainHome+"/my server/far.txt", "far away")
	write(t, h.mainHome+"/near.txt", "near")
	old := mountinfo
	defer func() { mountinfo = old }()
	mountinfo = filepath.Join(t.TempDir(), "mountinfo")
	write(t, mountinfo, "36 35 98:0 / "+strings.ReplaceAll(h.mainHome, " ", `\040`)+`/my\040server rw - fuse.sshfs you@example.com: rw`+"\n")
	var b bytes.Buffer
	must(t, h.cfg.Export(t.Context(), &b))
	if bytes.Contains(b.Bytes(), []byte("far away")) || !bytes.Contains(b.Bytes(), []byte("near")) {
		t.Fatal("copied what is mounted")
	}
}

// Cron runs a crontab at once, so it comes when root has finished in the homes.
func TestImportCrontabLast(t *testing.T) {
	h := newHarness(t)
	os.RemoveAll(h.mainCtrl)
	bin := t.TempDir()
	write(t, bin+"/crontab", "#!/bin/sh\ntest -e '"+h.mainHome+"/config.json' && test -d '"+h.mainCtrl+"' && cat >'"+bin+"/got'")
	must(t, os.Chmod(bin+"/crontab", 0o755))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	must(t, h.cfg.Import(bytes.NewReader(made(t, []User{{"agent-1", "main"}}, entry{Path: "cron/agent-1"})), elsewhere))
	if !fileContains(bin+"/got", "bytes") {
		t.Fatal("no crontab")
	}
}

// With real users: everything belongs to its agent again, whatever the numbers.
func TestPrivilegeExportImport(t *testing.T) {
	h, main := rootHarness(t, done(), done(), done())
	h.start()
	ctrl := rootChild(t, h, "ops")
	childHome := h.childHome(ctrl)
	child := filepath.Base(childHome)
	h.sendOwner("prior")
	h.waitEnds("main", 1)
	for user, home := range map[string]string{main: h.mainHome, child: childHome} {
		if out, err := exec.Command("runuser", "-u", user, "--", "sh", "-c", `cd "$0" && umask 077 && mkdir -p a/b && echo private >a/b/c && ln -s /etc/shadow l && echo "0 5 * * * true $1" | crontab -`, home, user).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	h.drop(childHome, "pending", "child work")
	h.waitEnds(childID("ops"), 1)
	var b bytes.Buffer
	must(t, h.cfg.Export(t.Context(), &b))
	h.stop()
	if bytes.Contains(b.Bytes(), []byte("root:")) {
		t.Fatal("a link was followed")
	}
	uid, _ := lookupIDs(t, main)
	for _, name := range []string{child, main} {
		must(t, h.cfg.System.RemoveCrontab(name), h.cfg.System.StopProcesses(name), h.cfg.System.SetMembers(name, nil), h.cfg.System.DeleteUser(name))
	}
	must(t, os.RemoveAll(h.cfg.Inboxes()), os.RemoveAll(h.cfg.JournalDir("main")), os.RemoveAll(h.mainCtrl))
	// Another user has main's number here.
	if out, err := exec.Command("useradd", "-M", "-u", strconv.Itoa(uid), "agent-test-other").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	defer exec.Command("userdel", "agent-test-other").Run()
	must(t, h.cfg.Import(bytes.NewReader(b.Bytes()), plugin.Config{Provider: "replay", Model: "replay-1"}))
	h.start()
	h.waitEnds("main", 2)
	h.drop(childHome, "more", "child work")
	h.waitEnds(childID("ops"), 2)
	h.stop()
	for user, home := range map[string]string{main: h.mainHome, child: childHome} {
		for _, path := range []string{"", "/a", "/a/b/c", "/l", "/config.json", "/README.md"} {
			if owner := ownerName(t, home+path); owner != user {
				t.Errorf("%s belongs to %s", home+path, owner)
			}
		}
		if info, err := os.Stat(home + "/a/b/c"); err != nil || info.Mode() != 0o600 {
			t.Errorf("%v %v", info, err)
		}
		if out, _ := exec.Command("crontab", "-l", "-u", user).Output(); !strings.Contains(string(out), "true "+user) {
			t.Errorf("crontab of %s: %s", user, out)
		}
	}
	if groupMembers(t, child) != main {
		t.Error("main can't read its subagent")
	}
	if info, err := os.Stat(h.runs("main")[0]); err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode() != 0o640 {
		t.Errorf("journal: %v %v", info, err)
	}
}
