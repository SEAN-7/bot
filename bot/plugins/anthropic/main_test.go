package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/SEAN-7/bot/internal/proto"
)

// fakeAPI records each request and answers with the given status and body.
type fakeAPI struct {
	status   int
	body     string
	requests []recorded
}

type recorded struct {
	path   string
	header http.Header
	body   map[string]any
	raw    []byte
}

func (f *fakeAPI) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		f.requests = append(f.requests, recorded{r.URL.Path, r.Header.Clone(), body, raw})
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(f.status)
		io.WriteString(w, f.body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const okBody = `{"type":"message","role":"assistant","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`

func newHandler(srv *httptest.Server) handler {
	return handler{apiKey: "test-key", baseURL: srv.URL, client: http.DefaultClient}
}

func complete(t *testing.T, h handler, req proto.CompleteRequest) proto.CompleteResponse {
	t.Helper()
	if req.Model == "" {
		req.Model = "claude-opus-5-5"
	}
	if req.Tools == nil {
		req.Tools = []proto.Tool{proto.ShTool()}
	}
	return h.Complete(context.Background(), req)
}

// Replay the content returned by the provider exactly as the daemon would.
func assistant(t *testing.T, id, content string) proto.Message {
	t.Helper()
	r := parseResponse([]byte(`{"content":` + content + `}`))
	if r.Error != nil {
		t.Fatal(r.Error.Message)
	}
	return proto.Message{Role: "assistant", Text: r.Text, Command: r.Command, Wait: r.Wait, CallID: id, Opaque: r.Opaque}
}

func strp(s string) *string { return &s }

// blocks returns messages[i].content as a list of objects.
func blocks(t *testing.T, msg any) []map[string]any {
	t.Helper()
	m := msg.(map[string]any)
	list, ok := m["content"].([]any)
	if !ok {
		t.Fatalf("content is not a block list: %#v", m["content"])
	}
	var out []map[string]any
	for _, b := range list {
		out = append(out, b.(map[string]any))
	}
	return out
}

func countCacheControl(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if k == "cache_control" {
				n++
			}
			n += countCacheControl(child)
		}
	case []any:
		for _, child := range x {
			n += countCacheControl(child)
		}
	}
	return n
}

func TestRequestShape(t *testing.T) {
	api := &fakeAPI{status: 200, body: okBody}
	srv := api.serve(t)
	resp := complete(t, newHandler(srv), proto.CompleteRequest{
		System:   []proto.Segment{{Text: "one"}, {Text: "two"}, {Text: "three"}},
		Messages: []proto.Message{{Role: "user", Content: "hello"}},
	})
	if resp.Error != nil {
		t.Fatalf("error: %s", resp.Error.Message)
	}
	if len(api.requests) != 1 {
		t.Fatalf("requests: %d", len(api.requests))
	}
	r := api.requests[0]
	if r.path != "/v1/messages" {
		t.Fatalf("path %q", r.path)
	}
	if got := r.header.Get("x-api-key"); got != "test-key" {
		t.Fatalf("x-api-key %q", got)
	}
	if got := r.header.Get("anthropic-version"); got != anthropicVersion {
		t.Fatalf("anthropic-version %q", got)
	}
	if r.body["model"] != "claude-opus-5-5" {
		t.Fatalf("model %v", r.body["model"])
	}

	system := r.body["system"].([]any)
	if len(system) != 3 {
		t.Fatalf("system blocks: %d", len(system))
	}
	for i, want := range []string{"one", "two", "three"} {
		b := system[i].(map[string]any)
		if b["type"] != "text" || b["text"] != want {
			t.Fatalf("system[%d] = %v", i, b)
		}
		// Each system section is its own cache breakpoint, so a change to a
		// later section (README.md) leaves the earlier ones cached.
		if _, cached := b["cache_control"]; !cached {
			t.Fatalf("system[%d] has no cache_control", i)
		}
	}
	cc := system[2].(map[string]any)["cache_control"].(map[string]any)
	if cc["type"] != "ephemeral" {
		t.Fatalf("cache_control %v", cc)
	}

	msgs := r.body["messages"].([]any)
	last := blocks(t, msgs[len(msgs)-1])
	if _, ok := last[len(last)-1]["cache_control"]; !ok {
		t.Fatalf("last block of final message has no cache_control: %v", last)
	}
	if n := countCacheControl(r.body); n > maxCacheBreakpoints {
		t.Fatalf("%d cache breakpoints, limit %d", n, maxCacheBreakpoints)
	}

	tools := r.body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools: %v", tools)
	}
	tool := tools[0].(map[string]any)
	if tool["name"] != "sh" || tool["input_schema"] == nil || tool["description"] == "" {
		t.Fatalf("tool %v", tool)
	}
	choice := r.body["tool_choice"].(map[string]any)
	if choice["type"] != "auto" || choice["disable_parallel_tool_use"] != true {
		t.Fatalf("tool_choice %v", choice)
	}
	if r.body["max_tokens"] != float64(64000) {
		t.Fatalf("default max_tokens %v", r.body["max_tokens"])
	}
	if _, ok := r.body["thinking"]; ok {
		t.Fatalf("thinking sent without option: %v", r.body["thinking"])
	}
	if _, ok := r.body["output_config"]; ok {
		t.Fatalf("output_config sent without option: %v", r.body["output_config"])
	}
}

