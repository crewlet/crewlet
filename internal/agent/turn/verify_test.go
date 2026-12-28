package turn_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/toolname"
)

// REGISTERED AS REACHING SOMEBODY. An MCP-served tool counts unless it is
// positively annotated read-only — "not a known read" is POSITIVE, so an
// unannotated tool counts, which is the fail-closed direction — and a
// first-party tool counts only where it was declared to deliver.
func TestDeliverableIsServerBackedAndNotAKnownRead(t *testing.T) {
	t.Parallel()
	s := turn.Surface{
		Catalogue: []string{"slack_post", "slack_history", "set_pins", "tracker_do"},
		// The registry computed this: slack_history is annotated read-only
		// so it is absent, and set_pins is a first-party tool
		// registered without tools.DeliversTo().
		Deliveries: map[string]string{"slack_post": "test", "tracker_do": "test"},
		KnownReads: []string{"slack_history"},
	}
	for name, want := range map[string]bool{
		"slack_post":       true,  // server-backed write
		"tracker_do":       true,  // server-backed, unannotated — fail closed
		"slack_history":    false, // positively read-only
		"set_pins":         false, // a builtin, however much it writes
		"never_registered": false,
	} {
		if got := turn.Deliverable(name, s); got != want {
			t.Errorf("Deliverable(%q) = %v, want %v", name, got, want)
		}
	}
}

// SUCCESSFUL CALLS ONLY. A failed post did not post, and counting it would
// close the check on exactly the turn that needs to iterate.
func TestDeliveredIgnoresFailedCalls(t *testing.T) {
	t.Parallel()
	s := turn.Surface{Deliveries: map[string]string{"slack_post": "test"}}
	if turn.Delivered([]ledger.Call{{Name: "slack_post", Failed: true}}, s) {
		t.Error("a failed call counted as a delivery")
	}
	if !turn.Delivered([]ledger.Call{{Name: "slack_post", Failed: true}, {Name: "slack_post"}}, s) {
		t.Error("a retry that succeeded did not count")
	}
}

// A TURN'S OWN MACHINERY IS NO ACT. A true Acted SPENDS the work (the trigger
// is given up), so the tools a turn calls every round must not trip it.
//
// This kills the obvious implementation: `submit_work` has NO annotations
// (internal/agent/runner/phases.go), so "not proven read-only" reads true for
// the executor's own terminator and every turn that closed a round would be
// abandoned. `set_pins` is annotated, a closed-world write.
func TestATurnsOwnMachineryIsNoAct(t *testing.T) {
	t.Parallel()
	s := turn.Surface{
		Catalogue: []string{
			"slack_post", "slack_history", "tracker_do", "submit_work",
			"set_pins", "call_meet", "github_open_pr", "web_search",
		},
		Deliveries:     map[string]string{"slack_post": "test", "tracker_do": "test"},
		KnownReads:     []string{"slack_history", "web_search"},
		KnownOpenWorld: []string{"call_meet", "github_open_pr", "web_search"},
	}
	for name, want := range map[string]bool{
		"slack_post":     true,  // a declared deliverable reached a person
		"tracker_do":     true,  // declared a deliverable at registration
		"call_meet":      true,  // a builtin, but it woke a colleague
		"github_open_pr": true,  // no delivery, but a pull request others see
		"slack_history":  false, // positively read-only
		"web_search":     false, // open-world AND positively read-only: a read of the world
		// The two that make this predicate different from
		// !ReadOnlyProven, and the reason it is not written that way: a
		// healthy turn calls them constantly. Neither delivers or says
		// open-world — submit_work carries no annotations at all, and the
		// pins are annotated closed-world — so neither trips the rule,
		// which these cases assert by leaving both unclassified here.
		"submit_work":      false,
		"set_pins":         false, // a seat's own pins are not the world
		"never_registered": false,
	} {
		if got := turn.Acted([]ledger.Call{{Name: name}}, s); got != want {
			t.Errorf("Acted(%q) = %v, want %v", name, got, want)
		}
	}
}

// SUCCESSFUL CALLS ONLY, for the same reason Delivered ignores them — and here
// the consequence is sharper: abandoning a turn over a post that did not post
// discards work for a write that never happened.
func TestActedIgnoresFailedCalls(t *testing.T) {
	t.Parallel()
	s := turn.Surface{
		Deliveries:     map[string]string{"slack_post": "test"},
		KnownOpenWorld: []string{"call_meet"},
	}
	if turn.Acted([]ledger.Call{{Name: "slack_post", Failed: true}}, s) {
		t.Error("a failed post counted as having reached the world")
	}
	if turn.Acted([]ledger.Call{{Name: "call_meet", Failed: true}}, s) {
		t.Error("a failed ask counted as having woken a colleague")
	}
	if !turn.Acted([]ledger.Call{{Name: "slack_post", Failed: true}, {Name: "slack_post"}}, s) {
		t.Error("a retry that succeeded did not count")
	}
}

// Acted and Delivered answer DIFFERENT questions and neither contains the
// other. Kept as its own case because merging them is the tempting
// simplification and it is wrong in both directions.
func TestActedAndDeliveredDisagreeOnPurpose(t *testing.T) {
	t.Parallel()
	s := turn.Surface{
		Catalogue:      []string{"call_meet", "tracker_do"},
		Deliveries:     map[string]string{"tracker_do": "test"},
		KnownOpenWorld: []string{"call_meet"},
	}
	ask := []ledger.Call{{Name: "call_meet"}}
	// An ask is not a DELIVERY: nobody waiting on this turn got an answer,
	// which is what the delivery gate is for.
	if turn.Delivered(ask, s) {
		t.Error("a colleague ask counted as a delivery to the person waiting")
	}
	// It IS an act: a redelivery would wake that colleague a second time
	// and spend another of their turns.
	if !turn.Acted(ask, s) {
		t.Error("a colleague ask counted as nothing having happened")
	}
}

// A READ OF THE WORLD IS NOT AN ACT, AND A DELIVERY ALWAYS IS. A web search or
// `ssh_read` reaches outside the process and changes nothing anybody sees, so
// a broken turn that only read comes back rather than being given up as one
// that wrote. The exclusion is the open-world half's alone: a first-party tool
// registered as delivering is an act even where it was also annotated
// read-only, so nothing Delivered counts can read as no act.
//
// Mutation: drop the read-only clause, and the searches count as acts; apply
// it to the delivery half too, and the misfiled post reads as no act.
func TestAReadOfTheWorldIsNoActButADeliveryAlwaysIs(t *testing.T) {
	t.Parallel()
	s := worldSurface()
	// A FIRST-PARTY TOOL DECLARED BOTH WAYS: registered as reaching a
	// surface, and annotated read-only all the same.
	s.Catalogue = append(s.Catalogue, "misfiled_post")
	s.Deliveries["misfiled_post"] = "chat"
	s.KnownReads = append(s.KnownReads, "misfiled_post")
	for name, want := range map[string]bool{
		"web_search":           false, // reads the world
		"ssh_read":             false, // reads a server
		"get_work_item":        false, // reads the tracker
		"call_meet":            true,  // wakes a colleague
		"react_to_message":     true,  // a reaction the room sees
		"comment_on_work_item": true,  // delivers on the tracker
		"misfiled_post":        true,  // delivers, however it was annotated
	} {
		calls := []ledger.Call{{Name: name}}
		if got := turn.Acted(calls, s); got != want {
			t.Errorf("Acted(%q) = %v, want %v", name, got, want)
		}
		if turn.Delivered(calls, s) && !turn.Acted(calls, s) {
			t.Errorf("%q delivered and did not act", name)
		}
	}
}

func TestAwaitedIsEveryReplyButNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		r    turn.Reply
		want bool
	}{{turn.NoReply(), false}, {turn.ToolReply(""), true}, {turn.MeetReply(), true}} {
		if got := tc.r.Awaited(); got != tc.want {
			t.Errorf("%s.Awaited() = %v, want %v", tc.r, got, tc.want)
		}
	}
}

// THE ENGINE'S CORRECTION GOES LAST because it is the one the next round must
// act on: on the override path the reviewer said done and wrote no correction
// of its own, so there it is the only instruction there is.
func TestAppendCorrectionPutsTheEnginesWordLast(t *testing.T) {
	t.Parallel()
	got := turn.AppendCorrection("the tone is off", "nothing was delivered")
	if !strings.HasSuffix(got, "nothing was delivered") {
		t.Errorf("joined = %q, want the engine's correction last", got)
	}
	if !strings.Contains(got, "the tone is off") {
		t.Errorf("joined = %q, want the reviewer's notes kept", got)
	}
	// Either side missing leaves the other alone rather than a blank line.
	if got := turn.AppendCorrection("notes", ""); got != "notes" {
		t.Errorf("with no correction = %q", got)
	}
	if got := turn.AppendCorrection("   ", "fix it"); got != "fix it" {
		t.Errorf("with blank notes = %q", got)
	}
}

// THE INCIDENT, AS A TEST.
//
// A founder asked the CEO seat a question in a Slack DM. The seat created
// a work item and told nobody. Every layer passed: a tracker write is a real
// delivery, so the flat check saw one and the reviewer's `done` stood. The
// founder was left holding a clarification question they had already been
// answered out from under.
func TestATrackerWriteDoesNotAnswerSomebodyWaitingInChat(t *testing.T) {
	t.Parallel()
	s := turn.Surface{
		Catalogue: []string{"create_work_item", "slack_post_message"},
		Deliveries: map[string]string{
			"create_work_item":   "tracker",
			"slack_post_message": "slack",
		},
	}
	asked := turn.ToolReply("slack")
	filedATask := []ledger.Call{{Name: "create_work_item"}}

	if turn.DeliveredTo(filedATask, s, asked) {
		t.Error("a tracker write answered a founder waiting in a chat thread")
	}
	// The flat question still says yes, and that is exactly the gap: the
	// turn DID reach somebody, just not the person who asked.
	if !turn.Delivered(filedATask, s) {
		t.Error("the flat check no longer sees the tracker write at all — " +
			"this narrowed the wrong question")
	}
	// The post on the awaited surface is what counts.
	if !turn.DeliveredTo([]ledger.Call{{Name: "slack_post_message"}}, s, asked) {
		t.Error("a post on the surface the ask arrived from did not count")
	}
	// And the correction has to NAME the surface, because "no tool was
	// called" reads as false to a model looking at its own successful write.
	w := turn.Work{Outcome: turn.OutcomeDelivered, Calls: filedATask}
	override, correction := turn.OverrideDone(w, nil, asked, s)
	if !override {
		t.Fatal("the reviewer's done stood over a turn that answered nobody waiting")
	}
	if !strings.Contains(correction, "slack") {
		t.Errorf("correction = %q, want it to name the surface", correction)
	}
}

// NARROWED ONLY WHERE IT CAN BE — the two fallbacks, which are what keep this
// from being stricter than a seat can satisfy.
func TestTheSurfaceCheckFallsBackWhereItCannotJudge(t *testing.T) {
	t.Parallel()
	s := turn.Surface{
		Catalogue:  []string{"create_work_item"},
		Deliveries: map[string]string{"create_work_item": "tracker"},
	}
	filedATask := []ledger.Call{{Name: "create_work_item"}}

	// An obligation the engine could not place. An assignment is the honest
	// example: the answer may land on the item, on the ticket, or in the
	// thread the work came from, and nothing here can pick.
	if !turn.DeliveredTo(filedATask, s, turn.ToolReply("")) {
		t.Error("an obligation with no named surface was judged against one anyway")
	}
	// A surface this seat holds no tool for. It could not have answered
	// there however many rounds it spent, so there is nothing to enforce —
	// and insisting would turn an operator's missing integration into a
	// seat that fails every turn.
	if !turn.DeliveredTo(filedATask, s, turn.ToolReply("slack")) {
		t.Error("a seat was held to a surface it holds no tool for, which it " +
			"can only satisfy by never finishing")
	}
}

// The refusal a model reads has to list the tools that would ACTUALLY have
// counted. Listing every deliverable is how it was told to cite
// create_work_item at a founder waiting in a chat thread — a citation that
// would have produced a clean `delivered`, a clean `done`, and the same
// silence.
func TestDeliverersForNamesOnlyTheAwaitedSurface(t *testing.T) {
	t.Parallel()
	s := turn.Surface{
		Deliveries: map[string]string{
			"create_work_item":   "tracker",
			"write_page":         "pages",
			"slack_post_message": "slack",
		},
	}
	got := turn.DeliverersFor(s, turn.ToolReply("slack"))
	if len(got) != 1 || got[0] != "slack_post_message" {
		t.Errorf("DeliverersFor = %v, want only the tool that reaches the asker", got)
	}
	// Where the engine cannot judge, everything is citable — the same
	// fallback the check itself takes, because the two must agree or a model
	// is told one thing at submission and judged by another.
	if got := turn.DeliverersFor(s, turn.ToolReply("")); len(got) != 3 {
		t.Errorf("DeliverersFor with no surface = %v, want every deliverable", got)
	}
	if got := turn.DeliverersFor(s, turn.ToolReply("teams")); len(got) != 3 {
		t.Errorf("DeliverersFor on an unreachable surface = %v, want every deliverable", got)
	}
}

// A Reply is stored as a string on a parked run's row and read back
// by whatever build resumes it, which may be days and a restart later.
func TestAReplyRoundTripsThroughItsStoredForm(t *testing.T) {
	t.Parallel()
	for _, want := range []turn.Reply{
		turn.NoReply(), turn.ToolReply(""), turn.ToolReply("slack"), turn.MeetReply(),
	} {
		if got := turn.ParseReply(want.String()); !got.Equal(want) {
			t.Errorf("ParseReply(%q) = %+v, want %+v", want.String(), got, want)
		}
	}
	// A value this build does not know comes back as unset rather than as a
	// guess, so Run refuses it by the same rule as any other invalid input.
	if got := turn.ParseReply("carrier-pigeon:aviary"); got.Valid() {
		t.Errorf("an unknown kind parsed as valid: %+v", got)
	}
}

