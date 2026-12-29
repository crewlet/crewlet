package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"time"
)

// runCodexHold is -adapter codex-hold: run by a run's script each time its turn
// is over, it reports what still runs to the hold route (-hold-env) through the
// hold client ([holder.hold]), even where nothing runs, so a run whose agent
// asked a person takes no further turn, and prints `say <n> <k>` (the note in
// -say, heard once its turn is over: -said; k the work running as it was said),
// `end 0 0`, or `none 0 0` where the run ends as one that asks nothing. Codex
// opens no turn at a sub-agent's end (measured on 0.171.0 and 0.180.0), so
// `tells` is false, and a note ends on the results its agent was not given yet
// ([unheardResults]). A look or a cap's read the server refuses or leaves
// unanswered is made again; a server gone, or one it cannot dial or join, is the
// run's work lost ([exitLost]). -working says each beat that the agent has a turn,
// till it ends or its script is gone.
func runCodexHold(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	getenv func(string) string) int {
	fail := func(status int, err error) int {
		fmt.Fprintf(stderr, "notehelper: codex-hold: %v\n", err)
		if errors.Is(err, errGone) || errors.Is(err, errHoldSourceGone) {
			return exitLost // the server went, and the run's work with it
		}
		return status
	}
	if f.holdEnv == "" || f.tries == "" || (!f.working && (f.socket == "" || f.threadFile == "" || f.say == "")) ||
		(f.limit > 0 && f.rollout == "") || (f.rollout != "" && (f.after < 0 || f.handed == "")) {
		return fail(exitUsage, errors.New("it takes -hold-env, the variable holding the hold route, and -tries, the "+
			"file keeping its tries; and but for -working -socket, -thread-file and -say, the file for what the "+
			"engine says; with -limit also -rollout, and with that -after and -handed"))
	}
	h, err := newHolder(holdConfig{route: getenv(f.holdEnv), tries: f.tries, said: f.said, name: "codex-hold"}, stderr)
	if err != nil {
		return fail(exitUsage, err)
	}
	if f.working {
		beatWorking(ctx, h, f.said)
		return exitDone
	}
	thread, err := readThread(f.threadFile)
	if err != nil {
		return fail(exitError, err)
	}
	// A SERVER THAT CANNOT BE DIALLED OR JOINED holds the run's work out of
	// sight, as one gone does: either is lost, never an end that hands over.
	conn, err := dialSocket(ctx, f.socket, h.pace)
	if err != nil {
		return fail(exitLost, err)
	}
	a, err := openHoldSession(ctx, conn, h.pace)
	if err != nil {
		_ = conn.Close()
		return fail(exitLost, err)
	}
	defer a.close()
	if f.limit > 0 {
		h.stepsLeft = func(ctx context.Context) (*int, error) {
			left, readErr := codexStepsLeft(ctx, a, thread, f)
			if errors.Is(readErr, errGone) {
				return nil, fmt.Errorf("%w: %w", errHoldSourceGone, readErr)
			}
			return left, readErr
		}
	}
	looks, stop := context.WithCancel(ctx)
	defer stop()
	src := newHoldSource()
	go watchCodex(looks, a, thread, f.said, h.stepsLeft, src, h.pace)
	word, err := h.hold(ctx, src, true, nil)
	if err != nil {
		return fail(exitError, err)
	}
	stop()
	if word.Do == "say" && f.rollout != "" {
		var results string
		results, err = unheardResults(ctx, a, thread, f, h.pace)
		switch {
		case errors.Is(err, errGone):
			return fail(exitLost, err)
		case err != nil:
			// THE NOTE GOES WITHOUT THEM: a later message hands over what it leaves out.
			fmt.Fprintf(stderr, "notehelper: codex-hold: the run's sub-agents' results: %v\n", err)
		case results != "":
			word.Say += "\n\n" + results
		}
	}
	if err = handOver(word, f.say, stdout); err != nil {
		return fail(exitError, err)
	}
	return exitDone
}

// unheardResults is what a note's turn says of the results its agent was not given
// yet ([settled.hand]): a sub-agent the note says has finished has its own there.
func unheardResults(ctx context.Context, a *appServer, thread string, f flags, pace pacing) (string, error) {
	s, err := readRun(ctx, a, thread, f, true, pace)
	if err != nil {
		return "", err
	}
	return s.hand(f.handed)
}

// beatWorking says each beat that the run's agent has a turn, its last note said,
// till ctx ends or the script that started this process is gone.
func beatWorking(ctx context.Context, h *holder, said int) {
	beat, cancel := context.WithCancel(ctx)
	defer cancel()
	go whileParent(beat, cancel, os.Getppid, h.pace.waitMost)
	src := newHoldSource()
	src.set(&holdReport{Work: []heldWork{}, Said: said, Working: true})
	_, _ = h.hold(beat, src, false, nil)
}

