package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// WHAT HOOKS KEEP FROM A CODEX RUN'S MODEL (-hooks-kept). Three answers of a hook cost a run what
// it was started for: a UserPromptSubmit hook keeps the turn's own prompt from the model, and the
// turn ends with nothing asked; one keeps a person's note from it and, with none taken beside it,
// ends the turn where it stands; and a SessionStart, PreCompact or PostCompact hook stops the run.
// Codex counts nearly every such turn as completed, and `codex exec` says nothing of a hook. Only a
// client of the thread is told (`hook/started`, `hook/completed`; measured on 0.180.0). So the
// helper writes what it is told as each turn ends, and the run's script puts it into the stream
// once exec is over: a line of the helper's own could land inside one Codex is writing.

// hookKept is one of them as the run's stream takes it, ITS TYPE AND KIND FIRST: by how the line
// begins the script tells a turn that did nothing (internal/sandbox/executor's codexHooksKept).
type hookKept struct {
	Type string `json:"type"`
	Kept string `json:"kept"`
	// Cut is that the turn ended on a note's refusal, before its agent was done.
	Cut bool       `json:"cut,omitempty"`
	By  []hookSaid `json:"by"`
}

// hookKeptEvent is the type of that line, and the kinds of what is kept: the turn's own prompt, a
// person's note, and the run, which a hook stopped.
const (
	hookKeptEvent = "crewlet.hook_kept"
	keptPrompt    = "prompt"
	keptNote      = "note"
	keptRun       = "run"
)

// hookSaid is a hook by its event, as Codex's settings name it, and the file that declares it,
// with what it said.
type hookSaid struct {
	Hook string `json:"hook"`
	File string `json:"file"`
	Said string `json:"said,omitempty"`
}

// maxHookSaid is the most bytes of a hook's words the stream takes, from their start: a person
// reads why from them, and a line of any length would be past what the stream is read by.
const maxHookSaid = 4 << 10

// turnOver is the line that ends what the helper says of a turn, so that the script knows the turn
// it saw end is all there. Every turn has one.
const turnOver = "turn"

// hookRun is one run of a hook as Codex tells of it.
type hookRun struct {
	Event   string `json:"eventName"`
	Status  string `json:"status"`
	File    string `json:"sourcePath"`
	Entries []struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	} `json:"entries"`
}

// said is the hook with the words it gave for its answer: every entry's but what it has for the
// model (`context`) and a warning of Codex's.
func (r hookRun) said() hookSaid {
	var words []string
	for _, e := range r.Entries {
		if text := strings.TrimSpace(e.Text); text != "" && e.Kind != "context" && e.Kind != "warning" {
			words = append(words, text)
		}
	}
	return hookSaid{Hook: strings.ToUpper(r.Event[:1]) + r.Event[1:], File: r.File,
		Said: openingWords(strings.Join(words, "\n"), maxHookSaid)}
}

// openingWords is text's first most bytes, LESS THE WORD THEY END WITHIN: the engine takes a run's
// secrets out of its stream later, and half of one is not known for one any more.
func openingWords(text string, most int) string {
	const spaces = " \n\t\r"
	if len(text) <= most {
		return text
	}
	// The byte past the bound says whether it falls in a word.
	whole := strings.TrimRight(text[:strings.LastIndexAny(text[:most+1], spaces)+1], spaces)
	if whole == "" {
		return fmt.Sprintf("(cut at %d bytes, with no whole word in them)", most)
	}
	return whole
}

// hookWatch follows the hooks of the turn in flight on the run's thread: the reader's alone.
type hookWatch struct {
	// judging is how many hooks have yet to answer on the input in front of them, and by those
	// that kept it.
	judging int
	by      []hookSaid
	// begun is whether the turn's own prompt is past its hooks, and done whether the newest
	// response called nothing, so that its agent was to do nothing more.
	begun, done bool
	kept        []hookKept
	// past is how many of kept the turn went on after.
	past int
}

// ran takes a hook's start, or its end where over.
//
// THE HOOKS OF ONE INPUT ARE TOLD TOGETHER, every start and then every end, and the next input's
// after them (measured): an input is judged once as many ended as started. A helper that joined
// between the two hears ends alone, and takes each for an input's.
func (w *hookWatch) ran(params json.RawMessage, over bool) {
	var p struct {
		Run hookRun `json:"run"`
	}
	if json.Unmarshal(params, &p) != nil || !codexKeepingHooks[p.Run.Event] {
		return
	}
	stopped := p.Run.Status == "stopped"
	switch {
	case p.Run.Event != "userPromptSubmit":
		// Their refusal alone (exit 2) stops nothing: Codex goes on.
		if over && stopped {
			w.kept = append(w.kept, hookKept{Type: hookKeptEvent, Kept: keptRun, By: []hookSaid{p.Run.said()}})
		}
		return
	case !over:
		w.judging++
		return
	}
	if stopped || p.Run.Status == "blocked" {
		w.by = append(w.by, p.Run.said())
	}
	if w.judging = max(w.judging-1, 0); w.judging > 0 || len(w.by) == 0 {
		return
	}
	what := keptPrompt
	if w.begun {
		what = keptNote
	}
	w.kept, w.by = append(w.kept, hookKept{Type: hookKeptEvent, Kept: what, By: w.by}), nil
}

// went takes an item the turn started: it goes on past whatever was kept from it so far.
func (w *hookWatch) went() { w.begun, w.past = true, len(w.kept) }

// answered takes a response of the model's, with whether it called a tool. Codex says so once the
// tools are done, and before the next notes are judged (0.180.0's core/src/session/turn.rs).
func (w *hookWatch) answered(called bool) { w.begun, w.done = true, !called }

// over is what was kept from the turn that ended, completed as Codex says, and w ready for the
// next.
func (w *hookWatch) over(completed bool) []hookKept {
	kept := w.kept
	for i := w.past; completed && !w.done && i < len(kept); i++ {
		kept[i].Cut = kept[i].Kept == keptNote
	}
	*w = hookWatch{}
	return kept
}

// sayKept appends to the file at path what was kept from the model in a turn that is over, the
// file of a hook below home written as a person writes it, `~/`.
func sayKept(path, home string, kept []hookKept) error {
	var b bytes.Buffer
	for _, k := range kept {
		for i, h := range k.By {
			if below, ok := strings.CutPrefix(h.File, home+"/"); ok && home != "" {
				k.By[i].File = "~/" + below
			}
		}
		raw, _ := json.Marshal(k) // strings and a boolean cannot fail to encode
		b.Write(raw)
		b.WriteByte('\n')
	}
	b.WriteString(turnOver + "\n")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
