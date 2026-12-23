package machine_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/machine"
)

const mib = 1 << 20

// everyFigure is a reading with every figure a machine can give, none of them zero.
func everyFigure() machine.Reading {
	share, bytes := 0.25, int64(512*mib)
	uses := machine.Share{Cores: &share, Memory: &bytes}
	return machine.Reading{
		At: time.Date(2026, 12, 22, 18, 7, 30, 0, time.UTC),
		CPU: &machine.CPU{Cores: 8, Used: new(3.2), IOWait: new(0.012), Steal: new(0.005),
			LoadAverage: &[3]float64{4.25, 3.5, 2.75}},
		Memory: &machine.Memory{Total: 32000 * mib, Used: 12000 * mib, Available: 18000 * mib,
			SwapTotal: new(int64(2048 * mib)), SwapUsed: new(int64(100 * mib))},
		Volumes: []machine.Volume{{Mount: "/data", Holds: []machine.Holding{machine.HoldsStream, machine.HoldsStore},
			Total: 100000 * mib, Used: 40000 * mib, Free: 55000 * mib, Read: new(int64(9000)),
			Written: new(int64(70000))}},
		Network:  &machine.Network{In: 120000, Out: 45000},
		Pressure: &machine.Pressure{CPU: new(0.02), Memory: new(0.001), IO: new(0.03)},
		Crewlet: &machine.Crewlet{Engine: uses, Runs: &machine.Together{Count: 2, Share: uses},
			Checks: &machine.Together{Count: 1, Share: uses},
			Boxes:  []machine.Box{{ID: "9d3c", Agent: "swe", Share: uses}}},
	}
}

// numbers calls each with every number in v, by its path.
func numbers(v reflect.Value, path string, each func(path string, v reflect.Value)) {
	switch v.Kind() {
	case reflect.Pointer:
		numbers(v.Elem(), path, each)
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.Type != reflect.TypeFor[time.Time]() {
				numbers(v.Field(i), strings.TrimPrefix(path+"."+f.Name, "."), each)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			numbers(v.Index(i), fmt.Sprintf("%s[%d]", path, i), each)
		}
	case reflect.Int, reflect.Int64, reflect.Float64:
		each(path, v)
	}
}

// EVERY FIGURE A READING HAS IS IN ITS SUMMARY, or here with why not: what a history
// does not keep of a machine that has gone, nobody can ask it again.
//
// Mutation: leave a figure out of Summarize, and this names it.
func TestASummaryKeepsEveryFigureOfAReading(t *testing.T) {
	t.Parallel()
	left := map[string]string{
		"CPU.LoadAverage[1]":            "the minutes before say it",
		"CPU.LoadAverage[2]":            "the minutes before say it",
		"Memory.Total":                  "the room is what of it the node could have",
		"Volumes[0].Total":              "the room is what of it the node could have",
		"Crewlet.Boxes[0].Share.Cores":  "the runs' and the checks' are of all their boxes",
		"Crewlet.Boxes[0].Share.Memory": "the runs' and the checks' are of all their boxes",
	}
	before := machine.Summarize(everyFigure())
	seen := map[string]bool{}
	reading := everyFigure()
	numbers(reflect.ValueOf(&reading), "", func(path string, _ reflect.Value) { seen[path] = true })
	for path := range seen {
		moved := unshared(t, everyFigure())
		numbers(reflect.ValueOf(&moved), "", func(at string, v reflect.Value) {
			switch {
			case at != path:
			case v.Kind() == reflect.Float64:
				v.SetFloat(v.Float() * 2)
			default:
				v.SetInt(v.Int() * 2)
			}
		})
		kept := !reflect.DeepEqual(before, machine.Summarize(moved))
		if why, listed := left[path]; kept == listed {
			t.Errorf("%s: kept %v, though listed as left out %v (%q)", path, kept, listed, why)
		}
	}
	for path := range left {
		if !seen[path] {
			t.Errorf("%s is listed as left out and no reading has it", path)
		}
	}
	if len(seen) < 30 {
		t.Errorf("a whole reading has %d numbers: the walk has gone inert", len(seen))
	}
}

