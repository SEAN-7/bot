package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStagedStartup(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, guard := range []string{"pending", "wrong-volume"} {
		if err := os.WriteFile(h.cfg.guard(), []byte(guard), 0600); err != nil {
			t.Fatal(err)
		}
		if err := Run(ctx, h.cfg); err == nil {
			t.Fatal("started with", guard)
		}
		if _, err := os.Stat(h.cfg.Inboxes()); !os.IsNotExist(err) {
			t.Fatal("created inboxes before validation")
		}
	}
}

func TestInvalidIdentities(t *testing.T) {
	h := newHarness(t)
	a := account{User{"agent-1", "main"}, 1001, 1001}
	for _, bad := range []account{
		{User{"root", "other"}, 1002, 1002},
		{User{"agent-2", "other"}, 0, 1002},
		{User{"agent-2", "other"}, 1002, 0},
		{User{"agent-2", "main"}, 1002, 1002},
		{User{"agent-2", "other"}, 1001, 1002},
		{User{"agent-2", "other"}, 1002, 1001},
		{User{"agent-2", "removed,main"}, 1002, 1002},
		{User{"agent-2", "../outside"}, 1002, 1002},
	} {
		if err := h.cfg.checkTree([]account{a, bad}); err == nil || !bytes.Contains([]byte(err.Error()), []byte("invalid or duplicate")) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

// Simulate replacement by removing only the test users, preserving every
// file and numeric owner. No live service, account or provider is involved.
func TestPrivilegeReplacement(t *testing.T) {
	h, main := rootHarness(t, done(), done(), done())
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	h.start()
	ctrl := rootChild(t, h, "ops")
	childHome := h.childHome(ctrl)
	child := filepath.Base(childHome)
	h.sendOwner("prior")
	h.waitEnds("main", 1)
	h.stop()
	queued := h.sendOwner("queued")
	h.drop(childHome, "pending", "child work")
	var buf bytes.Buffer
	check(h.cfg.ExportIdentities(&buf))
	var inv inventory
	check(json.Unmarshal(buf.Bytes(), &inv))
	if len(inv.Accounts) != 2 {
		t.Fatal(inv)
	}
	// Missing state must stop startup before sweep, reseeding or userdel.
	check(os.WriteFile(h.cfg.guard(), []byte(inv.Volume), 0600))
	for _, path := range []string{h.mainHome, ctrl, h.mainCtrl, h.cfg.Inboxes(), h.cfg.Inbox(main), h.cfg.JournalDir("main")} {
		check(os.Rename(path, path+".away"))
		if err := h.cfg.checkRestore(); err == nil {
			t.Fatalf("accepted missing %s", path)
		}
		check(os.Rename(path+".away", path))
	}
	check(h.cfg.checkRestore())
	check(os.WriteFile(h.cfg.guard(), []byte("pending"), 0600))
	if err := h.cfg.RestoreIdentities(bytes.NewReader(buf.Bytes())); err == nil {
		t.Fatal("accepted existing accounts")
	}
	for _, name := range []string{child, main} {
		check(h.cfg.System.DisableLinger(name))
		check(h.cfg.System.StopProcesses(name))
		check(h.cfg.System.SetMembers(name, nil))
		if out, err := exec.Command("userdel", name).CombinedOutput(); err != nil {
			t.Fatalf("userdel: %v %s", err, out)
		}
	}
	check(h.cfg.RestoreIdentities(&buf))
	check(h.cfg.checkRestore())
	h.start()
	h.waitEnds("main", 2)
	h.waitEnds(childID("ops"), 1)
	h.stop()
	if groupMembers(t, child) != main || !fileContains(filepath.Join(h.mainHome, "inbox/processed", filepath.Base(queued)), "queued") || !fileContains(filepath.Join(childHome, "inbox/processed/pending"), "child work") {
		t.Fatal("restore did not preserve parent and child")
	}
}
