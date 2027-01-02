package statelog_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// AN EVICTED NODE STAYS COUNTED UNTIL IT HAS HAD A CHANCE TO NOTICE: dropping
// it lets the trim pass its position while it may still be writing records
// every applier drops. The window is how long the fleet waits for it to read
// its own tombstone.
func TestEvictionFenceHoldsTheTrimUntilTheNodeCanNotice(t *testing.T) {
	t.Parallel()
	now := time.Now()
	reported := []statelog.NodePosition{
		{NodeID: "a", Generation: 1, Seq: 9_000},
		{NodeID: "b", Generation: 1, Seq: 100},
	}

	fresh := statelog.CountedSet(coord.LogAt(now), reported, nil, []statelog.Tombstone{
		{NodeID: "b", At: now.Add(-time.Second), By: "operator"},
	})
	if len(fresh) != 2 {
		t.Fatalf("a node evicted a second ago is already uncounted (%d counted) "+
			"— it has not had a heartbeat in which to read its own tombstone, "+
			"and until it does it is still writing", len(fresh))
	}

	settled := statelog.CountedSet(coord.LogAt(now), reported, nil, []statelog.Tombstone{
		{NodeID: "b", At: now.Add(-statelog.EvictionFenceWindow - time.Second), By: "operator"},
	})
	if len(settled) != 1 || settled[0].NodeID != "a" {
		t.Fatalf("counted %v after the fence window, want only a — an eviction "+
			"that never takes effect leaves the floor pinned for ever", settled)
	}
}

// A TOMBSTONE IS AGED ON ITS LOG'S CLOCK, IN THE LOG'S MICROSECONDS: it is the
// broker's instant of the eviction record, floored as the log stores it, so it
// is past its window only once the log's clock reads a microsecond past the
// edge, whatever the counting node's clock reads (ADR-0210). An unread clock
// ages none of them, so it uncounts nobody, the side that holds the trim.
//
// Mutations: compare in nanoseconds or not strictly, and the node is uncounted
// inside the edge's microsecond; age an unread clock as any instant, and it
// uncounts a node.
func TestATombstoneIsAgedOnItsLogsClock(t *testing.T) {
	t.Parallel()
	evicted := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	edge := evicted.Add(statelog.EvictionFenceWindow)
	reported := []statelog.NodePosition{{NodeID: "a", Seq: 9}, {NodeID: "b", Seq: 1}}
	tombs := []statelog.Tombstone{{NodeID: "b", At: evicted, By: "operator"}}
	for _, c := range []struct {
		name    string
		log     coord.LogReading
		counted int
	}{
		{"at the edge", coord.LogAt(edge), 2},
		{"inside the edge's microsecond", coord.LogAt(edge.Add(999 * time.Nanosecond)), 2},
		{"a microsecond past it", coord.LogAt(edge.Add(time.Microsecond)), 1},
		{"on an unread clock", coord.LogReading{}, 2},
	} {
		if got := statelog.CountedSet(c.log, reported, nil, tombs); len(got) != c.counted {
			t.Errorf("%s the log counts %v, want %d node(s)", c.name, got, c.counted)
		}
	}
}

// AN UNREAD LOG CLOCK UNCOUNTS NOBODY, however old the tombstone reads: an
// early uncount lets the trim pass the position of a node that comes back, and
// it replays from a log that no longer holds what it has to apply. A node
// evicted a year ago stays counted and pins the trim at its position until a
// read of the log's own clock passes the window (ADR-0210).
//
// Mutation: uncount on an unread clock, and the trim passes the node.
func TestAnUnreadLogClockUncountsNobody(t *testing.T) {
	t.Parallel()
	in, now := baseInputs(), time.Now()
	back := statelog.NodePosition{NodeID: "back", Generation: 1, Seq: 5_000, At: now}
	reported := append(slices.Clone(in.Counted), back)
	tombs := []statelog.Tombstone{{NodeID: "back", At: now.AddDate(-1, 0, 0), By: "operator"}}
	isBack := func(n statelog.NodePosition) bool { return n.NodeID == "back" }

	in.Counted = statelog.CountedSet(coord.LogReading{}, reported, nil, tombs)
	if !slices.ContainsFunc(in.Counted, isBack) {
		t.Fatalf("an unread clock uncounted a node evicted a year ago: %v", in.Counted)
	}
	if d := statelog.Trim(in.Terms()); d.To > back.Seq {
		t.Fatalf("on an unread clock the trim reaches %d, past the evicted node's %d", d.To, back.Seq)
	}
	// READ, THE SAME TOMBSTONE UNCOUNTS IT: the unread clock is what kept it.
	if slices.ContainsFunc(statelog.CountedSet(coord.LogAt(now), reported, nil, tombs), isBack) {
		t.Fatal("a read clock a year past the eviction still counts the node")
	}
}

// A LIVE DATA NODE WHOSE ROW HAS NOT LANDED COUNTS AT ZERO AND BLOCKS: it
// holds a presence lease and applies every log, so treating it as absent would
// let the trim pass what it has still to apply. (A node adopting a snapshot at
// boot holds no lease yet and is kept by its own pin, [statelog.AdoptDeps.Hold].)
func TestANodeWithNoPositionYetIsCountedAtZero(t *testing.T) {
	t.Parallel()
	now := time.Now()
	counted := statelog.CountedSet(coord.LogAt(now),
		[]statelog.NodePosition{{NodeID: "a", Generation: 1, Seq: 9_000}},
		[]statelog.Presence{{NodeID: "unreported"}}, nil)

	if len(counted) != 2 {
		t.Fatalf("counted %v, want both — a live data node holding a lease and "+
			"no row yet applies the log all the same", counted)
	}
	var found bool
	for _, n := range counted {
		if n.NodeID == "unreported" {
			found = true
			if n.Seq != 0 {
				t.Errorf("the node with no row counts at %d, want 0 — a position "+
					"it has not reported is not a position it has reached", n.Seq)
			}
		}
	}
	if !found {
		t.Fatal("the live data node with no row is not counted at all")
	}

	// AND IT BLOCKS THE TRIM, until its row lands.
	in := baseInputs()
	in.Counted = counted
	if d := statelog.Trim(in.Terms()); d.To != 0 || d.Blocked() != (d.To == 0) {
		t.Fatalf("the trim would remove up to %d with a node at position 0 — "+
			"what that node has still to apply must not be removed under it", d.To)
	}
}

