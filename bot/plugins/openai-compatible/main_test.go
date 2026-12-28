package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SEAN-7/bot/internal/proto"
)

// fakeServer records each request and answers with the given status and body.
type fakeServer struct {
	*httptest.Server
	status int
	body   string
	paths  []string
	auth   []string
	bodies []map[string]any
}

func newFake(t *testing.T, status int, body string) *fakeServer {
	t.Helper()
	f := &fakeServer{status: status, body: body}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Errorf("request body is not JSON: %v: %s", err, data)
		}
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.bodies = append(f.bodies, m)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		io.WriteString(w, f.body)
	}))
	t.Cleanup(f.Close)
	return f
}

func testHandler(env map[string]string) handler {
	return handler{getenv: func(k string) string { return env[k] }, client: http.DefaultClient}
}

func handlerFor(f *fakeServer) handler {
	return testHandler(map[string]string{
		"OPENAI_BASE_URL": f.URL + "/v1/",
		"OPENAI_API_KEY":  "sk-test",
		"OPENAI_MODELS":   "m1=8000",
	})
}

// Replay the message returned by the provider exactly as the daemon would.
func assistant(t *testing.T, id, message string) proto.Message {
	t.Helper()
	r := parseResponse([]byte(`{"choices":[{"message":` + message + `}]}`))
	if r.Error != nil {
		t.Fatal(r.Error.Message)
	}
	return proto.Message{Role: "assistant", Text: r.Text, Command: r.Command, Wait: r.Wait, CallID: id, Opaque: r.Opaque}
}

func strp(s string) *string { return &s }

const toolCallResponse = `{
  "id": "chatcmpl-1",
  "object": "chat.completion",
  "choices": [{
    "index": 0,
    "finish_reason": "tool_calls",
    "message": {
      "role": "assistant",
      "content": "Listing files.",
      "tool_calls": [{"id": "call_abc", "type": "function", "function": {"name": "sh", "arguments": "{\"command\":\"ls -la\"}"}}]
    }
  }],
  "usage": {"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110, "prompt_tokens_details": {"cached_tokens": 40}}
}`

const textResponse = `{
  "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "done"}}],
  "usage": {"prompt_tokens": 5, "completion_tokens": 1, "total_tokens": 6}
}`

func baseRequest() proto.CompleteRequest {
	return proto.CompleteRequest{
		Protocol: proto.Version,
		Type:     "complete",
		Model:    "m1",
		System:   []proto.Segment{{Text: "one"}, {Text: "two"}, {Text: "three"}},
		Tools:    []proto.Tool{proto.ShTool()},
		Messages: []proto.Message{{Role: "user", Content: "hello"}},
	}
}

func messagesOf(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, ok := body["messages"].([]any)
	if !ok {
		t.Fatalf("messages missing: %v", body)
	}
	var out []map[string]any
	for _, m := range raw {
		out = append(out, m.(map[string]any))
	}
	return out
}

func TestDescribeFromSetting(t *testing.T) {
	d := testHandler(map[string]string{"OPENAI_MODELS": "a=8000,b"}).Describe()
	if d.Error != nil {
		t.Fatalf("unexpected error: %v", d.Error.Message)
	}
	if len(d.Models) != 2 || d.Models[0].ID != "a" || d.Models[0].ContextTokens != 8000 ||
		d.Models[1].ID != "b" || d.Models[1].ContextTokens != 0 {
		t.Fatalf("models = %+v", d.Models)
	}
	for _, m := range d.Models {
		mt, ok := m.Options["max_tokens"]
		if !ok || mt.Type != "integer" || mt.Min == nil || *mt.Min != 1 || mt.Max == nil || *mt.Max != 1000000 {
			t.Errorf("%s max_tokens option = %+v", m.ID, mt)
		}
		re, ok := m.Options["reasoning_effort"]
		if !ok || len(re.Values) == 0 {
			t.Errorf("%s reasoning_effort option = %+v", m.ID, re)
		}
		for _, want := range []string{"low", "medium", "high"} {
			found := false
			for _, v := range re.Values {
				if v == want {
					found = true
				}
			}
			if !found {
				t.Errorf("%s reasoning_effort lacks %q: %v", m.ID, want, re.Values)
			}
		}
	}
	names := map[string]bool{}
	for _, s := range d.Settings {
		names[s.Name] = true
		if s.Name == "OPENAI_API_KEY" && !s.Secret {
			t.Error("OPENAI_API_KEY must be secret")
		}
	}
	for _, n := range []string{"OPENAI_BASE_URL", "OPENAI_API_KEY", "OPENAI_MODELS"} {
		if !names[n] {
			t.Errorf("setting %s missing", n)
		}
	}

	// Without OPENAI_MODELS the installer must still learn the settings.
	empty := testHandler(map[string]string{}).Describe()
	if empty.Error != nil || len(empty.Models) != 0 || len(empty.Settings) != 3 {
		t.Fatalf("describe without models = %+v", empty)
	}
}

