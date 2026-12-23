package tiers

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SEAN-7/bot/internal/proto"
)

func policy(t *testing.T, list string) Policy {
	t.Helper()
	p, err := Service(list)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestApply(t *testing.T) {
	for _, tc := range []struct {
		allowed string
		chosen  any // nil: not in the options
		want    any // nil: not sent
		err     string
	}{
		{"", nil, nil, ""},
		{"", "flex", "flex", ""},
		{"", "fast", "priority", ""},
		{"", "cheap", nil, "default, flex, priority, ultrafast"},
		{"", 3.0, nil, "default, flex, priority, ultrafast"},
		{"flex", nil, "flex", ""},
		{"flex", "priority", "flex", ""},
		{"flex", 3.0, "flex", ""},
		{"flex", "nonsense", "flex", ""},
		{"default, flex", nil, "default", ""},
		{"default, flex", "flex", "flex", ""},
		{"default,fast", "priority", "priority", ""},
		{"default,priority", "fast", "priority", ""},
	} {
		in := map[string]any{"reasoning_effort": "low"}
		if tc.chosen != nil {
			in["service_tier"] = tc.chosen
		}
		out, err := policy(t, tc.allowed).Apply(in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%+v: error %v", tc, err)
			}
			continue
		}
		if err != nil || out["service_tier"] != tc.want || out["reasoning_effort"] != "low" || in["service_tier"] != tc.chosen {
			t.Errorf("%+v: %v %v, options now %v", tc, out, err, in)
		}
	}
	if out, err := policy(t, "flex").Apply(nil); err != nil || out["service_tier"] != "flex" {
		t.Errorf("no options: %v %v", out, err)
	}
}

func TestInvalidList(t *testing.T) {
	for _, list := range []string{"cheap", "flex,cheap", "flex,", ",", `"flex"`} {
		if _, err := Service(list); err == nil || !strings.Contains(err.Error(), "SERVICE_TIERS") || !strings.Contains(err.Error(), "ultrafast") {
			t.Errorf("%q: %v", list, err)
		}
	}
}

func TestOptionListsOnlyAllowed(t *testing.T) {
	if got := policy(t, "").Option("").Values; len(got) != 4 {
		t.Errorf("unset: %v", got)
	}
	if got := policy(t, "flex,default").Option("").Values; !reflect.DeepEqual(got, []any{"flex", "default"}) {
		t.Errorf("set: %v", got)
	}
}

// Locked to flex, a reply served at another tier is an error that ends the
// run, and what the call used is kept.
func TestCheckServed(t *testing.T) {
	for _, tc := range []struct {
		allowed, served string
		ends            bool
	}{
		{"flex", "default", true}, {"flex", "priority", true}, {"flex", "flex", false}, {"flex", "", false},
		{"", "default", false}, {"flex,default", "default", false}, {"priority", "default", false},
	} {
		command := "ls"
		r := policy(t, tc.allowed).Check(proto.CompleteResponse{Text: "hi", Command: &command, Usage: proto.Usage{OutputTokens: 9, Tier: tc.served}})
		if r.Usage.OutputTokens != 9 || r.Usage.Tier != tc.served {
			t.Errorf("%+v: usage %+v", tc, r.Usage)
		}
		if !tc.ends {
			if r.Error != nil || r.Command == nil {
				t.Errorf("%+v: %+v", tc, r.Error)
			}
			continue
		}
		if r.Command != nil || r.Error == nil || r.Error.Kind != proto.ErrInvalidRequest || !strings.Contains(r.Error.Message, tc.served) || !strings.Contains(r.Error.Message, "only flex") {
			t.Errorf("%+v: %+v", tc, r.Error)
		}
	}
}

func TestFlexUnavailable(t *testing.T) {
	for allowed, want := range map[string]string{
		"":             "service_tier in config.json",
		"flex":         "SERVICE_TIERS allows only flex",
		"flex,default": "flex, default",
	} {
		r := policy(t, allowed).Check(proto.CompleteResponse{Error: &proto.Error{Message: "HTTP 429: busy (flex_unavailable)", RetryAfterMS: 5}})
		if m := r.Error.Message; r.Error.Kind != "" || r.Error.RetryAfterMS != 5 || !strings.Contains(m, "no spare capacity") || !strings.Contains(m, want) {
			t.Errorf("%q: %+v", allowed, r.Error)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	h := func(kv ...string) http.Header {
		out := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			out.Set(kv[i], kv[i+1])
		}
		return out
	}
	for _, tc := range []struct {
		h    http.Header
		want int
	}{
		{h(), 0}, {h("Retry-After", "7"), 7000}, {h("Retry-After-Ms", "250", "Retry-After", "7"), 250},
		{h("Retry-After-Ms", "x", "Retry-After", "7"), 7000}, {h("Retry-After", "-3"), 0}, {h("Retry-After", "NaN"), 0},
		{h("Retry-After", "soon"), 0}, {h("Retry-After", "1e300"), 3600000},
		{h("Retry-After", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)), 0},
	} {
		if got := RetryAfter(tc.h); got != tc.want {
			t.Errorf("%v: %d, want %d", tc.h, got, tc.want)
		}
	}
	if got := RetryAfter(h("Retry-After", time.Now().Add(time.Minute).UTC().Format(http.TimeFormat))); got < 50000 || got > 60000 {
		t.Errorf("date: %d", got)
	}
}
