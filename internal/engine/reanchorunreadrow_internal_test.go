package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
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
// whole, where it stands further on this log, re-anchored it, or re-anchored another one, which no log shows here. Its
// row comes before theirs by name, where a listing that ends at it has named none of them yet.
//
// WHERE THE FACTS NAME ONE THAT WENT PAST THESE ROWS they say already that what its eviction costs isn't counted: a status whose
// time is up before the count sends the operator to evict it.
//
// Mutations: read the register whole or not at all, for the log or for the others; count nothing until the count begins.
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
	unreadRow(t, p.back, "node-a", false)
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
			t.Errorf("%s: beside node-a's row that can't be read the reanchor sees node-c as ahead %+v, past %v, elsewhere %+v (%v)",
				name, in.Ahead, in.ReanchoredPeers, in.Elsewhere, err)
		}
		if facts, err := p.e.reanchorFacts(t.Context(), tracker, time.Time{}); err != nil ||
			facts.AfterEviction.Uncounted != (len(in.ReanchoredPeers) > 0) {
			t.Errorf("%s: before anything is counted, what evicting %q costs is said as %+v (%v)", name, facts.ReanchoredPeers,
				facts.AfterEviction, err)
		}
		if in.RegisterReadable || !slices.Equal(in.UnreadRows, []string{"node-a"}) {
			t.Errorf("%s: the register reads whole: %v, but for %v, want node-a's row named", name, in.RegisterReadable, in.UnreadRows)
		}
	}
}

// WHOSE ROW CAN'T BE READ IS ONE NODE AMONG THE OTHERS, ASKED ABOUT AS UNREAD, though this node knows what it last said: it may have
// read more since, so nobody can tell what it holds. Beside it a node whose row reads is there by that row.
//
// Mutation: list the rows that this node judges its logs by.
func TestAnUnreadRowIsAmongTheOthersOnceAndAsUnread(t *testing.T) {
	t.Parallel()
	p := startsOnARecord(t)
	s := p.e.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	if err := p.back.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-c", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{tracker.domain.Name(): p.level}}); err != nil {
		t.Fatal(err)
	}
	p.says("node-x", false)
	p.beats()
	unreadRow(t, p.back, "node-x", false)
	register, err := s.registerNow(t.Context())
	if err != nil || !slices.Contains(idsOf(register.last), "node-x") {
		t.Fatalf("this node knows the last word of %v (%v), want node-x's, or nothing is shown here", idsOf(register.last), err)
	}
	facts, err := p.e.reanchorFacts(t.Context(), tracker, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var others []string
	for _, row := range facts.Others {
		if row.Unread {
			others = append(others, row.Node+" unread")
		} else {
			others = append(others, row.Node)
		}
	}
	if !slices.Equal(others, []string{"node-c", "node-x unread"}) {
		t.Errorf("the other nodes are %q, want node-c by its row, and node-x once and as unread", others)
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
	unreadRow(t, back, "node-0", false)
	served, err := b.core.Load().log.servedElsewhere(t.Context(), running.domain, running.runner, running.log, logNow(t, running))
	if err != nil || !slices.Equal(served, []string{a.id}) {
		t.Errorf("beside node-0's row the question names %v as serving the log (%v), want %s", served, err, a.id)
	}

	view, err := b.ReanchorStatus(t.Context(), stream)
	if err != nil || view.Case != statelog.ReanchorServed {
		t.Fatalf("the status says %+v (%v), want case %s", view, err, statelog.ReanchorServed)
	}
	ask := ReanchorRequest{Stream: stream, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
	for _, ask.Discard = range []bool{false, true} { // That flag accepts what goes by who serves the log, which isn't said again then.
		_, err = b.Reanchor(t.Context(), ask)
		if said, _ := statelog.Tell(err); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, "node-0's row in the positions register can't be read") ||
			strings.Contains(said, "serves the log as it is") == ask.Discard {
			t.Fatalf("without the force flag it says %v, discarding %t, want node-0's row, and who serves the log until that is accepted", err, ask.Discard)
		}
	}
	ask.Force = true
	plan, err := b.Reanchor(t.Context(), ask)
	if err != nil || plan.Case != statelog.ReanchorServed || plan.Generation != 0 || !slices.Equal(plan.Unread, []string{"node-0"}) {
		t.Fatalf("forced it answers %+v (%v), want case %s, no new generation and node-0's row named", plan, err, statelog.ReanchorServed)
	}
}

// nothingToDo holds e to answering that its tracker's log needs no reanchor, whatever the flags: because this node follows it, or
// because what the status says in first comes before one, "" for none.
func nothingToDo(t *testing.T, when, first string, e *Engine) {
	t.Helper()
	view, err := e.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name)
	said, other := view.Refusal, view.Barred
	if first != "" {
		said, other = other, said
	}
	if err != nil || view.Case != "" || other != "" || !strings.Contains(said, "nothing to re-anchor") || !strings.Contains(said, first) {
		t.Errorf("%s the status says %+v (%v), want that there is nothing to re-anchor, and %q first", when, view, err, first)
	}
	for _, force := range []bool{false, true} {
		_, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: worklet.Domain{}.Stream().Name, By: reanchorOperator,
			Confirm: statelog.ConfirmationOf(view.CreatedAt), Force: force, Discard: force})
		if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "nothing to re-anchor") {
			t.Errorf("%s the reanchor, forced %v, says %v, want that there is nothing to re-anchor", when, force, err)
		}
	}
}

