package emaildomain_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
)

// WHAT IS OVER IS FOUND BY ITS AGE AND ITS STATE, and what an agent left behind by its handle:
// its numbers too, or the next one of that name begins with a budget that is used up. NOBODY
// ASKS FOR THE COMPANY'S KEYS FOR IT, which would be made for it: these questions are asked
// each hour, and of each agent that goes, in a company that never had an email.
//
// Mutation: read what is over newest first or without its state, leave the numbers out of
// Log.Agents, or ask one of these questions with Log.read.
func TestWhatIsOverIsFoundWithoutAKey(t *testing.T) {
	t.Parallel()
	now := monday
	n := newNode(t, broker(t), "node-a", &memFiles{}, func() book.Limits { return limitsAt(now) })
	log, err := emaildomain.NewLog(emaildomain.Options{Publisher: n.publisher, Reader: n.reader,
		Limits: func(context.Context) (book.Limits, error) { return limitsAt(now), nil },
		Keys: func(context.Context) (*emaildomain.Keys, error) {
			t.Error("it asks for the company's keys")
			return nil, errors.New("there are none")
		}})
	if err != nil {
		t.Fatal(err)
	}
	over := func(what string, before time.Time, most int, states []email.State, want ...uuid.UUID) {
		t.Helper()
		if got, err := log.Over(t.Context(), before, most, states...); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v; want %v", what, got, err, want)
		}
	}
	agents := func(when string, want ...string) {
		t.Helper()
		if got, err := log.Agents(t.Context()); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s the book knows of the agents %q, %v; want %q", when, got, err, want)
		}
	}
	over("in an empty book", now.Add(time.Hour), 9, nil)
	agents("without an email")

	first := n.accepted(t, 1)
	now = now.Add(time.Hour)
	d := answer(first)
	draftSize := d.Body.Size()
	draft, err := n.Write(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Claim(t.Context(), draft.ID, "check"); err != nil {
		t.Fatal(err)
	}
	if err := n.End(t.Context(), draft.ID, "check", email.Outcome{Word: email.WordStop}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	stranger := arrival(t, 3)
	stranger.Writer = email.Party{Who: email.WhoOutsider, Address: address(t, theirAddress), Proof: "dkim"}
	third, err := n.Take(t.Context(), stranger)
	if err != nil || third.State != email.StateAccepted {
		t.Fatalf("take a stranger's: %+v, %v", third, err)
	}
	end := now.Add(time.Minute)

	stopped := n.found(t, book.ColumnID, draft.ID.String())
	if len(stopped) != 1 || !slices.Contains(emaildomain.Unreached, stopped[0].State) {
		t.Fatalf("the premise: the answer that was not let out stands %+v", stopped)
	}
	sentence := slices.DeleteFunc(n.found(t, book.ColumnThread, stopped[0].Thread.String()), func(r book.Row) bool {
		return r.ID == first || r.ID == draft.ID
	})
	all := []uuid.UUID{first, draft.ID}
	for _, r := range sentence { // which its writer gets in place of the answer
		all = append(all, r.ID)
	}
	all = append(all, third.ID)
	over("before the first came", monday, 9, nil)
	over("a minute later", monday.Add(time.Minute), 9, nil, first)
	over("at the end", end, 9, nil, all...)
	over("the two oldest", end, 2, nil, all[:2]...)
	over("those that reached nobody", end, 9, emaildomain.Unreached, draft.ID)
	over("those before the stopped one", monday.Add(time.Minute), 9, emaildomain.Unreached)
	over("one of several states", end, 1, []email.State{email.StateStopped, email.StateAccepted}, draft.ID)
	agents("with three emails", "maya")
	size := func(a email.Arrival) int64 { return a.Size + int64(len(a.Copy)) }
	if s, err := log.Space(t.Context()); err != nil || s.All <= s.New || s.New != size(stranger) ||
		s.Largest != max(size(arrival(t, 1)), size(stranger), draftSize) || s.LargestOf != "maya" {
		t.Errorf("of their files it says %+v, %v", s, err)
	}

	if _, err := n.Delete(t.Context(), email.Filter{Before: end.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	over("after everything was erased", end, 9, nil)
	agents("with its numbers alone", "maya")
	if s, err := log.Space(t.Context()); err != nil || s != (emaildomain.Space{}) {
		t.Errorf("of no files it says %+v, %v", s, err)
	}
	if _, err := n.Delete(t.Context(), email.Filter{Agent: "maya"}); err != nil {
		t.Fatal(err)
	}
	agents("once the agent has gone")
}