// AN EVICTION IS REFUSED WHILE THE NODE IS STILL THERE, and the refusal says how: one that
// takes work is almost always running, and one that is only away (it drains, restarts, starts,
// can't run its engine) runs on or comes back, while an eviction drops every record it writes.
// The refusal stops a mistyped node id taking a healthy machine out. An operator may override
// it: they can know what the fleet doesn't see.
//
// Mutation: go by the lease alone, or say of one that is away that it holds one.
func TestAnEvictionIsRefusedWhileTheNodeIsStillThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		seen statelog.NodeSeen
		says string
	}{
		"it takes work":  {statelog.NodeSeen{Live: true}, "it holds a live presence lease"},
		"it was drained": {statelog.NodeSeen{Away: "is drained"}, "it is drained, and a node that is only away"},
		"its process was killed and the next one starts": {statelog.NodeSeen{Live: true, Away: "is starting"}, "it is starting, and"},
	} {
		err := statelog.PermitEviction("b", tc.seen, false)
		refusal, refused := errors.AsType[*statelog.EvictionRefusal](err)
		if !refused || !strings.Contains(refusal.Detail, tc.says) {
			t.Errorf("%s: its eviction is answered %v, want a refusal that says %q", name, err, tc.says)
		}
		if err := statelog.PermitEviction("b", tc.seen, true); err != nil {
			t.Errorf("%s: its forced eviction was refused: %v", name, err)
		}
	}
	if err := statelog.PermitEviction("b", statelog.NodeSeen{}, false); err != nil {
		t.Fatalf("a node nothing says is there was refused: %v", err)
	}
}

// A NODE THE FLOOR HAS PASSED IS NOT READMITTED, which would put back the
// pin its eviction lifted; every branch of the judgement is reachable without
// a fleet. The boundary is [statelog.Replayable]'s, against the HIGHER of the
// published floor and the log's first surviving sequence: the bound the fence
// the readmitted node becomes subject to reads.
func TestAReadmissionIsRefusedBelowTheFloor(t *testing.T) {
	t.Parallel()
	reported := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	// THE TWO WITNESSES CARRY ONE DOMAIN EACH, so a judgement reading only
	// one fails a case: the tracker's floor is ahead of its stream, and the
	// pages floor is unpublished while its stream has been purged.
	bounds := []statelog.ReadmissionBound{
		{Domain: "tracker", Generation: 2, Floor: 9_000, First: 8_800},
		{Domain: "pages", Generation: 2, Floor: 0, First: 500},
	}
	row := func(node string, domains map[string]coord.DomainPosition) coord.NodePositions {
		return coord.NodePositions{NodeID: node, At: reported, Domains: domains}
	}
	at := func(gen uint32, seq uint64) coord.DomainPosition {
		return coord.DomainPosition{Generation: gen, Seq: seq, AppliedThrough: seq}
	}
	// ANOTHER NODE, FAR AHEAD, in every register below: a judgement that
	// read the wrong row, or the fleet's minimum, would clear everybody.
	peer := row("node-1", map[string]coord.DomainPosition{
		"tracker": at(2, 12_000), "pages": at(2, 900),
	})

	for name, tc := range map[string]struct {
		register    []coord.NodePositions
		bounds      []statelog.ReadmissionBound
		refused     string // the domain a refusal names; empty for a permit
		published   bool
		mentions    []string // what the operator's sentence must carry
		unavailable bool
	}{
		"a node that has applied every record up to the one before each floor": {
			register: []coord.NodePositions{peer, row("node-4", map[string]coord.DomainPosition{
				"tracker": at(2, 8_999), "pages": at(2, 499),
			})},
		},
		"the published floor carries a stream that has not caught up with it": {
			register: []coord.NodePositions{peer, row("node-4", map[string]coord.DomainPosition{
				"tracker": at(2, 8_998), "pages": at(2, 900),
			})},
			refused: "tracker", published: true,
			mentions: []string{"is 8998", "below 9000", "published floor 9000",
				"first surviving sequence 8800"},
		},
		"the stream's first sequence carries a floor nobody has published": {
			register: []coord.NodePositions{peer, row("node-4", map[string]coord.DomainPosition{
				"tracker": at(2, 12_000), "pages": at(2, 498),
			})},
			refused: "pages", published: true,
			mentions: []string{"is 498", "below 500", "published floor 0",
				"first surviving sequence 500"},
		},
		"a position from a generation the log has left": {
			register: []coord.NodePositions{peer, row("node-4", map[string]coord.DomainPosition{
				"tracker": at(1, 99_999), "pages": at(2, 900),
			})},
			refused: "tracker", published: true,
			mentions: []string{"99999 at generation 1", "at generation 2"},
		},
		// THE NUMBERS START AGAIN on a log built again, so a higher one there is no
		// reanchor this node has yet to apply, and an equal one nothing to compare.
		"a higher number on a stream that was deleted": {
			register: []coord.NodePositions{peer, row("node-4", map[string]coord.DomainPosition{
				"tracker": {Generation: 3, Seq: 99_999, StreamCreatedAt: reported.Add(-time.Hour)},
			})},
			bounds:  []statelog.ReadmissionBound{{Domain: "tracker", Generation: 1, First: 1, StreamCreatedAt: reported}},
			refused: "tracker", published: true,
			mentions: []string{"99999 at generation 3", "a stream that was deleted"},
		},
		"the same number on a stream that was deleted": {
			register: []coord.NodePositions{peer, row("node-4", map[string]coord.DomainPosition{
				"tracker": {Generation: 1, Seq: 99_999, StreamCreatedAt: reported.Add(-time.Hour)},
			})},
			bounds:  []statelog.ReadmissionBound{{Domain: "tracker", Generation: 1, First: 1, StreamCreatedAt: reported}},
			refused: "tracker", published: true,
			mentions: []string{"a stream that was deleted"},
		},
		"a position from a generation this node has not reached is not judged": {
			register: []coord.NodePositions{peer, row("node-4", map[string]coord.DomainPosition{
				"tracker": at(3, 1), "pages": at(2, 900),
			})},
			unavailable: true,
		},
		"a node that has never published, against a log that has lost records": {
			register: []coord.NodePositions{peer},
			refused:  "tracker",
			mentions: []string{"the register has no position of it", "below 9000"},
		},
		"a node that has never published, against logs that have lost nothing": {
			register: []coord.NodePositions{peer},
			bounds: []statelog.ReadmissionBound{
				{Domain: "tracker", Generation: 2, Floor: 0, First: 1},
				{Domain: "pages", Generation: 2, Floor: 0, First: 0},
			},
		},
		"a domain the node does not run is not a domain it is at zero in": {
			register: []coord.NodePositions{peer, row("node-4", map[string]coord.DomainPosition{
				"tracker": at(2, 9_000),
			})},
		},
	} {
		t.Run(name, func(t *testing.T) {
			judged := bounds
			if tc.bounds != nil {
				judged = tc.bounds
			}
			_, err := statelog.PermitReadmission("node-4", tc.register, judged, false)
			var refusal *statelog.ReadmissionRefusal
			switch {
			case tc.unavailable:
				if !errors.Is(err, statelog.ErrUnavailable) || errors.As(err, &refusal) {
					t.Fatalf("err = %v, want %v and no refusal — a position this "+
						"node cannot compare is not a fault in the node", err,
						statelog.ErrUnavailable)
				}
				// AND IT SAYS WHICH LOG, so the engine can send the operator to
				// a node that is not behind rather than answer a fault.
				var behind *statelog.ReanchorNotApplied
				if !errors.As(err, &behind) || behind.Domain != "tracker" ||
					behind.Reported != 3 || behind.Runs != 2 {
					t.Fatalf("err = %#v, want the tracker named as re-anchored "+
						"past this node, 3 against 2", err)
				}
				return
			case tc.refused == "":
				if err != nil {
					t.Fatalf("a node that can replay what it lacks was refused: %v", err)
				}
				return
			}
			if !errors.As(err, &refusal) {
				t.Fatalf("err = %v, want a readmission refusal naming %s", err, tc.refused)
			}
			if refusal.NodeID != "node-4" || refusal.Domain != tc.refused ||
				refusal.Published != tc.published {
				t.Fatalf("refused %s in %s (published %v), want node-4 in %s "+
					"(published %v)", refusal.NodeID, refusal.Domain,
					refusal.Published, tc.refused, tc.published)
			}
			// THE INEQUALITY IS THE REASON, so both sides of it are in the
			// sentence an operator reads.
			for _, want := range append([]string{"node-4", tc.refused}, tc.mentions...) {
				if !strings.Contains(refusal.Error(), want) {
					t.Errorf("the refusal never mentions %q: %s", want, refusal)
				}
			}
			// WHERE TO LOOK, in no surface's vocabulary: the retention
			// report, which the command line prints and the dashboard draws.
			if refusal.Forceable() {
				return // its remedy is [TestAReadmissionIsForcedPastAGenerationAlone]'s
			}
			if remedy := refusal.Remedy(); !strings.Contains(remedy.Detail, "snapshots") ||
				!slices.Equal(remedy.Actions, []statelog.GateAction{statelog.GateWait}) {
				t.Errorf("the remedy does not say to wait and where to look: %+v", remedy)
			}
		})
	}

	if _, err := statelog.PermitReadmission("", []coord.NodePositions{peer}, bounds, true); err == nil {
		t.Fatal("a readmission naming no node was permitted")
	}
}

