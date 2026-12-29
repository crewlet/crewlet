package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"time"
)

// A NOTE THAT COMES WHILE A STOP HOOK HOLDS ITS AGENT'S REST ENDS THE WAIT: the
// harness hands its agent nothing until the hook returns, and a hold lasts as
// long as the work it waits for, hours at times. So beside its ask the hook asks
// the notes route whether a note waits, which records nothing, and takes one
// that does as every finish takes its notes (steer_take), so it is served and
// counted read once. The engine's word that crossed it is not lost: a `say`
// comes again under its own number at the next Stop, and so does an `end`, so a
// note that crossed the run's end gets the agent's one turn more.

// doNote is the word of an ask a note ended ([holdWord.note]): never the
// engine's.
const doNote = "note"

// errNoteTaken ends the ask of a hook whose watch took a note.
var errNoteTaken = errors.New("a note was taken while the hook held its agent's rest")

// takenNote is a take's answer: what the harness reads, and its token. The
// zero value is a take that was answered nothing.
type takenNote struct{ answer, token string }

// write hands n to the harness, and reports whether it did: THE ANSWER FIRST,
// then its token, since a token on the record stands for an answer written whole.
func (n takenNote) write(stdout, stderr io.Writer) bool {
	if _, err := io.WriteString(stdout, n.answer); err != nil {
		return false
	}
	_, _ = io.WriteString(stderr, n.token+"\n")
	return true
}

// noteDue asks cfg's notes route whether a note waits for the finish, held by
// the route while none does.
func noteDue(ctx context.Context, cfg takeConfig, bound time.Duration) (bool, error) {
	to, err := newRoute(cfg.Notes, "the notes route")
	if err != nil {
		return false, err
	}
	body, err := (&poller{to}).get(ctx, "/waiting", bound)
	if err != nil {
		return false, err
	}
	var answer struct {
		Waiting *bool `json:"waiting"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Waiting == nil {
		return false, errors.New("polling the notes route: its answer does not say whether a note waits")
	}
	return *answer.Waiting, nil
}

// stepsSpent reports whether a run left counts has no step left to act on a
// note with (nil for a run with no cap): taken, it would be shown to an agent
// the cap stops, and counted read; left, it waits for the run's review. A count
// that cannot be read stops no note, as the harness's own cap still holds.
func stepsSpent(ctx context.Context, left func(context.Context) (*int, error)) bool {
	return fewerSteps(ctx, left, 1)
}

// toldSteps is the agent steps a turn a harness opens itself, on what it has to tell its
// agent, is let have: as many as the engine asks a capped run with (internal/sandbox's
// holdAskSteps). With fewer, reading on from it would end an answered run at its cap.
const toldSteps = 2

// fewerSteps reports whether a run left counts has fewer than n steps left, never one
// with no cap (nil) or whose count cannot be read.
func fewerSteps(ctx context.Context, left func(context.Context) (*int, error), n int) bool {
	if left == nil {
		return false
	}
	has, err := left(ctx)
	return err == nil && has != nil && *has < n
}

// byStepsLeft is asked, but short where asked would let the harness go ([errHookLets]) for
// a turn the run has too few steps for ([toldSteps]). COUNTED ONCE SOMETHING ENDED, never
// before: a sub-agent at work spends the same steps, its last as late as its end.
func byStepsLeft(left func(context.Context) (*int, error), asked, short hookLook) hookLook {
	return func(ctx context.Context) ([]heldWork, error) {
		work, err := asked(ctx)
		if errors.Is(err, errHookLets) && fewerSteps(ctx, left, toldSteps) {
			return short(ctx)
		}
		return work, err
	}
}

// takeHeld takes the notes of a finish held open, within one firing's budget,
// where left leaves a step for them; a failure is said, and is nothing taken.
func (a stopAsk) takeHeld(ctx context.Context, cfg takeConfig, left func(context.Context) (*int, error),
	logger *log.Logger) takenNote {

	if cfg.Endpoint == "" || stepsSpent(ctx, left) {
		return takenNote{}
	}
	ctx, cancel := context.WithTimeout(ctx, onceBudget)
	defer cancel()
	answer, token, err := a.take(ctx, cfg, boundaryFinish)
	if err != nil {
		logger.Printf("no note was taken: %v", err)
		return takenNote{}
	}
	return takenNote{answer: answer, token: token}
}

// watchNotes takes the first note that waits while src is asked over, and ends
// src with it, until stop is called, which waits for a take under way (a note it
// was served is never dropped) and is the note taken. WHATEVER THE ROUTE
// ANSWERS, THE HOLD GOES ON: a failure is asked again on the backoff, and so is
// a refusal, since a seat may move to a node of an older build, with no such
// route, and back. So is a take answered nothing though a note waits: another
// reader had it first, or the store did not serve it.
func (a stopAsk) watchNotes(ctx context.Context, cfg takeConfig, left func(context.Context) (*int, error),
	src *holdSource, pace pacing, logger *log.Logger) (stop func() takenNote) {

	if cfg.Notes == "" || cfg.Endpoint == "" {
		return func() takenNote { return takenNote{} }
	}
	polling, cancel := context.WithCancel(ctx)
	taken := make(chan takenNote, 1)
	go func() {
		defer close(taken)
		var failed time.Duration
		said := false
		for {
			start := time.Now()
			due, err := a.due(polling, cfg, pace.pollBound)
			switch {
			case polling.Err() != nil:
				return
			case err != nil:
				if !said {
					logger.Printf("whether a note waits is asked again: %v", err)
					said = true
				}
			case due && stepsSpent(polling, left):
				return // no step comes back
			case due:
				if n := a.takeHeld(ctx, cfg, left, logger); n.answer != "" {
					taken <- n
					src.fail(errNoteTaken)
					return
				}
			default:
				failed = 0
				if !sleep(polling, pace.pollFloor-time.Since(start)) {
					return
				}
				continue
			}
			failed = next(failed, pace.backoffFirst, pace.backoffMost)
			if !sleep(polling, failed) {
				return
			}
		}
	}()
	return func() takenNote {
		cancel()
		return <-taken
	}
}
