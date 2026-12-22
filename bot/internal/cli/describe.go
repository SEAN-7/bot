package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/SEAN-7/bot/internal/layout"
	"github.com/SEAN-7/bot/internal/plugin"
	"github.com/SEAN-7/bot/internal/proto"
)

// refreshCache describes every installed plugin and writes the world-readable
// cache the agent reads. Describe output carries no credentials.
func refreshCache(ctx context.Context, l layout.Layout, r *plugin.Runner, out io.Writer) error {
	cache := plugin.ProvidersCache{Providers: map[string]proto.DescribeResponse{}}
	names, err := r.Installed()
	if err != nil {
		return err
	}
	for _, name := range names {
		d, err := r.Describe(ctx, name)
		if err != nil {
			d = proto.DescribeResponse{Error: &proto.Error{Message: err.Error()}}
		}
		d.Settings = nil
		cache.Providers[name] = d
	}
	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(l.Lib, 0o755); err != nil {
		return err
	}
	temp := filepath.Join(l.Lib, ".providers.json.tmp")
	if err := os.WriteFile(temp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	os.Chmod(temp, 0o644)
	if err := os.Rename(temp, l.ProvidersCache()); err != nil {
		return err
	}
	if out != nil {
		_, err = fmt.Fprintf(out, "Installed. Models:\n%s\n", data)
	}
	return err
}