// THE FLAG GOES PAST AN EARLIER GENERATION AND A DELETED LOG, and past nothing else: a node evicted before the others went on
// re-anchors nothing until it counts again, while what a trim took from one below the floor nothing brings back. And A REFUSAL
// NAMES THE FLAG ONLY WHERE IT HELPS: beside a log that refuses for good, or that this node can't judge, that one is the answer.
// One that went on without the node's generation refuses for as long as a node counts further on, or may, and where the rows don't
// reach that far back, it says so.
//
// Mutations: say nothing where the generation is older than all that is known; judge that one as left; force past the floor, or a
// node that said nothing; answer the first refusal, whichever it is; name nothing that was gone past; offer the flag of every
// refusal; ask nobody who counts; count one that stands no further; take a row that can't be read for nobody.
func TestAReadmissionIsForcedPastAGenerationAlone(t *testing.T) {
	t.Parallel()
	created := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	opened := func(pairs ...uint32) (out []statelog.Opening) {
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, statelog.Opening{Generation: pairs[i], From: pairs[i+1]})
		}
		return out
	}
	bounds := []statelog.ReadmissionBound{
		{Domain: "tracker", Generation: 2, Floor: 100, First: 90, StreamCreatedAt: created, Openings: opened(2, 1, 1, 0)},
		{Domain: "pages", Generation: 2, First: 50, StreamCreatedAt: created, Openings: opened(2, 1, 1, 0)},
	}
	at := func(gen uint32, seq uint64) coord.DomainPosition {
		return coord.DomainPosition{Generation: gen, Seq: seq, StreamCreatedAt: created}
	}
	deleted := coord.DomainPosition{Generation: 2, Seq: 500, StreamCreatedAt: created.Add(-time.Hour)}
	for name, tc := range map[string]struct {
		tracker, pages coord.DomainPosition
		silent         bool     // the node never published
		plain          string   // the log whose refusal is told without the flag, "" for none
		unjudged       bool     // that one can't be judged here
		past           []string // what the flag goes past, nil where it's refused too

		pagesOpened []statelog.Opening // what is known of the generations of pages, nil for all of them
		untold      bool               // the refusal says that they don't reach that far back
		pagesLost   bool               // a later generation than that of pages is one the log lost

		counts map[string]uint32 // who counts on pages, asked on node-1
		hidden []string          // whose row can't be read
		says   string            // the refusal says so
	}{
		"it has everything":                     {tracker: at(2, 99), pages: at(2, 49), past: []string{}},
		"a generation back on one log":          {tracker: at(1, 7), pages: at(2, 49), plain: "tracker", past: []string{"tracker"}},
		"on both":                               {tracker: at(1, 7), pages: at(0, 3), plain: "tracker", past: []string{"tracker", "pages"}},
		"on a log that was deleted":             {tracker: at(2, 99), pages: deleted, plain: "pages", past: []string{"pages"}},
		"below the floor":                       {tracker: at(2, 98), pages: at(2, 49), plain: "tracker"},
		"back on one, below the other's floor":  {tracker: at(1, 7), pages: at(2, 48), plain: "pages"},
		"back on one, further on the other":     {tracker: at(1, 7), pages: at(3, 1), plain: "pages", unjudged: true},
		"it said nothing, and records are gone": {silent: true, plain: "tracker"},
		"pages went on without its generation": {tracker: at(2, 99), pages: at(1, 3), plain: "pages", pagesOpened: opened(2, 0),
			counts: map[string]uint32{"node-1": 0, "node-2": 2}, says: `If "node-2" is gone for good, evict it first`},
		"and it's a generation back on another": {tracker: at(1, 7), pages: at(1, 3), plain: "pages", pagesOpened: opened(2, 0),
			counts: map[string]uint32{"node-2": 2, "node-3": 3}, says: `If "node-2" and "node-3" are gone for good, evict them first`},
		"and so did the node that is asked": {tracker: at(2, 99), pages: at(1, 3), plain: "pages", pagesOpened: opened(2, 0),
			counts: map[string]uint32{"node-1": 2, "node-2": 2}, says: "readmit it then"},
		"and nobody counts there any more": {tracker: at(2, 99), pages: at(1, 3), plain: "pages", pagesOpened: opened(2, 0),
			counts: map[string]uint32{"node-1": 0, "node-2": 1, "node-4": 2}, past: []string{"pages"}, says: "THAT GIVES UP FOR GOOD"},
		"and one whose row can't be read may": {tracker: at(2, 99), pages: at(1, 3), plain: "pages", pagesOpened: opened(2, 0),
			counts: map[string]uint32{"node-1": 0}, hidden: []string{"node-3"}, says: `If "node-3" is gone for good, evict it first`},
		"it was deleted, and went on without it": {tracker: at(2, 99), plain: "pages", pagesOpened: opened(2, 0),
			counts: map[string]uint32{"node-2": 1}, says: "`crewlet retention evict node-2 -confirm node-2`",
			pages: coord.DomainPosition{Generation: 1, Seq: 500, StreamCreatedAt: created.Add(-time.Hour)}},
		"pages went on from its generation": {tracker: at(2, 99), pages: at(0, 3), plain: "pages", past: []string{"pages"},
			pagesOpened: opened(2, 0), counts: map[string]uint32{"node-2": 2}},
		"pages lost its generation":        {tracker: at(2, 99), pages: at(3, 1), plain: "pages", past: []string{"pages"}, pagesLost: true},
		"and it's below the other's floor": {tracker: at(2, 98), pages: at(3, 1), plain: "tracker", pagesLost: true},
		"pages lost it, and one counts past it": {tracker: at(1, 7), pages: at(3, 1), plain: "pages", pagesLost: true,
			counts: map[string]uint32{"node-1": 2, "node-2": 4}, says: `Re-anchor the log first on "node-2"`},
		"and that one is the node that is asked": {tracker: at(2, 99), pages: at(3, 1), plain: "pages", pagesLost: true,
			counts: map[string]uint32{"node-1": 4}, says: `Re-anchor the log first on "node-1"`},
		"and that one's row can't be read": {tracker: at(2, 99), pages: at(3, 1), plain: "pages", pagesLost: true,
			counts: map[string]uint32{"node-1": 2}, hidden: []string{"node-2"}, says: `If "node-2" is gone for good, evict it first`},
		"and only its followers count": {tracker: at(2, 99), pages: at(3, 1), plain: "pages", past: []string{"pages"}, pagesLost: true,
			counts: map[string]uint32{"node-1": 2, "node-2": 3}},
		"it's older than all that is known": {tracker: at(2, 99), pages: at(0, 3), plain: "pages", past: []string{"pages"},
			pagesOpened: opened(2, 1), untold: true},
	} {
		bounds := slices.Clone(bounds)
		if tc.pagesOpened != nil {
			bounds[1].Openings = tc.pagesOpened
		}
		bounds[1].Lost, bounds[1].Asks, bounds[1].Counting, bounds[1].Hidden = tc.pagesLost, "node-1", tc.counts, tc.hidden
		register := []coord.NodePositions{{NodeID: "node-4", Domains: map[string]coord.DomainPosition{"tracker": tc.tracker, "pages": tc.pages}}}
		if tc.silent {
			register = nil
		}
		answers := func(force bool) (past []string, on string, unjudged bool, refusal *statelog.ReadmissionRefusal) {
			went, err := statelog.PermitReadmission("node-4", register, bounds, force)
			for _, r := range went {
				past = append(past, r.Domain)
			}
			if behind, is := errors.AsType[*statelog.ReanchorNotApplied](err); is {
				return past, behind.Domain, true, nil
			}
			if errors.As(err, &refusal) {
				return past, refusal.Domain, false, refusal
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return past, "", false, nil
		}
		past, on, unjudged, refusal := answers(false)
		if on != tc.plain || unjudged != tc.unjudged || len(past) > 0 {
			t.Errorf("%s: refused over %q (unjudged %v), past %q, want over %q (%v) and past nothing", name, on, unjudged, past, tc.plain,
				tc.unjudged)
		}
		if refusal != nil {
			remedy := refusal.Remedy()
			if offered := slices.Contains(remedy.Actions, statelog.GateForce); offered != (tc.past != nil) {
				t.Errorf("%s: the refusal offers the flag %v, want %v: %+v", name, offered, tc.past != nil, remedy)
			}
			// A REANCHOR'S ANSWER SENDS NOBODY TO A READMISSION THAT IS REFUSED. Mutation: name the command in either refusal's place.
			begins, sends := "Re-anchor first what else", true
			if refusal.Left() {
				begins, sends = "It can't be readmitted with the rows it has: ", false
			} else if !refusal.Forceable() {
				begins, sends = "It can't be readmitted yet: ", false
			}
			if said := statelog.ReadmissionSaid("node-4", map[string]error{"node-4": refusal}); !strings.HasPrefix(said, begins) ||
				strings.Contains(said, "Readmit it on a node") || strings.Contains(said, "Then readmit it") != sends {
				t.Errorf("%s: a reanchor's answer says %q, want %q and the command %v", name, said, begins, sends)
			}
			if says := strings.Contains(remedy.Detail, "don't tell whether"); says != tc.untold {
				t.Errorf("%s: the remedy says that it can't be told %v, want %v: %s", name, says, tc.untold, remedy.Detail)
			}
			if !strings.Contains(remedy.Detail, tc.says) {
				t.Errorf("%s: the remedy doesn't say %q: %s", name, tc.says, remedy.Detail)
			}
			if evicts := strings.Contains(remedy.Detail, "evict it first") || strings.Contains(remedy.Detail, "evict them first"); refusal.Left() &&
				evicts != (tc.counts["node-1"] <= 2 && (tc.pagesLost || tc.counts["node-1"] < 2)) {
				t.Errorf("%s: the remedy sends to an eviction %v: %s", name, evicts, remedy.Detail)
			}
			for _, says := range []string{"take the snapshot", "readmit it then", "had read on after its eviction", "gives up what only its own rows hold",
				"force the readmission", "isn't trimmed"} {
				if tc.pagesLost && (says == "gives up what only its own rows hold" || says == "isn't trimmed" || says == "had read on after its eviction") {
					continue // it says the price of that one, and sets the rows aside
				}
				if refusal.Alone() && says != "force the readmission" {
					continue // and of this one
				}
				if tc.past != nil && !strings.Contains(remedy.Detail, says) {
					t.Errorf("%s: the remedy doesn't say %q: %s", name, says, remedy.Detail)
				}
			}
		}
		past, on, unjudged, _ = answers(true)
		if tc.past != nil && (on != "" || !slices.Equal(past, tc.past)) {
			t.Errorf("%s: forced, it's refused over %q and went past %q, want it to go past %q", name, on, past, tc.past)
		}
		if tc.past == nil && (on != tc.plain || unjudged != tc.unjudged || len(past) > 0) {
			t.Errorf("%s: forced, it's refused over %q (unjudged %v), past %q, want over %q (%v) as without", name, on, unjudged, past,
				tc.plain, tc.unjudged)
		}
	}
}

