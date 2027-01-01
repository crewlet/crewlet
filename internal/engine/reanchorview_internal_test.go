package engine

import (
	"strings"
	"testing"
	"time"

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
		"what evicting a peer gives up is counted":  {view: ReanchorView{Barred: "evict it"}, in: evicting(3, false), said: true},
		"nor is it counted yet":                     {view: ReanchorView{Refusal: "evict it"}, in: evicting(0, true), said: true},
		"evicting a peer gives nothing up":          {view: ReanchorView{Barred: "evict it"}, in: evicting(0, false)},
		"nobody is sent to evict":                   {in: evicting(3, false)},
		"something is asked about already":          {view: ReanchorView{Discarding: "it holds records"}, in: from(created, 1), said: true},
		"and so where the force flag is needed":     {view: ReanchorView{Forcing: "node-b reached 12"}, in: from(created, 1), said: true},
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
