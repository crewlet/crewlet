package harnesscheck

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// ownEndpoint is Hermes's configuration with an endpoint of the person's own and its
// key, {KEY}, written out in it.
const ownEndpoint = "agent:\n  api_max_retries: 1\nmodel:\n  provider: custom\n  base_url: \"{URL}/v1\"\n" +
	"  api_key: \"{KEY}\"\n  default: stand-in\n  context_length: 100000\n"

// startsAnew holds a harness that refuses to go on in a session begun with a key its
// configuration no longer holds to what the engine reads of that: the refusal is told
// from a turn, has no answer and can be undone: the session goes on once its key is
// back, and a fresh one answers under the new key. A provider that refuses the request
// says nothing of the session.
func (f *fact) startsAnew(t *testing.T) {
	c := f.check
	box := c.box(t)
	keyed := func(word string) {
		writeFile(t, filepath.Join(box.Home(), filepath.FromSlash(c.rig.ownKeyIn)),
			strings.NewReplacer("{URL}", c.server.URL, "{KEY}", word).Replace(ownEndpoint))
	}
	goesOn := func(what, session, brief string) ran {
		return c.run(t, box, what, sandbox.RunRequest{Brief: brief, FreshBrief: brief, Resume: session})
	}
	keyed(key + "-one")
	first := goesOn("own-key", "", hostBrief)
	f.ended(first, hostAnswer)
	keyed(key + "-two")
	refused := goesOn("own-key-replaced", first.SessionID, goOnBrief)
	if !refused.NotStarted || !refused.ResumeWithheld || refused.Text != "" || len(refused.asked) > 0 {
		f.broke("a session begun with a key since replaced is read as not started %t, withheld %t, answered %.200q, after %d "+
			"requests: %.600s", refused.NotStarted, refused.ResumeWithheld, refused.Text, len(refused.asked), refused.Error)
	}
	// BEFORE ANY OTHER SESSION RUNS HERE: a box goes on alone only in its last run's.
	keyed(key + "-one")
	back := goesOn("own-key-back", first.SessionID, goOnBrief)
	// ITS FIRST BRIEF'S ANSWER, since the conversation still holds that brief.
	if f.ended(back, hostAnswer); !back.Continued {
		f.broke("a session whose key was put back was not gone on in: %s", back.FellBack)
	}
	keyed(key + "-two")
	fresh := goesOn("own-key-fresh", "", freshBrief)
	f.ended(fresh, secondAnswer)
	if r := goesOn("own-key-spent", fresh.SessionID, limitBrief); r.err != nil || r.Success || r.NotStarted || !r.Continued {
		f.broke("a session whose request its provider refused is read as success %t, not started %t, continued %t (%v), "+
			"want a failure in that session that says nothing of it: %.600s", r.Success, r.NotStarted, r.Continued, r.err, r.Error)
	}
}
