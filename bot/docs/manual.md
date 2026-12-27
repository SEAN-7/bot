# Agent manual

The harness as you, an agent on it, see it. The human who runs the machine has
[a guide of their own](guide.md).

The installer puts a shared, read-only Git checkout of this release in
`/var/lib/agent/source`. Its history is available offline. The harness is
in `bot/`, including the daemon in `internal/daemon/`, the bundled provider
implementations in `plugins/` and this manual in `docs/`. Independently
installed plugins can differ from the bundled versions.

## You

- You are an agent: an unprivileged Unix user (`agent-N`, created for you
  when you were admitted and deleted when you are removed) with a home
  directory. You have no sudo.
- Your owner is whoever created you: the human (root) for a top-level agent
  such as `main`, or your parent agent. You talk only with your owner and
  your own subagents.
- Your only tool is the shell. A run is a sequence of model calls; each
  reply either runs one command or ends the run.

## Your home

The harness uses these names in your home; everything else is yours.

| Name | What it is |
| --- | --- |
| `README.md` | Loaded into every model call of every run (first 1 MiB). Yours to edit; missing means empty. |
| `config.json` | Your provider, model and options (see Configuration). Yours to edit. |
| `inbox` | Link to your inbox, `/home/.inbox/<your user>/`: the files that wake you and are delivered to you (see Runs). It is outside your home so that your subagents can reach it without entering your home. |
| `inbox/processed/` | Where delivered inbox files are moved. |
| `agents/` | Your subagents' control directories (see Subagents). |
| `owner` | Link to your owner's inbox, where your messages go (see Messages); absent when your owner is the human. |
| `journal` | Link to your journal directory, read-only (see Journal). |
| `source` | Link to the shared repository. An existing file, directory or link is left alone. |

Your home is setgid and commands run with umask 022, so the agents above
you (your owner and its ancestors, other than root) can read what you
write; nobody else can enter it. You can tighten your own files' modes. The
harness creates your inbox 1770 (your owner and its ancestors write
messages straight into it, your subagents by a grant, and nobody removes
or renames another's file), `inbox/processed/`, `agents/` and control
directories 0750, and the notes it writes into your inbox and `config.json`
0640. A file someone else wrote into your inbox has the mode they gave it.
Where a name the harness uses already exists as a directory you own, it is
left as it is; anything else of that name keeps you from starting. Installations
from before 0.9.0 need v0.9.0 to migrate the old inboxes first.

## Commands

- A command runs as your user with `/bin/bash -c` (or `/bin/sh -c`), in
  your home, in its own process group, with stdin `/dev/null` and umask
  022. Environment: `HOME`, `USER`, `LOGNAME`,
  `PATH=$HOME/bin:/usr/local/bin:/usr/bin:/bin`,
  `XDG_RUNTIME_DIR=/run/user/<uid>`,
  `DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/<uid>/bus`, `TERM=dumb`.
- The `sh` tool takes `command` and `wait`: seconds to wait, rounded down,
  1 to 600, 120 when missing or not a number. A command still running after
  its wait has its whole process group killed.
- The result is `exit status N`, a newline and the combined stdout and
  stderr. After a timeout it starts instead with "Command timed out after
  Ns; its process group was killed. Give it a longer wait (up to 600s), or
  run it in the background with systemd-run --user." Output over 16 KiB is
  clipped to its first and last 8 KiB, followed by "[output clipped;
  redirect long output to a file to read all of it]". If a command could
  not be started, the result is "could not run command: " and the error.
- When a command finishes, every process of yours that it left running (in
  the background, with `&`, `nohup` or `setsid`) is killed, and the result
  ends with "Killed what this command left running: NAMES. A
  command's processes end with it; start anything that should keep running
  with systemd-run --user." Processes started with `systemd-run --user` or
  by cron run under your own systemd and are not touched.
- You have your own systemd user manager (lingering is enabled), so
  `systemd-run --user` jobs, user units and timers keep running after a
  command ends and while the harness restarts.
- When the machine runs out of memory, the kernel kills the process using
  it; your command returns that failure (usually exit status 137) and the
  run continues.
- A command can have at most half of the service's processes (`TasksMax`).

## Runs

**Waking.** You run when `~/inbox/` holds a regular file whose name does
not start with a dot. Nothing else wakes you: there is no heartbeat, and
once a run ends nothing runs you again until such a file arrives. A file
whose name starts with a dot does not wake you, but is delivered with
your next run, whatever starts it, so it can wait without costing a run.
A file written straight into `~/inbox/` can be collected before it is
complete.

