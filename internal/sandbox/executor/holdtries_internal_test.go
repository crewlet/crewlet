package executor

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A BOX'S RECORD OF ITS REPORTS IS READ AS IT IS WRITTEN, as ages: none is no try,
// and one that cannot be read is an error, never "no try", which would end the
// run of a box that is there.
//
// Mutations: read a record that is no record as none; leave the turned-away or
// the resting try out; subtract the other way.
func TestABoxesTriesAreReadAsAges(t *testing.T) {
	t.Parallel()
	s := func(n float64) *time.Duration { return new(time.Duration(n * float64(time.Second))) }
	for name, c := range map[string]struct {
		out  string
		want sandbox.HoldTries
		bad  bool
	}{
		"no try":                         {out: "\n500.5\n"},
		"a note given":                   {out: "480.5 - 200 - 7\n\n500.5\n", want: sandbox.HoldTries{Last: s(20), Answered: 200, Given: 7}},
		"a note that is none":            {out: "480 - 200 - seven\n\n500\n", bad: true},
		"a note below none":              {out: "480 - 200 - -1\n\n500\n", bad: true},
		"answered":                       {out: "480.5 - 200 - 0\n\n500.5\n", want: sandbox.HoldTries{Last: s(20), Answered: 200}},
		"turned away before":             {out: "480.5 400.5 500 - 0\n\n500.5\n", want: sandbox.HoldTries{Last: s(20), TurnedAway: s(100), Answered: 500}},
		"at rest before":                 {out: "480.5 - 503 300.5 0\n\n500.5\n", want: sandbox.HoldTries{Last: s(20), Answered: 503, Rested: s(200)}},
		"no answer":                      {out: "480 - 0 - 0\n\n500\n", want: sandbox.HoldTries{Last: s(20)}},
		"without its line's end":         {out: "480 - 200 - 0\n500\n", want: sandbox.HoldTries{Last: s(20), Answered: 200}},
		"a clock that was set back":      {out: "900 - 200 - 0\n\n500\n", want: sandbox.HoldTries{Last: s(-400), Answered: 200}},
		"no clock":                       {out: "480 - 200 - 0\n\n", bad: true},
		"cut short":                      {out: "480 - 200\n\n500\n", bad: true},
		"a time that is none":            {out: "NaN - 200 - 0\n\n500\n", bad: true},
		"a turn away that is no time":    {out: "480 soon 200 - 0\n\n500\n", bad: true},
		"a status that is none":          {out: "480 - fine - 0\n\n500\n", bad: true},
		"a rest that is no time":         {out: "480 - 200 idle 0\n\n500\n", bad: true},
		"a time past any a box can keep": {out: "1e300 - 200 - 0\n\n500\n", bad: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := parseHoldTries(c.out)
			if (err != nil) != c.bad {
				t.Fatalf("read with error %v, want one: %v", err, c.bad)
			}
			same := func(a, b *time.Duration) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
			if !same(got.Last, c.want.Last) || !same(got.TurnedAway, c.want.TurnedAway) || got.Answered != c.want.Answered ||
				!same(got.Rested, c.want.Rested) {
				t.Errorf("read as %+v, want %+v", got, c.want)
			}
		})
	}
}

// THE RECORD IS ASKED OF THE BOX ITSELF: a job that has made none has made no try,
// one just made is moments old on the box's own clock, and the next job's clear
// leaves none of it, nor a route, nor what an end's mark left beside it.
//
// Mutation: clear no hold file, and an earlier job's tries are the next one's;
// clear no end mark's leftover.
func TestTheBoxIsAskedWhenItLastReported(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	r, paths := NewOpenCode(), PathsFor(box)
	if err := os.MkdirAll(filepath.Dir(paths.HoldTries()), 0o700); err != nil {
		t.Fatal(err)
	}
	if tries, err := r.HoldTries(t.Context(), box, sandbox.RunHandle{}); err != nil || tries != (sandbox.HoldTries{}) {
		t.Fatalf("a job that made no report reads %+v, %v", tries, err)
	}
	if err := execOK(t.Context(), box, `printf '%s - 503 - 0\n' "$(`+holdClock+`)" > `+paths.HoldTries(), "writing a try"); err != nil {
		t.Fatal(err)
	}
	tries, err := r.HoldTries(t.Context(), box, sandbox.RunHandle{})
	if err != nil || tries.Last == nil || *tries.Last < 0 || *tries.Last > sandbox.HoldBeat || tries.TurnedAway != nil || tries.Answered != 503 {
		t.Fatalf("a report just made reads %+v, %v", tries, err)
	}
	if err := os.WriteFile(paths.HoldTries()+".next", []byte("480 - 200 - 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A Stop hook killed as it marked the run's end leaves its whole mark beside.
	leftover := filepath.Join(paths.WorkDir(), ".hold-ended-2718281828")
	for _, file := range []string{paths.HoldURL(), paths.HoldURLFresh(), leftover} {
		if err := os.WriteFile(file, []byte("https://engine.example.com/hold"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	for _, file := range []string{paths.HoldURL(), paths.HoldURLFresh(), paths.HoldTries(), paths.HoldTries() + ".next",
		leftover} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Errorf("%s outlived its job: %v", file, err)
		}
	}
}

// A JOB'S TURNS GO WITH ITS HOLD: what a Stop hook kept of them (internal/notehelper's
// hookTurnsFile, `<say>.turns`) would date the next job's work.
//
// Mutation: leave the file out of what a launch clears.
func TestAJobsTurnsAreClearedWithItsHold(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/box"}
	if want := paths.HoldSaid() + ".turns"; !slices.Contains(paths.holdFiles(), want) {
		t.Errorf("a launch clears %q, want %s among them", paths.holdFiles(), want)
	}
}
