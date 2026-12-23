# Using your agent

This page assumes you have [installed](install.md) the harness. Commands use
`main`, the agent the installer creates; put another agent's name in its place
to work with that one.

## Where things are

| Path | What it is |
| --- | --- |
| `/etc/agent/agents/main/home/` | The agent's home: its files and its replies to you |
| `/etc/agent/agents/main/home/inbox/` | Messages it has not read yet |
| `/etc/agent/agents/main/OWNER.md` | Your standing instructions |
| `/etc/agent/LAWS.md` | Your laws for every agent, if you write any |
| `/etc/agent/agents/main/ERROR` | Why it is not running, if it is not |
| `/var/log/agent/main/` | Its journal: everything it has done |
| `/etc/agent/settings.json` | `max_agents`, the limit on agents |

## Messages

From version 0.10.0, the `bot` command talks to your agent:

```bash
bot "What's on today?"        # send, wait and print the reply
bot                           # chat; Ctrl-D ends it
bot < notes.txt               # send a file's text
bot -to research "Any news?"  # an agent other than main
```

It uses `sudo` when you are not root. Ctrl-C stops the waiting, not the agent.

It prints only the reply to your message. What the agent does later, on a
schedule say, is in its home and its journal; for notifications, ask it to
build a channel.

### Messages by hand

`bot` is a convenience: a message is a file in the agent's inbox, and its
journal holds every reply it ever made. To send one yourself, write it in the
agent's home and move it in, so it is never read half-written:

```bash
sudo sh -c 'h=/etc/agent/agents/main/home f=$(date -u +%Y%m%dT%H%M%S.%NZ).md
	printf "%s\n" "$1" >"$h/.$f" && mv "$h/.$f" "$h/inbox/$f"' sh "Hello"
```

Files you write this way, or with `bot`, are labelled as yours, because root
wrote them; everything else the agent reads is marked as data or as a
subagent's message. To read the replies, see [Watch it](#watch-it).

### Chat over Telegram

Create a bot with @BotFather, put its token in this message, then message the
bot yourself:

```bash
bot "Set up a Telegram channel for yourself so we can talk there. Here is a bot token from @BotFather: 123456:ABC-DEF... Only treat messages from my Telegram account as instructions; I will message the bot first so you can learn my chat ID. Run the poller as a long-lived job with systemd-run --user, note how it works in your README, and confirm on Telegram when it is working."
```

## Standing instructions

Messages are for tasks. `OWNER.md` is for what should stay true: house rules,
what to ask you first, how to treat subagents. The agent reads it at the start
of every run, labelled as yours, and cannot change it.

```bash
sudo $EDITOR /etc/agent/agents/main/OWNER.md
```

- An edit takes effect on the next run and rebuilds the agent's prompt cache
  once.
- It must be a regular file, not a link. Otherwise the agent does not start,
  and its `ERROR` says why.
- Following it is the model's job. Anything that must hold (credentials,
  spend, privileges) is enforced by the [privilege model](security.md) and
  your provider's limits.
- Subagents don't see it; each has its own, written by its parent.

### Laws for every agent

`/etc/agent/LAWS.md` is for the few things that hold for every agent on the
machine, subagents at any depth included. It comes before `OWNER.md` and
outranks it, so an agent's instructions to a subagent never come above it. There
is none until you write one:

```bash
sudo $EDITOR /etc/agent/LAWS.md
```

It works like `OWNER.md`: read at the start of every run, a regular file, and
the model's job to follow. If it is there but cannot be read, no agent runs.
Any agent can read it, so keep secrets out.

## More agents

Every agent runs as a Unix user of its own, created when the agent is and
deleted with it. `max_agents` in `/etc/agent/settings.json` (default 16, main
included) limits how many exist at once; a change takes effect when the
service restarts. An agent over the limit is not started, and its `ERROR` says
so.

### Subagents

Your agent creates and removes subagents itself. You can watch any of them;
their journals mirror the tree:

```bash
sudo ls /var/log/agent/main/agents/research/                    # its runs, newest last
sudo ls /etc/agent/agents/main/home/agents/research/home/inbox/ # what main has sent it and it has not yet read
```

### Your own agents beside `main`

