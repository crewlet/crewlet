package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// steeredMeet is the meet every steer_meet case names.
var steeredMeet = uuid.MustParse(sweepMeet)

// steeredMeets is the fleet's meets as a person speaks in them: one, holding seats, that
// numbers a message seq or answers err. It counts the reads and keeps what was said.
type steeredMeets struct {
	seats   []string
	seatErr error
	seq     int
	err     error

	reads int
	said  []builtin.MeetSteer
}

func (m *steeredMeets) Seats(context.Context, uuid.UUID) ([]string, error) {
	m.reads++
	return m.seats, m.seatErr
}

func (m *steeredMeets) Steer(_ context.Context, _ uuid.UUID, said builtin.MeetSteer) (int, error) {
	m.said = append(m.said, said)
	return m.seq, m.err
}

// steerMeetTool is steer_meet on the operator catalogue over meets, called as caller with
// the act route's operation key, as [newSteerRig]'s steer_turn is, and decided by the real
// authority table over chart.
func steerMeetTool(t *testing.T, meets builtin.MeetSteers, key string, caller iam.Principal,
	chart authz.Chart) steerRig {

	t.Helper()
	for _, tool := range builtin.OperatorTools(builtin.OperatorDeps{
		SteerMeet: builtin.SteerMeetDeps{Meets: meets, Actor: func(ctx context.Context, turn *turnctx.Turn) (
			builtin.Actor, error) {
			actor, err := builtin.PrincipalActor(ctx, turn)
			actor.WorkKey = key
			return actor, err
		}},
		Authorize: builtin.Decide(chart, fleettime.New(nil, nil)),
	}) {
		if tool.Name() == builtin.SteerMeetTool {
			return steerRig{tool: tool, caller: builtin.OutsideAnyTurn(iam.WithPrincipal(t.Context(), caller))}
		}
	}
	t.Fatal("the operator catalogue serves no steer_meet with meets wired")
	return steerRig{}
}

func steerMeetCall(t *testing.T, rig steerRig, message string) (tools.Result, map[string]any) {
	t.Helper()
	res, err := rig.tool.Call(rig.caller, map[string]any{"meet_id": steeredMeet.String(), "message": message})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var out map[string]any
	if !res.Failed {
		if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
			t.Fatalf("the answer is not JSON: %s", res.Output)
		}
	}
	return res, out
}

// WHAT A PERSON SAYS IN A MEET IS SENT AS THEIRS, under the credential they called with,
// and is pending: it has its number, and each agent reads it at its next step. One that is
// in the meet and may not have reached everyone is unknown, for the same request to be
// sent again.
//
// Mutation: answer an error beside a number as a refusal, or as pending, and this goes red.
func TestSteerMeetSendsTheWordsAsThePerson(t *testing.T) {
	t.Parallel()
	for want, sent := range map[string]error{"pending": nil, "unknown": errors.New("no broker")} {
		meets := &steeredMeets{seq: 7, err: sent}
		res, out := steerMeetCall(t, steerMeetTool(t, meets, requestKey(), operatorCaller, seatLeads), "  use staging ")
		if res.Failed || out["outcome"] != want || out["meet_id"] != steeredMeet.String() || out["seq"] != 7.0 {
			t.Errorf("sent with %v: answered %q, want message 7 %s", sent, res.Output, want)
		}
		if len(meets.said) != 1 || meets.said[0].By != "ops" || meets.said[0].ByKind != iam.ActorHuman ||
			meets.said[0].OperatorID != "session:ops-1" || meets.said[0].Text != "use staging" ||
			meets.said[0].Request == uuid.Nil {
			t.Errorf("sent %+v, want what ops said, through their session", meets.said)
		}
		if meets.reads != 0 {
			t.Errorf("an admin's message read the meet %d times first, want none: they may speak in any", meets.reads)
		}
	}
}

// A RETRY OF ONE REQUEST IS ONE MESSAGE, AND ONLY THEN: the meet knows it by the request's
// own operation key, so two requests are two messages however alike their words, and a call
// whose transport names no operation is a new one every time.
//
// Mutation: make the request's id anew for a call that names its operation, or one fixed id
// for those that name none, and a row flips.
func TestAMeetsMessageSentAgainIsTheSame(t *testing.T) {
	t.Parallel()
	first, second := requestKey(), requestKey()
	for name, c := range map[string]struct {
		keys [2]string
		same bool
	}{
		"one request sent twice":       {[2]string{first, first}, true},
		"two requests":                 {[2]string{first, second}, false},
		"calls that name no operation": {[2]string{"", ""}, false},
	} {
		meets := &steeredMeets{seq: 1}
		for _, key := range c.keys {
			steerMeetCall(t, steerMeetTool(t, meets, key, operatorCaller, seatLeads), "use staging")
		}
		if len(meets.said) != 2 || (meets.said[0].Request == meets.said[1].Request) != c.same {
			t.Errorf("%s: sent %+v, want one request for both: %v", name, meets.said, c.same)
		}
	}
}

