package statelog

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A READMISSION OUTDATES A ROW ONCE EVERY RECORD THE ROW NAMES IS FROM BEFORE IT: by the log's order, and past its own sequence by the
// broker's instants, further apart than that clock may go back. A doubt keeps what the row said, and so does a readmission that
// doesn't say where the node stood. How far the node had ever read, whether it asks what becomes of that, and whether the log diverged
// are the record's where it says them, and as the row said it where it doesn't. WHERE BOTH NAME ONE PLACE the more careful word counts
// of each, since either may be the later one.
//
// Mutations: judge by the checkpoint alone; by the instants alone, or the order alone; leave the clock no room; count another log's
// sequences; take a readmission that names no place for one at 0; lose that the row said the log diverged, or carry that elsewhere;
// lose how far the node had ever read, or that it asks; take what the record doesn't say for a no; keep the row's word against one
// that says so; go by the row alone or by the record alone where both name one place; take a row that doesn't say whether it asks
// for one that says no.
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

	// THE RECORD SAYS IT ALL, yes or no, for each of the three.
	for name, says := range map[string]func(*coord.DomainPosition){
		"how far it had read":                 stood(12, atHour(4)),
		"that it had read nothing more":       func(*coord.DomainPosition) {},
		"that it asks":                        asks(true),
		"that it asks nothing":                asks(false),
		"that the log diverged":               diverged,
		"all of it":                           func(p *coord.DomainPosition) { diverged(p); asks(true)(p); stood(12, atHour(4))(p) },
		"how far it had read, and asks of no": func(p *coord.DomainPosition) { asks(false)(p); stood(12, atHour(4))(p) },
	} {
		whole := with(found, says)
		back := Readmission{Seq: 6, When: when, At: &whole, Whole: true}
		for row, was := range map[string]coord.DomainPosition{
			"a row this node knows nothing of": {},
			"one from before":                  read(9, atHour(4)),
			"one from before that said else": with(read(9, atHour(4)), stood(11, atHour(4)), diverged,
				func(p *coord.DomainPosition) { p.Asks = new(whole.Asks == nil || !*whole.Asks) }),
		} {
			if now, outdated := back.Outdates(was); !outdated || now != whole {
				t.Errorf("the record says %s, of %s: %+v (outdated: %v), want %+v", name, row, now, outdated, whole)
			}
		}
	}

	// ONE PLACE, said twice: which word is the later one doesn't show, so neither order may lose anything of either.
	nothing := func(*coord.DomainPosition) {}
	on := func(log int, gen uint32, seq uint64) func(*coord.DomainPosition) {
		return func(p *coord.DomainPosition) {
			p.Stood = coord.StoodIn{StreamCreatedAt: atHour(log), Generation: gen, Seq: seq, StoredAt: atHour(2)}
		}
	}
	for name, c := range map[string]struct{ one, other, want func(*coord.DomainPosition) }{
		"it diverged by one":                       {diverged, nothing, diverged},
		"it asks by one":                           {asks(true), asks(false), asks(true)},
		"it asks by one, the other doesn't say":    {asks(true), nothing, asks(true)},
		"it asks nothing by one, no word by other": {asks(false), nothing, nothing},
		"it asks nothing by both":                  {asks(false), asks(false), asks(false)},
		"it had read further by one":               {stood(12, atHour(4)), stood(11, atHour(3)), stood(12, atHour(4))},
		"it had read further in the same instant":  {stood(12, atHour(4)), stood(11, atHour(4)), stood(12, atHour(4))},
		"it had read more by one alone":            {stood(12, atHour(4)), nothing, stood(12, atHour(4))},
		"it had read an earlier log":               {on(-1, 0, 2), on(0, 0, 9), on(-1, 0, 2)},
		"it opened a generation after that":        {on(-1, 0, 9), on(0, 1, 2), on(0, 1, 2)},
		"it stood in a later generation":           {on(0, 1, 9), on(0, 2, 2), on(0, 2, 2)},
		"it had read two earlier logs":             {on(-2, 0, 2), on(-1, 0, 9), on(-2, 0, 2)},
		"it opened one on the later of those":      {on(-2, 0, 9), on(-1, 1, 2), on(-1, 1, 2)},
	} {
		one, other, want := with(found, c.one), with(found, c.other), with(found, c.want)
		for order, p := range map[string][2]coord.DomainPosition{"the record": {other, one}, "the row": {one, other}} {
			row, record := p[0], p[1]
			now, outdated := Readmission{Seq: 6, When: when, At: &record, Whole: true}.Outdates(row)
			if !ShownBy("", "", now, when).Same(ShownBy("", "", want, when)) || outdated == ShownBy("", "", row, when).Same(ShownBy("", "", want, when)) {
				t.Errorf("%s, which is %s: %+v (outdated: %v), want %+v", name, order, now, outdated, want)
			}
			if again, outdated := (Readmission{Seq: 6, When: when, At: &record, Whole: true}).Outdates(now); outdated {
				t.Errorf("%s, which is %s: what came of it is outdated again, by %+v", name, order, again)
			}
		}
	}
}

// ONLY A READMISSION'S RECORD SAYS WHAT ELSE THE ROW SAID: an eviction is held against the place alone.
//
// Mutations: say it in both; say it in neither.
func TestAStampSaysWhatElseTheRowSaidToAReadmissionAlone(t *testing.T) {
	t.Parallel()
	at := &PeerStands{Generation: 3, Seq: 7, Row: &RowSaid{LogDiverged: true}}
	stamp := Stamp{stands: at}
	if got := stamp.Stands(true); got == nil || got.Row == nil || !got.Row.LogDiverged || !got.Same(*at) {
		t.Errorf("a readmission's record names %+v, want %+v whole", got, at)
	}
	if got := stamp.Stands(false); got == nil || got.Row != nil || !got.Same(*at) || at.Row == nil {
		t.Errorf("an eviction's record names %+v, want the place of %+v alone", got, at)
	}
	if got := (Stamp{}).Stands(true); got != nil {
		t.Errorf("beside a register that is away the record names %+v, want no place", got)
	}
}