func TestBadModelsSetting(t *testing.T) {
	for _, s := range []string{"a=notanumber", "a=", "=100", "a=0", "a=-5", "a=10,a=20", "a,a"} {
		d := testHandler(map[string]string{"OPENAI_MODELS": s}).Describe()
		if d.Error == nil {
			t.Errorf("OPENAI_MODELS %q: expected an error, got %+v", s, d.Models)
		}
		if len(d.Settings) != 3 {
			t.Errorf("OPENAI_MODELS %q: settings should still be listed", s)
		}
	}
}

func TestRequestShape(t *testing.T) {
	f := newFake(t, 200, textResponse)
	resp := handlerFor(f).Complete(context.Background(), baseRequest())
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s", resp.Error.Message)
	}
	if len(f.bodies) != 1 {
		t.Fatalf("requests = %d", len(f.bodies))
	}
	if f.paths[0] != "POST /v1/chat/completions" {
		t.Errorf("path = %s", f.paths[0])
	}
	if f.auth[0] != "Bearer sk-test" {
		t.Errorf("Authorization = %q", f.auth[0])
	}
	body := f.bodies[0]
	if body["model"] != "m1" {
		t.Errorf("model = %v", body["model"])
	}
	if body["parallel_tool_calls"] != false {
		t.Errorf("parallel_tool_calls = %v", body["parallel_tool_calls"])
	}
	for _, k := range []string{"max_tokens", "max_completion_tokens", "reasoning_effort", "stream"} {
		if _, ok := body[k]; ok {
			t.Errorf("%s sent without being set", k)
		}
	}
	msgs := messagesOf(t, body)
	if len(msgs) != 2 {
		t.Fatalf("messages = %v", msgs)
	}
	if msgs[0]["role"] != "system" || msgs[0]["content"] != "one\n\ntwo\n\nthree" {
		t.Errorf("system message = %v", msgs[0])
	}
	if msgs[1]["role"] != "user" || msgs[1]["content"] != "hello" {
		t.Errorf("user message = %v", msgs[1])
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", body["tools"])
	}
	tool := tools[0].(map[string]any)
	fn, _ := tool["function"].(map[string]any)
	if tool["type"] != "function" || fn["name"] != "sh" || fn["description"] != proto.ShTool().Description {
		t.Errorf("tool = %v", tool)
	}
	params, _ := fn["parameters"].(map[string]any)
	if params["type"] != "object" || params["properties"].(map[string]any)["command"] == nil {
		t.Errorf("tool parameters = %v", fn["parameters"])
	}
	if resp.Text != "done" || resp.Command != nil {
		t.Errorf("response = %+v", resp)
	}

	// No API key (local servers): no Authorization header.
	h := handlerFor(f)
	h.getenv = func(k string) string {
		if k == "OPENAI_BASE_URL" {
			return f.URL + "/v1"
		}
		return ""
	}
	if r := h.Complete(context.Background(), baseRequest()); r.Error != nil {
		t.Fatalf("unexpected error: %s", r.Error.Message)
	}
	if f.auth[1] != "" || f.paths[1] != "POST /v1/chat/completions" {
		t.Errorf("without key: auth %q path %s", f.auth[1], f.paths[1])
	}
}

