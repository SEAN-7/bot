package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SEAN-7/bot/internal/fsio"
	"github.com/SEAN-7/bot/internal/journal"
	"github.com/SEAN-7/bot/internal/proto"
	"github.com/SEAN-7/bot/internal/shell"
)

// inboxReadLimit bounds how much of an inbox file is read: a text file is
// clipped far below it, and an image longer than it is not shown.
const inboxReadLimit = 16 << 20

type inboxRecord struct {
	File    string `json:"file"`
	From    string `json:"from"`
	Content string `json:"content"`
}

// encodeRecords renders one JSON object per line. Content is a JSON string,
// so nothing inside a file can create its own "from" field.
func encodeRecords(records []inboxRecord) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for _, r := range records {
		enc.Encode(r)
	}
	return strings.TrimRight(b.String(), "\n")
}

func noteName(kind string, now time.Time) string {
	return now.UTC().Format("20060102T150405.000000000Z") + "-" + kind + ".md"
}

// writeNote drops a harness message into an agent's inbox.
func (d *daemon) writeNote(to *agent, kind, text string) error {
	return to.writeInbox(noteName(kind, time.Now()), []byte(text+"\n"))
}

// writeInbox writes name into the agent's inbox as a file of the agent's, which
// labels it data. The daemon itself writes it, in the inboxes' own directory,
// and renames it in: on a disk that is full for the agent, root still has the
// space reserved for it, and a run never collects a file half written.
func (a *agent) writeInbox(name string, data []byte) error {
	cred, err := a.cred()
	if err != nil {
		return err // without its owner it would be root's, labelled owner
	}
	f, err := os.CreateTemp(a.d.cfg.Inboxes(), ".note-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(0o640), f.Chown(credUID(cred), a.gid()), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(a.inbox, name))
}

// pending reports whether a non-dot file wakes the agent.
func (a *agent) pending() bool {
	entries, err := a.fs.List(a.inbox)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Type == "file" && !strings.HasPrefix(e.Name, ".") {
			return true
		}
	}
	return false
}

// deliverable lists the inbox files a run collects: every regular file, a
// dot-file too, by name, with the uid that wrote each. Directories
// (processed/) are skipped.
func (a *agent) deliverable() ([]fsio.Entry, error) {
	entries, err := a.fs.List(a.inbox)
	if err != nil {
		return nil, err
	}
	var files []fsio.Entry
	for _, e := range entries {
		if e.Type == "file" {
			files = append(files, e)
		}
	}
	return files, nil
}

// moveInbox moves a collected inbox file into processed/; tests replace it.
var moveInbox = func(a *agent, from, to string) error { return a.fs.Rename(from, to) }

// collectInbox reads, journals and moves every pending file into
// inbox/processed/, returning the records to show the model and, in record
// order, the images shown with them. imageTypes is the image media types the
// model accepts.
func (a *agent) collectInbox(j *journal.Writer, imageTypes []string) ([]inboxRecord, []proto.Image, error) {
	d := a.d
	files, err := a.deliverable()
	if err != nil || len(files) == 0 {
		return nil, nil, err
	}
	processed := filepath.Join(a.inbox, "processed")
	// Created again if the agent removed it. One the agent replaced with a
	// link is left alone and followed, but it must lead to a directory.
	if err := a.fs.Mkdir(processed, 0o750); errors.Is(err, fs.ErrExist) {
		if _, err := a.fs.Stat(processed + "/."); err != nil {
			return nil, nil, err
		}
	} else if err != nil {
		return nil, nil, err
	}
	var records []inboxRecord
	var shown []proto.Image
	for _, e := range files {
		name := e.Name
		path := filepath.Join(a.inbox, name)
		data, size, err := a.fs.Read(path, inboxReadLimit)
		readable := err == nil
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			data = []byte(fmt.Sprintf("(could not read %s: %v)", name, err))
		}
		sum := sha256.Sum256(data)
		hash := hex.EncodeToString(sum[:])
		target := name
		for i := 1; ; i++ {
			if _, err := a.fs.Stat(filepath.Join(processed, target)); errors.Is(err, fs.ErrNotExist) {
				break
			}
			target = fmt.Sprintf("%s-%d", name, i)
		}
		file := "inbox/processed/" + target
		text, content, img := true, "", (*proto.Image)(nil)
		if readable {
			text, content, img = classify(data, size, filepath.Join(a.home, file), imageTypes)
		}
		if text {
			var clipped bool
			content, clipped = shell.Clip(strings.ToValidUTF8(string(data), "�"), d.cfg.InboxClip)
			if clipped || size > int64(len(data)) {
				content += "\n" + fmt.Sprintf(MsgInboxClipFmt, filepath.Join(a.home, file))
			}
		}
		var image map[string]any
		if img != nil {
			copyPath, err := j.Attach(strings.TrimPrefix(img.MediaType, "image/"), img.Data)
			a.checkJournal(err)
			image = map[string]any{"media_type": img.MediaType, "bytes": len(img.Data), "sha256": hash, "copy": copyPath}
		}
		r := inboxRecord{File: file, From: a.label(e.UID), Content: content}
		fields := map[string]any{"file": r.File, "from": r.From, "size": size, "content": r.Content}
		if image != nil {
			fields["image"] = image
		}
		// Leave the file pending if its record cannot be saved.
		a.checkJournal(j.Record("inbox", fields))
		if merr := moveInbox(a, path, filepath.Join(processed, target)); merr != nil {
			a.checkJournal(j.UndoLast())
			if len(records) == 0 {
				return nil, nil, merr
			}
			// The model gets what was moved; this file waits for the next
			// collection, and nothing is journaled for it yet.
			a.logf("inbox: %v", merr)
			return records, shown, nil
		}
		if errors.Is(err, fs.ErrPermission) {
			a.reportUnreadable(e)
		}
		records = append(records, r)
		if img != nil {
			img.File = file
			shown = append(shown, *img)
		}
	}
	return records, shown, nil
}

// label is who wrote an inbox file, by its owner uid, which the kernel set:
// "owner" for the agent's parent (root for a top-level agent), "agents/NAME"
// for its running subagent NAME, and "data" for anyone else, the agent and
// the harness's own notes included.
func (a *agent) label(uid int) string {
	switch s := a.sender(uid); s {
	case nil:
		return "data"
	case a.parent:
		return "owner"
	default:
		return "agents/" + filepath.Base(s.ctrl)
	}
}

// sender is the agent's parent or running subagent with this uid, or nil.
func (a *agent) sender(uid int) *agent {
	if uid == a.parent.uid() {
		return a.parent
	}
	d := a.d
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.agents {
		if c.parent == a && c.uid() == uid {
			return c
		}
	}
	return nil
}

// reportUnreadable tells the owner of a file whose permissions close it to
// the agent. The harness does not read it for the agent: the uid says whose
// the file is, not who put it here, and the agent can move another's private
// file into its own inbox.
func (a *agent) reportUnreadable(e fsio.Entry) {
	to := a.sender(e.UID)
	if to == nil || to == a.d.root { // root has no inbox
		a.logf("inbox: may not read %q", e.Name)
		return
	}
	name := "your owner"
	if to == a.parent {
		name = "agents/" + filepath.Base(a.ctrl)
	}
	if err := a.d.writeNote(to, "unreadable", fmt.Sprintf(MsgUnreadableFmt, e.Name, name)); err != nil {
		a.logf("notify sender: %v", err)
	}
}
