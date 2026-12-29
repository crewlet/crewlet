package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// startsOnARecord is [startsBesideAPeer] whose peer may show a later generation, with rows that hold a record of the tracker's log: a
// reanchor of rows that hold none begins the log anew, whatever its peers show.
func startsOnARecord(t *testing.T) *besidePeer {
	t.Helper()
	p := startsBesideAPeer(t, rowRefusals[1])
	readsOne(t, p.e.core.Load().log.Domain(worklet.Domain{}.Name()))
	p.beats()
	row, _, err := p.back.Fleet.PositionsOf(t.Context(), p.e.id)
	if err != nil {
		t.Fatal(err)
	}
	p.level = row.Domains[worklet.Domain{}.Name()]
	return p
}

// ONE ROW THAT CAN'T BE READ HIDES ITS NODE ALONE FROM A REANCHOR: a node whose row reads counts as beside a register that reads
// whole, where it stands further on this log, re-anchored it, or re-anchored another one, which no log shows here.
//
// Mutations: read the register whole or not at all, for the log or for the others.
func TestAReanchorCountsEveryRowThatReadsBesideOneThatDoesnt(t *testing.T) {
	t.Parallel()
	p := startsOnARecord(t)
	s := p.e.core.Load().log
	tracker, other := s.Domain(worklet.Domain{}.Name()), doclet.Domain{}.Name()
	own, _, err := p.back.Fleet.PositionsOf(t.Context(), p.e.id)
	if err != nil {
		t.Fatal(err)
	}
	past, further, elsewhere := p.level, p.level, own.Domains[other]
	past.Generation++
	further.Seq, further.AppliedThrough = further.Seq+10, further.Seq+10
	elsewhere.Generation++
	unreadRow(t, p.back, "node-x", false)
	for name, tc := range map[string]struct {
		domains map[string]coord.DomainPosition
		is      func(in statelog.ReanchorInputs) bool
	}{
		"further on this log": {map[string]coord.DomainPosition{tracker.domain.Name(): further}, func(in statelog.ReanchorInputs) bool {
			return len(in.Ahead) == 1 && in.Ahead[0].Node == "node-c"
		}},
		"in a later generation of it": {map[string]coord.DomainPosition{tracker.domain.Name(): past}, func(in statelog.ReanchorInputs) bool {
			return slices.Equal(in.ReanchoredPeers, []string{"node-c"})
		}},
		"in a later generation of another": {map[string]coord.DomainPosition{tracker.domain.Name(): p.level, other: elsewhere}, func(in statelog.ReanchorInputs) bool {
			return len(in.Elsewhere) == 1 && in.Elsewhere[0].Peer == "node-c" && in.Elsewhere[0].Stream == doclet.Domain{}.Stream().Name
		}},
	} {
		if err := p.back.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-c", At: time.Now().UTC(), Domains: tc.domains}); err != nil {
			t.Fatal(err)
		}
		in, _, err := p.e.reanchorInputsWithin(t.Context(), tracker, 0)
		if err == nil {
			in.Elsewhere, err = p.e.reanchoredElsewhere(t.Context(), tracker)
		}
		if err != nil || !tc.is(in) {
			t.Errorf("%s: beside node-x's row that can't be read the reanchor sees node-c as ahead %+v, past %v, elsewhere %+v (%v)",
				name, in.Ahead, in.ReanchoredPeers, in.Elsewhere, err)
		}
		if in.RegisterReadable || !slices.Equal(in.UnreadRows, []string{"node-x"}) {
			t.Errorf("%s: the register reads whole: %v, but for %v, want node-x's row named", name, in.RegisterReadable, in.UnreadRows)
		}
	}
}

// WHERE ANOTHER NODE SERVES THE LOG NO GENERATION IS OPENED, also beside a third one's row that can't be read and with the force
// flag, which that row takes.
//
// Mutation: read the register whole or not at all.
func TestAReanchorBesideAnUnreadRowSeesWhoServesTheLog(t *testing.T) {
	t.Parallel()
	stream := worklet.Domain{}.Stream().Name
	n := readsPastACopy(t)
	n.brokerBack(t)
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	servesEveryLog(t, "the other node", a)
	n.drops(t, false)
	b, back := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	running := b.core.Load().log.Domain(worklet.Domain{}.Name())
	waitUntil(t, 30*time.Second, "the question to name who serves the log", func() bool {
		b.core.Load().log.publishPositions(t.Context())
		lost := running.runner.LostRead()
		return lost != nil && len(lost.ServedBy) > 0
	})
	unreadRow(t, back, "node-x", false)

	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil || view.Case != statelog.ReanchorServed {
		t.Fatalf("the status says %+v (%v), want case %s", view, err, statelog.ReanchorServed)
	}
	ask := ReanchorRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt), Discard: true}
	_, err = b.Reanchor(t.Context(), ask)
	if said, _ := statelog.Tell(err); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, "node-x's row in the positions register can't be read") ||
		!strings.Contains(said, "serves the log as it is") {
		t.Fatalf("without the force flag it says %v, want node-x's row and who serves the log", err)
	}
	ask.Force = true
	plan, err := b.Reanchor(t.Context(), ask)
	if err != nil || plan.Case != statelog.ReanchorServed || plan.Generation != 0 || !slices.Equal(plan.Unread, []string{"node-x"}) {
		t.Fatalf("forced it answers %+v (%v), want case %s, no new generation and node-x's row named", plan, err, statelog.ReanchorServed)
	}
}
