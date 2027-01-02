package harnesscheck

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// refusingHook is a hook of the box's that refuses a prompt: the file it is declared in, by path
// below the home, and that file's text, its command left out; what the command refuses one by, in
// [refusedWord]; and whether the harness then ends the turn a person's note came into.
type refusingHook struct {
	at, file, refusal string
	endsTurn          bool
}

// namesWhatAHookKept holds a harness whose stream does not say which prompt a hook of the box
// refuses ([rig.refusing]) to what this build tells it by. A brief refused, its model is asked
// nothing and the run is a failure that names the hook by its words. A person's note refused is
// named by the run's report and reaches no model; the run fails where the harness ends the turn on
// it, its agent at work, and else goes on to its answer.
//
// Mutations, each red: trust no hook but the launch's own; start a thread before the note helper has
// joined it; read the turn's own end alone; have Copilot's extension name no prompt, or read the
// status Copilot ends with.
func (f *fact) namesWhatAHookKept(t *testing.T) {
	c, hook := f.check, f.check.rig.refusing
	refusing := func(what, prompts string, req sandbox.RunRequest, given ...beside) ran {
		box := c.box(t)
		command := `case "$(cat)" in ` + prompts + ` ` + hook.refusal + `;; esac`
		writeFile(t, filepath.Join(box.Home(), hook.at), fmt.Sprintf(hook.file, command))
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
	if note.err != nil || !strings.Contains(strings.Join(note.NotesKept, " "), refusedWord) || note.held(noteWord) {
		f.broke("a run at work whose note a hook of the box refuses (%v) names the notes %q, its model told %t: want the hook "+
			"named by its words, and a model not told", note.err, note.NotesKept, note.held(noteWord))
	}
	if !hook.endsTurn {
		f.ended(note, noteAnswer)
	} else if note.Success || !strings.Contains(note.Error, refusedWord) {
		f.broke("a run at work, its turn ended by a hook that refused its note, is read as success %t, saying %q: want a "+
			"failure that names the hook by its words", note.Success, note.Error)
	}
}