func TestToolCallMapping(t *testing.T) {
	f := newFake(t, 200, toolCallResponse)
	req := baseRequest()
	req.Messages = append(req.Messages,
		assistant(t, "c1",
			`{"role":"assistant","content":"Checking.","tool_calls":[{"id":"c1","type":"function","function":{"name":"sh","arguments":"{\"command\":\"pwd\"}"}}]}`),
		proto.Message{Role: "tool", CallID: "c1", Content: "/home/agent\n[exit 0]"},
		assistant(t, "c2",
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c2","type":"function","function":{"name":"sh","arguments":"{\"command\":\"echo \\\"a\\\\b\\\"\"}"}}]}`),
		proto.Message{Role: "tool", CallID: "c2", Content: "a\\b"},
	)
	resp := handlerFor(f).Complete(context.Background(), req)
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s", resp.Error.Message)
	}
	if resp.Command == nil || *resp.Command != "ls -la" {
		t.Fatalf("command = %v", resp.Command)
	}
	if resp.Text != "Listing files." {
		t.Errorf("text = %q", resp.Text)
	}

	msgs := messagesOf(t, f.bodies[0])
	if len(msgs) != 6 {
		t.Fatalf("messages = %v", msgs)
	}
	check := func(m map[string]any, text any, id, command string) {
		t.Helper()
		if m["role"] != "assistant" || m["content"] != text {
			t.Errorf("assistant = %v", m)
		}
		calls, _ := m["tool_calls"].([]any)
		if len(calls) != 1 {
			t.Fatalf("tool_calls = %v", m["tool_calls"])
		}
		call := calls[0].(map[string]any)
		fn := call["function"].(map[string]any)
		if call["id"] != id || call["type"] != "function" || fn["name"] != "sh" {
			t.Errorf("tool call = %v", call)
		}
		argStr, ok := fn["arguments"].(string)
		if !ok {
			t.Fatalf("arguments must be a JSON string, got %T", fn["arguments"])
		}
		var args map[string]string
		if err := json.Unmarshal([]byte(argStr), &args); err != nil || args["command"] != command {
			t.Errorf("arguments = %q (%v)", argStr, err)
		}
	}
	check(msgs[2], "Checking.", "c1", "pwd")
	check(msgs[4], nil, "c2", `echo "a\b"`)
	if msgs[3]["role"] != "tool" || msgs[3]["tool_call_id"] != "c1" || msgs[3]["content"] != "/home/agent\n[exit 0]" {
		t.Errorf("tool message = %v", msgs[3])
	}
	if msgs[5]["tool_call_id"] != "c2" || msgs[5]["content"] != "a\\b" {
		t.Errorf("tool message = %v", msgs[5])
	}

	// Some servers return arguments as an object rather than a string.
	g := newFake(t, 200, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"x","type":"function","function":{"name":"sh","arguments":{"command":"date"}}}]}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	r := handlerFor(g).Complete(context.Background(), baseRequest())
	if r.Error != nil || r.Command == nil || *r.Command != "date" || r.Text != "" {
		t.Errorf("object arguments: %+v %v", r, r.Error)
	}

	// Unparseable arguments are an error, not an empty command.
	b := newFake(t, 200, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"x","type":"function","function":{"name":"sh","arguments":"{not json"}}]}}]}`)
	if r := handlerFor(b).Complete(context.Background(), baseRequest()); r.Error == nil || r.Command != nil {
		t.Errorf("bad arguments: %+v", r)
	}
}

