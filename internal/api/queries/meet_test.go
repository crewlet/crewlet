// The meet record and what crossed one meet, read by `meets` and `meet`.

package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/store"
)

// opened is a meet's call, an hour ago: inside the log's window, as every row
// a fixture writes must be.
func meetOpened() time.Time { return time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond) }

// recordMeet opens a meet of caller with seats on the record, as the call
// writes it, after edit has moved it on. A `<seat>/<turn id>` key among seats
// is a run of the caller's seat.
func recordMeet(t *testing.T, s *meet.Store, caller string, seats []string, at time.Time,
	edit func(*meet.Meet)) meet.Meet {

	t.Helper()
	called := make([]meet.Participant, 0, len(seats))
	for _, key := range seats {
		seat, run, err := meet.ParseKey(key)
		if err != nil {
			t.Fatalf("ParseKey: %v", err)
		}
		called = append(called, meet.Participant{Seat: seat, Run: run, Needed: true, State: meet.StateCalled})
	}
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: caller, TurnID: "turn-" + caller},
		Summary: caller + " settles it"}, called, at)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if edit != nil {
		edit(&m)
	}
	if err := s.Create(t.Context(), m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return m
}

// publish writes one of a meet's rows to a node's log, tagged as the writer
// tags it, so the per-meet read finds it by its column.
func publish(t *testing.T, log *store.EventLog, id string, at time.Time, e interface{ EventType() string }) {
	t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(t.Context(), store.EventRecord{ID: id, Type: e.EventType(), Category: "meet",
		Time: at, Tags: store.ExtractTags(raw), Payload: raw}); err != nil {
		t.Fatalf("append %s: %v", id, err)
	}
}

