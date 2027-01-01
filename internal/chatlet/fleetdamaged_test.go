package chatlet_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// damages is that n's database can't say where its rows are from now on: its row names the last place it had read to, and no other
// follows.
func (w *fleetWorld) damages(n *fleetNode) {
	w.say("  %s CAN'T SAY WHERE ITS ROWS ARE", n.id)
	stood := w.register[n.id].stood
	w.register[n.id] = fleetStands{gen: stood.Generation, seq: stood.Seq, stored: stood.StoredAt, created: stood.StreamCreatedAt,
		opener: statelog.Opener{Generation: stood.Generation}, stood: stood, unplaced: true}
	w.quiet[n.id] = true
}

// A PEER THAT CAN'T SAY WHERE ITS ROWS ARE IS GIVEN UP ONLY BY NAME, AND NOT WHILE IT RUNS: c alone had read two records that the log
// lost. a's operator is told of it, and that nothing goes on from its rows as they are. Where c is stopped the force flag goes past
// it. Where it runs they are told to stop it, beforehand as by the refusal, and once they did, a goes on.
//
// Mutations: weigh c by the zeros of its row; say nothing of stopping it; take it for stopped.
func TestADamagedPeerIsGivenUpOnceItIsStopped(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		runs   bool   // c does
		wentOn bool   // b re-anchored the log before, and runs
		holds  string // what a's operator hears of c's rows
		stop   string // who is to be stopped first, "" where nobody is
	}{
		"it's stopped":                        {holds: "c reached 4"},
		"it runs":                             {runs: true, holds: `"c" holds more than this node`, stop: `stop "c" first`},
		"it's stopped, and another went on":   {wentOn: true, holds: "c reached 4", stop: `stop "b" first`},
		"it runs, and another went on before": {runs: true, wentOn: true, holds: "c reached 4", stop: `stop "b" and "c" first`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			a.opensRoom(0)
			a.opensRoom(1)
			w.syncs()
			c.opensRoom(2)
			c.opensRoom(3)
			c.sync()
			w.restored(1)
			w.damages(c)
			if w.onlyRuns("b"); tc.wentOn {
				if said, _, done := b.goesOnAnyhow(); !done {
					w.fails("b doesn't go on past c, which is stopped: %s", said)
				}
			}
			w.onlyRuns("a", "b")
			w.runs["c"] = tc.runs
			a.build()
			said, plan, done := a.goesOnAnyhow()
			a.says(said, tc.holds, `the database of "c" can't say where its rows are, so nothing goes on from them`)
			if done != (tc.stop == "") {
				w.fails("a goes on: %v, want that only where nobody is to be stopped first (%q): %s", done, tc.stop, said)
			}
			if !done {
				if _, barred := w.facts.Asked(); barred == nil || !strings.Contains(barred.Error(), tc.stop) ||
					strings.Contains(barred.Error(), `"c" first`) != tc.runs {
					w.fails("a's operator is told beforehand %v, want %q in it", barred, tc.stop)
				}
				w.onlyRuns("a")
				if said, plan, done = a.goesOnAnyhow(); !done {
					w.fails("a doesn't go on once the others are stopped: %s", said)
				}
			}
			if !slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "c" && g.Seq == 4 }) {
				w.fails("a's record gives up %+v, want c at 4 among it", plan.GivenUp)
			}
		})
	}
}
