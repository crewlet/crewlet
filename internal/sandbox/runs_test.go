package sandbox_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// launchedRun is turnID's run of seat swe, launching on store; it answers the
// run's job.
func launchedRun(t *testing.T, store *sandbox.CoordStore, turnID string) string {
	t.Helper()
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: turnID, AgentHandle: "swe",
		Status: sandbox.StatusLaunching}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch %s: %v", turnID, err)
	}
	return run.LaunchID
}

// TWO RUNS SHARE A REQUESTER ONLY WHERE THEIR CEILINGS NAME ONE. Whom a run works
// for is read as its ceiling composes it: a carried seat or credential first, or
// the outsider of one email thread, then its requester, then its own work as its
// seat's; a stranger is nobody's, so two strangers' runs share none, nor does one
// that nobody knows who woke share its seat's own.
//
// Mutation: compare requesters by their handles alone (handle-only), let two
// strangers share one, read a run that nobody knows who woke as its seat's own
// work, or read every outsider as one, and this goes red.
func TestTwoRunsShareARequesterOnlyWhereTheirCeilingsNameOne(t *testing.T) {
	t.Parallel()
	seat := func(handle string) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: handle}
	}
	credential := func(login string, apps ...iam.Grant) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForCredential, Login: login, Apps: apps}
	}
	bob, eve := types.OutsiderOf(uuid.New()), types.OutsiderOf(uuid.New())
	nameless := &types.WorkingFor{Kind: types.WorkingForOutsider}
	strangers := sandbox.PendingRun{AgentHandle: "swe", CeilingKind: authz.CeilingStranger}
	for name, tc := range map[string]struct {
		a, b sandbox.PendingRun
		same bool
	}{
		"a run a stranger woke and its seat's own work": {strangers, sandbox.PendingRun{AgentHandle: "swe",
			CeilingKind: authz.CeilingNone}, false},
		"a run a stranger woke and a colleague's for its seat": {strangers, sandbox.PendingRun{AgentHandle: "qa",
			Requester: "swe", CeilingKind: authz.CeilingRequester}, false},
		"two runs that strangers woke": {strangers, strangers, false},
		"one outsider, and their work handed on": {sandbox.PendingRun{AgentHandle: "swe", WorkingFor: bob},
			sandbox.PendingRun{AgentHandle: "qa", Requester: "swe", WorkingFor: bob}, true},
		"two outsiders": {sandbox.PendingRun{AgentHandle: "swe", WorkingFor: bob},
			sandbox.PendingRun{AgentHandle: "swe", WorkingFor: eve}, false},
		"an outsider and the seat's own work": {sandbox.PendingRun{AgentHandle: "swe", WorkingFor: bob},
			sandbox.PendingRun{AgentHandle: "swe"}, false},
		"an outsider and whoever handed them on": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ana",
			WorkingFor: bob}, sandbox.PendingRun{AgentHandle: "swe", Requester: "ana"}, false},
		"two outsiders of no thread": {sandbox.PendingRun{AgentHandle: "swe", WorkingFor: nameless},
			sandbox.PendingRun{AgentHandle: "swe", WorkingFor: nameless}, false},
		"one person": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ana"},
			sandbox.PendingRun{AgentHandle: "swe", Requester: "ana"}, true},
		"two people": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ana"},
			sandbox.PendingRun{AgentHandle: "swe", Requester: "bob"}, false},
		"a person and their work handed on": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ana"},
			sandbox.PendingRun{AgentHandle: "swe", Requester: "cto", WorkingFor: seat("ana")}, true},
		"the seat's own work": {sandbox.PendingRun{AgentHandle: "swe"}, sandbox.PendingRun{AgentHandle: "swe"}, true},
		"two seats' own work": {sandbox.PendingRun{AgentHandle: "swe"}, sandbox.PendingRun{AgentHandle: "qa"}, false},
		"one credential": {sandbox.PendingRun{AgentHandle: "swe", WorkingFor: credential("ci", iam.Grant("worklet"))},
			sandbox.PendingRun{AgentHandle: "swe", RequesterLogin: "ci", RequesterApps: []iam.Grant{"worklet"}}, true},
		"two strangers": {sandbox.PendingRun{AgentHandle: "swe", WorkingFor: credential("ci")},
			sandbox.PendingRun{AgentHandle: "swe", WorkingFor: credential("ci")}, false},
	} {
		if got := sandbox.SameRequester(tc.a, tc.b); got != tc.same {
			t.Errorf("%s: SameRequester = %v, want %v", name, got, tc.same)
		}
	}
}