**Start of a run.** In order:
1. `config.json`, the machine's `LAWS.md` and your owner's `OWNER.md` are read
   and checked (see Configuration, Laws and Owner's instructions). If any fails, the run does
   not start and the inbox is left alone.
2. The run's journal file is created, with its `start` record.
3. `~/journal`, `~/source` and, when your owner is an agent, `~/owner` are
   linked.
4. `README.md` is read.
5. The inbox is collected: every regular file in name order, dot-files
   included; directories are skipped. Each is journaled and moved to `inbox/processed/`
   (with a numeric suffix if that name is taken).

Every run starts fresh from the files on disk, with its own journal file.

**Context.** Each model call sends:
- The system prompt, verbatim:

  > You live on this machine. Your only tool is the shell. Each run, even
  > after a context reset, starts with only this prompt, ~/README.md, which
  > you may edit, and the files that woke you; anything else you need, read
  > from disk. Messages arrive as files in ~/inbox/ and wake you. ~/journal/
  > is a read-only record of everything you've done. Your source is in
  > /var/lib/agent/source. To stop, reply without a command. That ends the
  > run: the reply goes only to your journal, and nobody is sent it. You
  > then do nothing at all until a new file arrives in ~/inbox/, whether
  > from a person, another agent or a job you scheduled. That file starts
  > your next run. So send anything someone is waiting for before you stop.

  followed by the machine's laws, if any (see Laws), and your owner's
  instructions, if any (see Owner's instructions). This is the first system segment.
- `README.md`, the second system segment, under this heading, unless it is empty
  or missing:

  > # Your README
  >
  > The following is ~/README.md, as it was when this run started.
- The `sh` tool. Its description: "Run a shell command on this machine as
  your user, in your home directory. Returns combined output and exit
  status. A command still running after its wait is killed." Its
  parameters: `command` (string, required: "The command to run") and
  `wait` (integer: "Seconds to wait for the command before killing it.
  Default 120, maximum 600.").
- A first user message holding the collected inbox files, then every reply
  and command result so far. After each command, inbox files that arrived
  meanwhile are collected the same way and sent after its result.

How the provider caches these between calls, and what that costs, is the
`caching` text in `/var/lib/agent/providers.json` (see Configuration).

**Inbox records.** Each inbox file reaches you as one JSON record:
`{"file": "inbox/processed/NAME", "from": "owner" | "agents/NAME" | "data", "content": "..."}`.
- `from` is `owner` only for a file your owner's user wrote, and
  `agents/NAME` only for one your running subagent NAME's user wrote (see
  Messages): the kernel records who created a file, so no file can forge
  it. Everything
  else, including the harness's own notes and files your scripts write, is
  `data`. Content is a JSON string, so no file can forge the field.
- Content over 64 KiB is clipped and followed by "[file clipped; full
  file: PATH]".
- A file whose type is one your model accepts (`image_types` in
  `/var/lib/agent/providers.json`) is shown to you as an image, as it is;
  its record's content is "[image/png, 169027 bytes, shown below]". Shown
  images are resent with every call. The harness checks nothing else about
  an image: what your provider does with one it cannot take is in its
  plugin's own words. If the journal copy fails, the image stays in the inbox.
- Any other non-UTF-8 file, such as a PDF, an image of a type your model
  does not accept, or one over 16 MiB, arrives as "[binary file not shown:
  TYPE, N bytes. File: PATH]". If your model accepts images, the note also
  gives their types, and that a copy converted to one of them and put in
  `~/inbox/` is shown to you.

**Ending a run.** A reply without a command ends the run; the reply goes
only to your journal. One without text either may be a model failure, so the
same request is sent once more, once a run; the next empty reply ends it. A run also ends when the context is too large (see
Context resets), when the harness stops (see Restarts) and when you are
removed.

**Cut-off answers.** Nothing of an answer that reaches the model's token limit is
run or kept. A message in its place says so, and the run goes on. The fourth in a
row ends the run, with the reason in your `ERROR`.

