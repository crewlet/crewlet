package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// museWatch reads what a Muse Code 1.4.25 run's main agent left running off
// its main session's records, which its Stop input does not list (measured):
// the file -pointer names on its first line, past the lines its second says
// were there at the launch, an earlier run's. A sub-agent is its
// `subagent_control` records' `subagent_id`, ended at its `result_ready` or once
// its own records end on a terminal (as the run's script judges it,
// internal/sandbox/executor's museHeldJudge), which it writes whatever its
// parent waits on; a shell is a background task whose `exec-` chunks say
// `background_running`, ended at its `terminal_status` (museShellsJudge).
type museWatch struct {
	pointer string
	main    *recordTail
	skip    int
	read    int
	order   []string
	subs    map[string]*museSub
	shells  map[string]*museShell
	names   map[string]string
}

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
		} `json:"event"`
	} `json:"payload"`
}

// museChunk is the part of a task's output chunk the watch reads.
type museChunk struct {
	ID       string `json:"chunk_id"`
	State    string `json:"execution_state"`
	Terminal string `json:"terminal_status"`
	Command  string `json:"command"`
}

func newMuseWatch(pointer string) *museWatch {
	return &museWatch{pointer: pointer, subs: map[string]*museSub{}, shells: map[string]*museShell{},
		names: map[string]string{}}
}

// errMuseUnnamed is a pointer that names no session yet.
var errMuseUnnamed = errors.New("the run's count names no Muse Code session")

// look is [hookLook] over the run's main records.
func (m *museWatch) look(context.Context) ([]heldWork, error) {
	if m.main == nil {
		path, skip, err := readMusePointer(m.pointer)
		if err != nil {
			return nil, err
		}
		m.main, m.skip = &recordTail{path: path}, skip
	}
	if err := m.main.read(m.line); err != nil {
		return nil, err
	}
	work := []heldWork{}
	for _, id := range m.order {
		if s, ok := m.subs[id]; ok {
			if !s.done && s.child != nil && s.childRead() {
				s.done = true
			}
			if !s.done {
				work = append(work, heldWork{ID: id, Kind: "subagent", Name: hookWorkName(s.name)})
			}
			continue
		}
		if s := m.shells[id]; s.running {
			work = append(work, heldWork{ID: id, Kind: "shell", Name: hookWorkName(cmp.Or(m.names[id], s.command))})
		}
	}
	return work, nil
}

// line reads one main record.
func (m *museWatch) line(raw []byte) {
	if m.read++; m.read <= m.skip {
		return
	}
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
		}
	case ev.Kind == "task_stream_linked" && ev.Mode == "background" && ev.Task != "":
		if ev.Display.Preview != "" {
			m.names[ev.Task] = ev.Display.Preview
		}
	case ev.Chunk != "" && ev.Task != "":
		var c museChunk
		if json.Unmarshal([]byte(ev.Chunk), &c) != nil || !strings.HasPrefix(c.ID, "exec-") {
			return
		}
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

// readMusePointer is the main records' path and the lines they held at the
// launch, as the run's count keeps them (internal/sandbox/executor's
// CountRecord: the path, then that count).
func readMusePointer(path string) (string, int, error) {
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
		return "", 0, errMuseUnnamed
	}
	skip := 0
	if len(got) > 1 {
		skip, _ = strconv.Atoi(got[1])
	}
	return got[0], max(skip, 0), nil
}
