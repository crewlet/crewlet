package harnesscheck

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// fact is one thing the harness is held to, as its subtest reads it.
type fact struct {
	t     *testing.T
	check *check
	name  string
}

// finding is one fact that is broken, or that this build declines.
type finding struct {
	fact, words string
	declined    bool
}

// fact reads the fact name in a subtest of its own.
func (c *check) fact(t *testing.T, name string, read func(*fact)) {
	t.Helper()
	t.Run(name, func(t *testing.T) { read(&fact{t: t, check: c, name: name}) })
}

// broke fails the fact, saying what the harness did.
func (f *fact) broke(format string, args ...any) {
	f.t.Helper()
	words := fmt.Sprintf(format, args...)
	f.check.add(finding{fact: f.name, words: words})
	f.t.Error(words)
}

// declined records that this build does not do it on this release.
func (f *fact) declined(format string, args ...any) {
	f.t.Helper()
	words := fmt.Sprintf(format, args...)
	f.check.add(finding{fact: f.name, words: words, declined: true})
	f.t.Logf("declined: %s", words)
}

// ended holds a run to have finished, its answer the model's last words.
func (f *fact) ended(r ran, answer string) {
	f.t.Helper()
	switch {
	case r.err != nil:
		f.broke("the run could not be made: %v", r.err)
	case !r.Success:
		f.broke("the run failed: %.600s", r.Error)
	case strings.TrimSpace(r.Text) != answer:
		f.broke("the run's answer reads %.300q, and its model's last words were %q", r.Text, answer)
	}
}

// charged holds what a run is charged to what its model answered it used.
func (f *fact) charged(r ran) {
	f.t.Helper()
	in, out := 0, 0
	for _, a := range r.asked {
		in, out = in+a.Reply.In, out+a.Reply.Out
	}
	switch {
	case r.SpendGapWhy == types.SpendWhyLostUnread:
		f.declined("%s", r.SpendGapWhy)
	case r.SpendGap != "":
		f.broke("the run's spend could not be read whole (%s, %s)", r.SpendGap, r.SpendGapWhy)
	case r.InputTokens != in || r.OutputTokens != out:
		f.broke("the run is charged %d tokens in and %d out, and its model answered %d requests of %d in and %d out",
			r.InputTokens, r.OutputTokens, len(r.asked), in, out)
	}
}

// confirmed holds the run's session to show that the note handed as take reached
// its model, which nothing said while it ran: the engine tells one it does not
// show again. resumeRead is whether this build read how the release resumes.
func (f *fact) confirmed(box sandbox.Sandbox, r ran, take sandbox.AskedTake, resumeRead bool) {
	f.t.Helper()
	shown := f.check.runner.ReadMainThread(f.t.Context(), box, sandbox.MainThreadAsk{Session: r.SessionID,
		Release: r.HarnessVersion, Takes: []sandbox.AskedTake{take}, Ended: true, Clock: checkClock}).Receipts
	switch why := cmp.Or(shown.Why, "it reads as never handed over"); {
	case slices.Contains(shown.Held, take.Take):
	case f.check.rig.receiptsByResume && !resumeRead:
		f.declined("a note the harness never said it read is told again: %s", why)
	default:
		f.broke("the note reached the model, and the run's session does not show it: %s", why)
	}
}

// limited holds a run whose every request was refused, its account spent, to end
// as the engine reads one: what sits its entry out, so the next launch takes
// another, where a failure it cannot place has each run after it asked again.
func (f *fact) limited(r ran) {
	f.t.Helper()
	kind, placed := f.check.provider.EndedKind(harness.RunEnd{Answer: r.Text, Error: r.Error, Failed: !r.Success,
		Event: r.Event, Limits: r.Limits, NoLimit: r.NoLimitExit})
	switch {
	case r.err != nil:
		f.broke("the run could not be made: %v", r.err)
	case r.Success:
		f.broke("a run whose account is spent ended as if it had finished: %.300q", r.Text)
	case !placed || kind != llm.KindRateLimit:
		f.broke("a run whose account is spent ended as if it were not: %.600s", r.Error)
	}
}

func (c *check) add(f finding) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.found = append(c.found, f)
}

// write writes what was found where the workflow reads it, and nothing where the
// check itself failed: no report is a check that could not tell. A line names the
// broken facts, for the workflow to tell a new finding by: the words below it
// hold the run's own paths and ids.
func (c *check) write(t *testing.T) {
	t.Helper()
	at := os.Getenv(reportVar)
	if at == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	broken := c.listed("broken", false)
	if t.Failed() && broken == "" {
		return
	}
	text := fmt.Sprintf("%s %s\n", c.name, c.release) + broken + c.listed("declined by this build", true)
	if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
		t.Errorf("writing the report: %v", err)
	}
}

// listed is the findings declined or not, under a line naming their facts; ""
// where there are none.
func (c *check) listed(heading string, declined bool) string {
	var facts []string
	var words strings.Builder
	for _, f := range c.found {
		if f.declined != declined {
			continue
		}
		if !slices.Contains(facts, f.fact) {
			facts = append(facts, f.fact)
		}
		fmt.Fprintf(&words, "- %s: %s\n", f.fact, strings.Join(strings.Fields(f.words), " "))
	}
	if len(facts) == 0 {
		return ""
	}
	return fmt.Sprintf("\n%s: %s\n%s", heading, strings.Join(facts, ", "), words.String())
}
