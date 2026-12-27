package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SEAN-7/bot/internal/journal"
	"github.com/SEAN-7/bot/internal/plugin"
	"github.com/SEAN-7/bot/internal/seed"
)

// The README is introduced like the laws and the owner's instructions, whatever
// the agent has made of it. One that is empty or missing has no heading.
func TestReadmeHeading(t *testing.T) {
	h := newHarness(t)
	h.start()
	readme := filepath.Join(h.mainHome, "README.md")
	for i, c := range []struct{ text, want string }{
		{"notes of my own", ReadmeHeader + "\n\nnotes of my own"},
		{" \n", ""},
		{"", ""}, // removed
	} {
		if os.WriteFile(readme, []byte(c.text), 0o644); c.text == "" {
			os.Remove(readme)
		}
		h.drop(h.mainHome, "go.md", "go")
		h.waitEnds(h.mainID, i+1)
		reqs := h.requests()
		if got := reqs[len(reqs)-1].System[1].Text; got != c.want {
			t.Fatalf("README %q was sent as %q, want %q", c.text, got, c.want)
		}
	}
}

func TestBasicRun(t *testing.T) {
	h := newHarness(t, step("echo hello", 100), done())
	h.start()
	h.drop(h.mainHome, "hi.md", "hello there")
	records := h.waitEnds(h.mainID, 1)
	if lastEnd(records) != "done" {
		t.Fatalf("end %v", records)
	}
	reqs := h.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests %d", len(reqs))
	}
	sys := reqs[0].System
	if len(sys) != 2 || sys[0].Text != SystemPrompt || sys[1].Text != ReadmeHeader+"\n\n"+seed.README {
		t.Fatalf("system %+v", sys)
	}
	if len(reqs[0].Tools) != 1 || reqs[0].Tools[0].Name != "sh" || reqs[0].Model != "replay-1" {
		t.Fatalf("request %+v", reqs[0])
	}
	want := `{"file":"inbox/processed/hi.md","from":"owner","content":"hello there"}`
	if reqs[0].Messages[0].Role != "user" || !strings.Contains(reqs[0].Messages[0].Content, want) {
		t.Fatalf("first message %q", reqs[0].Messages[0].Content)
	}
	msgs := reqs[1].Messages
	if msgs[1].Role != "assistant" || *msgs[1].Command != "echo hello" || msgs[1].CallID != "call-1" {
		t.Fatalf("assistant %+v", msgs[1])
	}
	if msgs[2].Role != "tool" || msgs[2].CallID != "call-1" || !strings.HasPrefix(msgs[2].Content, "exit status 0\nhello") {
		t.Fatalf("tool %+v", msgs[2])
	}
	if _, err := os.Stat(filepath.Join(h.mainHome, "inbox", "processed", "hi.md")); err != nil {
		t.Fatal(err)
	}
	if target, _ := os.Readlink(filepath.Join(h.mainHome, "journal")); target != h.cfg.JournalDir(h.mainID) {
		t.Fatalf("journal link %q", target)
	}
	types := map[string]bool{}
	for _, r := range records {
		types[r["type"].(string)] = true
	}
	for _, typ := range []string{"start", "inbox", "assistant", "result", "end"} {
		if !types[typ] {
			t.Errorf("journal lacks %s record", typ)
		}
	}
}

// A reply with neither text nor a command is asked for again once a run, with
// the same request, whatever came before it; a second one ends the run.
func TestEmptyReply(t *testing.T) {
	cmd, empty := step("echo ran >> ran", 100), reply("")
	for name, tc := range map[string]struct {
		steps          []string
		requests, runs int  // model calls, commands run
		silent         bool // the run ends on an empty reply
	}{
		"then an answer":               {[]string{empty, reply("hi")}, 2, 0, false},
		"twice":                        {[]string{empty, empty, reply("unasked")}, 2, 0, true},
		"blank text":                   {[]string{reply(" "), reply("hi")}, 2, 0, false},
		"after a command, then answer": {[]string{cmd, empty, cmd, reply("hi")}, 4, 2, false},
		"after a command, twice":       {[]string{cmd, empty, empty, cmd}, 3, 1, true},
		"again later in the run":       {[]string{empty, cmd, empty, cmd}, 3, 1, true},
		"deliberate silence":           {[]string{reply("Nothing to do."), cmd}, 1, 0, false},
		"commands without text":        {[]string{cmd, cmd, reply("hi")}, 3, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tc.steps...)
			h.start()
			h.drop(h.mainHome, "go.md", "go")
			if end := lastEnd(h.waitEnds(h.mainID, 1)); end != "done" {
				t.Fatalf("end %s", end)
			}
			reqs := h.requests()
			ran, _ := os.ReadFile(filepath.Join(h.mainHome, "ran"))
			if len(reqs) != tc.requests || strings.Count(string(ran), "ran") != tc.runs {
				t.Fatalf("%d requests, ran %q", len(reqs), ran)
			}
			for _, m := range reqs[len(reqs)-1].Messages {
				if m.Role == "assistant" && m.Command == nil {
					t.Fatalf("empty reply sent back to the model: %+v", m)
				}
			}
			if got := strings.Contains(h.logs.String(), "empty reply"); got != tc.silent {
				t.Fatalf("logged %v:\n%s", got, h.logs)
			}
		})
	}
}

