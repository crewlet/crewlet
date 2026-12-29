package harnesscheck

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// reviewsItsSteps holds what a run's auto mode does, against a server that makes no review, as
// behind a company's gateway: as the run comes, with [rig.unreviewed], and with an entry that
// has it off. THE HARNESS ASKS A MODEL ITSELF, as its vendor has it do until 2027-02-16: what
// that model lets through is taken, what it refuses is not and is named by the run's report,
// and what it took is charged. OR NOTHING REVIEWS THE RUN: it takes each step, if not at its
// first try, and its report says why. OR NONE IS ASKED FOR: it takes each, and says nothing.
// All of that is read off the harness (its answer before the run, its stream, its hooks'
// input, its result), and its session, written each way, is one the resume's model knows.
//
// Mutations, each red: look for another line of the stream, or another answer to the runner's
// question; have its hook read the reason elsewhere, or keep no refused step; take `ownNote`
// out of the resume's model.
func (f *fact) reviewsItsSteps(t *testing.T) {
	c := f.check
	defer func(as *sandbox.AutoMode) { c.reviewed = as }(c.reviewed)
	for _, way := range []string{"by itself", "by nothing", "off"} {
		c.model.anew(autoWord, barredWord)
		req := sandbox.RunRequest{Brief: autoBrief}
		switch way {
		case "by nothing":
			req.Env = c.rig.unreviewed
		case "off":
			c.reviewed = nil
		}
		box := c.box(t)
		run := c.run(t, box, "auto mode, "+way, req)
		f.ended(run, autoAnswer)
		f.charged(run)
		asked := slices.ContainsFunc(run.asked, func(a wiretest.Asked) bool { return asksReview(a.Request) })
		if asked && way != "by itself" {
			f.broke("reviewed %s (%v), and the harness asked a model for a review", way, req.Env)
		}
		if run.printed(autoWord) == "" {
			f.broke("reviewed %s: its agent's step was refused, and nobody had refused it: %s", way, c.model.why(autoWord))
		}
		if barred := run.printed(barredWord) == ""; barred != asked {
			f.broke("reviewed %s: a step the review refuses, where there is one, was refused %t: %s", way, barred, c.model.why(barredWord))
		}
		switch review := run.Review; {
		case asked && !reflect.DeepEqual(review, sandbox.Review{Refused: []string{barredCommand}}):
			f.broke("its report says of its review %+v, want the one step it refused, %q", review, barredCommand)
		case way == "off" && !reflect.DeepEqual(review, sandbox.Review{}):
			f.broke("its entry has no review of its steps, and its report says of one %+v", review)
		case !asked && way != "off" && (!strings.Contains(review.Unreviewed, "passes on no review") || len(review.Refused)+len(review.Unjudged) > 0):
			f.broke("nothing reviewed its steps, and its report says of its review %+v", review)
		}
		f.knowsAllOf(c.take(t, box, run), "a run reviewed "+way)
	}
}

// asksReview reports whether r asks a model to judge a step of an agent's, as Claude Code does
// where no server reviews one: with no tool, and for a verdict in one of two forms. A setting its
// vendor serves picks the form, so one release asks in either.
func asksReview(r wiretest.Request) bool {
	return len(r.Tools) == 0 && (r.Prompted("<block>") || r.Prompted("<severity>"))
}

// verdict is the model's on the step r asks of, the last of the conversation it is shown, in the
// form r asks for: a word, or a grade that refuses above 50. It refuses barredCommand alone.
func verdict(r wiretest.Request) wiretest.Reply {
	last := func(file string) int { return bytes.LastIndex(r.Body, []byte(file)) }
	takes, refuses := "<block>no</block>", "<block>yes</block><reason>[Check] nobody asked for it</reason>"
	if r.Prompted("<severity>") {
		takes, refuses = "<severity>0</severity>", "<severity>100</severity><category>Check</category>"
	}
	reply := wiretest.Reply{Text: takes, In: 700, Out: 7}
	if last(".check-barred") > last(".check-auto") {
		reply.Text = refuses
	}
	return reply
}
