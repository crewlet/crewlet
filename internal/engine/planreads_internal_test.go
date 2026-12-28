package engine

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/providers/llm/fleet"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
)

// ONE NODE READS A SIGN-IN, AND THE NEXT TAKES OVER WHEN IT GOES QUIET. Rank 0
// reads on its own schedule; the node ranked k reads once the newest reading
// (or its own first sight) is k intervals old; a heard limit reads at once,
// at most once a minute; nothing reads before its back-off or after a read
// that ran a model turn.
//
// Mutation: let every rank read on its schedule, and the runner-up reads a
// sign-in rank 0 read a minute ago; drop the heard-limit gap, and a burst of
// refusals is a burst of reads.
func TestOneNodeReadsASignInAndTheNextTakesOver(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.November, 25, 6, 0, 0, 0, time.UTC)
	first := now.Add(-time.Hour)
	for name, tc := range map[string]struct {
		row            planReadRow
		rank           int
		newest, wanted time.Time
		due            bool
	}{
		"the reader, never read":              {row: planReadRow{first: now}, due: true},
		"the reader, before its next read":    {row: planReadRow{first: first, next: now.Add(time.Minute)}},
		"the runner-up, a fresh reading":      {row: planReadRow{first: first}, rank: 1, newest: now.Add(-time.Minute)},
		"the runner-up, a reading gone quiet": {row: planReadRow{first: first}, rank: 1, newest: now.Add(-6 * time.Minute), due: true},
		"the runner-up, just started":         {row: planReadRow{first: now}, rank: 1},
		"the third, one interval quiet":       {row: planReadRow{first: first}, rank: 2, newest: now.Add(-6 * time.Minute)},
		"a heard limit, on any rank":          {row: planReadRow{first: first}, rank: 2, newest: now.Add(-time.Minute), wanted: now, due: true},
		"a heard limit, read a moment ago":    {row: planReadRow{first: first, asked: now.Add(-10 * time.Second)}, rank: 1, newest: now.Add(-time.Minute), wanted: now},
		"a read that ran a model turn":        {row: planReadRow{first: first, off: true}, due: false},
		"a node that does not read this plan": {row: planReadRow{first: first}, rank: -1},
	} {
		if got := planReadDue(tc.row, tc.rank, tc.newest, tc.wanted, now); got != tc.due {
			t.Errorf("%s: due = %v, want %v", name, got, tc.due)
		}
	}
}

// planAgent is a harness entry on its own sign-in, whose plan a case drives.
func planAgent(t *testing.T) *harness.Provider {
	t.Helper()
	dir := t.TempDir()
	agent, err := harness.New(harness.Config{Key: "plan", Harness: "claude-code", StateDir: dir,
		Overrides: map[string]any{"binary": filepath.Join(dir, "no-cli-here")}, Timeout: time.Minute,
		Auth:  harness.Auth{Mode: harness.AuthAPIKey, APIKey: "sk-ant-api03-not-real"},
		Plans: harness.NewPlans([]byte("a fleet key"))})
	if err != nil {
		t.Fatalf("harness.New: %v", err)
	}
	return agent
}

// peerRow is node-b's row for agent's sign-in, stamped on the node status
// bucket's clock and holding limits.
func peerRow(agent *harness.Provider, stamped time.Time, limits ...coord.ModelLimit) map[string][]coord.ModelStatus {
	return map[string][]coord.ModelStatus{"node-b": {{Key: "plan", Plan: agent.SignInID().Short(),
		SignIn: "credentials", Resolves: true, StoredAt: coord.StoredOn[coord.InNodeStatus](stamped), Limits: limits}}}
}

// statusAt is the node status bucket's clock read as t.
func statusAt(t time.Time) coord.StoreNow[coord.InNodeStatus] {
	return coord.StoreNowOn[coord.InNodeStatus](t)
}

