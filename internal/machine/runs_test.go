package machine

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// WHAT A RUN USED IS TOLD ONCE IT IS OVER, by the readings between: the most memory
// it held at one, the most processors it kept busy between two, how many on average
// over the time it used any, a pause left out, and all it took of the machine: the
// processor time, and its memory times how long. It is over once its box is
// gone, is kept for its conversation's next turn, or works for that one, whichever a
// reading finds; not while its box stands still, nor where the boxes could not be
// listed.
//
// Mutation: end a run whose box stands still, and a turn of three rounds is three
// runs; or average over the pause, and one that waited an hour for an answer needs
// nothing.
func TestWhatARunUsedIsToldOnceItIsOver(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	kept := func(b CountedBox) CountedBox { b.Kept = true; return b }
	next := func(b CountedBox) CountedBox { b.TurnID = "next of " + b.ID; return b }
	made := func(b CountedBox, reading int) CountedBox {
		b.Made = start.Add(time.Duration(reading)*15*time.Second - 5*time.Second)
		return b
	}
	for name, tc := range map[string]struct {
		boxes [][]CountedBox
		over  map[int][]RunUse // by the reading that tells it
	}{
		"its box gone": {
			boxes: [][]CountedBox{{}, {made(aRun("a", used(3*time.Second, 10)), 1)}, {aRun("a", used(33*time.Second, 90))},
				{aRun("a", used(36*time.Second, 40))}, {}, {}},
			over: map[int][]RunUse{4: {{Box: "a", Agent: "dana", TurnID: "turn of a", MostMemory: 90,
				Cores: new(0.8), MostCores: new(2.0), Spent: 36 * time.Second, Held: 15 * (10 + 90 + 40)}}},
		},
		"paused, and at work again": {
			boxes: [][]CountedBox{{}, {made(aRun("a", used(15*time.Second, 10)), 1)}, {aRun("a", used(15*time.Second, 10))},
				{aRun("a", used(15*time.Second, 0))}, {aRun("a", used(60*time.Second, 5))}, {}},
			over: map[int][]RunUse{5: {{Box: "a", Agent: "dana", TurnID: "turn of a", MostMemory: 10,
				Cores: new(2.0), MostCores: new(3.0), Spent: time.Minute, Held: 15 * (10 + 10 + 0 + 5)}}},
		},
		"its box kept, then taken by the next turn": {
			boxes: [][]CountedBox{{}, {made(aRun("a", used(15*time.Second, 10)), 1)}, {kept(aRun("a", used(18*time.Second, 0)))},
				{kept(aRun("a", used(18*time.Second, 0)))}, {next(aRun("a", used(33*time.Second, 70)))}, {}},
			over: map[int][]RunUse{
				2: {{Box: "a", Agent: "dana", TurnID: "turn of a", MostMemory: 10, Cores: new(1.0), MostCores: new(1.0),
					Spent: 15 * time.Second, Held: 15 * 10}},
				5: {{Box: "a", Agent: "dana", TurnID: "next of a", MostMemory: 70, Cores: new(1.0), MostCores: new(1.0),
					Spent: 15 * time.Second, Held: 15 * 70}}},
		},
		"its box taken before a reading found it kept": {
			boxes: [][]CountedBox{{}, {made(aRun("a", used(15*time.Second, 10)), 1)}, {next(aRun("a", used(45*time.Second, 5)))}, {}},
			over: map[int][]RunUse{
				2: {{Box: "a", Agent: "dana", TurnID: "turn of a", MostMemory: 10, Cores: new(1.0), MostCores: new(1.0),
					Spent: 15 * time.Second, Held: 15 * 10}},
				3: {{Box: "a", Agent: "dana", TurnID: "next of a", MostMemory: 5, Cores: new(2.0), MostCores: new(2.0),
					Spent: 30 * time.Second, Held: 15 * 5}}},
		},
		"one not listed, and one not told, meanwhile": {
			boxes: [][]CountedBox{{}, {made(aRun("a", used(15*time.Second, 10)), 1)}, nil, {aRun("a", nil)},
				{aRun("a", used(90*time.Second, 80))}, {aRun("a", used(120*time.Second, 60))}, {}},
			over: map[int][]RunUse{6: {{Box: "a", Agent: "dana", TurnID: "turn of a", MostMemory: 80,
				Cores: new(1.5), MostCores: new(2.0), Spent: 45 * time.Second, Held: 15 * (10 + 60)}}},
		},
		"found going, and over by the next reading": {
			boxes: [][]CountedBox{{aRun("b", used(time.Hour, 20)), aRun("a", used(time.Hour, 10))}, {}},
			over: map[int][]RunUse{1: {{Box: "a", Agent: "dana", TurnID: "turn of a", MostMemory: 10},
				{Box: "b", Agent: "dana", TurnID: "turn of b", MostMemory: 20}}},
		},
		"nothing ran in it, and a check's": {
			boxes: [][]CountedBox{{}, {made(aRun("a", used(0, 0)), 1), made(aCheck("c", used(time.Second, 5)), 1)}, {}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reading := 0
			m := &Meter{dirs: func() []Dir { return nil },
				now:  func() time.Time { return start.Add(time.Duration(reading) * 15 * time.Second) },
				look: func([]Dir) (look, error) { return look{}, nil },
				uses: func(context.Context) (Counted, error) { return Counted{Boxes: tc.boxes[reading]}, nil }}
			for reading = range tc.boxes {
				_, since, err := m.Read(t.Context())
				if err != nil || !reflect.DeepEqual(since.Over, tc.over[reading]) {
					t.Errorf("reading %d finds over %s, %v; want %s", reading, text(t, since.Over), err, text(t, tc.over[reading]))
				}
			}
			if len(m.runs) != 0 {
				t.Errorf("%d runs are still followed, want none once they are over", len(m.runs))
			}
		})
	}
}