// A RUN'S END SAYS WHOM IT WORKED FOR, by the kind its ceiling composes and the name a
// line gives them. An outsider has none there: a name of theirs is theirs to choose, and
// their thread's id would be read as one. WHOSE WORDS CAME WITH THE WORK stands beside it,
// theirs too: a word where a newer build spells them another way, which a record's bound may
// not take.
//
// Mutations, each red: leave a kind out and its run's end says nothing of whom it was for;
// record a run that nobody knows who woke as its seat's own; record the principal's id for its
// name and the outsider is named by a thread; or leave out whose words came with it, or record a
// spelling nobody here reads.
func TestWhomARunWorkedForIsRecordedByKind(t *testing.T) {
	t.Parallel()
	outsider := types.OutsiderOf(uuid.New())
	theirs := outsider.Login
	forAna := func(words string) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana", WordsOf: words}
	}
	for name, tc := range map[string]struct {
		run  sandbox.PendingRun
		want executorkeep.WorkedFor
	}{
		"the seat's own": {sandbox.PendingRun{AgentHandle: "swe"}, executorkeep.WorkedFor{Kind: executorkeep.WorkedForOwn}},
		"a person's": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ana"},
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "ana"}},
		"a credential's": {sandbox.PendingRun{AgentHandle: "swe", RequesterLogin: "token:ci", RequesterApps: iam.Apps},
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForCredential, Name: "token:ci"}},
		"an outsider's": {sandbox.PendingRun{AgentHandle: "swe", WorkingFor: outsider},
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForOutsider, WordsOf: theirs}},
		"an outsider's, handed on by a person": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ana",
			WorkingFor: outsider}, executorkeep.WorkedFor{Kind: executorkeep.WorkedForOutsider, WordsOf: theirs}},
		"an outsider's of no thread": {sandbox.PendingRun{AgentHandle: "swe",
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForOutsider}},
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForStranger, WordsOf: types.WordsUntold}},
		"a person's, with an outsider's words": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ana",
			WorkingFor: forAna(theirs)}, executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "ana", WordsOf: theirs}},
		"a person's, with words a newer build spells": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ana",
			WorkingFor: forAna(strings.Repeat("guest:", 20))},
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "ana", WordsOf: types.WordsUntold}},
		"a stranger's": {sandbox.PendingRun{AgentHandle: "swe", CeilingKind: authz.CeilingStranger},
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForStranger}},
		"a stranger's, handed on": {sandbox.PendingRun{AgentHandle: "swe",
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForStranger}},
			executorkeep.WorkedFor{Kind: executorkeep.WorkedForStranger}},
	} {
		if _, got := sandbox.WorkedOn(tc.run); got == nil || *got != tc.want || !got.Kind.Valid() || !got.Within() {
			t.Errorf("%s run's end says it worked for %+v, want %+v", name, got, tc.want)
		}
		if got := sandbox.RequesterName(tc.run); got != tc.want.Name && tc.want.Kind != executorkeep.WorkedForOwn {
			t.Errorf("%s run is named as working for %q, want %q", name, got, tc.want.Name)
		}
	}
}