// A PEER'S READING IS THIS NODE'S TOO: limits another live node published for
// the same sign-in are kept here, seen their age on the node status bucket's
// clock before this node heard them, and only nodes that sign the plan in
// with a login are counted as its readers.
//
// Mutation: skip the peers' limits, and this node holds no reading.
func TestAPeersReadingIsKeptAndRanksTheReaders(t *testing.T) {
	t.Parallel()
	agent := planAgent(t)
	short := agent.SignInID().Short()
	stamped := time.Date(2026, time.November, 25, 6, 0, 0, 0, time.UTC)
	used := 0.4
	nodes := peerRow(agent, stamped, coord.ModelLimit{Window: "weekly", Hours: 168, State: "ok", Used: &used,
		Seen: stamped.Add(2 * time.Hour), SeenAgo: time.Minute})
	nodes["node-c"] = []coord.ModelStatus{{Key: "plan", Plan: short, SignIn: "token", Resolves: true}}
	nodes["node-d"] = []coord.ModelStatus{{Key: "other", Plan: "000000000000", SignIn: "credentials", Resolves: true}}
	heard := stamped.Add(-time.Hour)
	var reads planReads
	rank := reads.receive(statusAt(stamped.Add(10*time.Second)), heard).hearFrom(agent, agent.SignInID(), nodes,
		"node-a")
	if rank != 0 && rank != 1 {
		t.Errorf("rank = %d, want a place among the two readers (node-a, node-b)", rank)
	}
	if got, want := agent.Plan().LastRead(), heard.Add(-time.Minute-10*time.Second); !got.Equal(want) {
		t.Errorf("the plan's newest reading is %v, want the peer's, its age before the hearing at %v", got, want)
	}
}

// A PEER'S WINDOW OPENS AND ENDS THIS NODE'S SIT-OUT NEVER EARLY, whatever its
// writer's clock: a session window a writer an hour off the store said had
// thirty minutes left at its row's build, heard ten seconds of the bucket's
// clock after the row's stamp, sits this node out until twenty-nine minutes
// fifty seconds after it heard it, on its own clock. An unread clock dates it
// by the row's spans alone, as at the row's write: later, never earlier.
//
// Mutation: hand the plan the writer's Seen or ResetsAt, or judge the row's
// age against the reader's clock, and this is red.
func TestAPeersWindowSitsThisNodeOutNeverEarlyWhateverItsWritersClock(t *testing.T) {
	t.Parallel()
	stamped := time.Date(2026, time.November, 25, 6, 0, 0, 0, time.UTC)
	heard := stamped.Add(7 * time.Minute)
	full, in := 1.0, 30*time.Minute
	for _, c := range []struct {
		name  string
		skew  time.Duration
		clock coord.StoreNow[coord.InNodeStatus]
		left  time.Duration
	}{
		{"a writer an hour ahead", time.Hour, statusAt(stamped.Add(10 * time.Second)), in - 10*time.Second},
		{"a writer an hour behind", -time.Hour, statusAt(stamped.Add(10 * time.Second)), in - 10*time.Second},
		{"an unread clock", time.Hour, coord.StoreNow[coord.InNodeStatus]{}, in},
	} {
		agent := planAgent(t)
		writer := stamped.Add(c.skew)
		nodes := peerRow(agent, stamped, coord.ModelLimit{Window: "session", Hours: 5, State: "reached", Used: &full,
			Seen: writer.Add(-time.Minute), SeenAgo: time.Minute, ResetsAt: writer.Add(in), ResetsIn: &in, Read: true})
		var reads planReads
		reads.receive(c.clock, heard).hearFrom(agent, agent.SignInID(), nodes, "node-a")
		state := agent.Plan().State(heard)
		if len(state.SittingOut) != 1 || !state.SittingOut[0].Until.Equal(heard.Add(c.left)) {
			t.Errorf("%s: this node sits out %+v, want until %v", c.name, state.SittingOut, heard.Add(c.left))
		}
		if got := agent.Plan().State(heard.Add(c.left)).SittingOut; len(got) != 0 {
			t.Errorf("%s: this node still sits out %+v once the window turned over", c.name, got)
		}
	}
}

