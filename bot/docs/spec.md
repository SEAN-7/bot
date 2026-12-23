# Agent harness: design spec

An always-on LLM agent harness for a Linux VM, in Go with the standard
library only, shipped as static binaries for linux/amd64 and linux/arm64.
The harness provides a few guarantees ([philosophy](philosophy.md)); the
agent, whose one tool is the shell, builds everything else as files.

This spec covers the implementation. The [manual](manual.md) describes the
agent's view and the [guide](guide.md) the owner's. All are in the release
checkout available to every agent.

## Decisions

- **No `max_steps`.** Context resets bound each run; the provider spend
  limit bounds money.
- **No context policy.** A run ends for context only when the provider
  rejects it as too long. The agent sees its usage in its journal and
  decides when to start fresh sooner.
- **Root is the top of one tree.** The human, as root, uses the same
  commands an agent uses for its children. `main`, created by a fresh
  install, is otherwise an ordinary child of root.
- **One owner per agent.** Root for a top-level agent, the creator
  otherwise. An agent talks only with its owner and its own children, so
  only top-level agents reach the human.
- **Each agent is its own Unix user**, created by the daemon at admission
  (`useradd`, with the agent id in the comment field) and deleted at
  removal (`userdel -r`); the passwd file is the only record. `max_agents`
  bounds how many exist at once.
- **Each agent owns its config.** Its creator writes the starting
  `config.json`; it moves into the agent's home at admission. A parent
  stops a child only by removing it.
- **One file of the agent's is loaded.** `README.md` is the agent's whole
  standing context; how it keeps knowledge and task state is its own
  choice.
- **Long-running jobs use the agent user's own systemd** (lingering, with
  `XDG_RUNTIME_DIR` set). What a command leaves running in the daemon's
  service is killed when it finishes, since the next restart would kill it
  unannounced. There is no harness heartbeat: agents schedule their own
  wake-ups.
- **Provider failures never touch the inbox.** The journal records
  attempts independently of the threshold for reporting persistent failures.
- **The agent can read how the harness works.** Every agent can read the
  installed release’s Git checkout. What a provider caches and
  what it costs comes from its plugin's `describe`.
- **Everything an agent does with the harness is a file.** A message is a
  file the sender writes into the recipient's inbox, a subagent is a
  directory holding a `config.json`, and journals, providers and the source
  are files to read. The binary is the daemon, its file helper and root's
  plugin installer; `bot`, the human's chat command, only writes and reads
  those files.
- **Upgrades are not announced.** Nothing is written to an agent for an
  upgrade; the release tag and each run's `start` record carry the version.
- **The repository is public.** Installs download release assets without
  credentials and trust only the checksums pinned in `install.sh`.
- **Conversations are pull, not push.** A top-level agent's replies are
  files in its home that the human reads; alerts are something the agent
  builds.
- **The harness presents files; it does not convert or check them.** A
  file reaches the model as text, or as an image when its type is one the
  model declares; anything else (a PDF) arrives as a note with its path.
  Image limits belong to the plugin, which knows its provider's.
- **`LAWS.md` and `OWNER.md` precedence is stated, not enforced.** The harness
  enforces only the privilege model.
- **The cached prefix changes rarely.** The system prompt, the
  headers of the laws and owner sections and the `sh` tool definition are part of every agent's
  cached prompt; changing them rebuilds every cache once.

## Filesystem layout

| Path | Owner, mode | Contents |
| --- | --- | --- |
| `/usr/local/bin/agent` | root, 0755 | The harness binary |
| `/usr/local/bin/bot` | root, link | To `agent`, which by this name is the chat command |
| `/etc/agent/` | root, 0711 | Root's place in the tree: `settings.json` (0600), `credentials/`, `plugins/`, `agents/` |
| `/etc/agent/LAWS.md` | root, 0644 | Whoever runs the machine's laws for every agent; optional |
| `/etc/agent/credentials/NAME.env` | root, 0600 | Plugin settings as `KEY=value` lines |
| `/etc/agent/plugins/` | root:agent-provider, 0750 | Plugin executables (same owner and mode) |
| `/etc/agent/agents/NAME/` | root, 0700 | Root's control directory for its child NAME |
| `/etc/agent/agents/NAME/OWNER.md` | root, 0644 | The human's standing instructions for NAME; optional |
| `/var/lib/agent/providers.json` | root, 0644 | Cached `describe` output, no secrets |
| `/var/lib/agent/source/` | root, 0755 | Shared Git checkout |
| `/var/lib/agent/version` | root, 0644 | Installed version, written by `install.sh` |
| `/var/log/agent/` | root, 0755 | Journals |
| `/home/agent-N/` | agent-N:agent-N, 2750 | An agent user's home, created at admission and removed with the user |
| `/home/.inbox/` | root, 0711 | Every agent's inbox; traversable, not listable |
| `/home/.inbox/agent-N/` | agent-N:agent-N, 1770 | The agent's inbox, which `~/inbox` links to; removed with the user |