// A MEET IS READ WHOLE, ACROSS THE FLEET, IN ITS OWN ORDER.
//
// Its rows are split across data nodes whose clocks are not its order: the
// meet numbers every message (`seq`). The record says who was called, where
// each stands and who is done with the outcome, a run of the caller's seat by
// its turn id and in its own right; the rows say what was said, which the record
// keeps no words of, and which message a person sent, whom no participant is.
//
// Mutation: read the rows from the asker's store alone, order the messages by
// time, drop what a message is in its meet, leave out who is done or which message the
// outcome is, drop a run's turn id, give a run its seat's word, or serve a person's
// message as a participant's, and a case fails.
func TestAMeetIsReadWholeAcrossTheFleetInItsOwnOrder(t *testing.T) {
	t.Parallel()
	fleet, a, b := twoNodes(t)
	records := meet.NewStore(coordmemory.NewFleet())
	at := meetOpened()
	m := recordMeet(t, records, "lead", []string{"eng", "qa", "lead/turn-lead-2"}, at, func(m *meet.Meet) {
		m.Participants[1].State, m.Participants[1].How, m.Participants[1].TurnID = meet.StateJoined,
			meet.HowRun, "turn-eng"
		m.Participants[2].State, m.Participants[2].Reason = meet.StateDeclined, meet.ReasonConversationHeld
		m.Participants[3].State, m.Participants[3].How = meet.StateJoined, meet.HowRun
		m.Outcome = &meet.Outcome{Seq: 5, By: "lead", At: at.Add(6 * time.Minute)}
		m.Participants[0].Done, m.Participants[1].Done = 5, 5
		m.ClosedAt, m.ClosedBy, m.CloseReason = at.Add(10*time.Minute), "lead", meet.CloseOutcome
	})
	other := uuid.New()
	// Message 1 is written LATER by node-b's clock than message 2 by node-a's.
	publish(t, b, "said-1", at.Add(3*time.Minute), types.MeetMessageSent{MeetID: m.ID, Seq: 1, Sender: "lead",
		To: []string{"eng"}, Content: "can we ship friday?", AsksAnswer: true, TurnID: "turn-lead"})
	publish(t, a, "said-2", at.Add(time.Minute), types.MeetMessageSent{MeetID: m.ID, Seq: 2, Sender: "eng",
		Content: "not without the rollback", TurnID: "turn-eng"})
	publish(t, a, "said-3", at.Add(4*time.Minute), types.MeetMessageSent{MeetID: m.ID, Seq: 3,
		Content: "qa could not join"})
	publish(t, b, "said-4", at.Add(5*time.Minute), types.MeetMessageSent{MeetID: m.ID, Seq: 4,
		Sender: "lead/turn-lead-2", To: []string{"eng"}, Content: "the rollback is merged", TurnID: "turn-lead-2"})
	publish(t, a, "put", at.Add(6*time.Minute), types.MeetMessageSent{MeetID: m.ID, Seq: 5, Sender: "lead",
		Content: "ship monday, rollback first", Kind: types.MeetKindOutcome, TurnID: "turn-lead"})
	publish(t, b, "missing", at.Add(7*time.Minute), types.MeetMessageSent{MeetID: m.ID, Seq: 6,
		Sender: "lead/turn-lead-2", Content: "monday is a freeze", Kind: types.MeetKindMissing, TurnID: "turn-lead-2"})
	publish(t, b, "done", at.Add(8*time.Minute), types.MeetDone{MeetID: m.ID, Seat: "eng", OutcomeSeq: 5,
		TurnID: "turn-eng"})
	publish(t, a, "steered", at.Add(9*time.Minute), types.MeetMessageSent{MeetID: m.ID, Seq: 7, Sender: "ada",
		SenderKind: iam.ActorHuman, Content: "the freeze is lifted"})
	publish(t, b, "closed", at.Add(10*time.Minute), types.MeetClosed{MeetID: m.ID, ClosedBy: "lead",
		CloseReason: string(meet.CloseOutcome), OutcomeSeq: 5, Without: []string{"lead/turn-lead-2"}, MessageCount: 7})
	publish(t, a, "elsewhere", at.Add(2*time.Minute), types.MeetMessageSent{MeetID: other, Seq: 1,
		Sender: "pm", Content: "another meet"})

	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet, Meets: records})
	got := askRaw(t, r, "meet", map[string]any{"id": m.ID.String()}).(queries.MeetAnswer)

	if !got.Coverage.Complete || len(got.Coverage.Nodes) != 2 || got.Cut {
		t.Errorf("coverage %+v (cut %v), want both nodes, complete and uncut", got.Coverage, got.Cut)
	}
	var seqs []int
	var from, people, kinds []string
	for _, msg := range got.Messages {
		seqs, from, kinds = append(seqs, msg.Seq), append(from, msg.From), append(kinds, msg.Kind)
		if msg.FromKind != "" {
			people = append(people, msg.FromKind+" "+msg.From)
		}
		if msg.To == nil {
			t.Errorf("message %d's to is null, which the wire declares a list", msg.Seq)
		}
	}
	if !slices.Equal(seqs, []int{1, 2, 3, 4, 5, 6, 7}) ||
		!slices.Equal(from, []string{"lead", "eng", "", "lead/turn-lead-2", "lead", "lead/turn-lead-2", "ada"}) {
		t.Fatalf("messages %v from %v, want 1 to 7 from lead, eng, the engine, lead's run, lead, its run and ada",
			seqs, from)
	}
	if !slices.Equal(people, []string{"human ada"}) {
		t.Errorf("the messages people sent are %v, want ada's alone", people)
	}
	if !slices.Equal(kinds, []string{"", "", "", "", "outcome", "missing", ""}) ||
		got.Messages[4].Words != "ship monday, rollback first" {
		t.Errorf("the messages are %q, the fifth saying %q; want lead's outcome fifth, then what is missing", kinds,
			got.Messages[4].Words)
	}
	if got.Meet == nil || !got.Available {
		t.Fatalf("the record answered %+v (available %v), want the meet", got.Meet, got.Available)
	}
	byseat := map[string]queries.MeetParticipant{}
	for _, p := range got.Meet.Participants {
		key := p.Seat
		if p.Run != "" {
			key += "/" + p.Run
		}
		byseat[key] = p
	}
	if run := byseat["lead/turn-lead-2"]; run.Seat != "lead" || run.Done || !byseat["lead"].Done {
		t.Errorf("lead's run %+v beside lead %+v, want the run named by its turn id and not done, "+
			"and lead itself done", run, byseat["lead"])
	}
	if want := (queries.MeetOutcome{Seq: 5, By: "lead", At: got.Messages[4].At}); got.Meet.Outcome == nil ||
		*got.Meet.Outcome != want {
		t.Errorf("the outcome is %+v, want %+v", got.Meet.Outcome, want)
	}
	if !byseat["eng"].Done || byseat["qa"].Done || byseat["qa"].Reason != "conversation_held" ||
		got.Meet.CloseReason != "outcome" || got.Meet.Status != "closed" {
		t.Errorf("the record as served: %+v, want eng done, qa declined on conversation_held and not done, "+
			"closed on an outcome", got.Meet)
	}
}