// A PEER'S READING IS RESTATED ONCE, AT ITS FIRST HEARING: passes that hear the
// same row again, their clocks read a few milliseconds further apart each
// time, hand the plan the same reading, so nothing is reckoned anew; a new
// reading from the peer is restated afresh, and one the peer stopped reporting
// is forgotten, so its return is too.
//
// Mutation: restate every pass, or keep what no peer reports any more, and
// this is red.
func TestAPeersReadingIsRestatedOnceWhileItsPeerReportsIt(t *testing.T) {
	t.Parallel()
	agent := planAgent(t)
	stamped := time.Date(2026, time.November, 25, 6, 0, 0, 0, time.UTC)
	used, in := 0.5, 3*time.Hour
	shown := stamped.Add(time.Hour)
	reading := coord.ModelLimit{Window: "session", Hours: 5, State: "ok", Used: &used, Seen: shown,
		SeenAgo: time.Minute, ResetsAt: shown.Add(in), ResetsIn: &in}
	var reads planReads
	// Each pass reads the bucket's clock a beat on and its own a beat and a
	// few more milliseconds on, as two reads a round trip apart do.
	pass := func(n int, limits ...coord.ModelLimit) time.Time {
		t.Helper()
		beats := time.Duration(n)
		p := reads.receive(statusAt(stamped.Add(beats*planReadBeat)),
			stamped.Add(beats*(planReadBeat+3*time.Millisecond)))
		p.hearFrom(agent, agent.SignInID(), peerRow(agent, stamped, limits...), "node-a")
		reads.settle(p)
		return agent.Plan().LastRead()
	}
	first := pass(0, reading)
	for n := 1; n <= 3; n++ {
		if seen := pass(n, reading); !seen.Equal(first) {
			t.Errorf("pass %d: the plan's reading moved to %v, want it as at the first, %v", n, seen, first)
		}
	}
	newer := reading
	newer.Seen = shown.Add(planReadInterval)
	//fixedwait:stated two restated instants, no wall clock between them
	if seen := pass(4, newer); !seen.After(first) {
		t.Errorf("a new reading from the peer reads as seen %v, want after %v", seen, first)
	}
	pass(5)
	if len(reads.heard) != 0 {
		t.Errorf("a reading no peer reports is still held: %+v", reads.heard)
	}
}

// A NODE'S ROW CARRIES ONLY THE READINGS ITS NODE MADE: a reading heard from a
// peer is kept in this node's plan and judged there, never published on this
// node's row, where the peer would hear it back restated. A newer heard
// reading of a window this node read displaces its own, so the window leaves
// this node's row: the newer reader's row carries it.
//
// Mutation: publish heard limits, and this is red.
func TestANodesRowCarriesOnlyTheReadingsItsNodeMade(t *testing.T) {
	t.Parallel()
	agent := planAgent(t)
	stamped := time.Date(2026, time.November, 25, 6, 0, 0, 0, time.UTC)
	used := 0.2
	agent.Plan().Observe([]llm.LimitReading{{Window: llm.LimitWeekly, Hours: 168, State: llm.LimitOK, Used: &used}},
		stamped.Add(-10*time.Minute))
	session := coord.ModelLimit{Window: "session", Hours: 5, State: "ok", Used: &used, Seen: stamped,
		SeenAgo: time.Minute}
	var reads planReads
	reads.receive(statusAt(stamped), stamped).hearFrom(agent, agent.SignInID(), peerRow(agent, stamped, session),
		"node-a")
	windows := func() []string {
		var out []string
		for _, l := range limitsAt(agent.Plan().State(stamped).Limits, stamped) {
			out = append(out, l.Window)
		}
		return out
	}
	if got := windows(); !slices.Equal(got, []string{"weekly"}) {
		t.Errorf("this node's row carries %v, want its own weekly reading alone", got)
	}
	weekly := coord.ModelLimit{Window: "weekly", Hours: 168, State: "ok", Used: &used, Seen: stamped,
		SeenAgo: time.Minute}
	reads.receive(statusAt(stamped), stamped).hearFrom(agent, agent.SignInID(),
		peerRow(agent, stamped, session, weekly), "node-a")
	if got := windows(); len(got) != 0 {
		t.Errorf("this node's row carries %v after a newer heard weekly reading, want none", got)
	}
}

