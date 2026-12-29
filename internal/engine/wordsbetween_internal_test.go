package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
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
// and a message in a module's chat alike come the whole way here, from the delivery through the engine's own
// service to the turn. Written at work for an outsider, or with an outsider's words, swe's turn is cto's with those;
// written at work for a colleague it is cto's and nothing more, and may join that colleague's run. Where nothing
// says, the turn starts and says that.
//
// ONLY A RUN THAT MAY HAVE WRITTEN IT SAYS ANYTHING, for it and against it: none that began since, by a second, and
// none that had stopped, on a person's answer or at its end.
//
// AND ONLY THE AGENT'S OWN COMMENT IS THE AGENT'S: Jira gives the name that whoever wrote it has there beside their
// account, and a stranger who takes the agent's account for a name is a stranger.
//
// Mutations: take the runs of anybody but the writer, or none for clean work; take a run that began later, or one
// that had stopped, for the one that wrote; take the first run for the one; or build the service without the lookup.
func TestWhatAnAgentWritesInAVendorsAppSaysWhoseWordsItCameWith(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	now := time.Now().UTC()
	untold := types.WithWords(nil, "cto", types.WordsUntold)
	ran := func(turn string, began time.Time, whom *types.WorkingFor) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: turn, AgentHandle: "cto", AgentID: "cto-id", Harness: "claude-code",
			Status: sandbox.StatusRunning, CreatedAt: began, WorkingFor: whom}
	}
	asked := func(run sandbox.PendingRun, at time.Time) sandbox.PendingRun {
		run.Status, run.AskedAt = sandbox.StatusAwaiting, at
		return run
	}
	ended := func(run sandbox.PendingRun, at time.Time) sandbox.PendingRun {
		run.Status, run.Ending = sandbox.StatusFinishing, &sandbox.RecordedEnding{At: at}
		return run
	}
	before := now.Add(-time.Hour)
	for app, wrote := range map[string]func(from, calls string) (notify.Parser, notify.Prompt, []byte){
		jira.Backend: func(from, calls string) (notify.Parser, notify.Prompt, []byte) {
			by := map[string]any{"accountId": "u-" + from, "displayName": calls}
			return jira.NewParser(jira.ParserOptions{}), jira.Prompt{}, payloadOf(t, map[string]any{
				"webhookEvent": "comment_created", "timestamp": now.UnixMilli(),
				"user": by,
				"issue": map[string]any{"id": "10001", "key": "ENG-42", "fields": map[string]any{
					"summary": "Forty rungs", "project": map[string]any{"key": "ENG"}}},
				"comment": map[string]any{"id": "7", "author": by,
					"body": map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "paragraph", "content": []any{
						map[string]any{"type": "mention", "attrs": map[string]any{"id": "u-swe", "text": "@SWE"}},
						map[string]any{"type": "text", "text": " Please order them from Tom."}}}}}}})
		},
		lounge: func(from, _ string) (notify.Parser, notify.Prompt, []byte) {
			parser, prompt := loungeInbound(writtenChart(t))
			return parser, prompt, payloadOf(t, loungeMessage("1.1", "u-"+from, "Please order them from Tom."))
		},
	} {
		for name, tc := range map[string]struct {
			from, calls string // cto where empty, and the name they have there
			runs        []sandbox.PendingRun
			unread      bool
			want        *types.WorkingFor
		}{
			"at work for bob":            {runs: []sandbox.PendingRun{ran("t-1", before, bob)}, want: withWordsOf("cto", bob)},
			"at its own, with his words": {runs: []sandbox.PendingRun{ran("t-1", before, withWordsOf("cto", bob))}, want: withWordsOf("cto", bob)},
			"at a colleague's":           {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada"))}},
			"at a colleague's and his": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada")),
				ran("t-2", before, bob)}, want: withWordsOf("cto", bob)},
			"at his and mia's":    {runs: []sandbox.PendingRun{ran("t-1", before, bob), ran("t-2", before, mia)}, want: untold},
			"with no run left":    {want: untold},
			"before its only run": {runs: []sandbox.PendingRun{ran("t-1", now.Add(time.Second), forSeat("ada"))}, want: untold},
			"at a colleague's, before his": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada")),
				ran("t-2", now.Add(time.Second), bob)}},
			"at a colleague's, his waiting since yesterday": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada")),
				asked(ran("t-2", now.Add(-48*time.Hour), bob), now.Add(-24*time.Hour))}},
			"at a colleague's, his ended before": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada")),
				ended(ran("t-2", before, bob), now.Add(-3*time.Minute))}},
			"as his asks somebody": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada")),
				asked(ran("t-2", before, bob), now.Add(-5*time.Second))}, want: withWordsOf("cto", bob)},
			"as his ends": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada")),
				ended(ran("t-2", before, bob), now.Add(-time.Minute))}, want: withWordsOf("cto", bob)},
			"with one left, waiting for days": {runs: []sandbox.PendingRun{
				asked(ran("t-1", now.Add(-72*time.Hour), forSeat("ada")), now.Add(-48*time.Hour))}, want: untold},
			"where its runs can't be read": {runs: []sandbox.PendingRun{ran("t-1", before, forSeat("ada"))},
				unread: true, want: untold},
			"a person, beside it": {from: "ada", runs: []sandbox.PendingRun{ran("t-1", before, bob)}},
			"a stranger under the agent's account for a name": {from: "tom", calls: "u-cto",
				runs: []sandbox.PendingRun{ran("t-1", before, bob)}},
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
				e := &Engine{backends: &Backends{}}
				e.epoch.current.Store(&Company{Org: o, Config: &config.Company{Email: config.Email{Enabled: true}}})
				e.notify.registry = reg
				store := keptRuns{PendingStore: sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet), runs: tc.runs}
				if tc.unread {
					store.err = errors.New("the store is away")
				}
				e.sandbox.Store(&sandboxRuntime{pending: store})
				parser, prompt, body := wrote(tc.from, cmp.Or(tc.calls, "Somebody"))
				turn := turnOn(t, o, reg, "swe", wakeBy(t, e, parser, prompt, body, now))
				asks := tc.from
				if tc.from == "tom" {
					asks = ""
				}
				if !reflect.DeepEqual(turn.WorkingFor, tc.want) || turn.Requester != asks {
					t.Errorf("swe's turn works for %+v by %q, want %+v by %q", turn.WorkingFor, turn.Requester, tc.want, asks)
				}
				if got := mayJoinFor(whomOf(turn.WorkingFor), *forSeat("ada")); got != (tc.want == nil) {
					t.Errorf("it may join a run for ada: %v, want %v", got, tc.want == nil)
				}
			})
		}
	}
}

// keptRuns is a store that answers for a seat's runs with runs, or with err.
type keptRuns struct {
	sandbox.PendingStore
	runs []sandbox.PendingRun
	err  error
}

func (k keptRuns) ListActiveForSeat(_ context.Context, handle string) ([]sandbox.PendingRun, error) {
	return slices.DeleteFunc(slices.Clone(k.runs), func(run sandbox.PendingRun) bool {
		return run.AgentHandle != handle
	}), k.err
}

// wakeBy is the one wake that a vendor's delivery of body puts on swe's inbox at the instant at, routed by e's own
// notification service.
func wakeBy(t *testing.T, e *Engine, parser notify.Parser, prompt notify.Prompt, body []byte, at time.Time) *events.Event {
	t.Helper()
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(t.Context()) })
	swe, _ := e.Registry().ByHandle("swe")
	topic, group := topics.AgentInbox(swe.AgentID), topics.AgentInboxGroup(swe.AgentID)
	if _, err := q.EnsureSubscription(t.Context(), topic, group); err != nil {
		t.Fatal(err)
	}
	e.backends.Queue = q
	svc, err := e.inboundService(e.Company(), []notify.Parser{parser}, []notify.Prompt{prompt})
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
