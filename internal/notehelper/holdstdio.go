package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// runHoldStdio is -adapter hold-stdio: the hold client ([holder.hold]) for a
// run whose plugin lives as long as its harness's server (OpenCode's
// opencode_over.js), one JSON object a line. In, from the plugin:
// {"report": R}, what the run does now (the hold route's report, its `tells`
// and `deaf` the flags'), R null for nothing to ask; {"given": B}, whether the
// last note was handed to the session (false: it is asked again); and
// {"delivered": N}, note N put in front of the agent, kept in the record of
// tries at once ([holder.delivered]). Out:
// {"do":"say","say":S,"said":N}, answered with one `given`, and
// {"do":"end","why":W} (W empty for a token the engine no longer knows), after
// which it exits 0, as it does once its input ends. A line it cannot read is
// said on stderr and left.
func runHoldStdio(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	getenv func(string) string) int {
	if f.holdEnv == "" || f.tries == "" {
		fmt.Fprintln(stderr, "notehelper: hold-stdio takes -hold-env, the variable holding the hold route, and "+
			"-tries, the file keeping its tries")
		return exitUsage
	}
	h, err := newHolder(holdConfig{route: getenv(f.holdEnv), tries: f.tries, tells: f.tells, deaf: f.deaf,
		name: "hold-stdio"}, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: hold-stdio: %v\n", err)
		return exitUsage
	}
	return holdStdio(ctx, h, stdin, stdout, stderr)
}

// holdStdio is hold-stdio's run on h ([runHoldStdio]).
func holdStdio(ctx context.Context, h *holder, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// given holds one answer: the plugin answers each note once, and one it
	// answers that nobody awaits is dropped ([readHoldLines]), not left blocking.
	src, given := newHoldSource(), make(chan bool, 1)
	go func() {
		readHoldLines(stdin, src, given, h.delivered, stderr)
		cancel()
	}()
	out := json.NewEncoder(stdout)
	give := func(word holdWord) bool {
		select {
		case <-given: // an answer to no note of this one
		default:
		}
		if out.Encode(word) != nil {
			cancel()
			return false
		}
		select {
		case ok := <-given:
			return ok
		case <-ctx.Done():
			return false
		}
	}
	word, err := h.hold(ctx, src, false, give)
	if err != nil {
		return exitDone // its input ended, or a signal
	}
	if err := out.Encode(word); err != nil {
		fmt.Fprintf(stderr, "notehelper: hold-stdio: telling the run it ends: %v\n", err)
		return exitError
	}
	return exitDone
}

// holdLineBytes bounds a line read: a report the route takes whole, and its
// framing.
const holdLineBytes = holdAnswerBytes + 1024

// readHoldLines reads the plugin's lines ([runHoldStdio]) until its input ends,
// its one way to stop: no context unblocks a read, and hold-stdio's return ends
// the helper's process, its input with it.
func readHoldLines(in io.Reader, src *holdSource, given chan<- bool, delivered func(int), stderr io.Writer) {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 0, 64<<10), holdLineBytes)
	for lines.Scan() {
		var line map[string]json.RawMessage
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			fmt.Fprintf(stderr, "notehelper: hold-stdio: a line that is no JSON object, left: %v\n", err)
			continue
		}
		report, reported := line["report"]
		ack, acked := line["given"]
		note, noted := line["delivered"]
		switch {
		case noted && len(line) == 1:
			var n int
			if err := json.Unmarshal(note, &n); err != nil || n < 1 {
				fmt.Fprintf(stderr, "notehelper: hold-stdio: a `delivered` that is no note's number, left: %s\n", note)
				continue
			}
			delivered(n)
		case reported && !acked && !noted:
			var r *holdReport
			if err := json.Unmarshal(report, &r); err != nil {
				fmt.Fprintf(stderr, "notehelper: hold-stdio: a report it cannot read, left: %v\n", err)
				continue
			}
			if r != nil {
				if r.Work == nil {
					r.Work = []heldWork{}
				}
				for i := range r.Work {
					r.Work[i].Name = holdName(r.Work[i].Name)
				}
			}
			src.set(r)
		case acked && !reported && !noted:
			var ok bool
			if err := json.Unmarshal(ack, &ok); err != nil {
				fmt.Fprintf(stderr, "notehelper: hold-stdio: a `given` that is no boolean, left: %v\n", err)
				continue
			}
			select {
			case given <- ok:
			default:
				fmt.Fprintln(stderr, "notehelper: hold-stdio: a `given` no note awaits, left")
			}
		default:
			fmt.Fprintln(stderr, "notehelper: hold-stdio: a line holding none of `report`, `given` and `delivered` alone, left")
		}
	}
	if err := lines.Err(); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(stderr, "notehelper: hold-stdio: reading the plugin's lines: %v\n", err)
	}
}
