package queries_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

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

// unreadStop is a node whose store doesn't say whether somebody stopped email.
type unreadStop struct{}

func (unreadStop) EmailState(context.Context) (engine.EmailState, error) {
	return engine.EmailState{}, coord.ErrUnavailable
}

// EMAIL'S STATUS SAYS WHETHER THERE IS ANY, EVERY REASON WHY NOT, WHO STOPPED IT AND HOW EACH
// SERVER STANDS: a live node that says nothing is there and says so, one that is gone is
// not, and a test's answer comes as its server wrote it. The stop carries the version that
// lifts it, and an entry for the DNS its type, its name and its value apart.
//
// Mutation: leave a node without a record out, or the version off the stop.
func TestTheStatusOfEmailSaysWhyThereIsNoneAndHowEachServerStands(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	leases, fleet := coordmemory.New(), coordmemory.NewFleet()
	for node, mail := range map[string]*coord.MailStatus{
		"node-a": {Carries: 1, State: coord.MailShut, Since: at, Address: "203.0.113.7", Tests: []coord.MailTest{
			{Name: "dns", Answer: coord.MailNo, Said: "Add the MX entry."}, {Name: "builds", Answer: coord.MailYes}}},
		"node-b": nil,
	} {
		lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{Owner: node + ":1", TTL: time.Minute})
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

	got, wire := ask(emailOf{Enabled: true, Off: off, Stop: &coord.EmailStop{By: "jane.doe", ByKind: iam.ActorOperator,
		Reason: "a customer complained", At: at, Version: 7}, Entries: []engine.EmailEntry{{
		Entry:  mailready.Entry{Test: "mx", Type: "MX", Name: "agents.example.com", Value: "10 mx.agents.example.com."},
		Answer: coord.MailNo, Said: "There is none."}}})
	if want := []any{map[string]any{"test": "mx", "type": "MX", "name": "agents.example.com", "value": "10 mx.agents.example.com.",
		"answer": "no", "said": "There is none."}}; !reflect.DeepEqual(wire["entries"], want) {
		t.Errorf("the entries for the DNS are answered as %v, want %v", wire["entries"], want)
	}
	if !got.Enabled || got.On || !slices.Equal(got.Off, off) {
		t.Errorf("a stopped company's status says enabled %t, on %t and %v", got.Enabled, got.On, got.Off)
	}
	if want := map[string]any{"by": "jane.doe", "by_kind": "operator", "reason": "a customer complained",
		"at": "2026-12-27T09:00:00Z", "version": 7.0}; !reflect.DeepEqual(wire["stop"], want) {
		t.Errorf("the stop is answered as %v, want %v", wire["stop"], want)
	}
	want := []queries.EmailNode{
		{Node: "node-a", Said: true, Carries: 1, State: coord.MailShut, Since: at, Address: "203.0.113.7", Tests: []coord.MailTest{
			{Name: "dns", Answer: coord.MailNo, Said: "Add the MX entry."}, {Name: "builds", Answer: coord.MailYes}}},
		{Node: "node-b", State: coord.MailOff, Tests: []coord.MailTest{}},
	}
	if !reflect.DeepEqual(got.Nodes, want) {
		t.Errorf("the servers are %+v, want %+v", got.Nodes, want)
	}

	got, wire = ask(emailOf{Enabled: true})
	if !got.On || wire["stop"] != nil || !reflect.DeepEqual(wire["off"], []any{}) || !reflect.DeepEqual(wire["entries"], []any{}) {
		t.Errorf("a company with email is answered on %t, stop %v, off %v and entries %v", got.On, wire["stop"], wire["off"], wire["entries"])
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
