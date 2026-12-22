package daemon

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/SEAN-7/bot/internal/fsio"
)

// A trusted offline inventory, never a second registry for the running daemon.
type inventory struct {
	Volume   string
	Accounts []account
}
type account struct {
	User
	UID, GID uint32
}

func (c Config) guard() string   { return filepath.Join(c.Lib, "restore") }
func (c Config) roots() []string { return []string{filepath.Join(c.Etc, "agents"), c.Inboxes(), c.Log} }

func (c Config) accounts() ([]account, error) {
	users, err := c.System.Users(c.UserPrefix)
	if err != nil {
		return nil, err
	}
	var list []account
	for _, u := range users {
		info, err := user.Lookup(u.Name)
		if err != nil {
			return nil, err
		}
		g, err := user.LookupGroup(u.Name)
		if err != nil {
			return nil, err
		}
		cred, err := c.LookupUser(u.Name)
		if err != nil {
			return nil, err
		}
		if info.HomeDir != c.Home(u.Name) || info.Gid != g.Gid {
			return nil, fmt.Errorf("unexpected home or group for %s", u.Name)
		}
		list = append(list, account{u, cred.Uid, cred.Gid})
	}
	return list, nil
}

// A staged image has a pending guard. After restore, check the mounted
// roots and current passwd mappings before sweep can reclaim any user.
func (c Config) checkRestore() error {
	data, err := os.ReadFile(c.guard())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	list, err := c.accounts()
	if err != nil {
		return err
	}
	if err := c.checkVolume(string(data)); err != nil {
		return err
	}
	return c.checkTree(list)
}

func (c Config) checkVolume(volume string) error {
	if volume == "" || volume == "pending" {
		return errors.New("restore required before startup")
	}
	for _, dir := range c.roots() {
		b, err := os.ReadFile(filepath.Join(dir, ".agent-volume"))
		if err != nil {
			return err
		}
		if string(b) != volume {
			return fmt.Errorf("wrong volume at %s", dir)
		}
	}
	return nil
}

func (c Config) checkTree(list []account) error {
	if len(list) == 0 {
		return errors.New("no agent accounts")
	}
	ids := map[string]bool{}
	names := map[string]bool{}
	uids, gids := map[uint32]bool{}, map[uint32]bool{}
	for _, a := range list {
		base := filepath.Base(a.ID)
		if !isAgentUser(a.Name, c.UserPrefix) || !cleanName(base) || joinID(parentID(a.ID), base) != a.ID ||
			strings.HasPrefix(a.ID, removedMark) ||
			a.UID < 1000 || a.UID > 60000 || a.GID < 1000 || a.GID > 60000 ||
			ids[a.ID] || names[a.Name] || uids[a.UID] || gids[a.GID] {
			return fmt.Errorf("invalid or duplicate identity: %+v", a)
		}
		ids[a.ID], names[a.Name], uids[a.UID], gids[a.GID] = true, true, true, true
	}
	for _, dir := range []string{c.Homes, c.Inboxes()} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if isAgentUser(e.Name(), c.UserPrefix) && !names[e.Name()] {
				return fmt.Errorf("no identity for %s/%s", dir, e.Name())
			}
		}
	}
	// Validate every parent before constructing any journal paths.
	children := map[string][]string{}
	for _, a := range list {
		p := parentID(a.ID)
		if p != "" && !ids[p] {
			return fmt.Errorf("missing parent of %q", a.ID)
		}
		children[p] = append(children[p], filepath.Base(a.ID))
	}
	for _, a := range append(list, account{}) { // empty account represents root
		if err := c.checkAccount(a, children[a.ID]); err != nil {
			return err
		}
	}
	return nil
}

