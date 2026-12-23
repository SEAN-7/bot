// Package openaiopts holds what the two OpenAI plugins share: the model list
// and image input.
package openaiopts

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/SEAN-7/bot/internal/proto"
)

// Models parses id[=context_tokens][+images], separated by commas. Servers do
// not report what a model accepts, so image input is only what the list says.
func Models(s string, options map[string]proto.Option) ([]proto.Model, error) {
	models := []proto.Model{}
	if strings.TrimSpace(s) == "" {
		return models, nil
	}
	seen := map[string]bool{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		entry, seesImages := strings.CutSuffix(pair, "+images")
		id, size, sized := strings.Cut(entry, "=")
		id, size = strings.TrimSpace(id), strings.TrimSpace(size)
		if id == "" {
			return nil, fmt.Errorf("OPENAI_MODELS: %q has no model id", pair)
		}
		n := 0
		if sized {
			var err error
			if n, err = strconv.Atoi(size); err != nil || n <= 0 {
				return nil, fmt.Errorf("OPENAI_MODELS: context_tokens for %q must be a positive integer, got %q", id, size)
			}
		}
		if seen[id] {
			return nil, fmt.Errorf("OPENAI_MODELS: model %q listed twice", id)
		}
		seen[id] = true
		m := proto.Model{ID: id, ContextTokens: n, Options: options}
		if seesImages {
			m.ImageTypes = imageTypes
		}
		models = append(models, m)
	}
	return models, nil
}