// A MEET IS SPOKEN IN BY WHOEVER MAY STEER ONE SEAT IN IT: its lead, however many others
// are in it that they do not lead. Whoever leads nobody, and an agent whatever it holds,
// are refused before the meet is read; the lead of a seat that is not in it after; and
// nothing of a refused caller's is sent. A seat that could not be decided on is said as
// that, not as a refusal, since asked again it may admit.
//
// Mutation: ask for every seat's lead, or answer the last seat's refusal over one that
// could not be decided, and a row flips.
func TestAMeetIsSpokenInByWhoeverMaySteerOneSeatInIt(t *testing.T) {
	t.Parallel()
	agent := iam.Principal{ID: uuid.New(), Kind: iam.KindSeat, Login: "agent-cto", Seat: "agent-cto",
		Stage: iam.StageActive, Grants: iam.AllGrants}
	for name, c := range map[string]struct {
		caller iam.Principal
		chart  authz.Chart
		seats  []string
		reads  int
		want   error
	}{
		"the lead of its last seat":  {boundTo("jane"), seatLeads, []string{"agent-ceo", "swe", "agent-cto"}, 1, nil},
		"the lead of another seat":   {boundTo("jane"), seatLeads, []string{"agent-ceo", "swe"}, 1, builtin.ErrRefused},
		"one who leads nobody":       {boundTo("sam", iam.Apps...), seatLeads, []string{"agent-cto"}, 0, builtin.ErrRefused},
		"an agent holding any grant": {agent, seatLeads, []string{"agent-cto"}, 0, builtin.ErrRefused},
		"a chart that cannot say of one": {boundTo("jane"), unreadLead{seatLeads, "agent-ceo"},
			[]string{"agent-ceo", "swe"}, 1, builtin.ErrUndecidable},
		"a chart that cannot say of one, and leads another": {boundTo("jane"), unreadLead{seatLeads, "agent-ceo"},
			[]string{"agent-ceo", "agent-cto"}, 1, nil},
	} {
		meets := &steeredMeets{seats: c.seats, seq: 1}
		res, _ := steerMeetCall(t, steerMeetTool(t, meets, requestKey(), c.caller, c.chart), "use staging")
		if res.Failed != (c.want != nil) || !errors.Is(res.Cause, c.want) || meets.reads != c.reads {
			t.Errorf("%s: answered %q (%v) after %d reads, want %v after %d", name, res.Output, res.Cause, meets.reads,
				c.want, c.reads)
		}
		if (len(meets.said) == 1) != (c.want == nil) {
			t.Errorf("%s: sent %+v, want it sent %v", name, meets.said, c.want == nil)
		}
	}
}

// unreadLead is a chart that cannot say who leads one seat.
type unreadLead struct {
	leadPairs
	seat string
}

func (u unreadLead) Leads(ctx context.Context, actor, subject string) (bool, error) {
	if subject == u.seat {
		return false, errors.New("the directory did not answer")
	}
	return u.leadPairs.Leads(ctx, actor, subject)
}

// A MESSAGE THE MEET DID NOT TAKE IS REFUSED FOR WHAT IT IS, each in the class its surface
// acts on, and a person is told what to do with their words: one that is over, one that
// has had its messages from people, one nobody has a record of, and one that could not be
// read or written, whose backend's words stay in the log.
//
// Mutation: class a closed meet as not found, or put the error in the sentence, and a row
// flips.
func TestSteerMeetRefusesWhatTheMeetDidNotTake(t *testing.T) {
	t.Parallel()
	const address = "nats://10.0.0.7:4222"
	broken := fmt.Errorf("ask %s: refused", address)
	for name, c := range map[string]struct {
		meets  steeredMeets
		caller iam.Principal
		want   tools.Refusal
		says   string
		person bool
	}{
		"over":    {steeredMeets{err: meet.ErrClosed}, operatorCaller, tools.RefusalNotRunning, "is over", true},
		"full":    {steeredMeets{err: meet.ErrSteersSpent}, operatorCaller, tools.RefusalNotesSpent, "10 messages", true},
		"unknown": {steeredMeets{err: meet.ErrNoMeet}, operatorCaller, tools.RefusalNotFound, "is on record", false},
		"unknown, to a lead": {steeredMeets{seatErr: meet.ErrNoMeet}, boundTo("jane"), tools.RefusalNotFound,
			"is on record", false},
		"not written": {steeredMeets{err: broken}, operatorCaller, tools.RefusalInternalError, "Could not write", false},
		"not read":    {steeredMeets{seatErr: broken}, boundTo("jane"), tools.RefusalInternalError, "Nothing was sent", false},
		"not reachable": {steeredMeets{seatErr: fmt.Errorf("read: %w", coord.ErrUnavailable)}, boundTo("jane"),
			tools.RefusalUnavailable, "Nothing was sent", false},
	} {
		res, _ := steerMeetCall(t, steerMeetTool(t, &c.meets, requestKey(), c.caller, seatLeads), "use staging")
		if !res.Failed || tools.RefusalOf(res) != c.want || !strings.Contains(res.Output, c.says) ||
			strings.Contains(res.Output, address) {
			t.Errorf("a meet %s: answered %s %q, want %s saying %q", name, tools.RefusalOf(res), res.Output, c.want,
				c.says)
		}
		if told := res.PersonRefusal.Person(); (told != "") != c.person {
			t.Errorf("a meet %s: a person is told %q, want a sentence of its own %v", name, told, c.person)
		}
	}
}

