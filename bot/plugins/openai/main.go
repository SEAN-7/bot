// Command openai implements stateless OpenAI Responses with function calling.
// https://developers.openai.com/api/docs/guides/reasoning
// https://developers.openai.com/api/docs/guides/function-calling
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/SEAN-7/bot/internal/proto"
	"github.com/SEAN-7/bot/plugins/internal/images"
	"github.com/SEAN-7/bot/plugins/internal/openaiopts"
	"github.com/SEAN-7/bot/plugins/internal/tiers"
)

type handler struct{ endpoint string }

func main() { proto.Serve(handler{"https://api.openai.com/v1/responses"}) }

func (handler) Describe() proto.DescribeResponse {
	minTokens := 1
	tier, tierErr := tiers.Service(os.Getenv("SERVICE_TIERS"))
	models, err := openaiopts.Models(os.Getenv("OPENAI_MODELS"), map[string]proto.Option{
		"reasoning_effort":  {Description: "Reasoning effort. Supported levels depend on the model.", Values: []any{"none", "minimal", "low", "medium", "high", "xhigh", "max"}},
		"max_output_tokens": {Description: "Output token limit including reasoning.", Type: "integer", Min: &minTokens},
		"service_tier":      tier.Option("Processing tier. Supported tiers depend on the model."),
		"cache":             {Description: "Prompt cache, sent as prompt_cache_options: off is mode explicit without breakpoints, short is ttl 30m, long is ttl 12h. Not every model takes it.", Values: []any{"off", "short", "long"}},
	})
	d := proto.DescribeResponse{Models: models, Settings: []proto.Setting{
		{Name: "OPENAI_API_KEY", Description: "OpenAI API key", Secret: true},
		{Name: "OPENAI_MODELS", Description: "Comma-separated Responses model IDs with function calling, optionally id=context_tokens. +images at the end of an entry sends that model JPEG and PNG images, for example gpt-6.2-sol=922000+images"},
	}, Caching: "OpenAI caches matching prompt prefixes automatically without markers. Minimum length, lifetime and discounts depend on the model. Cached input is counted separately in cache_read_tokens. Cache writes are counted separately in cache_write_tokens, which is 0 if OpenAI reports none."}
	if err == nil {
		err = tierErr
	}
	if err != nil {
		d.Error = &proto.Error{Message: err.Error()}
	}
	return d
}

type object = map[string]any

// https://developers.openai.com/api/docs/guides/prompt-caching (2026-12-25):
// in explicit mode, a request without breakpoints neither reads nor writes.
var cacheOptions = map[string]object{"off": {"mode": "explicit"}, "short": {"ttl": "30m"}, "long": {"ttl": "12h"}}

// Keep every output item in order, including encrypted reasoning and message
// phases. The provider's call_id differs from the daemon's local call ID.
type turn struct {
	Items  []json.RawMessage `json:"items"`
	CallID string            `json:"call_id,omitempty"`
}

func requestBody(r proto.CompleteRequest) ([]byte, error) {
	var input []any
	// Not the instructions parameter: models from GPT-6.2 never cache it.
	for _, s := range r.System {
		if s.Text != "" {
			input = append(input, object{"role": "developer", "content": s.Text})
		}
	}
	var prev turn
	var localID string
	for _, m := range r.Messages {
		switch m.Role {
		case "user":
			input = append(input, object{"role": "user", "content": m.Content})
			if len(m.Images) == 0 {
				break
			}
			var parts []object
			openaiopts.Images(m.Images,
				func(s string) { parts = append(parts, object{"type": "input_text", "text": s}) },
				func(url string) {
					parts = append(parts, object{"type": "input_image", "image_url": url, "detail": openaiopts.Detail})
				})
			input = append(input, object{"role": "user", "content": parts})
		case "assistant":
			prev = turn{}
			if json.Unmarshal(m.Opaque, &prev) != nil || len(prev.Items) == 0 {
				return nil, fmt.Errorf("missing Responses history")
			}
			for _, item := range prev.Items {
				input = append(input, item)
			}
			localID = m.CallID
		case "tool":
			if prev.CallID == "" || m.CallID != localID {
				return nil, fmt.Errorf("unmatched tool result")
			}
			input = append(input, object{"type": "function_call_output", "call_id": prev.CallID, "output": m.Content})
			prev.CallID = ""
		default:
			return nil, fmt.Errorf("unexpected message role %q", m.Role)
		}
	}
	var tools []object
	for _, t := range r.Tools {
		tools = append(tools, object{"type": "function", "name": t.Name, "description": t.Description, "parameters": t.InputSchema, "strict": false})
	}
	body := object{"model": r.Model, "store": false, "include": []string{"reasoning.encrypted_content"},
		"input": input, "tools": tools, "parallel_tool_calls": false}
	for k, v := range r.Options {
		switch k {
		case "reasoning_effort":
			body["reasoning"] = object{"effort": v}
		case "max_output_tokens", "service_tier":
			body[k] = v
		case "cache":
			name, _ := v.(string)
			if cacheOptions[name] == nil {
				return nil, fmt.Errorf("option cache must be off, short or long, got %v", v)
			}
			body["prompt_cache_options"] = cacheOptions[name]
		default:
			return nil, fmt.Errorf("unknown option %q", k)
		}
	}
	return json.Marshal(body)
}

