package main

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// grokTask is one piece of work a Grok Build 2.0.15 Stop lists as still running
// (`backgroundTasks`, measured): a sub-agent by its session's id, a shell by the
// number of its terminal file, each Grok's own and so the same at every Stop.
type grokTask struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Status      string `json:"status"`
	Description string `json:"description"`
}

// grokPlainID is an id a file can be named by: Grok's own are uuids and numbers.
var grokPlainID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// grokWatch reads what a Grok Build run's main agent left running at a Stop: tasks, the
// Stop's list, against the harness's records beside transcript, the main agent's. Grok
// cannot add to the list while its agent rests in the hook, and the hook's input is never
// read again, so a piece has ended once its own record says so.
type grokWatch struct {
	tasks      []grokTask
	transcript string
	notices    *grokNotices
}

func newGrokWatch(in grokHookInput, f flags) *grokWatch {
	return &grokWatch{tasks: in.Tasks, transcript: in.Transcript, notices: newGrokNotices(f, in.Session)}
}

// look is [hookLook] over the list: a piece that ended since the Stop has not been told
// to the agent, which rests.
func (w *grokWatch) look(context.Context) ([]heldWork, error) {
	work := []heldWork{}
	for _, t := range w.tasks {
		if (t.Status != "" && t.Status != "running") || t.ID == "" {
			continue
		}
		kind := t.Type
		if kind != "subagent" && kind != "shell" {
			kind = "subagent" // a kind this build does not know holds the run as a sub-agent does
		}
		work = append(work, heldWork{ID: t.ID, Kind: kind, Name: holdName(t.Description),
			untold: grokTaskEnded(t, w.transcript)})
	}
	return work, nil
}

// short is the look of an ask whose agent has too few steps left for a turn Grok opens
// ([toldSteps]): every end Grok has yet to tell of, off its log too, is reported untold.
func (w *grokWatch) short(ctx context.Context) ([]heldWork, error) {
	work, err := w.look(ctx)
	for _, piece := range w.notices.ends() {
		at := slices.IndexFunc(work, func(p heldWork) bool { return p.ID == piece })
		if at < 0 {
			at, work = len(work), append(work, heldWork{ID: piece})
		}
		work[at].untold = true
	}
	return work, err
}

// asked is the look of an ask, over once Grok has something to tell its agent
// ([errHookLets]): a piece on the list ended, or a notice waits ([grokNotices]).
func (w *grokWatch) asked(ctx context.Context) ([]heldWork, error) {
	work, err := w.look(ctx)
	if w.notices.wait() || slices.ContainsFunc(work, func(p heldWork) bool { return p.untold }) {
		return nil, errHookLets
	}
	return work, err
}

// grokTaskEnded reports whether t's own record says it ended, measured on
// 2.0.15: a sub-agent's transcript (`subagents/<id>.jsonl` beside the main
// one's, or in a directory of its id) ends on `turn_ended`, as the run's script
// reads it (internal/sandbox/executor's grokAgents); a shell's terminal file
// (`terminals/<id>.txt`) names its process, gone once it ended, and a status
// once Grok stopped it. A record not found says nothing: the piece runs on.
func grokTaskEnded(t grokTask, transcript string) bool {
	if transcript == "" || !grokPlainID.MatchString(t.ID) {
		return false
	}
	dir := filepath.Dir(transcript)
	switch t.Type {
	case "subagent":
		for _, file := range []string{filepath.Join(dir, "subagents", t.ID+".jsonl"),
			filepath.Join(dir, "subagents", t.ID, t.ID+".jsonl")} {
			if strings.HasPrefix(lastLine(file), `{"type":"turn_ended"`) {
				return true
			}
		}
	case "shell":
		pid, status := grokTerminal(filepath.Join(filepath.Dir(filepath.Dir(dir)), "terminals", t.ID+".txt"))
		return (status != "" && status != "running") || (pid > 0 && processGone(pid))
	}
	return false
}

// grokTerminal is the process and status a shell's terminal file names in its
// head, between its two `---` lines (the command's output after them is the
// command's words): `pid: <n>` and `status: <word>`, 0 and "" for none.
func grokTerminal(path string) (pid int, status string) {
	f, err := os.Open(path) //nolint:gosec // a harness's record in the box
	if err != nil {
		return 0, ""
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	for n := 0; n < 32 && lines.Scan(); n++ {
		if lines.Text() == "---" && n > 0 {
			break
		}
		key, value, _ := strings.Cut(lines.Text(), ":")
		value = strings.TrimSpace(value)
		switch key {
		case "pid":
			pid, _ = strconv.Atoi(value)
		case "status":
			status = value
		}
	}
	return pid, status
}
