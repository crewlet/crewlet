package harnesscheck

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/redact"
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

// without records that this build reads none of the fact on this release:
// declined, and broken where it did on the releases before ([rig.edge]).
func (f *fact) without(format string, args ...any) {
	f.t.Helper()
	if f.check.rig.edge != nil {
		f.broke(format, args...)
		return
	}
	f.declined(format, args...)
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
	if r.SpendGapWhy == types.SpendWhyLostUnread {
		f.declined("%s", r.SpendGapWhy)
	} else if wrong := r.mischarged(); wrong != "" {
		f.broke("%s", wrong)
	}
}

// mischarged is how r's charge differs from what its model answered, "" where it does
// not. A REPLY ITS HARNESS DROPPED IS CHARGED NOWHERE, as r says: told of the repository
// it cloned while a reply is out, a harness may drop that one for the message
// (executor's kimi_driver.js), and whether one is out then is a race. So r is charged
// every reply but it, or every one where its request never reached the model. One dropped
// before it was answered is charged nowhere either, and r may say that it was.
func (r ran) mischarged() string {
	in, out, gone := 0, 0, false
	for _, a := range r.asked {
		if gone = gone || a.Gone; !a.Gone {
			in, out = in+a.Reply.In, out+a.Reply.Out
		}
	}
	allBut := func(a wiretest.Asked) bool {
		return r.InputTokens == in-a.Reply.In && r.OutputTokens == out-a.Reply.Out
	}
	dropped := r.SpendGapWhy == types.SpendWhyReplyDropped
	switch {
	case r.SpendGap != "" && !dropped && !gone:
		return fmt.Sprintf("the run's spend could not be read whole (%s, %s)", r.SpendGap, r.SpendGapWhy)
	case allBut(wiretest.Asked{}), dropped && slices.ContainsFunc(r.asked, allBut):
		return ""
	}
	return fmt.Sprintf("the run is charged %d tokens in and %d out, and its model answered %d requests of %d in and %d out",
		r.InputTokens, r.OutputTokens, len(r.asked), in, out)
}

// A RUN IS CHARGED EVERY REPLY OF ITS MODEL'S BUT ONE IT SAYS ITS HARNESS DROPPED: a
// charge short of a reply the run says nothing of, or of two, breaks the fact, and so
// does a spend it could not read for any other reason. A request left before its reply is
// charged nowhere, said or not.
//
// Mutations, each red: take a charge short of a reply whatever the run says of it; take
// any charge of a run that dropped one; refuse the drop; charge a request left; refuse a
// run that says it left one.
func TestARunIsChargedEveryReplyButOneItSaysItDropped(t *testing.T) {
	t.Parallel()
	all := []wiretest.Asked{{Reply: called(wiretest.Call{})}, {Reply: called(wiretest.Call{})}, {Reply: answered("")}}
	left := append(slices.Clone(all), wiretest.Asked{Reply: answered(""), Gone: true})
	for name, tc := range map[string]struct {
		in, out int
		gap     types.SpendGap
		why     types.SpendGapWhy
		asked   []wiretest.Asked
		held    bool
	}{
		"every reply":             {19000, 190, "", "", all, true},
		"short of one, unsaid":    {10000, 100, "", "", all, false},
		"one dropped":             {10000, 100, types.SpendCut, types.SpendWhyReplyDropped, all, true},
		"one dropped before sent": {19000, 190, types.SpendCut, types.SpendWhyReplyDropped, all, true},
		"two dropped":             {5000, 50, types.SpendCut, types.SpendWhyReplyDropped, all, false},
		"killed":                  {19000, 190, types.SpendCut, types.SpendWhyJobKilled, all, false},
		"one left, unsaid":        {19000, 190, "", "", left, true},
		"one left, said":          {19000, 190, types.SpendCut, types.SpendWhyInterrupted, left, true},
		"one left, charged":       {28000, 280, "", "", left, false},
	} {
		wrong := ran{asked: tc.asked, Result: sandbox.Result{InputTokens: tc.in, OutputTokens: tc.out,
			SpendGap: tc.gap, SpendGapWhy: tc.why}}.mischarged()
		if (wrong == "") != tc.held {
			t.Errorf("%s: a charge of %d in and %d out reads %q, want it held: %v", name, tc.in, tc.out, wrong, tc.held)
		}
	}
}

// takenBytes is how much of a session is quoted before each thing taken out of
// it: a field's name, and a few beside it.
const takenBytes = 80

// keptWhole holds r's session as kept to the one it packed: nothing taken out
// but the secrets r was handed, its key and its bridge's token, wherever its
// harness wrote one. Anything else is a field of the harness's own, read as a
// credential's by its name or shape, which the harness misses when it
// continues: its runner names it (executor's ownFields).
func (f *fact) keptWhole(r ran, s takenSession) {
	f.t.Helper()
	packed, kept := f.unpacked(s.packed), f.unpacked(s.body)
	lost := bytes.Count(kept, []byte(redact.Marker))
	for _, secret := range []string{key, path.Base(r.bridge.endpoint)} {
		lost -= bytes.Count(packed, []byte(secret))
	}
	if lost <= 0 {
		return
	}
	var taken []string
	for at := 0; ; at += len(redact.Marker) {
		i := bytes.Index(kept[at:], []byte(redact.Marker))
		if i < 0 {
			break
		}
		at += i
		if before := fmt.Sprintf("%q", kept[max(0, at-takenBytes):at]); !slices.Contains(taken, before) {
			taken = append(taken, before)
		}
	}
	f.broke("the session is kept without %d values its harness wrote that are none of the run's secrets. "+
		"What was taken out of it stood after:\n%s", lost, strings.Join(taken[:min(len(taken), 10)], "\n"))
}

// unpacked is a session's archive, its files one after another.
func (f *fact) unpacked(archive []byte) []byte {
	f.t.Helper()
	files, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		f.t.Fatalf("a session's archive: %v", err)
	}
	whole, err := io.ReadAll(files)
	if err != nil {
		f.t.Fatalf("a session's archive: %v", err)
	}
	return whole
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
	case !resumeRead && slices.Contains(shown.Restarted, take.Take):
		f.declined("the session shows its model read the note, and this build has not read how the release resumes one, " +
			"so a session continued is not known to hold it")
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
