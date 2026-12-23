package advisordomain_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/statelog"
)

// was is what one node's machine did in each minute it was told in.
type was map[time.Time]machine.Summary

// wasAt tells the log of node's machine in each of minutes, once the minute is over: as
// busy as the minute's place among them.
func (e *estate) wasAt(node string, minutes ...time.Time) was {
	e.t.Helper()
	out := was{}
	for i, at := range minutes {
		out[at] = busy(int64(i + 1))
		e.apply(measure(e.t, at, map[string]machine.Summary{node: out[at]}), at.Add(time.Minute))
	}
	return out
}

// every is each step from `from` to before `until`.
func every(step time.Duration, from, until time.Time) []time.Time {
	var out []time.Time
	for at := from; at.Unix() < until.Unix(); at = at.Add(step) {
		out = append(out, at)
	}
	return out
}

// in is w's minutes from `from` to before `until`, added up into steps.
func (w was) in(step time.Duration, from, until time.Time) []machine.Step {
	sums := was{}
	for at, did := range w {
		if at.Unix() >= from.Unix() && at.Unix() < until.Unix() {
			sums[at.Truncate(step)] = sums[at.Truncate(step)].Add(did)
		}
	}
	var out []machine.Step
	for _, at := range slices.SortedFunc(maps.Keys(sums), func(a, b time.Time) int { return cmp.Compare(a.Unix(), b.Unix()) }) {
		out = append(out, machine.Step{At: at, Did: sums[at]})
	}
	return out
}

// history reads q, failing t where nothing is kept of its node.
func (e *estate) history(q advisordomain.MachineQuery) advisordomain.MachineHistory {
	e.t.Helper()
	got, found, err := e.reader().MachineHistory(e.t.Context(), q, advisordomain.DefaultRead())
	if err != nil || !found {
		e.t.Fatalf("the %s of %s to %s: found %v, %v", q.Window, q.Node, q.Until, found, err)
	}
	return got
}

// says fails t where got is not the minutes w has from `from` to `until`, in steps of step.
func (w was) says(t *testing.T, label string, got advisordomain.MachineHistory, step time.Duration, from, until time.Time) {
	t.Helper()
	if got.Step != step || !got.From.Equal(from) || !got.Until.Equal(until) {
		t.Errorf("%s is from %s until %s in steps of %s, want from %s until %s in steps of %s", label,
			got.From, got.Until, got.Step, from, until, step)
		return
	}
	if want := w.in(step, from, until); !reflect.DeepEqual(got.Steps, want) {
		t.Errorf("%s says\n\t%s\nwant\n\t%s", label, steps(got.Steps), steps(want))
	}
}

func steps(of []machine.Step) string {
	var out []string
	for _, s := range of {
		out = append(out, fmt.Sprintf("%s %v", s.At.Format("2 15:04"), s.Did.CPU))
	}
	return strings.Join(out, ", ")
}

