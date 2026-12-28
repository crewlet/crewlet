package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"slices"
	"time"
)

// THE CLAUDE CODE STOP HOOK (-adapter claude-hook), of a run that asks what to do
// with the work its main agent leaves running. It asks, and is told of a held run's
// note, as [stopAsk] says; the notes at the finish are the bridge's own hook's. It
// runs beside every other Stop hook, whose answers wait for it, so it lets them
// answer first ([claudeOthersWait]) and asks only at a rest, where none handed its
// agent a turn ([claudeStream]). Claude Code tells the agent of each job that ends
// once this hook returns, so it returns then, saying nothing (measured on 2.1.310
// and 2.1.358).

// claudeOthersWait bounds the wait for the Stop's other hooks: Claude Code's own
// limit on a hook that names none, past which only one that runs on in the
// background (`async`) is still to answer.
const claudeOthersWait = 10 * time.Minute

// claudeBlocks is how many Stops in a row a hook that is none of the run's own may
// keep from ending the turn before the next that would ends it: Claude Code's own
// bound, which the run raises, since a hold's notes are blocks too.
const claudeBlocks = 8

// claudeEndWait is how long a hook that marked the run's end waits for the script
// to end its harness, which looks once a second.
const claudeEndWait = time.Minute

// claudeStopInput is the part of a Stop's input read.
type claudeStopInput struct {
	Event string       `json:"hook_event_name"`
	Agent string       `json:"agent_id"`
	Said  string       `json:"last_assistant_message"`
	Tasks []claudeTask `json:"background_tasks"`
}

// runClaudeHook is one Stop. Every failure exits 0 with nothing on stdout, so the
// run ends as one that asks nothing does.
func runClaudeHook(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	_ func(string) string) int {
	ask := hookAsk
	ask.take = claudeTake
	claudeHook(ctx, f, stdin, stdout, stderr, ask, claudeOthersWait, claudeEndWait)
	return exitDone
}

// claudeTake is [take] of a run whose answers name their take in what its harness
// keeps on the session's record, the system message, so it stays in the answer.
func claudeTake(ctx context.Context, cfg takeConfig, boundary string) (answer, token string, err error) {
	answer, err = takeText(ctx, cfg, boundary)
	if answer != "" {
		token = "notehelper: a note was handed over while the run was held"
	}
	return answer, token, err
}

// claudeHook is [runClaudeHook] asking through ask.
func claudeHook(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer, ask stopAsk,
	othersWait, endWait time.Duration) {

	logger := log.New(stderr, "notehelper: ", 0)
	raw, err := io.ReadAll(io.LimitReader(stdin, grokInputBytes))
	var in claudeStopInput
	if err != nil || json.Unmarshal(raw, &in) != nil {
		logger.Print("claude-hook: the hook's input is not the JSON object Claude Code hands a hook")
		return
	}
	if in.Event != claudeFinishEvent || in.Agent != "" {
		return
	}
	cfg, err := readTakeConfig(f.config)
	if err != nil {
		logger.Print(err)
		return
	}
	defer ask.rest(f)()
	if f.out != "" {
		// WHAT THE TURN CAME TO, for the run's script: a result whose turn a hook
		// ended for good holds no text.
		said, _ := json.Marshal(in.Said)
		if err = writeAtomic(f.out, said); err != nil {
			logger.Printf("claude-hook: the turn's last words could not be kept: %v", err)
		}
	}
	s := newClaudeStream(f.stream)
	if err = s.read(); err != nil {
		logger.Printf("claude-hook: the run's stream could not be read: %v", err)
	}
	defer ask.leaves(ctx, f, func() hookLook {
		return func(context.Context) ([]heldWork, error) {
			read := s.read()
			return s.work(in.Tasks), read
		}
	})
	last, _, _, _, _ := lastTries(f.tries)
	// NOTHING RUNS AND NOTHING WAS EVER HELD: an ordinary run's end waits for no
	// hook and asks nobody. One held before asks again, as the engine may have an
	// answer to give it.
	idle := len(s.work(in.Tasks)) == 0 && last == ""
	row, silent := s.blocked()
	if idle && row < claudeBlocks {
		return
	}
	var turn func()
	if !idle {
		turn = func() { ask.given(ctx, f, readSaid(f.say), stderr) }
	}
	did := ask.others(ctx, f, s, turn, othersWait)
	switch {
	case ctx.Err() != nil:
		return
	case (did.foreign || silent) && !did.ended && row >= claudeBlocks:
		// One that sends no events may be answering still, and nothing would say
		// that it let go: it is taken to block again.
		ask.stopBeat(f.beat)
		_, _ = io.WriteString(stdout, claudeEndsTurn)
		return
	case did.handed && !did.ended && !idle:
		turn()
		return
	case did.handed, did.ended, idle:
		return
	}
	g := f
	g.ended, g.tells = "", true
	word, heard := ask.ask(ctx, g, cfg, stderr, "claude-hook", claudeLook(s, in.Tasks, logger),
		hookLeft(f.limit, s.made))
	switch {
	case word.Do == doNote && word.note.write(stdout, stderr), word.Do == doLet:
		ask.given(ctx, f, heard, stderr)
	case word.Do == "say" && writeBlock(stdout, "block", word.Say, 0):
		// What a later Stop knows this block by as the run's own ([claudeOwnHook]).
		logger.Print("the agent was asked about the work it left running")
		ask.handed(ctx, f, word, heard, stderr)
	// ENDED INSIDE THIS HOOK, a harness whose sub-agent runs keeps its result, and
	// ended after it may print none. With shells alone the hook returns, and the
	// run's script ends the harness as it does a run that asks nothing.
	case word.Do == "end" && f.ended != "" &&
		slices.ContainsFunc(s.work(in.Tasks), func(w heldWork) bool { return w.Kind != "shell" }):
		if err = markEnded(f, word.Why); err != nil {
			logger.Printf("claude-hook: the run's end could not be marked: %v", err)
			return
		}
		sleep(ctx, endWait)
	}
}

// claudeEndsTurn is the answer that ends a turn other hooks keep blocking, which
// stands over theirs.
const claudeEndsTurn = `{"continue":false,"stopReason":"A hook blocked the turn from ending 9 times in a row, so the run ` +
	`ends it, as Claude Code does."}`

// others waits until each of the Stop's other hooks answered or one handed its
// agent a turn or ended it, for bound at most, and is what they did. turn, nil for
// a run nobody is told of, begins the beat of a run at work, which stands for as
// long as the wait does.
func (a stopAsk) others(ctx context.Context, f flags, s *claudeStream, turn func(), bound time.Duration) claudeStop {
	did, running := s.others()
	if running == 0 || did.handed || did.ended {
		return did
	}
	if turn != nil {
		turn()
		defer a.stopBeat(f.beat)
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	var wait time.Duration
	for running > 0 && !did.handed && !did.ended {
		wait = next(wait, defaultPacing.waitFirst, defaultPacing.waitMost)
		if !sleep(ctx, wait) {
			break
		}
		if s.read() == nil {
			did, running = s.others()
		}
	}
	return did
}
