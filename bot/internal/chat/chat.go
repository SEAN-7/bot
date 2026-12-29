// Package chat is the bot command, with which the human talks to a
// top-level agent. It does nothing root could not do by hand: it writes a
// file into the agent's inbox and reads the reply from its journal. The
// daemon does not know about it.
package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/SEAN-7/bot/internal/journal"
	"github.com/SEAN-7/bot/internal/layout"
)

const Usage = `Usage: bot [-to NAME] [MESSAGE]

Sends MESSAGE to your agent, waits and prints its reply. Without MESSAGE it
opens a chat (Ctrl-D ends it), or sends what is piped to it.

  -to NAME    talk to your agent NAME instead of main

Ctrl-C stops waiting; the agent still gets the message and carries on.
`

type Env struct {
	Layout   layout.Layout
	In       io.Reader
	Terminal bool // In is a terminal
	Out, Err io.Writer
	Poll     time.Duration // between looks at the journal
	Patience time.Duration // before saying why there is no reply yet

	BecomeRoot func() error // nil when already root
}

func Run(ctx context.Context, args []string, e Env) error {
	flags := flag.NewFlagSet("bot", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	name := flags.String("to", "main", "")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		io.WriteString(e.Out, Usage)
		return nil
	} else if err != nil {
		return fmt.Errorf("%w\n%s", err, Usage)
	}
	if e.BecomeRoot != nil {
		if err := e.BecomeRoot(); err != nil {
			return err
		}
	}
	a, err := e.find(ctx, *name)
	if err != nil {
		return err
	}
	text := strings.Join(flags.Args(), " ")
	if flags.NArg() == 0 && e.Terminal {
		return a.chat(ctx)
	}
	if flags.NArg() == 0 {
		data, err := io.ReadAll(e.In)
		if err != nil {
			return err
		}
		text = string(data)
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("empty message")
	}
	return a.ask(ctx, text)
}

type agent struct {
	Env
	name, ctrl, inbox, journal string
}

// find waits for an agent that was only just created to be admitted.
func (e Env) find(ctx context.Context, name string) (*agent, error) {
	ctrl := filepath.Join(e.Layout.RootHome(), "agents", name)
	info, err := os.Lstat(ctrl)
	if name == "" || name != filepath.Base(name) || name[0] == '.' || errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil, fmt.Errorf("no agent %q in %s", name, filepath.Dir(ctrl))
	} else if err != nil {
		return nil, err
	}
	a := &agent{Env: e, name: name, ctrl: ctrl, journal: e.Layout.JournalDir(name)}
	for deadline := time.Now().Add(e.Patience); ; {
		if home, err := os.Readlink(filepath.Join(ctrl, "home")); err == nil {
			// Not through the home's own inbox link, which is the agent's
			// to change: root must not write where it leads.
			a.inbox = e.Layout.Inbox(filepath.Base(home))
			return a, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s has not started. %s", name, a.trouble())
		}
		if err := a.sleep(ctx); err != nil {
			return nil, err
		}
	}
}

func (a *agent) sleep(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(a.Poll):
		return nil
	}
}

// trouble is what the agent's ERROR holds, or where else to look.
func (a *agent) trouble() string {
	if data, _ := os.ReadFile(filepath.Join(a.ctrl, "ERROR")); len(data) > 0 {
		return clean(strings.TrimSpace(string(data)))
	}
	return "It may be busy; check that it is running with: systemctl status agent"
}

func (a *agent) chat(ctx context.Context) error {
	fmt.Fprintf(a.Out, "Chatting with %s. Ctrl-D ends the chat.\n", a.name)
	in := bufio.NewReader(a.In)
	for {
		fmt.Fprint(a.Out, "\n> ")
		line, err := in.ReadString('\n')
		if strings.TrimSpace(line) != "" {
			if err := a.ask(ctx, line); err != nil {
				if ctx.Err() != nil {
					return err
				}
				fmt.Fprintln(a.Err, "bot:", err)
			}
		}
		if err == io.EOF {
			fmt.Fprintln(a.Out)
			return nil
		} else if err != nil {
			return err
		}
	}
}