// A MESSAGE IS HELD TO WHAT A MEET CARRIES, whole or refused, before anybody is asked for
// it: the longest that reaches a run uncut ([steer.MaxWakeRunes]), counted as the person
// counts it.
//
// Mutation: cut a longer one, count bytes, or read the meet before the message, and this
// goes red.
func TestSteerMeetRefusesABadMessage(t *testing.T) {
	t.Parallel()
	good := map[string]any{"meet_id": steeredMeet.String(), "message": strings.Repeat("é", steer.MaxWakeRunes)}
	for name, c := range map[string]struct {
		arg  string
		is   any
		fits bool
	}{
		"as long as it may be": {fits: true},
		"longer":               {arg: "message", is: strings.Repeat("é", steer.MaxWakeRunes+1)},
		"empty":                {arg: "message", is: "  "},
		"to no meet":           {arg: "meet_id", is: ""},
		"to a name":            {arg: "meet_id", is: "the release"},
	} {
		args := map[string]any{"meet_id": good["meet_id"], "message": good["message"]}
		if c.arg != "" {
			args[c.arg] = c.is
		}
		meets := &steeredMeets{seats: []string{"agent-cto"}, seq: 1}
		rig := steerMeetTool(t, meets, requestKey(), boundTo("jane"), seatLeads)
		res, err := rig.tool.Call(rig.caller, args)
		if err != nil || res.Failed == c.fits || !c.fits && tools.RefusalOf(res) != tools.RefusalInvalid {
			t.Errorf("a message %s: answered %s %q (%v), want it taken %v", name, tools.RefusalOf(res), res.Output, err,
				c.fits)
		}
		if reached := meets.reads+len(meets.said) > 0; reached != c.fits {
			t.Errorf("a message %s: the meet was read %d times and sent %d, want it reached %v", name, meets.reads,
				len(meets.said), c.fits)
		}
	}
}

// THE MEETS ARE A NODE'S OWN SEAM: a surface built without one offers no steer_meet, and an
// agent is never offered it, whatever its surface holds.
//
// Mutation: serve it with no meets, and it is there to fail every call.
func TestSteerMeetIsServedOnlyWhereMeetsAre(t *testing.T) {
	t.Parallel()
	for _, tool := range builtin.OperatorTools(builtin.OperatorDeps{
		Authorize: builtin.Decide(seatLeads, fleettime.New(nil, nil))}) {
		if tool.Name() == builtin.SteerMeetTool {
			t.Error("a surface with no meets serves steer_meet")
		}
	}
	reg := tools.NewRegistry()
	offered, err := builtin.Register(reg, fullDeps(t))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if slices.Contains(offered, builtin.SteerMeetTool) {
		t.Error("an agent is offered steer_meet: it speaks in the meets it is in")
	}
	if a := builtin.AnnotationsFor(builtin.SteerMeetTool); a != builtin.AnnotationsFor(builtin.SteerTurnTool) {
		t.Errorf("steer_meet is annotated %+v, want what steer_turn is", a)
	}
}

// ONE KEY IN TWO MEETS IS TWO MESSAGES: a request is the meet's and the key's.
//
// Mutation: leave the meet out of the request, and one gesture in two meets is one.
func TestOneKeyInTwoMeetsIsTwoMessages(t *testing.T) {
	t.Parallel()
	meets := &steeredMeets{seq: 1}
	rig := steerMeetTool(t, meets, statelog.NewOpID(sweepMeetAt, ""), operatorCaller, seatLeads)
	for _, id := range []uuid.UUID{steeredMeet, uuid.New()} {
		if res, err := rig.tool.Call(rig.caller, map[string]any{"meet_id": id.String(), "message": "x"}); err != nil ||
			res.Failed {
			t.Fatalf("Call: %q, %v", res.Output, err)
		}
	}
	if len(meets.said) != 2 || meets.said[0].Request == meets.said[1].Request {
		t.Errorf("one key in two meets sent %+v, want two requests", meets.said)
	}
}