// A REPLY OWING SEVERAL ANSWERS IS STORED SO EVERY BUILD READS ITS HEAD, AND
// THIS ONE THE REST. Its head keeps the one-answer form a build that knows no
// further answer reads (ParseReply is that build's reader too), and the
// further answers ride in a field of their own, which such a build carries
// unread: written into the head's field, they read there as a surface named
// "slack tool:jira", a delivery check nothing could pass.
//
// Mutation: write the further answers into String, or drop one from
// AlsoStrings or WithAlso, and this goes red.
func TestAReplyOwingSeveralAnswersStoresItsHeadAsOneAnswer(t *testing.T) {
	t.Parallel()
	want := turn.ToolReply("slack").With(turn.ToolReply("jira")).With(turn.ToolReply("github"))
	if len(want.Owed()) != 3 {
		t.Fatalf("a reply owed on three surfaces holds %+v, want three answers", want.Owed())
	}
	if got := turn.ParseReply(want.String()); !got.Equal(turn.ToolReply("slack")) {
		t.Errorf("a build reading only the head field reads %+v from %q, want the head alone", got, want.String())
	}
	if got := turn.ParseReply(want.String()).WithAlso(want.AlsoStrings()); !got.Equal(want) || !got.Valid() {
		t.Errorf("the stored pair %q, %q reads back %+v, want %+v", want.String(), want.AlsoStrings(), got, want)
	}
	if got := turn.ToolReply("slack").AlsoStrings(); got != nil {
		t.Errorf("a reply owing one answer stores further answers %q, want none", got)
	}
	// A SURFACE IS ANY NAME A SOURCE GIVES: one holding a space reads back as
	// one answer, never two.
	spaced := turn.ToolReply("slack").With(turn.ToolReply("team chat")).With(turn.ToolReply("jira"))
	if got := turn.ParseReply(spaced.String()).WithAlso(spaced.AlsoStrings()); !got.Equal(spaced) {
		t.Errorf("a surface holding a space reads back %+v, want %+v", got.Owed(), spaced.Owed())
	}
	// A further answer this build does not know leaves the reply invalid, so a
	// resume refuses it rather than drop an answer somebody waits on.
	if got := turn.ToolReply("slack").WithAlso([]string{"carrier-pigeon:aviary"}); got.Valid() {
		t.Errorf("an unknown further answer parsed as valid: %+v", got)
	}
}

// A REPLY HOLDS ONE ANSWER PER SURFACE, AND DROPS NONE. Two writers waiting on
// two surfaces are two answers, each enforced; a second ask on a surface
// already owed adds nothing; a delivery owed anywhere gives way to one owed on
// a surface; however many surfaces are asked, each is held. What stores the
// set bounds it by refusing (internal/sandbox's MaxOwedAnswers), never here.
//
// Mutation: keep only the stronger answer in With, or cap it, and this goes red.
func TestAReplyHoldsOneAnswerPerSurfaceAndDropsNone(t *testing.T) {
	t.Parallel()
	two := turn.ToolReply("slack").With(turn.ToolReply("jira"))
	if owed := two.Owed(); len(owed) != 2 || owed[0].Surface != "slack" || owed[1].Surface != "jira" {
		t.Errorf("two writers on two surfaces owe %+v, want slack then jira", owed)
	}
	if again := two.With(turn.ToolReply("jira")); !again.Equal(two) {
		t.Errorf("a second ask on jira made %+v, want %+v unchanged", again, two)
	}
	if anywhere := turn.ToolReply("").With(turn.ToolReply("jira")); !anywhere.Equal(turn.ToolReply("jira")) {
		t.Errorf("a delivery owed anywhere, then on jira, owes %+v, want jira alone", anywhere)
	}
	const surfaces = 100
	many := turn.ToolReply("s0")
	for i := 1; i < surfaces; i++ {
		many = many.With(turn.ToolReply(fmt.Sprintf("s%d", i)))
	}
	if got := len(many.Owed()); got != surfaces {
		t.Errorf("a reply asked on %d surfaces holds %d answers, want every one", surfaces, got)
	}
}

// AN ITEM OWED IS THE REPLY'S HEAD, whenever it was added: a pickup's item
// joining an answer already owed on a surface moves to the head, the surface
// kept behind it, so whatever reads the head's item (the pickup's answer, the
// ending's work item) finds it.
//
// Mutation: append the item behind the surface in with, and the head names no
// item.
func TestAnItemOwedIsTheRepliesHead(t *testing.T) {
	t.Parallel()
	item := turn.Reply{Kind: turn.ReplyTool, Item: "w-1"}
	got := turn.ToolReply("slack").With(item)
	owed := got.Owed()
	if got.Item != "w-1" || len(owed) != 2 || owed[1].Surface != "slack" || owed[1].Item != "" {
		t.Errorf("slack then the item owe %+v, want the item at the head and slack behind it", owed)
	}
	second := turn.Reply{Kind: turn.ReplyTool, Item: "w-2"}
	if both := got.With(second).Owed(); len(both) != 3 || both[0].Item != "w-1" || both[2].Item != "w-2" {
		t.Errorf("a second item owes %+v, want the first item kept at the head and the second behind", both)
	}
}

// ONLY A TOOL OBLIGATION IS A QUESTION ABOUT TOOL CALLS. The ledger asks
// whether the asker has this turn's answer, and for an unprompted turn the
// tool record cannot say: it has nobody to answer at all. Reading the record
// on both obligations filed it as "this never reached anyone" — the same false
// record the Unsent field exists to prevent, pointed
// the other way, and it broke a resumed coding turn's history.
func TestAnsweredOnlyConsultsTheRecordWhenAToolOwesTheAnswer(t *testing.T) {
	t.Parallel()
	s := turn.Surface{Deliveries: map[string]string{"slack_post": "slack"}}
	nothing := []ledger.Call{{Name: "slack_history"}}

	if !turn.Answered(nothing, s, turn.NoReply()) {
		t.Error("a turn nobody asked for was recorded as having failed to reply")
	}
	// The one case the record CAN settle, in both directions.
	if turn.Answered(nothing, s, turn.ToolReply("slack")) {
		t.Error("a turn that owed a post and made none counted as answered")
	}
	if !turn.Answered([]ledger.Call{{Name: "slack_post"}}, s, turn.ToolReply("slack")) {
		t.Error("a post on the awaited surface did not count as answered")
	}
}

// trackerSurface is a seat woken on Worklet: first-party
// tools that deliver on `work`, which the executor holds from its first round,
// beside an MCP chat server's.
func trackerSurface() turn.Surface {
	return turn.Surface{
		Catalogue: []string{"get_work_item", "comment_on_work_item", "update_work_item",
			"slack_post_message"},
		Deliveries: map[string]string{
			"comment_on_work_item": "work",
			"update_work_item":     "work",
			"slack_post_message":   "slack",
		},
		KnownReads: []string{"get_work_item"},
	}
}

// worldSurface is [trackerSurface] with the seat's other tools as the engine
// annotates them: two reads of the world (a web search, and `ssh_read`), each
// read-only AND open-world; a colleague ask and a reaction, open-world and no
// delivery; and the tracker's writes open-world as well as delivering.
func worldSurface() turn.Surface {
	s := trackerSurface()
	s.Catalogue = append(s.Catalogue, "web_search", "ssh_read", "call_meet", "react_to_message")
	s.KnownReads = append(s.KnownReads, "web_search", "ssh_read")
	s.KnownOpenWorld = []string{"web_search", "ssh_read", "call_meet", "react_to_message",
		"comment_on_work_item", "update_work_item"}
	return s
}

// commented is a closed round whose one write was the comment that answered
// the person waiting on the item.
func commented() []ledger.Iteration {
	return []ledger.Iteration{{Iteration: 1, Calls: []ledger.Call{{Name: "comment_on_work_item"}}}}
}

