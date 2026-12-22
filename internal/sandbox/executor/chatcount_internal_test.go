package executor

import (
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY HARNESS THAT CONTINUES A SESSION STATES WHAT A BRIEF COUNTS FOR: one
// that states nothing charges its brief at no token, so a session is judged
// whole beside a brief that carries it past its harness's point, and the calls
// a compaction then takes are never told again.
//
// Mutation: delete Qwen Code's sessionTraits, and its row goes red.
func TestEveryHarnessThatContinuesASessionStatesWhatItsBriefCountsFor(t *testing.T) {
	t.Parallel()
	for _, h := range Registered() {
		c, ok := h.(resumer)
		if !ok || !c.Resumes() {
			continue
		}
		if got := SessionTraits(h.Name()); got.Charge <= 0 || !got.CallKeying.Valid() {
			t.Errorf("%s continues a session and is judged as %+v: its brief counts for nothing, or its "+
				"calls are keyed by no key this build knows", h.Name(), got)
		}
	}
}

// A QWEN CODE SESSION'S CALLS ARE KEYED BY THEIR PLACE IN THE LOG, which its
// reading by content asks by (qwenholdings.go), and its brief is charged a
// token a byte, at or above its estimate.
//
// Mutation: state a charge of 4, or no keying, and the test goes red.
func TestAQwenSessionIsJudgedInItsBox(t *testing.T) {
	t.Parallel()
	want := sandbox.SessionTraits{CallKeying: sandbox.CallKeyingByLogPlace, Charge: 1}
	if got := SessionTraits(QwenCodeName); got != want {
		t.Errorf("%s is judged as %+v, want %+v", QwenCodeName, got, want)
	}
}
