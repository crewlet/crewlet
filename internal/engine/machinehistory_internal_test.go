package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// machinesLog is an advisor log's writes that keep the machines' minutes: refusing as
// many as refusals first, or answering that it has each already.
type machinesLog struct {
	estate.AdvisorWriter
	refusals int
	has      bool
	asked    []string // each write's operation
	kept     []advisordomain.Machines
}

func (l *machinesLog) RecordMachines(_ context.Context, c advisordomain.Call, m advisordomain.Machines) (statelog.Result, error) {
	l.asked = append(l.asked, c.OpID)
	switch {
	case l.refusals > 0:
		l.refusals--
		return statelog.Result{}, errors.New("no data node answered")
	case l.has:
		return statelog.Result{}, fmt.Errorf("%w: recorded already", advisordomain.ErrExists)
	}
	l.kept = append(l.kept, m)
	return statelog.Result{}, nil
}

// minutes is what the log keeps: each minute, and what its readings found busy of each
// machine's processors.
func (l *machinesLog) minutes() []string {
	var out []string
	for _, m := range l.kept {
		line := m.Minute.Format("15:04")
		for _, n := range m.Nodes {
			line += fmt.Sprintf(" %s%v", n.Node, n.Did.CPU)
		}
		out = append(out, line)
	}
	return out
}

// watchedMachines is the fleet a [machineHistory] counts, as a case says it stands.
type watchedMachines struct {
	t      *testing.T
	now    time.Time
	held   bool
	unread error // what asking for the duty fails with
	rows   map[string]coord.NodeStatusRecord
	log    *machinesLog // nil where none is reached
}

// watchMachines is a fleet at nine o'clock whose duty this node holds.
func watchMachines(t *testing.T) *watchedMachines {
	return &watchedMachines{t: t, now: time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC), held: true,
		rows: map[string]coord.NodeStatusRecord{}, log: &machinesLog{}}
}

// history is a node's duty over it.
func (w *watchedMachines) history() *machineHistory {
	return &machineHistory{
		claim: func(context.Context) (bool, error) { return w.held, w.unread },
		rows: func(context.Context) ([]coord.NodeStatusRecord, error) {
			return slices.Collect(maps.Values(w.rows)), nil
		},
		writes: func() (estate.AdvisorWriter, bool) { return w.log, w.log != nil },
		now:    func() time.Time { return w.now },
	}
}

// reads makes node's row the reading its meter took at, which found cores busy.
func (w *watchedMachines) reads(node string, at time.Time, cores float64) {
	w.rows[node] = coord.NodeStatusRecord{Node: node, Machine: &machine.Reading{At: at,
		CPU: &machine.CPU{Cores: 8, Used: &cores}}}
}

// pass runs h once, fails where it does not end as fails says, and moves time on by a
// reading.
func (w *watchedMachines) pass(h *machineHistory, fails bool) {
	w.t.Helper()
	if err := h.pass(w.t.Context()); (err != nil) != fails {
		w.t.Errorf("the pass at %s: %v, want it to fail %v", w.now.Format(time.TimeOnly), err, fails)
	}
	w.now = w.now.Add(coord.ReconcileInterval)
}

// keeps fails where the log's minutes are not want.
func (w *watchedMachines) keeps(label string, want ...string) {
	w.t.Helper()
	if got := w.log.minutes(); !slices.Equal(got, want) {
		w.t.Errorf("%s the log keeps %q, want %q", label, got, want)
	}
}

// A MINUTE HOLDS EACH READING OF IT ONCE, and is written when it is over: a row read
// again, as it was or as a replica that is behind still has it, is no new reading, and a
// node that has read nothing is in no minute.
//
// Mutations: count a row that has not moved, count any that is not the last one's, or
// write a minute before it is over, and a case goes red.
func TestAMinuteHoldsEachReadingOfAMachineOnce(t *testing.T) {
	t.Parallel()
	w := watchMachines(t)
	h := w.history()
	w.rows["unread"] = coord.NodeStatusRecord{Node: "unread"}
	for pass, b := range []struct {
		ago   time.Duration
		cores float64
	}{{time.Second, 7}, {5 * time.Second, 2}, {20 * time.Second, 2}, {46 * time.Second, 7}, {5 * time.Second, 4}} {
		w.reads("a", w.now, float64(pass))
		w.reads("b", w.now.Add(-b.ago), b.cores)
		if pass < 4 {
			w.keeps("while the minute runs")
		}
		w.pass(h, false)
	}
	w.keeps("once it is over", "09:00 a[3 6000 3000] b[1 2000 2000]")
}