// goesPastX re-anchors e's tracker's log past the generation that only node-x stood in, whose row can't be read.
func goesPastX(t *testing.T, when string, e *Engine) {
	t.Helper()
	view, err := e.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name)
	if err != nil || view.Case != statelog.ReanchorAbandoned {
		t.Fatalf("%s the status says %+v (%v), want case %s", when, view, err, statelog.ReanchorAbandoned)
	}
	ask := ReanchorRequest{Stream: worklet.Domain{}.Stream().Name, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt), Discard: true}
	_, err = e.Reanchor(t.Context(), ask)
	if said, _ := statelog.Tell(err); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, "node-x's row in the positions register can't be read") ||
		!strings.Contains(said, "Start node-x") || !strings.Contains(said, "force flag") {
		t.Fatalf("%s the reanchor says %v without the force flag, want node-x's row and what helps", when, err)
	} else if view.Forcing != said || view.Barred != "" {
		t.Errorf("%s the status says %q and %q, want what the reanchor says: %q", when, view.Forcing, view.Barred, said)
	}
	ask.Force = true
	plan, err := e.Reanchor(t.Context(), ask)
	if err != nil || plan.Case != statelog.ReanchorAbandoned || plan.Generation != 2 || !slices.Equal(plan.Unread, []string{"node-x"}) {
		t.Fatalf("%s the forced reanchor answers %+v (%v), want case %s, generation 2 and node-x named", when, plan, err, statelog.ReanchorAbandoned)
	}
}

