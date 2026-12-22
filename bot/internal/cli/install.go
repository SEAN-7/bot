package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"github.com/SEAN-7/bot/internal/layout"
	"github.com/SEAN-7/bot/internal/plugin"
	"github.com/SEAN-7/bot/internal/proto"
)

type InstallOptions struct {
	Layout        layout.Layout
	Output        io.Writer
	ProviderGroup string // group allowed to run plugins; "" leaves ownership alone
	Prompt        func(proto.Setting) (string, error)
	Runner        *plugin.Runner
}

// Install copies a local plugin, collects its credentials and refreshes the catalogue.
func Install(ctx context.Context, name, source string, o InstallOptions) error {
	if !plugin.ValidName.MatchString(name) {
		return fmt.Errorf("invalid plugin name %q", name)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := writePlugin(o, name, data); err != nil {
		return err
	}
	d, err := o.Runner.Describe(ctx, name)
	if err != nil && len(d.Settings) == 0 {
		return fmt.Errorf("describe %s: %w", name, err)
	}
	credPath := filepath.Join(o.Layout.Credentials(), name+".env")
	existing, _ := os.ReadFile(credPath)
	creds, err := plugin.ParseEnv(existing)
	if err != nil {
		return err
	}
	for _, s := range d.Settings {
		if creds[s.Name] != "" {
			continue
		}
		value := os.Getenv(s.Name)
		if value == "" && o.Prompt != nil {
			if value, err = o.Prompt(s); err != nil {
				return err
			}
		}
		if value != "" {
			creds[s.Name] = value
		}
	}
	if err := os.MkdirAll(o.Layout.Credentials(), 0o700); err != nil {
		return err
	}
	temp := credPath + ".tmp"
	if err := os.WriteFile(temp, plugin.FormatEnv(creds), 0o600); err != nil {
		return err
	}
	if err := os.Rename(temp, credPath); err != nil {
		return err
	}
	return refreshCache(ctx, o.Layout, o.Runner, o.Output)
}

// writePlugin installs the binary root-owned, executable by the provider
// group only, replacing any previous version atomically.
func writePlugin(o InstallOptions, name string, data []byte) error {
	dir := o.Layout.Plugins()
	gid := -1
	if o.ProviderGroup != "" {
		g, err := user.LookupGroup(o.ProviderGroup)
		if err != nil {
			return err
		}
		if gid, err = strconv.Atoi(g.Gid); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	temp := filepath.Join(dir, "."+name+".tmp")
	if err := os.WriteFile(temp, data, 0o750); err != nil {
		return err
	}
	for _, p := range []string{dir, temp} {
		if gid >= 0 {
			if err := os.Chown(p, 0, gid); err != nil {
				return err
			}
		}
		if err := os.Chmod(p, 0o750); err != nil {
			return err
		}
	}
	if err := os.Rename(temp, filepath.Join(dir, name)); err != nil {
		os.Remove(temp)
		return err
	}
	return nil
}