// EVERY LOG THAT THE FLAG GOES PAST IS NAMED BEFORE ANYBODY PASSES IT, with what it costs there, each reason and each kind of price
// once and the dearest first: a node stands on each log by itself, and the flag goes past all of them at once. Whoever has passed it
// is told the same, and what comes next in place of the advice to pass it.
//
// Mutations: name the first log alone; leave the order to the register; say the cheapest price of all; say a reason once more for each
// log; quote the refusal's advice once it's forced.
func TestARefusalNamesWhatTheFlagCostsOnEveryLog(t *testing.T) {
	t.Parallel()
	created := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	kinds := []struct {
		log   string
		bound statelog.ReadmissionBound
		at    uint32
		first string // what the remedy says where it's the dearest
		also  string // and where another is
		next  string // what comes next once it's forced, where it's the dearest
	}{
		{"alone", statelog.ReadmissionBound{Generation: 3, Openings: []statelog.Opening{{Generation: 3, From: 0}}}, 1,
			"re-anchor the alone log on node-4. THAT GIVES UP FOR GOOD what was written in the generations after 1", "On alone THAT GIVES UP FOR GOOD",
			"on node-4 next, to go on from its rows. THAT GIVES UP FOR GOOD what was written in the generations after 1"},
		{"lost", statelog.ReadmissionBound{Lost: true}, 1, "re-anchor the lost log on node-4. THAT HAS A PRICE", "ON lost EVERY NODE STOPS TOO",
			"on node-4 next. Until then this node and every other that follows it stop on it and take no work"},
		{"back", statelog.ReadmissionBound{Generation: 2, Openings: []statelog.Opening{{Generation: 2, From: 1}}}, 1,
			"re-anchor the back log on node-4: its answer names", "has re-anchored back as well, nothing is trimmed there",
			"on node-4 next, to keep what only its own rows hold"},
		{"old", statelog.ReadmissionBound{Generation: 3, Openings: []statelog.Opening{{Generation: 3, From: 2}}}, 1,
			"re-anchor the old log on node-4: its answer names", "went on without generation 1 of old: ",
			"stays evicted for all that. Let it take the snapshot"},
	}
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 0, 2}, {2, 0, 1}, {2, 1}, {1, 2}, {2, 3}, {3, 1}, {2}, {1}, {0}} {
		var bounds []statelog.ReadmissionBound
		var logs []string
		row := coord.NodePositions{NodeID: "node-4", Domains: map[string]coord.DomainPosition{}}
		for _, i := range order {
			b := kinds[i].bound
			b.Domain, b.StreamCreatedAt = kinds[i].log, created
			bounds, logs = append(bounds, b), append(logs, b.Domain)
			row.Domains[b.Domain] = coord.DomainPosition{Generation: kinds[i].at, Seq: 9, StreamCreatedAt: created}
		}
		register := []coord.NodePositions{row}
		_, err := statelog.PermitReadmission("node-4", register, bounds, false)
		refusal, is := errors.AsType[*statelog.ReadmissionRefusal](err)
		if !is {
			t.Fatalf("%q: %v, want it refused", logs, err)
		}
		dearest := slices.Min(order)
		if slices.Contains(order, 3) && slices.Contains(order, 2) {
			dearest = order[0] // the same price, so in the register's order
		}
		says, why := refusal.Remedy().Detail, refusal.Tell()
		if first := kinds[dearest]; refusal.Domain != first.log ||
			len(order) > 1 && !strings.Contains(says, first.first) {
			t.Errorf("%q: refused over %s, want %s first and %q: %s", logs, refusal.Domain, first.log, first.first, says)
		}
		for _, i := range order {
			if n := strings.Count(why, "its last position in "+kinds[i].log+" ") + strings.Count(why, kinds[i].log+" (9 at generation 1, the log is at "); n != 1 {
				t.Errorf("%q: the reason names %s %d times: %s", logs, kinds[i].log, n, why)
			}
			if n := strings.Count(says, kinds[i].also); i != dearest && n != 1 {
				t.Errorf("%q: the remedy says %q %d times: %s", logs, kinds[i].also, n, says)
			}
		}
		if len(order) == 1 && strings.Contains(says, "the "+kinds[dearest].log+" log") {
			t.Errorf("%q: one log alone is told from others: %s", logs, says)
		}
		// "back" AND "old" SHARE THEIR REASON, which is said once.
		if n := strings.Count(why, "a sequence space that no longer exists"); n > 1 {
			t.Errorf("%q: the same reason is said %d times: %s", logs, n, why)
		}
		// WHO FORCES AT ONCE IS TOLD THE SAME, by what the flag went past.
		went, err := statelog.PermitReadmission("node-4", register, bounds, true)
		if err != nil || len(went) != len(order) || went[0].Tell() != why || went[0].Remedy().Detail != says {
			t.Errorf("%q: forced, it goes past %v (%v), want what the refusal names", logs, went, err)
			continue
		}
		done := went[0].Forced()
		if !strings.HasPrefix(done, "The force flag went past this: "+strings.TrimPrefix(why, "node-4 may not be readmitted: ")) ||
			!strings.Contains(done, kinds[dearest].next) || strings.Contains(done, "force the readmission") || strings.Contains(done, "first way") ||
			strings.Contains(done, "before the readmission") {
			t.Errorf("%q: forced, it says %s, want each log, %q, and no advice to force", logs, done, kinds[dearest].next)
		}
		for _, i := range order {
			if n := strings.Count(done, kinds[i].also); i != dearest && n != 1 {
				t.Errorf("%q: forced, it says %q %d times: %s", logs, kinds[i].also, n, done)
			}
		}
	}
}

