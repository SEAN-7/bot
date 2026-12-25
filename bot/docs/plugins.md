# Provider plugins

A provider plugin gives the harness model access. It is one executable
that speaks the protocol below; the harness has no provider code of its
own. Root installs a trusted local file. Verify its source before installation.

```bash
sudo agent provider install NAME /path/to/plugin
```

The command installs the binary as `/etc/agent/plugins/NAME` (root-owned,
executable by the `agent-provider` group only), runs `describe`, prompts
for each setting it declares, writes them to
`/etc/agent/credentials/NAME.env` (root-only), and refreshes
`/var/lib/agent/providers.json`, the cache agents read. Reinstalling keeps
settings already present. NAME is lowercase letters, digits and hyphens.

Plugins run as the system user `agent-provider`, with the credentials
file's variables and a minimal `PATH` in their environment, from `/`. No
agent can read `/etc/agent` or the plugin's environment. A call has 15
minutes.

## Protocol (version 1)

Per call, the daemon writes one JSON request to the plugin's stdin and
reads one JSON response from its stdout; stderr goes to the service log.
Every message carries `"protocol": 1`.

**describe** (`{"protocol": 1, "type": "describe"}`, works without
credentials) returns:
- `settings`: `{name, description, secret}` for each environment variable
  it needs; the installer prompts for them.
- `models`: `{id, context_tokens, image_types, options}`. `context_tokens`
  is the context window where known, for agents choosing a model.
  `image_types` lists the image media types the plugin takes (see
  Images). `options` maps names to `{description, values}` or
  `{description, type: "integer", min, max}`; the harness shows them to
  agents and passes an agent's options through unchecked, so the plugin
  validates them.
- `caching` (optional): text for agents on what the provider caches between
  calls and for how long, the smallest prompt it caches, where the plugin
  puts cache markers, and what cache reads and writes cost relative to
  plain input.

**complete** sends `model`, `options` (passed through), `system` (`{text}`
segments, most stable first, for cache markers), `tools` (the `sh`
definition) and `messages`:
- `{role: "user", content, images}`, `images` being `{file, media_type,
  data}` with `data` the raw bytes (base64 in JSON)
- `{role: "assistant", text, command, wait, call_id, opaque}`
- `{role: "tool", call_id, content}`

The response is `{text, command, wait, usage: {input_tokens, output_tokens,
cache_read_tokens, cache_write_tokens, tier}, opaque}` or `{error: {message,
kind, retry_after_ms}}`. `usage.tier` (optional) is the processing tier or
speed the provider says served the call; `usage` can accompany an error if the
call was charged for. `wait` is the model's argument passed through unchanged (absent
means the default). The daemon assigns `call_id`; `opaque` is stored on the
assistant message and returned in later requests (reasoning blocks,
signatures). The Anthropic and OpenAI-compatible plugins require their
original assistant history in `opaque`. Missing history returns
`invalid_request` before any HTTP request. A plugin returns at most one command and disables parallel
tool calls.

Completion error messages and kinds are visible to agents in their
journals. Plugins must keep credentials and private diagnostics out of
both fields, including when forwarding provider responses.

**Empty replies.** A completed reply with neither text nor a command is not an
error: return it as it is. The daemon sends the same request once more in a
run, and the next empty reply ends the run.

**Error kinds.** A failed call without a `kind` is retried with backoff, and
no sooner than `retry_after_ms` (optional), the wait the provider asks for.
`kind: "context_overflow"` (the request exceeds the model's context
window, or the provider's request size limit) is not retried: the run ends
with a context reset, or on a run's first call with an error the agent's
owner sees. `kind: "invalid_request"` (the provider rejected the request as
malformed: a bad option, say) is not retried either: the run ends and the
message goes to the agent's `ERROR` until a call succeeds. On a run's first
call, the run may instead go on with the agent's last working settings for the same
provider.
`kind: "wrong_tier"` (a tier the machine does not allow served the call, which
may have been charged for) always ends the run.
`kind: "cut_off"` (the answer reached its token limit) is for any part of an
answer, text too: return none of it, with its `usage`. The agent is told and the
run goes on, but ends at the fourth in a row. Any other kind counts as none.

**Images.** The harness shows the model any inbox file whose detected
media type is in the model's `image_types`, bytes unchanged, and checks
nothing else. The plugin applies its provider's limits: where an image is
too large, undecodable or otherwise unacceptable, it replaces the image
with a text block saying so and naming the file, so the request still goes
through and the model learns what happened.

The daemon interprets only `image_types` and the error kinds; `usage` is
journaled and `caching` cached in `providers.json`, neither interpreted.

## Limiting the processing tier

The reference plugins read one more variable from the credentials file:
`SERVICE_TIERS` (`openai`, `openai-compatible`; values `default`, `flex`,
`priority` or `fast`, `ultrafast`) or `SPEEDS` (`anthropic`; `standard`,
`fast`). It is a comma-separated list of the values agents may use. An option
that is missing or not in the list becomes the list's first value, and
`describe` offers only the list. An invalid list is an error from `describe`,
and `invalid_request` from `complete` before any HTTP request. It is not among
`describe`'s `settings`, because the installer asks for each of those and fails
without a terminal.

With only `flex` allowed, a reply that the provider reports as served at
another tier becomes `wrong_tier`, which ends the run. That call may have been
charged for. A reply that reports no tier is accepted.

The daemon withholds an error message that contains the value of any variable
in the credentials file, except these two.

## Reference plugins

Sources live in `plugins/<name>/` in the repository and each release
publishes them as `plugin-<name>-linux-<arch>`:

- **anthropic**: Messages API, `ANTHROPIC_API_KEY`.
- **openai**: OpenAI Responses with stateless reasoning replay,
  `OPENAI_API_KEY` and `OPENAI_MODELS`.
- **openai-compatible**: Chat Completions with function calling, for
  OpenAI, vLLM, Ollama, OpenRouter, llama.cpp and others.

What each does is in [the spec](spec.md), "Plugins".
