package queries_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// emailOf is a node that has the company's email stand so.
type emailOf engine.EmailState

func (s emailOf) EmailState(context.Context) (engine.EmailState, error) {
	return engine.EmailState(s), nil
}

func (s emailOf) EmailBudgets(context.Context) ([]engine.EmailBudget, error) { return s.Budgets, nil }

// unreadStop is a node whose store doesn't say whether somebody stopped email.
type unreadStop struct{}

func (unreadStop) EmailState(context.Context) (engine.EmailState, error) {
	return engine.EmailState{}, coord.ErrUnavailable
}

func (unreadStop) EmailBudgets(context.Context) ([]engine.EmailBudget, error) {
	return nil, coord.ErrUnavailable
}

// EMAIL'S STATUS SAYS WHETHER THERE IS ANY, EVERY REASON WHY NOT, WHO STOPPED IT AND HOW EACH
// SERVER STANDS: a live node that says nothing is there and says so, one that is gone is
// not, and a test's answer comes as its server wrote it. One without the role `mail` is told
// from a server that is off, and behind an open door one that takes email from one that doesn't, as one
// that the mail server's name has left, and one that sends any from one that doesn't. While there is no
// email nothing leaves, whatever a server that hasn't heard of it yet says. The stop carries the version
// that lifts it, and an entry for the DNS its type, its name and its value apart.
//
// Mutation: leave a node without a record out, say that whoever has its door open takes email, or sends
// any, leave the version off the stop, or say that emails leave while there are none.
func TestTheStatusOfEmailSaysWhyThereIsNoneAndHowEachServerStands(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	leases, fleet := coordmemory.New(), coordmemory.NewFleet()
	for node, mail := range map[string]*coord.MailStatus{
		"node-a": {Carries: 1, State: coord.MailShut, Since: at, Address: "203.0.113.7", Tests: []coord.MailTest{
			{Name: "dns", Answer: coord.MailNo, Said: "Add the MX entry.", Asked: at}, {Name: "builds", Answer: coord.MailYes}}},
		"node-b": nil,
		"node-c": {Carries: 1, State: coord.MailOpen, Works: true, Tests: []coord.MailTest{{Name: "dns", Answer: coord.MailNo}}},
		"node-d": {Carries: 1, State: coord.MailShut, Works: true, Sends: true, Tests: []coord.MailTest{{Name: "check_second_model", Answer: coord.MailNo}}},
		"node-e": {Carries: 1, State: coord.MailOpen, Works: true, Tests: []coord.MailTest{{Name: "address", Answer: coord.MailNo}}},
	} {
		roles := []string{"data", "mail"}
		if mail == nil {
			roles = []string{"data", "seats"}
		}
		lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{Owner: node + ":1", TTL: time.Minute,
			Meta: map[string]any{"roles": roles}})
		if err != nil || lease == nil {
			t.Fatalf("claim the presence of %s: %v", node, err)
		}
		if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: node, Epoch: lease.Epoch, Mail: mail}); err != nil {
			t.Fatal(err)
		}
	}
	if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: "gone", Epoch: 1,
		Mail: &coord.MailStatus{State: coord.MailOpen}}); err != nil {
		t.Fatal(err)
	}
	off := []engine.EmailOff{{Why: engine.EmailOffStopped, Said: "Email is stopped.", Do: "Lift the stop."}}
	ask := func(s emailOf) (queries.EmailStatus, map[string]any) {
		t.Helper()
		got := askRaw(t, registryOver(t, queries.Sources{Email: s, Coord: leases, NodeStatuses: fleet,
			FleetTime: fleettime.New(nil, nil)}), "email_status", nil)
		var wire map[string]any
		if err := json.Unmarshal(mustJSON(t, got), &wire); err != nil {
			t.Fatal(err)
		}
		return got.(queries.EmailStatus), wire
	}

	got, wire := ask(emailOf{Enabled: true, Off: off, Domain: "agents.example.com", Stop: &coord.EmailStop{By: "jane.doe",
		ByKind: iam.ActorOperator, Reason: "a customer complained", At: at, Version: 7}, Entries: []engine.EmailEntry{{
		Entry:  mailready.Entry{Test: "mx", Type: "MX", Name: "agents.example.com", Value: "10 mx.agents.example.com."},
		Answer: coord.MailNo, Said: "There is none."}}})
	if want := []any{map[string]any{"test": "mx", "type": "MX", "name": "agents.example.com", "value": "10 mx.agents.example.com.",
		"answer": "no", "said": "There is none."}}; !reflect.DeepEqual(wire["entries"], want) {
		t.Errorf("the entries for the DNS are answered as %v, want %v", wire["entries"], want)
	}
	if !got.Enabled || got.On || got.Leaves || !slices.Equal(got.Off, off) || wire["domain"] != "agents.example.com" {
		t.Errorf("a stopped company's status says enabled %t, on %t, that emails leave %t, %v and the domain %v",
			got.Enabled, got.On, got.Leaves, got.Off, wire["domain"])
	}
	if want := map[string]any{"by": "jane.doe", "by_kind": "operator", "reason": "a customer complained",
		"at": "2026-12-27T09:00:00Z", "version": 7.0}; !reflect.DeepEqual(wire["stop"], want) {
		t.Errorf("the stop is answered as %v, want %v", wire["stop"], want)
	}
	want := []queries.EmailNode{
		{Node: "node-a", Server: true, Said: true, Carries: 1, State: coord.MailShut, Since: at, Address: "203.0.113.7", Tests: []coord.MailTest{
			{Name: "dns", Answer: coord.MailNo, Said: "Add the MX entry.", Asked: at}, {Name: "builds", Answer: coord.MailYes}}},
		{Node: "node-b", State: coord.MailOff, Tests: []coord.MailTest{}},
		{Node: "node-c", Server: true, Said: true, Carries: 1, State: coord.MailOpen, Takes: true, Works: true,
			Tests: []coord.MailTest{{Name: "dns", Answer: coord.MailNo}}},
		{Node: "node-d", Server: true, Said: true, Carries: 1, State: coord.MailShut, Works: true, Sends: true,
			Tests: []coord.MailTest{{Name: "check_second_model", Answer: coord.MailNo}}},
		{Node: "node-e", Server: true, Said: true, Carries: 1, State: coord.MailOpen, Works: true,
			Tests: []coord.MailTest{{Name: "address", Answer: coord.MailNo}}},
	}
	if !reflect.DeepEqual(got.Nodes, want) {
		t.Errorf("the servers are %+v, want %+v", got.Nodes, want)
	}
	first := wire["nodes"].([]any)[0].(map[string]any)["tests"]
	if want := []any{map[string]any{"name": "dns", "answer": "no", "said": "Add the MX entry.", "asked": "2026-12-27T09:00:00Z"},
		map[string]any{"name": "builds", "answer": "yes"}}; !reflect.DeepEqual(first, want) {
		t.Errorf("a server's tests are answered as %v, want %v", first, want)
	}

	got, wire = ask(emailOf{Enabled: true})
	if !got.On || wire["leaves"] != true || wire["stop"] != nil || !reflect.DeepEqual(wire["off"], []any{}) || !reflect.DeepEqual(wire["entries"], []any{}) ||
		!reflect.DeepEqual(wire["systems"], []any{}) {
		t.Errorf("a company with email is answered on %t, that emails leave %v, stop %v, off %v, entries %v and systems %v", got.On,
			wire["leaves"], wire["stop"], wire["off"], wire["entries"], wire["systems"])
	}

	// NOTHING IS KNOWN OF A BUDGET is null, and there is none to look at an empty list.
	if way, stands := wire["way_in"]; way != nil || !stands || !reflect.DeepEqual(wire["budgets"], []any{}) {
		t.Errorf("with nothing out of the book the way in is %v and the budgets are %v", way, wire["budgets"])
	}
	seen := &engine.EmailWayIn{Answer: coord.MailYes, Last: at, Said: "They get in."}
	if _, wire = ask(emailOf{Enabled: true, WayIn: seen}); wire["budgets"] != nil ||
		!reflect.DeepEqual(wire["way_in"], map[string]any{"answer": "yes", "last": "2026-12-27T09:00:00Z", "said": "They get in."}) {
		t.Errorf("with budgets nobody can read the way in is %v and the budgets are %v", wire["way_in"], wire["budgets"])
	}
	_, wire = ask(emailOf{Enabled: true, WayIn: seen, Budgets: []engine.EmailBudget{{Agent: "maya", Counts: "sent", Period: "day", ResetsAt: at,
		EmailRoom: engine.EmailRoom{Used: 3, Held: 1, Limit: 5, Left: 1, State: "ok", May: "yes"},
		Shares:    []engine.EmailShare{{Of: "new", Percent: 50, EmailRoom: engine.EmailRoom{Used: 3, Limit: 3, State: "refusing", May: "later", Until: at}}},
		Setting:   "email_budget.sent.day"}}})
	if want := []any{map[string]any{"agent": "maya", "counts": "sent", "period": "day", "resets_at": "2026-12-27T09:00:00Z",
		"used": 3.0, "held": 1.0, "limit": 5.0, "left": 1.0, "state": "ok", "may": "yes",
		"shares": []any{map[string]any{"of": "new", "percent": 50.0, "used": 3.0, "held": 0.0, "limit": 3.0, "left": 0.0, "state": "refusing", "may": "later",
			"until": "2026-12-27T09:00:00Z"}},
		"setting": "email_budget.sent.day"}}; !reflect.DeepEqual(wire["budgets"], want) {
		t.Errorf("the budgets are answered as %v, want %v", wire["budgets"], want)
	}
}

