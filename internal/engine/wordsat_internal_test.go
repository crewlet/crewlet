package engine

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/jira"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT AN AGENT WRITES IN SOMEBODY ELSE'S APP STARTS WORK THAT SAYS WHOSE WORDS IT CAME WITH: the app names the
// agent and nobody it worked for, so the engine says it, by the runs the agent had as it wrote. A comment in Jira
// and a message in a module's chat alike come the whole way here, from the delivery to the turn. Written at work for
// an outsider, or with an outsider's words, swe's turn is cto's with those; written at work for a colleague it is
// cto's and nothing more, and may join that colleague's run. Where nothing says, the turn starts and says that.
//
// Mutations: take the runs of anybody but the writer, or none for clean work; take a run that began later for the
// one that wrote; or take the first run for the one.
func TestWhatAnAgentWritesInAVendorsAppSaysWhoseWordsItCameWith(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	now := time.Now().UTC()
	untold := types.WithWords(nil, "cto", types.WordsUntold)
	ran := func(turn string, began time.Time, whom *types.WorkingFor) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: turn, AgentHandle: "cto", AgentID: "cto-id", Harness: "claude-code",
			CreatedAt: began, WorkingFor: whom}
	}
	before := now.Add(-time.Hour)
	for app, wrote := range map[string]func(from string) (notify.Parser, notify.Prompt, []byte){
		jira.Backend: func(from string) (notify.Parser, notify.Prompt, []byte) {
			return jira.NewParser(jira.ParserOptions{}), jira.Prompt{}, payloadOf(t, map[string]any{
				"webhookEvent": "comment_created", "timestamp": now.UnixMilli(),
				"user": map[string]any{"accountId": "u-" + from},
				"issue": map[string]any{"id": "10001", "key": "ENG-42", "fields": map[string]any{
					"summary": "Forty rungs", "project": map[string]any{"key": "ENG"}}},
				"comment": map[string]any{"id": "7", "author": map[string]any{"accountId": "u-" + from},
					"body": map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "paragraph", "content": []any{
						map[string]any{"type": "mention", "attrs": map[string]any{"id": "u-swe", "text": "@SWE"}},
						map[string]any{"type": "text", "text": " Please order them from Tom."}}}}}}})
		},
		lounge: func(from string) (notify.Parser, notify.Prompt, []byte) {
			parser, prompt := loungeInbound(writtenChart(t))
			return parser, prompt, payloadOf(t, loungeMessage("1.1", "u-"+from, "Please order them from Tom."))
		},
	} {
		for name, tc := range map[string]struct {
			from   string // cto where empty
			runs   []sandbox.PendingRun
			unread bool
			want   *types.WorkingFor
		}{
			"at work for bob":            {runs: []sandbox.PendingRun{ran("t-1", before, bob)}, want: withWordsOf("cto", bob)},
			"at its own, with his words": {runs: []sandbox.PendingRun{ran("t-1", before, withWordsOf("cto", bob))}, want: withWordsOf("cto", bob)},
			"at a colleague's":           {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada"))}},
			"at a colleague's and his": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada")),
				ran("t-2", before, bob)}, want: withWordsOf("cto", bob)},
			"at his and mia's": {runs: []sandbox.PendingRun{ran("t-1", before, bob), ran("t-2", before, mia)}, want: untold},
			"with no run left": {want: untold},
			"before its run":   {runs: []sandbox.PendingRun{ran("t-1", now.Add(time.Hour), forSeat("ada"))}, want: untold},
			"where its runs can't be read": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada"))},
				unread: true, want: untold},
			"a person, beside it": {from: "ada", runs: []sandbox.PendingRun{ran("t-1", before, bob)}},
		} {
			t.Run(app+", "+name, func(t *testing.T) {
				t.Parallel()
				if tc.from == "" {
					tc.from = "cto"
				}
				o := writtenChart(t)
				reg := partyRegistry(o, nil)
				reg.SetAccounts(notify.Accounts{app: {"cto": {IDs: []string{"u-cto"}}, "swe": {IDs: []string{"u-swe"}}}})
				if err := reg.Register(app, "u-ada", "ada"); err != nil {
					t.Fatal(err)
				}
				var store sandbox.PendingStore = sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet)
				for _, run := range tc.runs {
					if _, err := store.BeginLaunch(t.Context(), run, sandbox.Fence{}); err != nil {
						t.Fatal(err)
					}
				}
				if tc.unread {
					store = unlistedRuns{store}
				}
				e := &Engine{}
				e.epoch.current.Store(&Company{Org: o, Config: &config.Company{Email: config.Email{Enabled: true}}})
				e.sandbox.Store(&sandboxRuntime{pending: store})
				parser, prompt, body := wrote(tc.from)
				turn := turnOn(t, o, reg, "swe", wakeBy(t, e, reg, parser, prompt, body, now))
				if !reflect.DeepEqual(turn.WorkingFor, tc.want) || turn.Requester != tc.from {
					t.Errorf("swe's turn works for %+v by %q, want %+v by %q", turn.WorkingFor, turn.Requester, tc.want, tc.from)
				}
				if got := mayJoinFor(whomOf(turn.WorkingFor), *forSeat("ada")); got != (tc.want == nil) {
					t.Errorf("it may join a run for ada: %v, want %v", got, tc.want == nil)
				}
			})
		}
	}
}

// wakeBy is the one wake that a vendor's delivery of body puts on swe's inbox at the instant at, routed by e's own
// notification service.
func wakeBy(t *testing.T, e *Engine, reg *notify.Registry, parser notify.Parser, prompt notify.Prompt, body []byte,
	at time.Time) *events.Event {

	t.Helper()
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(t.Context()) })
	swe, _ := reg.ByHandle("swe")
	topic, group := topics.AgentInbox(swe.AgentID), topics.AgentInboxGroup(swe.AgentID)
	if _, err := q.EnsureSubscription(t.Context(), topic, group); err != nil {
		t.Fatal(err)
	}
	svc, err := notify.New(notify.Options{Queue: q, Registry: func() *notify.Registry { return reg }, WordsAt: e.wordsAt,
		Prompts: notify.NewPrompts(prompt), Parsers: []notify.Parser{parser}})
	if err != nil {
		t.Fatal(err)
	}
	raw := types.RawWebhook{BodyRaw: body}
	if err = json.Unmarshal(body, &raw.Body); err != nil {
		t.Fatal(err)
	}
	delivery := events.New(raw, events.NewTrace())
	delivery.Source, delivery.Timestamp = parser.Source(), at
	if result := svc.Handle(t.Context(), delivery); result.Outcome != queue.OutcomeAck {
		t.Fatalf("the delivery is answered %+v", result)
	}
	mail, err := q.Backlog(t.Context(), topic, group, 1<<12)
	if err != nil || len(mail) != 1 {
		t.Fatalf("it woke swe %d times (%v), want once", len(mail), err)
	}
	return mail[0]
}

// payloadOf is v as a delivery's body.
func payloadOf(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
