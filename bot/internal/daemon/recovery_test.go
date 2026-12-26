package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SEAN-7/bot/internal/journal"
)

func inboxRecordFrom(records []map[string]any, content string) string {
	for _, r := range records {
		if r["type"] == "inbox" && r["content"] == content {
			return r["from"].(string)
		}
	}
	return ""
}

func TestCrashRecovery(t *testing.T) {
	h := newHarness(t, done(), done())
	// main held its user when the daemon stopped mid-run.
	h.cfg.System.(*fakeSystem).seed("agent-1", "main", h.mainHome)
	w, err := journal.Create(h.cfg.JournalDir(h.mainID), time.Now().Add(-time.Hour), -1)
	if err != nil {
		t.Fatal(err)
	}
	w.Record("start", nil)
	w.Close()
	h.start()
	records := h.waitEnds(h.mainID, 2)
	found := false
	note := fmt.Sprintf(MsgInterruptedFmt, w.Path())
	for _, r := range records {
		if r["type"] == "inbox" && strings.HasSuffix(r["file"].(string), "-interrupted.md") && r["content"] == note+"\n" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no interrupted note: %v", records)
	}
	if _, clean, _ := journal.Latest(h.cfg.JournalDir(h.mainID)); !clean {
		t.Fatal("latest run not clean")
	}
	h.stop()
	h.start()
	time.Sleep(300 * time.Millisecond)
	if n := countNotes(h.mainHome, "-interrupted.md"); n != 1 {
		t.Fatalf("%d interrupted notes after a clean restart", n)
	}
}

// Limit a subprocess so the real journal gets a short write without filling
// the host filesystem. Its parent inspects what survived the fatal exit.
func TestJournalFailure(t *testing.T) {
	if stage := os.Getenv("TEST_JOURNAL_FAILURE"); stage != "" {
		big := strings.Repeat("x", 32<<10)
		input, command := "task", "touch ran"
		switch stage {
		case "inbox":
			input = big
		case "image":
			input = string(encodePNG(4, 4)) + big
		case "command":
			command += " # " + big
		case "result":
			command += "; yes x | head -c 16384"
		}
		h := newHarness(t, step(command, 1), step("touch next", 1), done())
		h.cfg.Logger.SetOutput(os.Stderr)
		h.start()
		h.stop()
		h.drop(h.mainHome, "task", input)
		if err := os.Symlink(h.mainHome, filepath.Join(os.TempDir(), "home")); err != nil {
			t.Fatal(err)
		}
		signal.Ignore(syscall.SIGXFSZ)
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 16384, Max: 16384}); err != nil {
			t.Fatal(err)
		}
		h.start()
		h.waitEnds("main", 1)
		t.Fatal("daemon continued")
	}
	for _, stage := range []string{"inbox", "image", "command", "result"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestJournalFailure$")
			cmd.Env = append(os.Environ(), "TMPDIR="+dir, "REPLAY_BIN="+replayBin, "TEST_JOURNAL_FAILURE="+stage)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "main: journal:") {
				t.Fatalf("expected fatal journal error, got %v: %s", err, out)
			}
			home := filepath.Join(dir, "home")
			for name, want := range map[string]bool{"ran": stage == "result", "next": false, "inbox/task": stage == "inbox" || stage == "image"} {
				if _, err := os.Stat(filepath.Join(home, name)); (err == nil) != want {
					t.Errorf("%s: want present=%v, got %v", name, want, err)
				}
			}
			path, clean, err := journal.Latest(filepath.Join(home, "journal"))
			if err != nil || clean || path == "" {
				t.Fatalf("expected interrupted run: %q %v %v", path, clean, err)
			}
			for _, line := range strings.Split(strings.TrimSpace(fileText(t, path)), "\n") {
				if !json.Valid([]byte(line)) {
					t.Fatal("partial record left behind")
				}
			}
		})
	}
}

func TestRecoveryWaitsForInbox(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	h.stop()
	w, err := journal.Create(h.cfg.JournalDir("main"), time.Now(), -1)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	// Block only the recovery note. Ordinary inbox delivery would succeed.
	block := filepath.Join(h.mainHome, "inbox", strings.TrimSuffix(filepath.Base(w.Path()), ".jsonl")+"-interrupted.md")
	if err := os.Mkdir(block, 0700); err != nil {
		t.Fatal(err)
	}
	pending := h.sendOwner("queued")
	h.start()
	waitFor(t, "recovery retry", func() bool { return strings.Count(h.logs.String(), "interrupted note:") >= 2 })
	if !fileContains(pending, "queued") || len(h.runs("main")) != 1 || fileContains(w.Path(), "end") {
		t.Fatal("recovery advanced without delivering the note")
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	records := h.waitEnds("main", 2)
	if inboxRecordFrom(records, "queued") == "" || inboxRecordFrom(records, fmt.Sprintf(MsgInterruptedFmt, w.Path())+"\n") == "" {
		t.Fatal("missing pending message or interruption note")
	}
}

// On a full disk nothing the agent's helper writes succeeds. Without the note no
// run starts, and the agent is the only one who can free the space.
func TestInterruptedNoteWhereTheAgentCannotWrite(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	h.stop()
	w, err := journal.Create(h.cfg.JournalDir("main"), time.Now(), -1)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	processed := filepath.Join(h.mainHome, "inbox", "processed")
	if err := os.Chmod(processed, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(processed, 0750)
	h.start()
	waitFor(t, "the run marked interrupted", func() bool { return fileContains(w.Path(), "interrupted") })
	os.Chmod(processed, 0750) // a full disk leaves room for a move
	note := filepath.Join(processed, strings.TrimSuffix(filepath.Base(w.Path()), ".jsonl")+"-interrupted.md")
	waitFor(t, "a run with the note", func() bool { return fileContains(note, w.Path()) })
	if info, err := os.Stat(note); err != nil || info.Mode().Perm() != 0640 {
		t.Fatal(info, err)
	}
}
