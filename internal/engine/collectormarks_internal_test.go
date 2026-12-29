package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/statelog"
)

// TWO COMPANIES WHOSE NODES' FILES SAY THE SAME BUCKET FIND EACH OTHER THERE, and a node knows its own company's marks,
// whichever of its nodes left them, by the fleet's record.
//
// Mutation: build the collector without the record.
func TestTheEnginesCollectorFindsAnotherCompanysInItsBucket(t *testing.T) {
	t.Parallel()
	boot := config.DefaultBootstrap()
	boot.Store.Objects = bucketOn(s3fake.Start(t, "files"))
	node := func(fleet *coordmemory.Fleet) func() *collect.Held {
		e := filesNode(t, fleet, &boot)
		e.id, e.backends.Coord = "data-a", coordmemory.New()
		c, err := e.newCollector(e.Objects(), collect.References{&namedNothing{}})
		if err != nil {
			t.Fatal(err)
		}
		return func() *collect.Held {
			t.Helper()
			r, passErr := c.Collect(t.Context())
			if passErr != nil || !r.Completed {
				t.Fatalf("Collect = %+v, %v", r, passErr)
			}
			return r.Held
		}
	}
	company := coordmemory.NewFleet()
	first, second, another := node(company), node(company), node(coordmemory.NewFleet())
	if a, b := first(), second(); a != nil || b != nil {
		t.Fatalf("the nodes of one company are held by %+v and %+v", a, b)
	}
	if held := another(); held == nil || held.Beside {
		t.Fatalf("another company that comes to the bucket is held by %+v, want it by the first one, there before", held)
	}
	if a, b := first(), second(); a == nil || !a.Beside || b == nil || !b.Beside {
		t.Errorf("beside another company the nodes of the first one are held by %+v and %+v", a, b)
	}
}

// ONE NODE SAYS THAT ANOTHER COMPANY WORKS IN THE STORE: the holder of the collector's duty, as the store is one the whole
// fleet shares, and only while both do. One that was there before is nobody's to act on.
//
// Mutations: read it on every node; read it of one that is gone.
func TestTheHolderAloneSaysThatAnotherCompanyWorksInItsStore(t *testing.T) {
	t.Parallel()
	e, duty, _ := collectorNode(t, &namedNothing{})
	left := time.Date(2026, 9, 1, 11, 40, 0, 0, time.UTC)
	for i, tc := range []struct {
		name          string
		holds, beside bool
	}{
		{"the holder, beside another", true, true},
		{"the holder, after another", true, false},
		{"no holder", false, true},
	} {
		e.settleCollector(duty, tc.holds, nil)
		later := left.Add(time.Duration(i+1) * collect.CollectInterval)
		duty.collector.Restore(collect.Status{Collect: collect.CollectionReport{At: later, Completed: true,
			Held: &collect.Held{Left: left, Until: left.Add(collect.QuietFor), Beside: tc.beside}}})
		want := time.Time{}
		if tc.holds && tc.beside {
			want = left
		}
		var r statelog.Reading
		e.objectsReading(time.Now(), &r)
		if !r.ObjectsBeside.Equal(want) {
			t.Errorf("%s: another company was last there at %s, want %s", tc.name, r.ObjectsBeside, want)
		}
	}
}
