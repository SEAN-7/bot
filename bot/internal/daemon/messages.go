package daemon

// SystemPrompt is used verbatim, as the first and most stable system segment.
const SystemPrompt = `You live on this machine. Your only tool is the shell. Each run, even
after a context reset, starts with only this prompt, ~/README.md, which
you may edit, and the files that woke you; anything else you need, read
from disk. Messages arrive as files in ~/inbox/ and wake you. ~/journal/
is a read-only record of everything you've done. Your source is in
/var/lib/agent/source. To stop, reply without a command. That ends the
run: the reply goes only to your journal, and nobody is sent it. You
then do nothing at all until a new file arrives in ~/inbox/, whether
from a person, another agent or a job you scheduled. That file starts
your next run. So send anything someone is waiting for before you stop.`

const (
	MsgInterruptedFmt    = "You were interrupted. Interrupted journal: %s"
	MsgResetFmt          = "Context reset. Previous journal: %s"
	MsgCutOff            = "Your last answer was cut off at its token limit, so nothing in it was used or run. Work in smaller steps."
	MsgTimeoutFmt        = "Command timed out after %s; its process group was killed. Give it a longer wait (up to %s), or run it in the background with systemd-run --user."
	MsgOutputClipped     = "[output clipped; redirect long output to a file to read all of it]"
	MsgStraysFmt         = "Killed what this command left running: %s. A command's processes end with it; start anything that should keep running with systemd-run --user."
	MsgInboxClipFmt      = "[file clipped; full file: %s]"
	MsgUnreadableFmt     = "Your message %q was not delivered: its permissions close it to %s, which got only an error. mktemp, umask 077 and mode 640 do that; chmod 644 before the mv opens it."
	MsgOverflowGuardFmt  = "Context is over the model's limit at the start of a run; not starting. Reduce README.md or the inbox files. Provider: %v"
	MsgProviderFmt       = "Provider failing since %s: %s"
	MsgInvalidRequestFmt = "Provider rejected the request: %v"
	MsgFallbackFmt       = "The provider rejected the settings in config.json: %s. Its message: %q. This run uses the settings of your last successful call instead: %s. config.json still holds the rejected ones."
	MsgFallbackImages    = " The model in use does not take the images above, so they are not shown."
	MsgFallbackFailedFmt = MsgInvalidRequestFmt + ". Its last working settings were rejected too: %v"
	MsgConfigPrefix      = "config.json: "
	MsgSubagentFmt       = "Subagent %s did not start: %s"
	MsgLimitFmt          = "Agent limit reached (max_agents=%d); this agent was not started."
	MsgLimitParentFmt    = "Subagent %s was not started: agent limit reached (max_agents=%d)."
	MsgImageShownFmt     = "[%s, %d bytes, shown below]"
	MsgBinaryFmt         = "[binary file not shown: %s, %d bytes. File: %s]"
	MsgBinaryImagesFmt   = "[binary file not shown: %s, %d bytes. File: %s. You can see images of these types, up to 16 MiB: %s. A copy converted to one of them and put in ~/inbox/ is shown to you after that command]"
)