// A LOG REFUSED OVER A GENERATION ONLY AN EVICTED NODE HELD IS RE-ANCHORED PAST IT, also once that node's row can't be read: the
// refusal sends to that command, and both go by what this node last read of the row, or kept of it. A row that reads again decides
// alone, and an evicted node that was never ahead leaves nothing to do.
//
// Mutations: go by the rows that read alone; go by that row whether or not its node is evicted; go by what was read before though the
// row reads; fail over that row where the log holds the record that opened the generation.
func TestAReanchorGoesPastAnEvictedNodeWhoseRowCantBeRead(t *testing.T) {
	t.Parallel()
	const only = "only nodes the fleet has evicted hold"
	for name, tc := range map[string]struct {
		restarts bool // before the eviction, so that this node goes by what it kept
		opens    bool // so that the log holds the record that opened the generation
		then     func(t *testing.T, p *besidePeer)
		keeps    []string // once decided: a row that still can't be read stays kept, and refuses nothing
	}{
		"as it was last read":      {false, false, func(t *testing.T, p *besidePeer) { goesPastX(t, "as last read", p.e) }, []string{"node-x"}},
		"as it was kept":           {true, false, func(t *testing.T, p *besidePeer) { goesPastX(t, "as kept", p.e) }, []string{"node-x"}},
		"its record is on the log": {false, true, func(t *testing.T, p *besidePeer) { goesPastX(t, "beside its record", p.e) }, []string{"node-x"}},
		"its row reads again": {false, false, func(t *testing.T, p *besidePeer) {
			p.says("node-x", false)
			nothingToDo(t, "once node-x's row reads again and is level", "", p.e)
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := startsOnARecord(t)
			if tc.opens {
				opensNext(t, p.e.core.Load().log.Domain(worklet.Domain{}.Name()))
			}
			p.says("node-x", true)
			p.beats()
			p.refuses("beside the row", true)
			unreadRow(t, p.back, "node-x", false)
			if tc.restarts {
				p.starts()
			}
			p.beats()
			if view, err := p.e.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name); err != nil || view.Case != "" ||
				!strings.Contains(view.Barred, "re-anchored it past this node") || !strings.Contains(view.Barred, "That goes by an earlier reading of the register: node-x's row") {
				t.Errorf("before node-x is evicted the status says %+v (%v), want no case, since its generation is the fleet's, and by what", view, err)
			}
			evictsX(t, p.e)
			p.beats()
			if words := p.refuses("once node-x is evicted", true); !strings.Contains(words, only) || !strings.Contains(words, "re-anchors this stream on this node") {
				t.Errorf("once node-x is evicted the refusal says %q, want %q and which node re-anchors", words, only)
			}
			tc.then(t, p)
			p.beats()
			p.refuses("decided", false)
			p.keeps("decided", tc.keeps...)
			p.starts()
			p.refuses("decided, and started again", false)
			asksNothing(t, p.e)
			nothingToDo(t, "decided, and started again", "", p.e)
		})
	}
	t.Run("it was never ahead", func(t *testing.T) {
		t.Parallel()
		p := startsOnARecord(t)
		p.says("node-x", false)
		p.beats()
		unreadRow(t, p.back, "node-x", false)
		evictsX(t, p.e)
		p.beats()
		p.refuses("beside a level peer that is evicted", false)
		nothingToDo(t, "beside a level peer that is evicted", "", p.e)
	})
}

// ONE THAT WENT ON AFTER ITS EVICTION COUNTS AGAIN, also once its row can't be read: what the row showed against the eviction isn't
// taken back, so no flag opens a generation past it. Evicted once more, it is gone past.
//
// Mutation: have a reanchor forget what the row showed.
func TestAReanchorGoesPastNobodyThatWentOnAfterItsEviction(t *testing.T) {
	t.Parallel()
	p := startsOnARecord(t)
	p.says("node-x", true)
	p.beats()
	evictsX(t, p.e)
	at := p.level
	at.Generation++
	at.Seq += 10
	p.readsTo(at, nil)
	unreadRow(t, p.back, "node-x", false)
	p.beats()
	nothingToDo(t, "once it went on", `"node-x" has re-anchored it past this node`, p.e)
	evictsX(t, p.e)
	p.beats()
	goesPastX(t, "evicted once more", p.e)
}