// A MEET SAYS WHAT IT IS ABOUT BY THE KEY PEOPLE KNOW, never the id the record
// keeps: the page draws the words it is given, and links by the id.
//
// Mutation: name the work by its id, or name it by the key of an item that is
// not the meet's work.
func TestAMeetNamesItsWorkByItsKey(t *testing.T) {
	t.Parallel()
	about := func(work meet.Ref, item *types.WorkItem) *named.Ref {
		records := meet.NewStore(coordmemory.NewFleet())
		m := recordMeet(t, records, "lead", []string{"eng"}, meetOpened(), func(m *meet.Meet) {
			m.Work, m.WorkItem = work, item
		})
		r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Meets: records})
		got := askRaw(t, r, "meets", map[string]any{"state": "all"}).(queries.MeetsAnswer)
		if len(got.Meets) != 1 || got.Meets[0].ID != m.ID.String() {
			t.Fatalf("listed %+v, want the one meet", got.Meets)
		}
		return got.Meets[0].Work
	}
	item := &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-7", Project: "ENG"}
	for name, c := range map[string]struct {
		work meet.Ref
		item *types.WorkItem
		want *named.Ref
	}{
		"its item": {meet.Ref{Kind: named.WorkItem, ID: "t-1"}, item,
			&named.Ref{Kind: named.WorkItem, ID: "t-1", Text: "ENG-7"}},
		"another object": {meet.Ref{Kind: named.Page, ID: "p-1"}, item,
			&named.Ref{Kind: named.Page, ID: "p-1", Text: "p-1"}},
		"nothing": {meet.Ref{}, nil, nil},
	} {
		if got := about(c.work, c.item); (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: the meet is about %+v, want %+v", name, got, c.want)
		}
	}
}

// A MEET SAYS WHERE ITS OUTCOME WAS POSTED IN THE WORDS PEOPLE KNOW THE PLACE
// BY, which the post's own row holds and the record does not: the row's where it
// is of the place the record names, else the key of the meet's own task, else
// the id.
//
// Mutation: leave the place's words to the record, or take them from a row of
// another place.
func TestAMeetNamesWhereItsOutcomeWasPosted(t *testing.T) {
	t.Parallel()
	task, page := meet.Ref{Kind: named.WorkItem, ID: "t-1"}, meet.Ref{Kind: named.Page, ID: "p-1"}
	for name, c := range map[string]struct {
		posted meet.Ref
		rows   []named.Ref
		want   named.Ref
	}{
		"its row": {page, []named.Ref{named.PageRef("p-1", "Release plan")}, named.PageRef("p-1", "Release plan")},
		"moved since its first row": {task, []named.Ref{named.PageRef("p-1", "Release plan"),
			named.Item("t-1", "ENG-7")}, named.Item("t-1", "ENG-7")},
		"another place's row":  {page, []named.Ref{named.PageRef("p-2", "Launch notes")}, named.PageRef("p-1", "p-1")},
		"its own task, no row": {task, nil, named.Item("t-1", "ENG-7")},
	} {
		fleet, a, _ := twoNodes(t)
		records := meet.NewStore(coordmemory.NewFleet())
		at := meetOpened()
		m := recordMeet(t, records, "lead", []string{"eng"}, at, func(m *meet.Meet) {
			m.Work, m.WorkItem = task, &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-7", Project: "ENG"}
			m.ClosedAt, m.ClosedBy, m.CloseReason = at.Add(time.Minute), "lead", meet.CloseOutcome
			m.OutcomePosted = &c.posted
		})
		for i, on := range c.rows {
			publish(t, a, "posted-"+on.ID, at.Add(time.Duration(i+2)*time.Minute),
				types.MeetOutcomePosted{MeetID: m.ID, Seat: "lead", On: on, TurnID: "turn-lead"})
		}
		r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet, Meets: records})
		got := askRaw(t, r, "meet", map[string]any{"id": m.ID.String()}).(queries.MeetAnswer)
		if got.Meet == nil || got.Meet.OutcomePosted == nil || *got.Meet.OutcomePosted != c.want {
			t.Errorf("%s: the meet says its outcome was posted on %+v, want %+v", name, got.Meet, c.want)
		}
	}
}

// brokenMeets is a record that cannot be read.
type brokenMeets struct{}

var errRecordDown = errors.New("the coordination store did not answer")

func (brokenMeets) OpenMeets(context.Context) ([]meet.Meet, error) { return nil, errRecordDown }
func (brokenMeets) AllMeets(context.Context) ([]meet.Meet, error)  { return nil, errRecordDown }
func (brokenMeets) Get(context.Context, uuid.UUID) (meet.Meet, error) {
	return meet.Meet{}, errRecordDown
}

