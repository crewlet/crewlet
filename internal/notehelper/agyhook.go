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
// A PreInvocation at or past -step-cap, which counts the run's main-loop
// requests from 0 (`invocationNum`, carried on across a Stop's continue, an
// error's too: 0, 1, Stop, 2, measured), ends the turn ([agyCapAnswer]); one
// after the first takes at the bridge's after-a-batch boundary, as its request
// follows a step's results; a Stop takes at the finish. The answer goes on
// stdout, the token on stderr. A PreInvocation under the cap is recorded in
// -fired ([agyFired]). The engine's own count of the run's steps holds the cap
// too, never a checkpoint's summary requests, which fire no PreInvocation
// (measured) and are spend; this is its fast stop.

// agyInputBytes bounds the hook's input read: ids, paths, the model's name and
// the turn's last user input, which is the brief.
const agyInputBytes = 16 << 20

// agyHookInput is the part of an Antigravity CLI hook's input the adapter reads.
type agyHookInput struct {
	Event      string `json:"hookEventName"`
	Invocation int    `json:"invocationNum"`
	FullyIdle  bool   `json:"fullyIdle"`
	Transcript string `json:"transcriptPath"`
}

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
	if in.Event == "PreInvocation" && f.stepCap > 0 && in.Invocation >= f.stepCap {
		_, _ = io.WriteString(stdout, agyCapAnswer)
		return exitDone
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
	// TELLS IS FALSE: agy opens a turn as a background command ends (measured),
	// but not while its agent rests in this hook, so the engine says it. Its
	// `end` needs no mark: the hook answers nothing, the run's script keeps the
	// rest's record and ends the commands (internal/sandbox/executor's agyOver).
	word, said := ask.ask(ctx, f, cfg, stderr, "agy-hook", newAgyWatch(in.Transcript, in.FullyIdle, f.pointer).look, left)
	switch {
	case word.Do == doNote && word.note.write(stdout, stderr):
		ask.given(ctx, f, said, stderr)
	case word.Do == "say" && writeBlock(stdout, "continue", word.Say, 0):
		ask.handed(ctx, f, word, said, stderr)
	}
	return exitDone
}