// A MACHINE'S HISTORY HAS EVERY READING KEPT OF ITS WINDOW, in the shortest steps that the
// points asked for allow and that the rows left of it make: a stretch whose minutes are
// gone is told by five of them, and one whose five minutes are by its half hours.
//
// Mutations: take the narrowest span that makes a step, never asking whether a span has
// lost its first rows, or round the window's end down, and a case is short of readings.
func TestAMachinesHistoryHasEveryReadingOfItsWindow(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	// Read last at 11:17 of the thirty-first day, by the minute for three hours before that.
	end := t0.AddDate(0, 0, 30).Add(2*time.Hour + 18*time.Minute)
	ago := func(d time.Duration) time.Time { return end.Add(-d) }
	const day = 24 * time.Hour
	w := e.wasAt("node-a", slices.Concat(every(7*time.Hour, ago(30*day), ago(9*day)),
		every(47*time.Minute, ago(9*day), ago(3*time.Hour)), every(time.Minute, ago(3*time.Hour), end))...)
	at := func(day, hour, minute int) time.Time { return time.Date(2030, 1, day, hour, minute, 0, 0, time.UTC) }
	for _, c := range []struct {
		window advisordomain.MachineWindow
		until  time.Time // none: where what is kept ends
		points int
		step   time.Duration
		from   time.Time
		to     time.Time
	}{
		{"hour", time.Time{}, 60, time.Minute, at(31, 10, 18), at(31, 11, 18)},
		{"hour", time.Time{}, 59, 2 * time.Minute, at(31, 10, 18), at(31, 11, 18)},
		{"day", time.Time{}, 180, 10 * time.Minute, at(30, 11, 20), at(31, 11, 20)},
		{"day", time.Time{}, 400, 5 * time.Minute, at(30, 11, 20), at(31, 11, 20)},
		{"week", time.Time{}, 180, time.Hour, at(24, 12, 0), at(31, 12, 0)},
		{"week", time.Time{}, 400, 30 * time.Minute, at(24, 11, 30), at(31, 11, 30)},
		{"month", time.Time{}, 180, 4 * time.Hour, at(1, 12, 0), at(31, 12, 0)},
		{"month", time.Time{}, 400, 2 * time.Hour, at(1, 12, 0), at(31, 12, 0)},
		{"month", time.Time{}, 30, 24 * time.Hour, at(2, 0, 0), at(32, 0, 0)},
		// Its minutes are kept from nine: an end that is rounded up may bring a window past that.
		{"hour", at(31, 10, 0), 60, time.Minute, at(31, 9, 0), at(31, 10, 0)},
		{"hour", at(31, 9, 59), 60, 2 * time.Minute, at(31, 9, 0), at(31, 10, 0)},
		{"hour", at(31, 9, 50), 60, 5 * time.Minute, at(31, 8, 50), at(31, 9, 50)},
		{"hour", at(28, 7, 31), 60, 5 * time.Minute, at(28, 6, 35), at(28, 7, 35)},
		// Its five minutes are kept from eleven on the 23rd.
		{"day", at(24, 11, 0), 400, 5 * time.Minute, at(23, 11, 0), at(24, 11, 0)},
		{"day", at(24, 10, 20), 400, 30 * time.Minute, at(23, 10, 30), at(24, 10, 30)},
		{"hour", at(12, 6, 31), 60, 30 * time.Minute, at(12, 6, 0), at(12, 7, 0)},
		{"week", at(40, 0, 0), 180, time.Hour, at(33, 0, 0), at(40, 0, 0)},
	} {
		got := e.history(advisordomain.MachineQuery{Node: "node-a", Window: c.window, Until: c.until, Points: c.points})
		w.says(t, fmt.Sprintf("the %s until %s in %d points", c.window, c.until.Format("2 15:04"), c.points), got, c.step, c.from, c.to)
		if !got.Kept.Until.Equal(end) || got.Kept.From.Unix() != ago(30*day).Truncate(30*time.Minute).Unix() {
			t.Errorf("it is kept from %s until %s, want the half hour of the first reading until %s", got.Kept.From, got.Kept.Until, end)
		}
	}
}

// A MACHINE IS TOLD AS FINELY AS IT IS KEPT WHILE IT IS NEW, AFTER IT CAME BACK, AND ONCE
// IT IS GONE: that there is nothing of a machine before its first reading is no row lost,
// and one that has gone ends where it was last read.
//
// Mutations: ask only whether a span begins before the window does, end a window now, or
// say what is kept by the half hours, and a machine's last hour is told in longer steps,
// or is another hour.
func TestAMachinesHistoryIsAsFineAsItIsKept(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	at := func(day, hour, minute int) time.Time { return time.Date(2030, 1, day, hour, minute, 0, 0, time.UTC) }
	hour := func(node string) advisordomain.MachineHistory {
		return e.history(advisordomain.MachineQuery{Node: node, Window: advisordomain.MachineHour, Points: 60})
	}
	kept := map[string][2]time.Time{}

	gone := e.wasAt("gone", every(time.Minute, at(3, 11, 7), at(3, 15, 44))...)
	gone.says(t, "the last hour of one that has gone", hour("gone"), time.Minute, at(3, 14, 44), at(3, 15, 44))
	// Its minutes from 13:30 are left.
	kept["gone"] = [2]time.Time{at(3, 11, 5), at(3, 15, 44)}

	recent := e.wasAt("recent", every(time.Minute, at(9, 8, 51), at(9, 9, 11))...)
	recent.says(t, "the last hour of one read for twenty minutes", hour("recent"), time.Minute, at(9, 8, 11), at(9, 9, 11))
	kept["recent"] = [2]time.Time{at(9, 8, 51), at(9, 9, 11)}

	back := e.wasAt("back", append(every(time.Minute, at(2, 5, 0), at(2, 5, 3)), every(time.Minute, at(9, 8, 40), at(9, 9, 11))...)...)
	back.says(t, "the last hour of one that came back", hour("back"), time.Minute, at(9, 8, 11), at(9, 9, 11))
	kept["back"] = [2]time.Time{at(2, 5, 0), at(9, 9, 11)}

	list, total, err := e.reader().MachineHistories(t.Context(), advisordomain.DefaultRead())
	if err != nil {
		t.Fatal(err)
	}
	var nodes []string
	for _, k := range list {
		nodes = append(nodes, k.Node)
		if want := kept[k.Node]; !k.From.Equal(want[0]) || !k.Until.Equal(want[1]) {
			t.Errorf("%s is kept from %s until %s, want from %s until %s", k.Node, k.From, k.Until, want[0], want[1])
		}
		if h := hour(k.Node); h.Kept != k {
			t.Errorf("%s is kept %v in its own history and %v among the others", k.Node, h.Kept, k)
		}
	}
	if want := []string{"back", "recent", "gone"}; !slices.Equal(nodes, want) || total != len(want) {
		t.Errorf("%d machines have a history, %v, want the last heard of first, %v", total, nodes, want)
	}
}

