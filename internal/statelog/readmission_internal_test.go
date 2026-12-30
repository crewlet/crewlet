package statelog

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A READMISSION OUTDATES A ROW ONCE EVERY RECORD THE ROW NAMES IS FROM BEFORE IT: by the log's order, and past its own sequence by the
// broker's instants, further apart than that clock may go back. A doubt keeps what the row said, and so does a readmission that
// doesn't say where the node stood. How far the node had ever read stays as the row said it, and whether it asks what becomes of that.
//
// Mutations: judge by the checkpoint alone; by the instants alone, or the order alone; leave the clock no room; count another log's
// sequences; take a readmission that names no place for one at 0; lose that the row said the log diverged, or carry that elsewhere;
// lose how far the node had ever read, or that it asks.
func TestWhatAReadmissionOutdates(t *testing.T) {
	t.Parallel()
	when := atHour(5)
	read := func(seq uint64, stored time.Time) coord.DomainPosition {
		return coord.DomainPosition{StreamCreatedAt: atHour(0), Seq: seq, CheckpointStoredAt: stored}
	}
	with := func(at coord.DomainPosition, fs ...func(*coord.DomainPosition)) coord.DomainPosition {
		for _, f := range fs {
			f(&at)
		}
		return at
	}
	stood := func(seq uint64, stored time.Time) func(*coord.DomainPosition) {
		return func(p *coord.DomainPosition) {
			p.Stood = coord.StoodIn{StreamCreatedAt: atHour(0), Seq: seq, StoredAt: stored}
		}
	}
	opener := func(seq uint64, stored time.Time) func(*coord.DomainPosition) {
		return func(p *coord.DomainPosition) { p.OpenerSeq, p.OpenerStoredAt = seq, stored }
	}
	remade := func(p *coord.DomainPosition) { p.StreamCreatedAt = atHour(1) }
	diverged := func(p *coord.DomainPosition) { p.LogDiverged = true }
	asks := func(it bool) func(*coord.DomainPosition) { return func(p *coord.DomainPosition) { p.Asks = &it } }
	found := read(3, atHour(3))
	for name, c := range map[string]struct {
		row  coord.DomainPosition
		at   *coord.DomainPosition
		want bool
	}{
		"it had read less":                          {read(2, atHour(2)), &found, true},
		"it had read nothing":                       {read(0, time.Time{}), &found, true},
		"it had read more, which the log lost":      {read(9, atHour(4)), &found, true},
		"it had stood further":                      {with(found, stood(9, atHour(4))), &found, false},
		"it had read more, and stood further yet":   {with(read(9, atHour(4)), stood(12, atHour(4))), &found, true},
		"it was before that by the log's order":     {read(4, when.Add(time.Second)), &found, true},
		"it says the same":                          {found, &found, false},
		"it had read the readmission":               {read(6, when), &found, false},
		"it had read on":                            {read(9, atHour(6)), &found, false},
		"it had stood further since":                {with(read(2, atHour(2)), stood(9, atHour(6))), &found, false},
		"it was placed by a later generation":       {with(read(2, atHour(2)), opener(9, atHour(6))), &found, false},
		"the clock went back as far as it may":      {read(9, when.Add(-EvictionRoom)), &found, false},
		"further than a clock goes back":            {read(9, when.Add(-EvictionRoom-time.Millisecond)), &found, true},
		"what it had read further has no instant":   {read(9, time.Time{}), &found, false},
		"it counts another log's records, later":    {with(read(2, atHour(6)), remade), &found, false},
		"it counts another log's records":           {with(read(2, atHour(2)), remade), &found, true},
		"the register was away at the readmission":  {read(9, atHour(4)), nil, false},
		"the register held no row at that":          {read(9, atHour(4)), &coord.DomainPosition{}, false},
		"it said the log diverged, and still stood": {with(found, diverged), &found, false},
		"it said the log diverged elsewhere":        {with(read(9, atHour(4)), diverged), &found, true},
		"it asked, and still stood":                 {with(found, asks(true)), &found, false},
		"it didn't ask, and still stood":            {with(found, asks(false)), &found, false},
		"it had read more, and asked":               {with(read(9, atHour(4)), asks(true)), &found, true},
	} {
		now, outdated := Readmission{Seq: 6, When: when, At: c.at}.Outdates(c.row)
		want := c.row
		if c.want {
			want = found
			want.Stood, want.Asks = c.row.Stood, c.row.Asks
		}
		if outdated != c.want || now != want {
			t.Errorf("%s: %+v (outdated: %v), want %+v", name, now, outdated, want)
		}
	}
}