func TestMessageMapping(t *testing.T) {
	api := &fakeAPI{status: 200, body: okBody}
	srv := api.serve(t)
	resp := complete(t, newHandler(srv), proto.CompleteRequest{
		System: []proto.Segment{{Text: "sys"}},
		Messages: []proto.Message{
			{Role: "user", Content: "first"},
			{Role: "user", Content: "second"},
			assistant(t, "c1",
				`[{"type":"text","text":"running it"},{"type":"tool_use","id":"c1","name":"sh","input":{"command":"ls -la"}}]`),
			{Role: "tool", CallID: "c1", Content: "total 0"},
			{Role: "user", Content: "after tool"},
			assistant(t, "",
				`[{"type":"text","text":"all done"}]`),
			{Role: "user", Content: "thanks"},
		},
	})
	if resp.Error != nil {
		t.Fatalf("error: %s", resp.Error.Message)
	}
	msgs := api.requests[0].body["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("want 5 merged messages, got %d: %s", len(msgs), api.requests[0].raw)
	}
	roles := []string{"user", "assistant", "user", "assistant", "user"}
	for i, want := range roles {
		if got := msgs[i].(map[string]any)["role"]; got != want {
			t.Fatalf("messages[%d].role = %v, want %s", i, got, want)
		}
	}

	first := blocks(t, msgs[0])
	if len(first) != 2 || first[0]["text"] != "first" || first[1]["text"] != "second" {
		t.Fatalf("consecutive user messages not merged: %v", first)
	}

	asst := blocks(t, msgs[1])
	if len(asst) != 2 || asst[0]["type"] != "text" || asst[0]["text"] != "running it" {
		t.Fatalf("assistant blocks %v", asst)
	}
	use := asst[1]
	if use["type"] != "tool_use" || use["id"] != "c1" || use["name"] != "sh" {
		t.Fatalf("tool_use %v", use)
	}
	if input := use["input"].(map[string]any); input["command"] != "ls -la" || len(input) != 1 {
		t.Fatalf("tool_use input %v", use["input"])
	}

	res := blocks(t, msgs[2])
	if len(res) != 2 {
		t.Fatalf("tool result + user text should merge into one user message: %v", res)
	}
	if res[0]["type"] != "tool_result" || res[0]["tool_use_id"] != "c1" || res[0]["content"] != "total 0" {
		t.Fatalf("tool_result %v", res[0])
	}
	if res[1]["type"] != "text" || res[1]["text"] != "after tool" {
		t.Fatalf("user text after tool result %v", res[1])
	}

	plain := blocks(t, msgs[3])
	if len(plain) != 1 || plain[0]["type"] != "text" || plain[0]["text"] != "all done" {
		t.Fatalf("text-only assistant %v", plain)
	}
}