// A HISTORY ONE ANSWER COULD NOT CARRY IS TOLD IN LONGER STEPS, never cut short nor
// refused.
//
// Mutation: hold the steps to no bound, and the answer passes it.
func TestAMachinesHistoryFitsOneAnswer(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	w := e.wasAt("node-a", every(6*time.Hour, t0, t0.AddDate(0, 0, 30))...)
	q := advisordomain.MachineQuery{Node: "node-a", Window: advisordomain.MachineMonth, Points: 400}
	sizeOf := func(h advisordomain.MachineHistory) (size int) {
		for _, s := range h.Steps {
			raw, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			size += len(raw)
		}
		return size
	}
	whole := e.history(q)
	bound := sizeOf(whole) / 3
	got, _, err := e.reader().MachineHistory(statelog.WithAnswerBytes(t.Context(), bound), q, advisordomain.DefaultRead())
	if err != nil {
		t.Fatal(err)
	}
	if got.Step <= whole.Step || sizeOf(got) > bound {
		t.Errorf("held to %d bytes, the month is %d in steps of %s, and unheld in steps of %s", bound, sizeOf(got), got.Step, whole.Step)
	}
	w.says(t, "the month held to fewer bytes", got, got.Step, got.From, got.Until)
}

// ROWS OF OTHER SPANS THAN THIS BUILD KEEPS ARE READ TOO, as a newer build's log has them
// while the fleet is upgraded: a span that build no longer writes tells of nothing since.
//
// Mutation: take a span that has ended for one that is kept, and the day is told by rows
// that stop where the newer build began.
func TestAMachinesHistoryReadsTheSpansTheRowsHave(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	w := e.wasAt("node-a", every(20*time.Minute, t0, t0.Add(5*time.Hour))...)
	for i, at := range every(20*time.Minute, t0.Add(5*time.Hour), t0.Add(10*time.Hour)) {
		w[at] = busy(int64(1000 + i))
		m := minuteOf(t, at, map[string]machine.Summary{"node-a": w[at]})
		m.Kept[1].Span = 10 * time.Minute
		e.apply(recordBy(t, advisordomain.MachinesSubject(m.Minute, m.Part), advisordomain.OpMeasure,
			"measure-"+at.Format(time.RFC3339), m, engine), at.Add(time.Minute))
	}
	got := e.history(advisordomain.MachineQuery{Node: "node-a", Window: advisordomain.MachineDay, Points: 180})
	w.says(t, "a day of two builds", got, 30*time.Minute, t0.Add(-14*time.Hour), t0.Add(10*time.Hour))
	got = e.history(advisordomain.MachineQuery{Node: "node-a", Window: advisordomain.MachineHour, Points: 30})
	w.says(t, "an hour of the newer one", got, 2*time.Minute, t0.Add(8*time.Hour+42*time.Minute), t0.Add(9*time.Hour+42*time.Minute))
}

// WHAT NOTHING IS KEPT OF IS SAID TO BE UNKNOWN, and a question no history answers is
// refused.
//
// Mutation: answer a node with no rows an empty history, and it reads as one that did
// nothing.
func TestAMachineNothingIsKeptOfHasNoHistory(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	if list, total, err := e.reader().MachineHistories(t.Context(), advisordomain.DefaultRead()); err != nil || len(list) != 0 || total != 0 {
		t.Errorf("with no machine kept, %d are listed of %d, %v", len(list), total, err)
	}
	e.wasAt("node-a", t0)
	asked := advisordomain.MachineQuery{Node: "node-b", Window: advisordomain.MachineDay, Points: 180}
	if _, found, err := e.reader().MachineHistory(t.Context(), asked, advisordomain.DefaultRead()); err != nil || found {
		t.Errorf("a node nothing is kept of: found %v, %v", found, err)
	}
	for name, edit := range map[string]func(q *advisordomain.MachineQuery){
		"no node":              func(q *advisordomain.MachineQuery) { q.Node = "" },
		"no window":            func(q *advisordomain.MachineQuery) { q.Window = "" },
		"a year":               func(q *advisordomain.MachineQuery) { q.Window = "year" },
		"fewer than the least": func(q *advisordomain.MachineQuery) { q.Points = advisordomain.MinMachinePoints - 1 },
		"more than the most":   func(q *advisordomain.MachineQuery) { q.Points = advisordomain.MaxMachinePoints + 1 },
	} {
		q := asked
		edit(&q)
		if _, _, err := e.reader().MachineHistory(t.Context(), q, advisordomain.DefaultRead()); !errors.Is(err, advisordomain.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	for _, w := range advisordomain.MachineWindows {
		q := asked
		q.Window = w
		if _, _, err := e.reader().MachineHistory(t.Context(), q, advisordomain.DefaultRead()); err != nil || !w.Valid() || w.Length() == 0 {
			t.Errorf("the %s, of %s: %v", w, w.Length(), err)
		}
	}
}
