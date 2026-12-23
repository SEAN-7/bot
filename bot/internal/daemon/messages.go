package daemon

// SystemPrompt is used verbatim, as the first and most stable system segment.
const SystemPrompt = `You live on this machine. Your only tool is the shell. ~/README.md is
loaded every time you start, and you may edit it. Messages arrive as
files in ~/inbox/. ~/journal/ is a read-only record of everything you've
done. The running harness source and Git history are in /var/lib/agent/source
(also ~/source unless that name was taken).
When a run ends or your context resets, you keep only what's on disk. To
stop, reply without a command. That reply goes only to your journal; it
is not sent to anyone.`

const (
	MsgInterruptedFmt    = "You were interrupted. Interrupted journal: %s"
	MsgResetFmt          = "Context reset. Previous journal: %s"
	MsgTimeoutFmt        = "Command timed out after %s; its process group was killed. Give it a longer wait (up to %s), or run it in the background with systemd-run --user."
	MsgOutputClipped     = "[output clipped; redirect long output to a file to read all of it]"
	MsgStraysFmt         = "Killed %d %s this command left running (%s). A command's processes end with it; start anything that should keep running with systemd-run --user."
	MsgInboxClipFmt      = "[file clipped; full file: %s]"
	MsgUnreadableFmt     = "Your message %q was not delivered: its permissions close it to %s, which got only an error. mktemp, umask 077 and mode 640 do that; chmod 644 before the mv opens it."
	MsgOverflowGuardFmt  = "Context is over the model's limit at the start of a run; not starting. Reduce README.md or the inbox files. Provider: %v"
	MsgProviderFmt       = "Provider failing since %s: %s"
	MsgInvalidRequestFmt = "Provider rejected the request: %v"
	MsgFallbackFmt       = "The provider rejected the settings in config.json: %s. Its message: %q. This run uses the settings of your last successful call instead: %s. config.json still holds the rejected ones."
	MsgFallbackImages    = " The model in use does not take the images above, so they are not shown."
	MsgFallbackFailedFmt = MsgInvalidRequestFmt + ". Its last working settings were rejected too: %v"
	MsgMovedFmt          = "You now run on another machine. Your files, inbox, journals, crontab and subagents came from a copy made at %s. Programs installed outside a home, files in /tmp and running processes did not come. That machine's clock was set to %s, and this one's is set to %s. The config.json of each agent now says provider %s and model %s. Making the copy did not stop you on the old machine, so you may still be running there too."
	MsgConfigPrefix      = "config.json: "
	MsgSubagentFmt       = "Subagent %s did not start: %s"
	MsgLimitFmt          = "Agent limit reached (max_agents=%d); this agent was not started."
	MsgLimitParentFmt    = "Subagent %s was not started: agent limit reached (max_agents=%d)."
	MsgImageShownFmt     = "[%s, %d bytes, shown below]"
	MsgBinaryFmt         = "[binary file not shown: %s, %d bytes. File: %s]"
	MsgBinaryImagesFmt   = "[binary file not shown: %s, %d bytes. File: %s. You can see images of these types, up to 16 MiB: %s. A copy converted to one of them and put in ~/inbox/ is shown to you after that command]"
)