func TestOpaqueRoundTrip(t *testing.T) {
	content := `[{"type":"thinking","thinking":"","signature":"sig-abc=="},{"type":"text","text":"Listing."},{"type":"tool_use","id":"toolu_01X","name":"sh","input":{"command":"ls"}}]`
	api := &fakeAPI{status: 200, body: `{"type":"message","role":"assistant","content":` + content + `,"stop_reason":"tool_use","usage":{"input_tokens":5,"output_tokens":7}}`}
	srv := api.serve(t)
	h := newHandler(srv)

	first := complete(t, h, proto.CompleteRequest{
		Messages: []proto.Message{{Role: "user", Content: "list files"}},
	})
	if first.Error != nil {
		t.Fatalf("error: %s", first.Error.Message)
	}
	if !jsonEqual(t, first.Opaque, []byte(content)) {
		t.Fatalf("opaque %s, want %s", first.Opaque, content)
	}
	if first.Command == nil || *first.Command != "ls" {
		t.Fatalf("command %v", first.Command)
	}

	// The daemon assigns its own call_id and replays the opaque unchanged.
	second := complete(t, h, proto.CompleteRequest{
		Messages: []proto.Message{
			{Role: "user", Content: "list files"},
			{Role: "assistant", Text: first.Text, Command: first.Command, CallID: "call-1", Opaque: first.Opaque},
			{Role: "tool", CallID: "call-1", Content: "a\nb"},
		},
	})
	if second.Error != nil {
		t.Fatalf("error: %s", second.Error.Message)
	}
	msgs := api.requests[1].body["messages"].([]any)
	asst := msgs[1].(map[string]any)
	if asst["role"] != "assistant" {
		t.Fatalf("role %v", asst["role"])
	}
	replayed, _ := json.Marshal(asst["content"])
	if !jsonEqual(t, replayed, []byte(content)) {
		t.Fatalf("replayed %s, want %s", replayed, content)
	}
	// The tool result must answer the tool_use id inside the replayed blocks.
	res := blocks(t, msgs[2])
	if res[0]["type"] != "tool_result" || res[0]["tool_use_id"] != "toolu_01X" {
		t.Fatalf("tool_result %v", res[0])
	}
}

func TestResponseParsing(t *testing.T) {
	api := &fakeAPI{status: 200, body: `{"type":"message","role":"assistant","content":[
		{"type":"thinking","thinking":"hmm","signature":"s"},
		{"type":"text","text":"Checking."},
		{"type":"tool_use","id":"toolu_1","name":"sh","input":{"command":"ls"}}
	],"stop_reason":"tool_use","usage":{"input_tokens":11,"output_tokens":22,"cache_read_input_tokens":33,"cache_creation_input_tokens":44}}`}
	srv := api.serve(t)
	resp := complete(t, newHandler(srv), proto.CompleteRequest{
		Messages: []proto.Message{{Role: "user", Content: "go"}},
	})
	if resp.Error != nil {
		t.Fatalf("error: %s", resp.Error.Message)
	}
	if resp.Command == nil || *resp.Command != "ls" {
		t.Fatalf("command %v", resp.Command)
	}
	if resp.Text != "Checking." {
		t.Fatalf("text %q", resp.Text)
	}
	want := proto.Usage{InputTokens: 11, OutputTokens: 22, CacheReadTokens: 33, CacheWriteTokens: 44}
	if resp.Usage != want {
		t.Fatalf("usage %+v, want %+v", resp.Usage, want)
	}
}

