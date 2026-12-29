package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A NODE IS TAKEN OUT BY ONE REQUEST AND HAD BACK BY ANOTHER, while the company works, and the fleet sees to all the rest: neither the
// broker nor a state log counts it once it is down, each stream goes on with the two copies that are left, so that whoever is hired gets a
// mailbox, whatever starts the node then finds that it is to stay out, and once somebody has it back it catches up with what was filed meanwhile.
//
// Mutation: leave it to the broker's servers, or to the logs, to count it; leave the streams asking for three copies; have it join before it
// asks; or forget it once it is out.
func claimANodeIsTakenOutAndHadBack(t *testing.T, c *cluster) {
	const goes = fleetSize - 1
	gone, stay := c.nodes[goes].id, c.nodes[:goes]
	ask := func(n *node, path string, want int) {
		t.Helper()
		if status, answer := tierA(t, n, http.MethodPost, path, nil); status != want {
			t.Fatalf("%s answers %s with %d, want %d: %v", n.id, path, status, want, answer)
		}
	}
	work := &filing{at: stay, title: "filed as a node is taken out"}
	// until has people file tasks until the removals on record are as is has them.
	until := func(what string, is func([]engine.NodeRemovalView) bool) {
		t.Helper()
		var said []engine.NodeRemovalView
		var err error
		waitFor(t, what, func() bool {
			work.look(t)
			said, err = removalsOf(t, stay[1])
			return err == nil && is(said)
		}, func() string {
			return fmt.Sprintf("removals %+v (%v), with %d tasks filed", said, err, len(work.filed))
		})
	}

	ask(stay[1], "/fleet/remove/"+gone+"?dry_run=true", http.StatusOK)
	if said, err := removalsOf(t, stay[0]); err != nil || len(said) != 0 {
		t.Fatalf("with nothing but the question asked the fleet has %+v removed (%v)", said, err)
	}
	ask(stay[0], "/fleet/remove/"+gone+"?confirm="+gone, http.StatusAccepted)
	until(gone+" to be told to go down", func([]engine.NodeRemovalView) bool {
		select {
		case <-c.nodes[goes].engine.DownAsked():
			return true
		default:
			return false
		}
	})
	stopAll(c.stops[goes : goes+1]) // As the program that runs it does then.
	c.stops[goes] = teardown{}
	until(gone+" to be out", func(said []engine.NodeRemovalView) bool {
		return len(said) == 1 && said[0].Node == gone && said[0].Step == coord.RemovalOut
	})
	countedBy(t, stay, gone, false)
	var copies engine.FleetSettingSaid
	waitFor(t, "each stream to ask for the two copies that are left", func() bool {
		copies = settingsOfTheFleet(t, stay[1])[copiesPath]
		return string(copies.Is) == "2" && strings.Contains(copies.Waits, "the broker has 2 servers")
	}, func() string { return fmt.Sprintf("copies %+v", copies) })
	hired, queue := uuid.New(), stay[1].engine.Backends().Queue
	if _, err := queue.EnsureSubscription(t.Context(), topics.AgentInbox(hired), topics.AgentInboxGroup(hired)); err != nil {
		t.Errorf("with %s out, whoever is hired gets no mailbox: %v", gone, err)
	}
	if _, err := queue.DeleteSubscription(t.Context(), topics.AgentInbox(hired), topics.AgentInboxGroup(hired)); err != nil {
		t.Error(err)
	}

	started := func() (*node, teardown, error) {
		return buildMember(t.Context(), t, &c.boots[goes], goes, gitlettest.HookCommand(t), c.outside.of(goes))
	}
	_, begun, err := started()
	stopAll([]teardown{begun})
	if _, out := errors.AsType[*engine.NodeRemoved](err); !out {
		t.Fatalf("whatever starts a node that was taken out has it end with %v", err)
	}
	countedBy(t, stay, gone, false)

	ask(stay[1], "/fleet/readmit/"+gone+"?confirm="+gone, http.StatusAccepted)
	if c.nodes[goes], c.stops[goes], err = started(); err != nil {
		t.Fatalf("somebody had it back, and it starts with %v", err)
	}
	until("nobody to be removed any more", func(said []engine.NodeRemovalView) bool { return len(said) == 0 })
	for m, n := range c.nodes {
		waitFor(t, fmt.Sprintf("member %d to be hydrated and see every member live", m), c.whole(t, n))
	}
	work.isOn(t, c.nodes)
}

// removalsOf is what n answers of the nodes that somebody removed.
func removalsOf(t *testing.T, n *node) ([]engine.NodeRemovalView, error) {
	t.Helper()
	status, answer := tierA(t, n, http.MethodGet, "/fleet", nil)
	raw, err := json.Marshal(answer["removals"])
	var said []engine.NodeRemovalView
	if err == nil {
		err = json.Unmarshal(raw, &said)
	}
	if status != http.StatusOK {
		err = fmt.Errorf("%s answers %d: %v", n.id, status, answer)
	}
	return said, err
}

// countedBy holds each of nodes to counting id, or not, among the broker's servers that have to agree and among those that the state logs
// wait for.
func countedBy(t *testing.T, nodes []*node, id string, want bool) {
	t.Helper()
	for _, n := range nodes {
		var view engine.BrokerView
		var err error
		counted, evicted := !want, want
		waitFor(t, fmt.Sprintf("%s to count %s: %t", n.id, id, want), func() bool {
			if view, err = n.engine.FleetBroker().List(t.Context()); err != nil || view.Group == nil {
				return false
			}
			report, _ := n.engine.RetentionReport(t.Context())
			at := slices.IndexFunc(report.Nodes, func(r statelog.NodeReport) bool { return r.NodeID == id })
			counted, evicted = view.Group.Counts(raftpeer.IDOf(id)), at >= 0 && report.Nodes[at].Evicted != nil
			return counted == want && evicted == !want
		}, func() string {
			return fmt.Sprintf("the broker counts it: %t of %+v (%v), the logs have it evicted: %t", counted, view.Group, err, evicted)
		})
	}
}
