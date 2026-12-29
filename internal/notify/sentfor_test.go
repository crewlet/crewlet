package notify_test

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
)

// A VENDOR'S NOTICE SAYS WHOSE WORDS THE AGENT THAT CAUSED IT WAS AT WORK WITH (ADR-0109), as the engine answers it
// for that agent and the time in which it may have been written: an outsider's, none, or that it can't be told, which
// a service with nobody to ask says too. Nobody is asked of a person's notice, or of the engine's own surface's, whose
// writer says it. A notice of what an agent's own act came to asks of all it did until then, and starts as its own
// work where no run of that is left. WHO CAUSED IT IS ONE ID: the actor the app names, never the name beside it. ONE
// THAT NAMES NOBODY is the woken agent's own work with words that can't be told, a name without an account being
// nobody; an account that nobody here holds is a stranger's, which no carrier may say otherwise.
//
// A COMMENT WAS WRITTEN BY THE APP'S INSTANT, and so was what an agent's own act came to: any other event may have come
// after it, up to its arrival.
//
// Mutations, each red: ask of the seat that is woken; ask of a comment or an own act up to the notice's arrival, of a
// ticket up to the instant alone, by the two minutes before the arrival, or of a comment from the start; leave a notice
// unsaid where it can't be told, an own act's or one that names nobody, or an own act's untold where its run is gone;
// take a stranger's account for nobody; look up the sender alone, or beside an actor that is a person's or that nobody
// here holds.
func TestAVendorsNoticeSaysWhoseWordsItsAgentWorkedWith(t *testing.T) {
	t.Parallel()
	const theirs, late = "email:7d9f3b52-1111-4222-8333-444455556666", 76 * time.Hour
	wrote := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	arrived := wrote.Add(5 * time.Minute)
	cto := func(words string) *types.WorkingFor { return types.WithWords(nil, "backend-engineer", words) }
	nobodys := types.WithWords(nil, "engineering-lead", types.WordsUntold)
	for name, tc := range map[string]struct {
		// actor is the account the app says caused it, "-" for none, and calls the name it gives them, "-" for none.
		actor, calls, to, event string
		at                      time.Time // the app's instant, wrote where zero
		undated                 bool      // the app gives none
		ticket                  bool      // it is no comment
		answer                  string
		gone, noOne             bool
		writer                  *types.NotificationWriter
		want                    *types.WorkingFor
		asked                   []string
	}{
		"at work with an outsider's words":                    {answer: theirs, want: cto(theirs), asked: []string{"backend-engineer"}},
		"at clean work":                                       {asked: []string{"backend-engineer"}},
		"where it can't be told":                              {answer: types.WordsUntold, want: cto(types.WordsUntold), asked: []string{"backend-engineer"}},
		"with nobody to ask":                                  {noOne: true, want: cto(types.WordsUntold)},
		"under the name it has there":                         {calls: "The CTO", answer: theirs, want: cto(theirs), asked: []string{"backend-engineer"}},
		"where the app names no actor":                        {actor: "-", calls: "acct-cto", answer: theirs, want: cto(theirs), asked: []string{"backend-engineer"}},
		"a person's":                                          {actor: "acct-dana", answer: theirs},
		"somebody's the company doesn't know":                 {actor: "acct-tom", answer: theirs},
		"a person's who calls herself by the agent's account": {actor: "acct-dana", calls: "acct-cto", answer: theirs},
		"a stranger's who calls himself by it":                {actor: "acct-tom", calls: "acct-cto", answer: theirs},
		"the engine's own surface":                            {answer: theirs, writer: notify.FirstPartyWriter(iam.ActorAgent, "backend-engineer", nil, nil)},
		"its own act, at such work": {to: "backend-engineer", event: "pipeline_failed", answer: theirs, want: cto(theirs),
			asked: []string{"backend-engineer"}},
		"its own act, where it can't be told": {to: "backend-engineer", event: "pipeline_failed", answer: types.WordsUntold,
			want: cto(types.WordsUntold), asked: []string{"backend-engineer"}},
		"its own act, its run gone": {to: "backend-engineer", event: "pipeline_failed", answer: types.WordsUntold, gone: true,
			asked: []string{"backend-engineer"}},
		"with the run that wrote gone": {answer: types.WordsUntold, gone: true, want: cto(types.WordsUntold), asked: []string{"backend-engineer"}},
		"nobody's":                     {actor: "-", calls: "-", answer: types.WordsUntold, want: nobodys, asked: []string{""}},
		"nobody's, with nobody to ask": {actor: "-", calls: "-", noOne: true, want: nobodys},
		"nobody's, where nobody outside writes to the company": {actor: "-", calls: "-", asked: []string{""}},
		"the engine's own, by nobody":                          {actor: "-", calls: "-", answer: types.WordsUntold, writer: notify.FirstPartyWriter(iam.ActorSystem, "", nil, nil)},
		"where the app gives no instant":                       {undated: true, answer: theirs, want: cto(theirs), asked: []string{"backend-engineer"}},
		"from before the app delivers by itself":               {at: arrived.Add(-100 * time.Hour), answer: theirs, want: cto(theirs), asked: []string{"backend-engineer"}},
		"a ticket":                                             {ticket: true, answer: theirs, want: cto(theirs), asked: []string{"backend-engineer"}},
		"a ticket, dated by a change before":                   {ticket: true, at: arrived.Add(-100 * time.Hour), answer: theirs, want: cto(theirs), asked: []string{"backend-engineer"}},
		"a ticket, where the app gives no instant":             {ticket: true, undated: true, answer: theirs, want: cto(theirs), asked: []string{"backend-engineer"}},
		"its own act, where the app gives no instant": {to: "backend-engineer", event: "pipeline_failed", undated: true, answer: theirs,
			want: cto(theirs), asked: []string{"backend-engineer"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := cmp.Or(tc.at, wrote)
			since, until := at.Add(-2*time.Minute), at
			if tc.undated {
				at, since = time.Time{}, arrived.Add(-late-2*time.Minute)
			}
			if tc.undated || tc.ticket {
				until = arrived
			}
			if tc.event != "" {
				since = time.Time{}
			}
			var asked []string
			h := newService(t, func(o *notify.Options, _ *harness) {
				if !tc.noOne {
					o.WordsBetween = func(_ context.Context, handle string, from, to time.Time) (string, bool) {
						if !from.Equal(since) || !to.Equal(until) {
							t.Errorf("the engine is asked for %s to %s, want %s to %s", from, to, since, until)
						}
						asked = append(asked, handle)
						return tc.answer, !tc.gone
					}
				}
			})
			for account, seat := range map[string]string{"acct-lead": "engineering-lead", "acct-cto": "backend-engineer", "acct-dana": "dana-founder"} {
				if err := h.reg.Register("tracker", account, seat); err != nil {
					t.Fatal(err)
				}
			}
			if tc.to == "" {
				tc.to = "engineering-lead"
			}
			said := func(s string) string { return strings.TrimPrefix(s, "-") }
			actor := cmp.Or(tc.actor, "acct-cto")
			r := to(notify.Recipient{Handle: tc.to}, "Write to Tom.")
			r.Sender, r.Writer, r.Sequenced = said(cmp.Or(tc.calls, actor)), tc.writer, notify.Sequenced{At: at, Late: late}
			if tc.event != "" {
				r.EventType = tc.event
			} else if !tc.ticket {
				r.Comment = &types.NotificationComment{}
			}
			r.Metadata[notify.ActorField], r.Metadata[notify.ActorNameField] = said(actor), "The CTO"
			h.parser.out = []notify.Routed{r}
			ev := delivery("tracker")
			ev.Timestamp = arrived
			h.svc.Handle(t.Context(), ev)
			woken := h.inbox(t, tc.to)
			if len(woken) != 1 {
				t.Fatalf("%s is woken %d times, want once", tc.to, len(woken))
			}
			n, _ := events.DataAs[*types.ExternalNotification](woken[0])
			if notify.WorkingForKey(n.SentFor) != notify.WorkingForKey(tc.want) || (n.SentFor == nil) != (tc.want == nil) {
				t.Errorf("the notice came with the work %+v, want %+v", n.SentFor, tc.want)
			}
			if !slices.Equal(asked, tc.asked) {
				t.Errorf("the engine is asked of %q, want of %q", asked, tc.asked)
			}
		})
	}
}

