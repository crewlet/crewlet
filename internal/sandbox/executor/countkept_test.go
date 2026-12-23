package executor_test

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// keptName is where the counter of [executor.WithKeptCounter]'s harness lies
// in the work directory.
const keptName = "test-count.json"

// keptLine is a counter's line as its writers write it, with nothing undecided.
func keptLine(requests string) string { return keptDoubt(requests, "0") }

// keptDoubt is a counter's line holding requests and undecided.
func keptDoubt(requests, undecided string) string {
	return `{"started":true,"requests":` + requests + `,"undecided":` + undecided + "}\n"
}

// A KEPT COUNTER IS READ WHOLE AND NEVER LOWERED: its writer rewrites it whole,
// so a rewrite the same size as the last is a new count, read from the file's
// start; a smaller count never lowers the reading; what the writer could not
// count is undecided, never lowered either; no file yet is no count and no
// doubt; and a file its writer would never write (cut, not started, not a
// count, no undecided, past the counter's size) holds a request undecided.
//
// Mutation: read on from the last read's end, take the latest count rather
// than the largest, drop the writer's undecided, read a cut or unstarted file
// as none, or take a file of any size, and a step goes red.
func TestAKeptCounterIsReadWholeAndNeverLowered(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.WithKeptCounter(executor.ClaudeCode{}, keptName))
	b := box(t, runner)
	at := paths(b).WorkDir() + "/" + keptName
	c := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 100}))
	for _, step := range []struct {
		name, file          string
		requests, undecided int
	}{
		{"no file yet", "", 0, 0},
		{"started at 3", keptLine("3"), 3, 0},
		{"rewritten the same size at 7", keptLine("7"), 7, 0},
		{"a smaller count", keptLine("2"), 7, 0},
		{"grown to 12", keptLine("12"), 12, 0},
		{"two its writer could not count", keptDoubt("12", "2"), 12, 2},
		{"cut short", `{"started":true,"requ`, 12, 2},
	} {
		if step.file != "" {
			b.Put(at, step.file)
		}
		got, err := c.Read(t.Context(), b)
		if err != nil || got.Requests != step.requests || got.Undecided != step.undecided {
			t.Fatalf("%s: read %+v (%v), want %d requests, %d undecided", step.name, got, err, step.requests,
				step.undecided)
		}
	}
	for name, file := range map[string]string{
		"not started":           `{"started":false,"requests":5}`,
		"no started":            `{"requests":5}`,
		"no count":              `{"started":true,"undecided":0}`,
		"no undecided":          `{"started":true,"requests":5}`,
		"a negative undecided":  keptDoubt("5", "-1"),
		"a negative count":      keptLine("-1"),
		"not a count":           keptLine(`"5"`),
		"past a counter's size": keptLine("5") + strings.Repeat(" ", 300),
	} {
		b := box(t, runner)
		b.Put(at, file)
		got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 100})).Read(t.Context(), b)
		if err != nil || got.Requests != 0 || got.Undecided != 1 {
			t.Errorf("%s: read %+v (%v), want no count and one request undecided", name, got, err)
		}
	}
}

// A RUN COUNTED OFF A KEPT COUNTER IS HELD TO THE LARGEST OF IT AND ITS STREAM,
// live and at its collection alike, each a lower bound; and a capped run whose
// counter never started had nothing counting what its stream cannot show, so
// live it holds a request undecided once its stream shows one, and collected
// it is never a success, saying why.
//
// Mutation: leave the counter out of the live count or the collection, sum
// rather than take the largest, or read a counter never started as a count,
// and a check goes red.
func TestARunCountedOffAKeptCounterIsHeldToTheLargest(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.WithKeptCounter(executor.ClaudeCode{}, keptName))
	for _, c := range []struct {
		name           string
		streamed, kept int
		want           int
	}{
		{"requests the stream never shows", 2, 5, 5},
		{"a counter behind the stream", 4, 1, 4},
	} {
		b := box(t, runner)
		p := paths(b)
		b.Put(p.WorkDir()+"/"+keptName, keptLine(strconv.Itoa(c.kept)))
		b.Put(executor.ClaudeCode{}.Output(p).Stdout, requestStreams[executor.ClaudeCodeName](c.streamed))
		if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{})).Read(t.Context(), b); err != nil || got.Requests != c.want {
			t.Errorf("%s: the live count reads %+v (%v), want %d", c.name, got, err, c.want)
		}
		b.Put(p.Findings(), "Outcome: succeeded")
		b.Put(p.ExitCode(), "0")
		for turnCap, past := range map[int]bool{c.want: false, c.want - 1: true} {
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
			if err != nil || res.TurnCapExceeded != past {
				t.Errorf("%s: collected under a cap of %d as exceeded %v (%v), want %v", c.name, turnCap,
					res.TurnCapExceeded, err, past)
			}
		}
	}

	b := box(t, runner)
	p := paths(b)
	b.Put(executor.ClaudeCode{}.Output(p).Stdout, requestStreams[executor.ClaudeCodeName](2))
	got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 2})).Read(t.Context(), b)
	if err != nil || got.Requests != 2 || got.Undecided == 0 || !got.PastCap(2) {
		t.Errorf("never started, live: %+v (%v); want its 2 requests with one undecided, past a cap of 2", got, err)
	}
	b.Put(p.Findings(), "Outcome: succeeded")
	b.Put(p.ExitCode(), "0")
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: 10}, queue.NewAnswerBudget(nil))
	if err != nil || res.Success || !strings.Contains(res.Error, "nothing counted its requests") {
		t.Errorf("never started, collected under a cap of 10: success %v, error %q (%v); want a failure saying "+
			"nothing counted its requests", res.Success, res.Error, err)
	}
}

// unopenedBox is a box that fails every open of the file at path.
type unopenedBox struct {
	homeBox
	path string
}

func (b unopenedBox) OpenRange(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	if p == b.path {
		return nil, 0, errors.New("the box did not answer")
	}
	return b.homeBox.OpenRange(ctx, p, off, n)
}

// A COUNTER THAT COULD NOT BE READ IS NOT ONE THAT NEVER STARTED: the read fails
// and its count is the stream's alone, so a run at its cap is not ended for a
// box that missed one answer, and one whose stream is past it is.
//
// Mutation: read a counter whose open failed as never started, or drop the
// stream's count for the error, and a check goes red.
func TestACounterThatCouldNotBeReadIsNotOneThatNeverStarted(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.WithKeptCounter(executor.ClaudeCode{}, keptName))
	b := box(t, runner)
	p := paths(b)
	at := p.WorkDir() + "/" + keptName
	b.Put(at, keptLine("2"))
	b.Put(executor.ClaudeCode{}.Output(p).Stdout, requestStreams[executor.ClaudeCodeName](2))
	got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 2})).Read(t.Context(), unopenedBox{asHomeBox(b), at})
	if err == nil || got.Requests != 2 || got.PastCap(2) || !got.PastCap(1) {
		t.Errorf("read %+v (%v); want an error with the stream's 2 requests, within a cap of 2 and past one of 1", got, err)
	}
}
