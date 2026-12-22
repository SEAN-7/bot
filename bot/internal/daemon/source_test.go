package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SEAN-7/bot/internal/journal"
)

// The harness writes nothing to an agent for an upgrade: the start record
// and ~/source/ carry the version, and the agent decides what to do with it.
func TestNoUpgradeNoteWritten(t *testing.T) {
	h := newHarness(t, done())
	h.cfg.Version = "0.8.0"
	w, err := journal.Create(h.cfg.JournalDir(h.mainID), time.Now().Add(-time.Hour), -1)
	if err != nil {
		t.Fatal(err)
	}
	w.Record("start", map[string]any{"agent": h.mainID, "version": "0.5.2"})
	w.End("done")
	h.start()
	h.sendOwner("hello")
	for _, r := range h.waitEnds(h.mainID, 2) {
		if f, _ := r["file"].(string); r["type"] == "inbox" && strings.HasSuffix(f, "-harness-upgrade.md") {
			t.Fatalf("upgrade note delivered: %v", r)
		}
	}
	if n := countNotes(h.mainHome, "-harness-upgrade.md"); n != 0 {
		t.Fatalf("%d upgrade notes in the inbox", n)
	}
}

func TestSharedSource(t *testing.T) {
	h := newHarness(t, done(), done(), done())
	h.start()
	h.sendOwner("hello")
	h.waitEnds(h.mainID, 1)
	link := filepath.Join(h.mainHome, "source")
	if target, err := os.Readlink(link); err != nil || target != h.cfg.Source() {
		t.Fatalf("source link %q %v", target, err)
	}
	child := h.childHome(makeChild(t, h, "c", true))
	h.drop(child, "go", "hello")
	h.waitEnds(childID("c"), 1)
	if target, err := os.Readlink(filepath.Join(child, "source")); err != nil || target != h.cfg.Source() {
		t.Fatalf("child source link %q %v", target, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("mine"), 0600); err != nil {
		t.Fatal(err)
	}
	h.sendOwner("again")
	h.waitEnds(h.mainID, 2)
	if fileText(t, link) != "mine" {
		t.Fatal("replaced agent file")
	}
}