func failure(kind, msg string) proto.CompleteResponse {
	return proto.CompleteResponse{Error: &proto.Error{Kind: kind, Message: msg}}
}

func (h handler) Complete(ctx context.Context, req proto.CompleteRequest) proto.CompleteResponse {
	tier, err := tiers.Service(os.Getenv("SERVICE_TIERS"))
	if err == nil {
		req.Options, err = tier.Apply(req.Options)
	}
	if err != nil {
		return failure(proto.ErrInvalidRequest, err.Error())
	}
	return tier.Check(images.Retry(req, func(req proto.CompleteRequest) proto.CompleteResponse { return h.complete(ctx, req) }))
}

func (h handler) complete(ctx context.Context, r proto.CompleteRequest) proto.CompleteResponse {
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		return failure(proto.ErrInvalidRequest, "OPENAI_API_KEY is missing")
	}
	body, err := requestBody(r)
	if err != nil {
		return failure(proto.ErrInvalidRequest, err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.endpoint, bytes.NewReader(body))
	if err != nil {
		return failure(proto.ErrInvalidRequest, err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return failure("", err.Error())
	}
	defer resp.Body.Close()
	var result struct {
		Status     string
		Tier       string `json:"service_tier"`
		Error      *struct{ Code, Message string }
		Incomplete struct{ Reason string } `json:"incomplete_details"`
		Output     []json.RawMessage
		Usage      struct {
			Input   int `json:"input_tokens"`
			Output  int `json:"output_tokens"`
			Details struct {
				Cached  int `json:"cached_tokens"`
				Written int `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
		}
	}
	err = json.NewDecoder(resp.Body).Decode(&result)
	if resp.StatusCode != 200 || result.Error != nil {
		status := resp.StatusCode
		msg := fmt.Sprintf("OpenAI HTTP %d", status)
		code := ""
		if e := result.Error; e != nil {
			code = e.Code
			if status != 401 && status != 403 && !strings.Contains(e.Message, key) {
				msg += ": " + e.Message
			}
			if code == tiers.FlexUnavailable {
				msg += " (" + code + ")"
			}
		}
		switch {
		case status == 413 || code == "context_length_exceeded":
			return failure(proto.ErrContextOverflow, msg)
		case status == 400 || status == 404 || status == 422:
			return failure(proto.ErrInvalidRequest, msg)
		default:
			reply := failure("", msg)
			reply.Error.RetryAfterMS = tiers.RetryAfter(resp.Header)
			return reply
		}
	}
	if err != nil {
		return failure("", "invalid OpenAI response")
	}
	u := result.Usage
	usage := proto.Usage{InputTokens: max(0, u.Input-u.Details.Cached-u.Details.Written), CacheReadTokens: u.Details.Cached, CacheWriteTokens: u.Details.Written, OutputTokens: u.Output, Tier: result.Tier}
	if result.Incomplete.Reason == "max_output_tokens" {
		return proto.CutOff(usage)
	}
	if result.Status == "incomplete" {
		reply := failure(proto.ErrInvalidRequest, "incomplete response: "+result.Incomplete.Reason)
		reply.Usage = usage
		return reply
	}
	if result.Status != "completed" {
		return failure("", "unexpected response status: "+result.Status)
	}
	reply := parseOutput(result.Output)
	reply.Usage = usage
	return reply
}

func parseOutput(items []json.RawMessage) proto.CompleteResponse {
	var reply proto.CompleteResponse
	history := turn{Items: items}
	for _, raw := range items {
		var item struct {
			Type, Name, Arguments string
			CallID                string `json:"call_id"`
			Content               []struct{ Type, Text, Refusal string }
		}
		if json.Unmarshal(raw, &item) != nil {
			return failure("", "invalid OpenAI output item")
		}
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					reply.Text += part.Text
				case "refusal":
					reply.Text += part.Refusal
				}
			}
		case "function_call":
			var args struct {
				Command string
				Wait    json.RawMessage
			}
			if item.Name != "sh" || item.CallID == "" || reply.Command != nil || json.Unmarshal([]byte(item.Arguments), &args) != nil || strings.TrimSpace(args.Command) == "" {
				return failure("", "expected one valid sh call")
			}
			reply.Command, reply.Wait, history.CallID = &args.Command, args.Wait, item.CallID
		}
	}
	reply.Opaque, _ = json.Marshal(history)
	return reply
}