// exchangeNode is one node of two that hear each other's rows: its plan, its
// clock's offset from the store's and how much further it drifts each pass,
// the row the store holds of it, and how often it wrote that row.
type exchangeNode struct {
	name        string
	agent       *harness.Provider
	reads       planReads
	skew, drift time.Duration
	row         coord.ModelStatus
	marks       map[coord.NodeStatusRowKey][]byte
	writes      int
}

// clock is n's own clock when the store's reads at.
func (n *exchangeNode) clock(at time.Time, pass int) time.Time {
	return at.Add(n.skew + time.Duration(pass)*n.drift)
}

// write builds n's row at the store's at and writes it where it moved, stamped
// at, as the status pass does ([rowFingerprints]).
func (n *exchangeNode) write(at time.Time, pass int) {
	now := n.clock(at, pass)
	row := coord.ModelStatus{Key: "plan", Plan: n.agent.SignInID().Short(), SignIn: "credentials", Resolves: true,
		Limits: limitsAt(n.agent.Plan().State(now).Limits, now)}
	marks := rowFingerprints(coord.NodeStatusRecord{Node: n.name, Epoch: 1, Models: []coord.ModelStatus{row}})
	if n.marks == nil || !maps.EqualFunc(marks, n.marks, bytes.Equal) {
		row.StoredAt = coord.StoredOn[coord.InNodeStatus](at)
		n.row, n.marks = row, marks
		n.writes++
	}
}

// hear takes in peer's stored row at the store's at.
func (n *exchangeNode) hear(at time.Time, pass int, peer *exchangeNode) {
	p := n.reads.receive(statusAt(at), n.clock(at, pass))
	p.hearFrom(n.agent, n.agent.SignInID(), map[string][]coord.ModelStatus{peer.name: {peer.row}}, n.name)
	n.reads.settle(p)
}

// windows is n's plan's readings by window: when each was seen, when it turns
// over and whether it was heard.
func (n *exchangeNode) windows() map[llm.LimitWindow]harness.Limit {
	out := map[llm.LimitWindow]harness.Limit{}
	for _, l := range n.agent.Plan().State(time.Time{}).Limits {
		out[l.Window] = l
	}
	return out
}

// TWO NODES HEARING EACH OTHER SETTLE AFTER ONE EXCHANGE: each publishes the
// window it read and keeps the other's, restated once, so a further pass, its
// clocks a few milliseconds further apart each time, rewrites neither row and
// moves no reading's Seen or turnover on either node. Published, a heard
// reading would come back to its reader restated later each round; restated
// every pass, it would move by each pass's skew.
//
// Mutation: publish heard limits, or drop the restatement's memo, and this is
// red.
func TestTwoNodesHearingEachOtherSettleAfterOneExchange(t *testing.T) {
	t.Parallel()
	stamped := time.Date(2026, time.November, 25, 6, 0, 0, 0, time.UTC)
	a := &exchangeNode{name: "node-a", agent: planAgent(t), skew: time.Hour, drift: 3 * time.Millisecond}
	b := &exchangeNode{name: "node-b", agent: planAgent(t), skew: -time.Hour, drift: 5 * time.Millisecond}
	used := 0.3
	a.agent.Plan().Observe([]llm.LimitReading{{Window: llm.LimitSession, Hours: 5, State: llm.LimitOK, Used: &used,
		ResetsAt: a.clock(stamped, 0).Add(2 * time.Hour)}}, a.clock(stamped, 0).Add(-time.Minute))
	b.agent.Plan().Observe([]llm.LimitReading{{Window: llm.LimitWeekly, Hours: 168, State: llm.LimitOK, Used: &used,
		ResetsAt: b.clock(stamped, 0).Add(48 * time.Hour)}}, b.clock(stamped, 0).Add(-2*time.Minute))
	var settled [2]map[llm.LimitWindow]harness.Limit
	for pass := range 5 {
		at := stamped.Add(time.Duration(pass) * planReadBeat)
		a.write(at, pass)
		b.write(at, pass)
		a.hear(at, pass, b)
		b.hear(at, pass, a)
		if pass == 0 {
			settled = [2]map[llm.LimitWindow]harness.Limit{a.windows(), b.windows()}
			continue
		}
		if a.writes != 1 || b.writes != 1 {
			t.Errorf("pass %d: node-a wrote %d rows and node-b %d, want the first alone", pass, a.writes, b.writes)
		}
		for i, n := range []*exchangeNode{a, b} {
			if got := n.windows(); !maps.EqualFunc(got, settled[i], sameWindowReading) || len(got) != 2 {
				t.Errorf("pass %d: %s's readings moved to %+v, want %+v", pass, n.name, got, settled[i])
			}
		}
	}
}