`settings.json` holds `max_agents` (default 16), which bounds the whole
tree, main included. It is read when the daemon starts; a change takes
effect at the next restart. What the harness keeps in an agent's home and control
directory, and their modes, are in the manual ("Your home", "Subagents").

## Privilege model

The daemon runs as root; each agent is an unprivileged user `agent-N` of
its own.

**Groups.** Each agent user has its own group, whose members are the
agent's ancestors other than root, kept current in `/etc/group`. A process
started while in a deleted user's group keeps that gid, which a later user
may be given, until it restarts.

**File access through helpers.** The daemon never opens a path inside an
agent home or control directory as root. It runs one long-lived helper per
user (`agent _fsio`, with that user's uid, gid and groups, driven by JSON
lines over a pipe), so the kernel applies that user's permissions and a
planted symlink reaches only what the user could. A home is accessed
through its agent's helper, a control directory through its parent's, and
`/etc/agent` through a root helper. A helper that dies is restarted and the
affected run retried. Operations: `list`, `read` (regular files, byte
limit, never through a link), `write` (atomic: a temporary dot-file in the target's directory, or
in a staging directory the caller names, then a rename), `mkdir` (create
with a mode; an existing directory of the user's is left alone, anything
else is an error), `rename`, `unlink` (never following symlinks),
`symlink` (remove, then create) and `stat` (lstat of the final component).
Removing what a user left behind, in its home or the shared temporary
directories, is `rm -rf` run as that user through `shell.Run`, after its
processes are dead.

**Shell commands.** Credentials are set before exec. When a command
finishes, every live process in the daemon's own cgroup whose real or
effective uid is the agent's, other than its file helper, is killed (read
from `/proc`, repeating while new ones appear); processes in other cgroups
(the user's systemd, cron) are untouched. An agent run without changing
identity (tests) is not swept.

**Plugins** run as the system user `agent-provider` (no login, no home),
with the credentials file's variables and a minimal `PATH` in their
environment. No agent can read `/etc/agent` or another user's environment.

## The daemon

`agent daemon` is one systemd service (`Restart=always`) for the whole tree.
An agent's id is its path from root (`main`, `main/agents/research`); it
keys journals, delivery records and the user's comment field. Root has
control directories but no loop, inbox, journal or owner.

- **Startup.** Require root. Refuse startup if the legacy `pool.json`
  remains in `/var/lib/agent`. Resolve the provider user, start root's
  helper, create `/home/.inbox` (0711), then poll about once a second.
  Each poll reads the agent users from the passwd file, finishes any
  deletion in progress and walks the tree.
- **Discovery.** Walk the tree breadth-first, listing each node's `agents/`
  through its own helper without following symlinks. A control directory is
  a real directory owned by the node's user in an `agents/` that is itself
  one, named by one plain name not starting with `.` and without commas,
  colons (the id rides in the passwd comment field) or control
  characters. One not yet running whose id names a user is admitted with
  it (a restart: the home is kept), or else with a new user if it holds a
  regular `config.json`; otherwise it is left alone. Failures are logged once
  and retried next poll. A known agent is kept unless its control directory
  is certainly gone. A `config.json` in an admitted agent's control directory
  is ignored.
- **Admission.** Unless the agent already has a user: refuse when
  `max_agents` users exist, else create the user `agent-N` for the lowest
  N no user has, its id in the comment. Prepare the home (2750, setgid)
  and the inbox (1770, see Messages); start the user's helper; clear what
  a previous user of the name may have left in the home; set the group's
  members; create `inbox/processed` and `agents/` where missing (`mkdir`
  0750; an existing directory of the user's is left as it is, anything
  else of that name fails the step). Link `~/inbox` and
  write the seed `README.md` where missing; grant the user `wx` on its
  parent's inbox (not for root's children); move the starting `config.json` into the home
  unless it already has one; enable lingering; create the journal
  directory; write the `home` link (never recreating a control directory
  that was removed). A failed step is retried next poll. The control directory's
  device and inode are part of the agent's identity, so renaming or
  recreating it makes a new agent. A deleted `home` link is written again
  only at the next admission (a restart), so `rm -r` of a control directory
  never races it.