// Only inspect descendants of a user-owned directory as that user, even
// before its account exists. No supplementary group access is needed.
func (c Config) checkAccount(a account, children []string) error {
	home := c.RootHome()
	var cred *syscall.Credential
	if a.Name != "" {
		home = c.Home(a.Name)
		cred = &syscall.Credential{Uid: a.UID, Gid: a.GID}
		for _, dir := range []string{home, c.Inbox(a.Name), c.JournalDir(a.ID)} {
			info, err := os.Lstat(dir)
			if err != nil {
				return err
			}
			st := info.Sys().(*syscall.Stat_t)
			uid := a.UID
			if dir == c.JournalDir(a.ID) {
				uid = 0
			}
			if !info.IsDir() || st.Uid != uid || st.Gid != a.GID {
				return fmt.Errorf("wrong type or ownership: %s", dir)
			}
		}
	}
	f, err := fsio.Start(c.Self, cred)
	if err != nil {
		return err
	}
	defer f.Close()
	paths := []string{filepath.Join(home, "agents")}
	for _, child := range children {
		paths = append(paths, filepath.Join(home, "agents", child))
	}
	if a.Name != "" {
		paths = append(paths, filepath.Join(c.Inbox(a.Name), "processed"))
		if e, err := f.Stat(filepath.Join(home, "config.json")); err != nil || e.Type != "file" || e.UID != int(a.UID) {
			return fmt.Errorf("missing or invalid config for %s", a.Name)
		}
	}
	for _, path := range paths {
		e, err := f.Stat(path)
		if err != nil {
			return err
		}
		if e.Type != "dir" || e.UID != int(a.UID) {
			return fmt.Errorf("wrong type or ownership: %s", path)
		}
	}
	return nil
}

// ExportIdentities stamps the state roots before the operator snapshots them.
func (c Config) ExportIdentities(w io.Writer) error {
	list, err := c.accounts()
	if err != nil {
		return err
	}
	if err := c.checkTree(list); err != nil {
		return err
	}
	// Preserve the volume ID when re-exporting an already guarded VM.
	b, err := os.ReadFile(c.guard())
	if errors.Is(err, os.ErrNotExist) {
		b = []byte(rand.Text())
		for _, dir := range c.roots() {
			if err := os.WriteFile(filepath.Join(dir, ".agent-volume"), b, 0600); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	} else if err := c.checkVolume(string(b)); err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(inventory{string(b), list})
}

// RestoreIdentities accepts a trusted export on a clean, stopped image.
// Any error leaves the pending guard in place, even after partial user creation.
func (c Config) RestoreIdentities(r io.Reader) error {
	if b, err := os.ReadFile(c.guard()); err != nil || string(b) != "pending" {
		return errors.New("restore requires a staged image")
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var inv inventory
	if err := json.Unmarshal(data, &inv); err != nil {
		return err
	}
	if err := c.checkVolume(inv.Volume); err != nil {
		return err
	}
	users, err := c.System.Users(c.UserPrefix)
	if err != nil {
		return err
	}
	if len(users) != 0 {
		return errors.New("restore requires a clean image without agent accounts")
	}
	slices.SortFunc(inv.Accounts, func(a, b account) int { return strings.Compare(a.Name, b.Name) })
	for _, a := range inv.Accounts {
		if _, err := user.Lookup(a.Name); !errors.As(err, new(user.UnknownUserError)) {
			return fmt.Errorf("user name unavailable: %s", a.Name)
		}
		if _, err := user.LookupGroup(a.Name); !errors.As(err, new(user.UnknownGroupError)) {
			return fmt.Errorf("group name unavailable: %s", a.Name)
		}
		if _, err := user.LookupId(fmt.Sprint(a.UID)); !errors.As(err, new(user.UnknownUserIdError)) {
			return fmt.Errorf("UID unavailable: %d", a.UID)
		}
		if _, err := user.LookupGroupId(fmt.Sprint(a.GID)); !errors.As(err, new(user.UnknownGroupIdError)) {
			return fmt.Errorf("GID unavailable: %d", a.GID)
		}
	}
	if err := c.checkTree(inv.Accounts); err != nil {
		return err
	}
	for _, a := range inv.Accounts {
		if err := c.System.RestoreUser(a, c.Home(a.Name)); err != nil {
			return err
		}
	}
	got, err := c.accounts()
	if err != nil {
		return err
	}
	if !slices.Equal(got, inv.Accounts) {
		return errors.New("restored accounts differ from inventory")
	}
	if err := os.WriteFile(c.guard()+".tmp", []byte(inv.Volume), 0600); err != nil {
		return err
	}
	return os.Rename(c.guard()+".tmp", c.guard())
}