func TestOpaqueReplay(t *testing.T) {
	const reply = `{"choices":[{"index":0,"message":{"role":"assistant","content":"","reasoning_content":"Let me think about it.","provider_extra":{"sig":"abc=="},"tool_calls":[{"id":"call_provider","type":"function","function":{"name":"sh","arguments":"{\"command\":\"uptime\"}"}}]}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`
	f := newFake(t, 200, reply)
	h := handlerFor(f)
	first := h.Complete(context.Background(), baseRequest())
	if first.Error != nil {
		t.Fatalf("unexpected error: %s", first.Error.Message)
	}
	if first.Command == nil || *first.Command != "uptime" {
		t.Fatalf("command = %v", first.Command)
	}
	var opaque map[string]any
	if err := json.Unmarshal(first.Opaque, &opaque); err != nil {
		t.Fatalf("opaque is not a JSON object: %v: %s", err, first.Opaque)
	}
	if opaque["reasoning_content"] != "Let me think about it." {
		t.Fatalf("opaque = %s", first.Opaque)
	}

	// The daemon stores the reply with its own call_id and sends it back.
	req := baseRequest()
	req.Messages = append(req.Messages,
		proto.Message{Role: "assistant", Text: first.Text, Command: first.Command, CallID: "call-1", Opaque: first.Opaque},
		proto.Message{Role: "tool", CallID: "call-1", Content: "up 3 days"},
	)
	if r := h.Complete(context.Background(), req); r.Error != nil {
		t.Fatalf("unexpected error: %s", r.Error.Message)
	}
	msgs := messagesOf(t, f.bodies[1])
	if len(msgs) != 4 {
		t.Fatalf("messages = %v", msgs)
	}
	got := msgs[2]
	// Every provider field is replayed unchanged...
	want := map[string]any{}
	json.Unmarshal(first.Opaque, &want)
	for k, v := range want {
		if k == "tool_calls" {
			continue
		}
		gv, _ := json.Marshal(got[k])
		wv, _ := json.Marshal(v)
		if !bytes.Equal(gv, wv) {
			t.Errorf("field %s = %s, want %s", k, gv, wv)
		}
	}
	if len(got) != len(want) {
		t.Errorf("replayed message has fields %v, want %v", got, want)
	}
	// ...except the tool call id, which must pair with the daemon's tool message.
	calls := got["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("tool_calls = %v", calls)
	}
	call := calls[0].(map[string]any)
	if call["id"] != "call-1" || call["function"].(map[string]any)["arguments"] != `{"command":"uptime"}` {
		t.Errorf("replayed tool call = %v", call)
	}
	if msgs[3]["tool_call_id"] != "call-1" {
		t.Errorf("tool message = %v", msgs[3])
	}

	// A text-only reply's opaque is replayed exactly.
	g := newFake(t, 200, `{"choices":[{"message":{"role":"assistant","content":"hi","reasoning_content":"r"}}]}`)
	hg := handlerFor(g)
	r1 := hg.Complete(context.Background(), baseRequest())
	req2 := baseRequest()
	req2.Messages = append(req2.Messages, proto.Message{Role: "assistant", Text: r1.Text, Opaque: r1.Opaque}, proto.Message{Role: "user", Content: "again"})
	hg.Complete(context.Background(), req2)
	m := messagesOf(t, g.bodies[1])[2]
	if m["reasoning_content"] != "r" || m["content"] != "hi" || len(m) != 3 {
		t.Errorf("replayed text message = %v", m)
	}
}

func TestUsageMapping(t *testing.T) {
	f := newFake(t, 200, toolCallResponse)
	resp := handlerFor(f).Complete(context.Background(), baseRequest())
	want := proto.Usage{InputTokens: 60, OutputTokens: 10, CacheReadTokens: 40, CacheWriteTokens: 0}
	if resp.Usage != want {
		t.Fatalf("usage = %+v, want %+v", resp.Usage, want)
	}
	g := newFake(t, 200, textResponse) // no prompt_tokens_details
	if u := handlerFor(g).Complete(context.Background(), baseRequest()).Usage; u != (proto.Usage{InputTokens: 5, OutputTokens: 1}) {
		t.Fatalf("usage without details = %+v", u)
	}
}

