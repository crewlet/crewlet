package statelog_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A ROW THAT SHOWS ANYTHING ELSE IS KEPT ANEW, and one that shows the same isn't, whenever either said it: a start goes by what was
// kept, so each thing that it judges by has to make a difference here.
//
// Mutation: leave out any one of what is compared.
func TestWhatAPeersRowShowedIsTheSame(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	shown := func(change func(*coord.DomainPosition)) statelog.PeerShown {
		row := coord.DomainPosition{StreamCreatedAt: at, Generation: 2, Seq: 7, CheckpointStoredAt: at.Add(time.Minute), Asks: new(false),
			Stood: coord.StoodIn{StreamCreatedAt: at, Generation: 2, Seq: 9, StoredAt: at.Add(2 * time.Minute)}}
		if change != nil {
			change(&row)
		}
		return statelog.ShownBy("CREWLET_TRACKER_LOG", "node-x", row, at)
	}
	later := shown(nil)
	later.Said = at.Add(time.Hour)
	if !shown(nil).Same(later) {
		t.Error("a row that says the same an hour later shows something else")
	}
	for what, change := range map[string]func(*coord.DomainPosition){
		"another log":                      func(p *coord.DomainPosition) { p.StreamCreatedAt = at.Add(time.Second) },
		"another generation":               func(p *coord.DomainPosition) { p.Generation++ },
		"another place":                    func(p *coord.DomainPosition) { p.Seq++ },
		"another record there":             func(p *coord.DomainPosition) { p.CheckpointStoredAt = at },
		"that the log diverged":            func(p *coord.DomainPosition) { p.LogDiverged = true },
		"no place":                         func(p *coord.DomainPosition) { p.Unplaced = true },
		"that it asks":                     func(p *coord.DomainPosition) { p.Asks = new(true) },
		"not whether it asks":              func(p *coord.DomainPosition) { p.Asks = nil },
		"that it had read another log":     func(p *coord.DomainPosition) { p.Stood.StreamCreatedAt = at.Add(time.Second) },
		"that it had read a generation on": func(p *coord.DomainPosition) { p.Stood.Generation++ },
		"that it had read further":         func(p *coord.DomainPosition) { p.Stood.Seq++ },
		"that it had read another record":  func(p *coord.DomainPosition) { p.Stood.StoredAt = at },
	} {
		if other := shown(change); shown(nil).Same(other) || other.Same(shown(nil)) {
			t.Errorf("a row that shows %s is taken for one that shows the same", what)
		}
	}
}
