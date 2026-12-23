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

One file holds everything your agents have: their homes, inboxes, journals and
crontabs. Make it with the first command, copy it to a machine without agents,
and run the second there. Your agents keep working while the file is made, and
pause only for a moment at its end.

```bash
sudo agent export | gzip > my-bot.tar.gz
```

```bash
curl -fsSL https://github.com/SEAN-7/bot/raw/main/bot/install.sh -o install.sh
sudo sh install.sh --from my-bot.tar.gz
```

The installer reads the whole file first and stops if it is cut short, altered,
or made by a newer version. Then it asks for a provider, a key and a model, which
all the agents in the file get. `sudo agent import my-bot.tar.gz` only checks a
file. `--from` follows `--offline .` if you use both.

- **Keep the file private.** It has every message and file, and any password or
  key the agents saved, such as the SSH keys they made.
- **Stop the old machine's agents** with `sudo systemctl disable --now agent` and
  end their own background jobs, or both copies do the scheduled work.
- **It leaves out what is yours**: provider keys, `settings.json`, `LAWS.md` and
  `OWNER.md` in `/etc/agent`. Copy those yourself if you want them.
- Programs installed outside the agents' homes don't come, and neither do running
  processes. The agents get a message that says so.
- A file is only as safe as the machine it comes from. The installer keeps what
  is in it inside the agents' own unprivileged users, but the agents will run
  their scripts and act on their notes.
