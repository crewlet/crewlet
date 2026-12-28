package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
)

// THE ANTIGRAVITY CLI HOOK ADAPTER (-adapter agy-hook), a one-shot one: the run
// directory's `.agents/hooks.json` runs the helper once per firing of its
// PreInvocation and Stop hooks, the hook's JSON on stdin (measured on 1.5.30).
// A PreInvocation at or past -step-cap ends the turn ([agyCapAnswer]), by the more
// of two counts of the run's main-loop requests: agy's own from 0 (`invocationNum`,
// carried on across a Stop's continue, an error's too: 0, 1, Stop, 2, but started
// over in a turn agy opens itself, measured), and those under the cap recorded in
// -fired ([agyFired]). One after the first takes at the bridge's after-a-batch
// boundary, as its request follows a step's results; a Stop takes at the finish.
// The answer goes on stdout, the token on stderr. The engine's own count of the
// run's steps holds the cap too, never a checkpoint's summary requests, which fire
// no PreInvocation (measured) and are spend; this is its fast stop.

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

// agyTurnSteps is the agent steps a turn agy opens is let have, as many as the engine
// asks a capped run with (internal/sandbox's holdAskSteps): with fewer, reading on from
// the message would end an answered run at its cap.
const agyTurnSteps = 2

// agyCapWords is the error the cap's stop writes, which 1.5.30 hands on as its
// result's error: internal/sandbox/executor's agyCapWords, which reads it.
const agyCapWords = "crewlet: the run reached its turn cap"

// agyCapAnswer is the answer that ends a turn: an error step, and the
// termination 1.5.30 ends the turn on (measured).
var agyCapAnswer = func() string {
	answer, _ := json.Marshal(map[string]any{
		"injectSteps":         []any{map[string]any{"errorMessage": map[string]string{"userMessage": agyCapWords}}},
		"terminationBehavior": "terminate"})
	return string(answer) // strings alone cannot fail to encode
}()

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
	if in.Event == "PreInvocation" && f.stepCap > 0 {
		made := 0
		if f.fired != "" {
			made, _ = agyFirings(f.fired) // unread, agy's own count stands
		}
		if max(in.Invocation, made) >= f.stepCap {
			_, _ = io.WriteString(stdout, agyCapAnswer)
			return exitDone
		}
	}
	if in.Event == "PreInvocation" && f.fired != "" {
		if err = agyFired(f.fired); err != nil {
			logger.Printf("the request could not be recorded: %v", err)
		}
	}
	var boundary string
	switch {
	case in.Event == "PreInvocation" && in.Invocation > 0:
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
		return exitDone
	}
	var left func(context.Context) (*int, error)
	if f.stream != "" {
		left = hookLeft(f.stepCap, newAgyStreamCount(f.stream, f.fired).made)
	}
	answer, token := "", ""
	if cfg.Endpoint != "" && (boundary != boundaryFinish || !stepsSpent(ctx, left)) {
		took, cancel := context.WithTimeout(ctx, onceBudget)
		answer, token, err = ask.take(took, cfg, boundary)
		cancel()
		if err != nil {
			logger.Printf("no note was taken: %v", err)
		}
	}
	if answer != "" {
		if !(takenNote{answer: answer, token: token}).write(stdout, stderr) {
			return exitDone
		}
		if in.Event == "Stop" {
			ask.given(ctx, f, readSaid(f.say), stderr)
		}
		return exitDone
	}
	if in.Event != "Stop" || !hookHoldWired(f) {
		return exitDone
	}
	// AGY TELLS ITS AGENT ITSELF, opening a turn, but only once this hook returns
	// ([agyWatch.asked]). Where it would open none, or one with no steps to act in, an
	// end that waits is reported untold, for the engine to say.
	watch := newAgyWatch(in.Transcript, in.FullyIdle, f.pointer)
	look := watch.look
	if in.Ended == agySaidAll && !fewerSteps(ctx, left, agyTurnSteps) {
		look = watch.asked
	}
	g := f
	g.tells = true
	word, said := ask.ask(ctx, g, cfg, stderr, "agy-hook", look, left)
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
