package coordtest

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- whole-register listings under their own writers ------------------- //

// listingCases certify that a register listing answers every record that
// exists throughout it, ONCE, while the record is being rewritten — and that
// a positions row comes back carrying the instant its store took it.
//
// Every register here is rewritten by its own writers as a matter of course —
// a node's positions row on every heartbeat, a mailbox record on every sweep
// that judges it — and read whole by somebody deciding what to delete. The
// memory twin answers these from a map under a lock and cannot get them wrong;
// the embedded KV reads them in one pass over a stream whose every overwrite
// REMOVES the revision the pass was about to read, and before its listings
// were certified it lost a row being rewritten on 23% of listings and,
// more rarely, listed one row twice.
var listingCases = []fleetCase{{
	name: "one node's positions row is read as the listing has it, and a node with none has none",
	fn: func(h *fleetHarness) {
		h.putPositions("n0", 3)
		h.putPositions("n1", 5)
		rows, _, err := h.f.ReadablePositions(h.ctx)
		if err != nil || len(rows) != 2 {
			h.t.Fatalf("Positions = %+v, %v, want two rows", rows, err)
		}
		for _, want := range rows {
			got, found, err := h.node().PositionsOf(h.ctx, want.NodeID)
			if err != nil || !found || !reflect.DeepEqual(got, want) {
				h.t.Errorf("PositionsOf(%s) = %+v, %t, %v, want %+v", want.NodeID, got, found, err, want)
			}
		}
		if got, found, err := h.f.PositionsOf(h.ctx, "n2"); err != nil || found {
			h.t.Errorf("PositionsOf a node with no row = %+v, %t, %v, want none", got, found, err)
		}
	},
}, {
	// The stamps of the rows before are copied off the row its node read back, and every node
	// measures by them against the stamps beside: one that came back as another instant would
	// break the run off, or lengthen it. When an engine last ran is copied the same way.
	name: "a positions row goes on with the run of rows its node read back",
	fn: func(h *fleetHarness) {
		var first, last coord.NodePositions
		for i := range 3 {
			row := coord.NodePositions{NodeID: "n0", Domains: map[string]coord.DomainPosition{},
				KeptSince: last.Kept(time.Hour), KeptTo: last.StoredAt, LastRan: last.Ran()}
			if err := h.f.PutPositions(h.ctx, row); err != nil {
				h.t.Fatal(err)
			}
			got, found, err := h.node().PositionsOf(h.ctx, "n0")
			if err != nil || !found || got.StoredAt.IsZero() || !got.KeptTo.Equal(last.StoredAt) {
				h.t.Fatalf("row %d reads %+v, %t, %v, want one stored after %v", i+1, got, found, err, last.StoredAt)
			}
			if i == 0 {
				first = got
			}
			if since := got.Kept(time.Hour); !since.Equal(first.StoredAt) {
				h.t.Errorf("by row %d its node has kept it since %v, want the first's %v", i+1, since, first.StoredAt)
			}
			if ran := got.Ran(); !ran.Equal(first.StoredAt) {
				h.t.Errorf("by row %d an engine last ran at %v, want as the first was stored, %v", i+1, ran, first.StoredAt)
			}
			last = got
		}
	},
}, {
	// The trim takes a MINIMUM across these rows. A row the listing
	// misses raises the floor past a node that has not applied what the
	// trim then deletes; a row listed twice is a second, staler reading
	// of one node beside its current one.
	name: "a positions row heartbeated throughout a listing is in every listing, once",
	fn: func(h *fleetHarness) {
		nodes := []string{"n0", "n1", "n2", "n3", "n4"}
		for _, n := range nodes {
			h.putPositions(n, 1)
		}
		c := startChurn([]string{"n0", "n2", "n4"}, func(n string) error {
			return h.f.PutPositions(h.ctx, coord.NodePositions{
				NodeID:  n,
				Domains: map[string]coord.DomainPosition{"tracker": {Seq: 2, AppliedThrough: 2}},
			})
		})
		raced, wrong := c.readThrough(h.ctx, func() (string, bool) {
			rows, _, err := h.f.ReadablePositions(h.ctx)
			if err != nil {
				return fmt.Sprintf("Positions: %v", err), true
			}
			got := make([]string, 0, len(rows))
			for _, r := range rows {
				got = append(got, r.NodeID)
			}
			slices.Sort(got)
			if !slices.Equal(got, nodes) {
				return strings.Join(got, ","), false
			}
			return "", false
		})
		c.verdict(h.t, "Positions", raced, wrong)
	},
}, {
	// A ROW'S INSTANT IS THE STORE'S, NEVER THE WRITER'S. Every row pairs
	// the instant its writer stamped (At, the writer's clock) with the instant
	// the store took it (StoredAt, the broker's): the fleet's one reading of
	// each node's clock against its broker's, which the clock_skew alarm
	// compares. A listing handing back the writer's stamp would read every node
	// as in time with its broker, and one keeping a stamp the writer put in the
	// field would let a writer say what the broker's clock read.
	//
	// The store's clock is this machine's wherever the suite runs, so the
	// instant lies between the wall clock read before the put and after it; the
	// row's own stamp is the fixed base, months earlier, so neither can pass
	// for the other.
	name: "a row read back carries the instant its store took it",
	fn: func(h *fleetHarness) {
		for write := range 2 {
			before := time.Now().UTC()
			if err := h.f.PutPositions(h.ctx, coord.NodePositions{
				NodeID: "n0", At: h.now(),
				// AN INSTANT THE WRITER MAY NOT SET: nothing put here is
				// stored.
				StoredAt: coord.StoredOn[coord.InPositions](h.now().Add(-time.Hour)),
				Domains:  map[string]coord.DomainPosition{"tracker": {Seq: 1, AppliedThrough: 1}},
			}); err != nil {
				h.t.Fatalf("PutPositions (write %d): %v", write+1, err)
			}
			after := time.Now().UTC()
			rows, _, err := h.f.ReadablePositions(h.ctx)
			if err != nil {
				h.t.Fatalf("Positions: %v", err)
			}
			if len(rows) != 1 || rows[0].NodeID != "n0" {
				h.t.Fatalf("the register lists %+v, want n0's row alone", rows)
			}
			row := rows[0]
			if !row.At.Equal(h.now()) {
				h.t.Errorf("write %d: the row came back stamped %v, want the writer's %v",
					write+1, row.At, h.now())
			}
			// EACH WRITE'S OWN INSTANT, the second's after the first's: the
			// instant of the row as it stands, never of the first write.
			stored := row.StoredAt.Shown()
			if stored.Before(before) || stored.After(after) {
				h.t.Errorf("write %d: the row came back stored at %v, outside the "+
					"%v to %v its put took — the writer's stamp or the instant "+
					"it offered stands in for the store's", write+1, stored,
					before, after)
			}
			if stored.Location() != time.UTC {
				h.t.Errorf("write %d: the stored instant is in %v, want UTC as every "+
					"instant the store answers", write+1, stored.Location())
			}
		}
	},
}, {
	// A HOLD'S REVISION IS THE STORE'S, NEVER THE WRITER'S. The trim ignores
	// a hold only once it has watched one write of it stand unrenewed past
	// its bound, and it names that write by this revision. A renewal handed
	// back under the revision before it reads as a live pin left standing,
	// which the trim then ignores; a revision the writer could set would let
	// a writer decide what the trim watched.
	name: "a trim hold read back carries its store's revision",
	fn: func(h *fleetHarness) {
		const owner, other = "n0/backup", "n1/join"
		put := func(who string, revision uint64) {
			h.t.Helper()
			if err := h.f.PutHold(h.ctx, coord.TrimHold{Owner: who, Revision: revision,
				Streams: map[string]coord.Position{"LOG": {Stream: "LOG", Generation: 1, Seq: 5}},
			}); err != nil {
				h.t.Fatalf("PutHold(%s): %v", who, err)
			}
		}
		revisionOf := func(who string) uint64 {
			h.t.Helper()
			holds, err := h.f.Holds(h.ctx)
			if err != nil {
				h.t.Fatalf("Holds: %v", err)
			}
			for _, hold := range holds {
				if hold.Owner == who {
					return hold.Revision
				}
			}
			h.t.Fatalf("the register lists %+v, with no hold of %s's", holds, who)
			return 0
		}
		const offered = 1 << 62
		put(owner, offered)
		first := revisionOf(owner)
		if first == 0 || first == offered {
			h.t.Fatalf("the hold came back at revision %d: want the store's own, "+
				"neither zero (a hold the trim never watches) nor the %d its "+
				"writer offered", first, uint64(offered))
		}
		put(owner, offered)
		renewed := revisionOf(owner)
		if renewed == first {
			h.t.Fatalf("a renewal came back at revision %d, the first write's: "+
				"the trim would read a renewed hold as one left standing and "+
				"ignore a live pin", renewed)
		}
		if err := h.f.ReleaseHold(h.ctx, owner); err != nil {
			h.t.Fatalf("ReleaseHold: %v", err)
		}
		put(owner, offered)
		if again := revisionOf(owner); again == first || again == renewed {
			h.t.Fatalf("a hold taken again after its release came back at "+
				"revision %d, one an earlier hold of the owner's held (%d, %d)",
				again, first, renewed)
		}
		put(other, 0)
		if theirs := revisionOf(other); theirs == 0 {
			h.t.Fatalf("a second owner's hold came back at revision 0, which " +
				"the trim never watches")
		}
	},
}, {
	// The retention sweep lists the registry to decide which removed
	// seats' mailboxes to retire, and it rewrites the records it judges
	// while other nodes' sweeps are listing them.
	name: "a mailbox record rewritten throughout a listing is in every listing, once",
	fn: func(h *fleetHarness) {
		handles := []string{"ceo", "cto", "eng", "ops", "pm"}
		// A cell per handle, written only by that handle's rewriter.
		type held struct{ rec coord.MailboxRecord }
		records := map[string]*held{}
		for _, handle := range handles {
			rec, created := h.createMailbox(seat(handle))
			if !created {
				h.t.Fatalf("CreateMailbox(%s) found a record in an empty store", handle)
			}
			records[handle] = &held{rec}
		}
		c := startChurn([]string{"ceo", "eng", "pm"}, func(handle string) error {
			cell := records[handle]
			next := cell.rec
			next.Absent = next.Version%2 == 0
			stored, ok, err := h.f.UpdateMailbox(h.ctx, next)
			if err == nil && !ok {
				err = fmt.Errorf("lost a race nobody else was in, at version %d", next.Version)
			}
			if err != nil {
				return err
			}
			cell.rec = stored
			return nil
		})
		// The registry lists in SEAT-ID order, so that is the order
		// every listing must come back in.
		want := slices.Clone(handles)
		slices.SortFunc(want, func(a, b string) int {
			return strings.Compare(seatID(a).String(), seatID(b).String())
		})
		raced, wrong := c.readThrough(h.ctx, func() (string, bool) {
			recs, err := h.f.Mailboxes(h.ctx)
			if err != nil {
				return fmt.Sprintf("Mailboxes: %v", err), true
			}
			got := make([]string, 0, len(recs))
			for _, r := range recs {
				got = append(got, r.Handle)
			}
			if !slices.Equal(got, want) {
				return strings.Join(got, ","), false
			}
			return "", false
		})
		c.verdict(h.t, "Mailboxes", raced, wrong)
	},
}, {
	// The retention sweep lists everybody holding chat read state to decide
	// whose to forget, while people go on reading: every flush rewrites the
	// reader's one record. A reader listed twice is judged twice in a tick;
	// one missed is not judged at all.
	name: "a chat read record flushed throughout a listing is in every listing, once",
	fn: func(h *fleetHarness) {
		handles := []string{"ceo", "cto", "eng", "ops", "pm"}
		for _, handle := range handles {
			h.advanceChatRead(handle, ChatID("general"), 1)
		}
		// A cursor per writer, moved only by that writer.
		cursors := map[string]*int64{}
		for _, handle := range handles {
			cursors[handle] = new(int64)
		}
		c := startChurn([]string{"ceo", "eng", "pm"}, func(handle string) error {
			*cursors[handle]++
			_, err := h.f.AdvanceChatRead(h.ctx, handle, coord.ChatReadDelta{
				Cursors: map[string]int64{ChatID("general"): 1 + *cursors[handle]}, At: h.now(),
			})
			return err
		})
		raced, wrong := c.readThrough(h.ctx, func() (string, bool) {
			readers, err := h.f.ChatReaders(h.ctx)
			if err != nil {
				return fmt.Sprintf("ChatReaders: %v", err), true
			}
			got := make([]string, 0, len(readers))
			for _, r := range readers {
				got = append(got, r.Handle)
			}
			if !slices.Equal(got, handles) {
				return strings.Join(got, ","), false
			}
			return "", false
		})
		c.verdict(h.t, "ChatReaders", raced, wrong)
	},
}}

func (h *fleetHarness) putPositions(node string, seq uint64) {
	h.t.Helper()
	if err := h.f.PutPositions(h.ctx, coord.NodePositions{
		NodeID:  node,
		Domains: map[string]coord.DomainPosition{"tracker": {Seq: seq, AppliedThrough: seq}},
	}); err != nil {
		h.t.Fatalf("PutPositions(%s): %v", node, err)
	}
}