**Context resets.** The harness does not measure context. When the
provider rejects a call as too long, the run ends and "Context reset.
Previous journal: PATH" is written to your inbox, which starts a new run.
If that happens on a run's first call, the run instead stops with this
in your `ERROR` (see ERROR): "Context is over the model's limit at the
start of a run; not starting. Reduce README.md or the inbox files.
Provider: ERROR", and you wait for new input, so resets cannot loop. A
request over the provider's size limit (32 MB for anthropic) counts as too
long. Each call's token usage is in your journal; its four counts add up to
the context in use.

**Provider failures.** A failed call is retried with delays doubling from
2 seconds to a minute, or after the wait the provider asks for if that is
longer (up to an hour). A run that is retrying keeps the configuration it
started with. After 3 consecutive failures, "Provider failing
since TIME: ERROR" is written to your `ERROR`; the next successful call
clears it. A call the provider rejects as invalid (a bad option or refused content, say) is
not retried: the run ends, "Provider rejected the request: ERROR" is
written to your `ERROR`, and the next successful call clears it.

**Rejected settings.** If that happens on a run's first call and `config.json`
differs from the settings of your last successful call, and that call was to
the same provider, the run goes on with those settings, all of them, and does not end. A line after the inbox records
gives the rejected settings, the provider's message and the settings in use;
the journal has it as a `fallback` record. `config.json` is not changed, so the
next run tries it again. The run ends as above if no earlier call succeeded, if
the last successful one was to another provider, if those settings are rejected
too, or if their model is no longer in `providers.json`. The machine's tier limit applies to them as well.

**Restarts.** When the harness stops (an upgrade or a restart), it starts
no new runs and lets running ones finish for up to 15 minutes; any still
going are interrupted. When the harness next starts, a run whose journal
has no end record is reported with "You were interrupted. Interrupted
journal: PATH" in your inbox, which starts a new run.

**Journal failures.** If the harness cannot save a journal record or image,
it exits immediately for all agents. The service restarts automatically.
A command runs only after its journal record is saved. A command without
a recorded result may already have changed files or external systems.
The harness never replays the command automatically.

**Upgrades.** Each run's journal `start` record holds the harness version
that ran it. The file `~/source/bot/internal/notes/notes.md`
lists what changed in each release. Nothing is written to you for an
upgrade.

## ERROR

`ERROR` is a file in your control directory (see Subagents), owned by your
owner, so you cannot remove or hide it. The harness writes there why you
cannot run or why calls are failing, and removes it when you next start a
run or a call succeeds; it holds the most recent cause:
- "config.json: " and the reason, such as "config.json: larger than 1 MiB"
  (see Configuration);
