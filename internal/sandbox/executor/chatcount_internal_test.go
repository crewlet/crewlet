package executor

import (
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY HARNESS THAT CONTINUES A SESSION STATES HOW ITS FIRST REQUEST IS
// JUDGED: a resumer that states none reads as FirstRequestNone, held whatever
// its brief, which a harness that compresses at its first request turns into
// calls never told again (Qwen Code did, on main). It states it once, in its
// profile, which the issue report reads too: never in its runner.
//
// Mutation: delete Qwen Code's sessionTraits, or state a first request in a
// runner's own traits, and its row goes red.
func TestEveryHarnessThatContinuesASessionStatesHowItsFirstRequestIsJudged(t *testing.T) {
	t.Parallel()
	for _, h := range Registered() {
		c, ok := h.(resumer)
		if !ok || !c.Resumes() {
			continue
		}
		if got := SessionTraits(h.Name()).FirstRequest; got == harnessprofile.FirstRequestNone || !got.Valid() {
			t.Errorf("%s continues a session and states its first request as %q: it is held whatever its "+
				"brief", h.Name(), got)
		}
		if judge, ok := h.(sessionJudge); ok && judge.sessionTraits().FirstRequest != harnessprofile.FirstRequestNone {
			t.Errorf("%s states its first request in its runner: its profile's executor block is the one "+
				"place the relaunch and the issue report both read", h.Name())
		}
	}
}

// A QWEN CODE SESSION IS JUDGED IN ITS BOX: a box's settings can move its
// point, so only the launch can judge it; its calls are keyed by their place
// in the log, which its reading by content asks by (qwenholdings.go); a brief
// is charged a token a byte, at or above its estimate.
//
// Mutation: state first_request window, a charge of 4, or no keying, and the
// test goes red.
func TestAQwenSessionIsJudgedInItsBox(t *testing.T) {
	t.Parallel()
	want := sandbox.SessionTraits{FirstRequest: harnessprofile.FirstRequestBox,
		CallKeying: sandbox.CallKeyingByLogPlace, Charge: 1}
	if got := SessionTraits(QwenCodeName); got != want {
		t.Errorf("%s is judged as %+v, want %+v", QwenCodeName, got, want)
	}
}
