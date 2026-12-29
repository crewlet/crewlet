package notify_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
)

// A VENDOR'S NOTICE SAYS WHOSE WORDS THE AGENT THAT CAUSED IT WAS AT WORK WITH (ADR-0109), as the engine
// answers it for that agent at the instant the app gives: an outsider's, none, or that it can't be told,
// which a service with nobody to ask says too. Nobody is asked of a person's notice, or of one that the
// engine's own surface sends, whose writer says it. A notice of what an agent's own act came to starts as its
// own work where nothing says.
//
// Mutations, each red: ask of the seat that is woken; ask at the instant the notice arrives; leave a notice
// unsaid where it can't be told, or an agent's own act untold.
func TestAVendorsNoticeSaysWhoseWordsItsAgentWorkedWith(t *testing.T) {
	t.Parallel()
	const theirs = "email:7d9f3b52-1111-4222-8333-444455556666"
	wrote := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	cto := func(words string) *types.WorkingFor { return types.WithWords(nil, "backend-engineer", words) }
	for name, tc := range map[string]struct {
		sender, to, event string
		answer            string
		noOne             bool
		writer            *types.NotificationWriter
		want              *types.WorkingFor
		asked             string
	}{
		"at work with an outsider's words":    {answer: theirs, want: cto(theirs), asked: "backend-engineer"},
		"at clean work":                       {asked: "backend-engineer"},
		"where it can't be told":              {answer: types.WordsUntold, want: cto(types.WordsUntold), asked: "backend-engineer"},
		"with nobody to ask":                  {noOne: true, want: cto(types.WordsUntold)},
		"a person's":                          {sender: "acct-dana", answer: theirs},
		"somebody's the company doesn't know": {sender: "acct-tom", answer: theirs},
		"the engine's own surface":            {answer: theirs, writer: notify.FirstPartyWriter(iam.ActorAgent, "backend-engineer", nil, nil)},
		"its own act, at such work": {to: "backend-engineer", event: "pipeline_failed", answer: theirs, want: cto(theirs),
			asked: "backend-engineer"},
		"its own act, untold": {to: "backend-engineer", event: "pipeline_failed", answer: types.WordsUntold, asked: "backend-engineer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := ""
			h := newService(t, func(o *notify.Options, _ *harness) {
				if !tc.noOne {
					o.WordsAt = func(_ context.Context, handle string, at time.Time) string {
						if !at.Equal(wrote) {
							t.Errorf("the engine is asked for %s, want the instant the app gives, %s", at, wrote)
						}
						asked = handle
						return tc.answer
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
			if tc.sender == "" {
				tc.sender = "acct-cto"
			}
			r := to(notify.Recipient{Handle: tc.to}, "Write to Tom.")
			r.Sender, r.Writer, r.WakeAt = tc.sender, tc.writer, wrote
			if tc.event != "" {
				r.EventType = tc.event
			}
			r.Metadata[notify.ActorField] = tc.sender
			h.parser.out = []notify.Routed{r}
			h.svc.Handle(t.Context(), delivery("tracker"))
			woken := h.inbox(t, tc.to)
			if len(woken) != 1 {
				t.Fatalf("%s is woken %d times, want once", tc.to, len(woken))
			}
			n, _ := events.DataAs[*types.ExternalNotification](woken[0])
			if notify.WorkingForKey(n.SentFor) != notify.WorkingForKey(tc.want) || (n.SentFor == nil) != (tc.want == nil) {
				t.Errorf("the notice came with the work %+v, want %+v", n.SentFor, tc.want)
			}
			if asked != tc.asked {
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
	// An app's notice names who wrote by an actor of its own, or by its sender alone.
	for name, actor := range map[string]string{"an actor": "acct-cto", "a sender": ""} {
		key := func(w *types.WorkingFor) string {
			n := note("acct-cto", "Write to Tom.", "comment")
			n.SentFor, n.Metadata = w, map[string]string{notify.ActorField: actor}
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
