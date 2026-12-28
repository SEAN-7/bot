// Command openai-compatible is a provider plugin for OpenAI-compatible Chat
// Completions endpoints (OpenAI, vLLM, Ollama, OpenRouter, llama.cpp and
// others), speaking protocol version 1 from internal/proto.
//
// API research, 2026-10-11. platform.openai.com/docs/api-reference returned
// HTTP 403 to automated fetches, so the field definitions below were taken from
// the OpenAI Python SDK types, which are generated from OpenAI's OpenAPI spec
// (main branch, fetched 2026-10-11), and from OpenAI's guides at
// developers.openai.com:
//
//   - https://github.com/openai/openai-python/blob/main/src/openai/types/chat/completion_create_params.py
//   - https://github.com/openai/openai-python/blob/main/src/openai/types/shared/reasoning_effort.py
//   - https://github.com/openai/openai-python/blob/main/src/openai/types/completion_usage.py
//   - https://github.com/openai/openai-python/blob/main/src/openai/types/chat/chat_completion_assistant_message_param.py
//   - https://github.com/openai/openai-python/blob/main/src/openai/types/chat/chat_completion_tool_message_param.py
//   - https://github.com/openai/openai-python/blob/main/src/openai/types/chat/chat_completion_message_function_tool_call.py
//   - https://developers.openai.com/api/docs/guides/function-calling
//   - https://developers.openai.com/api/docs/guides/reasoning
//   - https://docs.ollama.com/api/openai-compatibility
//   - https://openrouter.ai/docs/api/reference/parameters
//
// Findings:
//
//   - Tools: tools: [{"type":"function","function":{"name","description",
//     "parameters"}}], where parameters is a JSON Schema object. "strict" is
//     optional; Chat Completions is non-strict by default. It is not sent,
//     because strict mode needs additionalProperties:false and is not
//     universally supported by compatible servers.
//   - Response tool calls: choices[0].message.tool_calls: [{"id","type":
//     "function","function":{"name","arguments"}}]. arguments is a string of
//     JSON that the model may get wrong, so it is validated. Some compatible
//     servers return arguments as an object, which is also accepted.
//   - Assistant message: {"role":"assistant","content","tool_calls"}. content
//     is "Required unless tool_calls or function_call is specified" and may
//     be null.
//   - Tool message: {"role":"tool","tool_call_id","content"}, all required.
//   - parallel_tool_calls (bool, default true): "Whether to enable parallel
//     function calling during tool use". Always sent as false. Ollama does not
//     document it and ignores unknown fields, and the plugin uses only the
//     first tool call either way.
//   - reasoning_effort (top level in Chat Completions; reasoning.effort is the
//     Responses API form): "Currently supported values are none, minimal,
//     low, medium, high, xhigh, and max ... Not all reasoning models support
//     every value." The guide adds that some current models reject none and
//     minimal. OpenRouter documents none, minimal, low, medium, high and
//     xhigh. Ollama maps names per model. The option exposes low, medium and
//     high, the values that every source accepts, and the field is sent only
//     when the option is set.
//   - max_tokens vs max_completion_tokens: OpenAI documents max_tokens as
//     "deprecated in favor of max_completion_tokens, and ... not compatible
//     with o-series models". max_completion_tokens is "An upper bound ...
//     including visible output tokens and reasoning tokens". Ollama documents
//     only max_tokens. vLLM and OpenRouter accept both. The plugin sends
//     max_tokens, the name every compatible server accepts, and only when the
//     option is set. On OpenAI's own reasoning models, leave the option unset;
//     setting it gives a visible 400 rather than being silently ignored.
//   - service_tier (checked 2026-12-23): OpenAI and OpenRouter take default,
//     flex, priority (or fast) and ultrafast, and report the tier served in
//     the response's service_tier. OpenRouter's can be null, and a model
//     without a flex endpoint is served at standard rates.
//   - Usage: usage.prompt_tokens, usage.completion_tokens, usage.total_tokens,
//     and usage.prompt_tokens_details.cached_tokens ("Cached tokens present in
//     the prompt", included in prompt_tokens). Input is reported as
//     prompt_tokens - cached_tokens, cache read as cached_tokens, and output
//     as completion_tokens, which includes reasoning tokens. The SDK also
//     lists prompt_tokens_details.cache_write_tokens ("The unadjusted number
//     of prompt tokens written to cache"). It is not mapped, because its
//     relation to prompt_tokens is undocumented and cache_write_tokens stays 0.
//   - Errors: non-2xx responses carry {"error":{"message",...}}. Some
//     compatible servers also return an error object with status 200.
//     OpenRouter marks a host that failed partway through an answer with
//     finish_reason "error", sometimes with an error object in the choice.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"

	"github.com/SEAN-7/bot/internal/proto"
	"github.com/SEAN-7/bot/plugins/internal/images"
	"github.com/SEAN-7/bot/plugins/internal/openaiopts"
	"github.com/SEAN-7/bot/plugins/internal/tiers"
)

