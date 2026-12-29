package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// agyWatch reads what an Antigravity CLI run's main agent left running, measured
// on 1.5.30 and 1.6.4, off the conversation's transcript its Stop names
// (`transcriptPath`): a background command is a step `RUNNING` whose content gives
// its task's id, `<conversation>/task-<n>`, and its command after `Task
// Description: `; it ended once a system step says that id `finished` or `was
// canceled`. The step is never rewritten, so the id is the same in every read.
// THE TRANSCRIPT HAS THAT STEP ONLY ONCE THE AGENT DOES, and an agent resting in
// its Stop hook is handed nothing: what waits for it is read off its message files
// ([agyMessage]). Sub-agents are refused in a run, and nothing starts while the
// agent rests, so a Stop saying the agent is fully idle has nothing running
// whatever the transcript says.
type agyWatch struct {
	idle    bool
	tail    *recordTail
	order   []string
	running map[string]string
	// messages is the conversation's message directory, beside its transcript's.
	messages string
}

// agyMessage is the part the watch reads of a message Antigravity CLI has for a
// conversation's agent, measured on 1.5.30 and 1.6.4: a file `<id>.json` in the
// conversation's `messages/`, and until the agent is handed it an empty one of the
// same id in `messages/undelivered/`. A command's names its task's id as Sender.
type agyMessage struct {
	Sender   string `json:"sender"`
	Priority string `json:"priority"`
	Content  string `json:"content"`
}

// agyOpensTurn is the priority of a message Antigravity CLI opens a turn on, once its
// agent's Stop hook returns: a command's end, and its notice that the command still
// runs, which an agent asks for as it starts one. A command killed by a signal it
// did not handle is told at a lower one, which waits for the next turn something else
// opens (measured on 1.5.30 and 1.6.4).
const agyOpensTurn = "MESSAGE_PRIORITY_HIGH"

// agyStarted and agyEnded find a background command's start and end in a step's
// content (internal/sandbox/executor's agyLeft reads the same).
var (
	agyStarted = regexp.MustCompile(`Tool is running as a background task with task id: ([^\s"]+)\n`)
	agyEnded   = regexp.MustCompile(`Task id "([^"]+)" (?:finished|was canceled)`)
)

// agyStep is the part of a transcript step the watch reads.
type agyStep struct {
	Source  string `json:"source"`
	Status  string `json:"status"`
	Content string `json:"content"`
}

// newAgyWatch reads transcript past the lines pointer says it held at the
// launch, an earlier job's of a continued conversation, whose step left
// `RUNNING` by a job killed is never rewritten; a pointer naming another
// transcript, or none, leaves it read whole.
func newAgyWatch(transcript string, idle bool, pointer string) *agyWatch {
	w := &agyWatch{idle: idle || transcript == "", running: map[string]string{},
		messages: filepath.Join(filepath.Dir(filepath.Dir(transcript)), "messages")}
	if !w.idle {
		w.tail = &recordTail{path: transcript}
		if path, skip, err := readRecordPointer(pointer); err == nil && filepath.Clean(path) == filepath.Clean(transcript) {
			w.tail.skip = skip
		}
	}
	return w
}

// look is [hookLook] over the transcript and what waits for the agent: a command
// whose end waits has ended, the agent told nothing of it while its hook holds.
func (w *agyWatch) look(context.Context) ([]heldWork, error) {
	work, _, err := w.read()
	return work, err
}

// asked is the look of an ask, over once a message of a command's waits that
// Antigravity CLI opens a turn on as the hook returns ([errHookLets]).
func (w *agyWatch) asked(context.Context) ([]heldWork, error) {
	work, opens, err := w.read()
	if err == nil && opens {
		return nil, errHookLets
	}
	return work, err
}

// read is the commands the agent left, and whether a message of one's waits that
// Antigravity CLI opens a turn on.
func (w *agyWatch) read() (work []heldWork, opens bool, err error) {
	work = []heldWork{}
	if w.idle {
		return work, false, nil
	}
	if err = w.tail.read(w.step); err != nil {
		return nil, false, err
	}
	waiting := w.waiting()
	for _, id := range w.order {
		command, runs := w.running[id]
		if !runs {
			continue
		}
		untold := false
		for _, m := range waiting {
			if m.Sender != id {
				continue
			}
			end := agyEnded.FindStringSubmatch(m.Content)
			opens, untold = opens || m.Priority == agyOpensTurn, untold || (end != nil && end[1] == id)
		}
		work = append(work, heldWork{ID: id, Kind: "shell", Name: holdName(command), untold: untold})
	}
	return work, opens, nil
}

// waiting is the messages that wait for the agent. One that cannot be read yet, its
// mark written first, waits for the next look.
func (w *agyWatch) waiting() []agyMessage {
	marks, err := os.ReadDir(filepath.Join(w.messages, "undelivered"))
	if err != nil {
		return nil // none was ever written
	}
	var waiting []agyMessage
	for _, mark := range marks {
		if m, ok := readAgyMessage(filepath.Join(w.messages, mark.Name()+".json")); ok {
			waiting = append(waiting, m)
		}
	}
	return waiting
}

// readAgyMessage reads one message file, false for one that is not whole.
func readAgyMessage(path string) (m agyMessage, ok bool) {
	f, err := os.Open(path) //nolint:gosec // a harness's record in the box
	if err != nil {
		return m, false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, hookLineBytes))
	return m, err == nil && json.Unmarshal(raw, &m) == nil
}

// step reads one transcript step.
func (w *agyWatch) step(raw []byte) {
	var s agyStep
	if json.Unmarshal(raw, &s) != nil {
		return
	}
	if s.Status == "RUNNING" {
		if m := agyStarted.FindStringSubmatch(s.Content); m != nil {
			command := s.Content[strings.Index(s.Content, m[0])+len(m[0]):]
			command = strings.TrimPrefix(command, "Task Description: ")
			command, _, _ = strings.Cut(command, "\nTask logs are available at: ")
			if _, seen := w.running[m[1]]; !seen {
				w.order = append(w.order, m[1])
			}
			w.running[m[1]] = command
		}
		return
	}
	if strings.HasPrefix(s.Source, "SYSTEM") {
		for _, m := range agyEnded.FindAllStringSubmatch(s.Content, -1) {
			delete(w.running, m[1])
		}
	}
}
