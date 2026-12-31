package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHOEVER DECIDES A LOSS IS TOLD FIRST WHAT ELSE GOES WITH IT, also where nothing but the log's lost beginning says that
// there is one: that is refused, and the force flag named, only once somebody has confirmed.
//
// THE REFUSAL THAT SENDS TO EVICT A PEER is where that loss is decided: after the eviction nothing asks about it again.
//
// Mutations: leave that refusal out; say it of an eviction that costs nothing; say it only where the view asks for a flag; say it of a log that is whole; say it of rows that hold the
// beginning.
func TestWhatElseGoesWithALossIsSaidBeforeItIsConfirmed(t *testing.T) {
	t.Parallel()
	created := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	from := func(keyed time.Time, first uint64) statelog.ReanchorInputs {
		return statelog.ReanchorInputs{Stream: "CREWLET_X_LOG", StreamCreatedAt: created, KeyedTo: keyed, ClaimsIdentity: true,
			Position: 9, FirstSeq: first, LastSeq: 9}
	}
	evicting := func(records int, uncounted bool) statelog.ReanchorInputs {
		in := from(created, 1)
		in.AfterEviction = statelog.VoidedBy{SkippedRecords: statelog.SkippedRecords{Records: records}, Uncounted: uncounted}
		return in
	}
	for name, tc := range map[string]struct {
		view  ReanchorView
		in    statelog.ReanchorInputs
		said  bool
		begun bool // whether it names the records that are gone
	}{
		"a log built again lost its beginning":      {in: from(created.Add(-time.Hour), 5), said: true, begun: true},
		"an empty database over such a log":         {in: from(time.Time{}, 5), said: true, begun: true},
		"a log built again is whole":                {in: from(created.Add(-time.Hour), 1)},
		"the rows' own log, which a trim shortened": {in: from(created, 5)},
		"what evicting a peer gives up is counted":  {view: ReanchorView{Splitting: "evict it"}, in: evicting(3, false), said: true},
		"nor is it counted yet":                     {view: ReanchorView{Refusal: "evict it"}, in: evicting(0, true), said: true},
		"evicting a peer gives nothing up":          {view: ReanchorView{Splitting: "evict it"}, in: evicting(0, false)},
		"nobody is sent to evict":                   {in: evicting(3, false)},
		"something is asked about already":          {view: ReanchorView{Discarding: "it holds records"}, in: from(created, 1), said: true},
	} {
		leaves, gives := tc.view, tc.view
		leaves.sayWhatElseGoes(tc.in, true, nil)
		gives.sayWhatElseGoes(tc.in, false, iamdomain.Domain{})
		if (leaves.LeavesOut != "") != tc.said || leaves.GivesBack != "" || (gives.GivesBack != "") != tc.said || gives.LeavesOut != "" {
			t.Errorf("%s: says %q and %q, want something of each: %v", name, leaves.LeavesOut, gives.GivesBack, tc.said)
		}
		for _, said := range []string{leaves.LeavesOut, gives.GivesBack} {
			if strings.Contains(said, "lost its first records (1 to 4)") != tc.begun {
				t.Errorf("%s: says %q, want it to name what is gone: %v", name, said, tc.begun)
			}
		}
	}
}

// A DAMAGED TRIM ROW IS NAMED ONCE IN WHAT THE OPERATOR IS SHOWN: a refusal is shown alone, so one that another part of the status names
// is said beside it all the same.
//
// Mutations: go by every part of the status, whichever is shown; say it beside a part that names it.
func TestADamagedRowIsSaidBesideWhatIsShown(t *testing.T) {
	t.Parallel()
	in := statelog.ReanchorInputs{Stream: "CREWLET_X_LOG", FloorUnread: coord.ErrFloorUnreadable, Damaged: []string{"CREWLET_X_LOG"}}
	const names = "The trim's row for CREWLET_X_LOG is damaged and stays so"
	for name, tc := range map[string]struct {
		view ReanchorView
		said bool
	}{
		"nothing is asked":                      {ReanchorView{Case: statelog.ReanchorRestored}, true},
		"what it asks names it":                 {ReanchorView{Case: statelog.ReanchorRestored, Lacking: names}, false},
		"what comes first names it":             {ReanchorView{Case: statelog.ReanchorRestored, ReadElsewhere: names}, false},
		"what it gives up names it":             {ReanchorView{Case: statelog.ReanchorRestored, Discarding: names}, false},
		"the refusal names it":                  {ReanchorView{Refusal: names}, false},
		"the split names it":                    {ReanchorView{Case: statelog.ReanchorRestored, Splitting: names}, false},
		"only what the refusal hides names it":  {ReanchorView{Refusal: "nothing", Lacking: names, Splitting: names}, true},
		"only what the split would hide has it": {ReanchorView{Case: statelog.ReanchorRestored, Splitting: "evict it", Lacking: names}, true},
	} {
		tc.view.sayFirst(in)
		if (tc.view.DamagedRows != "") != tc.said {
			t.Errorf("%s: says %q, want something: %v", name, tc.view.DamagedRows, tc.said)
		}
	}
}