// WHO COUNTS PAST A GENERATION IS EVERYBODY WHO ISN'T EVICTED, running or not: the asking node by its own rows, who opened a
// generation by its record, since it can have stopped before it reported, and the others by the register. One whose row can't be
// read may, and one that can't say where its rows are counts where it last stood. Nobody is asked where the log went past no generation, and lost none that somebody reports.
//
// Mutations: go by the register alone; count an evicted one, one on a deleted log, or who opened a generation that applies nowhere;
// leave out who can't be read; take a damaged row's 0 for its generation; ask at every log, or not where a generation was lost.
func TestWhoCountsPastAGeneration(t *testing.T) {
	t.Parallel()
	created := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	row := func(node string, gen uint32, stream time.Time) coord.NodePositions {
		return coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{"pages": {Generation: gen, StreamCreatedAt: stream}}}
	}
	register := []coord.NodePositions{row("asks", 0, created), row("behind", 0, created), row("on", 2, created), row("gone", 3, created),
		row("deleted", 5, created.Add(-time.Hour)), {NodeID: "elsewhere"}, {NodeID: "damaged", Domains: map[string]coord.DomainPosition{
			"pages": {Unplaced: true, Stood: coord.StoodIn{StreamCreatedAt: created, Generation: 3, Seq: 7, StoredAt: created}}}}}
	b := statelog.ReadmissionBound{Domain: "pages", StreamCreatedAt: created}
	b.StandsAt(1, map[uint32]statelog.OpenedBy{2: {Node: "opened"}, 3: {Node: "gone"}, 4: {Node: "dropped"}}, []uint32{4}, statelog.TrimSaid{First: 1})
	asked := 0
	evicted := func(nodes []string) (map[string]bool, error) {
		asked++
		for _, node := range []string{"asks", "opened", "on", "gone", "hidden", "hidden-out"} {
			if !slices.Contains(nodes, node) {
				t.Errorf("nobody asks whether %s is evicted: %q", node, nodes)
			}
		}
		return map[string]bool{"gone": true, "hidden-out": true}, nil
	}
	b.Openings = []statelog.Opening{{Generation: 3, From: 3}, {Generation: 3, From: 2}}
	if err := b.Counts("asks", register, []string{"hidden", "hidden-out"}, evicted); err != nil || asked > 0 || b.Counting != nil {
		t.Errorf("a log that went past no generation is asked %d times and answers %v (%v)", asked, b.Counting, err)
	}
	lost := b
	lost.Openings, lost.Generation = nil, 2
	for _, ahead := range []bool{false, true} {
		lost.Lost = ahead
		if err := lost.Counts("asks", register, []string{"hidden", "hidden-out"}, evicted); err != nil || (asked > 0) != ahead {
			t.Errorf("where one reports a generation that the log lost (%v) it's asked %d times: %v", ahead, asked, err)
		}
	}
	lost.Generation, lost.Counting, asked = 5, nil, 0
	if err := lost.Counts("asks", register, nil, evicted); err != nil || asked > 0 || lost.Counting != nil {
		t.Errorf("where nobody reports one it's asked %d times and answers %v (%v)", asked, lost.Counting, err)
	}
	b.Openings = []statelog.Opening{{Generation: 3, From: 3}, {Generation: 3, From: 0}}
	if err := b.Counts("asks", register, []string{"hidden", "hidden-out"}, evicted); err != nil {
		t.Fatalf("count who stands on the log: %v", err)
	}
	if want := map[string]uint32{"asks": 1, "behind": 0, "opened": 2, "on": 2, "damaged": 3}; !maps.Equal(b.Counting, want) || !slices.Equal(b.Hidden, []string{"hidden"}) {
		t.Errorf("who counts is %v, hidden %q, want %v and hidden alone", b.Counting, b.Hidden, want)
	}
	if err := b.Counts("asks", register, nil, func([]string) (map[string]bool, error) { return nil, errors.New("no answer") }); err == nil {
		t.Error("evictions that can't be read are nobody's")
	}
}