// TWO RUNS SHARE A REQUESTER ONLY UNDER ONE PIN (ADR-0109): runs for one
// person under two pins, a pin and none, or a pin and their own request are
// apart ([sandbox.PinApart]), so neither waits on the other, while one pin
// named in two orders is one. Two people are apart by requester, not by pin.
//
// Mutation: leave the pin out of SameRequester, read a pin of none as no pin,
// or compare a pin in its order, and a case goes red.
func TestTwoRunsShareARequesterOnlyUnderOnePin(t *testing.T) {
	t.Parallel()
	a, b := iam.GrantWorklet, iam.GrantDoclet
	forAna := func(grants ...iam.Grant) sandbox.PendingRun {
		return sandbox.PendingRun{AgentHandle: "swe", Requester: "cto",
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ana", Grants: &grants}}
	}
	own := sandbox.PendingRun{AgentHandle: "swe", Requester: "ana"}
	bob := sandbox.PendingRun{AgentHandle: "swe", Requester: "cto",
		WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "bob", Grants: &[]iam.Grant{b}}}
	for name, tc := range map[string]struct {
		x, y        sandbox.PendingRun
		same, apart bool
	}{
		"one pin":                            {forAna(a), forAna(a), true, false},
		"one pin in two orders":              {forAna(a, b), forAna(b, a), true, false},
		"two pins":                           {forAna(a), forAna(b), false, true},
		"a pin and a pin of none":            {forAna(a), forAna(), false, true},
		"a pin and the person's own request": {forAna(a), own, false, true},
		"a pin of none and no pin":           {forAna(), own, false, true},
		"two people":                         {forAna(b), bob, false, false},
	} {
		if same, apart := sandbox.SameRequester(tc.x, tc.y), sandbox.PinApart(tc.x, tc.y); same != tc.same ||
			apart != tc.apart {
			t.Errorf("%s: SameRequester %v, PinApart %v; want %v, %v", name, same, apart, tc.same, tc.apart)
		}
	}
}

// AN ENDED TURN'S WORDS ARE FOR A RUN OF WHOM IT WORKED FOR, as its end names them: a seat, a
// credential, or the seat itself for work of its own. An outsider has no name there and a
// stranger is nobody's requester, so neither shares any; and a run held to a pin shares none,
// since an end does not say which pin its turn was under.
//
// Mutations, each red: read a pinned run as its requester's own; take a credential for the
// seat of its name; read a seat's own work as anybody's, or a stranger's as the seat's own; or
// name an outsider or a stranger.
func TestAnEndedTurnIsForTheRunsOfWhomItWorkedFor(t *testing.T) {
	t.Parallel()
	seat, own := executorkeep.WorkedForSeat, executorkeep.WorkedForOwn
	credential := executorkeep.WorkedForCredential
	forAna := sandbox.PendingRun{AgentHandle: "swe", Requester: "ana"}
	forQA := sandbox.PendingRun{AgentHandle: "swe", Requester: "qa"}
	pinned := sandbox.PendingRun{AgentHandle: "swe", WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat,
		Seat: "ana", Grants: &[]iam.Grant{iam.GrantWorklet}}}
	byToken := sandbox.PendingRun{AgentHandle: "swe", RequesterLogin: "ci", RequesterApps: iam.Apps}
	outsiders := sandbox.PendingRun{AgentHandle: "swe", WorkingFor: types.OutsiderOf(uuid.New())}
	strangers := sandbox.PendingRun{AgentHandle: "swe", WorkingFor: &types.WorkingFor{Kind: types.WorkingForStranger}}
	woken := sandbox.PendingRun{AgentHandle: "qa", CeilingKind: authz.CeilingStranger} // by a stranger
	for name, tc := range map[string]struct {
		run    sandbox.PendingRun
		worked *executorkeep.WorkedFor
		same   bool
	}{
		"one person":                    {forAna, &executorkeep.WorkedFor{Kind: seat, Name: "ana"}, true},
		"two people":                    {forAna, &executorkeep.WorkedFor{Kind: seat, Name: "bob"}, false},
		"one person, under a pin":       {pinned, &executorkeep.WorkedFor{Kind: seat, Name: "ana"}, false},
		"work the seat gave itself":     {forAna, &executorkeep.WorkedFor{Kind: own}, false},
		"work for that seat":            {forQA, &executorkeep.WorkedFor{Kind: own}, true},
		"one credential":                {byToken, &executorkeep.WorkedFor{Kind: credential, Name: "ci"}, true},
		"a seat by a credential's name": {byToken, &executorkeep.WorkedFor{Kind: seat, Name: "ci"}, false},
		"two outsiders":                 {outsiders, &executorkeep.WorkedFor{Kind: executorkeep.WorkedForOutsider}, false},
		"two strangers":                 {strangers, &executorkeep.WorkedFor{Kind: executorkeep.WorkedForStranger}, false},
		"a stranger, and its own work":  {woken, &executorkeep.WorkedFor{Kind: own}, false},
		"an end that says nobody":       {forAna, nil, false},
	} {
		if got := sandbox.SameRequesterAs(tc.run, "qa", tc.worked); got != tc.same {
			t.Errorf("%s: SameRequesterAs = %v, want %v", name, got, tc.same)
		}
	}
	for name, run := range map[string]sandbox.PendingRun{"an outsider": outsiders, "a stranger": strangers,
		"a stranger who woke it": woken, "a person, under a pin": pinned} {
		if who := sandbox.RequesterEnded(run); who != (executorkeep.WorkedFor{}) {
			t.Errorf("work for %s is said to be for %+v, whom no end names", name, who)
		}
	}
}

