package executor

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/shellword"
)

// openCodeAutomationsOff adds to cfg the settings under which an OpenCode server makes
// and fires no automation: a prompt, a script or a shell command on a timer, a cron or
// an MCP event, kept in the box's database and worked off by whichever server runs
// there. EVERY SERVER A LAUNCH OR A SAVE STARTS HAS THEM: nothing a run starts may fire
// outside it, and a person's own firing in one of ours is outside one too.
//
// UNDER BOTH NAMES: from 2.4.0 OpenCode reads the top-level one, on unless a document
// turns it off; 2.3.2 reads the older one alone, off unless one turns it on (measured).
func openCodeAutomationsOff(cfg map[string]any) map[string]any {
	cfg["automations"] = false
	cfg["experimental"] = map[string]any{"automations": false}
	return cfg
}

// openCodeQuiet is the shell before the first server a script starts for a command of
// its own (`--standalone`, the compaction point's): a configuration of
// [openCodeAutomationsOff] alone, above every document of the box and in place of what
// the box's environment carries. Such a server lives a second or two, and fired what
// was due in it (measured). The run's own server is handed the run's over it.
func openCodeQuiet() string {
	cfg, _ := json.Marshal(openCodeAutomationsOff(map[string]any{})) // booleans cannot fail to encode
	return "export OPENCODE_CONFIG_CONTENT=" + shellword.Quote(string(cfg)) + "\n"
}
