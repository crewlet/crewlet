package machine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// used is cpu of processor time and memory bytes held.
func used(cpu time.Duration, memory int64) *procgroup.Use {
	return &procgroup.Use{CPU: cpu, Memory: memory}
}

// aRun is a box of an agent's run made long ago, and aCheck one of a check.
func aRun(id string, use *procgroup.Use) CountedBox {
	return CountedBox{Box: Box{ID: id, Agent: "dana", TurnID: "turn of " + id}, Use: use}
}

func aCheck(id string, use *procgroup.Use) CountedBox {
	return CountedBox{Box: Box{ID: id, Check: "check of " + id}, Use: use}
}

// of is b as a reading shows it, using s.
func of(b CountedBox, s Share) Box {
	b.Share = s
	return b.Box
}

// WHAT CREWLET USES IS HOW FAR ITS COUNTS MOVED between two readings, and the
// memory each part holds: the engine's, each box's, and the runs' and the checks'
// boxes together, where each of them was measured. A box made since the reading
// before has used all it has since then. One found going has no processors yet, nor
// has one whose count fell, whose container was started again; a box kept for its
// next turn is not there; and one that could not be told is, with no figure.
//
// Where there are none they use nothing, and where they could not be listed that is
// not told.
//
// Mutation: rate a box found going against nothing, and a run an engine found when
// it started used its whole life's time in these 15 seconds.
func TestWhatCrewletUsesIsHowFarItsCountsMoved(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := start
	started := aRun("started", used(3*time.Second, 5))
	started.Made = start.Add(20 * time.Second)
	counts := []Counted{
		{Engine: used(100*time.Second, 300), Boxes: []CountedBox{aRun("steady", used(10*time.Second, 50)),
			aRun("restarted", used(40*time.Second, 60)), aRun("kept", used(500*time.Second, 0)),
			aCheck("checked", used(time.Second, 70))}},
		{Engine: used(103*time.Second, 310), Boxes: []CountedBox{aRun("steady", used(40*time.Second, 55)),
			aRun("restarted", used(2*time.Second, 65)), aRun("kept", used(500*time.Second, 0)),
			aCheck("checked", used(8500*time.Millisecond, 70)), aRun("found", used(time.Hour, 90))}},
		{Engine: used(106*time.Second, 310), Boxes: []CountedBox{aRun("steady", used(70*time.Second, 55)), started,
			aCheck("untold", nil)}},
		{Engine: used(109*time.Second, 310), Boxes: []CountedBox{}},
		{Engine: used(112*time.Second, 310)},
	}
	engine := Share{new(0.2), new(int64(310))}
	want := []Crewlet{
		{Engine: Share{Memory: new(int64(300))}, Runs: &Together{2, Share{Memory: new(int64(110))}},
			Checks: &Together{1, Share{Memory: new(int64(70))}},
			Boxes: []Box{of(aCheck("checked", nil), Share{Memory: new(int64(70))}),
				of(aRun("restarted", nil), Share{Memory: new(int64(60))}),
				of(aRun("steady", nil), Share{Memory: new(int64(50))})}},
		{Engine: engine, Runs: &Together{3, Share{Memory: new(int64(210))}},
			Checks: &Together{1, Share{new(0.5), new(int64(70))}},
			Boxes: []Box{of(aRun("found", nil), Share{Memory: new(int64(90))}),
				of(aCheck("checked", nil), Share{new(0.5), new(int64(70))}),
				of(aRun("restarted", nil), Share{Memory: new(int64(65))}),
				of(aRun("steady", nil), Share{new(2.0), new(int64(55))})}},
		{Engine: engine, Runs: &Together{2, Share{new(2.2), new(int64(60))}}, Checks: &Together{Count: 1},
			Boxes: []Box{of(aRun("steady", nil), Share{new(2.0), new(int64(55))}),
				of(started, Share{new(0.2), new(int64(5))}), aCheck("untold", nil).Box}},
		{Engine: engine, Runs: &Together{0, Share{new(0.0), new(int64(0))}},
			Checks: &Together{0, Share{new(0.0), new(int64(0))}}},
		{Engine: engine},
	}
	i := 0
	m := &Meter{dirs: func() []Dir { return nil }, now: func() time.Time { return at },
		uses: func(context.Context) (Counted, error) { return counts[i], nil },
		// The look takes longer each time, which is no time these counts had.
		look: func([]Dir) (look, error) { at = at.Add(time.Duration(i) * time.Second); return look{}, nil }}
	for i = range counts {
		at = start.Add(time.Duration(i) * 15 * time.Second)
		r, _, err := m.Read(t.Context())
		if err != nil || !reflect.DeepEqual(r.Crewlet, &want[i]) {
			t.Errorf("reading %d says Crewlet uses %s, %v; want %s", i, text(t, r.Crewlet), err, text(t, want[i]))
		}
	}
}

// WHAT CREWLET USES COSTS NO OTHER FIGURE where it cannot be told, and is named in
// the error; what of it was told stands.
func TestWhatCrewletCouldNotTellIsNamed(t *testing.T) {
	t.Parallel()
	m := &Meter{dirs: func() []Dir { return nil }, now: time.Now,
		look: func([]Dir) (look, error) { return look{stands: Reading{CPU: &CPU{Cores: 4}}}, errors.New("a disk") },
		uses: func(context.Context) (Counted, error) {
			return Counted{Boxes: []CountedBox{aRun("told", used(time.Second, 9))}}, errors.New("a runtime")
		}}
	r, _, err := m.Read(t.Context())
	if err == nil || !strings.Contains(err.Error(), "a disk") || !strings.Contains(err.Error(), "a runtime") {
		t.Errorf("read with %v, want both named", err)
	}
	if r.CPU == nil || r.Crewlet == nil || r.Crewlet.Engine != (Share{}) || r.Crewlet.Runs == nil ||
		r.Crewlet.Runs.Count != 1 {
		t.Errorf("read %s, want the processors and the one box told", text(t, r))
	}
}
