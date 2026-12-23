package executor

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// turnOpener is a harness whose stream holds events of its own BEFORE its turn
// begins: what opens a session, and what a refused resume was measured to end
// on. One that names none prints its first event as its turn begins, or prints
// nothing where it refuses.
type turnOpener interface {
	// beforeTurn are those events, by the names its stream gives them.
	beforeTurn() []string
}

// turnNamer is a harness whose stream has one event its turn begins at, printed by
// the run's own helper, so nothing the harness prints of its own is taken for one.
type turnNamer interface {
	// turnBegins is that event, by the name the stream gives it.
	turnBegins() string
}

var (
	_ turnNamer = QwenCode{}

	_ turnOpener = Codex{}
	_ turnOpener = AntigravityCLI{}
	_ turnOpener = Grok{}
	_ turnOpener = Hermes{}
	_ turnOpener = Pi{}
)

// beforeTurn implements [turnOpener]: its turn begins at `turn.started`.
func (Codex) beforeTurn() []string { return []string{"thread.started"} }

// beforeTurn implements [turnOpener]: its turn begins at the step of the run's
// input, and a refused resume prints the result alone.
func (AntigravityCLI) beforeTurn() []string { return []string{"init", "result"} }

// beforeTurn implements [turnOpener]: a refused resume prints the error alone; a
// session it opened lists its commands first.
func (Grok) beforeTurn() []string { return []string{"error"} }

// beforeTurn implements [turnOpener]: its requests are its plugin's record's to
// show, since a request its provider refused prints no more than these.
func (Hermes) beforeTurn() []string { return []string{"system", "result"} }

// beforeTurn implements [turnOpener]: its turn begins at `agent_start`.
func (Pi) beforeTurn() []string { return []string{"session"} }

// turnBegins implements [turnNamer]: the helper prints it once Qwen Code opened or
// loaded the session, and the prompt is next. QWEN CODE NOTIFIES OF ITS SESSION
// WHENEVER IT LIKES: it lists its commands after its answer to the load (0.28.4 and
// 0.31.0), behind the end of a run that read nothing of its session.
func (QwenCode) turnBegins() string { return qwenSessionEvent }

// turnWatch is whether an event stream shows its harness's turn begun, for
// [sandbox.Result.NotStarted]. BEGUN AT THE FIRST EVENT NOT KNOWN TO COME BEFORE
// ONE, so a release that renames its events reads as one whose turn began, never
// as a run that did not start, or at the one event the run's own helper names
// ([turnNamer]). Text that is no event says nothing.
type turnWatch struct {
	before []string
	at     string // the event a [turnNamer]'s turn begins at, "" for any other
	begun  bool
	// none is the run's script saying no turn began ([copilotUnheldEvent]).
	none bool
}

// newTurnWatch is the watch of h's stream.
func newTurnWatch(h Harness) turnWatch {
	if n, ok := h.(turnNamer); ok {
		return turnWatch{at: n.turnBegins()}
	}
	if o, ok := h.(turnOpener); ok {
		return turnWatch{before: o.beforeTurn()}
	}
	return turnWatch{}
}

// line reads one whole line of the stream.
func (w *turnWatch) line(line []byte) {
	line = bytes.TrimSpace(line)
	if w.none || len(line) == 0 || line[0] != '{' {
		return
	}
	if w.begun && !bytes.Contains(line, []byte(copilotUnheldEvent)) {
		return
	}
	// The key each harness names its events under.
	var ev struct {
		Type    json.RawMessage `json:"type"`
		Event   json.RawMessage `json:"event"`
		Method  json.RawMessage `json:"method"`
		Payload json.RawMessage `json:"payload_type"`
	}
	if json.Unmarshal(line, &ev) != nil {
		w.begun = true
		return
	}
	if looseString(ev.Type) == copilotUnheldEvent {
		w.begun, w.none = false, true
		return
	}
	if w.begun {
		return
	}
	name := firstNonBlank(looseString(ev.Type), looseString(ev.Event), looseString(ev.Method), looseString(ev.Payload))
	switch {
	case w.at != "":
		w.begun = name == w.at
	case strings.HasPrefix(name, "crewlet"):
		// The run's own script's, never the harness's.
	default:
		w.begun = !slices.Contains(w.before, name)
	}
}

// skipped takes a line past the stream's bound, never read whole: whatever it was, it
// is not known to come before a turn, but it is no helper's line, each a few fields.
func (w *turnWatch) skipped() {
	if w.at == "" {
		w.begun = true
	}
}
