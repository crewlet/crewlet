package harnesscheck

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// namesWhatAHookKept holds a harness whose stream says nothing of what a hook of the box refuses
// ([rig.promptHooks]) to what this build tells it by: a brief, of which its model is then asked
// nothing, and a person's note, on which the harness ends the turn though its agent is at work. Each
// run is a failure that names the hook by its words.
//
// Mutations, each red: trust no hook but the launch's own; start a thread before the note helper has
// joined it; read the turn's own end alone.
func (f *fact) namesWhatAHookKept(t *testing.T) {
	c := f.check
	refusing := func(what, prompts string, req sandbox.RunRequest, given ...beside) ran {
		box := c.box(t)
		command := `case "$(cat)" in ` + prompts + ` echo ` + refusedWord + ` >&2; exit 2;; esac`
		raw, err := json.Marshal(map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{
			map[string]any{"hooks": []any{map[string]string{"type": "command", "command": command}}}}}})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(box.Home(), c.rig.promptHooks), string(raw))
		return c.run(t, box, what, req, given...)
	}
	brief := refusing("brief-refused", `*)`, sandbox.RunRequest{Brief: hostBrief})
	if brief.err != nil || brief.Success || !strings.Contains(brief.Error, refusedWord) || len(brief.asked) > 0 {
		f.broke("a run whose brief a hook of the box refuses is read as success %t (%v), after %d requests, saying %q: want a "+
			"failure with none, which names the hook by its words", brief.Success, brief.err, len(brief.asked), brief.Error)
	}
	if !c.runner.ReadsNotes() {
		return
	}
	// THE BRIEF PASSES, and every other prompt is a note's.
	note := refusing("note-refused", `*check-brief*) ;; *)`, sandbox.RunRequest{Brief: noteBrief}, beside{told: withNote})
	if note.err != nil || note.Success || !strings.Contains(note.Error, refusedWord) || len(note.NotesKept) == 0 ||
		note.held(noteWord) {
		f.broke("a run at work whose note a hook of the box refuses is read as success %t (%v), naming the notes %q and saying "+
			"%q, its model told %t: want a failure that names the hook by its words, and a model not told", note.Success, note.err,
			note.NotesKept, note.Error, note.held(noteWord))
	}
}