// A MEET'S RECORD AND ITS ROWS ARE ANSWERED APART.
//
// The record is purged a week after the close and the log keeps thirty days,
// so a meet the record no longer holds still has its words, and a record this
// node could not read is not a meet that never was: `meet: null` beside the
// rows, or `available: false` with the reason beside them.
//
// Mutation: answer a missing meet as an error or with no rows, or a record
// that could not be read as missing, and a case fails.
func TestAMeetsRecordAndItsRowsAreAnsweredApart(t *testing.T) {
	t.Parallel()
	fleet, a, _ := twoNodes(t)
	id := uuid.New()
	publish(t, a, "said", meetOpened(), types.MeetMessageSent{MeetID: id, Seq: 1, Sender: "lead",
		Content: "still here"})
	for _, c := range []struct {
		name      string
		records   queries.MeetRecords
		available bool
	}{
		{"purged", meet.NewStore(coordmemory.NewFleet()), true},
		{"unread", brokenMeets{}, false},
	} {
		r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet, Meets: c.records})
		got := askRaw(t, r, "meet", map[string]any{"id": id.String()}).(queries.MeetAnswer)
		if got.Meet != nil || got.Available != c.available || (got.Note != "") == c.available {
			t.Errorf("%s: meet %+v, available %v, note %q; want no meet, available %v, a note only when "+
				"the record was not read", c.name, got.Meet, got.Available, got.Note, c.available)
		}
		if len(got.Messages) != 1 || got.Messages[0].Words != "still here" {
			t.Errorf("%s: messages %+v, want the log's one", c.name, got.Messages)
		}
	}
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet,
		Meets: meet.NewStore(coordmemory.NewFleet())})
	if _, err := r.Answer(everyGrant(t), "meet", map[string]any{"id": "ENG-4"}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("an id that is no meet's answered %v, want ErrBadParams", err)
	}
}

// undecidedChart is a [leadsChart] that cannot place the seats it names.
type undecidedChart struct {
	leadsChart
	unplaced []string
}

func (c undecidedChart) Leads(ctx context.Context, actor, subject string) (bool, error) {
	if slices.Contains(c.unplaced, subject) {
		return false, authz.ErrNoChart
	}
	return c.leadsChart.Leads(ctx, actor, subject)
}