// THE OBLIGATION IS THE TURN'S, AS A TEST.
//
// A founder answered a seat's question on a work item. The seat's first round
// commented on the item — which IS the delivery — and its reviewer sent the
// round back to re-read the item first. The second round re-read it and cited
// the comment; every check read only that round's calls, so the citation was
// refused eleven times and the reviewer's `done` was overturned, and the third
// round posted the same acknowledgement in a chat channel instead. The
// prior-work ledger had told the round, all along, not to comment again.
func TestAnEarlierRoundsDeliveryStillAnswersTheTurn(t *testing.T) {
	t.Parallel()
	s := trackerSurface()
	asked := turn.ToolReply("work")
	reread := turn.Work{
		Outcome: turn.OutcomeDelivered, Summary: "re-read the item",
		Deliveries: []string{"comment_on_work_item"},
		Calls:      []ledger.Call{{Name: "get_work_item"}},
	}

	if v := turn.Check(reread, commented(), asked, s); v.Correction != "" || v.Skip {
		t.Errorf("Check = %+v, want the round passed to the reviewer: an earlier round "+
			"of this turn already answered on `work`", v)
	}
	if override, correction := turn.OverrideDone(reread, commented(), asked, s); override {
		t.Errorf("the reviewer's done was overturned on a turn that answered in its "+
			"first round: %q", correction)
	}

	// The counterfactuals that keep this from passing on a check that
	// stopped checking: the same round with nothing before it delivered
	// nothing, and a FAILED earlier comment did not deliver either.
	if v := turn.Check(reread, nil, asked, s); v.Correction == "" {
		t.Error("a turn that never delivered passed the check")
	}
	if override, _ := turn.OverrideDone(reread, nil, asked, s); !override {
		t.Error("a done stood over a turn that never delivered")
	}
	failed := []ledger.Iteration{{Iteration: 1,
		Calls: []ledger.Call{{Name: "comment_on_work_item", Failed: true}}}}
	if v := turn.Check(reread, failed, asked, s); v.Correction == "" {
		t.Error("an earlier round's FAILED comment counted as the delivery")
	}
	// And the surface still matters across rounds: an earlier chat post does
	// not answer somebody waiting on the item.
	chat := []ledger.Iteration{{Iteration: 1,
		Calls: []ledger.Call{{Name: "slack_post_message"}}}}
	if override, _ := turn.OverrideDone(reread, chat, asked, s); !override {
		t.Error("an earlier round's chat post answered somebody waiting on the tracker")
	}
}

// A REPLY FROM THE DROPPED MIDDLE OF A LONG RUN STILL ANSWERS THE TURN. A run's
// record keeps its calls' head and tail and only the identities of its middle
// (internal/sandbox's MaxBridgeCalls); a comment posted there reached the
// person waiting as surely as one the record kept, so every check reads the
// identities as calls by name and outcome — the round's own and a closed
// round's — and none of them sends the round back to post it again.
//
// Mutation: read the kept calls alone, in the round or in a closed one, and
// the reply is refuted and the reviewer's done overturned.
func TestAReplyFromTheDroppedMiddleOfALongRunStillAnswersTheTurn(t *testing.T) {
	t.Parallel()
	s := trackerSurface()
	asked := turn.ToolReply("work")
	dropped := []ledger.Elided{{Name: "get_work_item", Digest: "a", Calls: 80},
		{Name: "comment_on_work_item", Digest: "b", Calls: 2, Failed: 1}}
	round := turn.Work{Outcome: turn.OutcomeDelivered, Summary: "answered on the item",
		Deliveries: []string{"comment_on_work_item"}, Calls: []ledger.Call{{Name: "get_work_item"}},
		Elided: dropped}
	if v := turn.Check(round, nil, asked, s); v.Correction != "" || v.Skip {
		t.Errorf("Check = %+v, want the round passed: its record's middle holds the reply", v)
	}
	if override, correction := turn.OverrideDone(round, nil, asked, s); override {
		t.Errorf("the reviewer's done was overturned on a reply from the middle: %q", correction)
	}
	closed := []ledger.Iteration{{Iteration: 1, Calls: []ledger.Call{{Name: "get_work_item"}}, Elided: dropped}}
	reread := turn.Work{Outcome: turn.OutcomeDelivered, Summary: "re-read the item",
		Deliveries: []string{"comment_on_work_item"}, Calls: []ledger.Call{{Name: "get_work_item"}}}
	if v := turn.Check(reread, closed, asked, s); v.Correction != "" {
		t.Errorf("Check = %+v, want the reply a closed round's middle holds to answer the turn", v)
	}
	// AND ONLY A SUCCESS: a middle whose every comment failed answered nobody.
	failed := round
	failed.Elided = []ledger.Elided{{Name: "comment_on_work_item", Digest: "b", Calls: 2, Failed: 2}}
	if v := turn.Check(failed, nil, asked, s); v.Correction == "" {
		t.Error("a middle whose every comment failed passed the check")
	}
}

// "NOTHING EXTERNAL HAPPENED" IS A FACT ABOUT THE TURN. A round that reports
// no_action after an earlier one posted would otherwise end the turn as a skip,
// recorded as one that touched nothing.
func TestNoActionIsNotASkipOnceAnEarlierRoundActed(t *testing.T) {
	t.Parallel()
	s := trackerSurface()
	quiet := turn.Work{Outcome: turn.OutcomeNoAction, Summary: "nothing to do"}

	if v := turn.Check(quiet, commented(), turn.NoReply(), s); v.Skip || v.Correction == "" {
		t.Errorf("Check = %+v, want a correction: an earlier round of this turn "+
			"already wrote on the tracker", v)
	}
	if v := turn.Check(quiet, nil, turn.NoReply(), s); !v.Skip {
		t.Errorf("Check = %+v, want a skip for a turn that touched nothing", v)
	}
}

// A NO_ACTION ON SOMEBODY'S EMAIL IS TOLD HOW ONE ENDS: with an answer, or with the word that it
// needs none. Told only to reply, a turn would write to somebody who said thank you.
//
// Mutation: say that somebody waits, and not what ends that.
func TestANoActionOnAnEmailIsToldWhatEndsIt(t *testing.T) {
	t.Parallel()
	s := turn.Surface{Deliveries: map[string]string{"send_email": "email", "close_email": "email", "slack_post": "slack"}}
	quiet := turn.Work{Outcome: turn.OutcomeNoAction, Summary: "they said thank you"}
	if v := turn.Check(quiet, nil, turn.ToolReply("email"), s); !strings.HasSuffix(v.Correction, "Deliver on `email` with \"close_email\" or \"send_email\".") {
		t.Errorf("the turn is told %q, want the tools that end an email", v.Correction)
	}
}

