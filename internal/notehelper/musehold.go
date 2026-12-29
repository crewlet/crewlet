package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// museWatch reads what a Muse Code run's main agent left running off its main session's
// records, which its Stop input does not list (measured): the file -pointer names on its
// first line, past the lines its second says were there at the launch, an earlier run's.
// A sub-agent is its `subagent_control` records' `subagent_id`, ended at its `result_ready`
// or once its own records end on a terminal, whatever its parent waits on
// (internal/sandbox/executor's museHeldJudge); a shell, the task of its first `exec-` chunk,
// says `background_running` and at last its `terminal_status` (its museShellsJudge).
//
// MUSE TELLS THE AGENT OF AN END ITSELF: it queues a notice of it in the session's inbox,
// while its agent rests in the hook too, and hands over all that wait with the next request,
// a hook's own words beside them, or in a run it starts on them once the hook returned
// (measured on 1.4.25 and 1.5.5).
type museWatch struct {
	pointer string
	main    *recordTail
	order   []string
	subs    map[string]*museSub
	shells  map[string]*museShell
	execs   map[string]string // the task of each shell, by its number
	names   map[string]string
	inbox   []museNotice
	// unheard is what ended since the main agent's newest request, oldest first, but
	// what a notice handed over since told of, and when each was first looked at.
	unheard []museEnd
}

// museNotice is one thing that waits in the session's inbox: the record that queued
// it, the work it says ended, and whether Muse starts a run on it ([museSource]).
type museNotice struct {
	id, piece string
	starts    bool
}

// museEnd is one piece that ended, and when a look first found it so.
type museEnd struct {
	piece string
	found time.Time
}

// museNoticeWait is how long after a piece ended Muse may still be about to queue its
// notice: a shell's comes before its last output, a sub-agent's up to 105 ms after its
// own records end (measured on 1.4.25 and 1.5.5). One no notice came for by then is
// told by nobody but the engine.
const museNoticeWait = 2 * time.Second

// museSub is one sub-agent: its name, its own records and whether they last
// ended on a terminal, and whether it ended.
type museSub struct {
	name       string
	child      *recordTail
	childAtEnd bool
	done       bool
}

// museShell is one background shell: its name and whether it still works.
type museShell struct {
	command string
	running bool
}

// museRecord is the part of a session record the watch reads.
type museRecord struct {
	PayloadType string `json:"payload_type"`
	Payload     struct {
		Kind   string `json:"kind"`
		ID     string `json:"source_run_record_id"`
		Record struct {
			Kind      string `json:"kind"`
			Subagent  string `json:"subagent_id"`
			Objective string `json:"objective"`
			Child     string `json:"child_session_id"`
		} `json:"record"`
		Event struct {
			Kind    string `json:"kind"`
			Mode    string `json:"execution_mode"`
			Task    string `json:"task_id"`
			Chunk   string `json:"chunk"`
			Display struct {
				Preview string `json:"prompt_preview"`
			} `json:"display"`
			Item   string          `json:"item_id"`
			Source json.RawMessage `json:"source"` // a word on other events
		} `json:"event"`
	} `json:"payload"`
}

// museSource is what queued a notice: a background task that ended, a shell or a
// workflow, or a sub-agent's result.
type museSource struct {
	Source   string `json:"source"`
	Task     string `json:"task_id"`
	Subagent string `json:"subagent_id"`
}

// The sources Muse starts a run of its own on (measured on 1.4.25 and 1.5.5).
const (
	museTaskEnded = "background_task_terminal"
	museSubEnded  = "subagent_result"
)

// museChunk is the part of a task's output chunk the watch reads.
type museChunk struct {
	ID       string `json:"chunk_id"`
	State    string `json:"execution_state"`
	Terminal string `json:"terminal_status"`
	Command  string `json:"command"`
	// Told is that the agent waited for the end, so Muse has none to tell it.
	Told bool `json:"terminal_already_reported"`
}

func newMuseWatch(pointer string) *museWatch {
	return &museWatch{pointer: pointer, subs: map[string]*museSub{}, shells: map[string]*museShell{},
		execs: map[string]string{}, names: map[string]string{}}
}

// errRecordUnnamed is a pointer that names no record yet.
var errRecordUnnamed = errors.New("the run's count names no record of the session")

// look is [hookLook] over the run's main records.
func (m *museWatch) look(context.Context) ([]heldWork, error) {
	if m.main == nil {
		path, skip, err := readRecordPointer(m.pointer)
		if err != nil {
			return nil, err
		}
		m.main = &recordTail{path: path, skip: skip}
	}
	if err := m.main.read(m.line); err != nil {
		return nil, err
	}
	work := []heldWork{}
	for _, id := range m.order {
		s, sub := m.subs[id]
		if sub && !s.done && s.child != nil && s.childRead() {
			s.done = true
			m.ended(id)
		}
		if sub && !s.done || !sub && m.shells[id].running {
			work = append(work, m.piece(id))
		}
	}
	return work, nil
}

// piece is one piece of the main agent's work as a report names it.
func (m *museWatch) piece(id string) heldWork {
	if s, ok := m.subs[id]; ok {
		return heldWork{ID: id, Kind: "subagent", Name: holdName(s.name)}
	}
	return heldWork{ID: id, Kind: "shell", Name: holdName(cmp.Or(m.names[id], m.shells[id].command))}
}

