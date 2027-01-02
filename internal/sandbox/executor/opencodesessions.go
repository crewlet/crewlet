package executor

import (
	_ "embed"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/config"
)

// openCodeSessionsPlugin is opencode_sessions.js, which tells an OpenCode run's own
// sessions from those a plugin of the box's opens beside it and from OpenCode's own work
// after the run, and keeps what those spend.
// Written as its directory's `index` module ([Paths.OpenCodeSessionsPlugin],
// [openCodeSteerEntry]), and named before our other plugins, which ask it.
//
//go:embed opencode_sessions.js
var openCodeSessionsPlugin []byte

// openCodeSessionsOptions is the plugin's options: where it keeps its lines and its word on
// OpenCode's own work after the run ([openCodePass]), and what that work gets none of: the
// tools of the run's bridge, by how each one's name begins, and the files the run is told in.
func openCodeSessionsOptions(paths Paths) map[string]any {
	return map[string]any{"file": paths.OpenCodeSpent(), "pass": paths.OpenCodePass(),
		"tools": openCodeToolPrefix(config.ToolServerName) + "_",
		"told":  []string{paths.System(), paths.OpenCodeCheckoutSections()}}
}

// openCodeSpentEvent is the type of the lines that plugin keeps ([Paths.OpenCodeSpent]),
// one a session, which the run's script adds to the stream with the list of the run's own
// ([openCodeUsageEvent]), and again once its server has gone ([openCodeStops]).
const openCodeSpentEvent = "crewlet.spent"

// openCodeSpent is such a line, all that a session spent in the run's server. The list
// speaks for one it holds ([openCodeEvents.ownSpend]).
type openCodeSpent struct {
	openCodeTotals
	// Beside is on one that is none of the run's, whose output is no answer of its agent's
	// ([sandbox.Result.OutputBeside]); Unsaid on one with a request whose tokens nobody has
	// said, its agent's or a summary's, under way or stopped; and Side on one with a text that
	// a model was to write beside those, without an answer.
	Beside bool `json:"beside"`
	Unsaid bool `json:"unsaid"`
	Side   bool `json:"side"`
}

// sideUnanswered implements [sideAsker].
func (d *openCodeEvents) sideUnanswered() bool {
	return slices.ContainsFunc(d.spent, func(s openCodeSpent) bool { return s.Side })
}

// noneSent implements [noneSender]: the plugin keeps a session's line from before its first
// request goes out, and here are lines, of what worked beside the run alone. Past the
// sessions kept, one of the run's own may be missing.
func (d *openCodeEvents) noneSent() bool {
	return len(d.spent) > 0 && len(d.spent) < openCodeTreeSessions &&
		!slices.ContainsFunc(d.spent, func(s openCodeSpent) bool { return !s.Beside })
}

// spentLine keeps one of those lines, in place of its session's before. Never more
// sessions than the list may hold, past which the run is marked as for a full list, and
// its transcript says so once.
func (d *openCodeEvents) spentLine(spent *openCodeSpent) {
	if spent == nil {
		return
	}
	at := slices.IndexFunc(d.spent, func(s openCodeSpent) bool { return s.ID == spent.ID })
	switch {
	case at >= 0:
		d.spent[at] = *spent
	case len(d.spent) < openCodeTreeSessions:
		if d.spent = append(d.spent, *spent); len(d.spent) == openCodeTreeSessions {
			d.transcript.add(activityline.Words(activityline.TagNote, fmt.Sprintf("this run's server may have worked in "+
				"more sessions than the %d it is charged for", openCodeTreeSessions)))
		}
	}
}