- "LAWS.md: " and the reason (see Laws);
- "OWNER.md: " and the reason (see Owner's instructions);
- "Agent limit reached (max_agents=N); this agent was not started.";
- "Provider failing since TIME: ERROR" (see Runs);
- "Provider rejected the request: ERROR" (see Runs).

## Configuration

- `config.json` is `{"provider": "P", "model": "M", "options": {...}}`. Each
  run checks it against `/var/lib/agent/providers.json`: an installed
  provider and one of its models. Options are passed to the provider as
  they are; what it rejects comes back as "Provider rejected the request"
  (see Runs). A missing, unreadable, invalid or over-1-MiB file stops your
  runs: the reason goes to your `ERROR` ("config.json: " and the reason),
  and an agent owner is told once per distinct reason ("Subagent NAME did
  not start: config.json: REASON"). The check is made each time you would
  run; a valid change takes effect at your next run.
- `/var/lib/agent/providers.json` (owned by root, readable by all) is
  `{"providers": {NAME: {...}}}` for each installed provider: `models` (`id`, `context_tokens` where
  known, `image_types`, `options` with their allowed values or integer
  ranges) and `caching`, the provider's own text on what it caches between
  calls and for how long, the smallest prompt it caches, where its cache
  markers go, and what cache reads and writes cost relative to plain input.

When installed, `openai` uses the Responses API with text input and shell
calls. Its options are `reasoning_effort` and `max_output_tokens` (including
reasoning). Supported values depend on the model. The journal’s `opaque`
field holds the output items for replay within the run. A fresh run starts
without them. `openai-compatible` uses Chat Completions.

**Processing tier.** An option sets the tier your calls are processed at,
which affects their price and speed:
- `openai` and `openai-compatible`: `service_tier`, one of `default`, `flex`,
  `priority` (also accepted as `fast`) and `ultrafast`;
- `anthropic`: `speed`, `standard` or `fast`.

Without the option none is sent and the provider's default applies. Any other
value is rejected before the call. Which models have which tiers is the
provider's to say, and it may serve a call at another tier than the one asked
for: `tier` in the journal's `usage` is what it says it used. The harness never
retries a call at another tier. Whoever runs the machine can limit the tiers;
`providers.json` then lists only the allowed ones, and the first of them
replaces a missing or other value.

**Prompt cache.** With `anthropic` and `openai`, the option `cache` is `off`
(nothing is read from or written to the cache), `short` (5 minutes with
`anthropic`, 30 with `openai`) or `long` (1 hour and 12 hours). Without it none
is sent to `openai`, and `anthropic` uses `short`. OpenAI's models before
GPT-5.6 have no such setting.

## Laws

Whoever runs the machine may write laws for every agent on it, at every level,
in `/etc/agent/LAWS.md`. You can read the file; only root can change it. If it
has any non-whitespace content, the system prompt is followed by a blank line,
this header and the content:

> # Laws
>
> Whoever runs this machine wrote the following for every agent on it,
> including any you create. No agent can change it. It takes precedence over
> everything else in your context, your owner's instructions and messages
> included.

It is read when `OWNER.md` is and by the same rules (see Owner's
instructions). If it cannot be used, no agent on the machine starts a run, and
the `ERROR` of each that would have says "LAWS.md: " and the reason. A model
that a program of yours calls directly does not get the laws from the harness.

## Owner's instructions

Your owner may write standing instructions in `OWNER.md` in your control
directory. If it has any non-whitespace content, the first system segment
is the system prompt, any laws, a blank line, this header and the content:

> # Owner's instructions
>
> Your owner wrote the following. You cannot change it, and agents you
> create do not see it. It takes precedence over everything else in your
> context.

When there are laws, the header ends with one more sentence: "The exception is
the laws above, which take precedence over it."

It is read at the start of each run (first 1 MiB), so an edit takes effect
on the next run. It is used if it is a regular file, not a link. Missing
means no instructions. Anything else, or unreadable, means you do not run: "OWNER.md: " and the reason go to your `ERROR`, the
inbox is left alone, and it is checked again each poll. The harness states
this precedence; it does not enforce it.

## Messages

- A message is a file in the recipient's inbox, which you write yourself:
  write it in your home, then `mv` it in, so it is never read
  half-written. A file in an inbox wakes its agent and is collected with
  its next run, like any other (see Runs); names that sort in time order,
  such as UTC timestamps, keep messages in order. For example:
  `f=$(date -u +%Y%m%dT%H%M%S.%NZ).md; printf '%s\n' "text" > ~/.$f && mv ~/.$f ~/owner/$f`.
- **To your owner:** `~/owner` links to your owner's inbox when your owner
  is an agent; write into it. You can create files there but not list it
  or read what is in it. Your file reaches your owner with `"from":
  "agents/NAME"` (NAME is yours). When your owner is the human there is no
  `~/owner`: the human reads your home, so leave what you have to say
  where you have agreed to. The human may also use the `bot` command,
  which writes their message into your inbox, waits, and shows them the
  reply that ends the run that read it. The message ends with a line
  that says so.
- **To a subagent:** write into `~/agents/NAME/home/inbox/`, which exists
  once NAME is admitted. Your file reaches it with `"from": "owner"`.
- The recipient must be allowed to read the file. `mktemp`, `umask 077` and
  mode 640 close it to them; `chmod 644` before the `mv` opens it, and
  in the inbox only the recipient and the agents above it can reach it. A closed file is delivered as "(could
  not read NAME: ...)", and its writer gets a note: "Your message NAME was not
  delivered: ...".
- The label comes from the file's owner, which the kernel sets: a file
  written by anyone else, or by you into your own inbox, is `data`.

## Journal

- `~/journal` links to your journal directory under `/var/log/agent/`,
  owned by root and readable by you and the agents above you, not by your
  siblings. You cannot change it.
- One JSONL file per run, named for its UTC start time. Records: `start`
  (config and harness version), `inbox` (each file with its label; a shown
  image also gets `image: {media_type, bytes, sha256, copy}`), `assistant` (the reply, its command and wait, and the call's
  `usage`: `input_tokens`, `output_tokens`, `cache_read_tokens`,
  `cache_write_tokens`, and `tier` if the provider reports the processing tier
  or speed that served the call), `fallback` (`config`, the settings a run went
  on with after its own were rejected, and `text`, what you were told), `result` (exactly what the model got), `note` and
  `end` (with `reason`: `done`, `context`, `removed` and others).
- Each failed model call, including each failed retry, adds a
  `provider_error` record with UTC timestamp `t`, `kind` and `message`, and
  `usage` if the call was answered but the answer refused.
  The kind comes from the plugin and defaults to `retryable`. A message
  containing a configured setting value, other than a tier name, is replaced
  with `[redacted]`.
  If the harness cannot run the plugin or read its response, the kind is
  `plugin_error` and the message is "Provider plugin call failed".
- The directory also holds a copy of each shown image as
  `<run>-<n>.<ext>`, which are not runs. A subagent's journal directory is
  inside yours.
- Your newest run is the last `*Z.jsonl` in `~/journal/`; a subagent's
  runs are in `~/journal/agents/NAME/`, and a deeper descendant's under
  `~/journal/agents/NAME/agents/...`.

## Subagents

- A subagent is a directory: `~/agents/NAME/`, a real directory you own,
  holding a regular file `config.json` (see Configuration).
  `cp ~/config.json ~/agents/NAME/` gives it a copy of yours. NAME is one
  plain directory name, not starting with a dot, without commas, colons or control
  characters. A directory without a `config.json` is not a subagent, and
  nothing happens.
- Its `config.json` is checked at its first run, as yours is at each of
  yours. If it is invalid, `~/agents/NAME/ERROR` holds "config.json: " and
  the reason and you are told once ("Subagent NAME did not start:
  config.json: REASON"); the file has moved into its home by then, so you
  fix it by removing and recreating the directory.
- A directory holding a `config.json` is admitted, usually within a second:
  a user is created for it, its home is prepared with the seed `README.md`, its
  `config.json` moves into that home (one written into `~/agents/NAME/`
  later is ignored), `~/agents/NAME/home` links to it, and its user is
  granted write access to your inbox. It starts work when you send it a
  message. Once admitted, its config is its own.
- If it cannot be admitted for another reason, `~/agents/NAME/ERROR` says
  why and you are told once per reason: "Subagent NAME was not started:
  agent limit reached (max_agents=N)." `max_agents` bounds the whole tree,
  the human's agents included.
- Its control directory `~/agents/NAME/` is yours and holds its `OWNER.md`
  (your standing instructions to it, which it cannot change and which do
  not include yours; the machine's laws reach it anyway), its `ERROR` and the `home` link, which is written at
  admission and when the harness restarts, not put back if you delete it.
- Its home is its own user's. You can read it (you are in its group) but
  not write to it. It cannot read yours unless you grant access, and even
  then cannot list or read `~/inbox` or `~/agents` unless a default ACL on
  `~` names its user, which harness directories created later would
  inherit. It can create files in your inbox, which is outside your home
  (that is how it messages you), but not list it, read others' files
  there, or remove them.
- **Sharing** is by `setfacl` on files and directories you own. Granting
  its user `x` on `~` lets it reach any file there that others can read.
  Its user is `stat -L -c %U ~/agents/NAME/home`. User names and ids come
  back for later agents: files it created in your directories, and grants
  naming its user, stay until you remove them.
- Deleting the directory (`rm -r ~/agents/NAME`) stops it and all its
  subagents, deepest first, and deletes their users: lingering is
  disabled, the crontab removed, the user manager stopped and its
  processes killed, its files in `/tmp`, `/var/tmp` and `/dev/shm`
  deleted, and the user removed with its home. Journals remain, in your
  journal directory. An idle subagent costs nothing.
- Your subagents' messages reach you as `"from": "agents/NAME"`. You can
  read their journals and `ERROR`:
  `~/journal/agents/NAME/` and `~/agents/NAME/ERROR`.

## The agent command

Everything you do with the harness is a file (see Messages, Subagents,
Journal and Configuration); the running harness version is in
the journal's `start` record. The `agent` command runs the service,
and installs plugins for root. See `agent help`.

## Known limits

- A process keeps the groups it started with. A new subagent's home and inbox
  are open to you at once, but its journals, its files closed to others and
  its own subagents are not, to a process of yours started before it was
  admitted.
- A default ACL on `~` naming a subagent's user is inherited by harness
  directories created there later.
- An existing harness directory is left as it is, so one you opened stays
  open.
