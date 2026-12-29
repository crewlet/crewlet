package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"time"
)

// THE ANTIGRAVITY CLI HOOK ADAPTER (-adapter agy-hook), a one-shot one: agy runs the
// helper once per firing of its PreInvocation and Stop hooks, the hook's JSON on stdin,
// for the main agent's conversation and for every sub-agent's alike (measured). EVERY
// FIRING IS WRITTEN DOWN ([agyState]): that a conversation asks, or rests, and each
// request, which the run's cap counts whoever makes it. The rest is the main agent's: a
// PreInvocation after a turn's first takes its notes at the bridge's after-a-batch
// boundary; a Stop takes them at the finish and asks the engine. The answer goes on
// stdout, the token on stderr. A RUN THAT IS OVER, OR AT ITS CAP, GETS NO FURTHER REQUEST
// ([agyFiring.asks]): the hook says so for the run's script, which ends agy (agy-over), and
// holds the request until it has. A checkpoint's summary requests fire no PreInvocation
// (measured): they are spend, and no step.

// agyInputBytes bounds the hook's input read: ids, paths, the model's name and
// the turn's last user input, which is the brief.
const agyInputBytes = 16 << 20

// agyHookInput is the part of an Antigravity CLI hook's input the adapter reads.
// Conversation is the one it fired in and Root the main agent's; Invocation numbers the
// turn's requests from 0, carried on across a Stop's continue, an error's too (0, 1,
// Stop, 2), but started over in a turn agy opens itself; and From is the step its reply
// is written at, or past.
type agyHookInput struct {
	Event        string `json:"hookEventName"`
	Conversation string `json:"conversationId"`
	Root         string `json:"rootConversationId"`
	Invocation   int    `json:"invocationNum"`
	From         int    `json:"initialNumSteps"`
	FullyIdle    bool   `json:"fullyIdle"`
	Ended        string `json:"terminationReason"`
	Error        string `json:"error"`
	Transcript   string `json:"transcriptPath"`
}

// agySaidAll is the `terminationReason` of a turn its agent ended, the one after which
// Antigravity CLI opens another on a message that waits: after one that failed
// ([agyTurnFailed]) it opens none, and leaves neither (measured on 1.5.30 and 1.6.4).
// agyHookEnded is of one a hook ended.
const (
	agySaidAll    = "NO_TOOL_CALL"
	agyTurnFailed = "ERROR"
	agyHookEnded  = "TERMINAL_CUSTOM_HOOK"
)

// agyCapWords is the error a request past the run's cap is refused with:
// internal/sandbox/executor's agyCapWords, which reads it.
const agyCapWords = "crewlet: the run reached its turn cap"

// overWords is what a turn or a request of a run that is over is refused with, which says
// nothing of how the run went: internal/sandbox/executor's overWords, which reads it.
const overWords = "crewlet: the run is over"

// agyRefusalOf is the answer that ends a turn before its request is sent: an error step
// of the words of why, a reason of [agyState.stop], and the termination agy ends the turn
// on (measured on 1.5.30).
func agyRefusalOf(why string) string {
	words := overWords
	if why == agyStopCap {
		words = agyCapWords
	}
	answer, _ := json.Marshal(map[string]any{
		"injectSteps":         []any{map[string]any{"errorMessage": map[string]string{"userMessage": words}}},
		"terminationBehavior": "terminate"})
	return string(answer) // strings alone cannot fail to encode
}

// agyLets is a Stop's answer that changes nothing and lets agy open its agent's turn
// itself. AN ANSWER, NOT SILENCE: a Stop that said nothing leaves the main agent at rest
// ([agyState.rest]), where the run's script ends a run that is over.
const agyLets = "{}"

// runAgyHook is one firing: the exit status, the answer on stdout and the
// take's token on stderr. Every failure exits 0 with nothing on stdout, so the
// harness goes on with nothing handed over and the note is told again.
func runAgyHook(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	getenv func(string) string) int {
	return agyHook(ctx, f, stdin, stdout, stderr, getenv, hookAsk)
}

// agyHook is [runAgyHook] asking through ask.
func agyHook(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	_ func(string) string, ask stopAsk) int {

	logger := log.New(stderr, "notehelper: ", 0)
	raw, err := io.ReadAll(io.LimitReader(stdin, agyInputBytes))
	if err != nil {
		logger.Print("the hook's input could not be read")
		return exitDone
	}
	var in agyHookInput
	if json.Unmarshal(raw, &in) != nil {
		logger.Print("the hook's input is not the JSON object Antigravity CLI hands a hook")
		return exitDone
	}
	h := agyFiring{f: f, in: in, state: agyState(f.state), steps: newAgySteps(in, f), ask: ask, log: logger,
		stdout: stdout, stderr: stderr}
	switch in.Event {
	case "PreInvocation":
		h.asks(ctx)
	case "Stop":
		h.rests(ctx)
	}
	return exitDone
}

// agyFiring is one firing of the hook.
type agyFiring struct {
	f              flags
	in             agyHookInput
	state          agyState
	steps          *capSteps // what the run's cap leaves it
	ask            stopAsk
	log            *log.Logger
	stdout, stderr io.Writer
}