- **Admission errors.** `max_agents` users existing ("Agent limit reached")
  keeps the agent out: the reason goes to its `ERROR` and the service log, and the
  parent's inbox is told once per reason (root's children: the service log
  only). A starting `config.json` over 1 MiB fails adoption, which is
  logged once and retried each poll until the parent shrinks it in place.
- **Runs.** One goroutine per agent, one run at a time.
- **Graceful stop.** On SIGTERM, start no new runs or deliveries and let
  active runs finish for up to 15 minutes; any still going are interrupted
  and resumed on the next start (`KillMode=mixed`, `TimeoutStopSec=17min`).
- **Out of memory.** The unit sets `OOMPolicy=continue`: when the kernel
  kills a process for memory, only that process dies, and its command
  returns the failure to its agent.
- **Removal.** When a control directory disappears or is replaced, its agent
  and all descendants are removed, deepest first: each loop kills its
  running command, writes the end marker (`reason: "removed"`) and exits,
  then its user is deleted. Journals remain.
- **Deletion.** Mark the user removed (its comment becomes `removed,` and
  the id, a comma being impossible in an id, so a control directory made
  again under that id gets a new user rather than this one); disable lingering; remove its crontab; stop its
  user manager and kill its processes; remove its files in `/tmp`,
  `/var/tmp` and `/dev/shm`, as the user; move its journal directory to
  the nearest remaining ancestor's group; remove its inbox (as root, under
  root's directory, following no link); `userdel -r`, which removes the
  home and the group and takes the user out of its descendants' groups. An
  interrupted deletion finishes on the next start, from the mark; a failed
  one is retried every poll.

### Known limits

- While stat fails on a not-yet-running child's control directory, messages
  for it wait.
- Deletion leaves links in `/home`. An installation upgraded from 0.3 has
  `/home/agent` leading to main's home, which nothing removes.

## The loop

What a run does, as the agent sees it, is the manual's "Runs". How:

- **Waking and collecting.** Waking needs a regular inbox file whose name
  does not start with a dot; collection takes every regular file, dot-files
  included, and skips directories.
- **Staging.** Every file the harness writes into an inbox (a message, a
  note) is written through the agent's helper with its temporary file in
  the agent's home directory and renamed into the inbox, so a run never
  collects one half written. A crash leaves at worst a dot-file in the
  home.
- **Labels.** An inbox file is labelled by the uid the helper's listing
  reports as its owner: the parent's uid (root's for a top-level agent) is
  `owner`, the uid of a running child of the agent is `agents/NAME`, and
  anything else is `data`. The kernel set the uid, so nothing an agent
  writes carries another's label.
- **Images.** Detected with `http.DetectContentType` and shown when the
  type is in the model's `image_types`; a file longer than the 16 MiB read
  limit is a binary note. Size and decoding limits are the plugin's. A
  shown image is copied into the journal directory first; one whose copy
  cannot be saved is not shown. The anthropic API's 32 MB request limit is
  reported by its plugin as `context_overflow`.
- **First-call guard.** A `context_overflow` on a run's first call writes
  `ERROR` instead of the reset note and waits for new input, so resets
  cannot loop.
- **Empty replies.** One with neither text nor a command may be a failure or a
  choice to stay silent, and nothing tells them apart. The same request is sent
  once more, once a run, without the empty reply, so the agent is not prompted.
  The next empty reply ends the run as `done`, with a line in the service log.
- **Provider failures** are retried in the loop, waiting longer than the
  backoff if the provider asks (`retry_after_ms`); after 3 consecutive
  failures the error goes to `ERROR` and the service log.