// A MACHINE THAT IS GONE IS IN THE MINUTE IT WAS LAST READ IN AND IN NONE AFTER IT, though
// its row outlives it, and a node that takes the duty up meanwhile counts none of it.
//
// Mutation: count a row the first time it is seen, and a machine that has been gone for
// minutes is in one.
func TestAMachineThatIsGoneIsInNoLaterMinute(t *testing.T) {
	t.Parallel()
	w := watchMachines(t)
	minute := func(h *machineHistory, alive int) {
		for pass := range 4 {
			w.reads("a", w.now, 1)
			if pass < alive {
				w.reads("gone", w.now, 5)
			}
			w.pass(h, false)
		}
	}
	h := w.history()
	minute(h, 3)
	minute(h, 0)
	next := w.history()
	minute(next, 0)
	minute(next, 0)
	w.keeps("after both nodes", "09:00 a[3 3000 1000] gone[2 10000 5000]", "09:02 a[3 3000 1000]")
}

// A MINUTE THE LOG REFUSES IS WRITTEN AGAIN BEFORE ANY LATER ONE, under its own
// operation, so that one that landed though it was refused is not kept twice; and one the
// log has already is not written again.
//
// Mutations: drop a minute the log refused, write each attempt under an operation of its
// own, or keep one that exists, and a case goes red.
func TestAMinuteTheLogRefusesIsWrittenAgain(t *testing.T) {
	t.Parallel()
	w := watchMachines(t)
	w.log.refusals = 5
	h := w.history()
	for pass := range 13 {
		w.reads("a", w.now, 1)
		// The first minute is over at the fifth pass, and refused until the tenth.
		w.pass(h, pass >= 4 && pass < 9)
	}
	w.keeps("after five refusals", "09:00 a[3 3000 1000]", "09:01 a[4 4000 1000]", "09:02 a[4 4000 1000]")
	first := w.log.asked[0]
	if got := w.log.asked; len(got) != 8 || !slices.Equal(got[:6], slices.Repeat([]string{first}, 6)) ||
		got[6] == first || got[7] == got[6] {
		t.Errorf("the writes' operations are %q, want the first minute's six times, then one for each after it", got)
	}
	w.log.has = true
	for range 8 {
		w.reads("a", w.now, 1)
		w.pass(h, false)
	}
	if got := len(w.log.asked); got != 10 {
		t.Errorf("two minutes the log has already were written %d times, want once each", got-8)
	}
}

// THE MINUTES THAT WAIT FOR THE LOG ARE THE NEWEST HOUR'S: a log that takes none for
// longer costs the oldest, never the memory of the node that holds them.
//
// Mutation: keep them all, or the oldest, and the first the log takes is another.
func TestTheMinutesThatWaitForTheLogAreAnHours(t *testing.T) {
	t.Parallel()
	w := watchMachines(t)
	log := w.log
	w.log = nil
	h := w.history()
	for range 70 * 4 {
		w.reads("a", w.now, 1)
		_ = h.pass(t.Context())
		w.now = w.now.Add(coord.ReconcileInterval)
	}
	if got := len(h.unkept); got != maxUnkeptMinutes {
		t.Fatalf("%d minutes wait after seventy, want %d", got, maxUnkeptMinutes)
	}
	w.log = log
	w.reads("a", w.now, 1)
	w.pass(h, false)
	got := w.log.minutes()
	if len(got) != maxUnkeptMinutes+1 || got[0] != "09:09 a[4 4000 1000]" || got[len(got)-1] != "10:09 a[4 4000 1000]" {
		t.Errorf("the log took %d minutes from %q to %q, want the last hour's and the one just over", len(got), got[0],
			got[len(got)-1])
	}
}