// main reports whether the firing is the main agent's.
func (h agyFiring) main() bool { return h.in.Conversation == h.in.Root }

// says keeps what the firing's conversation is doing.
func (h agyFiring) says(t agyTurn) {
	if err := h.state.says(h.in.Conversation, t); err != nil {
		h.log.Printf("the conversation's turn could not be recorded: %v", err)
	}
}

// toldToEnd reports whether the engine ended the run.
func (h agyFiring) toldToEnd() bool {
	at, err := os.Stat(h.f.ended)
	return h.f.ended != "" && err == nil && at.Size() > 0
}

// asks is a PreInvocation: the request is counted and sent, but for one of a run that is
// over, one past its cap, and one AN AGENT THAT HAS ANSWERED HAS TOO FEW STEPS TO ACT ON
// ([agyFiring.answered]). A person's note is read while a step is left.
//
// ONE SIDE TAKES THE MAIN AGENT'S REST, its next request by removing the record or the
// run's stop by renaming it, so no turn under way is ended.
func (h agyFiring) asks(ctx context.Context) {
	over, rested := h.toldToEnd(), false
	if h.main() && !over {
		rested = os.Remove(h.state.rest()) == nil
		_, taken := os.Lstat(h.state.ending())
		over = !rested && taken == nil
	}
	if over {
		h.ends(agyStopOver)
	}
	if stop := h.state.ended(); stop.Why != "" || over {
		h.refuses(ctx, stop.Why)
		return
	}
	var note takenNote
	answered := h.answered(ctx)
	if answered && !stepsSpent(ctx, h.steps.left) {
		note = h.next(ctx)
	}
	sent := false
	if !answered || note.answer != "" {
		var err error
		if sent, err = h.state.asks(h.f.stepCap, h.in.Conversation, agyTurn{Asking: true, Made: h.in.Invocation, From: h.in.From}); err != nil {
			h.log.Printf("the request could not be recorded: %v", err)
		}
	}
	switch {
	case !sent && answered:
		h.keeps(ctx, rested)
		return
	case !sent && h.main():
		h.ends(agyStopCap)
		h.refuses(ctx, agyStopCap)
		return
	case !sent:
		h.past(ctx)
		return
	case h.main() && h.in.Invocation > 0 && !answered:
		note = h.next(ctx)
	}
	if note.answer != "" {
		note.write(h.stdout, h.stderr)
	}
}

// answered reports whether the main agent asks with its answer given and fewer than
// [toldSteps] left: AGY TELLS IT OF WORK THAT ENDED, in the turn still under way or in one
// it opens, and the run would end at its cap, the answer lost.
func (h agyFiring) answered(ctx context.Context) bool {
	if !h.main() || !fewerSteps(ctx, h.steps.left, toldSteps) {
		return false
	}
	brain, err := openAgyBrain(agyBrainOf(h.in.Transcript), h.state)
	if err == nil {
		conv := brain.conversation(h.in.Conversation)
		if err = conv.read(); err == nil {
			return conv.answered
		}
	}
	h.log.Printf("whether the main agent has answered could not be told: %v", err)
	return false
}

// keeps refuses the request of a main agent whose answer stands. AT ONCE WHERE NOBODY KNOWS
// OF THIS REST: its Stop hook fires as the turn ends, and waits there for what the agent
// left. Where the agent rested before it asked, agy has what it never hands over in a turn
// that is refused, and would open one for ever, six a second (measured on 1.5.30 and
// 1.6.4): that run is over.
func (h agyFiring) keeps(ctx context.Context, rested bool) {
	if rested {
		h.ends(agyStopOver)
		h.refuses(ctx, agyStopOver)
		return
	}
	h.says(agyTurn{})
	_, _ = io.WriteString(h.stdout, agyRefusalOf(agyStopOver))
}

// past refuses a sub-agent's request past the run's cap. THE RUN GOES ON TO WHAT ITS MAIN
// AGENT COMES TO, which may be writing its answer in the last request the cap let be sent:
// it is over once that one rests, the engine asked ([agyState.rest]).
func (h agyFiring) past(ctx context.Context) {
	h.says(agyTurn{Refused: true})
	h.holds(ctx, func() {
		if _, err := os.Lstat(h.state.rest()); err == nil {
			h.ends(agyStopOver)
		}
	})
	_, _ = io.WriteString(h.stdout, agyRefusalOf(agyStopCap))
}

// ends says the run is to be ended for why.
func (h agyFiring) ends(why string) {
	if err := h.state.ends(agyStop{Why: why, Main: h.in.Root}); err != nil {
		h.log.Printf("the run's end could not be said: %v", err)
	}
}

// refuses keeps the request from being sent until the run's stop has ended agy, and
// this hook with it, and refuses it past [agyHolds].
func (h agyFiring) refuses(ctx context.Context, why string) {
	h.says(agyTurn{})
	h.holds(ctx, func() {})
	_, _ = io.WriteString(h.stdout, agyRefusalOf(why))
}