- **Last working settings.** An `invalid_request` on a run's first call would
  end every run before the agent could mend `config.json`. The run instead goes
  on, once, with the config of the agent's newest successful call, found in its
  journals (`internal/daemon/fallback.go`), if that differs, is for the same
  provider and still passes the check against `providers.json`. Another
  provider is never used: it could charge an account, and see messages, that the
  agent was moved away from. The config is used whole, since dropping one
  option could raise the price. Removing an agent ends its newest journal with
  reason `removed`, so a later agent of the same name does not get its
  settings. A `wrong_tier` error never falls back.
- **Strings.** Every note, the system prompt and the `sh` tool are in
  `internal/daemon/messages.go` and `internal/proto`.

## Messages

What agents send and receive is the manual's "Messages". The daemon is not
in the path: the sender writes the file into the recipient's inbox, and
the kernel's record of who wrote it is the label (see Labels).

- **Where.** An agent's inbox is `/home/.inbox/agent-N/`, outside its home,
  under a root-owned directory anyone may traverse but not list: a
  subagent reaches its owner's inbox without entering the owner's home,
  which stays closed to it. The daemon creates it as root at admission
  (the parent directory is root's, so the path cannot have been swapped
  for a link), 1770 and the agent's; the agent's helper creates
  `processed/` inside it, and each run links `~/inbox` to it. It shares a
  filesystem with the homes, so a file staged in a home is renamed in.
- **Down.** The inbox's group is the agent's own, whose members are its
  ancestors (see Groups), so its parent writes straight into it; the
  sticky bit keeps anyone from removing or renaming another's file. At
  admission the parent's uid also gets the group's access to the home (`rx`)
  and the inbox (`rwx`), by `setfacl` run as the child: the command that
  created the child started before the group existed. A removed agent's
  home and inbox are closed (0700) first, in case its parent's uid is reused
  before they are gone, and what a home or inbox left behind grants is cleared
  before a new agent gets it. Root writes into a top-level agent's inbox as root.
- **Up.** At admission the daemon grants the child's uid `wx` on the
  parent's inbox by running `setfacl -m u:UID:wx` on it as the parent
  through `shell.Run` (never as root), and each run links `~/owner` in the
  child's home to that inbox. A grant that fails holds admission, logged
  once and retried. At deletion the grant is revoked the same way, as long
  as the parent still has a user; a failure is logged and not retried,
  since a uid that comes back for another agent is labelled `data` anyway.
  Root has no inbox, so a top-level agent has no `~/owner`.
- **Links.** The helper never reads through a symlink: a child that
  swapped its own inbox file for a link cannot make its parent's harness
  read what the link points at; the file is reported unreadable instead.
- **Unreadable.** A file closed to the recipient is delivered as an error, and
  its owner, if it is the recipient's parent or running subagent, gets a note;
  otherwise the service log does. The harness never reads or opens it with
  more rights than the recipient's: a file's uid says whose it is, not who put
  it there, and an agent can move another's private file from a shared
  directory into its own inbox.
- Nothing is logged: the inbound side is in the recipient's journal, with
  its label.

## Journal

- One JSONL file per run at `/var/log/agent/<id>/<UTC timestamp>.jsonl`; a
  child's directory nests inside its parent's. Root-owned in the agent's
  group: directories 0751, files 0640.
- **Write failures.** The daemon exits on journal errors, including image
  copies. Each record is synced before the next action. A failed append
  attempts to truncate the incomplete record. Inbox files move to
  `processed/` after recording. If the move fails, the record is retracted.
- **Crash recovery.** When the newest journal lacks an `end` record, the
  agent waits for delivery of the interruption note before marking that
  run interrupted and starting work. The note uses the run timestamp so
  a restart during marking can reuse the pending note.

## LAWS.md and OWNER.md

Root edits `/etc/agent/LAWS.md`, which is read through root's helper and is the
same for every agent. It comes before `OWNER.md`, whose header then says that
the laws outrank it. Both follow the rules below.

Root edits `/etc/agent/agents/NAME/OWNER.md`; an agent edits
`~/agents/NAME/OWNER.md`. There is no command, and the installer never
touches either file. `OWNER.md` is read through the parent's helper. Without content in either, the
first segment is the system prompt alone, so the cached prefix is
unchanged. What the agent sees is in the manual. The control directory is
the parent's and the agent has no way into it, so nothing checks its
owner or mode.

## Configuration validation

Each run checks `config.json` against `providers.json`, the cached
`describe` output: the provider is installed and the model is one of its.
No plugin runs at a run's start; options are the plugin's to reject, with
`kind: "invalid_request"`. On failure the reason also goes to the service
log; root's children's failures go to the log only.

