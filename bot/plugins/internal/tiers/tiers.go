// Package tiers is the choice of a provider's processing tier, which the agent
// makes in its options and the machine's settings can limit.
package tiers

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SEAN-7/bot/internal/proto"
)

// Policy is one tier option and what the machine's setting allows of it. The
// setting is not in describe's list: installers ask for those, and fail
// without a terminal.
type Policy struct {
	option, setting string
	known, allowed  []string // allowed is nil without the setting
}

// Service is the service_tier option, limited by the SERVICE_TIERS setting.
func Service(list string) (Policy, error) {
	return New("service_tier", "SERVICE_TIERS", list, "default", "flex", "priority", "ultrafast")
}

// New limits option to list, the comma-separated value of setting.
func New(option, setting, list string, known ...string) (Policy, error) {
	p := Policy{option: option, setting: setting, known: known}
	if list == "" {
		return p, nil
	}
	for _, v := range strings.Split(list, ",") {
		v, ok := p.parse(strings.TrimSpace(v))
		if !ok {
			return p, fmt.Errorf("%s: %q is not one of %s", setting, v, strings.Join(known, ", "))
		}
		p.allowed = append(p.allowed, v)
	}
	return p, nil
}

// parse also takes fast, OpenAI's and OpenRouter's other name for priority.
func (p Policy) parse(v any) (string, bool) {
	s, _ := v.(string)
	if s == "fast" && !slices.Contains(p.known, s) {
		s = "priority"
	}
	return s, slices.Contains(p.known, s)
}

// Option describes the option to agents, with only the values they can use.
func (p Policy) Option(description string) proto.Option {
	values := p.known
	if p.allowed != nil {
		values = p.allowed
		description += " This machine allows only these values, and uses the first if none of them is set."
	}
	o := proto.Option{Description: description}
	for _, v := range values {
		o.Values = append(o.Values, v)
	}
	return o
}

// Apply returns options with the tier to send, or none. Where the setting
// limits it, any other choice becomes the first allowed one, so that an agent
// can neither get round the limit nor stop itself with a bad value.
func (p Policy) Apply(options map[string]any) (map[string]any, error) {
	given, set := options[p.option]
	v, ok := p.parse(given)
	if p.allowed != nil {
		if !slices.Contains(p.allowed, v) {
			v = p.allowed[0]
		}
	} else if !set {
		return options, nil
	} else if !ok {
		return nil, fmt.Errorf("option %s must be one of %s, got %v", p.option, strings.Join(p.known, ", "), given)
	}
	out := map[string]any{}
	maps.Copy(out, options)
	out[p.option] = v
	return out, nil
}

// Check makes a reply from another tier an error on a machine that allows only
// flex, and says what a lack of flex capacity means. It keeps the usage, which
// the provider has charged for.
func (p Policy) Check(r proto.CompleteResponse) proto.CompleteResponse {
	onlyFlex := len(p.allowed) == 1 && p.allowed[0] == "flex"
	if r.Error == nil {
		if served := r.Usage.Tier; onlyFlex && served != "" && served != "flex" {
			return proto.CompleteResponse{Usage: r.Usage, Error: &proto.Error{Kind: proto.ErrInvalidRequest,
				Message: fmt.Sprintf("%s allows only flex, but the provider served this call at %s and may have charged for that. The run has ended.", p.setting, served)}}
		}
		return r
	}
	if strings.Contains(r.Error.Message, FlexUnavailable) {
		r.Error.Message += ". Flex has no spare capacity now; the call is retried at flex. "
		switch {
		case onlyFlex:
			r.Error.Message += p.setting + " allows only flex on this machine."
		case p.allowed != nil:
			r.Error.Message += p.option + " in config.json sets the tier from the next run; this machine allows " + strings.Join(p.allowed, ", ") + "."
		default:
			r.Error.Message += p.option + " in config.json sets the tier from the next run."
		}
	}
	return r
}

// FlexUnavailable is the error code for a lack of flex capacity. Check looks
// for it in the message.
const FlexUnavailable = "flex_unavailable"

// RetryAfter is how long the provider asks callers to wait, in milliseconds
// and at most an hour, or 0.
func RetryAfter(h http.Header) int {
	ms, err := strconv.ParseFloat(h.Get("Retry-After-Ms"), 64)
	if err != nil {
		after := h.Get("Retry-After")
		if ms, err = strconv.ParseFloat(after, 64); err == nil {
			ms *= 1000
		} else if t, err := http.ParseTime(after); err == nil {
			ms = float64(time.Until(t).Milliseconds())
		}
	}
	if !(ms > 0) { // NaN too
		return 0
	}
	return int(min(ms, 3600000))
}