// A WAIT CLOSING A CYCLE OF RUNS IS FOUND, through any number of runs up to the
// walk's bound and as a cycle past it; a chain ending in a run waiting on
// nobody, or one not listed, is none.
//
// Mutation: follow one hop only (one-hop), and the three-run ring is missed.
func TestAWaitClosingACycleOfRunsIsFound(t *testing.T) {
	t.Parallel()
	waits := func(pairs ...string) map[string]sandbox.PendingRun {
		out := map[string]sandbox.PendingRun{}
		for i := 0; i+1 < len(pairs); i += 2 {
			out[pairs[i]] = sandbox.PendingRun{TurnID: pairs[i], WaitsFor: &sandbox.RunWait{Turn: pairs[i+1]}}
		}
		return out
	}
	long := []string{}
	for i := range sandbox.MaxRunWaitHops + 1 {
		long = append(long, "r"+string(rune('a'+i)), "r"+string(rune('a'+i+1)))
	}
	for name, tc := range map[string]struct {
		runs   map[string]sandbox.PendingRun
		target string
		cycle  bool
	}{
		"direct":          {waits("b", "a"), "b", true},
		"through a third": {waits("b", "c", "c", "a"), "b", true},
		"a chain to none": {waits("b", "c"), "b", false},
		"an unlisted run": {waits("b", "z"), "b", false},
		"past the bound":  {waits(long...), "ra", true},
	} {
		lookup := func(turn string) (sandbox.PendingRun, bool) { run, ok := tc.runs[turn]; return run, ok }
		if got := sandbox.WaitCycle("a", tc.target, lookup); got != tc.cycle {
			t.Errorf("%s: WaitCycle = %v, want %v", name, got, tc.cycle)
		}
	}
}

// A WAIT IS A QUESTION PUT TO NOBODY, RECORDED ON ITS JOB. Its reason is held to
// what the question leaves beside the engine's words and redacted; it names no
// audience nor choice, and a wait that also asks a person is refused; recorded,
// the run's stage is waiting, and the next job's opening clears it.
//
// Mutation: require a wait to name an audience (wait-asks-someone), and this
// goes red.
func TestAWaitIsAQuestionPutToNobodyRecordedOnItsJob(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	job := launchedRun(t, store, "t1")
	wait := &sandbox.RunWait{Turn: "0190f3a8-0000-7000-8000-0000000000a1", Seat: "swe",
		Reason: strings.Repeat("x", sandbox.MaxRunWaitReasonBytes+1)}
	ask := sandbox.Ask{Question: sandbox.RunWaitQuestion(wait.Reason), Wait: wait}
	if _, err := store.RecordAsk(ctx, "t1", job, ask); err == nil {
		t.Error("a wait past its reason's bound was recorded")
	}
	wait.Reason = "it pushes the branch first"
	ask = sandbox.Ask{Question: sandbox.RunWaitQuestion(wait.Reason), Wait: wait, To: sandbox.AskToRequester}
	if _, err := store.RecordAsk(ctx, "t1", job, ask); err == nil {
		t.Error("a wait also put to a person was recorded")
	}
	ask.To = ""
	if got, err := store.RecordAsk(ctx, "t1", job, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk of a wait = %v, %v", got, err)
	}
	run, _, err := store.Get(ctx, "t1")
	if err != nil || run.WaitsFor == nil || run.WaitsFor.Turn != wait.Turn || run.Audience != "" ||
		run.Decision != nil || !run.AskedBy(job) {
		t.Fatalf("the wait is recorded as %+v (%v)", run.WaitsFor, err)
	}
	run.Status = sandbox.StatusAwaiting
	if stage := sandbox.StageOf(run); stage != sandbox.StageWaiting {
		t.Errorf("a parked wait's stage is %q, want %q", stage, sandbox.StageWaiting)
	}
}

