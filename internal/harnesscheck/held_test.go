package harnesscheck

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// holdBeat is the longest a held run's box goes before it reports again. A box looks some
// once a second and reports a change at once, so one that has not by then saw none.
const holdBeat = 10 * time.Second

// holding is the engine's side of a run whose agent leaves a command running and chose what
// becomes of it. THE ENGINE'S OWN JUDGE DECIDES ([sandbox.RunHold]), asked over its own
// route, so the run is held as a seat's is.
type holding struct {
	choice sandbox.HoldChoice
	// gate lets the command end once it is there, which it is once the run is held for it,
	// and over is there once it has: a claim rests on either, never on time having passed.
	gate, over string

	mu   sync.Mutex
	hold sandbox.RunHold
	// listed is how much work the first report at rest listed, -1 before it, ended whether
	// the command was over at the last answer, and deaf whether the box listed it a beat later.
	listed      int
	ended, deaf bool
	// twice is whether the engine said an end the harness tells its agent of itself: one may
	// hand over both in one turn (Antigravity CLI does), so no count of requests shows it.
	twice bool
	heard []string
}

// answer is [mcpbridge.Session.Hold].
func (h *holding) answer(_ context.Context, report sandbox.HoldReport) (mcpbridge.HoldWord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := coord.StoreNowOn[coord.InRuns](time.Now())
	if !report.Working && h.listed < 0 {
		h.listed = len(report.Work)
		h.hold = h.hold.Choose(h.choice, nil, 0, now) // as an agent does in the turn it ends
		if h.gate != "" && h.listed > 0 {
			if err := os.WriteFile(h.gate, nil, 0o600); err != nil {
				return mcpbridge.HoldWord{}, err
			}
		}
	}
	var answer sandbox.HoldAnswer
	h.hold, answer = h.hold.Next(report, time.Hour, now)
	if !report.Working && answer.Do == sandbox.HoldWait {
		if h.ended {
			h.deaf, answer = true, sandbox.HoldAnswer{Do: sandbox.HoldStop, Why: sandbox.WhyCheck}
		}
		_, err := os.Stat(h.over)
		h.ended = err == nil
	}
	h.twice = h.twice || report.Tells && answer.Do == sandbox.HoldSay && answer.Why == sandbox.WhyFinished
	h.heard = append(h.heard, fmt.Sprintf("%+v: %s %s %v", report, answer.Do, answer.Why, answer.Named))
	word := mcpbridge.HoldWord{Do: answer.Do, WaitSeconds: int(holdBeat / time.Second)}
	switch answer.Do {
	case sandbox.HoldSay:
		word.Said, word.Say = answer.Said, fmt.Sprintf("The check says %s of %s.", answer.Why, strings.Join(answer.Named, ", "))
	case sandbox.HoldStop:
		word.WaitSeconds, word.Why = 0, answer.Why
	}
	return word, nil
}

// said prints what the box reported and was answered, for whoever reads why a fact is broken.
func (h *holding) said(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, line := range h.heard {
		t.Logf("  report %d %s", i+1, line)
	}
}

// asksAtOnce has the agent leave a command running and choose to end, and holds the run to
// asking what becomes of it while it runs, and to ending on the engine's word with the
// answer its agent gave. A harness that waits for the command first, or tells its agent
// anything before the engine does, asks late and of nothing. JUDGED BY WHAT THE FIRST REPORT
// LISTS, never by how long it took: the command is over by the time a harness that waited
// reports. A run whose sub-agent the end stops leaves one too ([rig.leavesAgent]), and its
// harness may tell its agent of that stop: the answer is what the agent said before.
//
// Mutations, each red: have Hermes's runner leave its harness's own wait on; have the Kimi
// Code or Qwen Code decoder take the answer of any turn that follows the end.
func (f *fact) asksAtOnce(t *testing.T) {
	c, h := f.check, &holding{choice: sandbox.HoldEnd, listed: -1}
	left, calls := "a command", 1
	if c.model.leaves = c.rig.leavesAgent; c.model.leaves != nil {
		left, calls = "a command and a sub-agent", 2
	}
	c.model.source = leftCommand
	run := c.run(t, c.box(t), "held", sandbox.RunRequest{Brief: leaveBrief}, beside{hold: h.answer})
	c.model.leaves = nil
	h.said(t)
	f.ended(run, leaveAnswer)
	switch before, after := run.askedAround(leaveAnswer); {
	case h.listed < 0:
		f.broke("a run that left %s running never asked what becomes of it", left)
	case h.listed < calls:
		f.broke("a run that left %s running first asked once that had ended, or listed %d of it", left, h.listed)
	case before != calls+1:
		f.broke("a run that left %s running made %d requests up to its answer, want each call and the answer", left, before)
	case after > 0 && c.rig.leavesAgent == nil:
		f.broke("a run that left %s running and ended asked its agent %d times more", left, after)
	}
}

// askedAround is how many requests the agent of a run of [leaveBrief] made up to the one
// it gave answer to, and past it.
func (r ran) askedAround(answer string) (before, after int) {
	for _, a := range r.asked {
		switch {
		case !ofItsAgent(a.Request) || !a.Request.Prompted(leaveBrief):
		case a.Request.Answered(answer):
			after++
		default:
			before++
		}
	}
	return before, after
}

// wakesOnceItEnds has the agent leave a command running and choose to wait for it, and holds
// the run to giving its agent one more turn once the command ended, told of it once: by the
// harness, which hands it the end, or by the engine where the box says that nobody did.
// NOBODY TELLING IT READS AS WAITING: the run stays open to the engine's next check, two
// hours as it ships.
//
// Mutations: have Antigravity CLI's Stop hook hold on while a message of the command's end
// waits, which it hands over only once the hook let go, or report that end for the engine to
// say, and it goes red.
func (f *fact) wakesOnceItEnds(t *testing.T) {
	c, at := f.check, t.TempDir()
	h := &holding{choice: sandbox.HoldKeepOpen, listed: -1, gate: filepath.Join(at, "gate"), over: filepath.Join(at, "over")}
	// It ends after a minute whatever becomes of its run.
	c.model.source = fmt.Sprintf(`n=0; until [ -e %s ] || [ "$n" -ge 600 ]; do sleep 0.1; n=$((n + 1)); done; : > %s`,
		shellword.Quote(h.gate), shellword.Quote(h.over))
	run := c.run(t, c.box(t), "woken", sandbox.RunRequest{Brief: leaveBrief}, beside{hold: h.answer})
	h.said(t)
	switch asked := run.agentRequests(); {
	case h.listed <= 0:
		f.broke("a run that left a command running listed nothing as its agent came to rest, so nothing held it")
	case h.deaf:
		f.broke("the command a held run waits for ended, and a beat later its box listed it on: the agent hears of " +
			"it at the engine's next check")
	case h.twice:
		f.broke("the command a held run waits for ended, and its box had the engine say so though the harness tells " +
			"its agent itself: the agent hears of one end twice")
	case strings.TrimSpace(run.Text) == leaveAnswer:
		f.broke("the command a held run waits for ended, and the run did without its agent being told")
	case asked != 3:
		f.broke("a run held for a command made %d requests, want the command, the answer and the one once it ended", asked)
	}
	f.ended(run, wokenAnswer)
	f.charged(run)
}