// sameWindowReading is whether two readings of a window were seen, turn over and
// were heard alike.
func sameWindowReading(x, y harness.Limit) bool {
	return x.Seen.Equal(y.Seen) && x.ResetsAt.Equal(y.ResetsAt) && x.Heard == y.Heard
}

// A DEAD READER'S WINDOW STILL SITS THIS NODE OUT: a peer's spent window, heard
// before its reader's row left the store, holds this node out until its
// reset, though no row carries it any more and its restatement is forgotten.
//
// Mutation: forget a heard window with its reader's row, and this is red.
func TestADeadReadersWindowStillSitsThisNodeOut(t *testing.T) {
	t.Parallel()
	agent := planAgent(t)
	stamped := time.Date(2026, time.November, 25, 6, 0, 0, 0, time.UTC)
	full, in := 1.0, 2*time.Hour
	nodes := peerRow(agent, stamped, coord.ModelLimit{Window: "session", Hours: 5, State: "reached", Used: &full,
		Seen: stamped, SeenAgo: time.Minute, ResetsAt: stamped.Add(in), ResetsIn: &in, Read: true})
	var reads planReads
	for pass, rows := range []map[string][]coord.ModelStatus{nodes, {}} {
		at := stamped.Add(time.Duration(pass) * planReadBeat)
		p := reads.receive(statusAt(at), at)
		p.hearFrom(agent, agent.SignInID(), rows, "node-a")
		reads.settle(p)
	}
	if len(reads.heard) != 0 {
		t.Errorf("the dead reader's restatement is still held: %+v", reads.heard)
	}
	state := agent.Plan().State(stamped.Add(in - time.Second))
	if len(state.SittingOut) != 1 || !state.SittingOut[0].Until.Equal(stamped.Add(in)) {
		t.Errorf("this node sits out %+v a second before the dead reader's window resets, want until %v",
			state.SittingOut, stamped.Add(in))
	}
}

