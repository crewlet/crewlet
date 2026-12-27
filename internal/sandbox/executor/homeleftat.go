package executor

import (
	"github.com/crewlet/crewlet/internal/sandbox"
)

var (
	_ homeLeaver = ClaudeCode{}
	_ homeLeaver = Codex{}
	_ homeLeaver = Copilot{}
	_ homeLeaver = Hermes{}
	_ homeLeaver = Pi{}
	_ homeLeaver = QwenCode{}
)

// checkoutLeft is where in the home a checkout home's end can leave k
// ([homeLost]): the skills directory it copies into.
func checkoutLeft(h checkoutHome, k sandbox.HomeLeftKind) (string, bool) {
	if k == sandbox.HomeLeftSkills && h.skills != "" {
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

func (q QwenCode) homeLeft(p Paths, k sandbox.HomeLeftKind) (string, string, bool) {
	at, ok := checkoutLeft(q.checkoutHome(p), k)
	return "Qwen Code", at, ok
}
