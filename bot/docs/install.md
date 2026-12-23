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

## Move your agents to a new VM

Use this for routine replacements of systems you trust. After a suspected
compromise, recover reviewed data from a trusted recovery point instead:
agent homes can contain executable code, and neither a matching volume marker
nor a valid account list authenticates a backup.

It needs 0.10.0 or later on both VMs.

1. On a clean image, extract the offline archive as above and run
   `sudo sh install.sh --offline . --stage`. This installs the
   binary, shared source and service unit. It adds no credentials or main
   agent, and does not start the daemon. Capture the image before adding
   private data. Leave the OS and `/var/lib/agent` on the new image.
2. On the old VM running a release with these commands, block new work,
   stop the service and quiesce user jobs and other writers. As root run
   `umask 077` and then `agent identities export > /root/identities.json`.
   The export stamps the state directories. Keep the inventory under
   trusted operator control, separate from agent-writable files.
3. Take a consistent snapshot **after** export. Preserve numeric ownership,
   modes, ACLs, symlinks, extended attributes and hidden files. Restore
   these paths at their original locations before starting any jobs.

   - `/home/agent-N` for each agent and the entire `/home/.inbox` tree on
     the same filesystem
   - `/etc/agent/agents`, `/etc/agent/settings.json`, `/etc/agent/LAWS.md` if
     there is one, and `/var/log/agent`
   - Any additional project storage

4. On the replacement, provision trusted provider plugins and credentials.
   For example, from the verified bundle run
   `sudo agent provider install openai-compatible ./plugin-openai-compatible-linux-amd64`
   for that plugin and architecture. Check `/var/lib/agent/providers.json`.
   As root, run `agent identities restore < /root/identities.json`. This
   recreates local users and groups without starting the daemon. If account
   creation partially fails, use a fresh staged image and the saved snapshot.
5. Review user units, timer state, missing scheduled work and any external
   writes that might already have committed. Export and restore user
   crontabs separately. Transient jobs and running processes need recreation.
   Fence the old VM before `sudo systemctl enable --now agent`. Verify
   admission and pending work in the service logs before reopening writes.