// Nothing of an answer that was cut off is used, and the agent is told in place
// of the same request again. A model that is always cut off ends its run.
func TestCutOffAnswer(t *testing.T) {
	cut, cmd := `{"error":"cut off","error_kind":"cut_off","usage":{"output_tokens":7}}`, step("echo ran", 100)
	for name, tc := range map[string]struct {
		steps          []string
		requests, told int
		end            string
	}{
		"then smaller steps":      {[]string{cmd, cut, cmd, reply("hi")}, 4, 1, "done"},
		"three times, then again": {[]string{cut, cut, cut, cmd, cut, reply("hi")}, 6, 4, "done"},
		"always":                  {[]string{cut, cut, cut, cut, reply("unasked")}, 4, 3, "invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tc.steps...)
			h.start()
			h.drop(h.mainHome, "go.md", "go")
			records := h.waitEnds(h.mainID, 1)
			reqs, told, noted := h.requests(), 0, 0
			for _, m := range reqs[len(reqs)-1].Messages {
				if m.Role == "user" && m.Content == MsgCutOff {
					told++
				}
			}
			for _, r := range records {
				if r["type"] == "note" && r["text"] == MsgCutOff {
					noted++
				}
			}
			if end := lastEnd(records); end != tc.end || len(reqs) != tc.requests || told != tc.told || noted != told {
				t.Fatalf("end %s after %d requests, told %d, noted %d", end, len(reqs), told, noted)
			}
			if tc.end == "invalid" && !strings.Contains(h.logs.String(), "not starting: cut off") {
				t.Fatalf("ended without a word:\n%s", h.logs)
			}
		})
	}
}

