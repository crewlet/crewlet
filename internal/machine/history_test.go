package machine_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/machine"
)

// EVERY FIGURE A SUMMARY KEEPS IS IN THE HISTORY: one that is kept for a month and
// that nobody can read is not kept.
//
// Mutation: leave a figure out of HistoryOf, and this names it.
func TestAHistoryShowsEveryFigureOfASummary(t *testing.T) {
	t.Parallel()
	shown := func(s machine.Summary) string { return asJSON(t, machine.HistoryOf([]machine.Step{{Did: s}})) }
	full := machine.Summarize(everyFigure())
	before := shown(full)
	n := 0
	numbers(reflect.ValueOf(&full), "", func(path string, v reflect.Value) {
		n++
		was := v.Int()
		v.SetInt(was*2 + 1)
		if shown(full) == before {
			t.Errorf("%s is kept, and no history shows it", path)
		}
		v.SetInt(was)
	})
	if n < 60 {
		t.Errorf("a whole summary has %d numbers: the walk has gone inert", n)
	}
}

// A FIGURE HAS THE NAME AND THE UNIT A READING GIVES IT, but for a size, which is in MiB
// and says so, so that who reads both reads one thing: a step of one reading says that
// reading's own figures, where it says them.
//
// Mutations: name one another way, or say it in the unit it is kept in, and this says
// which.
func TestAHistorySaysAFigureAsAReadingDoes(t *testing.T) {
	t.Parallel()
	// What there was of a thing, which a history says as what the node could have; the
	// load of longer than a step; and what is of one box.
	left := []string{"memory.total_bytes", "memory.available_bytes", "volumes.0.total_bytes", "volumes.0.free_bytes",
		"cpu.load_average.1", "cpu.load_average.2", "crewlet.boxes.0.cores", "crewlet.boxes.0.memory_bytes"}
	reading := leaves(t, everyFigure())
	history := leaves(t, machine.HistoryOf([]machine.Step{{Did: machine.Summarize(everyFigure())}}))
	for path, want := range reading {
		if slices.Contains(left, path) {
			continue
		}
		path = strings.TrimSuffix(path, ".0")
		if size, is := strings.CutSuffix(path, "_bytes"); is {
			path, want = size+"_mib", want/mib
		}
		if there, is := history[path+".0"]; is { // what there was of it, or the readings
			if there != want {
				t.Errorf("%s is %v in the history, want %v", path, there, want)
			}
			continue
		}
		if average, highest := history[path+".average.0"], history[path+".highest.0"]; average != want || highest != want {
			t.Errorf("%s is %v on average and %v at most in the history, want %v", path, average, highest, want)
		}
	}
	for path, want := range map[string]float64{"memory.room_mib.0": 30000, "volumes.0.room_mib.0": 95000} {
		if history[path] != want {
			t.Errorf("%s is %v, want %v: what was used and what was left", path, history[path], want)
		}
	}
	if len(reading) < 30 {
		t.Errorf("a whole reading has %d numbers: the walk has gone inert", len(reading))
	}
}

// A STEP SAYS WHAT ITS READINGS HAD ON AVERAGE, THE HIGHEST, AND THE LEAST THERE WAS,
// a step without a figure says null, and a figure no step had is not there at all: a
// machine with no swap is not one whose swap is unused.
//
// Mutations: average over every reading and not those that had it, answer zero for
// null, or keep a column of nothing, and this is red.
func TestAHistorySaysWhatWasNotMeasured(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	one := machine.Summarize(machine.Reading{CPU: &machine.CPU{Cores: 8, Used: new(1.0)},
		Crewlet: &machine.Crewlet{Runs: &machine.Together{Count: 1}}})
	two := machine.Summarize(machine.Reading{CPU: &machine.CPU{Cores: 4, Used: new(2.5)},
		Crewlet: &machine.Crewlet{Runs: &machine.Together{Count: 2}},
		Volumes: []machine.Volume{{Mount: "/data", Holds: []machine.Holding{machine.HoldsStore}, Used: 3 * mib, Free: mib}}})
	none := machine.Summarize(machine.Reading{})
	got := asJSON(t, machine.HistoryOf([]machine.Step{
		{At: nine, Did: one.Add(two).Add(none)},
		{At: nine.Add(time.Minute), Did: none},
	}))
	want := `{"at":["2026-12-22T09:00:00Z","2026-12-22T09:01:00Z"],"readings":[3,1],` +
		`"cpu":{"cores":[4,null],"used":{"average":[1.75,null],"highest":[2.5,null]}},` +
		`"crewlet":{"runs":{"count":{"average":[1.5,null],"highest":[2,null]}}},` +
		`"volumes":[{"mount":"/data","holds":["store"],"room_mib":[4,null],` +
		`"used_mib":{"average":[3,null],"highest":[3,null]}}]}`
	if got != want {
		t.Errorf("the history is\n%s, want\n%s", got, want)
	}
}

// leaves is every number in v as JSON, by its path.
func leaves(t *testing.T, v any) map[string]float64 {
	t.Helper()
	var doc any
	if err := json.Unmarshal([]byte(asJSON(t, v)), &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, under := range v {
				walk(strings.TrimPrefix(path+"."+k, "."), under)
			}
		case []any:
			for i, under := range v {
				walk(fmt.Sprintf("%s.%d", path, i), under)
			}
		case float64:
			out[path] = v
		}
	}
	walk("", doc)
	return out
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