// A GENERATION IS LOST ONLY WHERE A RESTORE TOOK ITS RECORD, and the log stands at what it still says: the asking node's own too, whose
// record can be gone as well. Where a trim may have taken it, or it applies nowhere, nobody can say that.
//
// Mutations: call it lost whatever the trim said; leave the asking node at a generation that the log lost, or take it out of one that
// a trim took the record of; count a dropped record.
func TestAGenerationIsLostOnlyWhereARestoreTookItsRecord(t *testing.T) {
	t.Parallel()
	whole := statelog.TrimSaid{First: 1}
	by := func(gen uint32) statelog.TrimSaid { return statelog.TrimSaid{First: 50, Told: true, Generation: gen} }
	for name, tc := range map[string]struct {
		at      uint32
		holds   []uint32
		dropped []uint32
		trim    statelog.TrimSaid
		stands  uint32
		lost    bool // a later one that a node reports
	}{
		"nothing was opened or trimmed":           {trim: whole, lost: true},
		"another opened the next one":             {holds: []uint32{1}, trim: whole, stands: 1, lost: true},
		"this node's own is on the log":           {at: 2, holds: []uint32{1, 2}, trim: whole, stands: 2, lost: true},
		"this node's own is lost":                 {at: 2, holds: []uint32{1}, trim: whole, stands: 1, lost: true},
		"a trim there took this node's own":       {at: 2, trim: by(2), stands: 2, lost: true},
		"one before it can't have":                {at: 2, trim: by(1), stands: 1, lost: true},
		"a trim in an earlier one took records":   {trim: by(0), lost: true},
		"a trim in a later one did":               {trim: by(1)},
		"a trim in a later one than this node's":  {at: 2, trim: by(3), stands: 2},
		"records are gone, and no row says of it": {at: 1, trim: statelog.TrimSaid{First: 50}, stands: 1},
		"the later one's record applies nowhere":  {holds: []uint32{1}, dropped: []uint32{1}, trim: whole},
	} {
		openers := map[uint32]statelog.OpenedBy{}
		for _, gen := range tc.holds {
			openers[gen] = statelog.OpenedBy{Node: "node-b"}
		}
		var b statelog.ReadmissionBound
		b.StandsAt(tc.at, openers, tc.dropped, tc.trim)
		if b.Generation != tc.stands || b.Lost != tc.lost {
			t.Errorf("%s: the log stands at %d and a later one is lost %v, want %d and %v", name, b.Generation, b.Lost, tc.stands, tc.lost)
		}
	}
}

// A NODE IS JUDGED BY THE NEWEST GENERATION IT OPENED where its row is from before that, or is none, as out of a restored register. By
// an older row the log seems to have gone on from its generation, and the flag would void what the others wrote.
//
// Mutations: go by the row alone; by the openings alone; by the lowest; leave out a node with no row, or a log that its row doesn't
// name; take a deleted log's numbers for this one's; take a row that says it had read that far for one from before; say that the position was reported. And count an opening for what a node has.
func TestAReadmissionIsJudgedByTheGenerationTheNodeOpened(t *testing.T) {
	t.Parallel()
	created := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	stored := created.Add(time.Hour)
	on := func(stream time.Time, gen uint32, seq uint64) map[string]coord.DomainPosition {
		return map[string]coord.DomainPosition{"pages": {Generation: gen, Seq: seq, StreamCreatedAt: stream}}
	}
	replaced := on(created, 0, 3)
	replaced["pages"] = coord.DomainPosition{Seq: 3, StreamCreatedAt: created,
		Stood: coord.StoodIn{StreamCreatedAt: created, Generation: 1, Seq: 15, StoredAt: stored}}
	another := maps.Clone(replaced)
	another["pages"] = coord.DomainPosition{Seq: 3, StreamCreatedAt: created,
		Stood: coord.StoodIn{StreamCreatedAt: created, Generation: 1, Seq: 15, StoredAt: stored.Add(-time.Minute)}}
	for name, tc := range map[string]struct {
		rows    map[string]coord.DomainPosition // nil for no row
		opened  []uint32                        // by node-4, the others by node-2
		left    bool                            // refused with the flag too
		flagged bool                            // the flag goes through
		at      uint32                          // the generation that the refusal has it in
		byRow   bool                            // as its row says
	}{
		"its row is from before":                 {rows: on(created, 0, 3), opened: []uint32{1}, left: true, at: 1},
		"it has none":                            {opened: []uint32{1}, left: true, at: 1},
		"its row doesn't name the log":           {rows: map[string]coord.DomainPosition{}, opened: []uint32{1}, left: true, at: 1},
		"its row is of a deleted log":            {rows: on(created.Add(-time.Hour), 4, 90), opened: []uint32{1}, left: true, at: 1},
		"its database was replaced since":        {rows: replaced, opened: []uint32{1}, flagged: true, byRow: true, at: 0},
		"and it had read another of that number": {rows: another, opened: []uint32{1}, left: true, at: 1},
		"its row is from after":                  {rows: on(created, 1, 15), opened: []uint32{1}, left: true, at: 1, byRow: true},
		"it took another's rows since":           {rows: on(created, 2, 25), opened: []uint32{1}},
		"it opened the one that stands":          {rows: on(created, 0, 3), opened: []uint32{1, 2}},
		"it opened that one and has no row":      {opened: []uint32{2}},
		"it opened none, and its row is back":    {rows: on(created, 0, 3), flagged: true, byRow: true},
	} {
		openers := map[uint32]statelog.OpenedBy{1: {Node: "node-2", Seq: 10, StoredAt: stored}, 2: {Node: "node-2", Seq: 20, StoredAt: stored}}
		for _, gen := range tc.opened {
			openers[gen] = statelog.OpenedBy{Node: "node-4", Seq: openers[gen].Seq, StoredAt: stored}
		}
		b := statelog.ReadmissionBound{Domain: "pages", First: 1, StreamCreatedAt: created,
			Openings: []statelog.Opening{{Generation: 2, From: 0}}}
		b.StandsAt(0, openers, nil, statelog.TrimSaid{First: 1})
		register := []coord.NodePositions{{NodeID: "node-2", Domains: on(created, 2, 20)}}
		if tc.rows != nil {
			register = append(register, coord.NodePositions{NodeID: "node-4", At: stored, Domains: tc.rows})
		}
		if err := b.Counts("node-1", register, nil, func([]string) (map[string]bool, error) { return map[string]bool{"node-4": true}, nil }); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, force := range []bool{false, true} {
			past, err := statelog.PermitReadmission("node-4", register, []statelog.ReadmissionBound{b}, force)
			refusal, refused := errors.AsType[*statelog.ReadmissionRefusal](err)
			if want := tc.left || tc.flagged && !force; refused != want || err != nil && !refused || (len(past) > 0) != (tc.flagged && force) {
				t.Errorf("%s: with the flag %v it's refused %v (%v) and goes past %v, want %v", name, force, refused, err, past, want)
				continue
			}
			if !refused {
				continue
			}
			by := strings.Contains(refusal.Tell(), "by the record it opened generation 1 with")
			if refusal.Left() != tc.left || refusal.Generation != tc.at || !refusal.Published || by == tc.byRow {
				t.Errorf("%s: %q (left %v), want it in generation %d, by its row %v", name, refusal.Tell(), refusal.Left(), tc.at, tc.byRow)
			}
		}
	}

	b := statelog.ReadmissionBound{Domain: "pages", First: 15, StreamCreatedAt: created}
	b.StandsAt(0, map[uint32]statelog.OpenedBy{1: {Node: "node-4", Seq: 20, StoredAt: stored}}, nil, statelog.TrimSaid{First: 15})
	if all, err := statelog.HoldsAll(coord.NodePositions{NodeID: "node-4", Domains: on(created, 0, 3)}, b); all || err != nil {
		t.Errorf("a node whose rows are from before the generation it opened has everything: %v (%v)", all, err)
	}
}