// A NODE THAT LOSES THE DUTY COUNTS NO MORE OF ITS MINUTE, whose rest is the next one's
// to count, and still writes those that were over; one that could not ask loses only what
// it did not read.
//
// Mutations: go on with the minute when the duty is another's, drop those over with it,
// or drop the minute where the duty could not be asked for, and a case goes red.
func TestANodeThatLosesTheDutyCountsNoMoreOfItsMinute(t *testing.T) {
	t.Parallel()
	w := watchMachines(t)
	h := w.history()
	step := func(held bool, unread error, fails bool) {
		w.held, w.unread = held, unread
		w.reads("a", w.now, 1)
		w.pass(h, fails)
	}
	step(true, nil, false)
	step(true, nil, false)
	step(true, errors.New("the store did not answer"), true)
	step(true, nil, false)
	w.log.refusals = 1
	step(true, nil, true) // 09:01, the first minute over and refused
	step(false, nil, false)
	w.keeps("once the duty is another's", "09:00 a[2 2000 1000]")
	step(true, nil, false)
	step(true, nil, false)
	step(true, nil, false) // 09:02
	w.keeps("once it is this node's again", "09:00 a[2 2000 1000]", "09:01 a[1 1000 1000]")
}

// A CLOCK SET BACK A LITTLE GOES ON WITH ITS MINUTE, which is recorded once; one set back
// further begins another.
//
// Mutation: begin a minute whenever the clock names another, and the readings either side
// of the step are two records of one minute, the second refused.
func TestAClockSetBackALittleGoesOnWithItsMinute(t *testing.T) {
	t.Parallel()
	w := watchMachines(t)
	h := w.history()
	began := w.now
	for i, after := range []time.Duration{45 * time.Second, time.Minute, 50 * time.Second, 65 * time.Second,
		2 * time.Minute, -time.Hour, -time.Hour + time.Minute} {
		w.now = began.Add(after)
		w.reads("a", began.Add(time.Duration(i)*time.Second), 1)
		w.pass(h, false)
	}
	w.keeps("after both", "09:01 a[3 3000 1000]", "09:02 a[1 1000 1000]", "08:00 a[1 1000 1000]")
}

// A NODE THAT RUNS WORKERS COUNTS THE FLEET'S MACHINES FROM ITS START, off the rows they
// are on, until it is stopped; one that runs none counts nothing.
//
// Mutations: read the rows without their machines, start the duty whatever the node's
// roles, or leave its loop running, and a case goes red.
func TestANodeWithWorkersCountsTheFleetsMachines(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmemory.NewFleet()
		e := &Engine{backends: &Backends{Fleet: fleet}}
		e.profile.Roles = placement.Roles(placement.RoleSeats)
		e.startMachineHistory(t.Context())
		if e.machineHistory != nil {
			t.Fatal("a node that runs no workers counts the machines")
		}
		e.profile.Roles = placement.DefaultRoles()
		began := time.Now()
		measure := func() {
			for _, node := range []string{"a", "b"} {
				record := coord.NodeStatusRecord{Node: node, Epoch: 1, At: time.Now(),
					Machine: &machine.Reading{At: time.Now(), CPU: &machine.CPU{Cores: 8, Used: new(1.0)}}}
				rows, err := record.Rows()
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if err := fleet.PutNodeStatusRow(t.Context(), row); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		passes := func(n int) {
			for range n {
				measure()
				time.Sleep(coord.ReconcileInterval)
				synctest.Wait()
			}
		}
		measure()
		e.startMachineHistory(t.Context())
		defer e.stopMachineHistory()
		synctest.Wait()
		passes(4)
		h := e.machineHistory
		// THIS ENGINE REACHES NO LOG, so the minute that is over waits. In it are the
		// readings taken after 15 and 30 seconds: each is read a pass later, and the
		// first of a node is not counted.
		if len(h.unkept) != 1 || !h.unkept[0].Minute.Equal(began) || len(h.unkept[0].Nodes) != 2 ||
			h.unkept[0].Nodes[1].Did.CPU != (machine.Figure{2, 2000, 1000}) {
			t.Errorf("after a minute the node has %+v to write, want what both machines did from %s", h.unkept, began)
		}
		e.stopMachineHistory()
		passes(8)
		if len(h.unkept) != 1 {
			t.Errorf("a stopped duty counted on: %d minutes to write", len(h.unkept))
		}
	})
}
