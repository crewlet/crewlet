package emaildomain_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
)

// WHAT IS OVER IS FOUND BY ITS AGE, and what an agent left behind by its handle:
// its numbers too, or the next one of that name begins with a budget that is used up. NOBODY
// ASKS FOR THE COMPANY'S KEYS FOR IT: these questions are asked each hour, and of each agent that
// goes, in a company that never had an email, which has none to find.
//
// Mutation: read what is over newest first, leave the numbers out of Log.Agents, or ask one of
// these questions with Log.read.
func TestWhatIsOverIsFoundWithoutAKey(t *testing.T) {
	t.Parallel()
	now := monday
	n := newNode(t, broker(t), "node-a", &memFiles{}, func() book.Limits { return limitsAt(now) })
	keys := func(context.Context) (*emaildomain.Keys, error) {
		t.Error("it asks for the company's keys")
		return nil, errors.New("there are none")
	}
	log, err := emaildomain.NewLog(emaildomain.Options{Publisher: n.publisher, Reader: n.reader, Keys: keys, MakeKeys: keys,
		Clock:  func(context.Context) (time.Time, error) { return now, nil },
		Limits: func(context.Context) (book.Limits, error) { return limitsAt(now), nil },
		Room:   func(context.Context) (int64, error) { return 1 << 30, nil }})
	if err != nil {
		t.Fatal(err)
	}
	over := func(what string, before time.Time, most int, unreached bool, want ...uuid.UUID) {
		t.Helper()
		if got, err := log.Over(t.Context(), before, most, unreached); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v; want %v", what, got, err, want)
		}
	}
	agents := func(when string, want ...string) {
		t.Helper()
		if got, err := log.Agents(t.Context()); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s the book knows of the agents %q, %v; want %q", when, got, err, want)
		}
	}
	over("in an empty book", now.Add(time.Hour), 9, false)
	agents("without an email")

	first := n.accepted(t, 1)
	now = now.Add(time.Hour)
	d := answer(first)
	draftSize := d.Body.Size()
	draft, err := n.Write(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Claim(t.Context(), email.Message{ID: draft.ID, State: email.StateChecking}, "check"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second) // so that the sentence in its place is younger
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
	if len(stopped) != 1 || !emaildomain.Unreached(stopped[0].Message) {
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
	over("before the first came", monday, 9, false)
	over("a minute later", monday.Add(time.Minute), 9, false, first)
	over("at the end", end, 9, false, all...)
	over("the two oldest", end, 2, false, all[:2]...)
	over("those that reached nobody", end, 9, true, draft.ID)
	over("those before the stopped one", monday.Add(time.Minute), 9, true)
	agents("with three emails", "maya")
	size := func(a email.Arrival) int64 { return a.Size + int64(len(a.Copy)) }
	if s, err := log.Space(t.Context()); err != nil || s.Used[book.ShareAll] <= size(stranger) ||
		s.Used[book.ShareOutsiders] != size(stranger) || s.Used[book.ShareNew] != size(stranger) ||
		s.Largest != max(size(arrival(t, 1)), size(stranger), draftSize) || s.LargestOf != "maya" {
		t.Errorf("of their files it says %+v, %v", s, err)
	}

	if _, err := n.Delete(t.Context(), email.Filter{Before: end.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	over("after everything was erased", end, 9, false)
	agents("with its numbers alone", "maya")
	if s, err := log.Space(t.Context()); err != nil || s.Used[book.ShareAll] != 0 || s.Used[book.ShareOutsiders] != 0 ||
		s.Used[book.ShareNew] != 0 || s.Largest != 0 || s.LargestOf != "" {
		t.Errorf("of no files it says %+v, %v", s, err)
	}
	if _, err := n.Delete(t.Context(), email.Filter{Agent: "maya"}); err != nil {
		t.Fatal(err)
	}
	agents("once the agent has gone")
}

// WHAT REACHED NOBODY GOES AFTER 37 DAYS, and everything else after a year. Somebody has said it
// of every state and of every kind that an email may have, so a new one is red here. An automatic
// reply and a notice of failure are of the first sort, since a stranger causes a thousand a day at no
// cost. One that was brought again since it was found stays: it came only now.
//
// Mutation: leave a state or a kind out of what Log.Over asks for, or give it to it; have each
// question of Log.Over find as many as all of them may; or leave the date, the state or the kind out
// of Log.Purge.
func TestWhatReachedNobodyGoesSooner(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	states := map[email.State]bool{ // whether one that stands so has reached nobody
		email.StateRefused: true, email.StateChecked: true, email.StateHeld: true, email.StateStopped: true, email.StateDropped: true,
		email.StateAccepted: false, email.StateHanded: false, email.StateAnswered: false, email.StateClosed: false,
		email.StateChecking: false, email.StateRewrite: false, email.StateWaiting: false, email.StateDelivered: false,
		email.StateUndelivered: false, email.StateUnsure: false,
	}
	kinds := map[email.Kind]bool{ // and one of this kind that nobody has to look at again
		email.KindAutomatic: true, email.KindReturned: true,
		email.KindMail: false, email.KindAnswer: false, email.KindSentence: false, email.KindFirst: false, email.KindColleague: false,
	}
	stands := map[uuid.UUID]string{}
	var all, nobody []uuid.UUID
	var rows []book.Row
	if err := n.Decide(t.Context(), nil, func(v book.View, _ book.Limits) (book.Change, error) {
		clear(stands)
		all, nobody, rows = nil, nil, nil
		add := func(state email.State, kind email.Kind, goes, said bool) {
			r := letter(t, v.Key)
			r.State, r.Kind, r.At = state, kind, monday.Add(time.Duration(len(rows))*time.Second)
			rows, all, stands[r.ID] = append(rows, r), append(all, r.ID), fmt.Sprintf("%s, %s", kind, state)
			if goes {
				nobody = append(nobody, r.ID)
			}
			if !said {
				t.Errorf("nobody has said how long one is kept that is %s", stands[r.ID])
			}
		}
		for _, state := range email.States {
			goes, said := states[state]
			add(state, email.KindMail, goes, said)
		}
		for _, kind := range email.Kinds {
			goes, said := kinds[kind]
			add(email.StateClosed, kind, goes, said)
		}
		return book.Change{Rows: rows}, nil
	}); err != nil {
		t.Fatal(err)
	}
	over := func(before time.Time, most int, unreached bool) []uuid.UUID {
		t.Helper()
		ids, err := n.rows.Over(t.Context(), before, most, unreached)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	later := monday.Add(time.Hour)
	found := over(later, 100, true)
	for _, id := range all {
		if got, want := slices.Contains(found, id), slices.Contains(nobody, id); got != want {
			t.Errorf("one that is %s goes after 37 days: %v, want %v", stands[id], got, want)
		}
	}
	if len(found) != len(nobody) || !slices.Equal(over(later, 100, false), all) || len(over(monday, 100, true)) != 0 {
		t.Errorf("found %d of the %d that reached nobody, %d of all %d, and %d from before", len(found), len(nobody),
			len(over(later, 100, false)), len(all), len(over(monday, 100, true)))
	}
	for most := range len(nobody) {
		if got := over(later, most, true); !slices.Equal(got, found[:most]) {
			t.Errorf("of the first %d there are %d", most, len(got))
		}
	}

	purge := func(id uuid.UUID, unreached, want bool) {
		t.Helper()
		if gone, err := n.rows.Purge(t.Context(), id, later, unreached); err != nil || gone != want || len(n.found(t, book.ColumnID, id.String())) == 0 != want {
			t.Errorf("one that is %s goes: %v, %v; want %v", stands[id], gone, err, want)
		}
	}
	for i, id := range all {
		switch reached := !slices.Contains(nobody, id); {
		case reached:
			purge(id, true, false)
			purge(id, false, true)
		case i%2 == 0:
			if err := n.move(t.Context(), id, func(r *book.Row) { r.At = later }); err != nil {
				t.Fatal(err)
			}
			purge(id, true, false)
		default:
			purge(id, true, true)
		}
	}
}

// WHOSE EMAILS THERE ARE IS SAID BY ROWS THAT HOLD THE WHOLE LOG. The engine deletes what an agent
// left behind once, a day after it has gone: an email that this server had not heard of then would
// stay, and be found by whoever has the address next.
//
// Mutation: read the rows as they stand in Log.Agents.
func TestARemovedAgentsEmailsAreAllFound(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	open := b.hold()
	b.barrier.Store(&open) // b's rows hear of the email once they are asked for the whole log
	a.accepted(t, 1)
	if agents, err := b.rows.Agents(t.Context()); err != nil || !slices.Equal(agents, []string{"maya"}) {
		t.Errorf("a server that was behind knows of the agents %q, %v; want maya", agents, err)
	}
}