// A NODE THAT CAN'T SAY HOW FAR ITS ROWS HAVE A LOG IS REFUSED, AND NO FLAG GOES PAST IT: the zeros on its row are no place, so they
// are neither the log's beginning, from which it could read on, nor a generation that the log left. What it's told is how it comes to
// rows that say.
//
// Mutations: judge the zeros; judge it by the last generation it opened; offer the flag; name a position; ask whether it's caught up.
func TestANodeThatCantSayWhereItIsIsNotReadmitted(t *testing.T) {
	t.Parallel()
	created := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	stood := coord.StoodIn{StreamCreatedAt: created, Generation: 1, Seq: 40, StoredAt: created}
	row := coord.NodePositions{NodeID: "node-4", At: created, Domains: map[string]coord.DomainPosition{"pages": {Unplaced: true, Stood: stood}}}
	opened := statelog.ReadmissionBound{Domain: "pages", First: 1, StreamCreatedAt: created}
	opened.StandsAt(0, map[uint32]statelog.OpenedBy{1: {Node: "node-4", Seq: 50, StoredAt: created.Add(time.Hour)}}, nil, statelog.TrimSaid{First: 1})
	for name, b := range map[string]statelog.ReadmissionBound{
		"a log that lost nothing":     {Domain: "pages", First: 1, StreamCreatedAt: created},
		"one in a later generation":   {Domain: "pages", Generation: 2, First: 1, StreamCreatedAt: created},
		"one that it re-anchored":     opened,
		"one that was trimmed":        {Domain: "pages", Floor: 30, First: 20, StreamCreatedAt: created},
		"one that lost what it stood": {Domain: "pages", First: 1, StreamCreatedAt: created, Lost: true},
	} {
		for _, force := range []bool{false, true} {
			past, err := statelog.PermitReadmission("node-4", []coord.NodePositions{row}, []statelog.ReadmissionBound{b}, force)
			refusal, refused := errors.AsType[*statelog.ReadmissionRefusal](err)
			if !refused || len(past) > 0 || !refusal.Unplaced || refusal.Forceable() || refusal.Left() {
				t.Errorf("on %s, forced %v, it's answered %v past %v, want a refusal that no flag goes past", name, force, err, past)
				continue
			}
			remedy := refusal.Remedy()
			if said := refusal.Tell(); !strings.Contains(said, "can't say itself") || strings.Contains(said, "position") || strings.Contains(said, "generation") {
				t.Errorf("on %s it's told %q, want that it can't say, and no place", name, said)
			}
			if remedy.Offers(statelog.GateForce) || strings.Contains(remedy.Detail, "force") || !remedy.Offers(statelog.GateWait) {
				t.Errorf("on %s it's advised %v: %q, want no flag", name, remedy.Actions, remedy.Detail)
			}
			for _, way := range []string{"snapshot by itself", "`statelog_adoption_undecided`", "`statelog_join_unable`", statelog.MoveAside, statelog.AsksOnce} {
				if !strings.Contains(remedy.Detail, way) {
					t.Errorf("on %s the remedy is %q, want it to say %q", name, remedy.Detail, way)
				}
			}
		}
	}
}