const defaultBaseURL = "https://api.openai.com/v1"

type handler struct {
	getenv func(string) string
	client *http.Client
}

func main() {
	proto.Serve(handler{getenv: os.Getenv, client: http.DefaultClient})
}

func intp(n int) *int { return &n }

var settings = []proto.Setting{
	{Name: "OPENAI_BASE_URL", Description: "Base URL of the OpenAI-compatible API, up to and including /v1 (default " + defaultBaseURL + "). Requests go to <base>/chat/completions."},
	{Name: "OPENAI_API_KEY", Description: "API key, sent as a Bearer token. Leave empty for servers that need none.", Secret: true},
	{Name: "OPENAI_MODELS", Description: "Comma-separated model ids, each optionally with its context size in tokens, for example gpt-5=400000,llama3. Compatible endpoints do not report context sizes; a size given here is shown to agents choosing a model. +images at the end of an entry sends that model JPEG and PNG images, for example gpt-5=400000+images."},
}

func modelOptions(tier tiers.Policy) map[string]proto.Option {
	return map[string]proto.Option{
		"max_tokens": {
			Description: "Maximum tokens to generate, sent as max_tokens. Leave unset for OpenAI reasoning models, which accept only max_completion_tokens.",
			Type:        "integer",
			Min:         intp(1),
			Max:         intp(1000000),
		},
		"reasoning_effort": {
			Description: "Reasoning effort for reasoning models, sent as reasoning_effort.",
			Values:      []any{"low", "medium", "high"},
		},
		"service_tier": tier.Option("Processing tier, sent as service_tier. What a server makes of it varies."),
	}
}

// caching is the describe text for agents. Checked 2026-10-16 against
// OpenAI's prompt-caching guide (developers.openai.com).
const caching = "Prompt caching: this plugin sends no cache markers. Each call is one system message holding the system segments (the system prompt with your owner's instructions, then README.md, joined by blank lines), then the conversation; any caching is the server's. OpenAI caches prompt prefixes automatically on supported models: on GPT-5.6 and later, prefixes of at least 1,024 tokens, kept at least 30 minutes after their last use, with cache reads at 0.1x the input price; on earlier models the minimum and the discount depend on the model, and an entry usually lasts 5 to 10 minutes without use. A change early in the prompt, such as to README.md, means everything after it is no longer a cached prefix. What the server read from its cache is reported as cache_read_tokens; cache_write_tokens is always 0 from this plugin, even where the server charges for writes. Other servers differ (vLLM caches prefixes when prefix caching is enabled; llama.cpp and Ollama depend on their settings): compare input_tokens and cache_read_tokens in your journal to see what yours does."

func (h handler) Describe() proto.DescribeResponse {
	d := proto.DescribeResponse{Settings: settings, Models: []proto.Model{}, Caching: caching}
	tier, tierErr := tiers.Service(h.getenv("SERVICE_TIERS"))
	models, err := openaiopts.Models(h.getenv("OPENAI_MODELS"), modelOptions(tier))
	if err == nil {
		err = tierErr
	}
	if err != nil {
		d.Error = &proto.Error{Message: err.Error()}
		return d
	}
	d.Models = models
	return d
}

// Wire types.

type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type responseMessage struct {
	Content   json.RawMessage `json:"content"`
	Refusal   string          `json:"refusal"`
	ToolCalls []toolCall      `json:"tool_calls"`
}

type apiError struct {
	Message  string `json:"message"`
	Code     any    `json:"code"`
	Metadata any    `json:"metadata"`
}

// refused recognises OpenRouter's marks for a request that a provider will not
// answer because of what it says.
func (e *apiError) refused() bool {
	m, _ := e.Metadata.(map[string]any)
	return m["error_type"] == "refusal" || m["error_type"] == "content_policy_violation"
}

// failure is an error that came with status 200.
func (e *apiError) failure() proto.CompleteResponse {
	if e.refused() {
		return proto.CompleteResponse{Error: &proto.Error{Kind: proto.ErrInvalidRequest, Message: "HTTP 403: " + e.Message}}
	}
	return fail("API error: %s", e.Message)
}

// overflow recognises "request exceeds the context window" errors, which a
// retry cannot fix, from OpenAI and common compatible servers.
func (e *apiError) overflow() bool {
	m := strings.ToLower(e.Message)
	return e.Code == "context_length_exceeded" || strings.Contains(m, "maximum context length") || strings.Contains(m, "context length exceeded")
}