// holds is [agyHolds], with a look as it begins and each second of it.
func (h agyFiring) holds(ctx context.Context, look func()) {
	held, each := time.NewTimer(agyHolds), time.NewTicker(time.Second)
	defer held.Stop()
	defer each.Stop()
	for {
		look()
		select {
		case <-each.C:
		case <-held.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// config is the run's take config, false where it cannot be read.
func (h agyFiring) config() (takeConfig, bool) {
	cfg, err := readTakeConfig(h.f.config)
	if err != nil {
		h.log.Print(err)
	}
	return cfg, err == nil
}

// next is the notes waiting for the main agent between its requests.
func (h agyFiring) next(ctx context.Context) takenNote {
	cfg, ok := h.config()
	if !ok {
		return takenNote{}
	}
	return h.takes(ctx, cfg, boundaryBatch)
}

// takes is the notes waiting at boundary, none for a run that is handed none.
func (h agyFiring) takes(ctx context.Context, cfg takeConfig, boundary string) takenNote {
	if cfg.Endpoint == "" {
		return takenNote{}
	}
	took, cancel := context.WithTimeout(ctx, onceBudget)
	defer cancel()
	answer, token, err := h.ask.take(took, cfg, boundary)
	if err != nil {
		h.log.Printf("no note was taken: %v", err)
	}
	return takenNote{answer: answer, token: token}
}

// rests is a Stop. The main agent's is kept ([agyState.rest]) unless it goes on from its
// rest: with a note, with what the engine says, or as agy has something to tell it. In a
// run that is over it does nothing, since a note taken there would reach nobody.
func (h agyFiring) rests(ctx context.Context) {
	if !h.main() {
		h.says(agyTurn{Idle: h.in.FullyIdle})
		return
	}
	_, taken := os.Lstat(h.state.ending())
	h.says(agyTurn{Idle: h.in.FullyIdle})
	if h.toldToEnd() || h.state.ended().Why != "" || taken == nil || h.goesOn(ctx) {
		return
	}
	rest := agyRest{Conversation: h.in.Conversation, Transcript: h.in.Transcript, Idle: h.in.FullyIdle,
		Ended: h.in.Ended, Error: h.in.Error}
	brain, err := openAgyBrain(agyBrainOf(h.in.Transcript), h.state)
	if err == nil {
		var stands agyStanding
		stands, err = brain.stands(rest)
		rest.Left = stands.agyLeft
	}
	if err != nil {
		h.log.Printf("what the main agent left could not be told: %v", err)
	}
	raw, err := json.Marshal(rest)
	if err == nil {
		err = writeAtomic(h.state.rest(), raw)
	}
	if err != nil {
		h.log.Printf("the main agent's rest could not be recorded: %v", err)
	}
}

// agyRest is [agyState.rest]: the main agent's conversation, its transcript, whether agy
// waits for nothing more of its own, how its last turn ended, and what it left.
type agyRest struct {
	Conversation string  `json:"conversation"`
	Transcript   string  `json:"transcript"`
	Idle         bool    `json:"idle,omitempty"`
	Ended        string  `json:"ended"`
	Error        string  `json:"error,omitempty"`
	Left         agyLeft `json:"left"`
}

// goesOn is the rest of a main agent's Stop, and whether its agent goes on from it.
func (h agyFiring) goesOn(ctx context.Context) bool {
	defer h.ask.rest(h.f)()
	defer h.ask.leaves(ctx, h.f, func() hookLook { return newAgyWatch(h.in, h.f).look })
	cfg, ok := h.config()
	if !ok {
		return false
	}
	if !stepsSpent(ctx, h.steps.left) {
		if note := h.takes(ctx, cfg, boundaryFinish); note.answer != "" {
			if note.write(h.stdout, h.stderr) {
				h.ask.given(ctx, h.f, readSaid(h.f.say), h.stderr)
			}
			return true
		}
	}
	if !hookHoldWired(h.f) {
		return false
	}
	// AGY TELLS ITS AGENT ITSELF, opening a turn, but only once this hook returns
	// ([agyWatch.asked]). Where it would open none, or one with no steps to act in, an
	// end that waits is reported untold, for the engine to say.
	watch := newAgyWatch(h.in, h.f)
	look := watch.look
	if h.in.Ended == agySaidAll {
		look = byStepsLeft(h.steps.left, watch.asked, watch.look)
	}
	g := h.f
	g.tells = true
	word, said := h.ask.ask(ctx, g, cfg, h.stderr, "agy-hook", look, h.steps)
	switch {
	case word.Do == doLet:
		if _, err := io.WriteString(h.stdout, agyLets); err == nil {
			h.ask.given(ctx, h.f, said, h.stderr)
		}
	case word.Do == doNote:
		if word.note.write(h.stdout, h.stderr) {
			h.ask.given(ctx, h.f, said, h.stderr)
		}
	case word.Do == "say":
		if writeBlock(h.stdout, "continue", word.Say, 0) {
			h.ask.handed(ctx, h.f, word, said, h.stderr)
		}
	default:
		return false
	}
	return true
}
