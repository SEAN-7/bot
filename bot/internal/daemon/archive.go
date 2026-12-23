package daemon

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// One tar file, usually gzipped, holds everything the agents have: homes,
// inboxes, journals and crontabs. It is what `agent export` writes and `agent
// import` reads.
//
// An entry named contentsName follows the entries it lists. It, not the tar
// headers, says what is restored, so a file whose end is missing is never taken
// for a whole one. A file may have several such parts. The last one has the
// agents. When a name repeats, the last entry counts.
const (
	contentsName = "contents.json"
	format       = 1
	contentsMax  = 512 << 20
)

type contents struct {
	Format  int
	Version string    `json:",omitempty"` // of the harness that made it
	Made    time.Time `json:",omitzero"`
	Zone    string    `json:",omitempty"` // that its machine's clock was set to
	Agents  []User    `json:",omitempty"`
	Files   []entry
}

// entry is a regular file if it has a Sum, a symlink if it has a Link, and
// otherwise a directory. Its first name says which tree it is in:
//
//	home/USER/...  inbox/USER/...  log/AGENT/...  cron/USER
type entry struct {
	Path raw
	Mode fs.FileMode `json:",omitempty"`
	Time int64       `json:",omitempty"`
	Size int64       `json:",omitempty"`
	Sum  string      `json:",omitempty"`
	Link raw         `json:",omitempty"`
}

// raw is a file name, which on Linux need not be valid UTF-8. A name can't
// contain NUL, so that marks one that JSON could not hold.
type raw string

func (r raw) MarshalJSON() ([]byte, error) {
	if !utf8.ValidString(string(r)) {
		return json.Marshal("\x00" + base64.StdEncoding.EncodeToString([]byte(r)))
	}
	return json.Marshal(string(r))
}

func (r *raw) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if coded, ok := strings.CutPrefix(s, "\x00"); ok {
		b, err := base64.StdEncoding.DecodeString(coded)
		*r = raw(b)
		return err
	}
	*r = raw(s)
	return nil
}

func (e entry) header() *tar.Header {
	h := &tar.Header{Name: string(e.Path), Mode: int64(e.Mode), ModTime: time.Unix(e.Time, 0), Size: e.Size, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	switch {
	case e.Link != "":
		h.Typeflag, h.Linkname = tar.TypeSymlink, string(e.Link)
	case e.Sum == "":
		h.Typeflag, h.Name = tar.TypeDir, h.Name+"/"
	}
	return h
}

var errDamaged = errors.New("this file is incomplete or damaged: download it again")

// archive is a file that has been read to its end and found whole.
type archive struct {
	contents
	files map[string]entry
	at    map[int]string // which entry of the tar has a file's bytes
}

// each calls do with every regular file in the tar, numbered.
func each(r io.Reader, do func(n int, h *tar.Header, r io.Reader) error) error {
	b := bufio.NewReaderSize(r, 1<<20)
	var unpacked io.Reader = b
	if magic, _ := b.Peek(2); bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		z, err := gzip.NewReader(b)
		if err != nil {
			return errDamaged
		}
		unpacked = z
	}
	t := tar.NewReader(unpacked)
	for n := 0; ; n++ {
		h, err := t.Next()
		if err == io.EOF {
			_, err = io.Copy(io.Discard, unpacked) // to check the last sum of the gzip
		}
		if err != nil {
			return fmt.Errorf("%w (%v)", errDamaged, err)
		}
		if h == nil {
			return nil
		}
		if h.Typeflag == tar.TypeReg {
			if err := do(n, h, t); err != nil {
				return err
			}
		}
	}
}

