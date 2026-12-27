package queuetest

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"runtime/pprof"
	"strings"
	"testing"
)

// caseLabel is the profiler label a case's goroutines carry ([labelCase]).
const caseLabel = "crewlet.queuetest.case"

// labelCase labels the calling goroutine with the case t is, and so every
// goroutine started from it: the consume loops its backend starts, for one.
func labelCase(ctx context.Context, t *testing.T) {
	pprof.SetGoroutineLabels(pprof.WithLabels(ctx, pprof.Labels(caseLabel, t.Name())))
}

// standing is where the goroutines of the case t is stand now, one line for
// each stack, innermost call first, and the engine's own calls alone. The
// goroutine that asks is left out.
//
// FOR A WAIT THAT FAILED, whose question is which step the backend stopped at.
// Its log cannot say: go test files a line logged beside parallel cases under
// whichever of them printed last, so a line missing from a failed case's output
// is no sign that it was not logged (crewlet/crewlet#3313).
func standing(t *testing.T) string {
	t.Helper()
	var profile bytes.Buffer
	// LEVEL 1, the one that prints each goroutine's labels beside its stack.
	if err := pprof.Lookup("goroutine").WriteTo(&profile, 1); err != nil {
		return fmt.Sprintf("the goroutine profile could not be read: %v", err)
	}
	labelled := fmt.Sprintf("%q:%q", caseLabel, t.Name())
	var out []string
	for _, stack := range strings.Split(profile.String(), "\n\n") {
		if !strings.Contains(stack, labelled) || strings.Contains(stack, "queuetest.standing+") {
			continue
		}
		if calls := engineCalls(stack); len(calls) > 0 {
			count, _, _ := strings.Cut(stack, " @")
			out = append(out, fmt.Sprintf("%s at %s", strings.TrimSpace(count), strings.Join(calls, " < ")))
		}
	}
	if len(out) == 0 {
		return "none of this case's goroutines is in the engine's code"
	}
	return strings.Join(out, "\n\t")
}

// engineCalls is the calls of a profiled stack that are this module's, each as
// its function and its line.
func engineCalls(stack string) []string {
	const module = "github.com/crewlet/crewlet/internal/"
	var calls []string
	for _, line := range strings.Split(stack, "\n") {
		// "#", the counter, the function with its offset, the file and line.
		frame := strings.Fields(line)
		if len(frame) != 4 || !strings.HasPrefix(frame[2], module) {
			continue
		}
		call, _, _ := strings.Cut(strings.TrimPrefix(frame[2], module), "+")
		calls = append(calls, fmt.Sprintf("%s (%s)", call, path.Base(frame[3])))
	}
	return calls
}