// A MEET IS READ BY THE TRAIL OF ANY SEAT IT NAMES: an admin, and the lead of one that
// called it or was called, joined or not, holding no app. That seat reads all of it.
//
// A record that is gone, or that names nobody a caller leads, refuses them in the same
// words, naming admin: an admin still reads what the log holds. One that cannot be read,
// or a seat this node cannot place, is unavailable and never a refusal, unless another
// seat admits the caller or they lead nobody at all.
//
// Mutations, each red: decide on the caller's seat alone, or on those that joined; ask
// that every seat's trail be theirs; read the record before the caller is known to lead
// anybody; answer a lead from the rows of a purged meet.
func TestAMeetIsReadByTheTrailOfASeatItNames(t *testing.T) {
	t.Parallel()
	fleet, a, _ := twoNodes(t)
	held := meet.NewStore(coordmemory.NewFleet())
	at := meetOpened()
	m := recordMeet(t, held, "lead", []string{"eng", "qa", "ops"}, at, func(m *meet.Meet) {
		m.Participants[1].State, m.Participants[2].State = meet.StateJoined, meet.StateLeft
		m.Participants[3].State, m.Participants[3].Reason = meet.StateDeclined, meet.ReasonConversationHeld
	})
	publish(t, a, "said", at.Add(time.Minute), types.MeetMessageSent{MeetID: m.ID, Seq: 1, Sender: "lead",
		Content: "can we ship friday?", TurnID: "turn-lead"})
	gone := meet.NewStore(coordmemory.NewFleet())
	leads := func(seat string) leadsChart { return leadsChart{lead: "ana", report: seat} }
	for _, c := range []struct {
		name    string
		caller  context.Context
		records queries.MeetRecords
		chart   authz.Chart
		// record is whether the answer holds the record beside the one message.
		record  bool
		refused bool
		err     error
	}{
		{"an admin", asGrants(t, "", iam.GrantAdmin), held, flatChart{}, true, false, nil},
		{"a member's lead, holding no app", asSeat(t, "ana"), held, leads("eng"), true, false, nil},
		{"the lead of one that left", asSeat(t, "ana"), held, leads("qa"), true, false, nil},
		{"the lead of one that declined", asSeat(t, "ana"), held, leads("ops"), true, false, nil},
		{"the lead of the one that called it", asSeat(t, "ana"), held, leads("lead"), true, false, nil},
		{"the lead of a seat not called", asSeat(t, "ana"), held, leads("pm"), false, true, nil},
		{"every app, leading nobody", asSeat(t, "ana", iam.Apps...), held, flatChart{}, false, true, nil},
		{"an admin, once it is purged", asGrants(t, "", iam.GrantAdmin), gone, flatChart{}, false, false, nil},
		{"a member's lead, once it is purged", asSeat(t, "ana"), gone, leads("eng"), false, true, nil},
		{"an admin, on a record that cannot be read", asGrants(t, "", iam.GrantAdmin), brokenMeets{}, flatChart{},
			false, false, nil},
		{"a lead, on a record that cannot be read", asSeat(t, "ana"), brokenMeets{}, leads("eng"), false, false,
			queries.ErrUnavailable},
		{"leading nobody, on a record that cannot be read", asSeat(t, "ana"), brokenMeets{}, flatChart{}, false,
			true, nil},
		{"on a node with no chart yet", asSeat(t, "ana"), held, authz.NoChart{}, false, false,
			queries.ErrUnavailable},
		{"a member's lead, another member not placed yet", asSeat(t, "ana"), held,
			undecidedChart{leads("eng"), []string{"lead", "qa"}}, true, false, nil},
		{"a lead of none it can place, one member not placed yet", asSeat(t, "ana"), held,
			undecidedChart{leads("pm"), []string{"eng"}}, false, false, queries.ErrUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet, Meets: c.records,
				Chart: c.chart})
			got, err := r.Answer(c.caller, "meet", map[string]any{"id": m.ID.String()})
			var refusal *queries.Refusal
			switch {
			case c.err != nil:
				if !errors.Is(err, c.err) {
					t.Fatalf("answered %v, want %v", err, c.err)
				}
			case c.refused:
				if !errors.As(err, &refusal) || refusal.What != "meet" ||
					!slices.Equal(refusal.Grants, []iam.Grant{iam.GrantAdmin}) {
					t.Fatalf("answered %v, want a refusal of the meet naming [admin]", err)
				}
			default:
				ans, ok := got.(queries.MeetAnswer)
				if err != nil || !ok || (ans.Meet != nil) != c.record || len(ans.Messages) != 1 {
					t.Fatalf("answered %+v, %v; want the record %v beside its one message", got, err, c.record)
				}
			}
		})
	}
}

// WHAT A MEET IS ABOUT, AND WHERE ITS OUTCOME WENT, ARE THEIR APP'S to show: a lead
// reads their agent's meets whether or not they use Worklet, and a meet is no way into
// it (ADR-0033). The same lead holding the app is shown both, in the list and on the
// meet's page, whose words for the place come from the log.
//
// Mutation: show an object by any app the reader holds, mask only one of the two, or
// only one of the two answers.
func TestAMeetNamesAnObjectOnlyToItsApp(t *testing.T) {
	t.Parallel()
	chart := leadsChart{lead: "ana", report: "eng"}
	for kind, app := range map[named.Kind]iam.Grant{
		named.WorkItem: iam.GrantWorklet, named.Page: iam.GrantDoclet, named.Change: iam.GrantGitlet,
		named.Commit: iam.GrantGitlet, named.Repository: iam.GrantGitlet, named.Room: iam.GrantChatlet, named.Turn: "",
	} {
		fleet, a, _ := twoNodes(t)
		records := meet.NewStore(coordmemory.NewFleet())
		at := meetOpened()
		m := recordMeet(t, records, "lead", []string{"eng"}, at, func(m *meet.Meet) {
			m.Participants[1].State = meet.StateJoined
			m.Work, m.OutcomePosted = meet.Ref{Kind: kind, ID: "o-1"}, &meet.Ref{Kind: kind, ID: "o-2"}
			m.ClosedAt, m.ClosedBy, m.CloseReason = at.Add(time.Minute), "lead", meet.CloseOutcome
		})
		publish(t, a, "posted", at.Add(2*time.Minute), types.MeetOutcomePosted{MeetID: m.ID, Seat: "lead",
			On: named.Ref{Kind: kind, ID: "o-2", Text: "The place"}, TurnID: "turn-lead"})
		r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet, Meets: records,
			Chart: chart})
		others := slices.DeleteFunc(slices.Clone(iam.Apps), func(g iam.Grant) bool { return g == app })
		var alone []iam.Grant
		if app != "" {
			alone = []iam.Grant{app}
		}
		for _, tc := range []struct {
			holding []iam.Grant
			shown   bool
		}{{others, app == ""}, {alone, true}} {
			ctx := asSeat(t, "ana", tc.holding...)
			listed, err := r.Answer(ctx, "meets", map[string]any{"seat": "eng", "state": "all"})
			if err != nil {
				t.Fatalf("meets: %v", err)
			}
			read, err := r.Answer(ctx, "meet", map[string]any{"id": m.ID.String()})
			if err != nil {
				t.Fatalf("meet: %v", err)
			}
			for what, row := range map[string]queries.MeetRow{"the list": listed.(queries.MeetsAnswer).Meets[0],
				"its page": *read.(queries.MeetAnswer).Meet} {
				if (row.Work != nil) != tc.shown || (row.OutcomePosted != nil) != tc.shown {
					t.Errorf("a %s, to a lead holding %v: %s names %+v and %+v, want both named: %v", kind, tc.holding,
						what, row.Work, row.OutcomePosted, tc.shown)
				}
			}
		}
	}
}

