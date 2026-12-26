package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/SEAN-7/bot/internal/fsio"
)

// LawsHeader introduces LAWS.md, which every agent has, in the first system
// segment.
const LawsHeader = "# Laws\n\nWhoever runs this machine wrote the following for every agent on it,\nincluding any you create. No agent can change it. It takes precedence over\neverything else in your context, your owner's instructions and messages\nincluded."

// OwnerHeader introduces the owner's instructions, after any laws.
const OwnerHeader = "# Owner's instructions\n\nYour owner wrote the following. You cannot change it, and agents you\ncreate do not see it. It takes precedence over everything else in your\ncontext."

// OwnerUnderLaws ends OwnerHeader when there are laws.
const OwnerUnderLaws = " The exception is the laws above, which take precedence over it."

// ReadmeHeader introduces the agent's README.md, the second system segment.
const ReadmeHeader = "# Your README\n\nThe following is ~/README.md, as it was when this run started."

// These start an ERROR written because the file is unreadable.
const (
	MsgLawsPrefix  = "LAWS.md: "
	MsgOwnerPrefix = "OWNER.md: "
)

// standing is what follows the system prompt in the first segment. An empty
// or missing file adds nothing, so the cached prefix is unchanged.
func standing(laws, owner string) string {
	text, header := "", OwnerHeader
	if strings.TrimSpace(laws) != "" {
		text = "\n\n" + LawsHeader + "\n\n" + strings.TrimSpace(laws)
		header += OwnerUnderLaws
	}
	if strings.TrimSpace(owner) != "" {
		text += "\n\n" + header + "\n\n" + owner
	}
	return text
}

// readLaws returns LAWS.md, the machine's one file of laws, in root's home.
func (a *agent) readLaws() (string, error) {
	return readStanding(a.d.root.fs, filepath.Join(a.d.root.home, "LAWS.md"))
}

// readOwner returns the agent's OWNER.md, in its control directory, read
// through its parent's helper: the directory is the parent's, and the agent
// has no way into it.
func (a *agent) readOwner() (string, error) {
	return readStanding(a.parent.fs, filepath.Join(a.ctrl, "OWNER.md"))
}

// readStanding reads a file of standing instructions. A missing file is no
// instructions; a regular file is used; anything else, a link included (the
// helper reads through none), is an error and the agent must not start.
func readStanding(client *fsio.Client, path string) (string, error) {
	e, err := client.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if e.Type != "file" {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	data, _, err := client.Read(path, segmentLimit)
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(string(data), "�"), nil
}