// WHERE NO NODE THAT RUNS CAN BE A MAIL SERVER THE STATUS SAYS SO, with what to do, by the roles of the live
// nodes alone: a node that has only just started has said nothing yet and is a server all the same.
//
// Mutation: go by what the nodes say of email, or say it whatever roles they have.
func TestTheStatusSaysThatThereIsNoMailServer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		roles [][]string
		want  string
	}{
		"no node":                 {nil, engine.EmailNoServer},
		"none with the role":      {[][]string{{"data"}, {"seats"}}, engine.EmailNoServer},
		"one that has the role":   {[][]string{{"seats"}, {"data", "mail"}}, ""},
		"one that has every role": {[][]string{nil}, ""},
	} {
		leases := coordmemory.New()
		for i, roles := range c.roles {
			meta := map[string]any{}
			if roles != nil {
				meta["roles"] = roles
			}
			node := "node-" + strconv.Itoa(i)
			if lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{Owner: node + ":1",
				TTL: time.Minute, Meta: meta}); err != nil || lease == nil {
				t.Fatalf("claim the presence of %s: %v", node, err)
			}
		}
		got := askRaw(t, registryOver(t, queries.Sources{Email: emailOf{Enabled: true}, Coord: leases, NodeStatuses: coordmemory.NewFleet(),
			FleetTime: fleettime.New(nil, nil)}), "email_status", nil).(queries.EmailStatus)
		if got.NoServer != c.want {
			t.Errorf("with %s the status says %q, want %q", name, got.NoServer, c.want)
		}
	}
}

