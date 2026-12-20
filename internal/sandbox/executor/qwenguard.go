package executor

import (
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A HOME OR A REPOSITORY CANNOT SWITCH CREWLET'S OWN SERVER OR HOOK OFF, OR
// TURN ON MEMORY THE RUN KEEPS OFF, UNSEEN. Qwen Code 0.28.4 adds
// `mcp.excluded`, `mcp.allowed`, `permissions.deny`, `tools.exclude` and
// `tools.disabled` up across its settings files, which the run's system tier
// does not undo; its `disableAllHooks` and safe mode (QWEN_CODE_SAFE_MODE)
// switch every hook off, the skill hook among them, which the run never
// overrules; QWEN_CODE_MEMORY_STRUCTURED_RECALL and QWEN_CODE_MEMORY_TEAM turn
// on, over the run's settings, what they keep off, and QWEN_CODE_MEMORY_LOCAL
// moves the project's notes out of the run's memory (measured). The wrapper
// unsets the four variables, which a `.env` or a settings `env` would set
// again. So the script's helper reads them before Qwen Code starts and refuses
// the run naming the file, the key and the entry (qwen_helper.mjs's guard).

// qwenGuard is the guard's arguments for req, a flag and its value each: the
// run's own servers ([crewletServers]) and, for a run handed skills, the hook
// that reports their loads and their listed names; "" for a run with none to
// guard.
func qwenGuard(req sandbox.RunRequest) string {
	var b strings.Builder
	for _, name := range crewletServers(req.MCPServers) {
		b.WriteString(" --server " + shellword.Quote(name))
	}
	if len(req.Skills) > 0 {
		b.WriteString(" --hook " + shellword.Quote(qwenHookName))
	}
	for _, s := range req.Skills {
		b.WriteString(" --skill " + shellword.Quote(qwenSkillName(s)))
	}
	return b.String()
}

// qwenHookName is how the guard names the run's skill hook: the event and the
// tool it fires after ([qwenSettings]).
const qwenHookName = "PostToolUse(skill)"
