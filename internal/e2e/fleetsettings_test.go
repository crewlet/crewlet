package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// ANOTHER NUMBER OF COPIES IS TAKEN WHILE THE COMPANY WORKS, by one request at any node: nobody changes a file or restarts a
// node for it. What is filed meanwhile at each node in turn is taken as ever, and every node has it afterwards.
//
// ONE STREAM STANDS FOR THE REST, which are taken one after another: it comes to one copy, and all of them to three again.
func claimTheFleetTakesAnotherNumberOfCopiesWhileItWorks(t *testing.T, c *cluster) {
	set := func(n *node, copies int) {
		t.Helper()
		status, answer := tierA(t, n, http.MethodPatch, "/fleet/settings",
			map[string]any{"settings": map[string]any{"stream": map[string]any{"replicas": copies}}})
		if status != http.StatusAccepted {
			t.Fatalf("%s answers %d to %d copies: %v", n.id, status, copies, answer)
		}
	}
	looks, filed := 0, []string{}
	// come files a task at every tenth look, until the fleet has come as far as enough says.
	come := func(what string, at *node, enough func(engine.FleetSettingSaid) bool) {
		t.Helper()
		var is engine.FleetSettingSaid
		waitFor(t, what, func() bool {
			if looks++; looks%10 == 0 {
				by := c.nodes[looks/10%len(c.nodes)]
				written, err := operator(t, by).CreateTask(t.Context(), fmt.Sprintf("as-copies-change-%d", looks),
					newTask("ENG", "filed as copies change"), nil)
				switch {
				case err != nil && !errors.Is(err, statelog.ErrUnavailable): // One that is behind says so.
					t.Fatalf("a task filed at %s while copies change: %v", by.id, err)
				case err == nil && written.Outcome != statelog.OutcomeUnknown:
					filed = append(filed, written.Key)
				}
			}
			is = copiesOfTheFleet(t, at)
			return enough(is)
		}, func() string { return fmt.Sprintf("%+v, with %d tasks filed", is, len(filed)) })
	}
	set(c.nodes[0], 1)
	come("a stream to have one copy", c.nodes[1], func(s engine.FleetSettingSaid) bool {
		return s.Value == 1.0 && s.Done > 0
	})
	set(c.nodes[2], len(c.nodes))
	come("every stream to have a copy on each node again", c.nodes[0], func(s engine.FleetSettingSaid) bool {
		return s.Value == float64(len(c.nodes)) && s.Met && s.Done == s.Streams
	})
	if len(filed) == 0 {
		t.Fatal("nothing was filed while the copies changed")
	}
	for m, n := range c.nodes {
		for _, key := range filed {
			if _, err := n.engine.Tracker().Task(t.Context(), key, worklet.DetailWants{},
				statelog.Freshness{Level: statelog.ReadLinearizable}); err != nil {
				t.Errorf("member %d hasn't got %s, which was filed as the copies changed: %v", m, key, err)
			}
		}
	}
}

// copiesOfTheFleet is what n answers of the number of copies that the whole fleet has.
func copiesOfTheFleet(t *testing.T, n *node) engine.FleetSettingSaid {
	t.Helper()
	status, answer := tierA(t, n, http.MethodGet, "/fleet/settings?class=fleet", nil)
	raw, err := json.Marshal(answer["settings"])
	var rows []struct {
		Path  string                   `json:"path"`
		Fleet *engine.FleetSettingSaid `json:"fleet"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &rows)
	}
	for _, row := range rows {
		if row.Path == "stream.replicas" && row.Fleet != nil {
			return *row.Fleet
		}
	}
	t.Fatalf("%s answers %d without the fleet's copies: %v (%v)", n.id, status, answer, err)
	return engine.FleetSettingSaid{}
}

// A NODE WHOSE FILE SAYS ANOTHER NUMBER OF COPIES COMES BACK AS ANY DOES: the streams have what the fleet has, whatever the file
// would have a new one made with.
func claimANodeWhoseFileSaysOtherCopiesComesBack(t *testing.T, c *cluster) {
	const back = 2
	stopAll(c.stops[back : back+1])
	c.stops[back] = teardown{}
	c.boots[back].Stream.Replicas = 1
	var err error
	if c.nodes[back], c.stops[back], err = buildMember(t.Context(), t, &c.boots[back], back, gitlettest.HookCommand(t)); err != nil {
		t.Fatalf("a node whose file says one copy doesn't come back to a fleet that keeps %d: %v", len(c.nodes), err)
	}
	for m, n := range c.nodes {
		waitFor(t, fmt.Sprintf("member %d to be hydrated and see every member live", m), c.whole(t, n))
	}
	if is := copiesOfTheFleet(t, c.nodes[back]); is.Value != float64(len(c.nodes)) || !is.Met {
		t.Errorf("the node that is back says of the fleet's copies %+v", is)
	}
}