// whileParent ends ctx (cancel) once the process that started this one is
// gone, looked for every look; parent is os.Getppid, which changes then.
func whileParent(ctx context.Context, cancel func(), parent func() int, look time.Duration) {
	started := parent()
	for sleep(ctx, look) {
		if parent() != started {
			cancel()
			return
		}
	}
}

// watchCodex says what runs of the run on thread to src, looking every
// waitFirst rising to waitMost while it answers, and backing off while it
// refuses or does not answer: the report src holds stands meanwhile, beaten as
// it is, and a box whose looks never come back reports the same work until the
// engine's check ends it. The server's connection ending, however a look failed
// or none was being made, ends src ([errHoldSourceGone]).
func watchCodex(ctx context.Context, a *appServer, thread string, said int, left func(context.Context) (*int, error),
	src *holdSource, pace pacing) {

	var look, failed time.Duration
	for {
		work, err := codexWork(ctx, a, thread)
		var pause time.Duration
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, errGone):
			src.fail(fmt.Errorf("%w: %w", errHoldSourceGone, err))
			return
		case err != nil:
			failed = next(failed, pace.backoffFirst, pace.backoffMost)
			pause = failed
		default:
			failed, look = 0, next(look, pace.waitFirst, pace.waitMost)
			pause = look
			src.set((&holdReport{Work: work, Said: said}).spent(ctx, left))
		}
		t := time.NewTimer(pause)
		select {
		case <-t.C:
		case <-a.gone():
			t.Stop()
			src.fail(fmt.Errorf("%w: %w", errHoldSourceGone, errGone))
			return
		case <-ctx.Done():
			t.Stop()
			return
		}
	}
}

// openHoldSession joins the app-server on conn with its experimental API, which
// alone lists a thread's background commands (0.171.0, measured).
func openHoldSession(ctx context.Context, conn net.Conn, pace pacing) (*appServer, error) {
	return openAppSession(ctx, conn, "", pace, events{}, skillSet{}, map[string]any{"experimentalApi": true})
}

// codexWork is what still runs of the run on thread, by id: each sub-agent thread
// still active, and the commands a thread not at work left running. A working
// sub-agent's are its own, and one unloaded has none left (0.180.0's source).
func codexWork(ctx context.Context, a *appServer, thread string) ([]heldWork, error) {
	threads, err := runThreads(ctx, a, thread)
	if err != nil {
		return nil, err
	}
	idle := []string{thread}
	work := []heldWork{}
	for _, id := range slices.Sorted(maps.Keys(threads)) {
		switch t := threads[id]; {
		case t.active():
			work = append(work, heldWork{ID: t.name(id), Kind: "subagent", Name: holdName(t.called())})
		case !t.unloaded():
			idle = append(idle, id)
		}
	}
	for _, id := range idle {
		shells, lerr := backgroundTerminals(ctx, a, id)
		if lerr != nil {
			return nil, lerr
		}
		work = append(work, shells...)
	}
	return work, nil
}

// codexStepsLeft is what the run on thread has left under its cap, -limit:
// read as a report at rest goes out, and at each look while a sub-agent works
// ([holdReport.spent]), since it reads the run's rollouts. THE SAME COUNT THE
// SCRIPT STOPS ITS TURNS BY: the run's steps, or the turns, each at least one
// step, where that is more.
func codexStepsLeft(ctx context.Context, a *appServer, thread string, f flags) (*int, error) {
	s, err := readRun(ctx, a, thread, f, false, defaultPacing)
	if err != nil {
		return nil, err
	}
	return new(max(f.limit-max(s.steps(), f.turns), 0)), nil
}

// backgroundTerminals is the commands thread left running, page by page.
func backgroundTerminals(ctx context.Context, a *appServer, thread string) ([]heldWork, error) {
	var shells []heldWork
	params := map[string]any{"threadId": thread}
	for {
		raw, err := a.call(ctx, "thread/backgroundTerminals/list", params)
		if err != nil {
			return nil, fmt.Errorf("listing what thread %s left running: %w", thread, err)
		}
		var page struct {
			Data []struct {
				Item    string `json:"itemId"`
				Command string `json:"command"`
			} `json:"data"`
			NextCursor string `json:"nextCursor"`
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("reading what thread %s left running: %w", thread, err)
		}
		for _, t := range page.Data {
			shells = append(shells, heldWork{ID: t.Item, Kind: "shell", Name: holdName(t.Command)})
		}
		if page.NextCursor == "" {
			return shells, nil
		}
		params["cursor"] = page.NextCursor
	}
}