// A RUN IS FOUND ON THE WORK BY WHAT IT IS ON: the work's item or one linked to it, or its
// conversation; never one on other work, nor any where the work names nothing.
//
// Mutation: drop one of the ways, or find a run by an item or a conversation neither names,
// and this goes red.
func TestARunIsFoundOnTheWorkByWhatItIsOn(t *testing.T) {
	t.Parallel()
	task := func(id string) *types.WorkItem { return &types.WorkItem{Backend: types.WorkWorklet, ID: id} }
	on := sandbox.RunsOn{Item: task("i-1").Ref(), Linked: []string{task("i-2").Ref()}, Conversation: "chatlet:c1"}
	for name, tc := range map[string]struct {
		on   sandbox.RunsOn
		run  sandbox.PendingRun
		want bool
	}{
		"its item":               {on, sandbox.PendingRun{WorkItem: task("i-1")}, true},
		"a linked item":          {on, sandbox.PendingRun{WorkItem: task("i-2"), ConversationKey: "chatlet:c2"}, true},
		"its conversation":       {on, sandbox.PendingRun{WorkItem: task("i-9"), ConversationKey: "chatlet:c1"}, true},
		"other work":             {on, sandbox.PendingRun{WorkItem: task("i-9"), ConversationKey: "chatlet:c9"}, false},
		"a run on nothing":       {on, sandbox.PendingRun{}, false},
		"neither names anything": {sandbox.RunsOn{}, sandbox.PendingRun{}, false},
	} {
		if got := tc.on.Finds(tc.run); got != tc.want {
			t.Errorf("%s: found %v, want %v", name, got, tc.want)
		}
	}
}

// countedRuns is the fleet's run records, counting the listings made of them
// and the reads of one run's record or of a part beside it.
type countedRuns struct {
	runStore
	listings, reads atomic.Int32
}

func (c *countedRuns) SandboxRuns(ctx context.Context) ([]coord.Record, error) {
	c.listings.Add(1)
	return c.runStore.SandboxRuns(ctx)
}

func (c *countedRuns) SandboxRun(ctx context.Context, turnID string) (coord.Record, bool, error) {
	c.reads.Add(1)
	return c.runStore.SandboxRun(ctx, turnID)
}

func (c *countedRuns) SandboxRunPart(ctx context.Context, turnID string, part coord.RunPart) (coord.Record, bool,
	error) {
	c.reads.Add(1)
	return c.runStore.SandboxRunPart(ctx, turnID, part)
}

