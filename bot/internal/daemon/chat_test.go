package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SEAN-7/bot/internal/chat"
)

// The bot command is tested against the daemon whose inboxes and journals it
// uses.

func reply(text string) string {
	return `{"text":"` + text + `","usage":{"input_tokens":10}}`
}

func failure(kind string) string {
	return `{"error":"provider says no","error_kind":"` + kind + `"}`
}

// bot runs the bot command as root would, with input typed on a terminal or
// piped, and returns what it printed.
func (h *harness) bot(ctx context.Context, input string, terminal bool, args ...string) (string, string, error) {
	var out, errs syncBuffer
	err := chat.Run(ctx, args, chat.Env{
		Layout: h.cfg.Layout, In: strings.NewReader(input), Terminal: terminal, Out: &out, Err: &errs,
		Poll: 5 * time.Millisecond, Patience: 300 * time.Millisecond,
	})
	return out.String(), errs.String(), err
}

func short(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestBotPrintsOnlyTheFinalReply(t *testing.T) {
	h := newHarness(t, `{"text":"Looking.","command":"echo private","usage":{"input_tokens":1}}`, reply(`Two\nthings.`))
	h.start()
	out, _, err := h.bot(short(t, time.Minute), "", false, "What's", "on today?")
	if err != nil || out != "Two\nthings.\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
	if !h.sawRecord(`"from":"owner"`, `What's on today?`) {
		t.Fatal("the agent did not get the message as its owner's")
	}
	if !h.sawRecord(`shows your closing reply`) {
		t.Fatal("the agent is not told who reads its closing reply")
	}
}

func TestBotMessageFileIsPrivate(t *testing.T) {
	h := newHarness(t, reply("hi"))
	h.start()
	if _, _, err := h.bot(short(t, time.Minute), "", false, "secret"); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(h.mainHome, "inbox", "processed", "*.md"))
	if len(files) != 1 {
		t.Fatalf("delivered files: %v", files)
	}
	if info, err := os.Stat(files[0]); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v, err %v", info.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(h.cfg.Inboxes(), ".*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// An earlier run's reply is not taken for the answer, nor is one written
// before the agent got the message.
func TestBotJoinsARunInProgress(t *testing.T) {
	h := newHarness(t, reply("old answer"), step("sleep 0.5", 1), reply("new answer"))
	h.start()
	h.sendOwner("first")
	h.waitEnds("main", 1)
	h.sendOwner("second")
	waitFor(t, "the second run's command", func() bool { return len(h.requests()) == 2 })
	out, _, err := h.bot(short(t, time.Minute), "", false, "third")
	if err != nil || out != "new answer\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
	if n := len(h.runs("main")); n != 2 {
		t.Fatalf("%d runs", n)
	}
}

func TestBotFollowsAContextReset(t *testing.T) {
	h := newHarness(t, step("true", 1), failure("context_overflow"), reply("after the reset"))
	h.start()
	out, _, err := h.bot(short(t, time.Minute), "", false, "long task")
	if err != nil || out != "after the reset\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
}

func TestBotReportsARejectedRequest(t *testing.T) {
	h := newHarness(t, failure("invalid_request"))
	h.start()
	out, _, err := h.bot(short(t, time.Minute), "", false, "hello")
	if err == nil || !strings.Contains(err.Error(), "provider says no") || out != "" {
		t.Fatalf("out %q, err %v", out, err)
	}
}

func TestBotReportsARunWithoutAReply(t *testing.T) {
	h := newHarness(t, reply(""))
	h.start()
	out, errs, err := h.bot(short(t, time.Minute), "", false, "hello")
	if err != nil || out != "" || !strings.Contains(errs, "without a reply") {
		t.Fatalf("out %q, stderr %q, err %v", out, errs, err)
	}
}

// An agent that cannot start says why while bot waits.
func TestBotShowsERRORWhileWaiting(t *testing.T) {
	h := newHarness(t)
	h.start()
	os.WriteFile(filepath.Join(h.mainHome, "config.json"), []byte(`{"provider":"gone","model":"m"}`), 0o644)
	_, errs, err := h.bot(short(t, 2*time.Second), "", false, "hello")
	if err == nil || strings.Count(errs, "config.json: ") != 1 {
		t.Fatalf("stderr %q, err %v", errs, err)
	}
}

func TestBotSaysWhenNothingPicksUpTheMessage(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.stop()
	_, errs, err := h.bot(short(t, time.Second), "", false, "hello")
	if err == nil || strings.Count(errs, "systemctl status agent") != 1 {
		t.Fatalf("stderr %q, err %v", errs, err)
	}
}

func TestBotToAnotherAgent(t *testing.T) {
	h := newHarness(t, reply("from research"))
	h.start()
	h.childHome(topLevel(t, h, "research"))
	out, _, err := h.bot(short(t, time.Minute), "", false, "-to", "research", "hello")
	if err != nil || out != "from research\n" || len(h.runs("research")) != 1 {
		t.Fatalf("out %q, err %v", out, err)
	}
}

func TestBotUnknownAgent(t *testing.T) {
	h := newHarness(t)
	h.start()
	for _, name := range []string{"nobody", "../agents/main", ""} {
		if _, _, err := h.bot(short(t, 5*time.Second), "", false, "-to", name, "hello"); err == nil || !strings.Contains(err.Error(), "no agent") {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestBotChat(t *testing.T) {
	h := newHarness(t, reply("one"), reply("two"))
	h.start()
	out, _, err := h.bot(short(t, time.Minute), "first\n\n  \nsecond\n", true)
	if err != nil || strings.Index(out, "one\n") < 0 || strings.Index(out, "two\n") < strings.Index(out, "one\n") {
		t.Fatalf("out %q, err %v", out, err)
	}
	if n := len(h.runs("main")); n != 2 {
		t.Fatalf("%d runs: blank lines must not be sent", n)
	}
}

// Piped input is one message, however many lines it has.
func TestBotPipedMessage(t *testing.T) {
	h := newHarness(t, reply("read it"))
	h.start()
	out, _, err := h.bot(short(t, time.Minute), "line one\nline two\n", false)
	if err != nil || out != "read it\n" || !h.sawRecord(`line one\nline two`) {
		t.Fatalf("out %q, err %v", out, err)
	}
	if _, _, err := h.bot(short(t, time.Second), " \n", false); err == nil || !strings.Contains(err.Error(), "empty message") {
		t.Fatalf("empty input: %v", err)
	}
}

// A reply cannot drive the owner's terminal.
func TestBotStripsControlCharacters(t *testing.T) {
	h := newHarness(t, reply(`a\u001b]0;x\u0007\tb\r\u009bc`))
	h.start()
	out, _, err := h.bot(short(t, time.Minute), "", false, "hello")
	if err != nil || out != "a]0;x\tbc\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
}

// Becoming root comes before anything that needs it, and help does not.
func TestBotBecomesRoot(t *testing.T) {
	h := newHarness(t)
	refused := errors.New("no sudo")
	var out syncBuffer
	e := chat.Env{Layout: h.cfg.Layout, Out: &out, BecomeRoot: func() error { return refused }}
	if err := chat.Run(context.Background(), []string{"--help"}, e); err != nil || !strings.Contains(out.String(), "bot [-to NAME] [MESSAGE]") {
		t.Fatalf("help: out %q, err %v", out.String(), err)
	}
	if err := chat.Run(context.Background(), []string{"hello"}, e); err != refused {
		t.Fatalf("message: %v", err)
	}
}

// The agent can read what root sent it as its owner's, and cannot have root
// write elsewhere by changing its home's inbox link.
func TestPrivilegeBot(t *testing.T) {
	h, mainUser := rootHarness(t, reply("hi"))
	h.start()
	trap := filepath.Join(h.root, "trap")
	os.Mkdir(trap, 0o755)
	link := filepath.Join(h.mainHome, "inbox")
	uid, gid := lookupIDs(t, mainUser)
	os.Remove(link)
	os.Symlink(trap, link)
	os.Lchown(link, uid, gid)
	out, _, err := h.bot(short(t, time.Minute), "", false, "hello")
	if err != nil || out != "hi\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
	if !h.sawRecord(`"from":"owner"`, "hello") {
		t.Fatal("not labelled the owner's")
	}
	if entries, _ := os.ReadDir(trap); len(entries) != 0 {
		t.Fatalf("root wrote through the agent's link: %v", entries)
	}
}
