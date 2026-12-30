package harnesscheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// holdBeat is the longest a held run's box goes before it reports again. A box looks some
// once a second and reports a change at once, so one that has not by then saw none.
const holdBeat = 10 * time.Second

// engineSays begins what the check says to a run in the engine's place.
const engineSays = "The check says"

// holding is the engine's side of a run whose agent leaves work running and chose what
// becomes of it. THE ENGINE'S OWN JUDGE DECIDES ([sandbox.RunHold]), asked over its own
// route, so the run is held as a seat's is.
type holding struct {
	choice sandbox.HoldChoice
	// left is the command the run is held for, let end once it is, and first those that end
	// before it, its sub-agent's or its own, in turn ([holding.lets]).
	left  gated
	first []gated

	mu   sync.Mutex
	hold sandbox.RunHold
	last sandbox.HoldReport
	// listed is how much work the first report at rest listed, -1 before it, ended whether
	// the command was over at the last answer, and deaf whether the box listed it a beat later.
	listed      int
	ended, deaf bool
	// work is the id and the name of all a report listed, but one too short to know a text
	// by, tells whether the engine said the end of any, and twice whether it did though the
	// box says its harness tells its agent.
	work         []string
	tells, twice bool
	heard        []string
}

// gated is a command that ends once gate is there, and after a minute whatever becomes of its
// run. Began is there once it runs, the pid of its shell in it, and over once it has come to
// its end: a claim rests on them, never on time having passed. A child says the pid, its
// parent's: `$$` is another's where an agent leaves a command in a subshell (Pi's), and Hermes
// refuses its agent a `sh -c`.
type gated struct{ gate, began, over string }

func untilLet(t *testing.T) (gated, string) {
	t.Helper()
	at := t.TempDir()
	g := gated{gate: filepath.Join(at, "gate"), began: filepath.Join(at, "began"), over: filepath.Join(at, "over")}
	return g, fmt.Sprintf(`cut -d ' ' -f 4 /proc/self/stat > %s; n=0; until [ -e %s ] || [ "$n" -ge 600 ]; do sleep 0.1; n=$((n + 1)); done; : > %s`,
		shellword.Quote(g.began), shellword.Quote(g.gate), shellword.Quote(g.over))
}

func (g gated) let() error { return os.WriteFile(g.gate, nil, 0o600) }

// ended is whether it is over, by itself or stopped: Kimi Code's driver ends a sub-agent, and
// so its commands, once a run's cap has no further request for it.
func (g gated) ended() bool { return g.finished() || g.gone() }

// finished is whether it came to its own end.
func (g gated) finished() bool {
	_, err := os.Stat(g.over)
	return err == nil
}

// gone is whether its shell is, which it had.
func (g gated) gone() bool {
	said, err := os.ReadFile(g.began)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(said)))
	return err == nil && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// waits is the engine's side of a run that waits for what its agent leaves, and the command
// left.
func waits(t *testing.T) (*holding, string) {
	t.Helper()
	left, command := untilLet(t)
	return &holding{choice: sandbox.HoldKeepOpen, listed: -1, left: left}, command
}

