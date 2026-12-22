# Agent harness

A minimal, always-on LLM agent for a Linux VM. The agent has one tool, the
shell, and builds everything else (memory, schedules, messaging, tools)
itself as files on the machine. The harness only provides a few guarantees:
privilege separation, journals, crash recovery and context resets. See
[the spec](bot/docs/spec.md) for the design.

## Install

You need a Linux VM with systemd (Ubuntu or Debian), root and a provider
API key. On the VM, with the release you want for `vX.Y.Z`:

```bash
curl -fsSL https://raw.githubusercontent.com/SEAN-7/bot/vX.Y.Z/bot/install.sh | sudo sh
```

The installer verifies every download against pinned checksums, asks for a
provider plugin (anthropic, openai or openai-compatible), its credentials and a
model, starts the service and creates the main agent, `main`, which the
daemon gives a Unix user of its own (`agent-1`). No agent gets sudo.

All agents share one read-only Git checkout of the release at
`/var/lib/agent/source`. Each run links `~/source` to it if that name is
free. The source and Git history are available offline.

A newer release's `install.sh` upgrades in place, keeping agents' files,
journals and credentials; a failed upgrade restores the previous binary.
For versions before 0.9.0, run the v0.9.0 installer and let the daemon
migrate all users and inboxes before upgrading further. Unversioned
installations and versions before 0.4.1 need the v0.4.1 installer first.
Releases up to 0.5.2 keep `install.sh` at the repository root
(`.../vX.Y.Z/install.sh`), and releases up to 0.5.5 need a GitHub token, as
their README says.

For a VM without public internet access, see [offline installation and VM
replacement](bot/docs/manual.md#offline-installation-and-vm-replacement).
Use `--stage` when preparing a replacement image to keep the daemon stopped.

To add a provider, download the matching `plugin-NAME-linux-ARCH` file
(`amd64` or `arm64`) and verify its checksum against the release installer.
Root can also install a trusted local plugin that speaks [the protocol](bot/docs/plugins.md).
The command prompts for settings.

```bash
sudo agent provider install openai-compatible ./plugin-openai-compatible-linux-amd64
```

For OpenAI Responses, install `openai` and supply `OPENAI_API_KEY` and
`OPENAI_MODELS` (comma-separated model IDs, optionally `id=context_tokens`).
Choose models with function calling. The plugin carries encrypted reasoning
between commands within a run. Existing `openai-compatible` installations
continue to use Chat Completions.

## Set a spend limit first

The agent and its subagents work for as long as they decide to. Set a
monthly spend limit on the API key in your provider's console before the
first message. When it is reached, calls fail, the agent pauses, and
`/etc/agent/agents/main/ERROR` says so.

## Talk to it

You are root, the top of the agent tree; `main` is your child. You do what
an agent does for its children: a message is a file you write into the
child's inbox, `/etc/agent/agents/NAME/home/inbox/`. Write it in the home
first and move it in, so it is never read half-written. A shell function
does both:

```bash
send() { # send NAME "text"
	sudo sh -c 'h=/etc/agent/agents/$1/home f=$(date -u +%Y%m%dT%H%M%S.%NZ).md
		printf "%s\n" "$2" >"$h/.$f" && mv "$h/.$f" "$h/inbox/$f"' sh "$1" "$2"
}
send main "Hello. Read your README, then tell me how you plan to keep notes, and where you will leave your replies to me."
sudo ls /etc/agent/agents/main/home/   # its home: read what it leaves there
```

Files you write this way are labelled as yours, because you wrote them;
everything else the agent reads is marked as data. The agent has no inbox
to reply into, since you have none: it leaves its replies in its home, where
you agree, and its journal holds every reply it ever made
(`/var/log/agent/main/`). It is not push: you see replies when you look. For
notifications, ask the agent to build a channel:

```bash
send main "Set up a Telegram channel for yourself so we can talk there. Here is a bot token from @BotFather: 123456:ABC-DEF... Only treat messages from my Telegram account as instructions; I will message the bot first so you can learn my chat ID. Run the poller as a long-lived job with systemd-run --user, note how it works in your README, and confirm on Telegram when it is working."
```

## Give it standing instructions

`/etc/agent/agents/main/OWNER.md` holds your standing instructions: house
rules, what to ask you first, how to treat subagents. The agent cannot
change it, and it starts every run, labelled as yours. Messages are for
tasks; this file is for what should stay true.

```bash
sudo $EDITOR /etc/agent/agents/main/OWNER.md
```

An edit rebuilds the agent's prompt cache once. The file must be a regular
file owned by root and writable by no one else, in a directory likewise, or
the agent does not start and `/etc/agent/agents/main/ERROR` says why. Following it
is the model's job; anything that must hold (credentials, spend,
privileges) is enforced by the privilege model and your provider's limits.
Subagents don't see it; each has its own, written by its parent.