// A NO_ACTION AFTER AN ACT IS CORRECTED, NOT SKIPPED, though nothing was
// delivered. A turn nobody asked for that asked a colleague or reacted to a
// message did something somebody else sees; ended as "nobody was asking" it
// leaves nothing reviewed and a record saying nothing was done, so the
// conversation's next turn would not know. The check read deliveries alone, and each of these ended skipped.
// And the correction names what the turn called, which a closed round's call
// is as much as the round's own.
//
// Mutation: read Delivered for `acted` again, and every case is a skip; name
// nothing, and the correction leaves the model to guess what it is told about.
func TestANoActionAfterAnActIsCorrectedNotSkipped(t *testing.T) {
	t.Parallel()
	s := worldSurface()
	for name, tc := range map[string]struct {
		calls   []ledger.Call
		earlier []ledger.Iteration
		named   string
	}{
		"it asked a colleague":    {calls: []ledger.Call{{Name: "call_meet"}}, named: "call_meet"},
		"it reacted to a message": {calls: []ledger.Call{{Name: "react_to_message"}}, named: "react_to_message"},
		"an earlier round asked instead": {
			earlier: []ledger.Iteration{{Iteration: 1, Calls: []ledger.Call{{Name: "call_meet"}}}},
			named:   "call_meet",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			quiet := turn.Work{Outcome: turn.OutcomeNoAction, Summary: "nothing to do", Calls: tc.calls}
			v := turn.Check(quiet, tc.earlier, turn.NoReply(), s)
			if v.Skip || v.Correction == "" {
				t.Fatalf("Check = %+v, want a correction: the turn acted outside the engine", v)
			}
			if want := `called "` + tc.named + `"`; !strings.Contains(v.Correction, want) {
				t.Errorf("correction = %q, want it to say the turn %s", v.Correction, want)
			}
		})
	}
}

// WHAT A TURN ACTED WITH IS SAID ONCE A TOOL, IN NAME ORDER, AND BOUNDED. A
// correction is carried into every later round's brief, so it names each
// acting tool once however often it was called, five at most and then how many
// more; it names no read, no failed call and no write to its own state, and it is empty —
// never "none" — exactly where the turn did not act, so no correction can say
// a turn called nothing.
//
// Mutation: drop the dedupe, and the repeated ask is named twice; drop the
// sort, and the reaction leads; return words.AndMore of an empty set, and a
// turn that only read is said to have called "none".
func TestActedWithNamesEachActingToolOnceAndCountsTheRest(t *testing.T) {
	t.Parallel()
	s := worldSurface()
	s.KnownOpenWorld = append(s.KnownOpenWorld, "t1", "t2", "t3", "t4", "t5", "t6", "t7")
	var seven []ledger.Call
	for _, name := range []string{"t7", "t3", "t1", "t6", "t2", "t5", "t4"} {
		seven = append(seven, ledger.Call{Name: name})
	}
	for name, tc := range map[string]struct {
		calls []ledger.Call
		want  string
	}{
		"each acting tool once, in name order": {
			calls: []ledger.Call{{Name: "react_to_message"}, {Name: "call_meet"}, {Name: "web_search"},
				{Name: "call_meet"}, {Name: "comment_on_work_item", Failed: true}, {Name: "set_pins"}},
			want: `"call_meet" and "react_to_message"`,
		},
		"a record of reads":        {calls: []ledger.Call{{Name: "web_search"}, {Name: "get_work_item"}}, want: ""},
		"nothing at all":           {want: ""},
		"five by name, then a sum": {calls: seven, want: `"t1", "t2", "t3", "t4", "t5" and 2 more`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := turn.ActedWith(tc.calls, s)
			if got != tc.want {
				t.Errorf("ActedWith = %q, want %q", got, tc.want)
			}
			if acted := turn.Acted(tc.calls, s); (got != "") != acted {
				t.Errorf("ActedWith = %q while Acted = %v: the two must agree", got, acted)
			}
		})
	}
}

// A CALL THE ENGINE ONLY PRESUMES WROTE IS NAMED AS ONE, NEVER AS AN ACT. An
// MCP tool that no hint marks as a read or as a write counts as a delivery,
// and so as an act, whatever it did, so a turn nobody asked for that only
// searched through one has its no_action sent back. Told it "already acted
// outside the engine", it reads the correction as false against its own call,
// so it is told why the call counts: its server does not mark it read-only,
// and the engine cannot tell it from a write. A proven act keeps its own
// words, a turn that did both is told both, and the account is empty exactly
// where Acted is false.
//
// Mutation: name every acting tool as an act, and the search is told it acted;
// drop the plural, and two searches are told "it".
func TestANoActionAfterAPresumedWriteIsToldWhyTheCallCounts(t *testing.T) {
	t.Parallel()
	s := worldSurface()
	s.Catalogue = append(s.Catalogue, "jira_search_issues", "linear_list_issues")
	s.Deliveries["jira_search_issues"] = "jira"
	s.Deliveries["linear_list_issues"] = "linear"
	s.PresumedWrites = []string{"jira_search_issues", "linear_list_issues"}

	for name, tc := range map[string]struct {
		calls []ledger.Call
		want  string
	}{
		"a search alone": {
			calls: []ledger.Call{{Name: "jira_search_issues"}},
			want: `this turn called "jira_search_issues", which its server does not mark ` +
				`read-only, so the engine cannot tell it from a write`,
		},
		"two searches": {
			calls: []ledger.Call{{Name: "linear_list_issues"}, {Name: "jira_search_issues"}},
			want: `this turn called "jira_search_issues" and "linear_list_issues", which their ` +
				`servers do not mark read-only, so the engine cannot tell them from writes`,
		},
		"an ask and a search": {
			calls: []ledger.Call{{Name: "jira_search_issues"}, {Name: "call_meet"}},
			want: `this turn already acted outside the engine — it called "call_meet" — and it ` +
				`called "jira_search_issues", which its server does not mark read-only, so the ` +
				`engine cannot tell it from a write`,
		},
		"an ask alone": {
			calls: []ledger.Call{{Name: "call_meet"}},
			want:  `this turn already acted outside the engine — it called "call_meet"`,
		},
		"a read of the world":  {calls: []ledger.Call{{Name: "web_search"}}, want: ""},
		"a search that failed": {calls: []ledger.Call{{Name: "jira_search_issues", Failed: true}}, want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := turn.ActedAccount(tc.calls, s)
			if got != tc.want {
				t.Errorf("ActedAccount = %q\nwant           %q", got, tc.want)
			}
			if acted := turn.Acted(tc.calls, s); (got != "") != acted {
				t.Errorf("ActedAccount = %q while Acted = %v: the two must agree", got, acted)
			}
			quiet := turn.Work{Outcome: turn.OutcomeNoAction, Summary: "nothing for me", Calls: tc.calls}
			v := turn.Check(quiet, nil, turn.NoReply(), s)
			switch {
			case tc.want == "" && !v.Skip:
				t.Errorf("Check = %+v, want a skip: the turn did nothing outside the engine", v)
			case tc.want != "" && !strings.Contains(v.Correction, "You reported no_action, but "+tc.want+"."):
				t.Errorf("correction = %q, want it to say %q", v.Correction, tc.want)
			}
		})
	}
}