func TestHTTPErrorBecomesError(t *testing.T) {
	f := newFake(t, 429, `{"error":{"message":"Rate limit reached","type":"requests"}}`)
	resp := handlerFor(f).Complete(context.Background(), baseRequest())
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "429") || !strings.Contains(resp.Error.Message, "Rate limit reached") {
		t.Fatalf("error = %+v", resp.Error)
	}
	if resp.Command != nil {
		t.Errorf("command set on error")
	}

	// An error object in a 200 response is still an error.
	g := newFake(t, 200, `{"error":{"message":"upstream failed"}}`)
	if r := handlerFor(g).Complete(context.Background(), baseRequest()); r.Error == nil || !strings.Contains(r.Error.Message, "upstream failed") {
		t.Fatalf("200 error = %+v", r.Error)
	}

	// No choices is an error.
	e := newFake(t, 200, `{"choices":[]}`)
	if r := handlerFor(e).Complete(context.Background(), baseRequest()); r.Error == nil {
		t.Fatal("expected error for empty choices")
	}

	// Unreachable server.
	h := testHandler(map[string]string{"OPENAI_BASE_URL": "http://127.0.0.1:1"})
	if r := h.Complete(context.Background(), baseRequest()); r.Error == nil {
		t.Fatal("expected error for unreachable server")
	}
}

// OpenRouter reports a host that fails partway through an answer with status
// 200 and what was generated so far. It must be retried, not end the run.
func TestFailureMidAnswer(t *testing.T) {
	for _, c := range []struct{ choice, want string }{
		{`{"finish_reason":"error","message":{"role":"assistant","content":null,"reasoning":"Let me"}}`, "partway"},
		{`{"finish_reason":"error","error":{"code":502,"message":"host disconnected"},"message":{"role":"assistant","content":"Half an"}}`, "host disconnected"},
		{`{"finish_reason":"error","message":{"role":"assistant","content":null,"tool_calls":[{"id":"c","function":{"name":"sh","arguments":"{\"command\":\"ls\"}"}}]}}`, "partway"},
	} {
		r := handlerFor(newFake(t, 200, `{"choices":[`+c.choice+`]}`)).Complete(context.Background(), baseRequest())
		if r.Error == nil || r.Error.Kind != "" || !strings.Contains(r.Error.Message, c.want) || r.Command != nil || r.Text != "" {
			t.Errorf("%s: got %+v", c.choice, r)
		}
	}
}

func TestOptionsPassThrough(t *testing.T) {
	f := newFake(t, 200, textResponse)
	req := baseRequest()
	// Options arrive from JSON, so numbers are float64.
	req.Options = map[string]any{"max_tokens": float64(4096), "reasoning_effort": "high"}
	if r := handlerFor(f).Complete(context.Background(), req); r.Error != nil {
		t.Fatalf("unexpected error: %s", r.Error.Message)
	}
	body := f.bodies[0]
	if body["max_tokens"] != float64(4096) || body["reasoning_effort"] != "high" {
		t.Errorf("options in body: max_tokens=%v reasoning_effort=%v", body["max_tokens"], body["reasoning_effort"])
	}

	for _, bad := range []map[string]any{
		{"max_tokens": "lots"},
		{"max_tokens": 1.5},
		{"reasoning_effort": 3.0},
	} {
		req.Options = bad
		if r := handlerFor(f).Complete(context.Background(), req); r.Error == nil {
			t.Errorf("options %v: expected error", bad)
		}
	}
}

func TestServeDescribe(t *testing.T) {
	var out bytes.Buffer
	if err := proto.ServeIO(testHandler(map[string]string{"OPENAI_MODELS": "a=8000"}), strings.NewReader(`{"protocol":1,"type":"describe"}`), &out); err != nil {
		t.Fatal(err)
	}
	var d proto.DescribeResponse
	if err := json.Unmarshal(out.Bytes(), &d); err != nil || d.Protocol != 1 || len(d.Models) != 1 {
		t.Fatalf("describe over protocol = %s (%v)", out.Bytes(), err)
	}
}

