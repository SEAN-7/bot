package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/SEAN-7/bot/internal/proto"
)

func TestDescribe(t *testing.T) {
	t.Setenv("OPENAI_MODELS", "a=8000,b")
	d := (handler{}).Describe()
	if d.Error != nil || len(d.Models) != 2 || d.Models[0].ContextTokens != 8000 || !d.Settings[0].Secret || d.Models[1].Options["max_output_tokens"].Type != "integer" {
		t.Fatal(d)
	}
}

func TestStatelessToolRoundTrip(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	const items = `[{"type":"reasoning","encrypted_content":"ciphertext","summary":[]},{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"Checking"}]},{"type":"function_call","call_id":"provider-id","name":"sh","arguments":"{\"command\":\"pwd\",\"wait\":7}"}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body object
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-key" || body["store"] != false || body["parallel_tool_calls"] != false || body["previous_response_id"] != nil || body["instructions"] != nil || body["max_output_tokens"] != float64(500) || body["reasoning"].(object)["effort"] != "low" || body["include"].([]any)[0] != "reasoning.encrypted_content" {
			t.Errorf("request: %v", body)
		}
		tool := body["tools"].([]any)[0].(object)
		if tool["name"] != "sh" || tool["strict"] != false || tool["parameters"] == nil {
			t.Errorf("tool %v", tool)
		}
		input := body["input"].([]any)
		if !reflect.DeepEqual(input[:2], []any{object{"role": "developer", "content": "system"}, object{"role": "developer", "content": "README"}}) {
			t.Errorf("system: %v", input)
		}
		input = input[2:]
		if len(input) == 1 {
			fmt.Fprintf(w, `{"status":"completed","output":%s,"usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":1200,"cache_write_tokens":700},"output_tokens":90}}`, items)
			return
		}
		var want []any
		json.Unmarshal([]byte(items), &want)
		if len(input) != 6 || !reflect.DeepEqual(input[1:4], want) || !reflect.DeepEqual(input[4], object{"type": "function_call_output", "call_id": "provider-id", "output": "/home/test"}) || input[5].(object)["content"] != "more" {
			t.Errorf("history: %v", input)
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}]}`)
	}))
	defer srv.Close()
	h := handler{srv.URL}
	req := proto.CompleteRequest{Model: "a", System: []proto.Segment{{Text: "system"}, {Text: ""}, {Text: "README"}}, Tools: []proto.Tool{proto.ShTool()}, Messages: []proto.Message{{Role: "user", Content: "where?"}}, Options: object{"reasoning_effort": "low", "max_output_tokens": 500}}
	a := h.Complete(t.Context(), req)
	if a.Error != nil {
		t.Fatal(a.Error)
	}
	if a.Text != "Checking" || a.Command == nil || *a.Command != "pwd" || string(a.Wait) != "7" || a.Usage != (proto.Usage{InputTokens: 100, CacheReadTokens: 1200, CacheWriteTokens: 700, OutputTokens: 90}) {
		t.Fatalf("reply %+v", a)
	}
	req.Messages = append(req.Messages, proto.Message{Role: "assistant", CallID: "call-1", Opaque: a.Opaque}, proto.Message{Role: "tool", CallID: "call-1", Content: "/home/test"}, proto.Message{Role: "user", Content: "more"})
	if b := h.Complete(t.Context(), req); b.Error != nil || b.Text != "done" || b.Command != nil {
		t.Fatal(b)
	}
}

