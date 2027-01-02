package chatlet_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A NODE THAT A PEER'S REANCHOR LEFT BEHIND, AND THAT NOBODY GIVES A SNAPSHOT, IS SENT TO THE REANCHOR, and that leads on from
// whatever state it is in: a and c are left behind by b, which is gone. a's operator does what the refusal and the alarm say, then
// what each answer says, and nothing else. Both nodes serve afterwards. Where b comes back instead, they take its snapshot.
//
// Mutations: name an eviction in either text; leave the verb out of one; have the verb refuse without a way; offer the force flag only
// where no other node is left.
func TestANodeNobodyGivesASnapshotIsSentToTheReanchor(t *testing.T) {
	t.Parallel()
	const asks = "If none comes, ask `crewlet retention reanchor -stream "
	for _, own := range []bool{false, true} {
		for _, peer := range []string{"further along", "evicted", "without a row"} {
			for _, log := range []string{"whole", "without its first record", "begins past these rows", "built again"} {
				history := func(t *testing.T) (w *fleetWorld, a, b, c *fleetNode) {
					w, a, b, c = fleetOf(t)
					every := func(nodes ...*fleetNode) {
						for _, n := range nodes {
							n.build()
							n.sync()
						}
					}
					a.opensRoom(1)
					every(a, b, c)
					keep := len(w.log.recs)
					b.opensRoom(2)
					b.sync()
					if log == "built again" {
						w.deleted()
					} else {
						w.restored(keep)
					}
					every(b)
					if said, _, done := b.goesOnAnyhow(); !done {
						w.fails("the premise: b re-anchors: %s", said)
					}
					b.opensRoom(3)
					b.sync()
					if own {
						b.takes("a", false)
						b.sync()
					}
					every(a, c)
					switch peer {
					case "evicted":
						if _, err := c.gates("b", false, w.op()); err != nil {
							w.fails("the premise: c evicts b: %v", err)
						}
					case "without a row":
						delete(w.register, "b")
					}
					switch log {
					case "without its first record":
						w.trimmedTo(2)
					case "begins past these rows":
						w.trimmedTo(uint64(keep + 2))
					}
					every(a, c)
					if a.up() || c.up() {
						w.fails("the premise: a serves %v and c %v, want both left behind", a.up(), c.up())
					}
					return w, a, b, c
				}
				name := fmt.Sprintf("itself evicted %v, the peer %s, the log %s", own, peer, log)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					w, a, b, c := history(t)
					w.onlyRuns("a", "c")
					if peer != "evicted" {
						a.runner.ObserveFleetGeneration(b.stands().gen) // as the engine's heartbeat tells it
					}
					refused := a.runner.StreamIdentity()
					a.runner.SnapshotAsked(statelog.StopNoDonor)
					texts := []string{fmt.Sprint(refused)}
					if halt, stands := a.runner.Halted(time.Now().Add(time.Hour)); stands {
						for _, alarm := range statelog.Evaluate(statelog.Reading{Stopped: &halt}) {
							texts = append(texts, alarm.Detail)
						}
					}
					if peer != "evicted" && len(texts) < 2 {
						w.fails("no alarm says that nobody gives a a snapshot: %v", texts)
					}
					for _, text := range texts {
						w.say("a says: %s", text)
						if strings.Contains(text, "retention evict") || peer != "evicted" && !strings.Contains(text, asks+chatlet.Domain{}.Stream().Name+"`") {
							w.fails("want it to send to the reanchor alone")
						}
					}
					said := a.asksUnflagged() // "" where it went on at once
					if w.say("a is told: %s", said); strings.Contains(said, "`crewlet retention readmit a -confirm a") {
						if err := c.readmitsAsTold(a); err != nil {
							w.fails("c doesn't readmit a: %v", err)
						}
					}
					if log == "begins past these rows" && peer != "evicted" {
						// C RUNS, AND CAN'T EVICT B EITHER: the flag is a's all the same, or each is sent to the other.
						if _, err := c.gates("b", false, w.op()); err == nil || !strings.Contains(said, "or it refuses that as well, stop \"b\" and re-run here with the force flag") {
							w.fails("c evicts b (%v), or a isn't told what to do where it can't", err)
						}
					}
					told, err := a.goesByWord()
					if w.say("and then: %s", strings.Join(told, "\nAND THEN: ")); err != nil {
						w.fails("a gets no further: %v", err)
					}
					if c.beat(true, w.runs); !c.up() {
						w.fails("c doesn't take a's snapshot")
					}
				})
				if peer == "evicted" {
					continue // it gives nobody a snapshot
				}
				t.Run(name+", and it comes back", func(t *testing.T) {
					t.Parallel()
					w, a, _, c := history(t)
					w.onlyRuns("a", "b", "c")
					for _, n := range w.nodes {
						n.beat(true, w.runs)
					}
					for _, n := range []*fleetNode{a, c} {
						if n.beat(true, w.runs); !n.up() {
							w.fails("%s doesn't take b's snapshot", n.id)
						}
					}
				})
			}
		}
	}
}

// AN EVICTED NODE LEFT ALONE GOES ON WITH ITS ROWS where the log lost its beginning, and that eviction with it: its own answer names the
// force flag. An operator who starts an empty node there instead, and forces that, has gone past those rows, which seed 7209 lives
// ([fleetNode.isSetAside]).
//
// Mutation: refuse the flag to a node whose own rows hold an eviction of it.
func TestAnEvictedNodeLeftAloneOnATrimmedLogGoesOn(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	a.opensRoom(1)
	for _, n := range w.nodes {
		n.sync()
	}
	b.takes("a", false)
	for _, n := range w.nodes {
		n.sync()
	}
	w.deleted()
	w.goesAway(b)
	c.takes("a", false)
	c.takes("z", false)
	w.trimmedTo(2)
	w.goesAway(c)
	w.onlyRuns("a")
	a.build()
	if !a.rows()["a"] {
		w.fails("a's rows hold no eviction of it")
	}
	a.says(a.asksUnflagged(), "If none is left, stop every other node and re-run with the force flag")
	if said, _, done := a.goesOnAnyhow(); !done {
		w.fails("a doesn't go on: %s", said)
	}
	a.opensRoom(9)
	if a.sync(); !a.up() || !slices.Contains(a.rooms(), "room-1") || !slices.Contains(a.rooms(), "room-9") {
		w.fails("a stands %+v with %v, want it to follow the log with the room it had, and to write there", a.stands(), a.rooms())
	}
}