func TestContextOverflowKind(t *testing.T) {
	for _, body := range []string{
		`{"error":{"message":"This model's maximum context length is 8192 tokens. However, your messages resulted in 9000 tokens.","type":"invalid_request_error","code":"context_length_exceeded"}}`,
		`{"error":{"message":"This model's maximum context length is 8192 tokens.","type":"BadRequestError"}}`,
	} {
		f := newFake(t, 400, body)
		if r := handlerFor(f).Complete(context.Background(), baseRequest()); r.Error == nil || r.Error.Kind != proto.ErrContextOverflow {
			t.Fatalf("%s: got %+v", body, r.Error)
		}
	}
}

// Half an answer is neither run nor taken as the last word.
func TestCutOff(t *testing.T) {
	for _, message := range []string{
		`{"role":"assistant","content":null,"tool_calls":[{"id":"c","function":{"name":"sh","arguments":"{\"command\":\"cat > a <<E"}}]}`,
		`{"role":"assistant","content":null,"tool_calls":[{"id":"c","function":{"name":"sh","arguments":"{\"command\":\"ls\"}"}}]}`,
		`{"role":"assistant","content":"I will now"}`,
		`{"role":"assistant","content":null,"reasoning":"Let me"}`,
	} {
		r := parseResponse([]byte(`{"choices":[{"finish_reason":"length","message":` + message + `}],"usage":{"completion_tokens":9}}`))
		if r.Error == nil || r.Error.Kind != proto.ErrCutOff || r.Command != nil || r.Usage.OutputTokens != 9 {
			t.Errorf("%s: %+v %v", message, r, r.Error)
		}
	}
}

// OpenRouter answers 403 both to a request it will never take and to a key whose
// limit is spent, which a top-up mends. Only the first ends the run.
func TestRefusedContent(t *testing.T) {
	for body, kind := range map[string]string{
		`{"error":{"code":403,"message":"flagged","metadata":{"reasons":["violence"],"flagged_input":"some words"}}}`:                   proto.ErrInvalidRequest,
		`{"error":{"code":403,"message":"Request blocked: prompt injection patterns detected","metadata":{"patterns":["ignore all"]}}}`: proto.ErrInvalidRequest,
		`{"error":{"code":403,"message":"Key limit exceeded (total limit)"}}`:                                                           "",
		`{"error":{"code":403,"message":"Budget limit exceeded","metadata":{"limit_source":"openrouter_key_limit"}}}`:                   "",
		`Forbidden`: "",
		`{"error":{"code":403,"message":"flagged","metadata":{"error_type": "refusal","provider_code":"cyber_policy"}}}`: proto.ErrInvalidRequest,
		`{"error":{"code":403,"message":"flagged","metadata":{"error_type":"content_policy_violation"}}}`:                proto.ErrInvalidRequest,
		`{"error":{"code":403,"message":"no rights","metadata":{"error_type":"permission_denied"}}}`:                     "",
		`{"error":{"code":403,"message":"no rights","metadata":"refusal"}}`:                                              "",
	} {
		if r := handlerFor(newFake(t, 403, body)).Complete(t.Context(), baseRequest()); r.Error == nil || r.Error.Kind != kind || !strings.HasPrefix(r.Error.Message, "HTTP 403: ") {
			t.Errorf("%s: %+v", body, r.Error)
		}
	}
	// A refusal after some text has come arrives with status 200, of the whole or of the choice.
	for _, body := range []string{`{"error":%s}`, `{"choices":[{"finish_reason":"error","message":{"content":"Let"},"error":%s}]}`} {
		for mark, want := range map[string]proto.Error{
			"refusal":              {Kind: proto.ErrInvalidRequest, Message: "HTTP 403: flagged"},
			"provider_unavailable": {Message: "API error: flagged"},
		} {
			r := parseResponse(fmt.Appendf(nil, body, `{"code":403,"message":"flagged","metadata":{"error_type":"`+mark+`"}}`))
			if r.Error == nil || *r.Error != want {
				t.Errorf("%s %s: %+v", body, mark, r.Error)
			}
		}
	}
	// A filter that leaves nothing of the answer refuses too. Words of refusal are an answer.
	for message, kind := range map[string]string{`{"content":null}`: proto.ErrInvalidRequest, `{"content":"","refusal":"No."}`: "", `{"content":"Half"}`: ""} {
		r := parseResponse([]byte(`{"choices":[{"finish_reason":"content_filter","message":` + message + `}],"usage":{"prompt_tokens":9}}`))
		if r.Usage.InputTokens != 9 || (r.Error != nil) != (kind != "") || r.Error != nil && r.Error.Kind != kind {
			t.Errorf("%s: %+v %v", message, r, r.Error)
		}
	}
}