// ends lets the command left end while its agent's model is still writing its answer, and
// holds that back until its shell is gone, so its harness has heard. One whose shell
// outlives it is waited for no longer than ten seconds: whichever of the two comes first,
// the run is held to the same.
func (h *holding) ends(ctx context.Context) {
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	for err := h.left.let(); err == nil && !h.left.gone(); {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// lets has the command left end at the first report at rest that lists any work. WHERE
// OTHERS END BEFORE IT, each goes at a report that says nothing new, a beat past the last that
// did: a harness that tells anybody of an end, or gives up on it, has by then, and a sub-agent
// still listed waits for the command it left. The first goes at once where none is. A turn's
// age is never news: it moves with every report.
func (h *holding) lets(report sandbox.HoldReport) error {
	report.TurnAges = nil
	same := reflect.DeepEqual(report, h.last)
	h.last = report
	next := slices.IndexFunc(h.first, func(g gated) bool { return !g.ended() })
	first := next == 0 && !slices.ContainsFunc(report.Work, func(w sandbox.HeldWork) bool { return w.Kind == sandbox.WorkSubagent })
	switch {
	case report.Working, h.listed <= 0, h.left == gated{}, len(h.first) > 0 && !first && !same:
		return nil
	case next < 0:
		return h.left.let()
	}
	return h.first[next].let()
}

// straggling is what the end the engine said lets past the run's cap, as its collection asks.
func (h *holding) straggling() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hold.Straggling()
}

// answer is [mcpbridge.Session.Hold].
func (h *holding) answer(_ context.Context, report sandbox.HoldReport) (mcpbridge.HoldWord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := coord.StoreNowOn[coord.InRuns](time.Now())
	if !report.Working && h.listed < 0 {
		h.listed = len(report.Work)
		h.hold = h.hold.Choose(h.choice, nil, 0, now) // as an agent does in the turn it ends
	}
	var answer sandbox.HoldAnswer
	h.hold, answer = h.hold.Next(report, time.Hour, now)
	if answer.Do != sandbox.HoldStop { // or whether its end stopped the command is a race
		if err := h.lets(report); err != nil {
			return mcpbridge.HoldWord{}, err
		}
	}
	if !report.Working && answer.Do == sandbox.HoldWait {
		if h.ended {
			h.deaf, answer = true, sandbox.HoldAnswer{Do: sandbox.HoldStop, Why: sandbox.WhyCheck}
		}
		h.ended = h.left.ended()
	}
	for _, w := range report.Work {
		h.work = append(h.work, slices.DeleteFunc([]string{w.ID, w.Name}, func(s string) bool { return len(s) < 4 })...)
	}
	ended := answer.Do == sandbox.HoldSay && answer.Why == sandbox.WhyFinished
	h.tells, h.twice = h.tells || ended, h.twice || ended && report.Tells
	h.heard = append(h.heard, fmt.Sprintf("%+v: %s %s %v", report, answer.Do, answer.Why, answer.Named))
	word := mcpbridge.HoldWord{Do: answer.Do, WaitSeconds: int(holdBeat / time.Second)}
	switch answer.Do {
	case sandbox.HoldSay:
		word.Said, word.Say = answer.Said, fmt.Sprintf(engineSays+" %s of %s.", answer.Why, strings.Join(answer.Named, ", "))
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

// left is what a run's agent leaves at work: command, or a sub-agent whose command it is.
func (c *check) left(command string, byAgent bool) (leaving, string) {
	if byAgent {
		return leaving{agent: c.rig.leavesAgent, agentRuns: command}, "a sub-agent"
	}
	return leaving{commands: []string{command}}, "a command"
}

// leaves is a run whose agent leaves what it is told to, held to steps requests where that is
// not zero, h the engine's side of it.
func (f *fact) leaves(t *testing.T, steps int, h *holding, leaves leaving) ran {
	t.Helper()
	c := f.check
	c.model.leaves = leaves
	run := c.run(t, c.box(t), f.name, sandbox.RunRequest{Brief: leaveBrief, Limits: sandbox.Limits{MaxTurns: steps}},
		beside{hold: h})
	h.said(t)
	return run
}

// asksAtOnce has the agent leave a command running and choose to end, and holds the run to
// asking what becomes of it while it runs, and to ending on the engine's word with the
// answer its agent gave. A harness that waits for the command first, or tells its agent
// anything before the engine does, asks late and of nothing. JUDGED BY WHAT THE FIRST REPORT
// LISTS, never by how long it took: the command is over by the time a harness that waited
// reports. An agent that can leaves a sub-agent too ([rig.leavesAgent]), and its harness may
// tell it of that one's stop ([handing.told]): the answer is what it said before.
//
// Mutations, each red: have Hermes's runner leave its harness's own wait on; have the Kimi
// Code or Qwen Code decoder take the answer of any turn that follows the end.
func (f *fact) asksAtOnce(t *testing.T) {
	h := &holding{choice: sandbox.HoldEnd, listed: -1}
	leaves, left, calls := leaving{commands: []string{leftCommand}}, "a command", 1
	if leaves.agent = f.check.rig.leavesAgent; leaves.agent != nil {
		leaves.agentRuns, left, calls = leftCommand, "a command and a sub-agent", 2
	}
	run := f.leaves(t, 0, h, leaves)
	f.ended(run, leaveAnswer)
	switch before, after := run.askedAround(leaveAnswer); {
	case h.listed < 0:
		f.broke("a run that left %s running never asked what becomes of it", left)
	case h.listed < calls:
		f.broke("a run that left %s running first asked once that had ended, or listed %d of it", left, h.listed)
	case before != calls+1:
		f.broke("a run that left %s running made %d requests up to its answer, want each call and the answer", left, before)
	case after > 0 && (leaves.agent == nil || !leaves.agent.told):
		f.broke("a run that left %s running and ended asked its agent %d times more", left, after)
	}
}

// ofItsLeaver reports whether r is the main agent's of a run of [leaveBrief], and ofItsLeft
// whether it is the sub-agent's it left. EITHER'S MAY HOLD THE OTHER'S BRIEF: Claude Code
// copies the main agent's into its sub-agent's own (2.1.358), and Grok Build tells the main
// agent of the end with the sub-agent's (2.0.31). Only the main agent's hold its answer.
func ofItsLeaver(r wiretest.Request) bool {
	return ofItsAgent(r) && r.Prompted(leaveBrief) && !ofItsLeft(r)
}

func ofItsLeft(r wiretest.Request) bool {
	return r.Prompted(leftBrief) && !r.Answered(leaveAnswer)
}

// askedAround is how many requests the main agent of a run of [leaveBrief] made up to the
// one it gave answer to, and past it.
func (r ran) askedAround(answer string) (before, after int) {
	for _, a := range r.asked {
		switch {
		case a.Gone || !ofItsLeaver(a.Request):
		case a.Request.Answered(answer):
			after++
		default:
			before++
		}
	}
	return before, after
}

// wakesOnceItEnds has the agent leave a command running, or a sub-agent, and choose to wait
// for it, and holds the run to giving its agent one more turn once that ended, told of it
// once: by the harness, which hands it the end, or by the engine where the box says that
// nobody did. NOBODY TELLING IT READS AS WAITING: the run stays open to the engine's next
// check, two hours as it ships. It returns how many requests the run's agents made before.
//
// Held to steps where that is not zero, the run has two left as the work ends: enough for
// the turn. Mutations, each red: have Antigravity CLI's Stop hook hold on while a message of
// the command's end waits, which it hands over only once the hook let go; have it or Muse
// Code's report for the engine to say an end their harness tells; have Codex's box leave out
// what a sub-agent answered.
func (f *fact) wakesOnceItEnds(t *testing.T, steps int, byAgent bool) int {
	h, command := waits(t)
	leaves, left := f.check.left(command, byAgent)
	leaves.woken = slowly
	run := f.leaves(t, steps, h, leaves)
	itself := run.toldItself(h.work)
	before, after := run.askedAround(leaveAnswer)
	switch {
	case h.listed <= 0:
		f.broke("a run that left %s running listed nothing as its agent came to rest, so nothing held it", left)
	case h.deaf:
		f.broke("%s a held run waits for ended, and a beat later its box listed it on: the agent hears of it at the "+
			"engine's next check", left)
	case h.twice:
		f.broke("%s a held run waits for ended, and its box had the engine say so though the harness tells its agent "+
			"itself: the agent hears of one end twice", left)
	case h.tells && itself != "":
		f.broke("%s a held run waits for ended, and the harness told its agent of it beside the engine: %.400q", left, itself)
	case strings.TrimSpace(run.Text) == leaveAnswer:
		f.broke("%s a held run waits for ended, and the run did without its agent being told", left)
	case leaves.agent != nil && leaves.agent.untold && !run.givenPast(firstAnswer):
		f.broke("%s a held run waits for ended, and the message that said so did not hold what it answered", left)
	case before != 2 || after != 1:
		f.broke("a run held for %s made %d requests and %d past its answer, want the call, the answer and the one once "+
			"that ended", left, before, after)
	case run.SubagentGap != "":
		f.broke("a run whose agent heard of the sub-agent it left says one of its sub-agents' answers is missing: %s", run.SubagentGap)
	}
	f.ended(run, wokenAnswer)
	f.charged(run)
	return run.agentRequests() - after
}

// givenPast reports whether the first request the run's agent made past its answer says words.
func (r ran) givenPast(words string) bool {
	for _, a := range r.asked {
		if ofItsLeaver(a.Request) && a.Request.Answered(leaveAnswer) {
			return a.Request.Prompted(words)
		}
	}
	return false
}

// toldItself is what a run's harness told its agent, past the answer, of work the engine is
// not the one to say: a text that names a piece of it and is none of the engine's.
func (r ran) toldItself(work []string) string {
	var known []string
	for _, a := range r.asked {
		if !ofItsLeaver(a.Request) {
			continue
		}
		said := slices.Concat(a.Request.Prompts, a.Request.Results)
		if !a.Request.Answered(leaveAnswer) {
			known = said
			continue
		}
		for _, text := range said {
			if !slices.Contains(known, text) && !strings.Contains(text, engineSays) &&
				slices.ContainsFunc(work, func(piece string) bool { return strings.Contains(text, piece) }) {
				return text
			}
		}
	}
	return ""
}

// keepsItsAnswer has the agent of a run held to steps requests leave a command running, or a
// sub-agent, choose to wait for it, and answer with none or one of them left as that ended. A
// TURN ON THAT END WOULD TAKE THE ANSWER WITH IT: the request past the cap fails the run, and
// the last one it allows says something else. So the run is over as the work is, with the
// answer it gave, whether that ended before its agent came to rest or once it had. Asked is
// what its agents make up to there, a sub-agent's model slow over the last: a run that takes
// a request for answered as it is made cuts it off.
//
// Mutations, each red: have Claude Code's Stop hook let go as the work ends whatever steps
// are left; have Kimi Code's driver leave a turn on it uncancelled, or stop a sub-agent at
// its last allowed request; have Copilot's extension turn no prompt of Copilot's own away.
func (f *fact) keepsItsAnswer(t *testing.T, steps, asked int, byAgent, early bool) {
	h, command := waits(t)
	leaves, left := f.check.left(command, byAgent)
	leaves.woken, leaves.agentAnswers = slowly, slowly
	if early {
		leaves.answers = h.ends
	}
	run := f.leaves(t, steps, h, leaves)
	f.answeredFor(run, h, steps, asked, left)
	f.namesTheStopped(run, h)
	if h.listed <= 0 && !early {
		f.broke("a run that left %s running listed nothing as its agent came to rest, so nothing held it", left)
	}
}

// waitsPastAnEnd has the agent of a run leave three commands, choose to wait for them all, and
// answer with the last request it is allowed. The first to end, and the second, is no reason
// for a turn, nor for the run's end: it waits on for the last, its harness telling nobody of
// the others or giving up on that meanwhile, and is a success with the answer its agent gave.
//
// Mutation: have the Qwen Code decoder take for its agent's what Qwen Code says of a notice
// it gives up on.
func (f *fact) waitsPastAnEnd(t *testing.T) {
	const steps = 4 // the three calls and the answer
	h, last := waits(t)
	leaves := leaving{woken: slowly}
	for range steps - 2 {
		first, command := untilLet(t)
		h.first, leaves.commands = append(h.first, first), append(leaves.commands, command)
	}
	leaves.commands = append(leaves.commands, last)
	run := f.leaves(t, steps, h, leaves)
	f.answeredFor(run, h, steps, steps, "three commands")
	f.namesTheStopped(run, h)
	if h.listed != len(leaves.commands) {
		f.broke("a run that left three commands running listed %d as its agent came to rest", h.listed)
	}
}

// endsAtItsCap has the agent of a run leave a sub-agent at work in a command, and answer with
// the last request it is allowed, its model slow over it. The sub-agent's next request would
// be past the cap, so the run waits for it no longer, and is a success with that answer.
//
// Mutations, each red: have the engine's judge wait for a sub-agent at a spent cap; have Kimi
// Code's driver cancel a run's last request as it begins.
func (f *fact) endsAtItsCap(t *testing.T) {
	const steps = 3 // the call, the sub-agent's, the answer
	c, h := f.check, &holding{choice: sandbox.HoldKeepOpen, listed: -1}
	leaves, left := c.left(leftCommand, true)
	leaves.woken = slowly
	before := len(c.server.Asked())
	leaves.answers = func(ctx context.Context) {
		for ctx.Err() == nil && !slices.ContainsFunc(c.server.Asked()[before:], func(a wiretest.Asked) bool {
			return ofItsLeft(a.Request)
		}) {
			time.Sleep(20 * time.Millisecond) //fixedwait:liveness
		}
		slowly(ctx)
	}
	f.answeredFor(f.leaves(t, steps, h, leaves), h, steps, steps, left)
}

// waitsAtItsCap has the agent of a run leave a command, and a sub-agent that leaves another
// and is done with the last request the run is allowed, or the last but unspent, its model
// slow over it: no report may call the run's steps spent before that is answered. The run
// waits on for its agent's own command, and a harness may ask the sub-agent again as the other
// ends, past the cap: the engine lets a run that waits there so much
// ([sandbox.RunHold.Straggling]), and it is a success with the answer its agent gave, whatever
// its harness says of its own meanwhile.
//
// Mutations, each red: have the engine let such a run no request past its cap (Muse Code);
// have Copilot's extension report no step left as the last begins.
func (f *fact) waitsAtItsCap(t *testing.T, unspent int) {
	const asked = 5 // two calls and the answer, and the sub-agent's call and answer
	steps := asked + unspent
	h, command := waits(t)
	leaves, left := f.check.left("", true)
	leaves.commands, leaves.agentLeaves = []string{command}, true
	leaves.woken, leaves.agentAnswers = slowly, slowly
	first, command := untilLet(t)
	h.first, leaves.agentRuns = []gated{first}, command
	run := f.leaves(t, steps, h, leaves)
	made := run.agentRequests()
	if most := steps + h.straggling(); made < asked || made > most {
		f.broke("a run held to %d requests waited past them for a command, and its agents made %d in all, want no more than %d",
			steps, made, most)
	}
	f.answeredFor(run, h, steps, made, left)
	f.namesTheStopped(run, h)
	if h.listed <= 0 {
		f.broke("a run that left a command and %s running listed nothing as its agent came to rest, so nothing held it", left)
	}
}

// namesTheStopped holds run to naming as stopped with it each command that had not come to its
// own end, and no other: the next turn is told of those as work with no result. HOW MANY, for
// a harness names one by the command or by what its agent said of it.
//
// Mutations, each red: have Copilot's extension say nothing of what runs on as it turns a
// prompt away; have a reader leave out what a sub-agent ran.
func (f *fact) namesTheStopped(run ran, h *holding) {
	f.t.Helper()
	stopped := 0
	for _, left := range append(h.first, h.left) {
		if left != (gated{}) && !left.finished() {
			stopped++
		}
	}
	if len(run.ShellsStopped) != stopped {
		f.broke("a run ended with %d of the commands left running unfinished, and says its end stopped %q", stopped,
			run.ShellsStopped)
	}
}

// answeredFor holds run, whose agent answered beside left with too few of its steps to go,
// to that answer and to the requests asked, and to saying so where that is a sub-agent
// nobody heard.
func (f *fact) answeredFor(run ran, h *holding, steps, asked int, left string) {
	f.t.Helper()
	gap := types.SubagentGap("")
	if f.check.model.leaves.agent != nil {
		gap = types.SubagentCut
	}
	switch made := run.agentRequests(); {
	case h.deaf:
		f.broke("%s a held run waits for ended, and a beat later its box listed it on: the run stays open to the "+
			"engine's next check", left)
	case made != asked:
		f.broke("a run held to %d requests left %s at work and answered, and its agents made %d in all, want %d", steps,
			left, made, asked)
	case run.SubagentGap != gap:
		f.broke("a run held to %d requests that answered beside %s says of its sub-agents' answers %q, want %q", steps, left,
			run.SubagentGap, gap)
	}
	f.ended(run, leaveAnswer)
	f.charged(run)
}