func TestHTTPErrorBecomesError(t *testing.T) {
	api := &fakeAPI{status: 429, body: `{"type":"error","error":{"type":"rate_limit_error","message":"Number of requests has exceeded your rate limit"}}`}
	srv := api.serve(t)
	resp := complete(t, newHandler(srv), proto.CompleteRequest{
		Messages: []proto.Message{{Role: "user", Content: "go"}},
	})
	if resp.Error == nil {
		t.Fatalf("no error: %+v", resp)
	}
	for _, want := range []string{"429", "rate_limit_error", "exceeded your rate limit"} {
		if !strings.Contains(resp.Error.Message, want) {
			t.Fatalf("error %q lacks %q", resp.Error.Message, want)
		}
	}
	if resp.Command != nil {
		t.Fatalf("command on error: %v", *resp.Command)
	}
}

func TestOptionsPassThrough(t *testing.T) {
	api := &fakeAPI{status: 200, body: okBody}
	srv := api.serve(t)
	resp := complete(t, newHandler(srv), proto.CompleteRequest{
		Model:    "claude-sonnet-5-5",
		Options:  map[string]any{"max_tokens": float64(2048), "effort": "low", "thinking": "between_tools"},
		Messages: []proto.Message{{Role: "user", Content: "go"}},
	})
	if resp.Error != nil {
		t.Fatalf("error: %s", resp.Error.Message)
	}
	body := api.requests[0].body
	if body["max_tokens"] != float64(2048) {
		t.Fatalf("max_tokens %v", body["max_tokens"])
	}
	if oc := body["output_config"].(map[string]any); oc["effort"] != "low" {
		t.Fatalf("output_config %v", oc)
	}
	if th := body["thinking"].(map[string]any); th["type"] != "between_tools" || len(th) != 1 {
		t.Fatalf("thinking %v", th)
	}

	bad := complete(t, newHandler(srv), proto.CompleteRequest{
		Options:  map[string]any{"temperature": 0.5},
		Messages: []proto.Message{{Role: "user", Content: "go"}},
	})
	if bad.Error == nil || !strings.Contains(bad.Error.Message, "temperature") {
		t.Fatalf("unknown option not rejected: %+v", bad)
	}
}