// A 400 that is not an overflow is invalid_request, which the daemon does
// not retry; other failures carry no kind.
func TestInvalidRequestKind(t *testing.T) {
	f := newFake(t, 400, `{"error":{"message":"invalid model"}}`)
	if r := handlerFor(f).Complete(context.Background(), baseRequest()); r.Error == nil || r.Error.Kind != "invalid_request" || !strings.Contains(r.Error.Message, "invalid model") {
		t.Fatalf("other 400: %+v", r.Error)
	}
	f = newFake(t, 503, `{"error":{"message":"overloaded"}}`)
	if r := handlerFor(f).Complete(context.Background(), baseRequest()); r.Error == nil || r.Error.Kind != "" {
		t.Fatalf("503 given a kind: %+v", r.Error)
	}
}

// The sh call's wait argument passes through unchanged in both directions,
// and a call without one stays unchanged.
func TestWaitArgument(t *testing.T) {
	f := newFake(t, 200, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"x","type":"function","function":{"name":"sh","arguments":"{\"command\":\"make\",\"wait\":600}"}}]}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	req := baseRequest()
	req.Messages = append(req.Messages,
		assistant(t, "c1",
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"sh","arguments":"{\"command\":\"make\",\"wait\":600}"}}]}`),
		proto.Message{Role: "tool", CallID: "c1", Content: "ok"},
		assistant(t, "c2",
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c2","type":"function","function":{"name":"sh","arguments":"{\"command\":\"ls\"}"}}]}`),
		proto.Message{Role: "tool", CallID: "c2", Content: "ok"},
	)
	resp := handlerFor(f).Complete(context.Background(), req)
	if resp.Error != nil || resp.Command == nil || *resp.Command != "make" || string(resp.Wait) != "600" {
		t.Fatalf("response %+v", resp)
	}
	msgs := messagesOf(t, f.bodies[0])
	args := func(m map[string]any) any {
		return m["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"]
	}
	if got := args(msgs[2]); got != `{"command":"make","wait":600}` {
		t.Errorf("arguments with wait = %v", got)
	}
	if got := args(msgs[4]); got != `{"command":"ls"}` {
		t.Errorf("arguments without wait = %v", got)
	}
}

func TestDescribeCaching(t *testing.T) {
	d := testHandler(map[string]string{"OPENAI_MODELS": "a"}).Describe()
	if !strings.Contains(d.Caching, "no cache markers") || !strings.Contains(d.Caching, "cache_write_tokens is always 0") {
		t.Fatalf("caching %q", d.Caching)
	}
}

func TestMissingHistory(t *testing.T) {
	f := newFake(t, 200, toolCallResponse)
	for _, raw := range []string{"", "null", `{"role":"assistant"}`, `{"tool_calls":[null]}`} {
		req := baseRequest()
		req.Messages = append(req.Messages, proto.Message{Role: "assistant", Command: strp("pwd"), CallID: "1", Opaque: json.RawMessage(raw)})
		resp := handlerFor(f).Complete(context.Background(), req)
		if resp.Error == nil || resp.Error.Kind != proto.ErrInvalidRequest || len(f.paths) != 0 {
			t.Fatalf("history %q: %+v", raw, resp)
		}
	}
}

