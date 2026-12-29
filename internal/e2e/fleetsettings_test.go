package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

const copiesPath, trackerSizePath = "stream.replicas", "stream.tracker_log_max_bytes"

// THE FLEET TAKES OTHER SETTINGS WHILE THE COMPANY WORKS, by one request at any node: nobody changes a file or restarts a node
// for it. What is filed meanwhile at each node in turn is taken as ever, and every node has it afterwards.
//
// ONE STREAM STANDS FOR THE REST as the copies change, which are taken one after another: it comes to one copy, and all of
// them to three again. The tracker's log, to which the tasks go, gets another size meanwhile and then its own again.
func claimTheFleetTakesOtherSettingsWhileItWorks(t *testing.T, c *cluster) {
	var was float64
	waitFor(t, "the fleet to say how large the tracker's log may get", func() bool {
		return json.Unmarshal(settingsOfTheFleet(t, c.nodes[1])[trackerSizePath].Is, &was) == nil && was > 0
	})
	set := func(n *node, copies int, size float64) {
		t.Helper()
		status, answer := tierA(t, n, http.MethodPatch, "/fleet/settings", map[string]any{"settings": map[string]any{
			"stream": map[string]any{"replicas": copies, "tracker_log_max_bytes": size}}})
		if status != http.StatusAccepted {
			t.Fatalf("%s answers %d to %d copies and a tracker's log of %.0f bytes: %v", n.id, status, copies, size, answer)
		}
	}
	work := &filing{at: c.nodes, title: "filed as settings change"}
	// come has people file tasks until the fleet has come as far as enough says.
	come := func(what string, at *node, enough func(copies, size engine.FleetSettingSaid) bool) {
		t.Helper()
		var copies, size engine.FleetSettingSaid
		waitFor(t, what, func() bool {
			work.look(t)
			is := settingsOfTheFleet(t, at)
			copies, size = is[copiesPath], is[trackerSizePath]
			return enough(copies, size)
		}, func() string {
			return fmt.Sprintf("copies %+v, the tracker's log %+v, with %d tasks filed", copies, size, len(work.filed))
		})
	}
	set(c.nodes[0], 1, was+1<<20)
	come("a stream to have one copy, and the tracker's log its new size", c.nodes[1], func(copies, size engine.FleetSettingSaid) bool {
		return copies.Value == 1.0 && copies.Done > 0 && size.Value == was+1<<20 && size.Done == 1
	})
	set(c.nodes[2], len(c.nodes), was)
	come("every stream to have a copy on each node again, and the tracker's log its own size", c.nodes[0],
		func(copies, size engine.FleetSettingSaid) bool {
			return copies.Value == float64(len(c.nodes)) && copies.Met && copies.Done == copies.Streams &&
				size.Value == was && size.Done == 1
		})
	work.isOn(t, c.nodes)
}

// filing is people who go on filing tasks, at each of some nodes in turn, while a claim waits for something else.
type filing struct {
	at    []*node
	title string
	looks int
	// filed is each task that the company said it has.
	filed []string
}

// look is one look of the claim's wait: a task is filed at every tenth.
func (f *filing) look(t *testing.T) {
	t.Helper()
	if f.looks++; f.looks%10 != 0 {
		return
	}
	by := f.at[f.looks/10%len(f.at)]
	written, err := operator(t, by).CreateTask(t.Context(), fmt.Sprintf("%s %d", f.title, f.looks), newTask("ENG", f.title), nil)
	switch {
	case err != nil && !errors.Is(err, statelog.ErrUnavailable): // One that is behind says so.
		t.Fatalf("a task %s, at %s: %v", f.title, by.id, err)
	case err == nil && written.Outcome != statelog.OutcomeUnknown:
		f.filed = append(f.filed, written.Key)
	}
}

// isOn holds each of nodes to every task that was filed.
func (f *filing) isOn(t *testing.T, nodes []*node) {
	t.Helper()
	if len(f.filed) == 0 {
		t.Fatalf("no task was %s", f.title)
	}
	for _, n := range nodes {
		for _, key := range f.filed {
			if _, err := n.engine.Tracker().Task(t.Context(), key, worklet.DetailWants{},
				statelog.Freshness{Level: statelog.ReadLinearizable}); err != nil {
				t.Errorf("%s hasn't got %s, which was %s: %v", n.id, key, f.title, err)
			}
		}
	}
}

// settingsOfTheFleet is what n answers of each setting that the whole fleet has one value of, by its path.
func settingsOfTheFleet(t *testing.T, n *node) map[string]engine.FleetSettingSaid {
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
	said := map[string]engine.FleetSettingSaid{}
	for _, row := range rows {
		if row.Fleet != nil {
			said[row.Path] = *row.Fleet
		}
	}
	for _, path := range []string{copiesPath, trackerSizePath} {
		if _, ok := said[path]; !ok {
			t.Fatalf("%s answers %d without the fleet's %s: %v (%v)", n.id, status, path, answer, err)
		}
	}
	return said
}

// A NODE WHOSE FILE SAYS OTHERWISE COMES BACK AS ANY DOES: the streams have what the fleet has, whatever the file would have a
// new one made with.
func claimANodeWhoseFileSaysOtherwiseComesBack(t *testing.T, c *cluster) {
	const back = 2
	was := settingsOfTheFleet(t, c.nodes[0])
	stopAll(c.stops[back : back+1])
	c.stops[back] = teardown{}
	c.boots[back].Stream.Replicas, c.boots[back].Stream.TrackerLogMaxBytes = 1, config.TrackerLogMaxBytesFloor+1<<21
	var err error
	if c.nodes[back], c.stops[back], err = buildMember(t.Context(), t, &c.boots[back], back, gitlettest.HookCommand(t), c.outside.of(back)); err != nil {
		t.Fatalf("a node whose file says one copy and another size doesn't come back to a fleet that keeps %d copies: %v", len(c.nodes), err)
	}
	for m, n := range c.nodes {
		waitFor(t, fmt.Sprintf("member %d to be hydrated and see every member live", m), c.whole(t, n))
	}
	said := func(all map[string]engine.FleetSettingSaid) string {
		copies, size := all[copiesPath], all[trackerSizePath]
		return fmt.Sprintf("copies %s of %v, bytes %s of %v", copies.Is, copies.Value, size.Is, size.Value)
	}
	var is map[string]engine.FleetSettingSaid
	waitFor(t, "the node that is back to find what the fleet had", func() bool {
		is = settingsOfTheFleet(t, c.nodes[back])
		return said(is) == said(was) && is[copiesPath].Met && is[trackerSizePath].Met
	}, func() string { return said(is) + ", want " + said(was) })
}