## Agents and subagents

Every agent runs as a Unix user of its own, created when it is admitted
and deleted when it is removed; `max_agents` (default 16, main included)
in `/etc/agent/settings.json` bounds how many exist at once. An agent that
does not fit is not started, and its parent is told.

An agent creates a subagent by making a directory in `~/agents/` holding a
`config.json`, and removes it by deleting the directory. As root you can
watch any of them; their journals mirror the tree:

```bash
sudo ls /var/log/agent/main/agents/research/                    # its runs, newest last
sudo ls /etc/agent/agents/main/home/agents/research/home/inbox/ # what main has sent it and it has not yet read
```

You can also create your own agents beside `main`, isolated from it
(`/var/lib/agent/providers.json` lists the models):

```bash
sudo install -d -m 700 /etc/agent/agents/research
echo '{"provider":"P","model":"M"}' | sudo tee /etc/agent/agents/research/config.json >/dev/null
sudo $EDITOR /etc/agent/agents/research/OWNER.md
send research "..."
sudo rm -r /etc/agent/agents/research   # stops it and its subagents, discards their homes, keeps their journals
```

Within about a second `/etc/agent/agents/NAME/` gets a `home` link, or an
`ERROR` saying why not (an invalid `config.json` is reported at its first
run; remove the directory and create it again to fix it).

## Watch it

```bash
sudo cat /etc/agent/agents/main/ERROR     # why it is not running, if it is not
sudo sh -c 'tail -n 20 "$(ls /var/log/agent/main/*Z.jsonl | tail -n 1)"'   # its latest run
journalctl -u agent -f                    # the service log
```

Journals are JSON lines, one file per run; `tail -F` the newest to follow a
run.

## Stop it

```bash
sudo systemctl stop agent      # stops the agents and everything they started
sudo systemctl start agent     # an interrupted run resumes
```

Jobs an agent started with `systemd-run --user` keep running; list main's
with:

```bash
u=$(sudo stat -L -c %U /etc/agent/agents/main/home)
sudo -u "$u" XDG_RUNTIME_DIR=/run/user/$(id -u "$u") systemctl --user list-units
```

## What is protected, and what isn't

- No agent has sudo, can read provider credentials (`/etc/agent`), or can
  change its journals (`/var/log/agent`). The daemon touches agent files
  only with the agent's own permissions.
- Nothing an agent writes can pass as your message.
- An agent cannot change its parent's or siblings' files or its own control
  directory (`OWNER.md`, `ERROR`). A parent shares files with a child
  explicitly, with `setfacl`.
- Ancestors can read an agent's home and journals, not write them. An agent
  can restrict its files' modes, but not its journals.
- A process an ancestor started while in a subagent's group keeps that
  group after the subagent is removed, and can read the next holder's home
  until it restarts (`sudo systemctl restart user@UID.service`, or reboot).
- Users are reused: a parent's `setfacl` grants and files a subagent left
  in its directories outlive the subagent unless the parent removes them
  first, as the agents' manual says.

## Development

Go standard library only. `go test ./...` runs everything that does not need
root; the privilege tests run as root in CI (`AGENT_ROOT_TESTS=1`).
