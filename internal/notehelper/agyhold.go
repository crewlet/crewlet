package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
)

// agyWatch reads what an Antigravity CLI 1.5.30 run's main agent left running
// off the conversation's transcript its Stop names (`transcriptPath`), measured:
// a background command is a step `RUNNING` whose content gives its task's id,
// `<conversation>/task-<n>`, and its command after `Task Description: `; it ended
// once a system step says that id `finished` or `was canceled`. The step is
// never rewritten, so the id is the same in every read. Sub-agents are refused
// in a run, and nothing starts while the agent rests, so a Stop saying the
// agent is fully idle has nothing running whatever the transcript says.
type agyWatch struct {
	idle    bool
	tail    *recordTail
	order   []string
	running map[string]string
}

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
	w := &agyWatch{idle: idle || transcript == "", running: map[string]string{}}
	if !w.idle {
		w.tail = &recordTail{path: transcript}
		if path, skip, err := readRecordPointer(pointer); err == nil && filepath.Clean(path) == filepath.Clean(transcript) {
			w.tail.skip = skip
		}
	}
	return w
}

// look is [hookLook] over the transcript.
func (w *agyWatch) look(context.Context) ([]heldWork, error) {
	work := []heldWork{}
	if w.idle {
		return work, nil
	}
	if err := w.tail.read(w.step); err != nil {
		return nil, err
	}
	for _, id := range w.order {
		if command, ok := w.running[id]; ok {
			work = append(work, heldWork{ID: id, Kind: "shell", Name: hookWorkName(command)})
		}
	}
	return work, nil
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
