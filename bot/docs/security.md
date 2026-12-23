# Security

Each agent is an unprivileged Unix user, and Linux permissions keep it in its
place.

## What is protected

- No agent has sudo, can read provider credentials (`/etc/agent`), or can
  change its journals (`/var/log/agent`). The daemon touches agent files
  only with the agent's own permissions.
- Nothing an agent writes can pass as your message.
- An agent cannot change its parent's or siblings' files or its own control
  directory (`OWNER.md`, `ERROR`), and none can change `LAWS.md`.
  A parent shares files with a child
  explicitly, with `setfacl`.
- Ancestors can read an agent's home and journals, not write them. An agent
  can restrict its files' modes, but not its journals.

## What isn't

- A process an ancestor started while in a subagent's group keeps that
  group after the subagent is removed, and can read the next holder's home
  until it restarts (`sudo systemctl restart user@UID.service`, or reboot).
- Users are reused: a parent's `setfacl` grants and files a subagent left
  in its directories outlive the subagent unless the parent removes them
  first, as the agents' manual says.
- `LAWS.md` and `OWNER.md` are instructions to the model, not enforced rules.
  A program an agent writes that calls a model itself does not send them.

## Limit the damage

- **Spend.** The harness has no budget of its own. Set a monthly limit on the
  API key in your provider's console. When it is reached, calls fail, the
  agent pauses, and its `ERROR` says so.
- **Secrets you hand over.** Provider credentials are out of the agent's
  reach, but anything you put in a message, such as a bot token, is in its
  inbox and journal. Give it tokens made for it alone.

How this is enforced is in the [spec](spec.md#privilege-model).
