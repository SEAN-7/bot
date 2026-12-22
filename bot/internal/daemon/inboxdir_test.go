package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An agent's inbox lives outside its home, under a root-owned directory
// every user may traverse, so a subagent reaches it without entering the
// home; ~/inbox links to it.
func TestInboxOutsideHome(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	inbox := h.cfg.Inbox("agent-1")
	if info, err := os.Lstat(inbox); err != nil || !info.IsDir() || info.Mode().Perm() != 0o770 || info.Mode()&os.ModeSticky == 0 {
		t.Fatalf("inbox %v %v", info, err)
	}
	if info, err := os.Lstat(h.cfg.Inboxes()); err != nil || !info.IsDir() || info.Mode().Perm() != 0o711 {
		t.Fatalf("inboxes %v %v", info, err)
	}
	if target, err := os.Readlink(filepath.Join(h.mainHome, "inbox")); err != nil || target != inbox {
		t.Fatalf("~/inbox %q %v", target, err)
	}
	if info, err := os.Lstat(filepath.Join(inbox, "processed")); err != nil || !info.IsDir() || info.Mode().Perm() != 0o750 {
		t.Fatalf("processed %v %v", info, err)
	}
	if !h.cfg.System.(*fakeSystem).inOrder("home agent-1", "inbox agent-1", "linger agent-1") {
		t.Fatal(h.cfg.System)
	}
	h.sendOwner("hi")
	if from := inboxRecordFrom(h.waitEnds(h.mainID, 1), "hi"); from != "owner" {
		t.Fatalf("labelled %q", from)
	}
}

func TestLegacyInboxPreserved(t *testing.T) {
	h := newHarness(t)
	h.cfg.System.(*fakeSystem).seed("agent-1", "main", h.mainHome)
	old := filepath.Join(h.mainHome, "inbox")
	if err := os.MkdirAll(old, 0o750); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(old, "pending")
	if err := os.WriteFile(pending, []byte("unread"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.run()
	waitFor(t, "blocked admission", func() bool { return strings.Contains(h.logs.String(), "seed home") })
	if !fileContains(pending, "unread") {
		t.Fatal("changed the legacy inbox")
	}
}

// Removal takes the inbox with the user.
func TestRemovalDeletesInbox(t *testing.T) {
	h := newHarness(t)
	h.start()
	ctrl := makeChild(t, h, "c", true)
	h.childHome(ctrl)
	inbox := h.cfg.Inbox("agent-2")
	if _, err := os.Stat(inbox); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(ctrl)
	waitFor(t, "inbox gone", func() bool { _, err := os.Lstat(inbox); return os.IsNotExist(err) })
}

// A user marked removed by an earlier daemon loses its grant on its parent's
// inbox when the next start deletes it, though the parent is not running
// yet: the parent is found by its user, and the uid may come back.
func TestRevokeOnStartupRemoval(t *testing.T) {
	h := newHarness(t)
	sys := h.cfg.System.(*fakeSystem)
	sys.seed("agent-1", "main", h.mainHome)
	os.MkdirAll(h.mainHome, 0o755)
	home := h.cfg.Home("agent-2")
	os.MkdirAll(home, 0o755)
	sys.seed("agent-2", removedMark+childID("c"), home)
	h.start()
	waitFor(t, "userdel", func() bool { return sys.called("userdel agent-2") })
	if !sys.inOrder("revoke agent-1 "+itoa(os.Getuid()), "userdel agent-2") {
		t.Fatal(sys)
	}
}

// A subagent name cannot hold a comma or a colon: the id rides in the
// passwd comment field, where either would cut it short.
func TestCleanNameRejectsPasswdSeparators(t *testing.T) {
	for _, bad := range []string{"a,b", "a:b", "research,phase2"} {
		if cleanName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if !cleanName("research-phase2") {
		t.Error("plain name rejected")
	}
}

func TestLegacyPoolBlocksStartup(t *testing.T) {
	h := newHarness(t)
	if err := os.WriteFile(filepath.Join(h.cfg.Lib, "pool.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Run(ctx, h.cfg); err == nil || !strings.Contains(err.Error(), "v0.9.0") {
		t.Fatalf("legacy pool: %v", err)
	}
}