// A NODE HAS ALL OF A LOG WHERE IT CAN STILL READ WHAT IT LACKS, which is what the others need of one of them at least: up to
// the record just before the higher of the published floor and the log's first, on the stream and in the generation
// that the log is in. One whose row doesn't name the log has it only while the log lost nothing, and one whose rows are another
// history than the log's never. What this node can't compare is no answer.
//
// Mutations: take a log that the row leaves out for one the node has, or for one it lacks whatever the log still holds; read one
// of the two bounds alone; count rows that went their own way; take what can't be compared for either answer.
func TestANodeHasAllOfALogThatItCanStillReadOnFrom(t *testing.T) {
	t.Parallel()
	made := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	bound := statelog.ReadmissionBound{Domain: "tracker", Generation: 2, Floor: 9_000, First: 8_800, StreamCreatedAt: made}
	purged := statelog.ReadmissionBound{Domain: "tracker", Generation: 2, First: 500, StreamCreatedAt: made}
	whole := statelog.ReadmissionBound{Domain: "tracker", Generation: 2, First: 1, StreamCreatedAt: made}
	stood := func(generation uint32, seq uint64, on time.Time) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: on, Generation: generation, Seq: seq, StoredAt: made}
	}
	for name, tc := range map[string]struct {
		at      *coord.DomainPosition // nil where its row doesn't name the log
		bound   statelog.ReadmissionBound
		has     bool
		unknown bool
	}{
		"it read up to the floor":              {at: &coord.DomainPosition{Generation: 2, Seq: 8_999, StreamCreatedAt: made}, bound: bound, has: true},
		"one record short of it":               {at: &coord.DomainPosition{Generation: 2, Seq: 8_998, StreamCreatedAt: made}, bound: bound},
		"it read up to the first there is":     {at: &coord.DomainPosition{Generation: 2, Seq: 499, StreamCreatedAt: made}, bound: purged, has: true},
		"one record short of that":             {at: &coord.DomainPosition{Generation: 2, Seq: 498, StreamCreatedAt: made}, bound: purged},
		"it read nothing, and nothing is gone": {at: &coord.DomainPosition{Generation: 2, StreamCreatedAt: made}, bound: whole, has: true},
		"in an earlier generation":             {at: &coord.DomainPosition{Generation: 1, Seq: 99_999, StreamCreatedAt: made}, bound: bound},
		"on a stream that is gone":             {at: &coord.DomainPosition{Generation: 2, Seq: 99_999, StreamCreatedAt: made.Add(-time.Hour)}, bound: bound},
		"with rows that went their own way":    {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, LogDiverged: true}, bound: bound},
		"the same, of a log that lost nothing": {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, LogDiverged: true}, bound: whole},
		"in a later generation than here":      {at: &coord.DomainPosition{Generation: 3, Seq: 1, StreamCreatedAt: made}, bound: bound, unknown: true},
		"in one that the log lost": {at: &coord.DomainPosition{Generation: 3, Seq: 1, StreamCreatedAt: made},
			bound: statelog.ReadmissionBound{Domain: "tracker", Generation: 2, First: 1, StreamCreatedAt: made, Lost: true}, unknown: true},
		"it asks what became of more":                     {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, Asks: new(true)}, bound: bound},
		"the same, of a log that lost nothing by a trim":  {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, Asks: new(true)}, bound: whole},
		"it reads on up to where it had read":             {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, Stood: stood(2, 9_900, made), Asks: new(false)}, bound: bound, has: true},
		"it had read further, and doesn't say if it asks": {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, Stood: stood(2, 9_501, made)}, bound: bound},
		"the same, in a later generation":                 {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, Stood: stood(3, 9_100, made)}, bound: bound},
		"the same, of a log that is gone":                 {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, Stood: stood(2, 9_100, made.Add(-time.Hour))}, bound: bound},
		"it had read what its rows hold":                  {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, Stood: stood(2, 9_500, made)}, bound: bound, has: true},
		"it had read the record that opened its rows": {at: &coord.DomainPosition{Generation: 2, Seq: 9_500, StreamCreatedAt: made, Stood: stood(2, 9_600, made),
			OpenerSeq: 9_600, OpenerStoredAt: made}, bound: bound, has: true},
		"it can't say what it has, of a log that lost nothing": {at: &coord.DomainPosition{Unplaced: true},
			bound: statelog.ReadmissionBound{Domain: "tracker", First: 1, StreamCreatedAt: made}},
		"it doesn't run the log":            {bound: bound},
		"nor one that has everything still": {bound: whole, has: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row := coord.NodePositions{NodeID: "node-4", At: made, Domains: map[string]coord.DomainPosition{"pages": {Generation: 2, Seq: 99_999}}}
			if tc.at != nil {
				row.Domains["tracker"] = *tc.at
			}
			has, err := statelog.HoldsAll(row, tc.bound)
			if has != tc.has || tc.unknown != errors.Is(err, statelog.ErrUnavailable) || !tc.unknown && err != nil {
				t.Errorf("it has all of it: %v (%v), want %v, unknown: %v", has, err, tc.has, tc.unknown)
			}
		})
	}
}

// WHO READS WHAT IS ASKED OF THE TRIM'S OWN COUNTED SET: a writer about to
// publish a field an older build cannot apply waits for every node that applies
// the log. So a counted node with no record of what it reads HAS NOT SAID, which
// is neither reading the field nor lacking it; a node whose record lacks it is
// named with what it lacks; and an eviction past its fence window releases the
// writer exactly as it releases the trim, whatever record the node left.
func TestTheReadersAreTheTrimsCountedSet(t *testing.T) {
	t.Parallel()
	now := time.Now()
	reported := []statelog.NodePosition{
		{NodeID: "new", Generation: 1, Seq: 9_000},
		{NodeID: "lower", Generation: 1, Seq: 8_000},
		{NodeID: "gone", Generation: 1, Seq: 10},
	}
	readers := statelog.Readers(statelog.CountedSet(coord.LogAt(now), reported,
		[]statelog.Presence{{NodeID: "unreported"}, {NodeID: "new"}},
		[]statelog.Tombstone{{NodeID: "gone",
			At: now.Add(-statelog.EvictionFenceWindow - time.Second)}}),
		[]coord.RecordReads{
			{Log: "probe", NodeID: "new", Fields: []string{"a", "b"}},
			{Log: "probe", NodeID: "lower", Fields: []string{}},
			{Log: "probe", NodeID: "gone", Fields: []string{}},
			{Log: "probe", NodeID: "never-counted", Fields: []string{}},
		})

	if got := slices.Sorted(maps.Keys(readers)); !slices.Equal(got, []string{"lower", "new", "unreported"}) {
		t.Fatalf("the readers are %q, want the three nodes the trim counts", got)
	}
	if node, lacks, short := readers.Short("a"); !short || node != "lower" || !slices.Equal(lacks, []string{"a"}) {
		t.Errorf("Short(a) = %q lacking %q (%v), want lower lacking a", node, lacks, short)
	}
	if node, unsaid := readers.Unsaid(); !unsaid || node != "unreported" {
		t.Errorf("Unsaid = %q (%v), want unreported", node, unsaid)
	}
	if readers.Read("a") {
		t.Error("a field one node lacks and one has not spoken for reads as read by all")
	}

	// A NODE THAT HAS SAID NOTHING HOLDS A WAIT SHUT ON ITS OWN, and opens it
	// the moment its record is there.
	delete(readers, "lower")
	if _, _, short := readers.Short("a"); short || readers.Read("a") {
		t.Errorf("with only the unsaid node left: Short %v, Read %v, want neither", short, readers.Read("a"))
	}
	readers["unreported"] = []string{"a"}
	if !readers.Read("a") || readers.Read("a", "b") {
		t.Errorf("Read(a) = %v and Read(a, b) = %v, want true and false", readers.Read("a"), readers.Read("a", "b"))
	}

	// A LOG THAT COUNTS NOBODY IS NO ANSWER: a node that joins it next may read none.
	if (statelog.LogReaders{}).Read("a") {
		t.Error("a field reads as read by all on a log that counts no node")
	}
}
