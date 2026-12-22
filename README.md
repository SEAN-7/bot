# Agent harness

A minimal, always-on LLM agent that runs on your own Linux server. It has one
tool, the shell, and builds everything else (memory, schedules, messaging,
tools) itself as files on the machine.

## Install

You need:

- a Linux VM with systemd (Ubuntu or Debian), and root on it;
- an API key from a model provider: Anthropic, OpenAI, or any
  OpenAI-compatible service.

**Set a monthly spend limit on the key first**, in your provider's console.
The agent and its subagents work for as long as they decide to, and that
limit is what bounds the cost.

Then run this on the VM, replacing `X.Y.Z` with the
[latest release](https://github.com/SEAN-7/bot/releases/latest):

```bash
curl -fsSL https://raw.githubusercontent.com/SEAN-7/bot/vX.Y.Z/bot/install.sh | sudo sh
```

It asks for a provider, its key and a model, then starts the service and
creates your main agent, `main`.

## Talk to it

You send a message by putting a file in the agent's inbox. This shell
function does it for you; add it to your `~/.bashrc` to keep it:

```bash
send() { # send NAME "text"
	sudo sh -c 'h=/etc/agent/agents/$1/home f=$(date -u +%Y%m%dT%H%M%S.%NZ).md
		printf "%s\n" "$2" >"$h/.$f" && mv "$h/.$f" "$h/inbox/$f"' sh "$1" "$2"
}
```

Say hello, then look in the agent's home for its reply:

```bash
send main "Hello. Read your README, then tell me how you plan to keep notes, and where you will leave your replies to me."
sudo ls /etc/agent/agents/main/home/
```

Replies are files, so you see them when you look. To chat from your phone
instead, [have the agent set up Telegram](bot/docs/guide.md#chat-over-telegram).

If nothing happens, see [Troubleshooting](bot/docs/guide.md#troubleshooting).

## Documentation

**Running your own agent**

- [Install and upgrade](bot/docs/install.md): providers, upgrades, offline
  installs and moving to a new VM.
- [Using your agent](bot/docs/guide.md): messages, standing instructions,
  more agents, watching, stopping and troubleshooting.
- [Security](bot/docs/security.md): what is protected, and what isn't.

**How it works**

- [Philosophy](bot/docs/philosophy.md): what the harness does and what it
  leaves to the agent.
- [Spec](bot/docs/spec.md): the design and implementation.
- [Agent manual](bot/docs/manual.md): the harness as the agent sees it. Your
  agents read this one.
- [Provider plugins](bot/docs/plugins.md): the protocol for adding a model
  provider.
- [Release notes](bot/internal/notes/notes.md): what changed in each version.

These pages describe the code beside them, which can be ahead of the latest
release. For the version you run, read them at its tag on GitHub.

## Development

The harness is in `bot/` and the website in [`website/`](website/README.md),
each a Go module using only the standard library. In either, `go test ./...`
runs everything that does not need root; the privilege tests run as root in
CI (`AGENT_ROOT_TESTS=1`). [AGENTS.md](AGENTS.md) has the workflow and
release steps.
