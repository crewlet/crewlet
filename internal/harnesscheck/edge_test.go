package harnesscheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// edge is how a rig's harness is held to the point its box states: a session
// just short of it goes on whole, and one at it is compacted first. Every
// figure is the box's own of this run, so a release that moves its point and
// says so stays green, and one that moves it without saying so does not.
type edge struct {
	// slack is the most tokens its harness adds to a continued session of its own
	// estimating, where that is not to be known to the token: the first session
	// is then short of the point by it and the second at the point. 0 is a
	// harness that adds the brief at [sandbox.BoxPoint.Charge] and nothing more,
	// held to the token on both sides.
	slack int64
	// words is a harness that counts a session's text itself and no figure of its
	// provider's, so one is made long by its brief, and spread the most its counts
	// of two sessions alike differ by, which the second session is past the point.
	words  bool
	spread int64
	// env is what has its harness go by the point where its vendor's service says, by account,
	// which of two windows it goes by: the runs brought to the point are handed it.
	env map[string]string
	// grows is a harness that takes a session already past a window up by a larger one, so that
	// a point read too high shows only in one that comes near it within a run.
	grows bool
	// counts asks the box whether its harness goes by a count before a request,
	// "" where it does, else why nothing could be held here.
	counts func(ctx context.Context, box sandbox.Sandbox, env map[string]string, model string) string
}

// edgeOf holds the harness to point, the one the box of a session's
// continuation stated.
//
// A SESSION OF FIVE REQUESTS, since Claude Code left one of a single exchange
// whole past its point: that is the safe side, and holds nothing. One made long
// by its words is a single exchange, which Copilot compacts like any other.
//
// Mutation: read the point one token higher, or one lower, on a harness of no
// slack, or by its slack and spread on another, and one side goes red; have one that
// grows state its larger window alone, and the last does.
func (c *check) edgeOf(t *testing.T, point sandbox.BoxPoint) {
	c.fact(t, "edge", func(f *fact) {
		e := c.rig.edge
		switch {
		case e == nil && point.Mark != "":
			f.declined("%s", point.Why)
			return
		case e == nil:
			f.declined("the check makes no session of a length this harness counts")
			return
		case point.Mark != "":
			t.Log("the box stated no point, which `point` says")
			return
		case point.Never:
			f.broke("the box says its harness never compacts, which this set-up has it do")
			return
		}
		if e.counts != nil {
			box := c.box(t)
			if why := e.counts(t.Context(), box, c.env(box), c.rig.model); why != "" {
				f.broke("nothing holds its point: %s", why)
				return
			}
		}
		brief := point.Charge.Tokens(int64(len(goOnBrief)))
		room := point.Charge.Tokens(point.BoxBytes)
		at := point.Tokens - brief
		short := at - 1
		if e.slack > 0 {
			at, short = point.Tokens+e.spread, point.Tokens-e.slack
		}
		if e.slack > room {
			f.broke("its harness may add %d tokens of its own to a session, and the engine leaves %d for them (its "+
				"runner's BoxBytes)", e.slack, room)
		}

		under, ok := f.sized(short)
		if ok && !under.whole {
			f.broke("its box says it compacts at %d tokens, and it compacted a session of %d before a brief of %d",
				point.Tokens, short, brief)
			// THE HARMFUL SIDE: the longest session the engine still takes for whole.
			longest := short - (under.bound + brief + room - point.Tokens) - 1
			if last, ok := f.sized(longest); ok && !last.whole &&
				point.SendsWhole(last.taken.count, last.taken.anchor, goOnBrief) {
				f.broke("and it compacted one of %d, which the engine takes for whole: its run is told neither its task "+
					"nor what was done", longest)
			}
		}
		if over, ok := f.sized(at); ok {
			if over.whole {
				f.broke("its box says it compacts at %d tokens, and it sent a session of %d whole", point.Tokens, at)
			} else if point.SendsWhole(over.taken.count, over.taken.anchor, goOnBrief) {
				f.broke("it compacted a session of %d tokens, which the engine takes for whole: counted at %d at most",
					at, over.bound)
			}
		}
		if e.grows && f.compactsGrown(short) {
			f.broke("its box says it compacts at %d tokens, and it compacted a session that came to %d within its run: it goes "+
				"by a smaller window than its box says", point.Tokens, short)
		}
	})
}

// compactsGrown reports whether the harness compacts a session that comes to tokens
// in the middle of its run, before that run's next request.
func (f *fact) compactsGrown(tokens int64) bool {
	f.t.Helper()
	c := f.check
	c.model.sizeNext(tokens, false)
	run := c.run(f.t, c.box(f.t), fmt.Sprintf("a run that comes to %d", tokens),
		sandbox.RunRequest{Brief: fullBrief, Env: c.rig.atPoint()})
	if run.err != nil || !run.Success {
		f.broke("a run could not be brought to %d tokens: %v %.600s", tokens, run.err, run.Error)
		return false
	}
	return !run.lastOfAgents().Brought(firstStep)
}