// WHAT EITHER RUN WROTE FINDS IT, IN ONE LISTING OF THE ROWS. A run answering a
// thread files a ticket that wakes another seat: the ticket's run finds the
// thread's by the ticket in what that run wrote, and the thread's run finds the
// ticket's by what its own row says it wrote, each in one listing of the
// fleet's runs and no read of a run's record or log; another seat's run whose
// calls wrote other work, and that is on other work, is found by neither.
//
// Mutation: match the written records nowhere (written-unmatched), keep them on
// the log alone (log-only), or read each run's log in the listing, and this
// goes red.
func TestWhatEitherRunWroteFindsItInOneListingOfTheRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	runs := &countedRuns{runStore: memory.NewFleet()}
	store := sandbox.NewCoordStore(runs, unmeasuredFleet)
	launch := func(turn, seat, item, conversation string) sandbox.PendingRun {
		t.Helper()
		run := sandbox.PendingRun{TurnID: turn, AgentHandle: seat, Status: sandbox.StatusLaunching,
			ConversationKey: conversation}
		if item != "" {
			run.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: item}
		}
		opened, err := store.BeginLaunch(ctx, run, sandbox.Fence{})
		if err != nil {
			t.Fatalf("BeginLaunch %s: %v", turn, err)
		}
		return opened
	}
	wrote := func(run sandbox.PendingRun, records ...types.WrittenRecord) {
		t.Helper()
		if _, err := store.AppendBridgeCall(ctx, run.TurnID, sandbox.BridgeAppend{Launch: run.LaunchID,
			Round: run.Round, Call: sandbox.BridgeCall{Name: "create_work_item", Seq: 1}, Wrote: records}); err != nil {
			t.Fatalf("AppendBridgeCall %s: %v", run.TurnID, err)
		}
	}
	ticket := types.WorkItem{Backend: types.WorkWorklet, ID: "T-1"}
	thread := launch("thread", "swe", "", "chatlet:room-1:msg-0")
	wrote(thread, types.ItemWritten(ticket))
	launch("ticket", "qa", "T-1", "worklet:T-1")
	other := launch("other", "ops", "T-9", "chatlet:room-9:msg-0")
	wrote(other, types.ItemWritten(types.WorkItem{Backend: types.WorkWorklet, ID: "T-8"}),
		types.ConversationWritten("chatlet:room-7:msg-0"))
	row, _, err := store.Get(ctx, "thread")
	if err != nil || len(row.WroteKeys) != 1 {
		t.Fatalf("the thread's run keeps %d keys of what it wrote (%v), want the ticket's", len(row.WroteKeys), err)
	}
	runs.listings.Store(0)
	runs.reads.Store(0)
	for _, c := range []struct {
		name, turn string
		on         sandbox.RunsOn
		want       string
	}{
		{"the ticket's run", "ticket", sandbox.RunsOn{Item: ticket.Ref(), Conversation: "worklet:T-1"}, "thread"},
		{"the thread's run", "thread", sandbox.RunsOn{Conversation: "chatlet:room-1:msg-0", Wrote: row.WroteKeys},
			"ticket"},
	} {
		runs, err := store.ListActive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, run := range runs {
			if run.TurnID != c.turn && c.on.Finds(run) {
				got = append(got, run.TurnID)
			}
		}
		if !slices.Equal(got, []string{c.want}) {
			t.Errorf("%s finds %v, want %s alone", c.name, got, c.want)
		}
	}
	if listings, reads := runs.listings.Load(), runs.reads.Load(); listings != 2 || reads != 0 {
		t.Errorf("two lookups made %d listings and %d reads of a run, want one listing each and no read",
			listings, reads)
	}
}

// keysOf is what a run's row keeps of records its calls wrote
// ([sandbox.PendingRun.WroteKeys]), read off one that wrote them.
func keysOf(t *testing.T, records ...types.WrittenRecord) []string {
	t.Helper()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "wrote", AgentHandle: "swe",
		Status: sandbox.StatusLaunching}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if _, err := store.AppendBridgeCall(t.Context(), run.TurnID, sandbox.BridgeAppend{Launch: run.LaunchID,
		Round: run.Round, Call: sandbox.BridgeCall{Name: "comment", Seq: 1}, Wrote: records}); err != nil {
		t.Fatalf("AppendBridgeCall: %v", err)
	}
	row, _, err := store.Get(t.Context(), run.TurnID)
	if err != nil || len(row.WroteKeys) != len(records) {
		t.Fatalf("premise: the row keeps %d keys of %d records (%v)", len(row.WroteKeys), len(records), err)
	}
	return row.WroteKeys
}

