package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT AN AGENT WRITES IN SOMEBODY ELSE'S APP STARTS WORK THAT SAYS WHOSE WORDS IT CAME WITH, by the runs the agent
// had as it wrote: the app names the agent and nobody it worked for. A comment at a code host and a message in a chat
// come the whole way here, from the delivery to the turn. ONLY A RUN THAT MAY HAVE WRITTEN IT SAYS ANYTHING, one that
// is gone since too: by when it was written and not when it comes, or, where the app doesn't say when, by all the time
// that it may deliver late. WHAT NAMES NOBODY is the agent's own work with words that can't be told, by a name alone
// too. A stranger who takes the agent's account for a name is a stranger.
//
// Mutations: take the runs of anybody but the writer, or none for clean work; take a run that began later, by a
// second, or one that had stopped, for the one that wrote; take the first run for the one; leave out one that is gone,
// or that there was no room for; build the service without the lookup; ask by the arrival; take a time before those
// that are over are kept for clean; or say of nobody's that no words came with it.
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
	// One more that is over than there is room for: the first ended at first, and the others have begun since.
	crowd := func(first time.Time) []sandbox.PendingRun {
		over := []sandbox.PendingRun{ended(ran("t-0", before, bob), first)}
		for i := range coord.MaxRunsOver {
			began := now.Add(time.Duration(i+1) * time.Second)
			over = append(over, ended(ran("t-"+strconv.Itoa(i+1), began, bob), began.Add(time.Minute)))
		}
		return over
	}
	hers := []sandbox.PendingRun{ran("t-1", before, forSeat("ada"))}
	forge := forgeWithNames(t)
	for app, wrote := range map[string]func(by, calls string) (notify.Parser, notify.Prompt, map[string]any){
		"forge": func(by, calls string) (notify.Parser, notify.Prompt, map[string]any) {
			parser, prompt := moduleInbound(writtenChart(t), "forge", forge)
			return parser, prompt, map[string]any{"id": "7", "type": "comment", "writer": by, "called": calls,
				"change": map[string]any{"id": 42, "title": "Forty rungs"}, "file": "rungs.md", "line": 40,
				"text": "@swe Please order them from Tom."}
		},
		lounge: func(by, _ string) (notify.Parser, notify.Prompt, map[string]any) {
			parser, prompt := loungeInbound(writtenChart(t))
			return parser, prompt, loungeMessage("1.1", by, "Please order them from Tom.")
		},
	} {
		for name, tc := range map[string]struct {
			from, calls string // cto where empty, nobody for "-", and the name they have there
			ago         time.Duration
			undated     bool // the app doesn't say when it was written
			noEmail     bool // the company has none
			runs, over  []sandbox.PendingRun
			leaves      string // the one of runs that is over once either of the two was read
			unread      string // which of the two can't be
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
			"at his, over since":                   {over: []sandbox.PendingRun{ended(ran("t-2", before, bob), now.Add(-time.Minute))}, want: withWordsOf("cto", bob)},
			"at a colleague's and his, over since": {runs: hers, over: []sandbox.PendingRun{ended(ran("t-2", before, bob), now)}, want: withWordsOf("cto", bob)},
			"at mia's and his, over since": {runs: []sandbox.PendingRun{ran("t-1", before, mia)},
				over: []sandbox.PendingRun{ended(ran("t-2", before, bob), now)}, want: untold},
			"at a colleague's, his over before": {runs: hers, over: []sandbox.PendingRun{ended(ran("t-2", before, bob), now.Add(-3*time.Minute))}},
			"at a colleague's, his begun and over since": {runs: hers,
				over: []sandbox.PendingRun{ended(ran("t-2", now.Add(time.Second), bob), now.Add(time.Minute))}},
			"at a colleague's and his, over as it is asked": {runs: append(slices.Clone(hers), ended(ran("t-2", before, bob), now)), leaves: "t-2",
				want: withWordsOf("cto", bob)},
			"at a colleague's and one over that there is no room for":     {runs: hers, over: crowd(now.Add(-time.Minute)), want: untold},
			"at a colleague's, one over before that there is no room for": {runs: hers, over: crowd(now.Add(-3 * time.Minute))},
			"where its runs can't be read":                                {runs: hers, unread: "runs", want: untold},
			"where those that are over can't be read":                     {runs: hers, unread: "over", want: untold},
			"a person, beside it":                                         {from: "ada", runs: []sandbox.PendingRun{ran("t-1", before, bob)}},
			"a stranger under the agent's account for a name": {from: "tom", calls: "u-cto",
				runs: []sandbox.PendingRun{ran("t-1", before, bob)}},
			"hours ago, at his that is over since": {ago: 5 * time.Hour, runs: hers,
				over: []sandbox.PendingRun{ended(ran("t-2", now.Add(-6*time.Hour), bob), now.Add(-4*time.Hour))}, want: withWordsOf("cto", bob)},
			"hours ago, his begun since": {ago: 5 * time.Hour, runs: []sandbox.PendingRun{ran("t-1", now.Add(-6*time.Hour), forSeat("ada")),
				ran("t-2", before, bob)}},
			"longer ago than the app tries by itself": {ago: 100 * time.Hour, runs: hers,
				over: []sandbox.PendingRun{ended(ran("t-2", now.Add(-101*time.Hour), bob), now.Add(-99*time.Hour))}, want: withWordsOf("cto", bob)},
			"longer ago than those over are kept": {ago: 8 * 24 * time.Hour,
				runs: []sandbox.PendingRun{ran("t-1", now.Add(-9*24*time.Hour), forSeat("ada"))}, want: untold},
			"nobody knows when, his over for hours": {undated: true, runs: hers,
				over: []sandbox.PendingRun{ended(ran("t-2", now.Add(-6*time.Hour), bob), now.Add(-5*time.Hour))}, want: withWordsOf("cto", bob)},
			"nobody knows when, his over for longer than it tries": {undated: true, runs: hers,
				over: []sandbox.PendingRun{ended(ran("t-2", now.Add(-100*time.Hour), bob), now.Add(-80*time.Hour))}},
			"nobody":                                 {from: "-", runs: hers, want: types.WithWords(nil, "swe", types.WordsUntold)},
			"nobody, in a company without email":     {from: "-", runs: hers, noEmail: true},
			"an agent's, in a company without email": {ago: 8 * 24 * time.Hour, noEmail: true},
		} {
			t.Run(app+", "+name, func(t *testing.T) {
				t.Parallel()
				by, asks := "u-"+cmp.Or(tc.from, "cto"), cmp.Or(tc.from, "cto")
				switch tc.from {
				case "-":
					by, asks = "", ""
				case "tom":
					asks = ""
				}
				o := writtenChart(t)
				reg := partyRegistry(o, nil)
				reg.SetAccounts(notify.Accounts{app: {"cto": {IDs: []string{"u-cto"}}, "swe": {IDs: []string{"u-swe"}, Name: "swe"}}})
				if err := reg.Register(app, "u-ada", "ada"); err != nil {
					t.Fatal(err)
				}
				e := &Engine{backends: &Backends{}}
				e.epoch.current.Store(&Company{Org: o, Config: &config.Company{Email: config.Email{Enabled: !tc.noEmail}}})
				e.notify.registry = reg
				store := &seatRuns{PendingStore: sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet), runs: slices.Clone(tc.runs),
					leaves: tc.leaves, unread: tc.unread}
				for _, run := range tc.over {
					if err := store.KeepOver(t.Context(), run); err != nil {
						t.Fatal(err)
					}
				}
				e.sandbox.Store(&sandboxRuntime{pending: store})
				parser, prompt, body := wrote(by, cmp.Or(tc.calls, "Somebody"))
				if !tc.undated {
					body["sent_at"] = now.Add(-tc.ago).Format(time.RFC3339Nano)
				}
				turn := turnOn(t, o, reg, "swe", wakeBy(t, e, parser, prompt, payloadOf(t, body), now))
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

// WHAT AN AGENT'S OWN ACT CAME TO IS ASKED OF NO RUN THAT IS OVER: it doesn't say when the agent acted, so each one
// it ever had would answer, and an agent that served somebody outside once would do nothing of its own for days. One
// whose record is there answers for any time that it has gone on.
//
// Mutations: ask those that are over from no instant too; or ask no run of a time from before those are kept.
func TestAnAgentsOwnActIsAskedOfNoRunThatIsOver(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	store := &seatRuns{PendingStore: sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet)}
	if err := store.KeepOver(t.Context(), sandbox.PendingRun{TurnID: "t-1", AgentHandle: "cto", WorkingFor: bob,
		CreatedAt: now.Add(-time.Hour), Ending: &sandbox.RecordedEnding{At: now.Add(-time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	e := &Engine{}
	e.sandbox.Store(&sandboxRuntime{pending: store})
	if of, kept := e.wordsBetween(t.Context(), "cto", time.Time{}, now); of != "" || kept {
		t.Errorf("it answers %q and %v, want nobody's and that no run of then is known", of, kept)
	}
	if of, kept := e.wordsBetween(t.Context(), "cto", now.Add(-time.Hour), now); of != bob.Login || !kept {
		t.Errorf("the premise: from an instant it answers %q and %v, want his words", of, kept)
	}
	long := now.Add(-coord.LedgerRetention - time.Minute)
	if of, kept := e.wordsBetween(t.Context(), "cto", time.Time{}, long); of != "" || kept {
		t.Errorf("by an instant long ago it answers %q and %v, want nobody's and that no run of then is known", of, kept)
	}
	store.runs = []sandbox.PendingRun{{TurnID: "t-2", AgentHandle: "cto", WorkingFor: bob, CreatedAt: long.Add(-time.Hour)}}
	if of, kept := e.wordsBetween(t.Context(), "cto", time.Time{}, long); of != bob.Login || !kept {
		t.Errorf("by an instant long ago, at a run that still goes on, it answers %q and %v, want his words", of, kept)
	}
}

// NO RUN IS ASKED WHOSE WORDS THEY ARE THAT NOBODY IS NAMED FOR, nor of a time from before those that are over are
// kept: none could say it. The answer is that it can't be told, and where the company has no email that there are none.
//
// Mutation: ask the runs of nobody, or those of that time that are left.
func TestNoRunIsAskedOfWhatNoneCanSay(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	now := time.Now().UTC()
	for name, tc := range map[string]struct {
		handle string
		ago    time.Duration
	}{"of nobody": {}, "of a time long ago": {"cto", coord.LedgerRetention + time.Minute}} {
		for _, email := range []bool{true, false} {
			e := &Engine{}
			e.epoch.current.Store(&Company{Config: &config.Company{Email: config.Email{Enabled: email}}})
			e.sandbox.Store(&sandboxRuntime{pending: struct{ sandbox.PendingStore }{}}) // which panics whatever it is asked
			want := map[bool]string{true: types.WordsUntold}[email]
			at := now.Add(-tc.ago)
			if of, kept := e.wordsBetween(t.Context(), tc.handle, at.Add(-time.Minute), at); of != want || !kept {
				t.Errorf("%s, with email %v: it answers %q and %v, want %q and true", name, email, of, kept, want)
			}
		}
	}
}

// seatRuns is a store whose seats have runs, of which the one of the turn leaves ends once either of the two lists
// of a seat's was read; unread names the list that can't be.
type seatRuns struct {
	sandbox.PendingStore
	runs           []sandbox.PendingRun
	leaves, unread string
}

func (s *seatRuns) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	had := slices.DeleteFunc(slices.Clone(s.runs), func(run sandbox.PendingRun) bool { return run.AgentHandle != handle })
	return had, s.answered(ctx, "runs")
}

func (s *seatRuns) RunsOver(ctx context.Context, handle string) (coord.RunsOver, error) {
	over, err := s.PendingStore.RunsOver(ctx, handle)
	return over, errors.Join(err, s.answered(ctx, "over"))
}

// answered is what the read of list ends in, once the run that leaves is kept as its ending keeps it and gone.
func (s *seatRuns) answered(ctx context.Context, list string) error {
	if i := slices.IndexFunc(s.runs, func(run sandbox.PendingRun) bool { return run.TurnID == s.leaves }); i >= 0 {
		run := s.runs[i]
		s.runs = slices.Delete(s.runs, i, i+1)
		if err := s.KeepOver(ctx, run); err != nil {
			return err
		}
	}
	if s.unread == list {
		return errors.New("the store is away")
	}
	return nil
}

// forgeWithNames is the made-up code host, which says of whoever wrote a comment what they go by there too.
func forgeWithNames(t *testing.T) *module.Definition {
	t.Helper()
	const by, named = "by: writer\n", "by: {account: writer, name: called}\n"
	forge, err := module.Parse([]byte(strings.Replace(moduletest.Forge, by, named, 1)))
	if err != nil || !strings.Contains(moduletest.Forge, by) {
		t.Fatalf("a code host that says what its writers go by: %v", err)
	}
	return forge
}

// wakeBy is the one wake that a vendor's delivery of body puts on swe's inbox at the instant at, routed by e's own
// notification service, which is e's from then on.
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
	e.notify.service = svc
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
