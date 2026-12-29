package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// grokNotices is what Grok Build has yet to tell a run's main agent: that a piece of its
// background work ended, or a shell's output matched what the agent asked to be told of
// (`notify_on_output`). GROK TELLS IT IN A TURN IT OPENS ITSELF, and opens none while one
// is under way, its agent's rest in the Stop hook included, so a notice that came inside a
// turn waits for the hook with nothing on the Stop's list to show it. Grok's own log writes
// down, each line under its session, a notice as it comes and the turn it opens on one;
// those that wait beside that one are told in the same turn, in their order, a line each
// that names none (measured on 2.0.15 and 2.0.30, as is all this reads). Once the agent has
// seen a shell's end itself (`Await`), nothing of that shell is told any more, its end or a
// match that came before it, which only the run's stream says, as it alone says which call a
// shell's number is of.
type grokNotices struct {
	log, stream *recordTail
	session     string
	untold      []grokNotice
	calls       map[string]string // each piece's call, by the piece's own id
	seen        map[string]bool   // the calls whose end the agent saw itself
}

// grokNotice is one notice: a piece's end, or a match in its output.
type grokNotice struct {
	piece string // a sub-agent's session, a shell's number
	match bool
}

// newGrokNotices reads the notices of session past the launch's end of f's -log, whose
// size -daemon-start names ([Paths.GrokLog] of internal/sandbox/executor), and nil where
// the launch could not measure it: what an earlier run was never told of is not this one's.
func newGrokNotices(f flags, session string) *grokNotices {
	from, err := readDaemonStart(f.daemonStart)
	at, measured := from[filepath.Base(f.log)]
	if err != nil || f.log == "" || !measured {
		return nil
	}
	return &grokNotices{log: &recordTail{path: f.log, off: at}, stream: &recordTail{path: f.stream}, session: session,
		calls: map[string]string{}, seen: map[string]bool{}}
}

// wait reports whether one waits for the Stop hook to return. ONLY ONE BOTH RECORDS TELL
// WHOLE DOES: a hook that lets go for a turn Grok never opens leaves its agent at rest
// with nobody holding it, so a piece the stream does not name, and a record that cannot
// be read, say nothing.
func (n *grokNotices) wait() bool { return n.read() && slices.ContainsFunc(n.untold, n.waits) }

// ends is the pieces whose end waits so, oldest first.
func (n *grokNotices) ends() []string {
	var pieces []string
	if n.read() {
		for _, one := range n.untold {
			if !one.match && n.waits(one) && !slices.Contains(pieces, one.piece) {
				pieces = append(pieces, one.piece)
			}
		}
	}
	return pieces
}

// read reads both records on, and reports whether they were read whole.
func (n *grokNotices) read() bool {
	return n != nil && n.stream.read(n.streamed) == nil && n.log.read(n.logged) == nil
}

// waits reports whether Grok is to tell one: any but of a piece whose end its agent saw.
func (n *grokNotices) waits(one grokNotice) bool {
	call, named := n.calls[one.piece]
	return named && !n.seen[call]
}

// The words of Grok's log lines the notices are read by, 2.0.15's and 2.0.30's alike: one
// came, a turn was opened on one, and one was told in a turn opened on another.
const (
	grokNoticeCame   = "agent-host background task completion recorded"
	grokNoticeTold   = "agent-host wake turn recognised"
	grokNoticeBeside = "agent-host wake message not bound"
)

// grokMatch stands in a match's id between its shell's number and the match's own.
const grokMatch = ":task_progress:"

// grokWoke is a turn's prompt id where a notice opened it: `task-completed-<call>#<turn>`
// for a shell's end, the shell's number for the call where a match did, and
// `subagent-completed-<session>#<turn>`.
var grokWoke = regexp.MustCompile(`^(?:task|subagent)-completed-(.+)#[^#]*$`)

// logged takes one line of Grok's log.
func (n *grokNotices) logged(line []byte) {
	if !bytes.Contains(line, []byte(grokNoticeCame)) && !bytes.Contains(line, []byte(grokNoticeTold)) &&
		!bytes.Contains(line, []byte(grokNoticeBeside)) {
		return
	}
	var e struct {
		Session string `json:"sid"`
		Message string `json:"msg"`
		Context struct {
			Task   string `json:"task_id"`
			Prompt string `json:"prompt_id"`
		} `json:"ctx"`
	}
	if json.Unmarshal(line, &e) != nil || e.Session != n.session {
		return
	}
	switch {
	case e.Message == grokNoticeCame:
		piece, _, match := strings.Cut(e.Context.Task, grokMatch)
		n.untold = append(n.untold, grokNotice{piece: piece, match: match})
	case e.Message == grokNoticeTold:
		if of := grokWoke.FindStringSubmatch(e.Context.Prompt); of != nil {
			n.told(func(one grokNotice) bool {
				return (one.match && one.piece == of[1]) || (!one.match && n.calls[one.piece] == of[1])
			})
		}
	case strings.HasPrefix(e.Message, grokNoticeBeside):
		n.told(n.waits)
	}
}

// told drops the first notice that is one Grok has told.
func (n *grokNotices) told(is func(grokNotice) bool) {
	if i := slices.IndexFunc(n.untold, is); i >= 0 {
		n.untold = slices.Delete(n.untold, i, i+1)
	}
}

// grokLeftShell and grokLeftAgent are Grok's own words for a piece of work a call left in
// the background: a shell's number, the last its words name, since the command stands
// before it; and a sub-agent's session (internal/sandbox/executor's grokShells and
// grokAgents read the same).
var (
	grokLeftShell = regexp.MustCompile(`(?s)^.* task ([0-9]+)[ .]`)
	grokLeftAgent = regexp.MustCompile(`^Subagent started in background\.\nsubagent_id: ([0-9a-f-]+)\n`)
)

// streamed takes one line of the run's stream: a call that left work in the background, or
// an `Await` that saw a shell's end; one that found the shell at work, whatever match it
// saw, names none there.
func (n *grokNotices) streamed(line []byte) {
	if !bytes.Contains(line, []byte(`"type":"BackgroundTaskStarted"`)) && !bytes.Contains(line, []byte(`"type":"TaskOutput"`)) &&
		!bytes.Contains(line, []byte("Subagent started in background.")) {
		return
	}
	var e struct {
		Output struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Call    string `json:"task_id"`
			File    string `json:"output_file"`
			Summary string `json:"summary"`
			Result  struct {
				Call   string `json:"task_id"`
				Status string `json:"status"`
			} `json:"Result"`
		} `json:"rawOutput"`
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	switch out := e.Output; out.Type {
	case "BackgroundTaskStarted":
		number := strings.TrimSuffix(filepath.Base(out.File), ".txt")
		if of := grokLeftShell.FindStringSubmatch(out.Summary); of != nil {
			number = of[1]
		}
		n.calls[number] = out.Call
	case "TaskOutput":
		if out.Result.Status != "" && out.Result.Status != "running" {
			n.seen[out.Result.Call] = true
		}
	case "Text":
		if of := grokLeftAgent.FindStringSubmatch(out.Text); of != nil {
			n.calls[of[1]] = of[1]
		}
	}
}