// AN ADMIN READS A SYSTEM'S ADDRESS, which they enter at the system, in person or with a token.
// NOBODY ELSE does, though they may ask how email stands: what Crewlet's own AI reads stays in its
// conversation and its reports, and an address is a credential. They are answered all the rest.
//
// Mutation: answer the systems as the engine has them, or leave a system out where its address is.
func TestAnAdminReadsASystemsAddress(t *testing.T) {
	t.Parallel()
	const address = "system.k7f3q9m2ab@agents.example.com"
	listed := []engine.EmailSystem{{Name: "Bills", From: "billing.example.net", Agent: "maya", Address: address}}
	reg := registryOver(t, queries.Sources{Email: emailOf{Systems: listed}, Coord: coordmemory.New(),
		NodeStatuses: coordmemory.NewFleet(), FleetTime: fleettime.New(nil, nil)})
	person := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson, Login: "jane.doe", Stage: iam.StageActive, Grants: iam.AllGrants}
	assistant, token, advisor, seat := person, person, person, person
	assistant.Via = iam.AssistPrefix + uuid.NewString()
	token.Kind, advisor.Kind, seat.Kind = iam.KindMachine, iam.KindEngine, iam.KindSeat
	for name, c := range map[string]struct {
		p     iam.Principal
		shown bool
	}{
		"a person": {person, true}, "a token": {token, true},
		"their assistant": {assistant, false}, "the engine's own AI": {advisor, false}, "an agent": {seat, false},
	} {
		got, err := reg.Answer(iam.WithPrincipal(t.Context(), c.p), "email_status", nil)
		if err != nil {
			t.Logf("%s is not answered at all: %v", name, err)
			if c.shown {
				t.Errorf("%s can't read how email stands", name)
			}
			continue
		}
		systems := got.(queries.EmailStatus).Systems
		if len(systems) != 1 || systems[0].Name != "Bills" || systems[0].From != "billing.example.net" || systems[0].Agent != "maya" {
			t.Errorf("%s is answered the systems %+v", name, systems)
		}
		if raw := string(mustJSON(t, got)); strings.Contains(raw, address) != c.shown {
			t.Errorf("%s is answered %s, want the address: %t", name, raw, c.shown)
		}
	}
	if listed[0].Address != address {
		t.Error("an answer without the address takes it from everybody after")
	}
}

// WHAT CAN'T BE READ IS NO ANSWER, never a company without a server or without a stop, which
// somebody would take for one they may go on after.
//
// Mutation: answer the servers of a failed listing, or a stop nobody could read, as none.
func TestTheStatusOfEmailIsNoAnswerWhereTheFleetIsUnread(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]queries.Sources{
		"the records": {Email: emailOf{}, Coord: coordmemory.New(), NodeStatuses: unreadableRecords{}},
		"the leases":  {Email: emailOf{}, Coord: unreadableLeases{coordmemory.New()}, NodeStatuses: coordmemory.NewFleet()},
		"the stop":    {Email: unreadStop{}, Coord: coordmemory.New(), NodeStatuses: coordmemory.NewFleet()},
	} {
		s.FleetTime = fleettime.New(nil, nil)
		if got, err := registryOver(t, s).Answer(everyGrant(t), "email_status", nil); err == nil {
			t.Errorf("without %s email_status answered %+v, want no answer", name, got)
		}
	}
}