// ask sends text and prints the reply that ends the run it was read in.
func (a *agent) ask(ctx context.Context, text string) error {
	t := &tail{dir: a.journal}
	if err := t.skipToEnd(); err != nil {
		return err
	}
	file, err := a.send(text)
	if err != nil {
		return err
	}
	a.status("Working...")
	defer a.status("")
	reply, read, told := "", false, ""
	for patience := time.Now().Add(a.Patience); ; {
		records, err := t.next()
		if err != nil {
			return err
		}
		for _, r := range records {
			switch {
			case r.Type == "inbox" && r.File == "inbox/processed/"+file:
				read = true
			case !read:
			case r.Type == "assistant" && r.Command == nil:
				reply = clean(strings.TrimSpace(r.Text))
			case r.Type == "end" && r.Reason == "done":
				a.status("")
				if reply == "" {
					fmt.Fprintf(a.Err, "%s finished without a reply.\n", a.name)
					return nil
				}
				_, err := fmt.Fprintln(a.Out, reply)
				return err
			case r.Type == "end" && r.Reason != "context" && r.Reason != "interrupted":
				// After those two a new run carries on.
				return fmt.Errorf("%s stopped (%s). %s", a.name, r.Reason, a.trouble())
			}
		}
		if time.Now().After(patience) {
			_, err := os.Stat(filepath.Join(a.ctrl, "ERROR"))
			if text := a.trouble(); text != told && (err == nil || !read) {
				a.status("")
				fmt.Fprintf(a.Err, "Still waiting for %s. %s\n", a.name, text)
				told = text
			}
		}
		if err := a.sleep(ctx); err != nil {
			return err
		}
	}
}

// status replaces the terminal's current line on stderr.
func (a *agent) status(text string) {
	if a.Terminal {
		fmt.Fprint(a.Err, "\r\033[K"+text)
	}
}

// send puts text in the agent's inbox and returns the file's name. It is
// written beside the inboxes, where only root can, then moved in whole.
func (a *agent) send(text string) (string, error) {
	inbox, err := os.Stat(a.inbox)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(a.Layout.Inboxes(), ".bot-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = io.WriteString(f, strings.TrimRight(text, "\n")+"\n\n[sent with the bot command, which shows your closing reply]\n")
	if err == nil {
		err = f.Chown(-1, int(inbox.Sys().(*syscall.Stat_t).Gid))
	}
	if err == nil {
		err = f.Chmod(0o640)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	name := time.Now().UTC().Format("20060102T150405.000000000Z") + ".md"
	return name, os.Rename(f.Name(), filepath.Join(a.inbox, name))
}

// clean drops control characters, so a reply cannot drive the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

type record struct {
	Type, File, Text, Reason string
	Command                  *string
}

// tail reads an agent's journal as it grows, from run to run.
type tail struct {
	dir, run string
	offset   int64
}

// runs lists the run files from the current one on; names sort in run order.
func (t *tail) runs() ([]string, error) {
	entries, err := os.ReadDir(t.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if journal.IsRun(e.Name()) && e.Name() >= t.run {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

func (t *tail) skipToEnd() error {
	names, err := t.runs()
	if err != nil || len(names) == 0 {
		return err
	}
	t.run = names[len(names)-1]
	info, err := os.Stat(filepath.Join(t.dir, t.run))
	if err == nil {
		t.offset = info.Size()
	}
	return err
}

// next returns the complete records written since the last call.
func (t *tail) next() ([]record, error) {
	// Listed first: a run listed before a newer one is no longer written.
	names, err := t.runs()
	if err != nil {
		return nil, err
	}
	var records []record
	for _, name := range names {
		if name != t.run {
			t.run, t.offset = name, 0
		}
		data, err := readFrom(filepath.Join(t.dir, name), t.offset)
		if err != nil {
			return nil, err
		}
		data = data[:bytes.LastIndexByte(data, '\n')+1]
		t.offset += int64(len(data))
		for line := range bytes.Lines(data) {
			var r record
			if json.Unmarshal(line, &r) == nil {
				records = append(records, r)
			}
		}
	}
	return records, nil
}

func readFrom(path string, offset int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}