// unshared is r with a pointer of its own to each figure, so that moving one moves
// no other.
func unshared(t *testing.T, r machine.Reading) machine.Reading {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var out machine.Reading
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// ADDING TWO SUMMARIES TAKES IN EVERY FIGURE OF BOTH: how many readings had it and
// their sum come together, and the highest and the least room stand.
//
// Mutations: leave a figure out of Add, and it is gone from an empty summary's sum;
// keep the newer of two instead, and it is not doubled.
func TestAddingSummariesTakesInEveryFigure(t *testing.T) {
	t.Parallel()
	full := machine.Summary{Volumes: []machine.VolumeSummary{{Mount: "/data",
		Holds: []machine.Holding{machine.HoldsStore}}}}
	n := int64(0)
	numbers(reflect.ValueOf(&full), "", func(_ string, v reflect.Value) { n++; v.SetInt(n) })
	if got := (machine.Summary{}).Add(full); !reflect.DeepEqual(got, full) {
		t.Errorf("nothing and a summary come to %+v, want the summary %+v", got, full)
	}
	if got := full.Add(machine.Summary{}); !reflect.DeepEqual(got, full) {
		t.Errorf("a summary and nothing come to %+v, want the summary %+v", got, full)
	}
	was, twice := map[string]int64{}, full.Add(full)
	numbers(reflect.ValueOf(&full), "", func(path string, v reflect.Value) { was[path] = v.Int() })
	numbers(reflect.ValueOf(&twice), "", func(path string, v reflect.Value) {
		want := was[path]
		if path == "Readings" || strings.HasSuffix(path, "[0]") || strings.HasSuffix(path, "[1]") {
			want *= 2
		}
		if v.Int() != want {
			t.Errorf("%s of two alike is %d, want %d", path, v.Int(), want)
		}
	})
	if len(was) < 60 {
		t.Errorf("a whole summary has %d numbers: the walk has gone inert", len(was))
	}
}

// A SUMMARY SAYS WHAT ITS READINGS DID: of each figure how many had it, what they
// come to and the highest; the least room there was; and each volume by its mount,
// with all it held. One no reading had is absent, never zero.
//
// Mutations: keep the greatest room, count a reading that had no figure, or take the
// second reading's volumes in place of the first's, and this is red.
func TestASummarySaysWhatItsReadingsDid(t *testing.T) {
	t.Parallel()
	first := machine.Reading{
		CPU:    &machine.CPU{Cores: 4, Used: new(1.5)},
		Memory: &machine.Memory{Total: 8000 * mib, Used: 2000 * mib, Available: 6000 * mib},
		Volumes: []machine.Volume{{Mount: "/", Holds: []machine.Holding{machine.HoldsTemp, machine.HoldsStore},
			Used: 100 * mib, Free: 900 * mib}},
		Crewlet: &machine.Crewlet{Runs: &machine.Together{Count: 1}},
	}
	// Others took memory of a machine it shares, and the store moved to a disk of its own.
	second := machine.Reading{
		CPU:    &machine.CPU{Cores: 4},
		Memory: &machine.Memory{Total: 8000 * mib, Used: 3000 * mib, Available: 1000 * mib},
		Volumes: []machine.Volume{{Mount: "/data", Holds: []machine.Holding{machine.HoldsStore},
			Used: 50 * mib, Free: 450 * mib, Written: new(int64(4096))},
			{Mount: "/", Holds: []machine.Holding{machine.HoldsBoxes}, Used: 300 * mib, Free: 700 * mib}},
		Crewlet: &machine.Crewlet{Runs: &machine.Together{Count: 3}},
	}
	one, two := machine.Summarize(first), machine.Summarize(second)
	want := machine.Summary{
		Readings: 2, Cores: 4000, CPU: machine.Figure{1, 1500, 1500},
		MemoryRoom: 4000, Memory: machine.Figure{2, 5000, 3000},
		Runs: machine.TogetherSummary{Count: machine.Figure{2, 4, 3}},
		Volumes: []machine.VolumeSummary{
			{Mount: "/", Holds: []machine.Holding{machine.HoldsBoxes, machine.HoldsStore, machine.HoldsTemp},
				Room: 1000, Used: machine.Figure{2, 400, 300}},
			{Mount: "/data", Holds: []machine.Holding{machine.HoldsStore}, Room: 500,
				Used: machine.Figure{1, 50, 50}, Written: machine.Figure{1, 4096, 4096}}},
	}
	if got := one.Add(two); !reflect.DeepEqual(got, want) {
		t.Errorf("the two readings come to\n%+v, want\n%+v", got, want)
	}
	if !reflect.DeepEqual(one, machine.Summarize(first)) || !reflect.DeepEqual(two, machine.Summarize(second)) {
		t.Error("adding two summaries changed one of them")
	}
	raw, err := json.Marshal(machine.Summarize(machine.Reading{Memory: &machine.Memory{SwapTotal: new(int64(0)),
		SwapUsed: new(int64(0))}}))
	if err != nil || string(raw) != `{"readings":1,"memory":[1,0,0]}` {
		t.Errorf("a reading that found no memory in use and no swap is kept as %s, %v", raw, err)
	}
}

// A SUMMARY HOLDS A BOUNDED NUMBER OF VOLUMES, whatever mounts come and go while it is
// added up: those it has are kept, and go on being measured.
//
// Mutation: drop the bound, and it holds one more.
func TestASummaryHoldsABoundedNumberOfVolumes(t *testing.T) {
	t.Parallel()
	var s machine.Summary
	for i := range machine.MaxSummaryVolumes + 1 {
		s = s.Add(machine.Summarize(machine.Reading{Volumes: []machine.Volume{
			{Mount: fmt.Sprintf("/v%02d", i), Used: mib, Free: mib}}}))
	}
	s = s.Add(machine.Summarize(machine.Reading{Volumes: []machine.Volume{{Mount: "/v00", Used: mib, Free: mib}}}))
	if len(s.Volumes) != machine.MaxSummaryVolumes {
		t.Fatalf("a summary holds %d volumes, want %d", len(s.Volumes), machine.MaxSummaryVolumes)
	}
	if got := s.Volumes[0]; got.Mount != "/v00" || got.Used != (machine.Figure{2, 2, 1}) {
		t.Errorf("the first volume is %+v, want /v00 read twice", got)
	}
}
