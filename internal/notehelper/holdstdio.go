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
// run whose plugin lives as long as its harness's server, OpenCode's
// (internal/sandbox/executor's opencode_over.js). It reports what the plugin
// says runs, for as long as the run goes on, and the plugin acts on each word.
//
// THE LINES, one JSON object each. In, from the plugin:
//
//   - {"report": R} says R is what the run is doing now: the hold route's report
//     (work, said, requests_left, working), its `tells` and `deaf` the flags';
//     {"report": null} that there is nothing to ask.
//   - {"given": B} answers the last `say`: true where its note was put in front
//     of the agent, false where it could not be, and is asked again.
//
// Out, to the plugin: {"do":"say","say":S,"said":N}, a note to give, answered
// with one `given`; and {"do":"end","why":W}, the run's end (W empty for a token
// the engine no longer knows), after which it exits 0. It exits 0 too once its
// input ends: the plugin is gone. A line it cannot read is said on stderr and
// left.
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
	src, given := newHoldSource(), make(chan bool)
	go func() {
		readHoldLines(ctx, stdin, src, given, stderr)
		cancel()
	}()
	out := json.NewEncoder(stdout)
	give := func(word holdWord) bool {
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

// readHoldLines reads the plugin's lines ([runHoldStdio]) until its input ends.
func readHoldLines(ctx context.Context, in io.Reader, src *holdSource, given chan<- bool, stderr io.Writer) {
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
		switch {
		case reported && !acked:
			var r *holdReport
			if err := json.Unmarshal(report, &r); err != nil {
				fmt.Fprintf(stderr, "notehelper: hold-stdio: a report it cannot read, left: %v\n", err)
				continue
			}
			if r != nil && r.Work == nil {
				r.Work = []heldWork{}
			}
			src.set(r)
		case acked && !reported:
			var ok bool
			if err := json.Unmarshal(ack, &ok); err != nil {
				fmt.Fprintf(stderr, "notehelper: hold-stdio: a `given` that is no boolean, left: %v\n", err)
				continue
			}
			select {
			case given <- ok:
			case <-ctx.Done():
				return
			}
		default:
			fmt.Fprintln(stderr, "notehelper: hold-stdio: a line holding neither `report` nor `given` alone, left")
		}
	}
	if err := lines.Err(); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(stderr, "notehelper: hold-stdio: reading the plugin's lines: %v\n", err)
	}
}