## Plugin protocol

The protocol (version 1) is a public contract, in [plugins.md](plugins.md)
with what plugin authors need: `describe`, `complete`, the error kinds and
the image rule. How the daemon acts on it: a `context_overflow` ends the
run with a reset or triggers the first-call guard; an `invalid_request`
ends the run with reason `invalid` and the message in `ERROR`; anything
else is retried. The daemon interprets only `image_types` and the error
kinds; `usage` is journaled and `caching` cached in `providers.json`,
neither interpreted. An older plugin that omits `caching` still works, so
the version is unchanged.

## Plugins

Sources live in `plugins/<name>/`; releases publish each as
`plugin-<name>-linux-<arch>`, and `install.sh` verifies the ones it
installs against the checksums pinned in it. `agent provider install`
itself trusts the local file supplied by root.

All three plugins check an image's header before sending it. If the provider
still rejects the request as malformed, images that do not decode in full are
replaced by a text block and the request is sent once more. WebP, which Go
cannot decode, is always replaced then.

- **anthropic**: Messages API, `ANTHROPIC_API_KEY`. Cache markers on each
  system segment (at most the last three) and the latest message. Declares
  JPEG, PNG, GIF and WebP; each image follows its message's text as a text block
  naming the file and an image block. An image over 5 MiB, undecodable, or
  over 8000 px a side is replaced by a text block saying so and naming the
  file, so the request still goes through. HTTP 413 is `context_overflow`
  and a 400 that is not an overflow is `invalid_request`. Exposes the models' reasoning settings as
  options, taken from the current Anthropic documentation. Its `caching`
  text gives the 5-minute lifetime, the read and write multipliers and each
  model's minimum cacheable prompt, from the current documentation.
