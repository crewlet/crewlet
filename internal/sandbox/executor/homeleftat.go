package executor

import (
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

var (
	_ homeLeaver = ClaudeCode{}
	_ homeLeaver = Codex{}
	_ homeLeaver = Copilot{}
	_ homeLeaver = Hermes{}
	_ homeLeaver = Pi{}
	_ homeLeaver = QwenCode{}
)

// checkoutLeft is where in the home a checkout home's put-back can leave k
// ([homeLost]): the instruction file it holds, or the skills directory it
// copies into.
func checkoutLeft(h checkoutHome, k sandbox.HomeLeftKind) (string, bool) {
	switch {
	case k == sandbox.HomeLeftInstructions && len(h.agents) > 0:
		said := make([]words.Said, len(h.agents))
		for i, a := range h.agents {
			said[i] = words.Said(a) // a path, written as the box names it
		}
		return words.Or(said), true
	case k == sandbox.HomeLeftSkills && h.skills != "":
		return h.skills, true
	}
	return "", false
}

func (c ClaudeCode) homeLeft(p Paths, k sandbox.HomeLeftKind) (string, string, bool) {
	if k == sandbox.HomeLeftSettings {
		return "Claude Code", p.ClaudeState(), true
	}
	at, ok := checkoutLeft(c.checkoutHome(p), k)
	return "Claude Code", at, ok
}

func (c Codex) homeLeft(p Paths, k sandbox.HomeLeftKind) (string, string, bool) {
	if k == sandbox.HomeLeftSettings {
		return "Codex", p.CodexLiveConfig(), true
	}
	at, ok := checkoutLeft(c.checkoutHome(p), k)
	return "Codex", at, ok
}

func (c Copilot) homeLeft(p Paths, k sandbox.HomeLeftKind) (string, string, bool) {
	if k == sandbox.HomeLeftSettings {
		return "GitHub Copilot CLI", p.CopilotSettings(), true
	}
	at, ok := checkoutLeft(c.checkoutHome(p), k)
	return "GitHub Copilot CLI", at, ok
}

func (h Hermes) homeLeft(p Paths, k sandbox.HomeLeftKind) (string, string, bool) {
	at, ok := checkoutLeft(h.checkoutHome(p), k)
	return "Hermes Agent", at, ok
}

func (p Pi) homeLeft(paths Paths, kind sandbox.HomeLeftKind) (string, string, bool) {
	at, ok := checkoutLeft(p.checkoutHome(paths), kind)
	return "Pi", at, ok
}

// homeLeft names Qwen Code's own context file for its instructions: the file
// a run held is the first of the home's that was there ([Paths.QwenContextHomes]),
// resolved in the box at the run's start, so QWEN.md where no setting renames
// it and else the one context.fileName names, which the note says.
func (q QwenCode) homeLeft(p Paths, k sandbox.HomeLeftKind) (string, string, bool) {
	if k == sandbox.HomeLeftInstructions {
		return "Qwen Code", p.QwenDir() + "/QWEN.md (or the context file its context.fileName setting names)", true
	}
	at, ok := checkoutLeft(q.checkoutHome(p), k)
	return "Qwen Code", at, ok
}