type chatResponse struct {
	Choices []struct {
		Message      json.RawMessage `json:"message"`
		FinishReason string          `json:"finish_reason"`
		Error        *apiError       `json:"error"`
	} `json:"choices"`
	Usage struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Tier  any       `json:"service_tier"` // a string or null from the servers above
	Error *apiError `json:"error"`
}

func fail(format string, args ...any) proto.CompleteResponse {
	return proto.CompleteResponse{Error: &proto.Error{Message: fmt.Sprintf(format, args...)}}
}

func (h handler) Complete(ctx context.Context, req proto.CompleteRequest) proto.CompleteResponse {
	tier, err := tiers.Service(h.getenv("SERVICE_TIERS"))
	if err == nil {
		req.Options, err = tier.Apply(req.Options)
	}
	if err != nil {
		return proto.CompleteResponse{Error: &proto.Error{Kind: proto.ErrInvalidRequest, Message: err.Error()}}
	}
	return tier.Check(images.Retry(req, func(req proto.CompleteRequest) proto.CompleteResponse { return h.complete(ctx, req) }))
}

func (h handler) complete(ctx context.Context, req proto.CompleteRequest) proto.CompleteResponse {
	body, err := buildRequest(req)
	if err != nil {
		return proto.CompleteResponse{Error: &proto.Error{Kind: proto.ErrInvalidRequest, Message: err.Error()}}
	}
	base := strings.TrimRight(h.getenv("OPENAI_BASE_URL"), "/")
	if base == "" {
		base = defaultBaseURL
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return fail("building request: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if key := h.getenv("OPENAI_API_KEY"); key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	httpResp, err := h.client.Do(httpReq)
	if err != nil {
		return fail("request failed: %v", err)
	}
	defer httpResp.Body.Close()
	data, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return fail("reading response (HTTP %d): %v", httpResp.StatusCode, err)
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode > 299 {
		var e chatResponse
		message := clip(string(data), 2000)
		if json.Unmarshal(data, &e) == nil && e.Error != nil && e.Error.Message != "" {
			message = e.Error.Message
		}
		// The code itself, or the host's own error inside OpenRouter's.
		if bytes.Contains(data, []byte(tiers.FlexUnavailable)) && !strings.Contains(message, tiers.FlexUnavailable) {
			message += " (" + tiers.FlexUnavailable + ")"
		}
		resp := fail("HTTP %d: %s", httpResp.StatusCode, message)
		resp.Error.RetryAfterMS = tiers.RetryAfter(httpResp.Header)
		switch code := httpResp.StatusCode; {
		case e.Error != nil && e.Error.overflow():
			resp.Error.Kind = proto.ErrContextOverflow
		// Some of OpenRouter's hosts answer 415 to an image they cannot take. Its
		// 403 names what it refuses in a request, or is about the key, to retry.
		case code == 400, code == 415, code == 403 && (e.Error != nil && e.Error.refused() || bytes.Contains(data, []byte(`"flagged_input":`)) || bytes.Contains(data, []byte(`"patterns":`))):
			resp.Error.Kind = proto.ErrInvalidRequest
		}
		return resp
	}
	return parseResponse(data)
}

func buildRequest(req proto.CompleteRequest) ([]byte, error) {
	var messages []any
	var system []string
	for _, s := range req.System {
		system = append(system, s.Text)
	}
	if len(system) > 0 {
		messages = append(messages, map[string]any{"role": "system", "content": strings.Join(system, "\n\n")})
	}
	for i, m := range req.Messages {
		switch m.Role {
		case "user":
			messages = append(messages, map[string]any{"role": "user", "content": userContent(m)})
		case "tool":
			messages = append(messages, map[string]any{"role": "tool", "tool_call_id": m.CallID, "content": m.Content})
		case "assistant":
			msg, err := assistantMessage(m)
			if err != nil {
				return nil, fmt.Errorf("message %d: %v", i, err)
			}
			messages = append(messages, msg)
		default:
			return nil, fmt.Errorf("message %d: unknown role %q", i, m.Role)
		}
	}

	var wireTools []any
	for _, t := range req.Tools {
		wireTools = append(wireTools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  t.InputSchema,
			},
		})
	}

	body := map[string]any{
		"model":               req.Model,
		"messages":            messages,
		"tools":               wireTools,
		"parallel_tool_calls": false,
	}
	if v, ok := req.Options["max_tokens"]; ok {
		n, ok := v.(float64)
		if !ok || n != math.Trunc(n) || n < 1 {
			return nil, fmt.Errorf("option max_tokens must be a positive integer, got %v", v)
		}
		body["max_tokens"] = int64(n)
	}
	if v, ok := req.Options["reasoning_effort"]; ok {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("option reasoning_effort must be a string, got %v", v)
		}
		body["reasoning_effort"] = s
	}
	if v, ok := req.Options["service_tier"]; ok {
		body["service_tier"] = v
	}
	return json.Marshal(body)
}