func TestDescribeOffline(t *testing.T) {
	d := handler{}.Describe()
	if d.Error != nil {
		t.Fatalf("error: %s", d.Error.Message)
	}
	settings := map[string]bool{}
	for _, s := range d.Settings {
		settings[s.Name] = s.Secret
	}
	if secret, ok := settings["ANTHROPIC_API_KEY"]; !ok || !secret {
		t.Fatalf("ANTHROPIC_API_KEY setting %v", d.Settings)
	}
	if secret, ok := settings["ANTHROPIC_BASE_URL"]; !ok || secret {
		t.Fatalf("ANTHROPIC_BASE_URL setting %v", d.Settings)
	}
	if len(d.Models) == 0 {
		t.Fatal("no models")
	}
	seen := map[string]bool{}
	for _, m := range d.Models {
		if seen[m.ID] {
			t.Fatalf("duplicate model %s", m.ID)
		}
		seen[m.ID] = true
		if m.ContextTokens <= 0 {
			t.Fatalf("%s context %d", m.ID, m.ContextTokens)
		}
		mt, ok := m.Options["max_tokens"]
		if !ok || mt.Type != "integer" || mt.Min == nil || mt.Max == nil || *mt.Min < 1 || *mt.Max < *mt.Min {
			t.Fatalf("%s max_tokens option %+v", m.ID, mt)
		}
		if e, ok := m.Options["effort"]; !ok || len(e.Values) == 0 {
			t.Fatalf("%s effort option %+v", m.ID, e)
		}
	}
	if !seen["claude-opus-5-5"] {
		t.Fatal("current default model claude-opus-5-5 missing")
	}

	// describe also works through the wire protocol without credentials.
	var out bytes.Buffer
	if err := proto.ServeIO(handler{}, strings.NewReader(`{"protocol":1,"type":"describe"}`), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"claude-opus-5-5"`) {
		t.Fatalf("describe output %s", out.String())
	}
}

func TestMissingAPIKey(t *testing.T) {
	resp := handler{}.Complete(context.Background(), proto.CompleteRequest{
		Model:    "claude-opus-5-5",
		Messages: []proto.Message{{Role: "user", Content: "go"}},
	})
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "ANTHROPIC_API_KEY") {
		t.Fatalf("missing key not reported: %+v", resp)
	}
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("bad JSON %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("bad JSON %s: %v", b, err)
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}

func TestContextOverflowKind(t *testing.T) {
	for _, body := range []string{
		`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 1050000 tokens > 1000000 maximum"}}`,
		`{"type":"error","error":{"type":"invalid_request_error","message":"input length and max_tokens exceed context limit: 990000 + 64000 > 1000000"}}`,
	} {
		srv := (&fakeAPI{status: 400, body: body}).serve(t)
		resp := complete(t, newHandler(srv), proto.CompleteRequest{Messages: []proto.Message{{Role: "user", Content: "go"}}})
		if resp.Error == nil || resp.Error.Kind != proto.ErrContextOverflow {
			t.Fatalf("%s: got %+v", body, resp.Error)
		}
	}
	for _, body := range []string{
		`{"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum allowed number of bytes."}}`,
		`too large`,
	} {
		srv := (&fakeAPI{status: 413, body: body}).serve(t)
		resp := complete(t, newHandler(srv), proto.CompleteRequest{Messages: []proto.Message{{Role: "user", Content: "go"}}})
		if resp.Error == nil || resp.Error.Kind != proto.ErrContextOverflow {
			t.Fatalf("413 %s: got %+v", body, resp.Error)
		}
	}
}

// A request the API rejects as malformed (a bad option) is invalid_request,
// which the daemon does not retry; other failures carry no kind.
func TestInvalidRequestKind(t *testing.T) {
	srv := (&fakeAPI{status: 400, body: `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: must be positive"}}`}).serve(t)
	if resp := complete(t, newHandler(srv), proto.CompleteRequest{Messages: []proto.Message{{Role: "user", Content: "go"}}}); resp.Error == nil || resp.Error.Kind != "invalid_request" || !strings.Contains(resp.Error.Message, "max_tokens: must be positive") {
		t.Fatalf("other 400: %+v", resp.Error)
	}
	srv = (&fakeAPI{status: 500, body: `{"type":"error","error":{"type":"api_error","message":"overloaded"}}`}).serve(t)
	if resp := complete(t, newHandler(srv), proto.CompleteRequest{Messages: []proto.Message{{Role: "user", Content: "go"}}}); resp.Error == nil || resp.Error.Kind != "" {
		t.Fatalf("500 given a kind: %+v", resp.Error)
	}
}

func TestCacheMarkersCappedWithManySystemBlocks(t *testing.T) {
	api := &fakeAPI{status: 200, body: okBody}
	srv := api.serve(t)
	var system []proto.Segment
	for _, text := range []string{"a", "b", "c", "d", "e"} {
		system = append(system, proto.Segment{Text: text})
	}
	complete(t, newHandler(srv), proto.CompleteRequest{System: system, Messages: []proto.Message{{Role: "user", Content: "go"}}})
	r := api.requests[0]
	if n := countCacheControl(r.body); n != maxCacheBreakpoints {
		t.Fatalf("%d cache breakpoints, want exactly %d", n, maxCacheBreakpoints)
	}
	blocksSys := r.body["system"].([]any)
	if _, ok := blocksSys[0].(map[string]any)["cache_control"]; ok {
		t.Fatal("earliest system blocks should give way to later ones and the final message")
	}
	if _, ok := blocksSys[4].(map[string]any)["cache_control"]; !ok {
		t.Fatal("last system block lost its breakpoint")
	}
}

