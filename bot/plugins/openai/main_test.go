package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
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
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-key" || body["store"] != false || body["parallel_tool_calls"] != false || body["previous_response_id"] != nil || body["instructions"] != "system\n\nREADME" || body["max_output_tokens"] != float64(500) || body["reasoning"].(object)["effort"] != "low" || body["include"].([]any)[0] != "reasoning.encrypted_content" {
			t.Errorf("request: %v", body)
		}
		tool := body["tools"].([]any)[0].(object)
		if tool["name"] != "sh" || tool["strict"] != false || tool["parameters"] == nil {
			t.Errorf("tool %v", tool)
		}
		input := body["input"].([]any)
		if len(input) == 1 {
			fmt.Fprintf(w, `{"status":"completed","output":%s,"usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":1200},"output_tokens":90}}`, items)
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
	req := proto.CompleteRequest{Model: "a", System: []proto.Segment{{Text: "system"}, {Text: "README"}}, Tools: []proto.Tool{proto.ShTool()}, Messages: []proto.Message{{Role: "user", Content: "where?"}}, Options: object{"reasoning_effort": "low", "max_output_tokens": 500}}
	a := h.Complete(t.Context(), req)
	if a.Error != nil {
		t.Fatal(a.Error)
	}
	if a.Text != "Checking" || a.Command == nil || *a.Command != "pwd" || string(a.Wait) != "7" || a.Usage != (proto.Usage{InputTokens: 800, CacheReadTokens: 1200, OutputTokens: 90}) {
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
		{200, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, proto.ErrInvalidRequest},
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

func TestToolImage(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	req := proto.CompleteRequest{Messages: []proto.Message{
		{Role: "assistant", CallID: "local", Opaque: json.RawMessage(`{"items":[{"type":"function_call","call_id":"real"}],"call_id":"real"}`)},
		{Role: "tool", CallID: "local", Content: "warning", Stdout: buf.Bytes()},
	}}
	body, err := requestBody(req)
	want := `"output":[{"text":"warning","type":"input_text"},{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(buf.Bytes()) + `","type":"input_image"}]`
	if err != nil || !strings.Contains(string(body), want) {
		t.Fatalf("%s %v", body, err)
	}
	req.Messages[1].Stdout = buf.Bytes()[:35]
	body, err = requestBody(req)
	if err != nil || strings.Contains(string(body), "input_image") || !strings.Contains(string(body), "could not be decoded") {
		t.Fatalf("%s %v", body, err)
	}
}