// NOR DOES ONE OF THIS LOG GO PAST A NODE THAT WENT ON WITH ANOTHER, by what its row last said: this node would open a generation here and
// need that one's snapshot for the other log.
//
// Mutation: go by the rows that read alone.
func TestAReanchorSplitsFromNobodyWhoseUnreadRowWentOnWithAnotherLog(t *testing.T) {
	t.Parallel()
	p := startsOnARecord(t)
	own, _, err := p.back.Fleet.PositionsOf(t.Context(), p.e.id)
	if err != nil {
		t.Fatal(err)
	}
	past, pages := p.level, own.Domains[doclet.Domain{}.Name()]
	past.Generation++
	says := func() {
		t.Helper()
		if err := p.back.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-x", At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): past, doclet.Domain{}.Name(): pages}}); err != nil {
			t.Fatal(err)
		}
		p.beats()
	}
	says()
	evictsX(t, p.e)
	pages.Generation++
	says()
	unreadRow(t, p.back, "node-x", false)
	p.beats()

	other := doclet.Domain{}.Stream().Name
	view, err := p.e.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name)
	if err != nil || !strings.Contains(view.Barred, "node-x") || !strings.Contains(view.Barred, other) {
		t.Errorf("the status says %+v (%v), want that node-x re-anchored %s", view, err, other)
	}
	for _, force := range []bool{false, true} {
		_, err := p.e.Reanchor(t.Context(), ReanchorRequest{Stream: worklet.Domain{}.Stream().Name, By: reanchorOperator,
			Confirm: statelog.ConfirmationOf(view.CreatedAt), Force: force, Discard: true})
		if said, _ := statelog.Tell(err); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(said, other) {
			t.Errorf("forced %v the reanchor says %v, want it refused over %s", force, err, other)
		}
	}
	evictsX(t, p.e)
	p.beats()
	goesPastX(t, "evicted once more", p.e)
}

// THE REANCHOR IS THIS NODE'S, NOT THE FLEET'S: a node that never read that row serves the log and rightly says that there is nothing
// to re-anchor. Once this one opened its generation the other takes its rows by itself.
//
// Mutation: go by the rows that read alone.
func TestTheOtherNodesFollowAReanchorPastAnEvictedNodeWhoseRowCantBeRead(t *testing.T) {
	t.Parallel()
	tracker := worklet.Domain{}.Name()
	n := readsPastACopy(t)
	n.together(t)
	b, back := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	servesEveryLog(t, "the node", b)
	own, _, err := back.Fleet.PositionsOf(t.Context(), b.id)
	if err != nil {
		t.Fatal(err)
	}
	at := own.Domains[tracker]
	at.Generation++
	if err := back.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-x", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{tracker: at}}); err != nil {
		t.Fatal(err)
	}
	b.core.Load().log.publishPositions(t.Context())
	unreadRow(t, back, "node-x", false)
	evictsX(t, b)
	b.core.Load().log.publishPositions(t.Context())
	if err := b.core.Load().log.Domain(tracker).runner.StreamIdentity(); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("the premise: the node that read node-x's row refuses the log: %v", err)
	}

	c, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, c)
	servesEveryLog(t, "the node that never read the row", c)
	nothingToDo(t, "on the node that never read the row", "", c)

	goesPastX(t, "on the node that refuses", b)
	servesEveryLog(t, "the node that re-anchored", b)
	offersItsRows(t, b)
	takesTheRowsOf(t, c, b)
	servesEveryLog(t, "the other node, on the rows of the first,", c)
	stopNode(b, back)
	b, _ = bootPresent(t, &n.node, n.cfg)
	asksNothing(t, b)
	servesEveryLog(t, "the node that re-anchored, started again,", b)
}

// WHETHER EVERY NODE CAN READ A REANCHOR'S RECORD IS ASKED OF ONE WHOSE ROW CAN'T BE READ TOO, by what it says it reads, which is a record of
// its own. Evicted, it is asked nothing.
//
// Mutations: read the register whole or not at all; leave such a node out.
func TestWhoReadsAReanchorsRecordIsAskedBesideAnUnreadRow(t *testing.T) {
	t.Parallel()
	p := startsOnARecord(t)
	tracker := p.e.core.Load().log.Domain(worklet.Domain{}.Name())
	p.says("node-x", false)
	unreadRow(t, p.back, "node-x", false)
	asked := func(when string, want bool) {
		t.Helper()
		readers, err := p.e.readersOf(t.Context(), tracker)
		if _, is := readers["node-x"]; err != nil || is != want {
			t.Errorf("%s %v are asked (%v), want node-x among them: %v", when, readers, err, want)
		}
	}
	asked("beside its row", true)
	evictsX(t, p.e)
	waitApplied(t, tracker)
	asked("once it is evicted", false)
}

// logNow is running's log as it is now.
func logNow(t *testing.T, running *runningLog) jetstream.LogStats {
	t.Helper()
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return stats
}
