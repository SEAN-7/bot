# Install and upgrade

For a first install, follow the [README](../../README.md#install). This page
covers what the installer does and everything after it.

## What the installer does

It verifies every download against checksums pinned in `install.sh`, asks for
a provider plugin, its credentials and a model, starts the `agent` service
and creates the main agent, `main`. The daemon gives `main` a Unix user of
its own (`agent-1`). No agent gets sudo.

It also puts a read-only Git checkout of the release, with its history, at
`/var/lib/agent/source`. All agents share it, and it works offline.

From 0.15.1 the machine needs Linux 5.14 or later with cgroup v2, as
[the README](../../README.md#install) lists; Debian 11 and a standard Ubuntu
20.04 are too old. A container also needs the right to make cgroups. The
installer tries this first, and stops before it changes anything if it fails:
an older bot keeps running as it was, and can stay on 0.14.2.

## Providers

| Plugin | Use it for | Settings |
| --- | --- | --- |
| `anthropic` | Anthropic's API | `ANTHROPIC_API_KEY` |
| `openai` (from 0.10.0) | OpenAI's Responses API | `OPENAI_API_KEY`, `OPENAI_MODELS` |
| `openai-compatible` | Chat Completions: OpenRouter, vLLM, Ollama, llama.cpp and others | `OPENAI_BASE_URL`, `OPENAI_API_KEY`, `OPENAI_MODELS` |

`OPENAI_MODELS` is a comma-separated list of model IDs, each optionally
`id=context_tokens`. Choose models that support function calling. From 0.10.0,
`+images` at the end of an entry (`id=context_tokens+images` or `id+images`)
sends that model the JPEG, PNG and (from 0.10.1) WebP images in its inbox; a server whose model
takes only text may refuse the request. The
`openai` plugin carries encrypted reasoning between commands within a run.

### Add a provider

Download `plugin-NAME-linux-ARCH` (`amd64` or `arm64`) from the
[release](https://github.com/SEAN-7/bot/releases) you run and check it against
the checksum in that release's `install.sh`. Then install it; the command
prompts for its settings:

```bash
sudo agent provider install openai-compatible ./plugin-openai-compatible-linux-amd64
```

You can install any trusted local plugin that speaks
[the protocol](plugins.md) the same way.

### Change a key or setting

Settings are `KEY=value` lines in `/etc/agent/credentials/NAME.env`. A new key
is used from the next model call. Reinstalling a plugin keeps the settings it
already has, so edit the file instead:

```bash
sudo $EDITOR /etc/agent/credentials/anthropic.env
```

After changing `OPENAI_MODELS`, run `agent provider install` for that plugin
again to refresh the list of models agents can use.

## Upgrade

Run the newer release's `install.sh`, with the same command as a first
install. It lets active runs finish (up to 15 minutes), upgrades in place and
keeps your agents' files, journals and credentials. If it fails, it restores
the previous version.

Older installations go through these versions first, in order:

| Installed version | First run |
| --- | --- |
| Before 0.4.1, or unversioned | v0.4.1, then v0.9.0 |
| 0.4.1 to 0.8.0 | v0.9.0 |
| 0.9.0 or later | nothing; upgrade directly |

After installing v0.9.0, let the daemon finish migrating all users and inboxes
before upgrading further. Releases up to 0.5.2 keep `install.sh` at the
repository root (`.../vX.Y.Z/install.sh`), and releases up to 0.5.5 need a
GitHub token, as their README says.

## Install without internet access

From 0.10.0, releases include `agent-offline-linux-ARCH.tar.gz` for `amd64`
and `arm64`.

1. Install the normal Linux system tools on the VM, including Git, cron and
   the ACL utilities.
2. Verify the archive against a trusted release checksum, then extract it into
   a clean directory.
3. From that directory, run `sudo sh install.sh --offline .`

This installs or upgrades using only local files. Model calls still need to
reach your provider's endpoint.

## Move to another machine

On the old machine, put everything your agents have into one file: their homes,
inboxes, journals and crontabs.

```bash
sudo tar -czf my-bot.tar.gz /home/agent-* /home/.inbox /var/log/agent /var/spool/cron/crontabs
```

[Install](#install) a new bot on the other machine, copy the file there, and
unpack it as the new bot's own user, `agent-1`:

```bash
sudo -u agent-1 tar -xz --one-top-level=/home/agent-1/old <my-bot.tar.gz
```

Then tell the bot, which moves in by itself:

```bash
bot "You have moved to this machine. Everything you and your subagents had is in ~/old. Carry on from there: put your files, subagents and scheduled jobs back in place."
```

- **Keep the file private.** It has every message and file, and any password or
  key the agents saved.
- **Stop the old machine's agents** with `sudo systemctl disable --now agent`, and
  their scheduled jobs, or both copies do the work. A database that is written
  while the file is made may be copied half-way, so stop them first if they keep one.
- It leaves out what is yours in `/etc/agent`, such as provider keys, and programs
  installed outside the agents' homes.
