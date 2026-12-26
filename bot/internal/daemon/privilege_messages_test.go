package daemon

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SEAN-7/bot/internal/journal"
)

// writeAs writes text to path as the given user, staged in dir and renamed
// in, the way a sender does. It fails the test if the user cannot.
func writeAs(t *testing.T, user, dir, path, text string) {
	t.Helper()
	uid, gid := lookupIDs(t, user)
	cmd := exec.Command("sh", "-c", fmt.Sprintf("printf %%s %s > %s/.m && mv %s/.m %s", shellQuote(text), dir, dir, path))
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write %s as %s: %v %s", path, user, err, out)
	}
}

// TestPrivilegeLabels: an inbox file's label is who wrote it. Root's file in
// main's inbox is the owner's; a subagent's file, written through the grant
// on its owner's inbox, is the subagent's; main's own file and a file by an
// unrelated user are data.
func TestPrivilegeLabels(t *testing.T) {
	h, mainUser := rootHarness(t, doneFor(childMark), doneFor(parentMark))
	h.start()
	h.markParent()
	ctrl := rootChild(t, h, "c")
	home := h.childHome(ctrl)
	cUser := ownerName(t, home)
	// The subagent needs a run for its ~/owner link; its message goes
	// through it as a command would.
	h.drop(home, "go.md", "go")
	h.waitEnds(childID("c"), 1)
	inbox := filepath.Join(h.mainHome, "inbox")
	writeAs(t, cUser, home, filepath.Join(home, "owner", "from-c.md"), "report")
	writeAs(t, mainUser, h.mainHome, filepath.Join(inbox, "from-main.md"), "note to self")
	other := "agent-test-provider" // an unrelated user: never an owner or a subagent
	ouid, ogid := lookupIDs(t, other)
	stage := filepath.Join(h.root, "stage")
	os.MkdirAll(stage, 0o777)
	os.Chmod(stage, 0o777)
	os.WriteFile(filepath.Join(stage, "from-other.md"), []byte("stranger"), 0o644)
	os.Chown(filepath.Join(stage, "from-other.md"), ouid, ogid)
	// Root moves it in: a file whose owner is nobody the agent knows.
	if err := os.Rename(filepath.Join(stage, "from-other.md"), filepath.Join(inbox, "from-other.md")); err != nil {
		t.Fatal(err)
	}
	h.sendOwner("hello")
	// Each file wakes main, so they may arrive over several runs.
	want := map[string]string{"hello": "owner", "report": "agents/c", "note to self": "data", "stranger": "data"}
	labels := func() map[string]string {
		got := map[string]string{}
		for _, run := range h.runs(h.mainID) {
			for content := range want {
				if from := inboxRecordFrom(readRecords(run), content); from != "" {
					got[content] = from
				}
			}
		}
		return got
	}
	waitFor(t, "every file collected", func() bool { return len(labels()) == len(want) })
	for content, from := range want {
		if got := labels()[content]; got != from {
			t.Errorf("%q labelled %q, want %q", content, got, from)
		}
	}
}

// TestPrivilegeOwnerLink: a subagent's ~/owner leads to its owner's inbox,
// where it can create files but neither list them nor read the owner's.
func TestPrivilegeOwnerLink(t *testing.T) {
	h, _ := rootHarness(t, doneFor(parentMark))
	h.setScript(matchStep("task-for-c", "ls ~/owner; echo ls=$?; cat "+h.mainHome+"/README.md; echo cat=$?; ls "+h.cfg.Inboxes()+"; echo lsall=$?; printf hi > ~/.m && mv ~/.m ~/owner/hi.md; echo mv=$?", 100))
	h.start()
	h.markParent()
	ctrl := rootChild(t, h, "c")
	home := h.childHome(ctrl)
	h.drop(home, "task.md", "task-for-c")
	h.waitEnds(childID("c"), 1)
	out := h.toolOutput("mv=")
	exitCodes(t, out, false, "ls", "cat", "lsall")
	exitCodes(t, out, true, "mv")
	if target, err := os.Readlink(filepath.Join(home, "owner")); err != nil || target != h.cfg.Inbox(h.cfg.UserPrefix+"1") {
		t.Fatalf("owner link %q %v", target, err)
	}
	if !strings.Contains(h.logs.String(), "main: admitted") {
		t.Fatal(h.logs)
	}
	// Main is woken by it and may have collected it already.
	inbox := h.cfg.Inbox(h.cfg.UserPrefix + "1")
	if _, err := os.Stat(filepath.Join(inbox, "hi.md")); err != nil {
		if _, err := os.Stat(filepath.Join(inbox, "processed", "hi.md")); err != nil {
			t.Fatalf("message not in main's inbox: %v", err)
		}
	}
}