// asked is the look of an ask, over once Muse has an end to tell its agent
// ([errHookLets]). One with no notice is listed on while Muse may yet queue it
// ([museNoticeWait]), then reported untold.
func (m *museWatch) asked(ctx context.Context) ([]heldWork, error) {
	work, err := m.look(ctx)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(m.inbox, func(n museNotice) bool { return n.starts }) {
		return nil, errHookLets
	}
	for i, end := range m.unheard {
		if end.found.IsZero() {
			end.found = time.Now()
			m.unheard[i] = end
		}
		one := m.piece(end.piece)
		one.untold = time.Since(end.found) >= museNoticeWait
		work = append(work, one)
	}
	return work, nil
}

// short is the look of an ask whose agent has too few steps left for a run Muse starts
// ([toldSteps]): whatever it has yet to hear of is reported untold.
func (m *museWatch) short(ctx context.Context) ([]heldWork, error) {
	work, err := m.look(ctx)
	if err != nil {
		return nil, err
	}
	var untold []string
	for _, end := range m.unheard {
		untold = append(untold, end.piece)
	}
	for _, n := range m.inbox {
		if piece := cmp.Or(n.piece, n.id); !slices.Contains(untold, piece) {
			untold = append(untold, piece)
		}
	}
	for _, id := range untold {
		work = append(work, heldWork{ID: id, untold: true})
	}
	return work, nil
}

// ended keeps a piece that ended among what the agent has yet to hear of.
func (m *museWatch) ended(piece string) {
	if !slices.ContainsFunc(m.unheard, func(e museEnd) bool { return e.piece == piece }) {
		m.unheard = append(m.unheard, museEnd{piece: piece})
	}
}

// heard drops the notice id from the inbox, and its piece from what is unheard.
func (m *museWatch) heard(id string) {
	i := slices.IndexFunc(m.inbox, func(n museNotice) bool { return n.id == id })
	if i < 0 {
		return // an earlier run's
	}
	piece := m.inbox[i].piece
	m.inbox = slices.Delete(m.inbox, i, i+1)
	m.unheard = slices.DeleteFunc(m.unheard, func(e museEnd) bool { return e.piece == piece })
}

// line reads one main record.
func (m *museWatch) line(raw []byte) {
	var r museRecord
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	rec, ev := r.Payload.Record, r.Payload.Event
	switch {
	case r.Payload.Kind == "subagent_control" && rec.Subagent != "":
		s, ok := m.subs[rec.Subagent]
		if !ok {
			s = &museSub{}
			m.subs[rec.Subagent] = s
			m.order = append(m.order, rec.Subagent)
		}
		if rec.Objective != "" {
			s.name = rec.Objective
		}
		if rec.Child != "" && s.child == nil {
			s.child = &recordTail{path: filepath.Join(filepath.Dir(m.main.path), "subagent", rec.Child, "session.jsonl")}
		}
		if rec.Kind == "result_ready" {
			s.done = true
			m.ended(rec.Subagent)
		}
	case ev.Kind == "inbox_item_queued":
		var of museSource
		_ = json.Unmarshal(ev.Source, &of) // one of another shape is a notice of no piece
		m.inbox = append(m.inbox, museNotice{id: r.Payload.ID, piece: cmp.Or(of.Subagent, of.Task),
			starts: of.Source == museTaskEnded || of.Source == museSubEnded})
	case ev.Kind == "inbox_item_drained":
		m.heard(ev.Item)
	case ev.Kind == "model_input_trace_recorded":
		m.unheard = nil
	case ev.Kind == "task_stream_linked" && ev.Mode == "background" && ev.Task != "":
		if ev.Display.Preview != "" {
			m.names[ev.Task] = ev.Display.Preview
		}
	case ev.Chunk != "" && ev.Task != "":
		var c museChunk
		if json.Unmarshal([]byte(ev.Chunk), &c) != nil || !strings.HasPrefix(c.ID, "exec-") {
			return
		}
		shell := c.ID[:strings.LastIndex(c.ID, "-")] // exec-<shell>-<chunk>
		if task, known := m.execs[shell]; known && task != ev.Task {
			return // a look at it, or a stop of it, answers with its next chunk
		}
		m.execs[shell] = ev.Task
		s, ok := m.shells[ev.Task]
		if !ok {
			s = &museShell{}
			m.shells[ev.Task] = s
			m.order = append(m.order, ev.Task)
		}
		if c.Command != "" {
			s.command = c.Command
		}
		switch {
		case c.Terminal != "":
			if s.running && !c.Told {
				m.ended(ev.Task)
			}
			s.running = false
		case c.State == "background_running":
			s.running = true
		}
	}
}

// childRead reads the sub-agent's own records on from where they were last
// read, and reports whether they now end on a terminal with no request after it.
func (s *museSub) childRead() bool {
	if s.child.read(func(raw []byte) {
		line := string(raw)
		switch {
		case strings.Contains(line, `"payload_type":"runtime.session"`) && strings.Contains(line, `"kind":"terminal"`):
			s.childAtEnd = true
		case strings.Contains(line, `"kind":"model_input_trace_recorded"`):
			s.childAtEnd = false
		}
	}) != nil {
		return false
	}
	return s.childAtEnd
}

// readRecordPointer is a main record's path and the lines it held at the
// launch, as the run's script keeps them (internal/sandbox/executor's
// CountRecord: the path, then that count).
func readRecordPointer(path string) (string, int, error) {
	f, err := os.Open(path) //nolint:gosec // the run's own record, in its work directory
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	var got []string
	for len(got) < 2 && lines.Scan() {
		got = append(got, strings.TrimSpace(lines.Text()))
	}
	if len(got) == 0 || got[0] == "" {
		return "", 0, errRecordUnnamed
	}
	skip := 0
	if len(got) > 1 {
		skip, _ = strconv.Atoi(got[1])
	}
	return got[0], max(skip, 0), nil
}
