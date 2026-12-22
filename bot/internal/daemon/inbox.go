package daemon

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SEAN-7/bot/internal/fsio"
)

// Notifications and journal records use the same fields. File contents
// enter the conversation only through the agent's commands.
type inboxRecord = map[string]any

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

// writeNote drops a harness message into an agent's inbox, through its helper.
func (d *daemon) writeNote(to *agent, kind, text string) error {
	return to.writeInbox(noteName(kind, time.Now()), []byte(text+"\n"))
}

// writeInbox writes name into the agent's inbox, through its helper, with
// the temporary file in inbox/processed, which is the agent's, closed to
// others, never collected and on the inbox's filesystem: a run never
// collects a file half written. An agent that removed processed/ gets it
// back.
func (a *agent) writeInbox(name string, data []byte) error {
	path, stage := filepath.Join(a.inbox, name), filepath.Join(a.inbox, "processed")
	err := a.fs.WriteStaged(path, stage, data, 0o640)
	if errors.Is(err, fs.ErrNotExist) {
		if merr := a.fs.Mkdir(stage, 0o750); merr == nil {
			err = a.fs.WriteStaged(path, stage, data, 0o640)
		}
	}
	return err
}

// pending lists the inbox files that wake the agent: regular, not
// dot-prefixed, by name.
func (a *agent) pending() ([]string, error) {
	entries, err := a.fs.List(a.inbox)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type == "file" && !strings.HasPrefix(e.Name, ".") {
			names = append(names, e.Name)
		}
	}
	sort.Strings(names)
	return names, nil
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
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

// moveInbox moves a collected inbox file into processed/; tests replace it.
var moveInbox = func(a *agent, from, to string) error { return a.fs.Rename(from, to) }

// collectInbox moves each file to processed/ and reports its metadata.
func (a *agent) collectInbox(j recorder) ([]inboxRecord, error) {
	files, err := a.deliverable()
	if err != nil || len(files) == 0 {
		return nil, err
	}
	processed := filepath.Join(a.inbox, "processed")
	// Created again if the agent removed it. One the agent replaced with a
	// link is left alone and followed, but it must lead to a directory.
	if err := a.fs.Mkdir(processed, 0o750); errors.Is(err, fs.ErrExist) {
		if _, err := a.fs.Stat(processed + "/."); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	var records []inboxRecord
	for _, e := range files {
		name := e.Name
		path := filepath.Join(a.inbox, name)
		target := name
		for i := 1; ; i++ {
			_, err := a.fs.Stat(filepath.Join(processed, target))
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return records, err
			}
			target = fmt.Sprintf("%s-%d", name, i)
		}
		// On a later failure the model still receives the files already moved.
		dest := filepath.Join(processed, target)
		if err := moveInbox(a, path, dest); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return records, err
		}
		file := "inbox/processed/" + target
		r := inboxRecord{"file": file, "from": "data", "size": e.Size}
		info, sum, err := a.fs.Digest(dest)
		if err != nil || idOf(info) != idOf(e) {
			r["error"] = "unreadable or replaced during collection"
		} else {
			r["size"], r["sha256"] = info.Size, hex.EncodeToString(sum)
			if info.Mode&0o022 == 0 {
				r["from"] = a.label(info.UID)
			}
		}
		if err := j.Record("inbox", r); err != nil {
			a.logf("journal inbox: %v", err)
		}
		records = append(records, r)
	}
	return records, nil
}

// label identifies the account that owns a file at collection time:
// "owner" for the agent's parent (root for a top-level agent), "agents/NAME"
// for its running subagent NAME, and "data" for anyone else, the agent and
// the harness's own notes included.
func (a *agent) label(uid int) string {
	if uid == a.parent.uid() {
		return "owner"
	}
	d := a.d
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.agents {
		if c.parent == a && c.uid() == uid {
			return "agents/" + filepath.Base(c.ctrl)
		}
	}
	return "data"
}