// AN ASK CREWLET CALL ON A FLEET MOVES PAST A MEMBER THAT REPORTS A LIMIT BEFORE
// ANY OUTPUT, and answers from the next: no error while any member has room.
// Only a fleet every member of which refuses fails, as the fleet's walk.
//
// Mutation: hand helpers the walk's first member alone, and the spent member's
// limit is the answer.
func TestAHelperOnAFleetHandsOffALimitToTheNextMember(t *testing.T) {
	t.Parallel()
	now := parkedAt
	clock := func() time.Time { return now }
	spent := &limitedModel{reset: now.Add(6 * 24 * time.Hour), now: clock}
	ready := &limitedModel{now: clock}
	ledger := fleet.NewLedger(clock)
	used := map[string]float64{"spent": 0.10, "ready": 0.40}
	entries := []phase.Entry{{Key: "spent", Provider: spent}, {Key: "ready", Provider: ready}}
	reg, err := phase.NewFleetRegistry(entries, map[string]phase.Fleet{
		"opus": {Strategy: fleet.Balanced, Threshold: 5, Members: []string{"spent", "ready"}},
	}, phase.Balance{Ledger: ledger, Signals: func(key string) fleet.Signals {
		u := used[key]
		return fleet.Signals{Kind: fleet.KindPlan, Readings: []fleet.Reading{{
			LimitReading: llm.LimitReading{Window: llm.LimitSession, State: llm.LimitOK, Used: &u}, Seen: now}}}
	}})
	if err != nil {
		t.Fatalf("NewFleetRegistry: %v", err)
	}
	c := &Company{Models: reg, Helpers: map[string]llm.Provider{"spent": spent, "ready": ready}}
	run, err := helperPick(c, c.Helpers, "assistant.model", "fleet:opus", "assistant", true)
	if err != nil || run.key != "spent" {
		t.Fatalf("the pick = %q, %v; want the spent member first, its reading not yet in", run.key, err)
	}
	provider, err := run.called(func(_ string, inner llm.Provider) llm.Provider { return inner })
	if err != nil {
		t.Fatalf("called: %v", err)
	}
	if _, ok := provider.(fleetDecidedProvider); !ok {
		t.Error("the walk does not say why its first member was picked")
	}
	got, err := provider.Complete(t.Context(), llm.Request{})
	if err != nil || got.ProviderKey != "ready" {
		t.Fatalf("the call answered %+v, %v; want the ready member's answer", got, err)
	}

	ready.reset = now.Add(time.Hour)
	_, err = provider.Complete(t.Context(), llm.Request{})
	limit, limited := chain.Limited(err)
	if !limited || limit.Fleet != "opus" || !slices.Equal(limit.Keys, []string{"spent", "ready"}) {
		t.Errorf("every member refusing = %v (%+v), want the fleet's walk at its limit", err, limit)
	}
}

// fleetDecidedProvider is what Ask Crewlet reads a fleet's decision through.
type fleetDecidedProvider interface {
	llm.Provider
	FleetDecision() types.FleetDecision
}

// ASK CREWLET IS UNREADY ONLY WHEN NO MEMBER OF ITS FLEET IS READY, and then as
// the fleet's walk, so its notice names the fleet.
//
// Mutation: read the head alone, and a spent head refuses a question a ready
// member would answer.
func TestAskCrewletIsUnreadyOnlyWhenNoFleetMemberIs(t *testing.T) {
	t.Parallel()
	spentA, spentB := &unreadyModel{err: limitErr()}, &unreadyModel{err: limitErr()}
	run := helperRun{job: fleet.Job{Fleet: "opus"}, members: []chain.Member{
		{Key: "a", Provider: spentA}, {Key: "b", Provider: &unreadyModel{}}}}
	if err := run.unready(t.Context()); err != nil {
		t.Errorf("a fleet with a ready member is unready: %v", err)
	}
	run.members[1].Provider = spentB
	err := run.unready(t.Context())
	var walked *chain.Error
	if !errors.As(err, &walked) || walked.Fleet != "opus" || len(walked.Failures) != 2 {
		t.Errorf("a fleet with no ready member = %v, want its walk exhausted", err)
	}
}

// unreadyModel says, without a call, whether its next call would fail.
type unreadyModel struct{ err error }

func (m *unreadyModel) Model() string                 { return "opus" }
func (m *unreadyModel) Unready(context.Context) error { return m.err }
func (m *unreadyModel) Complete(context.Context, llm.Request) (*llm.Completion, error) {
	return nil, m.err
}

func limitErr() error {
	return &llm.Error{Kind: llm.KindRateLimit, RetryAt: parkedAt.Add(time.Hour), Err: errors.New("limit")}
}