// lastOfAgents is the last request of the run's agent, which offers its model
// tools, as one for a summary does not.
func (r ran) lastOfAgents() wiretest.Request {
	last := len(r.asked) - 1
	for last > 0 && len(r.asked[last].Request.Tools) == 0 {
		last--
	}
	return r.asked[last].Request
}

// sizedSession is a session of a known length and what its harness did as it
// continued it.
type sizedSession struct {
	taken takenSession
	// bound is the most the engine says the session may count for.
	bound int64
	whole bool
}

// sized makes a session its harness counts at tokens, and continues it in a
// second box. False where that could not be done, which it says.
func (f *fact) sized(tokens int64) (sizedSession, bool) {
	f.t.Helper()
	c := f.check
	filler := int64(0)
	if c.rig.edge.words {
		// What the harness counts beside the filler is what a session of none holds.
		bare, ok := f.sizedOnce(tokens, 0)
		if !ok {
			return sizedSession{}, false
		}
		filler = tokens - bare.bound
	}
	made, ok := f.sizedOnce(tokens, filler)
	if !ok {
		return made, false
	}
	second := c.box(f.t)
	run := c.run(f.t, second, fmt.Sprintf("continue at %d", tokens), sandbox.RunRequest{Brief: goOnBrief,
		FreshBrief: freshBrief, Resume: made.taken.archive.SessionID, Env: c.rig.atPoint(),
		Carried: &sandbox.CarriedSession{Archive: made.taken.archive, Body: bytes.NewReader(made.taken.body)}})
	// ONE REQUEST, HOLDING THE SESSION AND THE BRIEF, is a session sent whole; one
	// compacted first took another for its summary. A run that ends on the
	// stand-in's, which is no summary, has still asked for one.
	switch {
	case run.err != nil || !run.Continued || len(run.asked) == 0:
		f.broke("a session of %d tokens was not continued: %v %s", tokens, run.err, run.FellBack)
		return made, false
	case len(run.asked) > 1:
		return made, true
	case !run.Success || !run.held(sizedAnswer) || !run.held(goOnBrief):
		f.broke("a session of %d tokens was continued in one request that does not hold it: success %t, its answer %t, "+
			"the brief %t", tokens, run.Success, run.held(sizedAnswer), run.held(goOnBrief))
		return made, false
	}
	made.whole = true
	return made, true
}

// sizedOnce runs a session whose provider says its last request and reply took
// tokens, its brief filler words long, and takes it.
func (f *fact) sizedOnce(tokens, filler int64) (sizedSession, bool) {
	f.t.Helper()
	c := f.check
	c.model.sizeNext(tokens, c.rig.edge.words)
	box := c.box(f.t)
	run := c.run(f.t, box, fmt.Sprintf("a session of %d", tokens),
		sandbox.RunRequest{Brief: sizedBrief + strings.Repeat(sizedWord, int(max(0, filler))), Env: c.rig.atPoint()})
	if run.err != nil || !run.Success {
		f.broke("a session of %d tokens could not be made: %v %.600s", tokens, run.err, run.Error)
		return sizedSession{}, false
	}
	out := sizedSession{taken: c.take(f.t, box, run)}
	bound, ok := out.taken.count.Bound()
	if out.taken.err != nil || !ok {
		f.broke("a session of %d tokens could not be counted: %v %+v", tokens, out.taken.err, out.taken.count)
		return out, false
	}
	out.bound = bound
	return out, true
}

// claudeCounting is every word Claude Code's `autocompactSource` has for a
// window it compacts by before a request (read in 2.1.322's shipped code).
var claudeCounting = []string{"model-default", "unknown-model", "env", "settings", "clientdata", "experiment"}

// claudeCounts asks the box's Claude Code what the window it compacts by comes
// from. `auto` is one it goes by no count for: it compacts once its provider
// refuses the prompt, whatever point it states.
func claudeCounts(ctx context.Context, box sandbox.Sandbox, env map[string]string, model string) string {
	const ask = `{"type":"control_request","request_id":"usage","request":{"subtype":"get_context_usage"}}`
	said, err := box.Exec(ctx, sandbox.BoundedInBox(shellword.Login(`printf '%s\n' `+shellword.Quote(ask)+
		` | claude -p --input-format stream-json --output-format stream-json --verbose --no-session-persistence --tools ''`+
		` --model `+shellword.Quote(model)), runWait), sandbox.ExecOptions{Env: env})
	if err != nil {
		return "the box could not be asked what window it compacts by: " + err.Error()
	}
	for line := range strings.Lines(said.Stdout) {
		var answer struct {
			Response struct {
				Response struct {
					Source *string `json:"autocompactSource"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &answer) != nil || answer.Response.Response.Source == nil {
			continue
		}
		switch source := *answer.Response.Response.Source; {
		case source == "auto":
			return fmt.Sprintf("on %s it goes by no count (its autocompactSource is `auto`): it compacts once its provider "+
				"refuses the prompt", model)
		case !slices.Contains(claudeCounting, source):
			return fmt.Sprintf("its autocompactSource on %s is %.60q, which this check does not know", model, source)
		}
		return ""
	}
	return fmt.Sprintf("it no longer says what the window it compacts by comes from (autocompactSource): %.300q", tail([]byte(said.Stdout), 300))
}
