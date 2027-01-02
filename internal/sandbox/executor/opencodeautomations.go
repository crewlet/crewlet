package executor

import (
	"encoding/json"

	"github.com/crewlet/crewlet/internal/shellword"
)

// openCodeAutomationsOff adds to cfg the setting under which an OpenCode server makes
// and fires no automation: a prompt, a script or a shell command on a timer, a cron or
// an MCP event, kept in the box's database and worked off by whichever server runs
// there. EVERY SERVER A LAUNCH OR A SAVE STARTS HAS IT: nothing a run starts may fire
// outside it, and a person's own firing in one of ours is outside one too.
//
// It is the setting of 2.4.0 and newer, on unless a document turns it off. 2.3.2 knows
// automations as a flag alone, which [OpenCodeRunFlags] turns off.
func openCodeAutomationsOff(cfg map[string]any) map[string]any {
	cfg["automations"] = false
	return cfg
}

// OpenCodeRunFlags is the flags every server of ours starts with, and openCodeQuietFlags
// what one has besides that is not the run's own ([openCodeQuiet]): OpenCode's home memory
// off too, whose daily tidy-up would start in one that lives a second or two, be cut with
// it and count as done for the day (measured on 2.7.0).
//
// IN OPENCODE_FLAGS, after the flags the box has there: it outranks every document, and
// the last word on a flag counts (measured on 2.3.2 and 2.7.0). Said in the run's
// document instead, it would take a person's other experimental settings from their run
// on 2.3.2, which reads them all from the highest document that has any.
const (
	OpenCodeRunFlags   = "-automations"
	openCodeQuietFlags = "-home_memory"
)

// openCodeFlagsWas is the variable that holds the OPENCODE_FLAGS the box had, as
// openCodeDataWas its XDG_DATA_HOME.
const openCodeFlagsWas = "CREWLET_OPENCODE_FLAGS"

// openCodeQuiet is the shell before the first server a script starts for a command of
// its own (`--standalone`, the compaction point's): a configuration of
// [openCodeAutomationsOff] alone, above every document of the box and in place of what
// the box's environment carries, and [openCodeQuietFlags]. Such a server lives a second
// or two, and fired what was due in it (measured). The run's own is handed the run's
// configuration over it, and crflags for its flags.
func openCodeQuiet() string { return openCodeUnder(map[string]any{}) }

// openCodeUnder is [openCodeQuiet] with cfg's settings, which encode, beside them.
func openCodeUnder(cfg map[string]any) string {
	raw, _ := json.Marshal(openCodeAutomationsOff(cfg))
	return "export OPENCODE_CONFIG_CONTENT=" + shellword.Quote(string(raw)) +
		" " + openCodeFlagsWas + `="${OPENCODE_FLAGS+=$OPENCODE_FLAGS}"` + "\n" +
		`crflags="${OPENCODE_FLAGS:+$OPENCODE_FLAGS,}` + OpenCodeRunFlags + `"; export OPENCODE_FLAGS="$crflags,` + openCodeQuietFlags + `"` + "\n"
}
