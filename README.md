# Agent harness

A minimal, always-on LLM agent that runs on your own Linux server. It has one
tool, the shell, and builds everything else (memory, schedules, messaging,
tools) itself as files on the machine.

## Install

You need:

- a Linux VM with systemd, Linux 5.14 or later and cgroup v2, and root on it:
  Ubuntu 22.04, Debian 12 or newer. RHEL 9, Rocky Linux 9 and AlmaLinux 9 have
  these too, but are not tested;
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

```bash
bot "Hello. What can you do?"
```

This sends the message, waits and prints the reply. Run `bot` on its own to
chat.

The `bot` command comes with version 0.10.0. On an older one, upgrade or
[write the message by hand](bot/docs/guide.md#messages-by-hand). To chat from
your phone, [have the agent set up Telegram](bot/docs/guide.md#chat-over-telegram).

If nothing happens, see [Troubleshooting](bot/docs/guide.md#troubleshooting).

## Documentation

**Running your own agent**

- [Install and upgrade](bot/docs/install.md): providers, upgrades, offline
  installs and moving to another machine.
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

The harness is in `bot/`, a Go module that uses only the standard library. `sh test.sh`
runs every test, the privilege tests as root in a private copy of the
machine's directories. [AGENTS.md](AGENTS.md) has the workflow and
release steps.

## Licence

[Apache 2.0](LICENSE). It comes as is, with no warranty. [NOTICE](NOTICE) covers
the Go code in the release binaries.