func TestOutputClipping(t *testing.T) {
	h := newHarness(t, step("head -c 40000 /dev/zero | tr '\\0' a", 100), done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	records := h.waitEnds(h.mainID, 1)
	tool := h.requests()[1].Messages[2].Content
	if !strings.Contains(tool, "bytes clipped") || !strings.HasSuffix(tool, MsgOutputClipped) || len(tool) > 17000 {
		t.Fatalf("tool content len %d: %.200q", len(tool), tool)
	}
	if _, err := os.Stat(filepath.Join(h.mainHome, ".outputs")); !os.IsNotExist(err) {
		t.Fatalf("clipped output saved: %v", err)
	}
	for _, r := range records {
		if r["type"] == "result" && r["output"] != tool {
			t.Fatalf("journal output differs from what the model saw: %.100q", r["output"])
		}
	}
}

func TestCommandTimeout(t *testing.T) {
	h := newHarness(t, step("sleep 30", 100), done())
	h.cfg.CommandWait = 300 * time.Millisecond
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	if end := lastEnd(h.waitEnds(h.mainID, 1)); end != "done" {
		t.Fatalf("end %s", end)
	}
	tool := h.requests()[1].Messages[2].Content
	if !strings.HasPrefix(tool, "Command timed out after 300ms; its process group was killed. Give it a longer wait (up to 60s)") {
		t.Fatalf("tool %q", tool)
	}
}

// The model's wait replaces the default, up to the maximum, and is passed
// back to the plugin with the rest of the call.
func TestCommandWait(t *testing.T) {
	h := newHarness(t, waitStep("sleep 0.5; echo slept", 1, 100), waitStep("sleep 30", 600, 100), done())
	h.cfg.CommandWait, h.cfg.MaxCommandWait = 100*time.Millisecond, 2*time.Second
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	if end := lastEnd(h.waitEnds(h.mainID, 1)); end != "done" {
		t.Fatalf("end %s", end)
	}
	reqs := h.requests()
	if got := reqs[1].Messages[2].Content; got != "exit status 0\nslept\n" {
		t.Fatalf("waited command: %q", got)
	}
	if got := string(reqs[1].Messages[1].Wait); got != "1" {
		t.Fatalf("wait sent back to the plugin: %q", got)
	}
	if got := reqs[2].Messages[4].Content; !strings.HasPrefix(got, "Command timed out after 2s") {
		t.Fatalf("capped command: %q", got)
	}
}

func TestCommandWaitArgument(t *testing.T) {
	def, limit := 120*time.Second, 600*time.Second
	for raw, want := range map[string]time.Duration{
		``:        def,
		`30`:      30 * time.Second,
		`30.9`:    30 * time.Second,
		`0`:       time.Second,
		`-5`:      time.Second,
		`600`:     limit,
		`99999`:   limit,
		`1e308`:   limit,
		`"45"`:    def,
		`null`:    def,
		`true`:    def,
		`[60]`:    def,
		`{"s":1}`: def,
	} {
		if got := commandWait(json.RawMessage(raw), def, limit); got != want {
			t.Errorf("wait %s: got %v, want %v", raw, got, want)
		}
	}
}

func TestMidRunInboxDelivery(t *testing.T) {
	h := newHarness(t, step("sleep 0.5", 100), done())
	h.start()
	h.drop(h.mainHome, "first.md", "first")
	waitFor(t, "first request", func() bool { return len(h.requests()) >= 1 })
	h.drop(h.mainHome, "late.md", "late news")
	h.waitEnds(h.mainID, 1)
	msgs := h.requests()[1].Messages
	last := msgs[len(msgs)-1]
	if last.Role != "user" || !strings.Contains(last.Content, "late.md") || !strings.Contains(last.Content, "late news") {
		t.Fatalf("last message %+v", last)
	}
	if msgs[len(msgs)-2].Role != "tool" {
		t.Fatalf("new inbox not after tool result: %+v", msgs)
	}
}

// A blank command is none, so without text the reply is empty.
func TestWhitespaceCommandEndsRun(t *testing.T) {
	h := newHarness(t, step("   ", 100), step("   ", 100), step("echo never", 100))
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	if end := lastEnd(h.waitEnds(h.mainID, 1)); end != "done" {
		t.Fatalf("end %s", end)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(h.requests()); n != 2 {
		t.Fatalf("requests %d", n)
	}
}

// A dot-file in the inbox does not wake the agent, but the next run, woken
// by something else, collects it; a directory is never collected.
func TestDotFilesWaitForARun(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	os.WriteFile(filepath.Join(h.mainHome, "inbox", ".quiet"), []byte("later"), 0o644)
	os.MkdirAll(filepath.Join(h.mainHome, "inbox", "somedir"), 0o755)
	time.Sleep(200 * time.Millisecond)
	if n := len(h.requests()); n != 0 {
		t.Fatalf("woke on a dot-file: %d requests", n)
	}
	h.drop(h.mainHome, "x.md", "wake")
	var files []string
	for _, r := range h.waitEnds(h.mainID, 1) {
		if r["type"] == "inbox" {
			files = append(files, r["file"].(string))
			if strings.HasSuffix(r["file"].(string), ".quiet") && (r["from"] != "owner" || r["content"] != "later") {
				t.Fatalf("dot-file record %v", r)
			}
		}
	}
	if strings.Join(files, " ") != "inbox/processed/.quiet inbox/processed/x.md" {
		t.Fatalf("collected %v", files)
	}
}

// Nothing half-written is ever collected, and the inbox needs no staging
// directory of its own.
func TestInboxWritesLeaveNothingBehind(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	h.sendOwner("hello")
	records := h.waitEnds(h.mainID, 1)
	for _, r := range records {
		if r["type"] == "inbox" && (r["from"] != "owner" || strings.Contains(r["file"].(string), ".tmp")) {
			t.Fatalf("record %v", r)
		}
	}
	if _, err := os.Lstat(filepath.Join(h.cfg.Inbox("agent-1"), ".tmp")); !os.IsNotExist(err) {
		t.Fatalf("inbox/.tmp exists: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(h.cfg.Inbox("agent-1"), "processed"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left in processed: %s", e.Name())
		}
	}
	// An agent that removes processed/ gets it back with the next run.
	os.RemoveAll(filepath.Join(h.cfg.Inbox("agent-1"), "processed"))
	h.sendOwner("again")
	h.waitEnds(h.mainID, 2)
}

func TestJournalSymlinkRepaired(t *testing.T) {
	h := newHarness(t, done())
	h.start()
	os.WriteFile(filepath.Join(h.mainHome, "journal"), []byte("not a link"), 0o644)
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	if target, err := os.Readlink(filepath.Join(h.mainHome, "journal")); err != nil || target != h.cfg.JournalDir(h.mainID) {
		t.Fatalf("journal link %q %v", target, err)
	}
}

// Collecting the inbox makes inbox/processed again if the agent removed it,
// follows a link the agent put in its place to a directory, and fails
// before recording anything when it leads nowhere.
func TestInboxProcessedRecreatedOrFollowed(t *testing.T) {
	h := newHarness(t)
	main := detachedMain(t, h, &daemon{cfg: h.cfg})
	inbox := filepath.Join(h.mainHome, "inbox")
	processed := filepath.Join(inbox, "processed")
	j, err := journal.Create(t.TempDir(), time.Now(), -1)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if err := os.MkdirAll(inbox, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(inbox, "a.md"), []byte("a"), 0o644)
	if records, _, err := main.collectInbox(j, nil); err != nil || len(records) != 1 {
		t.Fatalf("removed: %v %v", records, err)
	}
	if info, err := os.Lstat(processed); err != nil || !info.IsDir() || info.Mode().Perm() != 0o750 {
		t.Fatalf("processed not made again: %v %v", info, err)
	}
	elsewhere := t.TempDir()
	os.RemoveAll(processed)
	os.Symlink(elsewhere, processed)
	os.WriteFile(filepath.Join(inbox, "b.md"), []byte("b"), 0o644)
	if records, _, err := main.collectInbox(j, nil); err != nil || len(records) != 1 {
		t.Fatalf("link: %v %v", records, err)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "b.md")); err != nil {
		t.Fatalf("link not followed: %v", err)
	}
	os.Remove(processed)
	os.WriteFile(processed, nil, 0o644)
	os.WriteFile(filepath.Join(inbox, "c.md"), []byte("c"), 0o644)
	if _, _, err := main.collectInbox(j, nil); err == nil || len(readRecords(j.Path())) != 2 {
		t.Fatalf("a file: %v, %v", readRecords(j.Path()), err)
	}
}