// userContent is plain text unless there are images, because some servers
// take only a string.
func userContent(m proto.Message) any {
	if len(m.Images) == 0 {
		return m.Content
	}
	parts := []any{map[string]any{"type": "text", "text": m.Content}}
	openaiopts.Images(m.Images,
		func(s string) { parts = append(parts, map[string]any{"type": "text", "text": s}) },
		func(url string) {
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url, "detail": openaiopts.Detail}})
		})
	return parts
}

// assistantMessage rebuilds an assistant turn. A stored provider message
// (opaque) is replayed with every field intact, so provider-specific fields
// such as reasoning_content survive. Only tool_calls is adjusted: the daemon
// assigns its own call_id and answers it in the next tool message, so the
// replayed call must carry that id, and only the call that was run is kept.
func assistantMessage(m proto.Message) (any, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(m.Opaque, &fields); err != nil || len(fields) == 0 {
		return nil, fmt.Errorf("missing or invalid Chat Completions history")
	}
	if m.Command == nil {
		if _, ok := fields["tool_calls"]; !ok {
			return m.Opaque, nil
		}
		delete(fields, "tool_calls")
		return fields, nil
	}
	var calls []map[string]json.RawMessage
	if raw, ok := fields["tool_calls"]; ok {
		if err := json.Unmarshal(raw, &calls); err != nil {
			return nil, fmt.Errorf("opaque tool_calls: %v", err)
		}
	}
	if len(calls) == 0 || len(calls[0]["function"]) == 0 || m.CallID == "" {
		return nil, fmt.Errorf("missing tool call in Chat Completions history")
	}
	call := calls[0]
	call["id"] = mustJSON(m.CallID)
	fields["tool_calls"] = mustJSON([]any{call})
	return fields, nil
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func parseResponse(data []byte) proto.CompleteResponse {
	var r chatResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return fail("invalid response: %v: %s", err, clip(string(data), 2000))
	}
	if r.Error != nil {
		return r.Error.failure()
	}
	if len(r.Choices) > 0 && r.Choices[0].Error != nil {
		return r.Choices[0].Error.failure()
	}
	if len(r.Choices) > 0 && r.Choices[0].FinishReason == "error" {
		return fail("the model host failed partway through the answer")
	}
	if len(r.Choices) == 0 || len(r.Choices[0].Message) == 0 {
		return fail("response has no choices: %s", clip(string(data), 2000))
	}
	raw := r.Choices[0].Message
	var msg responseMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return fail("invalid response message: %v", err)
	}

	served, _ := r.Tier.(string)
	resp := proto.CompleteResponse{
		Text:   contentText(msg.Content),
		Opaque: raw,
		Usage: proto.Usage{
			InputTokens:     max(r.Usage.PromptTokens-r.Usage.PromptTokensDetails.CachedTokens, 0),
			OutputTokens:    r.Usage.CompletionTokens,
			CacheReadTokens: r.Usage.PromptTokensDetails.CachedTokens,
			Tier:            served,
		},
	}
	if r.Choices[0].FinishReason == "length" {
		return proto.CutOff(resp.Usage)
	}
	if resp.Text == "" && msg.Refusal != "" {
		resp.Text = msg.Refusal
	}
	if r.Choices[0].FinishReason == "content_filter" && resp.Text == "" && len(msg.ToolCalls) == 0 {
		return proto.CompleteResponse{Usage: resp.Usage, Error: &proto.Error{Kind: proto.ErrInvalidRequest, Message: "a content filter left nothing of the answer"}}
	}
	if len(msg.ToolCalls) > 0 {
		command, wait, err := parseCommand(msg.ToolCalls[0].Function.Arguments)
		if err != nil {
			return fail("tool call %s: %v", msg.ToolCalls[0].Function.Name, err)
		}
		resp.Command, resp.Wait = &command, wait
	}
	return resp
}

// parseCommand reads {"command": "...", "wait": ...} from a tool call's
// arguments, which are normally a JSON-encoded string but are an object on
// some servers. The wait is returned as given, or nil.
func parseCommand(raw json.RawMessage) (string, json.RawMessage, error) {
	args := []byte(raw)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		args = []byte(s)
	}
	var v struct {
		Command *string         `json:"command"`
		Wait    json.RawMessage `json:"wait"`
	}
	if err := json.Unmarshal(args, &v); err != nil {
		return "", nil, fmt.Errorf("arguments are not valid JSON: %v: %s", err, clip(string(args), 500))
	}
	if v.Command == nil {
		return "", nil, fmt.Errorf("arguments have no command: %s", clip(string(args), 500))
	}
	return *v.Command, v.Wait, nil
}

// contentText accepts a string, null, or an array of text parts.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "text" {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