// A RUN IS ON THE WORK BY ITS CONVERSATION, ITS ITEM, OR WHAT WAS WRITTEN WHERE THAT
// ALONE CAN SAY. A link makes no run of another task one of this work's, and neither does
// a comment either way: a meet that joined it would bring a colleague in from work of
// their own. A pull request, a page or a thread is no task, so a write on either side is
// what ties it to one, and a write in the other's conversation ties two tasks too: a
// review with a task of its own is on the change it reviews.
//
// Mutation: have [sandbox.RunsOn.Near] call a linked item near, take a comment on another
// task of the same tracker, or read what was written one way only, and this goes red.
func TestARunIsOnTheWorkByItsConversationItsItemOrWhatWasWritten(t *testing.T) {
	t.Parallel()
	task := func(id string) *types.WorkItem { return &types.WorkItem{Backend: types.WorkWorklet, ID: id} }
	pull := &types.WorkItem{Backend: "forge", ID: "7#12"}
	on := func(item *types.WorkItem, conversation string, wrote ...string) sandbox.RunsOn {
		return sandbox.RunsOn{Item: item.Ref(), Conversation: conversation, Wrote: wrote,
			Linked: []string{task("T-2").Ref()}}
	}
	run := func(item *types.WorkItem, conversation string, wrote ...string) sandbox.PendingRun {
		return sandbox.PendingRun{WorkItem: item, ConversationKey: conversation, WroteKeys: wrote}
	}
	const change, thread, forge = "gitlet:change:c-1", "chatlet:room-1:msg-0", "forge:acme/api#12"
	onT1, onPull := keysOf(t, types.ItemWritten(*task("T-1"))), keysOf(t, types.ItemWritten(*pull))
	onT2 := keysOf(t, types.ItemWritten(*task("T-2")))
	inChange, inThread := keysOf(t, types.ConversationWritten(change)), keysOf(t, types.ConversationWritten(thread))
	for name, tc := range map[string]struct {
		on   sandbox.RunsOn
		run  sandbox.PendingRun
		want sandbox.Nearness
	}{
		"its conversation, under another item": {on(task("T-1"), "task:T-1"), run(task("T-2"), "task:T-1"),
			sandbox.InItsConversation},
		"its item, in another conversation": {on(task("T-1"), "task:T-1"), run(task("T-1"), change), sandbox.OnItsItem},
		"a linked task":                     {on(task("T-1"), "task:T-1"), run(task("T-2"), "task:T-2"), sandbox.NotOnIt},
		"another task the work's run commented on": {on(task("T-1"), "task:T-1", onT2...), run(task("T-2"), "task:T-2"),
			sandbox.NotOnIt},
		"another task whose run commented on this one": {on(task("T-1"), "task:T-1"),
			run(task("T-2"), "task:T-2", onT1...), sandbox.NotOnIt},
		"a pull request whose run commented on the task": {on(task("T-1"), "task:T-1"), run(pull, forge, onT1...),
			sandbox.ByWriting},
		"a pull request the task's run commented on": {on(task("T-1"), "task:T-1", onPull...), run(pull, forge),
			sandbox.ByWriting},
		"the task of a pull request's work": {on(pull, forge, onT2...), run(task("T-2"), "task:T-2"),
			sandbox.ByWriting},
		"a thread the work's run posted in": {on(task("T-1"), "task:T-1", inThread...), run(nil, thread),
			sandbox.ByWriting},
		"a thread's run that commented on the task": {on(task("T-1"), "task:T-1"), run(nil, thread, onT1...),
			sandbox.ByWriting},
		"a change the reviewer's own task wrote in": {on(task("T-1"), "task:T-1", inChange...), run(task("T-2"), change),
			sandbox.ByWriting},
		"a reviewer on a task of their own, reviewed": {on(task("T-1"), change), run(task("T-2"), "task:T-2", inChange...),
			sandbox.ByWriting},
		"nothing in common":      {on(task("T-1"), "task:T-1"), run(pull, forge), sandbox.NotOnIt},
		"neither names anything": {sandbox.RunsOn{}, sandbox.PendingRun{}, sandbox.NotOnIt},
	} {
		if got := tc.on.Near(tc.run); got != tc.want {
			t.Errorf("%s: %d near, want %d", name, got, tc.want)
		}
	}
}

// A RUN IS CARRIED AS WHATEVER HANDED IT ON, ITS PIN INCLUDED (ADR-0109): a
// run a pinned hand-on woke is carried pinned, never by the fallbacks that
// name its requester's seat as the directory holds them, which only a run
// nothing handed on reaches; and the carrier is a copy of its own, so whatever
// holds it cannot change the run's.
//
// Mutation: carry a handed-on run by its requester's seat, or copy its carrier
// sharing the grants, and the pinned run is carried unpinned, or the carrier's
// holder edits the run's pin.
func TestARunIsCarriedAsWhateverHandedItOnPinIncluded(t *testing.T) {
	t.Parallel()
	held := []iam.Grant{iam.GrantWorklet}
	pinned := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &held}
	for name, tc := range map[string]struct {
		run  sandbox.PendingRun
		want *types.WorkingFor
	}{
		"a run a pinned hand-on woke": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ada",
			WorkingFor: pinned}, pinned},
		"a run its requester woke": {sandbox.PendingRun{AgentHandle: "swe", Requester: "ada"},
			&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}},
		"a run a credential woke": {sandbox.PendingRun{AgentHandle: "swe", RequesterLogin: "token:ci",
			RequesterApps: []iam.Grant{iam.GrantDoclet}}, &types.WorkingFor{Kind: types.WorkingForCredential,
			Login: "token:ci", Apps: []iam.Grant{iam.GrantDoclet}}},
		"a run nobody woke": {sandbox.PendingRun{AgentHandle: "swe"},
			&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "swe"}},
	} {
		got := sandbox.CarrierOf(tc.run)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the run is carried as %+v, want %+v", name, got, tc.want)
		}
		if got != nil && got.Grants != nil {
			(*got.Grants)[0] = iam.GrantAdmin
			if held[0] != iam.GrantWorklet {
				t.Errorf("%s: editing the carrier's pin edited the run's, now %v", name, held)
			}
		}
	}
}

