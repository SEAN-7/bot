package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A model accepting PNGs still gets only a notification. Hash the full
// file including the bytes past the old 16 MiB inbox read limit.
func TestNotificationOnly(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	body := "\x89PNG\r\n\x1a\n" + strings.Repeat("z", 16<<20) + "private trailer"
	name := "photo.png"
	h.drop(h.mainHome, name, body)
	records := h.waitEnds(h.mainID, 1)
	msg := h.requests()[0].Messages[0]
	var n map[string]any
	if len(msg.Images) > 0 || json.Unmarshal([]byte(msg.Content), &n) != nil || len(n) != 4 || n["sha256"] != digest(body) || n["size"] != float64(len(body)) || n["file"] != "inbox/processed/photo.png" || n["from"] != "owner" {
		t.Fatalf("unexpected notification (%d bytes, %d images)", len(msg.Content), len(msg.Images))
	}
	j := records[1]
	for k, v := range n {
		if j[k] != v {
			t.Fatalf("journal %s differs from notification", k)
		}
	}
	if len(j) != len(n)+2 {
		t.Fatal("unexpected journal fields")
	}
	if files, _ := os.ReadDir(h.cfg.JournalDir(h.mainID)); len(files) != 1 {
		t.Fatalf("unexpected journal attachments: %v", files)
	}
	if got := fileText(t, filepath.Join(h.mainHome, n["file"].(string))); got != body {
		t.Fatal("processed file differs")
	}
}

func TestNotificationReadAndReplace(t *testing.T) {
	h := newHarness(t, step("cat inbox/processed/name", 10), done())
	h.start()
	h.drop(h.mainHome, "name", "ORANGE")
	records := h.waitEnds(h.mainID, 1)
	if fileContains(h.runs(h.mainID)[0], `"content":"ORANGE"`) || strings.Contains(h.requests()[0].Messages[0].Content, "ORANGE") {
		t.Fatal("body in notification")
	}
	if !strings.Contains(h.requests()[1].Messages[2].Content, "ORANGE") || !strings.Contains(records[3]["output"].(string), "ORANGE") {
		t.Fatal("read missing from tool result")
	}
	path := filepath.Join(h.mainHome, "inbox", "processed", "name")
	if err := os.WriteFile(path, []byte("PURPLE"), 0644); err != nil {
		t.Fatal(err)
	}
	got := readRecords(h.runs(h.mainID)[0])[1]["sha256"]
	if got != digest("ORANGE") || got == digest(fileText(t, path)) {
		t.Fatal("replacement not detectable")
	}
}

func TestUntrustedNotifications(t *testing.T) {
	skipIfRoot(t)
	h := newHarness(t, done())
	h.start()
	for name, mode := range map[string]os.FileMode{".closed": 0, ".shared": 0664} {
		path := filepath.Join(h.mainHome, "inbox", name)
		if err := os.WriteFile(path, []byte("secret"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	h.drop(h.mainHome, "wake", "")
	records := h.waitEnds(h.mainID, 1)
	closed, shared := records[1], records[2]
	if closed["from"] != "data" || closed["error"] == nil || closed["sha256"] != nil || shared["from"] != "data" || shared["sha256"] != digest("secret") {
		t.Fatalf("labels: %v %v", closed, shared)
	}
	if records[3]["sha256"] != digest("") || fileContains(h.reqLog, "secret") || fileContains(h.runs(h.mainID)[0], "secret") {
		t.Fatal("empty digest missing or private contents exposed")
	}
}

func TestReplacementDuringCollection(t *testing.T) {
	h := newHarness(t)
	a := detachedMain(t, h, &daemon{cfg: h.cfg})
	old := moveInbox
	defer func() { moveInbox = old }()
	moveInbox = func(a *agent, from, to string) error {
		if err := a.fs.Write(from, []byte("replacement"), 0644); err != nil {
			return err
		}
		return old(a, from, to)
	}
	h.drop(h.mainHome, "task", "original")
	var count int
	records, err := a.collectInbox(countRecorder{&count})
	if err != nil || len(records) != 1 || records[0]["from"] != "data" || records[0]["sha256"] != nil || records[0]["error"] == nil {
		t.Fatalf("unexpected notice: %v, %v", records, err)
	}
}

func TestBinaryToolResult(t *testing.T) {
	h := newHarness(t, step("cat inbox/processed/name; echo warning >&2", 10), done())
	h.start()
	body := "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 24000)
	h.drop(h.mainHome, "name", body)
	records := h.waitEnds(h.mainID, 1)
	tool := h.requests()[1].Messages[2]
	path, ok := records[3]["stdout"].(string)
	if !ok || fileText(t, path) != body || string(tool.Stdout) != body || !strings.Contains(tool.Content, "warning") || !strings.Contains(tool.Content, path) || tool.Content != records[3]["output"] {
		t.Fatalf("binary output mismatch: %q (%d bytes)", tool.Content, len(tool.Stdout))
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0640 {
		t.Fatalf("journal copy: %v %v", fi, err)
	}
}