// TWO NOTICES THAT ONE AGENT CAUSED AT TWO KINDS OF WORK ARE TWO TURNS (ADR-0109): one burst holds those of
// clean work, another those with an outsider's words, and a burst of these keeps whose they are, each of its
// messages too.
//
// Mutation: leave the work a notice came out of from its partition, or from a burst's messages.
func TestABurstHoldsOneKindOfWorkOfAnAgents(t *testing.T) {
	t.Parallel()
	with := types.WithWords(nil, "backend-engineer", "email:7d9f3b52-1111-4222-8333-444455556666")
	// An app's notice names who wrote by an actor of its own, by its sender alone, or not at all.
	for name, by := range map[string]struct{ sender, actor string }{"an actor": {"The CTO", "acct-cto"}, "a sender": {"acct-cto", ""}, "nobody": {}} {
		key := func(w *types.WorkingFor) string {
			n := note(by.sender, "Write to Tom.", "comment")
			n.SentFor, n.Metadata = w, map[string]string{notify.ActorField: by.actor}
			ev := events.New(n, events.NewTrace())
			ev.Payload = map[string]any{notify.PartitionField: "tracker:u-1"}
			return notify.KeyOf(ev)
		}
		if key(nil) == key(with) || key(with) != key(with.Clone()) {
			t.Errorf("by %s, clean work's notice is keyed %q and one with an outsider's words %q", name, key(nil), key(with))
		}
	}
	one := note("acct-cto", "Write to Tom.", "comment")
	one.SentFor = with
	merged, ok := notify.Coalesce(prompts(), []types.ExternalNotification{one, one}, at(0, 1))
	if !ok || len(merged.Messages) != 2 {
		t.Fatalf("two such notices are merged to %+v", merged)
	}
	for _, m := range merged.Messages {
		if notify.WorkingForKey(m.SentFor) != notify.WorkingForKey(with) {
			t.Errorf("a message of the burst came with the work %+v, want %+v", m.SentFor, with)
		}
	}
}

// A DELIVERY KEEPS WHOSE WORDS THE TITLE IS (ADR-0109): what a surface's parser says of it reaches the turn that the
// notice starts, which is told that the title is no order.
//
// Mutation: leave it off the event.
func TestADeliveryKeepsWhoseWordsItsTitleIs(t *testing.T) {
	t.Parallel()
	for _, theirs := range []bool{true, false} {
		h := newService(t, nil)
		r := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
		r.SubjectFromOutside = theirs
		h.parser.out = []notify.Routed{r}
		h.svc.Handle(t.Context(), delivery("tracker"))
		woken := h.inbox(t, "engineering-lead")
		if len(woken) != 1 {
			t.Fatalf("the seat is woken %d times, want once", len(woken))
		}
		if n, _ := events.DataAs[*types.ExternalNotification](woken[0]); n.SubjectFromOutside != theirs {
			t.Errorf("a title that is an outsider's: %v, is told as one: %v", theirs, n.SubjectFromOutside)
		}
	}
}