// A RUN THAT NOBODY KNOWS WHO WOKE WORKS FOR A STRANGER (ADR-0109), in what it hands on as in what its work may
// have: only its ceiling tells it from its seat's own work, which names nobody either. A run that anything names
// somebody for is theirs, in the order the ceiling is composed.
//
// Mutations, each red: read it as its seat's own work; read the ceiling before what the run was handed on by; or take
// its own seat for a requester, before the credential.
func TestARunNobodyKnowsWhoWokeWorksForAStranger(t *testing.T) {
	t.Parallel()
	stranger := &types.WorkingFor{Kind: types.WorkingForStranger}
	seat := func(handle string) *types.WorkingFor {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: handle}
	}
	apps := []iam.Grant{iam.GrantDoclet}
	for name, tc := range map[string]struct {
		run  sandbox.PendingRun
		want *types.WorkingFor
	}{
		"one a stranger woke": {sandbox.PendingRun{AgentHandle: "swe", CeilingKind: authz.CeilingStranger}, stranger},
		"one a credential of no app woke": {sandbox.PendingRun{AgentHandle: "swe", RequesterLogin: "token:ci",
			CeilingKind: authz.CeilingStranger}, stranger},
		"one nobody woke": {sandbox.PendingRun{AgentHandle: "swe", CeilingKind: authz.CeilingNone}, seat("swe")},
		"one its requester woke": {sandbox.PendingRun{AgentHandle: "swe", Requester: "lead",
			CeilingKind: authz.CeilingRequester}, seat("lead")},
		"one a credential woke, beside its own seat": {sandbox.PendingRun{AgentHandle: "swe", Requester: "swe",
			RequesterLogin: "token:ci", RequesterApps: apps, CeilingKind: authz.CeilingRequester},
			&types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci", Apps: apps}},
		"one handed on to it": {sandbox.PendingRun{AgentHandle: "swe", WorkingFor: seat("lead"),
			CeilingKind: authz.CeilingStranger}, seat("lead")},
		"one of a run without id": {sandbox.PendingRun{}, nil},
	} {
		if got := sandbox.CarrierOf(tc.run); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s works for %+v, want %+v", name, got, tc.want)
		}
	}
}

// A RUN IN ITS HARNESS'S PASSES IS FINISHING, never running: it takes no
// message, and a refusal that called it working would send the caller back to
// it. Its turn resumed over it is working, whatever its box still runs.
//
// Mutation: read a running row whose job started its passes as running.
func TestARunInItsHarnesssPassesIsFinishing(t *testing.T) {
	t.Parallel()
	passes := &sandbox.RunPasses{Launch: "job-1"}
	for _, tc := range []struct {
		run  sandbox.PendingRun
		want sandbox.RunStage
	}{
		{sandbox.PendingRun{Status: sandbox.StatusRunning, LaunchID: "job-1", Passes: passes}, sandbox.StageFinishing},
		{sandbox.PendingRun{Status: sandbox.StatusFinishing, LaunchID: "job-1", Passes: passes}, sandbox.StageFinishing},
		{sandbox.PendingRun{Status: sandbox.StatusResumed, LaunchID: "job-1", Passes: passes}, sandbox.StageRunning},
		{sandbox.PendingRun{Status: sandbox.StatusRunning, LaunchID: "job-2", Passes: passes}, sandbox.StageRunning},
	} {
		if got := sandbox.StageOf(tc.run); got != tc.want || !got.Valid() {
			t.Errorf("a %s run of %s with %s's passes is %q, want %q", tc.run.Status, tc.run.LaunchID,
				passes.Launch, got, tc.want)
		}
	}
}
