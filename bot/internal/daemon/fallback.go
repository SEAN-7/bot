package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/SEAN-7/bot/internal/journal"
	"github.com/SEAN-7/bot/internal/plugin"
	"github.com/SEAN-7/bot/internal/proto"
)

// lastWorking returns the settings of the agent's last successful call, from
// its journals, which it cannot change, if they differ from the rejected ones,
// are for the same provider and are still on offer. Another provider could
// charge an account, and see messages, that the agent was moved away from. Without them a bad option would end every run before
// the command that could mend it. They are used whole: dropping only the bad
// option could cost more than the agent chose to pay.
func (a *agent) lastWorking(rejected plugin.Config) (cfg plugin.Config, model proto.Model, ok bool) {
	data, err := journal.LastWorkingConfig(a.d.cfg.JournalDir(a.id))
	if err != nil {
		a.logf("last working settings: %v", err)
	}
	if data == nil {
		return cfg, model, false
	}
	if cfg, err = plugin.ParseConfig(data); err != nil || cfg.Provider != rejected.Provider || bytes.Equal(configJSON(cfg), configJSON(rejected)) {
		return cfg, model, false
	}
	providers, err := plugin.LoadProviders(a.d.cfg.ProvidersCache())
	if err == nil {
		model, err = plugin.Validate(cfg, providers)
	}
	return cfg, model, err == nil
}

// fallBack journals the change of settings and rewrites the run's first
// message for them: without images the model does not take, and with a notice
// after the inbox records, on a line of its own that no file can imitate.
func (a *agent) fallBack(j *journal.Writer, rejected, cfg plugin.Config, model proto.Model, cause error, first *proto.Message) {
	notice := fmt.Sprintf(MsgFallbackFmt, configJSON(rejected), cause.Error(), configJSON(cfg))
	images := len(first.Images)
	first.Images = slices.DeleteFunc(first.Images, func(i proto.Image) bool { return !slices.Contains(model.ImageTypes, i.MediaType) })
	if len(first.Images) < images {
		notice += MsgFallbackImages
	}
	a.logf("falling back to the last working settings: %v", cause)
	a.checkJournal(j.Record("fallback", map[string]any{"config": cfg, "text": notice}))
	first.Content += "\n" + notice
}

func configJSON(c plugin.Config) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(c)
	return bytes.TrimSpace(b.Bytes())
}