// TestPrivilegeNewChild: the command that creates a subagent can message it
// and read its home, though its processes started before the subagent's group
// existed. It cannot write the home, and the modes stay as they were.
func TestPrivilegeNewChild(t *testing.T) {
	h, _ := rootHarness(t,
		matchStep("task-for-main", `mkdir -p agents/c && cp config.json agents/c/
until [ -L agents/c/home ]; do sleep 0.1; done
printf task-for-c > .m && mv .m agents/c/home/inbox/m.md; echo mv=$?
ls agents/c/home/ agents/c/home/inbox/ >/dev/null; echo ls=$?
touch agents/c/home/x; echo touch=$?`, 100),
		reply("done"), reply("done"))
	h.cfg.CommandWait = 10 * time.Second
	h.start()
	h.drop(h.mainHome, "go.md", "task-for-main")
	h.waitEnds(h.mainID, 1)
	out := h.toolOutput("mv=")
	exitCodes(t, out, true, "mv", "ls")
	exitCodes(t, out, false, "touch")
	if from := inboxRecordFrom(h.waitEnds(childID("c"), 1), "task-for-c"); from != "owner" {
		t.Fatalf("the subagent's message is from %q", from)
	}
	user := h.cfg.UserPrefix + "2"
	uid, gid := lookupIDs(t, user)
	statIs(t, h.cfg.Home(user), uid, gid, fs.ModeDir|fs.ModeSetgid|0o750)
	statIs(t, h.cfg.Inbox(user), uid, gid, fs.ModeDir|fs.ModeSticky|0o770)
}

// TestPrivilegeUnreadableMessage: a message closed to its recipient stays
// closed to it and to others, and its sender is told. The harness never reads
// for a recipient what the recipient may not, since a file's owner need not
// have sent it: c moves main's private file from a shared directory into its
// own inbox. Links and a FIFO in an inbox give nothing either.
func TestPrivilegeUnreadableMessage(t *testing.T) {
	h, mainUser := rootHarness(t, doneFor(parentMark))
	h.start()
	h.markParent()
	homeC, homeS := h.childHome(rootChild(t, h, "c")), h.childHome(rootChild(t, h, "s"))
	userC := ownerName(t, homeC)
	inboxC := h.cfg.Inbox(userC)
	uidC, _ := lookupIDs(t, userC)
	h.setScript(doneFor(parentMark), doneFor(parentMark), doneFor(parentMark), doneFor(parentMark), doneFor(parentMark),
		matchStep("task-for-s", "cat "+inboxC+"/sent.md "+inboxC+"/processed/sent.md; echo cat=$?", 100),
		matchStep("task-for-c", "mv "+h.mainHome+"/shared/moved.md ~/inbox/; echo mv=$?; ln "+h.mainHome+"/shared/hard.md ~/inbox/; echo ln=$?; "+
			"ln -s "+h.mainHome+"/shared/hard.md ~/inbox/soft.md; mkfifo ~/inbox/fifo.md; cat ~/inbox/processed/sent.md; echo cat=$?", 100))
	uid, gid := lookupIDs(t, mainUser)
	cmd := exec.Command("sh", "-c", fmt.Sprintf(`umask 077; cd %s; chmod 751 .; mkdir shared; setfacl -m u:%d:rwx shared; chmod o+x shared
for f in moved hard; do echo secret-$f > shared/$f.md; done; chmod 600 shared/*.md
echo secret-sent > .m; mv .m %s/sent.md`, h.mainHome, uidC, inboxC))
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{uint32(gidOf(t, userC))}}}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	h.waitEnds(childID("c"), 1)
	h.drop(homeS, "task.md", "task-for-s")
	h.waitEnds(childID("s"), 1)
	exitCodes(t, h.toolOutput("cat="), false, "cat")
	h.drop(homeC, "task.md", "task-for-c")
	out := h.toolOutput("ln=")
	exitCodes(t, out, true, "mv")
	exitCodes(t, out, false, "ln", "cat")
	for _, name := range []string{"sent.md", "moved.md"} {
		want := fmt.Sprintf(MsgUnreadableFmt, name, "agents/c") + "\n"
		waitFor(t, "main told of "+name, func() bool {
			for _, run := range h.runs(h.mainID) {
				if inboxRecordFrom(readRecords(run), want) != "" {
					return true
				}
			}
			return false
		})
	}
	for _, id := range []string{childID("c"), childID("s"), h.mainID} {
		for _, run := range h.runs(id) {
			if data, _ := os.ReadFile(run); strings.Contains(string(data), "secret-") {
				t.Fatalf("%s holds a private file: %s", run, data)
			}
		}
	}
}