// A file that cannot be moved into processed/ after others were does not
// cost the model the ones that were: the run goes on with what it has, the
// failure is logged, and the file waits for the next collection.
func TestLateRenameFailureKeepsRecords(t *testing.T) {
	defer func(f func(*agent, string, string) error) { moveInbox = f }(moveInbox)
	calls := 0
	moveInbox = func(a *agent, from, to string) error {
		if calls++; calls == 2 {
			return errors.New("boom")
		}
		return a.fs.Rename(from, to)
	}
	h := newHarness(t, done(), done())
	h.start()
	h.drop(h.mainHome, "a.md", "first")
	h.drop(h.mainHome, "b.md", "second")
	records := h.waitEnds(h.mainID, 1)
	var files []string
	for _, r := range records {
		if r["type"] == "inbox" {
			files = append(files, r["file"].(string))
		}
	}
	if strings.Join(files, " ") != "inbox/processed/a.md" || lastEnd(records) != "done" {
		t.Fatalf("first run: files %v, end %q", files, lastEnd(records))
	}
	if !strings.Contains(h.logs.String(), "inbox: boom") {
		t.Fatalf("failure not logged:\n%s", h.logs)
	}
	if !h.sawRecord(`"content":"first"`) {
		t.Fatal("the model did not get the file that was moved")
	}
	records = h.waitEnds(h.mainID, 2)
	if inboxRecordFrom(records, "second") == "" {
		t.Fatalf("second run did not collect b.md: %v", records)
	}
}

func TestVanishedInboxDoesNotCallModel(t *testing.T) {
	h := newHarness(t, step("echo never", 100))
	d := &daemon{cfg: h.cfg, runner: &plugin.Runner{PluginDir: h.cfg.Plugins(), CredDir: h.cfg.Credentials(), Timeout: 10 * time.Second}}
	main := detachedMain(t, h, d)
	if err := os.MkdirAll(filepath.Join(h.mainHome, "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The loop saw a file, but it vanished before the run collected it.
	main.run(context.Background())
	if n := len(h.requests()); n != 0 {
		t.Fatalf("model called %d times with nothing to say", n)
	}
}

// The sender of a message its recipient may not read is told, once; the
// recipient gets the reason in the message's place.
func TestUnreadableMessageReported(t *testing.T) {
	skipIfRoot(t)
	h := newHarness(t, done(), done())
	h.start()
	home := h.childHome(makeChild(t, h, "c", true))
	path := filepath.Join(home, "inbox", "m.md")
	os.WriteFile(filepath.Join(home, "m"), []byte("private words"), 0)
	os.Rename(filepath.Join(home, "m"), path)
	got := h.waitEnds(childID("c"), 1)[1]
	if content := got["content"].(string); !strings.HasPrefix(content, "(could not read m.md") {
		t.Fatalf("recipient got %q", content)
	}
	want := fmt.Sprintf(MsgUnreadableFmt, "m.md", "agents/c") + "\n"
	if from := inboxRecordFrom(h.waitEnds(h.mainID, 1), want); from == "" {
		t.Fatalf("sender not told: %v", readRecords(h.runs(h.mainID)[0]))
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(h.requests()); n != 2 {
		t.Fatalf("%d requests", n)
	}
}