// A NO_ACTION'S ACCOUNT NAMES FIVE OF EACH KIND, THEN HOW MANY MORE. It is a
// correction, carried into every later round's brief, so each of its two
// lists — the acts, and the calls the engine only presumes wrote — is
// bounded as ActedWith's is: each tool once, in name order, the first five by
// name and then a count. The no_action correction says the bounded account.
//
// Mutation: list either kind with words.And, and all seven of that kind are
// named.
func TestANoActionAccountNamesFiveOfEachKindAndCountsTheRest(t *testing.T) {
	t.Parallel()
	s := worldSurface()
	var calls []ledger.Call
	for _, n := range []string{"7", "3", "1", "6", "2", "5", "4"} {
		act, presumed := "t"+n, "p"+n
		s.KnownOpenWorld = append(s.KnownOpenWorld, act)
		s.Catalogue = append(s.Catalogue, presumed)
		s.Deliveries[presumed] = "vendor"
		s.PresumedWrites = append(s.PresumedWrites, presumed)
		calls = append(calls, ledger.Call{Name: presumed}, ledger.Call{Name: act})
	}
	want := `this turn already acted outside the engine — it called "t1", "t2", "t3", ` +
		`"t4", "t5" and 2 more — and it called "p1", "p2", "p3", "p4", "p5" and 2 ` +
		`more, which their servers do not mark read-only, so the engine cannot tell them ` +
		`from writes`
	if got := turn.ActedAccount(calls, s); got != want {
		t.Errorf("ActedAccount = %q\nwant           %q", got, want)
	}
	quiet := turn.Work{Outcome: turn.OutcomeNoAction, Summary: "nothing for me", Calls: calls}
	if v := turn.Check(quiet, nil, turn.NoReply(), s); !strings.Contains(v.Correction,
		"You reported no_action, but "+want+".") {
		t.Errorf("correction = %q, want it to say the bounded account %q", v.Correction, want)
	}
}

// A DELIVERY CLAIM THAT ONLY ACTED IS TOLD WHAT IT CALLED: told "no tool that
// acts outside the engine was called" after asking a colleague, the model
// argued with a correction false against its own record. It is told what it
// called and that none of it delivered, on a named surface and on none (and
// where it was asked where nameable); a turn that only read is still told it
// called nothing that acts. A closed round's ask is named as the round's own.
//
// Mutation: drop the acted case, and the colleague ask is told it called
// nothing that acts outside the engine; drop where it was asked, and the turn
// waiting on `work` is not told so; name only the round's own calls, and a
// closed round's ask is named as nothing.
func TestADeliveryClaimThatOnlyActedIsToldWhatItCalled(t *testing.T) {
	t.Parallel()
	s := worldSurface()
	claim := func(call string) turn.Work {
		return turn.Work{Outcome: turn.OutcomeDelivered, Summary: "handled it",
			Calls: []ledger.Call{{Name: call}}}
	}
	asked := []ledger.Iteration{{Iteration: 1, Calls: []ledger.Call{{Name: "call_meet"}}}}
	const where = "on `work`, where an answer is still owed"
	for _, reply := range []turn.Reply{turn.ToolReply("work"), turn.ToolReply("")} {
		v := turn.Check(claim("call_meet"), nil, reply, s)
		if !strings.Contains(v.Correction, `called "call_meet"`) ||
			strings.Contains(v.Correction, "no tool that acts outside the engine") {
			t.Errorf("%s: correction = %q, want it to name the colleague ask and not deny an act",
				reply, v.Correction)
		}
		if named := reply.Surface != ""; strings.Contains(v.Correction, where) != named {
			t.Errorf("%s: correction = %q, want %q in it exactly where the surface is named",
				reply, v.Correction, where)
		}
		if read := turn.Check(claim("get_work_item"), nil, reply, s); !strings.Contains(read.Correction,
			"no tool that acts outside the engine") {
			t.Errorf("%s: correction = %q, want a turn that only read told it called nothing that acts",
				reply, read.Correction)
		}
		closed := turn.Check(turn.Work{Outcome: turn.OutcomeDelivered, Summary: "handled it"}, asked, reply, s)
		if !strings.Contains(closed.Correction, `called "call_meet"`) ||
			strings.Contains(closed.Correction, "no tool that acts outside the engine") {
			t.Errorf("%s: correction = %q, want it to name the colleague ask a closed round made",
				reply, closed.Correction)
		}
	}
}

// AN OVERTURNED DONE SAYS WHAT AN UNDELIVERED TURN CALLED. A reviewer's done
// over a turn that asked a colleague and answered nobody waiting is overturned,
// and the correction names the ask rather than saying no tool that acts
// outside the engine was called — or that the turn reached somebody, which on a
// named surface is kept for a turn that delivered elsewhere. An ask a closed
// round made is named as the round's own is, since the done is judged on the
// turn's whole record.
//
// Mutation: drop either acted case, and the colleague ask is told it called
// nothing; name only the round's own calls, and a closed round's ask is named
// as nothing.
func TestAnOverturnedDoneSaysWhatAnUndeliveredTurnCalled(t *testing.T) {
	t.Parallel()
	s := worldSurface()
	blocked := turn.Work{Outcome: turn.OutcomeBlocked, Summary: "asked the lead",
		Evidence: "waiting on the lead", Calls: []ledger.Call{{Name: "call_meet"}}}

	override, unnamed := turn.OverrideDone(blocked, nil, turn.ToolReply(""), s)
	if !override || !strings.Contains(unnamed, `called ("call_meet")`) ||
		!strings.Contains(unnamed, "The requester will never see this turn's answer") ||
		strings.Contains(unnamed, "no tool that acts outside the engine") {
		t.Errorf("override = %v, correction = %q; want it to name the ask the turn made", override, unnamed)
	}
	override, named := turn.OverrideDone(blocked, nil, turn.ToolReply("work"), s)
	if !override || !strings.Contains(named, `called "call_meet"`) ||
		!strings.Contains(named, "Nothing in this turn reached the person waiting") ||
		strings.Contains(named, "reached somebody") {
		t.Errorf("override = %v, correction = %q; want it to name the ask and say nobody waiting "+
			"was reached", override, named)
	}

	asked := []ledger.Iteration{{Iteration: 1, Calls: []ledger.Call{{Name: "call_meet"}}}}
	waiting := turn.Work{Outcome: turn.OutcomeBlocked, Summary: "waiting on the lead",
		Evidence: "the lead has not answered"}
	for _, reply := range []turn.Reply{turn.ToolReply("work"), turn.ToolReply("")} {
		overturned, closed := turn.OverrideDone(waiting, asked, reply, s)
		if !overturned || !strings.Contains(closed, `"call_meet"`) ||
			strings.Contains(closed, "no tool that acts outside the engine") {
			t.Errorf("%s: override = %v, correction = %q; want it to name the ask a closed round made",
				reply, overturned, closed)
		}
	}

	read := blocked
	read.Calls = []ledger.Call{{Name: "get_work_item"}}
	if _, c := turn.OverrideDone(read, nil, turn.ToolReply(""), s); !strings.Contains(c,
		"no tool that acts outside the engine") {
		t.Errorf("correction = %q, want a turn that only read told it called nothing that acts", c)
	}
}

// A NO_ACTION AFTER ONLY READING THE WORLD IS STILL A SKIP. A triage turn that
// searched the web, read a server and the tracker, and found nothing to do did
// nothing anybody sees — and a colleague ask that failed asked nobody — so it
// ends quietly, which is what makes triage cheap.
//
// Mutation: drop the read-only clause from Acted, or count a failed call, and
// the turn is sent back to report an act it never made.
func TestANoActionAfterOnlyReadingTheWorldIsStillASkip(t *testing.T) {
	t.Parallel()
	quiet := turn.Work{Outcome: turn.OutcomeNoAction, Summary: "nothing for me here",
		Calls: []ledger.Call{{Name: "web_search"}, {Name: "ssh_read"}, {Name: "get_work_item"},
			{Name: "call_meet", Failed: true}}}
	if v := turn.Check(quiet, nil, turn.NoReply(), worldSurface()); !v.Skip || v.Correction != "" {
		t.Errorf("Check = %+v, want a skip: the turn only read", v)
	}
}