// Images follow their message's text; without them content stays a string.
func TestImages(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(png)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := buildRequest(proto.CompleteRequest{Messages: []proto.Message{{Role: "user", Content: "hi"}, {Role: "user", Content: "look", Images: []proto.Image{{File: "inbox/a.png", MediaType: "image/png", Data: data}}}}})
	if err != nil {
		t.Fatal(err)
	}
	var body struct{ Messages json.RawMessage }
	json.Unmarshal(raw, &body)
	if want := `[{"content":"hi","role":"user"},{"content":[{"text":"look","type":"text"},{"text":"inbox/a.png:","type":"text"},{"image_url":{"detail":"high","url":"data:image/png;base64,` + png + `"},"type":"image_url"}],"role":"user"}]`; string(body.Messages) != want {
		t.Fatalf("messages %s", body.Messages)
	}
}

// A reply that is all hidden reasoning is an empty reply, not an error.
func TestEmptyReply(t *testing.T) {
	r := parseResponse([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":null,"refusal":null,"reasoning":"Let's zoom."}}],"usage":{"completion_tokens":835}}`))
	if r.Error != nil || r.Text != "" || r.Command != nil || r.Usage.OutputTokens != 835 {
		t.Fatalf("%+v %v", r, r.Error)
	}
}

func TestServiceTier(t *testing.T) {
	reply := func(tier string) string {
		return `{"service_tier":` + tier + `,"choices":[{"message":{"role":"assistant","content":"done"}}],"usage":{"completion_tokens":9}}`
	}
	ask := func(f *fakeServer, allowed string, options map[string]any) proto.CompleteResponse {
		req := baseRequest()
		req.Options = options
		return testHandler(map[string]string{"OPENAI_BASE_URL": f.URL, "SERVICE_TIERS": allowed}).Complete(t.Context(), req)
	}
	// Not every server gives a string.
	for given, want := range map[string]string{`"default"`: "default", `null`: "", `3`: ""} {
		f := newFake(t, 200, reply(given))
		if r := ask(f, "", nil); r.Error != nil || r.Usage.Tier != want {
			t.Errorf("%s: %+v %v", given, r.Usage, r.Error)
		}
		if _, sent := f.bodies[0]["service_tier"]; sent {
			t.Error("tier sent without being set")
		}
	}
	f := newFake(t, 200, reply(`"default"`))
	if r := ask(f, "", map[string]any{"service_tier": "flex"}); r.Error != nil || f.bodies[0]["service_tier"] != "flex" {
		t.Errorf("%v %v", r.Error, f.bodies[0]["service_tier"])
	}
	if r := ask(f, "", map[string]any{"service_tier": "cheap"}); r.Error == nil || r.Error.Kind != proto.ErrInvalidRequest || len(f.bodies) != 1 {
		t.Errorf("%+v, %d requests", r.Error, len(f.bodies))
	}
	if r := ask(f, "flex", map[string]any{"service_tier": "priority"}); f.bodies[1]["service_tier"] != "flex" || r.Error == nil || r.Error.Kind != proto.ErrWrongTier || r.Usage.OutputTokens != 9 {
		t.Errorf("%+v %v", r, f.bodies[1]["service_tier"])
	}
	// OpenRouter's code is the status; the host's own error is nested.
	f = newFake(t, 429, `{"error":{"code":429,"message":"Provider returned error","metadata":{"raw":"{\"error\":{\"code\":\"flex_unavailable\"}}"}}}`)
	if r := ask(f, "flex", nil); r.Error == nil || r.Error.Kind != "" || !strings.Contains(r.Error.Message, "no spare capacity") {
		t.Errorf("%+v", r.Error)
	}
	d := testHandler(map[string]string{"OPENAI_MODELS": "a", "SERVICE_TIERS": "flex"}).Describe()
	if v := d.Models[0].Options["service_tier"].Values; len(v) != 1 || v[0] != "flex" {
		t.Errorf("advertised %v", v)
	}
	if d := testHandler(map[string]string{"OPENAI_MODELS": "a", "SERVICE_TIERS": "cheap"}).Describe(); d.Error == nil {
		t.Error("invalid SERVICE_TIERS described without an error")
	}
}
