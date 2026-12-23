package cli

// Usage lists the commands. Everything else an agent, or root, does with the
// harness is a file, described in the manual.
const Usage = `Usage:
  agent provider install NAME FILE    install a local provider plugin (root)
  agent export                        write everything the agents have to stdout, as a tar (root)
  agent import FILE [PROVIDER MODEL]  check an export, or with a model start from it (root)
  agent help                          this text
  agent daemon                        run the service (root only)

Messages, subagents, journals, providers and the version are files,
described in /var/lib/agent/source/bot/docs/manual.md.
`