// AN ACT IS NOT A DELIVERY ELSEWHERE. A delivery claim refuted on the surface
// it was asked on is told "you did act" only where the turn DID deliver
// somewhere else: said to a turn that only asked a colleague, it is taken for
// a delivery it never made, and a model argues with a correction it can see is
// false.
//
// Mutation: key that sentence on Check's `acted` rather than on a delivery,
// and the colleague ask is told it did act.
func TestAnActIsNotCalledADeliveryElsewhere(t *testing.T) {
	t.Parallel()
	s := worldSurface()
	asked := turn.ToolReply("work")
	claim := func(call string) turn.Work {
		return turn.Work{Outcome: turn.OutcomeDelivered, Summary: "handled it",
			Calls: []ledger.Call{{Name: call}}}
	}
	if v := turn.Check(claim("call_meet"), nil, asked, s); v.Correction == "" ||
		strings.Contains(v.Correction, "you did act") {
		t.Errorf("Check = %+v, want a correction that does not say the turn did act: it only asked "+
			"a colleague", v)
	}
	if v := turn.Check(claim("slack_post_message"), nil, asked, s); !strings.Contains(v.Correction,
		"you did act, but nothing was delivered on `work`") {
		t.Errorf("Check = %+v, want the correction to say the chat post was not delivered on `work`", v)
	}
}

// THE REMEDY NAMES THE TOOLS that deliver where the asker is: a seat told only
// to deliver, woken by a work-item comment, found the one MCP server it held
// and posted in chat, where nothing could count it.
//
// Mutation: name every delivering tool, or none, and a check here goes red.
func TestTheRemedyNamesTheToolsThatDeliverWhereTheAskerIs(t *testing.T) {
	t.Parallel()
	s := trackerSurface()

	onTracker := turn.Remedy(s, turn.ToolReply("work"))
	for _, want := range []string{"`work`", "comment_on_work_item", "update_work_item"} {
		if !strings.Contains(onTracker, want) {
			t.Errorf("tracker remedy = %q, want it to name %q", onTracker, want)
		}
	}
	if strings.Contains(onTracker, "slack") {
		t.Errorf("tracker remedy = %q, sends the seat to chat", onTracker)
	}

	inChat := turn.Remedy(s, turn.ToolReply("slack"))
	if !strings.Contains(inChat, "slack_post_message") {
		t.Errorf("chat remedy = %q, want it to name slack_post_message", inChat)
	}
	if strings.Contains(inChat, "comment_on_work_item") {
		t.Errorf("chat remedy = %q, offers a tool that does not reach the asker", inChat)
	}

	// Where the asker's surface cannot be named, or the seat holds nothing that
	// reaches it, any delivery counts, and the general instruction is the
	// honest one.
	for _, r := range []turn.Reply{turn.ToolReply(""), turn.ToolReply("teams")} {
		if got := turn.Remedy(s, r); !strings.Contains(got, "Reply with the tool for where the request came from.") {
			t.Errorf("Remedy(%s) = %q, want the general instruction", r, got)
		}
	}
}

// THE CORRECTION SAYS THE TURN REACHED SOMEBODY ONLY WHEN IT DID. It said so
// to every turn waiting on a named surface — including one whose only calls
// were reads — and a model told it has written somewhere goes looking for the
// write.
func TestOverrideDoneClaimsAWriteElsewhereOnlyWhenThereWasOne(t *testing.T) {
	t.Parallel()
	s := trackerSurface()
	asked := turn.ToolReply("work")

	_, read := turn.OverrideDone(turn.Work{Outcome: turn.OutcomeDelivered,
		Calls: []ledger.Call{{Name: "get_work_item"}}}, nil, asked, s)
	if strings.Contains(read, "reached somebody") {
		t.Errorf("correction = %q, claims a write a read-only turn never made", read)
	}
	_, chat := turn.OverrideDone(turn.Work{Outcome: turn.OutcomeDelivered,
		Calls: []ledger.Call{{Name: "slack_post_message"}}}, nil, asked, s)
	if !strings.Contains(chat, "reached somebody") {
		t.Errorf("correction = %q, want it to say the turn wrote somewhere else", chat)
	}
	for _, c := range []string{read, chat} {
		if !strings.Contains(c, "comment_on_work_item") {
			t.Errorf("correction = %q, want it to name the tool that delivers on `work`", c)
		}
	}
}

// A WRITE THE ENGINE ONLY PRESUMES IS NOT A WRITE ELSEWHERE. A call to an MCP
// tool that no hint marks as a read or as a write counts as a delivery to its
// server, and must; but a turn waiting on the tracker that only searched Jira
// through one, told it "did act", or that it reached somebody, goes looking for
// a write it never made. It is told what it
// called and that nothing reached the person waiting, and a write elsewhere
// the engine knows of is still called one.
//
// Mutation: key the elsewhere cases on Delivered again, and the search is told
// it did act and reached somebody.
func TestAPresumedWriteElsewhereIsNotCalledOne(t *testing.T) {
	t.Parallel()
	s := trackerSurface()
	s.Catalogue = append(s.Catalogue, "jira_search_issues")
	s.Deliveries["jira_search_issues"] = "jira"
	s.PresumedWrites = []string{"jira_search_issues"}
	asked := turn.ToolReply("work")

	searched := turn.Work{Outcome: turn.OutcomeDelivered, Summary: "looked it up",
		Calls: []ledger.Call{{Name: "jira_search_issues"}}}
	v := turn.Check(searched, nil, asked, s)
	if !strings.Contains(v.Correction, `called "jira_search_issues"`) ||
		strings.Contains(v.Correction, "did act") {
		t.Errorf("correction = %q, want the search named and no write elsewhere claimed", v.Correction)
	}
	if _, c := turn.OverrideDone(searched, nil, asked, s); !strings.Contains(c, `called "jira_search_issues"`) ||
		strings.Contains(c, "reached somebody") {
		t.Errorf("correction = %q, want the search named and nobody said to be reached", c)
	}

	posted := turn.Work{Outcome: turn.OutcomeDelivered, Summary: "posted it",
		Calls: []ledger.Call{{Name: "slack_post_message"}}}
	if v := turn.Check(posted, nil, asked, s); !strings.Contains(v.Correction, "you did act") {
		t.Errorf("correction = %q, want a write elsewhere the engine knows of called one", v.Correction)
	}
	if _, c := turn.OverrideDone(posted, nil, asked, s); !strings.Contains(c, "reached somebody") {
		t.Errorf("correction = %q, want a write elsewhere the engine knows of called one", c)
	}
}