You can also create agents of your own, isolated from `main`.
`/var/lib/agent/providers.json` lists the providers and models to choose from:

```bash
sudo install -d -m 700 /etc/agent/agents/research
sudo $EDITOR /etc/agent/agents/research/OWNER.md   # optional
echo '{"provider":"P","model":"M"}' | sudo tee /etc/agent/agents/research/config.json >/dev/null
bot -to research "..."
```

Within about a second `/etc/agent/agents/research/` gets a `home` link, or an
`ERROR` saying why not. An invalid
`config.json` is reported at the agent's first run; to fix it, remove the
directory and create it again.

To remove an agent, delete its directory. This stops it and its subagents and
deletes their homes, but keeps their journals:

```bash
sudo rm -r /etc/agent/agents/research
```

## Limit the processing tier

Some providers sell the same model at several tiers: OpenAI and OpenRouter have
`default`, `flex`, `priority` and `ultrafast`, and Anthropic has the speeds
`standard` and `fast`. An agent can choose one in its `config.json`. To limit
the choice, add a line to the provider's settings in
`/etc/agent/credentials/NAME.env`, which no agent can read or change:

```
SERVICE_TIERS=flex
```

Use `SPEEDS` for the `anthropic` plugin. The value is a comma-separated list. A
single value locks the tier. An agent that chooses none, or one that is not
listed, gets the first. The limit covers every agent that uses the provider and
applies from the next model call. To show agents the new list, run
`agent provider install` for that plugin again.

With `SERVICE_TIERS=flex`, a run ends when the provider reports that it served a
call at another tier. That one call may have been charged at the other tier's
price. A provider that does not report the tier cannot be checked this way.
OpenRouter serves a model that has no flex endpoint at its standard price.

The tier that served each call is `tier` in the journal's `usage`, where the
provider reports it.

## Watch it

```bash
sudo sh -c 'tail -n 20 "$(ls /var/log/agent/main/*Z.jsonl | tail -n 1)"'   # its latest run
journalctl -u agent -f                                                     # the service log
```

Journals are JSON lines, one file per run; `tail -F` the newest to follow a
run.

## Stop and start it

```bash
sudo systemctl stop agent      # lets active runs finish, for up to 15 minutes
sudo systemctl start agent     # an interrupted run resumes
```

Jobs an agent started with `systemd-run --user` keep running. List main's
with:

```bash
u=$(sudo stat -L -c %U /etc/agent/agents/main/home)
sudo -u "$u" XDG_RUNTIME_DIR=/run/user/$(id -u "$u") systemctl --user list-units
```

## Troubleshooting

Start with the agent's `ERROR` file, then the service log:

```bash
sudo cat /etc/agent/agents/main/ERROR
journalctl -u agent -n 50
```

No `ERROR` file means nothing is stopping the agent. It runs only when a
message arrives.

| `ERROR` says | What to do |
| --- | --- |
| `Provider failing since ...` | The provider is refusing or failing calls: often a wrong key or a reached spend limit. The agent keeps retrying, up to 10 minutes apart. To replace the key, see [Change a key or setting](install.md#change-a-key-or-setting). |
| `Provider failing since ... Flex has no spare capacity ...` | The provider has no room at the flex tier. The agent keeps retrying at flex. Another tier in the agent's `config.json` applies from its next run; restarting the service ends the waiting run, after up to 15 minutes, and starts a new one. A changed `SERVICE_TIERS` applies from the next try. |
| `Provider rejected the request: ...` | Usually a bad option in the agent's `config.json`. An agent whose last working settings are for the same provider runs on those and can fix it; this error means it has none, or they were rejected too, so correct the file yourself. |
| `SERVICE_TIERS allows only flex ...` | See [Limit the processing tier](#limit-the-processing-tier). |
| `config.json: ...` | The provider or model is not in `/var/lib/agent/providers.json`, or the file is missing or invalid. |
| `OWNER.md: ...` or `LAWS.md: ...` | It is not a regular file, or cannot be read. |
| `Agent limit reached ...` | Remove an agent, or raise `max_agents` and restart the service. |
| `Context is over the model's limit ...` | The agent's `README.md` or the waiting messages are too large for the model. |