func TestCache(t *testing.T) {
	for _, tc := range []struct {
		option, ttl any
		markers     int
	}{{nil, nil, 2}, {"off", nil, 0}, {"short", nil, 2}, {"long", "1h", 2}} {
		api := &fakeAPI{status: 200, body: okBody}
		options := map[string]any{}
		if tc.option != nil {
			options["cache"] = tc.option
		}
		r := complete(t, newHandler(api.serve(t)), proto.CompleteRequest{Options: options, System: []proto.Segment{{Text: "one"}}, Messages: []proto.Message{{Role: "user", Content: "go"}}})
		if r.Error != nil {
			t.Fatal(r.Error.Message)
		}
		body := api.requests[0].body
		if n := countCacheControl(body); n != tc.markers {
			t.Errorf("%v: %d markers", tc.option, n)
		}
		for _, block := range []any{body["system"].([]any)[0], blocks(t, body["messages"].([]any)[0])[0]} {
			if cc, ok := block.(map[string]any)["cache_control"].(map[string]any); ok && cc["ttl"] != tc.ttl {
				t.Errorf("%v: %v", tc.option, cc)
			}
		}
	}
	for _, bad := range []any{"1h", 1.0, nil, []any{}} {
		if _, err := buildRequest(proto.CompleteRequest{Options: map[string]any{"cache": bad}}); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// The sh call's wait argument passes through unchanged in both directions,
// and a call without one stays unchanged.
func TestWaitArgument(t *testing.T) {
	api := &fakeAPI{status: 200, body: `{"type":"message","role":"assistant","content":[
		{"type":"tool_use","id":"toolu_1","name":"sh","input":{"command":"make","wait":600}}
	],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`}
	srv := api.serve(t)
	resp := complete(t, newHandler(srv), proto.CompleteRequest{
		Messages: []proto.Message{
			{Role: "user", Content: "go"},
			assistant(t, "c1",
				`[{"type":"tool_use","id":"c1","name":"sh","input":{"command":"make","wait":600}}]`),
			{Role: "tool", CallID: "c1", Content: "ok"},
			assistant(t, "c2",
				`[{"type":"tool_use","id":"c2","name":"sh","input":{"command":"ls"}}]`),
			{Role: "tool", CallID: "c2", Content: "ok"},
		},
	})
	if resp.Error != nil || resp.Command == nil || *resp.Command != "make" || string(resp.Wait) != "600" {
		t.Fatalf("response %+v", resp)
	}
	raw := string(api.requests[0].raw)
	for _, want := range []string{`"input":{"command":"make","wait":600}`, `"input":{"command":"ls"}`} {
		if !strings.Contains(raw, want) {
			t.Errorf("request lacks %s: %s", want, raw)
		}
	}
}

func TestDescribeDeclaresImages(t *testing.T) {
	d := handler{}.Describe()
	if len(d.Models) == 0 {
		t.Fatal("no models")
	}
	for _, m := range d.Models {
		if !reflect.DeepEqual(m.ImageTypes, []string{"image/jpeg", "image/png", "image/gif", "image/webp"}) {
			t.Errorf("model %s declares image types %v", m.ID, m.ImageTypes)
		}
	}
}

func encodePNG(w, h int) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func encodeJPEG(w, h int) []byte {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// A user message's images follow its text, each behind a label naming its
// file, and the cache breakpoint may land on the last image.
func TestImageBlocks(t *testing.T) {
	api := &fakeAPI{status: 200, body: okBody}
	srv := api.serve(t)
	a, b := encodePNG(1, 1), encodeJPEG(1, 1)
	complete(t, newHandler(srv), proto.CompleteRequest{Messages: []proto.Message{{
		Role: "user", Content: "records",
		Images: []proto.Image{
			{File: "inbox/processed/a.png", MediaType: "image/png", Data: a},
			{File: "inbox/processed/b.jpg", MediaType: "image/jpeg", Data: b},
		},
	}}})
	msgs := api.requests[0].body["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("%d messages, want 1", len(msgs))
	}
	got, _ := json.Marshal(msgs[0].(map[string]any)["content"])
	want := `[{"type":"text","text":"records"},` +
		`{"type":"text","text":"inbox/processed/a.png:"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + base64.StdEncoding.EncodeToString(a) + `"}},` +
		`{"type":"text","text":"inbox/processed/b.jpg:"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"` + base64.StdEncoding.EncodeToString(b) + `"},"cache_control":{"type":"ephemeral"}}]`
	if !jsonEqual(t, got, []byte(want)) {
		t.Fatalf("content\n got %s\nwant %s", got, want)
	}
}

// The plugin applies the API's image limits: an image over 5 MiB, one it
// cannot decode, or one over 8000 px a side becomes a text block saying so,
// and the request still goes through.
func TestImageLimits(t *testing.T) {
	api := &fakeAPI{status: 200, body: okBody}
	srv := api.serve(t)
	huge := encodePNG(4, 4)
	binary.BigEndian.PutUint32(huge[16:], 9000)
	binary.BigEndian.PutUint32(huge[20:], 10)
	binary.BigEndian.PutUint32(huge[29:], crc32.ChecksumIEEE(huge[12:29]))
	complete(t, newHandler(srv), proto.CompleteRequest{Messages: []proto.Message{{
		Role: "user", Content: "records",
		Images: []proto.Image{
			{File: "inbox/processed/big.png", MediaType: "image/png", Data: make([]byte, 6<<20)},
			{File: "inbox/processed/bad.png", MediaType: "image/png", Data: []byte{1, 2, 3}},
			{File: "inbox/processed/wide.png", MediaType: "image/png", Data: huge},
			{File: "inbox/processed/ok.png", MediaType: "image/png", Data: encodePNG(1, 1)},
		},
	}}})
	content := api.requests[0].body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	var texts []string
	images := 0
	for _, block := range content {
		b := block.(map[string]any)
		if b["type"] == "image" {
			images++
		} else {
			texts = append(texts, b["text"].(string))
		}
	}
	if images != 1 {
		t.Fatalf("%d image blocks, want 1: %v", images, texts)
	}
	joined := strings.Join(texts, "\n")
	for _, want := range []string{
		"[image not shown: 6291456 bytes is over 5 MiB. File: inbox/processed/big.png]",
		"[image not shown: could not decode it: ",
		". File: inbox/processed/bad.png]",
		"[image not shown: 9000x10 is over 8000 px a side. File: inbox/processed/wide.png]",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("text blocks lack %q:\n%s", want, joined)
		}
	}
}

// The caching text names every model's minimum, so an agent on any model
// finds its own.
func TestDescribeCaching(t *testing.T) {
	d := handler{}.Describe()
	if !strings.Contains(d.Caching, "5-minute") || !strings.Contains(d.Caching, "1.25x") {
		t.Fatalf("caching %q", d.Caching)
	}
	for _, m := range d.Models {
		if !strings.Contains(d.Caching, m.ID) {
			t.Errorf("caching text does not name %s", m.ID)
		}
	}
}

func TestMissingHistory(t *testing.T) {
	api := &fakeAPI{status: 200, body: okBody}
	h := newHandler(api.serve(t))
	for _, raw := range []string{"", "null", "[]", `[{"type":"text","text":"hello"}]`} {
		req := proto.CompleteRequest{Messages: []proto.Message{{Role: "assistant", Command: strp("pwd"), CallID: "1", Opaque: json.RawMessage(raw)}}}
		resp := complete(t, h, req)
		if resp.Error == nil || resp.Error.Kind != proto.ErrInvalidRequest || len(api.requests) != 0 {
			t.Fatalf("history %q: %+v", raw, resp)
		}
	}
}

// Half an answer is neither run nor taken as the last word.
func TestCutOff(t *testing.T) {
	for _, content := range []string{
		`{"type":"tool_use","id":"a","name":"sh","input":{}}`,
		`{"type":"tool_use","id":"a","name":"sh","input":{"command":"cat > a <<E"}}`,
		`{"type":"text","text":"I will now"}`,
	} {
		r := parseResponse([]byte(`{"content":[` + content + `],"stop_reason":"max_tokens","usage":{"output_tokens":9}}`))
		if r.Error == nil || r.Error.Kind != proto.ErrCutOff || r.Command != nil || r.Usage.OutputTokens != 9 {
			t.Errorf("%s: %+v %v", content, r, r.Error)
		}
	}
}

// A reply with no content is an empty reply, not an error.
func TestEmptyReply(t *testing.T) {
	r := parseResponse([]byte(`{"content":[],"stop_reason":"end_turn","usage":{"output_tokens":2}}`))
	if r.Error != nil || r.Text != "" || r.Command != nil || r.Usage.OutputTokens != 2 {
		t.Fatalf("%+v %v", r, r.Error)
	}
}

func TestSpeed(t *testing.T) {
	const reply = `{"content":[{"type":"text","text":"done"}],"usage":{"output_tokens":1,"speed":"fast"}}`
	for _, tc := range []struct {
		model, allowed string
		chosen, sent   any
		beta, err      string
	}{
		{"claude-opus-5-5", "", nil, nil, "", ""},
		{"claude-opus-5-5", "", "fast", "fast", "", ""},
		{"claude-opus-5-5", "", "standard", nil, "", ""},
		{"claude-opus-5", "", "fast", "fast", "fast-mode-2026-02-01", ""},
		{"claude-opus-5", "standard", "fast", nil, "", ""},
		{"claude-opus-5-5", "fast,standard", nil, "fast", "", ""},
		{"claude-opus-5-5", "", "warp", nil, "", "standard, fast"},
		{"claude-opus-5-5", "warp", nil, nil, "", "SPEEDS"},
	} {
		api := &fakeAPI{status: 200, body: reply}
		h := newHandler(api.serve(t))
		h.speeds = tc.allowed
		options := map[string]any{}
		if tc.chosen != nil {
			options["speed"] = tc.chosen
		}
		r := complete(t, h, proto.CompleteRequest{Model: tc.model, Options: options, Messages: []proto.Message{{Role: "user", Content: "go"}}})
		if tc.err != "" {
			if r.Error == nil || r.Error.Kind != proto.ErrInvalidRequest || !strings.Contains(r.Error.Message, tc.err) || len(api.requests) != 0 {
				t.Errorf("%+v: %+v", tc, r.Error)
			}
			continue
		}
		if r.Error != nil || r.Usage.Tier != "fast" {
			t.Fatalf("%+v: %+v %v", tc, r.Usage, r.Error)
		}
		if got := api.requests[0]; got.body["speed"] != tc.sent || got.header.Get("anthropic-beta") != tc.beta {
			t.Errorf("%+v: speed %v, beta %q", tc, got.body["speed"], got.header.Get("anthropic-beta"))
		}
	}
	if v := (handler{speeds: "standard"}).Describe().Models[0].Options["speed"].Values; len(v) != 1 || v[0] != "standard" {
		t.Errorf("advertised %v", v)
	}
}

func TestRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("retry-after", "3")
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"slow down"}}`)
	}))
	defer srv.Close()
	r := complete(t, newHandler(srv), proto.CompleteRequest{Messages: []proto.Message{{Role: "user", Content: "go"}}})
	if r.Error == nil || r.Error.Kind != "" || r.Error.RetryAfterMS != 3000 {
		t.Fatalf("%+v", r.Error)
	}
}
