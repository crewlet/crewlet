package coordtest

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- what people were told on their devices ------------------------------ //

// pushToldAt is an instant as a tracker's row holds one, finer than a second.
var pushToldAt = time.Date(2026, 12, 23, 9, 30, 0, 123456000, time.UTC)

func pushTold(person string) coord.PushTold {
	return coord.PushTold{Person: person, Before: pushToldAt.Add(-time.Hour),
		Dated: map[string]map[string]time.Time{"work": {"abcd-_12": pushToldAt},
			"chat": {"abcd-_12": pushToldAt.Add(time.Microsecond), "ABCD0123": pushToldAt}},
		Marked: map[string]map[string]int64{"budgets": {"zyxw9876": 7}}}
}

// sameTold reports two records that say the same, whatever version each is at.
func sameTold(a, b coord.PushTold) bool {
	return a.Person == b.Person && a.Before.Equal(b.Before) &&
		maps.EqualFunc(a.Marked, b.Marked, maps.Equal[map[string]int64]) &&
		maps.EqualFunc(a.Dated, b.Dated, func(x, y map[string]time.Time) bool {
			return maps.EqualFunc(x, y, time.Time.Equal)
		})
}

// putTold writes t and answers it as it is now held.
func putTold(h *fleetHarness, t coord.PushTold) coord.PushTold {
	h.t.Helper()
	held, won, err := h.f.PutPushTold(h.ctx, t)
	if err != nil || !won || held.Version == 0 || !sameTold(held, t) {
		h.t.Fatalf("PutPushTold(%+v) = %+v, %v, %v; want it held as written", t, held, won, err)
	}
	return held
}

var pushToldCases = []fleetCase{{
	// TWO NODES THAT BOTH THINK THEY TELL PEOPLE never undo each other: a write
	// holds only at the version it was read at, no version being a person who
	// has no record.
	name: "a write and a delete hold only at the version read",
	fn: func(h *fleetHarness) {
		first := putTold(h, pushTold(pushPersonAda))
		if _, won, err := h.f.PutPushTold(h.ctx, pushTold(pushPersonAda)); err != nil || won {
			h.t.Errorf("a first write beside a record = %v, %v; want it refused", won, err)
		}
		next := first
		next.Marked = map[string]map[string]int64{"budgets": {"zyxw9876": 8}}
		second := putTold(h, next)
		if second.Version == first.Version {
			h.t.Errorf("a second write answered the first one's version %d", first.Version)
		}
		if _, won, err := h.f.PutPushTold(h.ctx, first); err != nil || won {
			h.t.Errorf("a write at a stale version = %v, %v; want it refused", won, err)
		}
		if gone, err := h.f.DeletePushTold(h.ctx, first); err != nil || gone {
			h.t.Errorf("a delete at a stale version = %v, %v; want it refused", gone, err)
		}
		if gone, err := h.f.DeletePushTold(h.ctx, second); err != nil || !gone {
			h.t.Errorf("a delete at the version held = %v, %v; want it taken", gone, err)
		}
		if _, won, err := h.f.PutPushTold(h.ctx, second); err != nil || won {
			h.t.Errorf("a write of a record since deleted = %v, %v; want it refused, not written back", won, err)
		}
		putTold(h, pushTold(pushPersonAda))
	},
}, {
	// AN INSTANT IS WHAT TELLS SOMETHING NEW FROM WHAT WAS SAID, so one read
	// back a hair off is everything told again.
	name: "every person's is its own record, listed by person exactly as written",
	fn: func(h *fleetHarness) {
		for _, person := range []string{pushPersonGrey, pushPersonAda} {
			putTold(h, pushTold(person))
		}
		all, err := h.f.ListPushTold(h.ctx)
		if err != nil || len(all) != 2 {
			h.t.Fatalf("ListPushTold = %+v, %v; want two", all, err)
		}
		for i, person := range []string{pushPersonAda, pushPersonGrey} {
			if !sameTold(all[i], pushTold(person)) || all[i].Version == 0 {
				h.t.Errorf("record %d reads %+v, want %s's as written", i, all[i], person)
			}
		}
		// WHAT ITS READER THEN DOES WITH ITS COPY is no write.
		clear(all[0].Dated)
		all[0].Marked["budgets"]["zyxw9876"] = 99
		if again, err := h.f.ListPushTold(h.ctx); err != nil || !sameTold(again[0], pushTold(pushPersonAda)) {
			h.t.Errorf("a reader's changes to its copy reached the store: %+v, %v", again, err)
		}
	},
}, {
	// THE SHAPES ARE THE GUARD: neither a person's name nor what waits on them
	// is ever written here.
	name: "what is not the promised shape is refused and leaves nothing",
	fn: func(h *fleetHarness) {
		dated := func(source, entry string, at time.Time) coord.PushTold {
			return coord.PushTold{Person: pushPersonAda,
				Dated: map[string]map[string]time.Time{source: {entry: at}}}
		}
		marked := func(source, entry string) coord.PushTold {
			return coord.PushTold{Person: pushPersonAda, Marked: map[string]map[string]int64{source: {entry: 1}}}
		}
		// EACH BOUND IS THE RECORD'S, however many parts of the engine share it.
		manyDated, manyMarked, manySources := pushTold(pushPersonAda), pushTold(pushPersonAda), pushTold(pushPersonAda)
		for i := range coord.MaxPushToldDated {
			manyDated.Dated["chat"][fmt.Sprintf("%08d", i)] = pushToldAt
		}
		manyMarked.Marked["atlas"] = map[string]int64{}
		for i := range coord.MaxPushToldMarked {
			manyMarked.Marked["atlas"][fmt.Sprintf("%08d", i)] = 1
		}
		for i := range coord.MaxPushToldSources {
			manySources.Marked[strings.Repeat("s", i+1)] = map[string]int64{"abcd0123": 1}
		}
		elsewhere := time.FixedZone("elsewhere", 3600)
		for name, bad := range map[string]coord.PushTold{
			"a name as its person":     {Person: "ada"},
			"words as an entry":        marked("work", "Pay Bob!"),
			"an address as an entry":   dated("work", strings.Repeat("a", 40), pushToldAt),
			"words as a source":        marked("Pay Bob", "abcd0123"),
			"no instant":               dated("work", "abcd0123", time.Time{}),
			"a local instant":          dated("work", "abcd0123", pushToldAt.In(elsewhere)),
			"a local bound":            {Person: pushPersonAda, Before: pushToldAt.In(elsewhere)},
			"too much dated":           manyDated,
			"too much that is undated": manyMarked,
			"too many sources":         manySources,
		} {
			if _, won, err := h.f.PutPushTold(h.ctx, bad); err == nil || won {
				h.t.Errorf("PutPushTold with %s: %v, %v; want it refused", name, won, err)
			}
		}
		if all, _ := h.f.ListPushTold(context.WithoutCancel(h.ctx)); len(all) != 0 {
			h.t.Errorf("a refused record left %+v behind", all)
		}
	},
}}