// readArchive checks a whole file without writing anything.
func readArchive(r io.Reader, prefix string) (*archive, error) {
	type part struct {
		n    int
		size int64
		sum  string
	}
	a := &archive{files: map[string]entry{}, at: map[int]string{}}
	from := map[string]int{}
	got := map[string]part{}
	whole := false
	err := each(r, func(n int, h *tar.Header, r io.Reader) error {
		whole = false
		if h.Name != contentsName {
			hash := sha256.New()
			size, err := io.Copy(hash, r)
			if err != nil {
				return errDamaged
			}
			got[h.Name] = part{n, size, hex.EncodeToString(hash.Sum(nil))}
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(r, contentsMax))
		if err != nil {
			return errDamaged
		}
		var made struct {
			Format  int
			Version string
		}
		if json.Unmarshal(data, &made) != nil || made.Format < 1 {
			return errDamaged
		}
		if made.Format > format {
			return fmt.Errorf("this file was made by version %q, which is newer than this one: install that version or a later one", made.Version)
		}
		var c contents
		if json.Unmarshal(data, &c) != nil {
			return errDamaged
		}
		for _, e := range c.Files {
			name := string(e.Path)
			if e.Sum != "" {
				p, ok := got[name]
				if !ok || p.size != e.Size || p.sum != e.Sum {
					return errDamaged
				}
				from[name] = p.n
			}
			a.files[name] = e
		}
		clear(got)
		a.contents, whole = c, len(c.Agents) > 0
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !whole {
		return nil, errDamaged
	}
	a.Files = nil
	for name, n := range from {
		a.at[n] = name
	}
	return a, a.check(prefix)
}

// check treats the file as something a stranger made: every name must be one
// that an export writes, in a tree of one of its agents, below a directory it
// also has.
func (a *archive) check(prefix string) error {
	if strings.ContainsFunc(a.Zone, func(r rune) bool { return r <= ' ' || r > '~' }) || len(a.Zone) > 64 {
		return errors.New("bad time zone in the file") // it goes in a note to the agents
	}
	users, ids := map[string]bool{}, map[string]string{}
	for _, u := range a.Agents {
		base := path.Base(u.ID)
		if !isAgentUser(u.Name, prefix) || !cleanName(base) || joinID(parentID(u.ID), base) != u.ID || users[u.Name] || ids[u.ID] != "" {
			return fmt.Errorf("bad agent in the file: %q", u.ID)
		}
		users[u.Name], ids[u.ID] = true, u.Name
	}
	dir := func(name string) bool {
		e, ok := a.files[name]
		return ok && e.Sum == "" && e.Link == ""
	}
	for _, u := range a.Agents {
		parent := parentID(u.ID)
		if parent != "" && (ids[parent] == "" || !dir("home/"+ids[parent]+"/agents/"+path.Base(u.ID))) || !dir("home/"+u.Name) || !dir("inbox/"+u.Name) {
			return fmt.Errorf("the file lacks part of agent %q", u.ID)
		}
	}
	for name, e := range a.files {
		p := strings.Split(name, "/")
		ok := path.Clean(name) == name && !strings.Contains(name, "\x00") && len(p) > 1 && e.Size >= 0
		if ok {
			switch p[0] {
			case "home":
				ok = users[p[1]] && (len(p) == 2 || dir(path.Dir(name)))
			case "inbox":
				ok = users[p[1]] && e.Link == "" && (len(p) == 2 || dir(path.Dir(name)))
			case "log":
				ok = ids[p[1]] != "" && e.Link == "" && (len(p) == 2 && e.Sum == "" || len(p) > 2 && dir(path.Dir(name)))
			case "cron":
				ok = len(p) == 2 && users[p[1]] && e.Sum != "" && e.Link == "" && e.Size < 1<<20
			default:
				ok = false
			}
		}
		if !ok {
			return fmt.Errorf("the file has something that no export writes: %q", name)
		}
	}
	return nil
}

func (a *archive) size() (total int64) {
	for _, e := range a.files {
		if total += e.Size + 4096; total < 0 {
			return 1<<63 - 1
		}
	}
	return total
}

func (a *archive) names() []string {
	names := make([]string, 0, len(a.files))
	for name := range a.files {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
