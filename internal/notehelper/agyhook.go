package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
)

// THE ANTIGRAVITY CLI HOOK ADAPTER (-adapter agy-hook), a one-shot one: the run
// directory's `.agents/hooks.json` runs the helper once per firing of its PreInvocation and
// Stop hooks, the hook's JSON on stdin (measured on 1.5.30). A PreInvocation at or past
// -step-cap ends the turn ([agyCapAnswer]), as does one with fewer than [toldSteps] left
// whose agent has answered ([agyOverAnswer]), by the more of two counts of the run's
// main-loop requests: agy's own from 0 (`invocationNum`, carried on across a Stop's
// continue, an error's too, but started over in a turn agy opens itself, measured), and
// those under the cap recorded in -fired ([agyFired]). One after the first takes at the
// bridge's after-a-batch boundary, as its request follows a step's results; a Stop takes at
// the finish. The answer goes on stdout, the token on stderr. The engine's own count of the
// run's steps holds the cap too, never a checkpoint's summary requests, which fire no
// PreInvocation (measured) and are spend; this is its fast stop.

// agyInputBytes bounds the hook's input read: ids, paths, the model's name and
// the turn's last user input, which is the brief.
const agyInputBytes = 16 << 20

// agyHookInput is the part of an Antigravity CLI hook's input the adapter reads.
type agyHookInput struct {
	Event      string `json:"hookEventName"`
	Invocation int    `json:"invocationNum"`
	FullyIdle  bool   `json:"fullyIdle"`
	Ended      string `json:"terminationReason"`
	Transcript string `json:"transcriptPath"`
}

// agySaidAll is the `terminationReason` of a turn its agent ended, the one after which
// Antigravity CLI opens another on a message that waits: after one that failed it opens
// none, and leaves neither (measured on 1.5.30 and 1.6.4).
const agySaidAll = "NO_TOOL_CALL"

// agyCapWords is the error the cap's stop writes, which 1.5.30 hands on as its
// result's error: internal/sandbox/executor's agyCapWords, which reads it.
const agyCapWords = "crewlet: the run reached its turn cap"

// overWords is what a turn or a request of a run that is over is refused with, which says
// nothing of how the run went: internal/sandbox/executor's overWords, which reads it.
const overWords = "crewlet: the run is over"

// agyCapAnswer and agyOverAnswer are the answers that end a turn.
var agyCapAnswer, agyOverAnswer = agyEnds(agyCapWords), agyEnds(overWords)

// agyEnds is the answer that ends a turn on words: an error step, and the termination
// 1.5.30 ends the turn on (measured).
func agyEnds(words string) string {
	answer, _ := json.Marshal(map[string]any{
		"injectSteps":         []any{map[string]any{"errorMessage": map[string]string{"userMessage": words}}},
		"terminationBehavior": "terminate"})
	return string(answer) // strings alone cannot fail to encode
}

// agyLets is a Stop's answer that changes nothing and lets agy open its agent's turn
// itself. AN ANSWER, NOT SILENCE: the run's script keeps the record of a rest whose
// Stop said nothing, and ends the run on it (internal/sandbox/executor's agyRests).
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
	getenv func(string) string, ask stopAsk) int {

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
	refuses := "" // what ends the turn before its request
	if in.Event == "PreInvocation" && f.stepCap > 0 {
		made := in.Invocation
		if f.fired != "" {
			recorded, _ := agyFirings(f.fired) // unread, agy's own count stands
			made = max(made, recorded)
		}
		// AGY TELLS AN AGENT THAT HAS ANSWERED of a command that ended, in the turn still
		// under way or one it opens: with too few steps to act in it, the run would end at
		// its cap, the answer lost. A person's note is read while a step is left.
		answered := made > 0 && f.stepCap-made < toldSteps && agyAnswered(in.Transcript)
		switch {
		case answered:
			refuses = agyOverAnswer
		case made >= f.stepCap:
			refuses = agyCapAnswer
		}
		if made >= f.stepCap {
			_, _ = io.WriteString(stdout, refuses)
			return exitDone
		}
	}
	requests := func() {
		if in.Event == "PreInvocation" && f.fired != "" {
			if ferr := agyFired(f.fired); ferr != nil {
				logger.Printf("the request could not be recorded: %v", ferr)
			}
		}
	}
	if refuses == "" {
		requests()
	}
	var boundary string
	switch {
	case in.Event == "PreInvocation" && (in.Invocation > 0 || refuses != ""):
		boundary = boundaryBatch
	case in.Event == "Stop":
		boundary = boundaryFinish
		defer ask.rest(f)()
		defer ask.leaves(ctx, f, func() hookLook { return newAgyWatch(in.Transcript, in.FullyIdle, f.pointer).look })
	default:
		return exitDone
	}
	cfg, err := readTakeConfig(f.config)
	if err != nil {
		logger.Print(err)
		_, _ = io.WriteString(stdout, refuses)
		return exitDone
	}
	steps := &capSteps{made: newAgyStreamCount(f.stream, f.fired).made}
	if f.stream != "" {
		steps.limit = f.stepCap
	}
	answer, token := "", ""
	if cfg.Endpoint != "" && (boundary != boundaryFinish || !stepsSpent(ctx, steps.left)) {
		took, cancel := context.WithTimeout(ctx, onceBudget)
		answer, token, err = ask.take(took, cfg, boundary)
		cancel()
		if err != nil {
			logger.Printf("no note was taken: %v", err)
		}
	}
	if answer != "" {
		if refuses != "" {
			requests()
		}
		if !(takenNote{answer: answer, token: token}).write(stdout, stderr) {
			return exitDone
		}
		if in.Event == "Stop" {
			ask.given(ctx, f, readSaid(f.say), stderr)
		}
		return exitDone
	}
	if in.Event != "Stop" || !hookHoldWired(f) {
		_, _ = io.WriteString(stdout, refuses)
		return exitDone
	}
	// AGY TELLS ITS AGENT ITSELF, opening a turn, but only once this hook returns
	// ([agyWatch.asked]). Where it would open none, or one with no steps to act in, an
	// end that waits is reported untold, for the engine to say.
	watch := newAgyWatch(in.Transcript, in.FullyIdle, f.pointer)
	look := watch.look
	if in.Ended == agySaidAll && !fewerSteps(ctx, steps.left, toldSteps) {
		look = watch.asked
	}
	g := f
	g.tells = true
	word, said := ask.ask(ctx, g, cfg, stderr, "agy-hook", look, steps)
	switch {
	case word.Do == doLet:
		if _, err = io.WriteString(stdout, agyLets); err == nil {
			ask.given(ctx, f, said, stderr)
		}
	case word.Do == doNote && word.note.write(stdout, stderr):
		ask.given(ctx, f, said, stderr)
	case word.Do == "say" && writeBlock(stdout, "continue", word.Say, 0):
		ask.handed(ctx, f, word, said, stderr)
	}
	return exitDone
}
