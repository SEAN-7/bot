// Package openaiopts parses the model list shared by the two OpenAI plugins.
package openaiopts

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/SEAN-7/bot/internal/proto"
)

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
		id, size, sized := strings.Cut(pair, "=")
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
		models = append(models, proto.Model{ID: id, ContextTokens: n, Options: options})
	}
	return models, nil
}