- **openai**: [Responses](https://developers.openai.com/api/docs/guides/reasoning)
  with `store: false`. System segments become instructions. The plugin
  replays all output items in order through `opaque`, including encrypted
  reasoning, and pairs each shell result with the provider’s function
  call ID. Cached tokens are subtracted from input and counted separately.
  An `OPENAI_MODELS` entry ending in `+images` declares JPEG, PNG and WebP; each
  image follows its message's text, behind a label naming its file, with
  `detail: high`, which fits a photo in about 3,000 tokens on current models.
  One that cannot be decoded is replaced by a text block saying so.
- **openai-compatible**: Chat Completions with function calling.
  `OPENAI_BASE_URL`, `OPENAI_API_KEY` and `OPENAI_MODELS` (model ids, each
  optionally `id=context_tokens`, and `+images` as above). The system segments
  are joined by blank lines into one system message; it sends no cache markers, reports the
  server's `cached_tokens` as `cache_read_tokens`, and `cache_write_tokens`
  is always 0. Its `caching` text says so and describes OpenAI's automatic
  prefix caching.
- **Tiers.** `service_tier` (both OpenAI plugins) and `speed` (anthropic) are
  options like the reasoning level, checked against the known names before the
  call; what a model supports is the provider's to reject. `SERVICE_TIERS` and
  `SPEEDS` in the root-only credentials file limit them (see
  [plugins.md](plugins.md#limiting-the-processing-tier)). They are read on
  every call, so a change applies from the next one; `providers.json` shows it
  after `agent provider install`. `speed: standard` is the API's default and is
  not sent. `fast` on Claude Opus 5 adds the beta header it needs. A
  `flex_unavailable` error is retried at flex, and its message says that flex
  has no spare capacity and where the tier is set.
- **replay**: scripted replies for tests. `REPLAY_SCRIPT` (JSONL responses
  after a header describing models) and optional `REPLAY_LOG`.

## The binary

`agent daemon` (the service, root only), the hidden `agent _fsio` (the file
helper), `agent provider install NAME FILE` (root: install the local
plugin binary as NAME,
prompt for missing settings and refresh `providers.json`) and
`agent help`. The commands 0.7.0 kept (`new`, `remove`, `send`, `message`,
`messages`, `log`, `provider describe`, `version`) were removed in 0.8.0.

Called as `bot`, through the link the installer makes, the binary is the
human's chat command (`internal/chat`). The daemon does not know about it. It
runs itself again with `sudo` unless root, writes the message to a temporary
file in `/home/.inbox` (root's, so no agent can interfere) and renames it into
`/home/.inbox/agent-N/`, never through a link in the agent's home. It then
follows the journal from where it ended before the message: past the
message's `inbox` record, it prints the text of the reply that ends the run,
without control characters, and follows a `context` or `interrupted` end into
the next run. While it waits it shows the agent's `ERROR`.

## Source

The installer stages a checkout of the release tag before stopping the
service. The release checksum covers the tracked tree except the checksum
block itself. The installer removes the Git remote and registers just the
root-owned checkout as a Git safe directory for other users. It switches
the checkout while the service is stopped and restores the previous one
on rollback. Each run creates the home link if absent.

## Seed files

`internal/seed/README.md`, written by admission where the home lacks one:
a short starting README that points to `~/source/` and says the file is the
agent's. There is no seed `TASK.md`; one an existing agent has is an
ordinary file of its own, which the harness neither reads nor writes.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/SEAN-7/bot/vX.Y.Z/bot/install.sh | sudo sh
```

`install.sh` pins its version and the checksums of
the `agent` binary and the release's plugins. It:
1. Installs Git and `acl` if missing, downloads the binary from the
   release into a root-only temporary directory and verifies it.
2. Treats a machine with `/var/lib/agent/version` or `/etc/agent/agents/main`
   as an upgrade, and refuses, before changing anything, one older than
   0.9.0. The v0.9.0 daemon migrates the old pool and inboxes. Installations
   predating 0.4.1 must first upgrade to 0.4.1.
3. Stops the service (runs finish first), installs the binary, keeping the
   previous one to restore if anything fails before the service starts, and
   creates `agent-provider` and the directories above. Links `bot` to it,
   with a warning instead if something else has that name.
4. Fresh install: asks for a provider, downloads it, verifies it against
   the pinned checksum, installs it with `agent provider install` (which
   prompts for its settings), and asks for a model. Upgrade: reinstalls
   each installed plugin of the release the same way, keeping the old one with
   a warning if that fails. Plugins from elsewhere are left as they are.
5. Installs and starts the service, then writes `/var/lib/agent/version`.
6. Fresh install: creates `/etc/agent/agents/main` (0700) and writes its
   `config.json`, saying how to retry if that fails; the daemon admits it.

### Offline releases

The release workflow packages the installer, binaries for one architecture
and a Git bundle of the release tag and its ancestors. Offline mode limits
Git to local files and uses the usual binary and source checksums.

### Export and import

`agent export` writes a tar while the daemon runs. It copies every agent's home,
inbox, journals and crontab, then copies again what changed, until little does.
For the last round it takes a lock that each command holds while it runs, so no
command is half done, and freezes the cgroups of the agents' users, which hold
their timers and services. That pause ends after two minutes at most, and at once
if the export dies. A run may still be under way; on the new machine it counts
as interrupted.

The last entry, `contents.json`, lists the format's number, the agents, and each
file's path, mode, time, size and SHA-256. The list, not the tar headers, is what
is restored, so a file without it is incomplete. When a name repeats, its last
entry counts. A file may start with other parts, each ending in a list of its own
without agents.

`agent import` treats the file as hostile. It reads all of it and checks every
sum and path before it changes anything, needs a machine without agents, and
removes what it made if it fails. Each path must be in a tree of a listed agent,
below a directory that the file also lists. Agents get new users with whatever
numbers are free. Files belong to them, journals to root. Only the nine
permission bits are kept, and there are no devices or hard links. Symlinks exist
only in homes, where an agent could make them itself, and are made last, so
nothing is written through one. An unread message in an inbox comes back labelled
`data`: only the kernel's record says who wrote a file, and a file can't bring it.

**Releases** are reproducible (`CGO_ENABLED=0`, `-trimpath`, empty build ID,
toolchain pinned in `go.mod`). `scripts/release.sh` builds everything and
writes the checksums in `install.sh`; the tag's workflow rebuilds and
refuses to publish if any checksum differs.

## Tests

Paths, user names and timings are configurable, so tests run in a temporary
root against the replay plugin. Privilege tests need root
(`AGENT_ROOT_TESTS=1`) and create real users under a test prefix.
`../test.sh` runs them in their own mount and process namespaces, with
private copies of `/etc` and `/var`, so they do not touch the machine. There
is no systemd in there, so lingering is not tested.