// A FAILED POST ELSEWHERE IS NO WRITE ELSEWHERE. A turn waiting on the tracker
// whose one call was a chat post that FAILED reached nobody, so no correction
// tells it that it did act, or that it reached somebody: a write elsewhere the
// engine knows of is a successful call's, as a delivery is. A retry that
// succeeded is one.
//
// Mutation: count a failed call in KnownDelivered, and the failed post is told
// it did act and reached somebody.
func TestAFailedPostElsewhereIsNoWriteElsewhere(t *testing.T) {
	t.Parallel()
	s := trackerSurface()
	asked := turn.ToolReply("work")
	failed := []ledger.Call{{Name: "slack_post_message", Failed: true}}
	if turn.KnownDelivered(failed, s) {
		t.Error("a failed chat post counted as a write elsewhere the engine knows of")
	}
	if !turn.KnownDelivered([]ledger.Call{{Name: "slack_post_message", Failed: true},
		{Name: "slack_post_message"}}, s) {
		t.Error("a retry that succeeded did not count")
	}

	posted := turn.Work{Outcome: turn.OutcomeDelivered, Summary: "posted it", Calls: failed}
	if v := turn.Check(posted, nil, asked, s); v.Correction == "" ||
		strings.Contains(v.Correction, "did act") {
		t.Errorf("Check = %+v, want a correction that claims no act and no write elsewhere", v)
	}
	if override, c := turn.OverrideDone(posted, nil, asked, s); !override ||
		strings.Contains(c, "reached somebody") {
		t.Errorf("override = %v, correction = %q; want the done overturned without saying "+
			"the turn reached somebody", override, c)
	}
}

// A MEET'S ANSWER IS A MEET TOOL'S CALL, NEVER A DELIVERY. A turn a colleague
// in a meet waits on is recorded as answered once it put its words in the
// meet (a message, a leave, a close, an answer to the outcome), never by a
// wait, a read, a failed call or a delivery elsewhere; and speak_in_meet, an
// act, delivers no assignment beside it.
//
// Mutation: count a wait or a read as the meet's answer, count a meet tool as
// a delivery, or answer a meet's turn by construction, and this goes red.
func TestAMeetsAnswerIsAMeetToolsCallNeverADelivery(t *testing.T) {
	t.Parallel()
	s := turn.Surface{Deliveries: map[string]string{"comment_on_work_item": "work"},
		KnownOpenWorld: []string{toolname.SpeakInMeet, toolname.LeaveMeet, toolname.CloseMeet,
			toolname.AnswerMeetOutcome}}
	for _, name := range []string{toolname.SpeakInMeet, toolname.LeaveMeet, toolname.CloseMeet,
		toolname.AnswerMeetOutcome} {
		if !turn.Answered([]ledger.Call{{Name: name}}, s, turn.MeetReply()) {
			t.Errorf("a turn that called %s was recorded as not having answered the meet", name)
		}
	}
	for _, calls := range [][]ledger.Call{
		nil,
		{{Name: toolname.WaitInMeet}, {Name: toolname.ReadMeet}},
		{{Name: toolname.SpeakInMeet, Failed: true}},
		{{Name: "comment_on_work_item"}},
	} {
		if turn.Answered(calls, s, turn.MeetReply()) {
			t.Errorf("%+v was recorded as the meet's answer", calls)
		}
	}
	spoke := []ledger.Call{{Name: toolname.SpeakInMeet}}
	if !turn.Acted(spoke, s) {
		t.Fatal("setup: speak_in_meet is not an act on this surface")
	}
	if turn.DeliveredTo(spoke, s, turn.ToolReply("")) || turn.Answered(spoke, s, turn.ToolReply("")) {
		t.Error("speak_in_meet delivered an assignment")
	}
}

// WHICH ANSWERS EACH ROUND DELIVERED, judged where each is owed: a round sent back
// keeps the answer it gave, a failed post answers nobody, an answer owed anywhere is
// given by any delivery, and rounds folded into a span stand at their first. Each is
// given when the model wrote the last call that gave it, one left out by its tool's
// last, at no time where that is not known; and is the round's own where a call its
// record lists gave it, never a late one alone, nor one left out.
//
// Mutations: read the last round alone, place a span at its last round, take a
// failed or another surface's call for the answer's, a call's start for when it was
// written, the later of two clocks' for both, or a late or left-out call for the
// round's own, and a row below reads otherwise.
func TestEachRoundsAnswersAreKeptByRound(t *testing.T) {
	t.Parallel()
	s := turn.Surface{Catalogue: []string{"slack_post", "jira_comment"},
		Deliveries: map[string]string{"slack_post": "slack", "jira_comment": "jira"}}
	owes := turn.ToolReply("slack").With(turn.ToolReply("jira"))
	minute := func(n int) time.Time { return time.Date(2026, 12, 22, 9, n, 0, 0, time.UTC) }
	call := func(name string, at time.Time) ledger.Call {
		return ledger.Call{Name: name, WrittenAt: at, WrittenClock: "a"}
	}
	failed, approved := call("jira_comment", minute(9)), call("jira_comment", minute(3))
	failed.Failed, approved.Withheld, approved.StartedAt = true, true, minute(9)
	given := func(surface string, at ...time.Time) turn.GivenAnswer {
		out := turn.GivenAnswer{Reply: turn.ToolReply(surface), Own: true}
		for i, one := range at {
			out.Written = append(out.Written, incarnation.Instant{At: one, Clock: string(rune('a' + i))})
		}
		return out
	}
	notOwn := func(a turn.GivenAnswer) turn.GivenAnswer {
		a.Own = false
		return a
	}
	late := call("slack_post", minute(7))
	late.Late = true
	// THE SEAT MOVED: node b's clock is behind node a's.
	moved, unnamed := call("slack_post", minute(1)), call("slack_post", minute(9))
	moved.WrittenClock, unnamed.WrittenClock = "b", ""
	got := turn.AnswersOf([]ledger.Iteration{
		{Iteration: 1, Through: 2, Calls: []ledger.Call{call("slack_post", minute(2)), call("slack_post", minute(1))}},
		{Iteration: 3, Calls: []ledger.Call{failed}},
		{Iteration: 4, Calls: []ledger.Call{approved}},
		{Iteration: 5, Elided: []ledger.Elided{{Name: "slack_post", Digest: "a", Calls: 2, Written: minute(4), WrittenClock: "a"},
			{Name: "slack_post", Digest: "b", Calls: 1}}},
		{Iteration: 6, Elided: []ledger.Elided{{Name: "slack_post", Calls: 1}}},
		{Iteration: 8, Calls: []ledger.Call{call("slack_post", minute(2)), moved, unnamed}},
		{Iteration: 9, Calls: []ledger.Call{late}},
		{Iteration: 10, Calls: []ledger.Call{late, call("slack_post", minute(6))}},
	}, 7, turn.Work{Calls: []ledger.Call{call("jira_comment", minute(5)), call("slack_post", minute(6)), failed}}, s, owes)
	want := []turn.RoundAnswers{
		{Round: 1, Answers: []turn.GivenAnswer{given("slack", minute(2)), given("", minute(2))}},
		{Round: 4, Answers: []turn.GivenAnswer{given("jira", minute(3)), given("", minute(3))}},
		{Round: 5, Answers: []turn.GivenAnswer{notOwn(given("slack", minute(4))), notOwn(given("", minute(4)))}},
		{Round: 6, Answers: []turn.GivenAnswer{notOwn(given("slack")), notOwn(given(""))}},
		{Round: 8, Answers: []turn.GivenAnswer{given("slack", minute(2), minute(1)), given("", minute(2), minute(1))}},
		{Round: 9, Answers: []turn.GivenAnswer{notOwn(given("slack", minute(7))), notOwn(given("", minute(7)))}},
		{Round: 10, Answers: []turn.GivenAnswer{given("slack", minute(7)), given("", minute(7))}},
		{Round: 7, Answers: []turn.GivenAnswer{given("slack", minute(6)), given("jira", minute(5)), given("", minute(6))}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the rounds answered %+v, want %+v", got, want)
	}
}
