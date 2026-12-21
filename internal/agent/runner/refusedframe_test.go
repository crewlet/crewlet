package runner_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// boxWord is a box's word on whether its script refused the session its run
// continued ([runner.RefusalReader]), as the box's record answers it.
type boxWord struct {
	refused bool
	err     error
}

func (w boxWord) Refused(context.Context) (bool, error) { return w.refused, w.err }

// A RUN WHOSE BOX REFUSED ITS SESSION IS RECORDED READING THE REFUSAL'S WORDS.
// A relaunch continuing the turn's session on a box whose script refuses to
// resume a session carries the fresh brief told under its loss (roots_withheld,
// as Antigravity CLI's) beside the one told under restore_failed; the box then starts
// a session of its own, and the round's last frame states the brief its box
// handed by the box's own word: the refusal's where it refused, the restore's
// where it did not. A word that could not be read names neither, since the box
// may have handed either: it says the brief went unread. A box told nowhere to
// read one, as every runner that refuses no session is, states the restore's.
//
// Mutation: state the restore's words whatever the box says, or on a word not
// read, or the refusal's whatever it says, and a case goes red.
func TestARunWhoseBoxRefusedItsSessionIsRecordedReadingTheRefusalsWords(t *testing.T) {
	t.Parallel()
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	launched, req := launch(t, entries, buildOpts{}, 1, "", nil)
	bridged := play(t, req, run{calls: []llm.ToolCall{call(t, "slack_post", `{"text":"first pass"}`)}})
	parked, _ := launched.Suspended()
	refused, restored := executorkeep.LossRootsWithheld.Words(), executorkeep.LossRestoreFailed.Words()
	// THE RECORD'S OWN WORDS for a brief it cannot name (runner's
	// unreadFreshBrief), which no model reads.
	const unread = "could not be read from the box"
	for name, tc := range map[string]struct {
		word  runner.RefusalReader
		reads string
	}{
		"its box refused the session":    {word: boxWord{refused: true}, reads: refused},
		"its box could not restore it":   {word: boxWord{}, reads: restored},
		"its box's word was not read":    {word: boxWord{refused: true, err: errors.New("box gone")}, reads: unread},
		"its box is told nowhere to say": {reads: restored},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pub := newCapture()
			fellBack := false
			relauncher := &probingLauncher{basis: keptBasis}
			relauncher.says = &fellBack
			relauncher.decides = func(req runner.AgentRunRequest) runner.SessionDecision {
				// AS A LAUNCH ON A RUNNER THAT REFUSES TELLS IT, before it decides.
				if tc.word != nil && req.RefusedFor != nil {
					req.RefusedFor(executorkeep.Lost(executorkeep.LossRootsWithheld, executorkeep.InsteadFresh, ""))
				}
				decided := decidedAsAsked(req)
				decided.Refusal = tc.word
				return decided
			}
			collector, _ := buildWith(t, entries, buildOpts{calls: turnctx.NewCallLog(), launcher: relauncher,
				pub: pub, resume: &runner.Resume{State: parked.State, Bridged: bridged, Answer: "first pass done",
					Continued: true}})
			if _, _, err := collector.Resume(t.Context(), nil); err != nil {
				t.Fatalf("Resume: %v", err)
			}
			history := []ledger.Iteration{{Iteration: 1, Calls: ledgerOf(bridged)}}
			if _, _, err := collector.Execute(t.Context(), 2, "the test still fails on CI", history); err != nil {
				t.Fatalf("Execute: %v", err)
			}
			collector.Sent()
			published := pub.promptsFor("execute")
			if len(published) != 3 {
				t.Fatalf("the relaunch published %d prompts, want 3", len(published))
			}
			last := published[len(published)-1]
			if !strings.Contains(last, tc.reads) {
				t.Errorf("the round's last frame states %q, want the words %q", last, tc.reads)
			}
			for _, other := range []string{refused, restored, unread} {
				if other != tc.reads && strings.Contains(last, other) {
					t.Errorf("the round's last frame states %q, which holds the words %q besides %q",
						last, other, tc.reads)
				}
			}
		})
	}
}