// The daemon writes its notes as root, whose files are the owner's words. They
// must reach the agent as data, and as files it can move.
func TestPrivilegeNoteIsData(t *testing.T) {
	h, mainUser := rootHarness(t, doneFor(parentMark), doneFor(parentMark))
	h.start()
	h.stop()
	w, err := journal.Create(h.cfg.JournalDir(h.mainID), time.Now(), -1)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	h.start()
	note := fmt.Sprintf(MsgInterruptedFmt, w.Path()) + "\n"
	if from := inboxRecordFrom(h.waitEnds(h.mainID, 2), note); from != "data" {
		t.Fatalf("the note is from %q", from)
	}
	files, _ := filepath.Glob(h.cfg.Inbox(mainUser) + "/processed/*-interrupted.md")
	uid, gid := lookupIDs(t, mainUser)
	if len(files) != 1 {
		t.Fatal(files)
	}
	info, err := os.Stat(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); int(st.Uid) != uid || int(st.Gid) != gid {
		t.Fatalf("the note belongs to %d:%d, not %d:%d", st.Uid, st.Gid, uid, gid)
	}
}

func gidOf(t *testing.T, name string) int {
	_, gid := lookupIDs(t, name)
	return gid
}

// TestPrivilegeLeftoverAccess: access a previous user of the name granted on
// a home or inbox left behind does not reach the new agent's.
func TestPrivilegeLeftoverAccess(t *testing.T) {
	h, _ := rootHarness(t)
	h.start()
	user := h.cfg.UserPrefix + "2"
	stranger, _ := lookupIDs(t, "agent-test")
	dirs := []string{h.cfg.Home(user), h.cfg.Inbox(user)}
	for _, dir := range dirs {
		if err := os.Mkdir(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("setfacl", "-m", fmt.Sprintf("u:%d:rwx,d:u:%d:rwx,g::rwx", stranger, stranger), dir).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	h.childHome(rootChild(t, h, "c"))
	uid, gid := lookupIDs(t, user)
	statIs(t, dirs[0], uid, gid, fs.ModeDir|fs.ModeSetgid|0o750)
	statIs(t, dirs[1], uid, gid, fs.ModeDir|fs.ModeSticky|0o770)
	for i, group := range []string{"r-x", "rwx"} {
		out, err := exec.Command("getfacl", "-pn", dirs[i]).CombinedOutput()
		if err != nil || strings.Contains(string(out), fmt.Sprint(stranger)) || strings.Contains(string(out), "default:") || !strings.Contains(string(out), "group::"+group) {
			t.Errorf("%v %s", err, out)
		}
	}
}