// THE RECORD IS LISTED BY STATE AND BY SEAT, the most recently active first.
//
// Open is the default, what a person opening Live › Meets is asking about; a
// closed meet stays listable to its purge; a seat is in a meet it called or
// was called to; the newest are kept when the page is cut, and the cut said.
//
// Mutation: list from OpenMeets for every state, miss the caller, sort by
// opening, or answer a record that could not be read as none, and a case
// fails.
func TestTheMeetRecordIsListedByStateAndSeatNewestFirst(t *testing.T) {
	t.Parallel()
	records := meet.NewStore(coordmemory.NewFleet())
	at := meetOpened()
	active := func(minutes int) func(*meet.Meet) {
		return func(m *meet.Meet) { m.LastAt = at.Add(time.Duration(minutes) * time.Minute) }
	}
	// Opened after busy, and quieter since: the order is activity, not opening.
	quiet := recordMeet(t, records, "lead", []string{"eng"}, at.Add(time.Minute), active(2))
	busy := recordMeet(t, records, "pm", []string{"qa"}, at, active(5))
	done := recordMeet(t, records, "ops", []string{"eng"}, at, func(m *meet.Meet) {
		m.LastAt, m.ClosedAt, m.CloseReason = at.Add(3*time.Minute), at.Add(4*time.Minute), meet.CloseIdle
	})
	listed := func(params map[string]any) queries.MeetsAnswer {
		t.Helper()
		r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Meets: records})
		return askRaw(t, r, "meets", params).(queries.MeetsAnswer)
	}
	ids := func(ans queries.MeetsAnswer) []string {
		out := []string{}
		for _, m := range ans.Meets {
			out = append(out, m.ID)
		}
		return out
	}
	for _, c := range []struct {
		name   string
		params map[string]any
		want   []meet.Meet
		cut    bool
	}{
		{"the default", nil, []meet.Meet{busy, quiet}, false},
		{"closed", map[string]any{"state": "closed"}, []meet.Meet{done}, false},
		{"all", map[string]any{"state": "all"}, []meet.Meet{busy, done, quiet}, false},
		{"a called seat", map[string]any{"state": "all", "seat": "eng"}, []meet.Meet{done, quiet}, false},
		{"its caller", map[string]any{"seat": "pm"}, []meet.Meet{busy}, false},
		{"one page", map[string]any{"state": "all", "limit": 1}, []meet.Meet{busy}, true},
	} {
		got := listed(c.params)
		want := []string{}
		for _, m := range c.want {
			want = append(want, m.ID.String())
		}
		if !got.Available || !slices.Equal(ids(got), want) || got.Truncated != c.cut {
			t.Errorf("%s: listed %v (truncated %v), want %v (truncated %v)", c.name, ids(got), got.Truncated,
				want, c.cut)
		}
	}

	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Meets: brokenMeets{}})
	got := askRaw(t, r, "meets", nil).(queries.MeetsAnswer)
	if got.Available || got.Note == "" || got.Meets == nil || len(got.Meets) != 0 {
		t.Errorf("an unread record answered %+v, want unavailable with its reason and an empty list", got)
	}
	if _, err := r.Answer(everyGrant(t), "meets", map[string]any{"state": "stale"}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("an unknown state answered %v, want ErrBadParams", err)
	}
}