func TestFailures(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	for _, tc := range []struct {
		status     int
		body, kind string
	}{
		{400, `{"error":{"code":"context_length_exceeded","message":"too long"}}`, proto.ErrContextOverflow},
		{413, "too large", proto.ErrContextOverflow},
		{400, `{"error":{"message":"bad option"}}`, proto.ErrInvalidRequest},
		{401, `{"error":{"message":"test-key"}}`, ""},
		{429, "busy", ""},
		{200, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, proto.ErrCutOff},
		{200, `{"status":"incomplete","incomplete_details":{"reason":"content_filter"}}`, proto.ErrInvalidRequest},
		{200, `{"status":"completed","output":[{"type":"function_call","name":"sh","call_id":"a","arguments":"{"}]}`, ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
		a := (handler{srv.URL}).Complete(t.Context(), proto.CompleteRequest{})
		srv.Close()
		if a.Command != nil || a.Error == nil || a.Error.Kind != tc.kind || strings.Contains(a.Error.Message, "test-key") {
			t.Errorf("%+v: %+v", tc, a.Error)
		}
	}
}

// A reply with nothing in it is a reply: the daemon decides what follows.
func TestEmptyReply(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	for _, output := range []string{
		`[]`,
		`[{"type":"reasoning","encrypted_content":"ciphertext","summary":[]}]`,
		`[{"type":"message","content":[{"type":"output_text","text":""}]}]`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"status":"completed","output":%s,"usage":{"output_tokens":9}}`, output)
		}))
		a := (handler{srv.URL}).Complete(t.Context(), proto.CompleteRequest{})
		srv.Close()
		if a.Error != nil || a.Text != "" || a.Command != nil || a.Usage.OutputTokens != 9 {
			t.Errorf("%s: %+v %v", output, a, a.Error)
		}
	}
}

// Images follow their message's text, which stays as it is without them.
func TestImages(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(png)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := requestBody(proto.CompleteRequest{Messages: []proto.Message{{Role: "user", Content: "look", Images: []proto.Image{{File: "inbox/a.png", MediaType: "image/png", Data: data}}}}})
	if err != nil {
		t.Fatal(err)
	}
	var body struct{ Input json.RawMessage }
	json.Unmarshal(raw, &body)
	if want := `[{"content":"look","role":"user"},{"content":[{"text":"inbox/a.png:","type":"input_text"},{"detail":"high","image_url":"data:image/png;base64,` + png + `","type":"input_image"}],"role":"user"}]`; string(body.Input) != want {
		t.Fatalf("input %s", body.Input)
	}
}

func TestCache(t *testing.T) {
	for option, want := range map[any]any{nil: nil, "off": object{"mode": "explicit"}, "short": object{"ttl": "30m"}, "long": object{"ttl": "12h"}} {
		options := object{}
		if option != nil {
			options["cache"] = option
		}
		raw, err := requestBody(proto.CompleteRequest{Options: options})
		var body object
		if json.Unmarshal(raw, &body); err != nil || !reflect.DeepEqual(body["prompt_cache_options"], want) {
			t.Errorf("%v: %v %v", option, body, err)
		}
	}
	for _, bad := range []any{"12h", 1.0, nil, []any{}} {
		if _, err := requestBody(proto.CompleteRequest{Options: object{"cache": bad}}); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestServiceTier(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("OPENAI_MODELS", "a")
	var body object
	status, header, reply := 200, "", `{"status":"completed","service_tier":"default","output":[],"usage":{"output_tokens":9}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Retry-After-Ms", header)
		w.WriteHeader(status)
		fmt.Fprint(w, reply)
	}))
	defer srv.Close()
	ask := func(options object) proto.CompleteResponse {
		body = nil
		return (handler{srv.URL}).Complete(t.Context(), proto.CompleteRequest{Options: options})
	}

	if r := ask(nil); r.Error != nil || r.Usage.Tier != "default" {
		t.Fatalf("%+v %v", r, r.Error)
	}
	if _, sent := body["service_tier"]; sent {
		t.Fatal("tier sent without being set")
	}
	if r := ask(object{"service_tier": "flex"}); r.Error != nil || body["service_tier"] != "flex" {
		t.Fatalf("%v %v", r.Error, body)
	}
	if r := ask(object{"service_tier": "cheap"}); r.Error == nil || r.Error.Kind != proto.ErrInvalidRequest || body != nil {
		t.Fatalf("%+v %v", r.Error, body)
	}

	t.Setenv("SERVICE_TIERS", "flex")
	if v := (handler{}).Describe().Models[0].Options["service_tier"].Values; !reflect.DeepEqual(v, []any{"flex"}) {
		t.Fatalf("advertised %v", v)
	}
	if r := ask(object{"service_tier": "priority"}); body["service_tier"] != "flex" || r.Error == nil || r.Error.Kind != proto.ErrWrongTier || r.Usage.OutputTokens != 9 {
		t.Fatalf("%+v %v", r, body)
	}
	reply = `{"status":"incomplete","service_tier":"default","usage":{"output_tokens":9}}`
	if r := ask(nil); r.Error == nil || r.Error.Kind != proto.ErrWrongTier {
		t.Fatalf("incomplete at another tier: %+v", r.Error)
	}
	status, header, reply = 429, "1500", `{"error":{"code":"flex_unavailable","message":"busy"}}`
	if r := ask(nil); r.Error == nil || r.Error.Kind != "" || r.Error.RetryAfterMS != 1500 || !strings.Contains(r.Error.Message, "no spare capacity") {
		t.Fatalf("%+v", r.Error)
	}

	t.Setenv("SERVICE_TIERS", "cheap")
	if r := ask(nil); r.Error == nil || r.Error.Kind != proto.ErrInvalidRequest || body != nil {
		t.Fatalf("%+v %v", r.Error, body)
	}
	if d := (handler{}).Describe(); d.Error == nil {
		t.Fatal("invalid SERVICE_TIERS described without an error")
	}
}
