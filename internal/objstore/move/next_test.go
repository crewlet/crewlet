package move_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// recordOf is the record that [saidOf] says so, at version 7.
func recordOf(said string) coord.ObjectBackends {
	r := coord.ObjectBackends{Version: 7}
	said, r.Closed = strings.CutSuffix(said, " (closed)")
	said, next, is := strings.Cut(said, " > ")
	if is {
		b := entry(next)
		r.Next = &b
	}
	in, also, _ := strings.Cut(said, ", ")
	r.In = entry(in)
	for name := range strings.SplitSeq(also, ", ") {
		if name != "" {
			r.Also = append(r.Also, entry(name))
		}
	}
	return r
}

var (
	noon      = time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	errDenied = errors.New("access denied")
)

// hears is a node that goes by the record at version 7, with nothing under way.
func hears(but ...func(*whereabouts.State)) *whereabouts.State {
	s := &whereabouts.State{Version: 7}
	for _, change := range but {
		change(s)
	}
	return s
}

func cant(open string) func(*whereabouts.State) {
	return func(s *whereabouts.State) {
		s.Unopened = append(s.Unopened, whereabouts.Unopened{Name: open, Why: errDenied})
	}
}

func puts(n int) func(*whereabouts.State) { return func(s *whereabouts.State) { s.Puts = n } }

func signed(until time.Duration) func(*whereabouts.State) {
	return func(s *whereabouts.State) { s.Signed = noon.Add(until) }
}

func at(version uint64) func(*whereabouts.State) {
	return func(s *whereabouts.State) { s.Version = version }
}

// lacks is a report of so many objects, the first of them the file called so.
func lacks(n int, file string, why error) move.Objects {
	return move.Objects{Count: n, First: []move.Object{{Name: "files/x", NamedBy: file, Why: why}}}
}

// WHAT COMES NEXT FOLLOWS FROM WHERE THE FILES ARE, WHERE THEY ARE TO BE AND WHAT THE NODES SAY: a store is opened everywhere before new
// files go into it, one that is left is closed once nobody puts into it, and is dropped once a pass that began after that brought everything.
// Whoever changes their mind on the way finds the files going where they say from wherever they are. What they wait for is said, and whether that
// goes by by itself.
//
// Mutations: each of the cases says which.
func TestWhatComesNextOfAMove(t *testing.T) {
	t.Parallel()
	done := func(version uint64) *move.Passed {
		return &move.Passed{Version: version, Report: move.Report{Proven: true}, Ended: noon}
	}
	failed := func(r move.Report, err error, ago time.Duration) *move.Passed {
		return &move.Passed{Version: 7, Report: r, Err: err, Ended: noon.Add(-ago)}
	}
	for name, tc := range map[string]struct {
		is, wish string
		b        *whereabouts.State // what the second of two nodes says, that it goes by the record where a case says nothing
		silent   bool               // it says nothing
		without  []string
		hinders  string
		passed   *move.Passed
		writes   string
		pass     bool
		waits    string
		goesBy   bool
	}{
		// To another store.
		"they are there":                {is: "a", wish: "a"},
		"they are to go elsewhere":      {is: "a", wish: "b", writes: "a > b"},
		"every node has it open":        {is: "a > b", wish: "b", writes: "b, a"},
		"one can't open it":             {is: "a > b", wish: "b", b: hears(cant("b")), waits: `node-b can't use b: access denied`},
		"one can't open another":        {is: "a > b", wish: "b", b: hears(cant("a")), writes: "b, a"},
		"one goes by an earlier record": {is: "a > b", wish: "b", b: hears(at(6), puts(1)), waits: `whether node-b can use b isn't known yet`},
		"one says nothing":              {is: "a > b", wish: "b", silent: true, waits: `whether node-b can use b isn't known yet`},
		"they stay after all":           {is: "a > b", wish: "a", b: hears(cant("b")), writes: "a"},
		"they go to a third after all":  {is: "a > b", wish: "c", b: hears(cant("b")), writes: "a > c"},
		"they are there but for a node": {is: "a", wish: "a", b: hears(cant("a")), waits: `node-b can't use a: access denied`},
		"there, and one just started":   {is: "a", wish: "a", silent: true},
		"there, and one hasn't heard":   {is: "a", wish: "a", b: hears(at(6)), waits: `whether node-b can use a isn't known yet`},
		"it has no room for them":       {is: "a > b", wish: "b", hinders: "b has no room", waits: "b has no room"},
		"nor can one open it":           {is: "a > b", wish: "b", hinders: "b has no room", b: hears(cant("b")), waits: `node-b can't use b: access denied`},
		"no room, and they go nowhere":  {is: "a", wish: "a", hinders: "b has no room"},

		// Out of the one that they were in.
		"nobody puts where they were":    {is: "b, a", wish: "b", writes: "b, a (closed)"},
		"one may still put there":        {is: "b, a", wish: "b", silent: true, pass: true, waits: `whether node-b still puts files where they were isn't known yet`},
		"one still puts there":           {is: "b, a", wish: "b", b: hears(puts(1)), pass: true, waits: "1 upload is still going where the files were", goesBy: true},
		"a browser may":                  {is: "b, a", wish: "b", b: hears(signed(time.Second)), pass: true, waits: "a browser may still upload a file where they were, for an hour at most", goesBy: true},
		"a browser no longer may":        {is: "b, a", wish: "b", b: hears(signed(0)), writes: "b, a (closed)"},
		"one can't open where they were": {is: "b, a", wish: "b", b: hears(cant("a")), writes: "b, a (closed)"},
		"a pass went ahead":              {is: "b, a", wish: "b", b: hears(puts(2)), passed: done(7), waits: "2 uploads are still going where the files were", goesBy: true},
		"a pass that failed did": {is: "b, a", wish: "b", b: hears(puts(2)), passed: failed(move.Report{}, errDenied, time.Hour),
			waits: "2 uploads are still going where the files were", goesBy: true},
		"a pass of an earlier record did": {is: "b, a", wish: "b", b: hears(puts(2)), passed: done(6), pass: true, waits: "2 uploads are still going where the files were", goesBy: true},

		// For the last time.
		"closed":                         {is: "b, a (closed)", wish: "b", pass: true},
		"closed after a pass":            {is: "b, a (closed)", wish: "b", passed: done(6), pass: true},
		"closed before a pass":           {is: "b, a (closed)", wish: "b", passed: done(7), writes: "b"},
		"closed with a node that is new": {is: "b, a (closed)", wish: "b", silent: true, passed: done(7), writes: "b"},
		"a pass that ended early": {is: "b, a (closed)", wish: "b", passed: failed(move.Report{}, errDenied, time.Minute),
			waits: "the files can't be copied: access denied"},
		"and is made again": {is: "b, a (closed)", wish: "b", passed: failed(move.Report{}, errDenied, move.Again), pass: true,
			waits: "the files can't be copied: access denied"},
		"a file that is damaged": {is: "b, a (closed)", wish: "b", passed: failed(move.Report{Damaged: lacks(1, "handbook/plan.pdf", errDenied)}, nil, 0),
			waits: `no object store gives "handbook/plan.pdf" back whole: restore from a backup or upload again what the company needs, and delete the rest`},
		"files that are": {is: "b, a (closed)", wish: "b", passed: failed(move.Report{Damaged: lacks(2, "handbook/plan.pdf", errDenied),
			Failed: lacks(1, "", errDenied)}, nil, 0),
			waits: `no object store gives "handbook/plan.pdf" and 1 more file back whole: restore from a backup or upload again what the company needs, and delete the rest`},
		"files that weren't copied": {is: "b, a (closed)", wish: "b", passed: failed(move.Report{Failed: lacks(3, "", errDenied)}, nil, 0),
			waits: `"files/x" and 2 more files couldn't be copied: access denied`},
		"files that no store has": {is: "b, a (closed)", wish: "b", passed: failed(move.Report{Proven: true, Lost: lacks(2, "handbook/plan.pdf",
			objstore.ErrNotFound)}, nil, 0), writes: "b"},
		"rows that can't be read": {is: "b, a (closed)", wish: "b", passed: failed(move.Report{Unread: "node-c runs a log of a newer build"}, nil, 0),
			waits: "whether every file is there can't be told: node-c runs a log of a newer build"},
		"and are asked for again": {is: "b, a (closed)", wish: "b", passed: failed(move.Report{Unread: "node-c runs a log of a newer build"}, nil,
			move.Again), pass: true, waits: "whether every file is there can't be told: node-c runs a log of a newer build"},

		// Without a store that somebody gave up.
		"given up before a pass":     {is: "b, a (closed)", wish: "b", without: []string{"a"}, pass: true},
		"given up after it":          {is: "b, a (closed)", wish: "b", without: []string{"a"}, passed: failed(move.Report{}, errDenied, 0), writes: "b"},
		"one of two is given up":     {is: "c, b, a (closed)", wish: "c", without: []string{"b"}, passed: failed(move.Report{}, errDenied, 0), writes: "c, a (closed)"},
		"given up and nothing lost":  {is: "c, b, a (closed)", wish: "c", without: []string{"b"}, passed: done(7), writes: "c"},
		"where they are is given up": {is: "b, a (closed)", wish: "b", without: []string{"b"}, passed: failed(move.Report{}, errDenied, 0), waits: "the files can't be copied: access denied"},

		// Somebody who changes their mind.
		"back":                           {is: "b, a", wish: "a", writes: "a, b"},
		"back for the last time":         {is: "b, a (closed)", wish: "a", passed: done(7), writes: "a, b"},
		"back past a third":              {is: "c, b, a (closed)", wish: "a", writes: "a, c, b"},
		"back, and not to a third":       {is: "b, a > c", wish: "a", writes: "a, b"},
		"on, and not to a third":         {is: "b, a > c (closed)", wish: "b", passed: done(7), writes: "b, a (closed)"},
		"to a third":                     {is: "b, a (closed)", wish: "c", passed: done(7), writes: "b, a > c (closed)"},
		"to a third that is open":        {is: "b, a > c (closed)", wish: "c", writes: "c, b, a"},
		"to a third that isn't yet":      {is: "b, a > c", wish: "c", b: hears(cant("c")), writes: "b, a > c (closed)", waits: `node-b can't use c: access denied`},
		"to a third that one can't open": {is: "b, a > c", wish: "c", b: hears(cant("c"), puts(1)), pass: true, waits: `node-b can't use c: access denied`},
		"to a third without the room":    {is: "b, a > c (closed)", wish: "c", hinders: "c has no room", pass: true, waits: "c has no room"},
		"to a third that never is":       {is: "b, a > c (closed)", wish: "c", b: hears(cant("c")), passed: done(7), writes: "b > c", waits: `node-b can't use c: access denied`},
		"to a fourth":                    {is: "c, b, a", wish: "d", writes: "c, b, a (closed)", waits: "the files are in as many object stores as they may be, and all go into c first", goesBy: true},
		"to a fourth, where one puts":    {is: "c, b, a", wish: "d", b: hears(puts(1)), pass: true, waits: "1 upload is still going where the files were", goesBy: true},
		"to a fourth, once there's room": {is: "c, b, a (closed)", wish: "d", passed: done(7), writes: "c", waits: "the files are in as many object stores as they may be, and all go into c first", goesBy: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := tc.b
			if b == nil && !tc.silent {
				b = hears()
			}
			record := recordOf(tc.is)
			step, err := move.Next(move.Look{Record: record, Wish: entry(tc.wish), Without: tc.without, Hinders: tc.hinders, Name: nameOf, Passed: tc.passed, Now: noon,
				Nodes: []move.Node{{Name: "node-a", Says: hears()}, {Name: "node-b", Says: b}}})
			if err != nil {
				t.Fatal(err)
			}
			writes := ""
			if step.Write != nil {
				writes = saidOf(*step.Write)
				if step.Write.Version != record.Version {
					t.Errorf("it is written over version %d, want the one it was read at", step.Write.Version)
				}
			}
			if writes != tc.writes || step.Pass != tc.pass || step.Waits != tc.waits || step.GoesBy != tc.goesBy {
				t.Errorf("what comes next is to write %q, a pass %v, and %q, which goes by: %v\nwant %q, %v and %q, %v",
					writes, step.Pass, step.Waits, step.GoesBy, tc.writes, tc.pass, tc.waits, tc.goesBy)
			}
			if !reflect.DeepEqual(record, recordOf(tc.is)) {
				t.Errorf("the look's own record says %q afterwards", saidOf(record))
			}
		})
	}
}

// A STORE THAT IS TO BE REACHED IN ANOTHER WAY IS THE SAME STORE, wherever the record names it: nothing is copied for it, what a later build says
// of it stays, and so does all else that the record says. Told to every node instead of named in each one's file it is reached in another way too,
// by the same settings.
//
// Mutations: take it for another store; write its entry anew; leave out that every node is told, or go by the settings alone.
func TestAStoreReachedInAnotherWayIsTheSame(t *testing.T) {
	t.Parallel()
	anew := json.RawMessage(`{"store":"x","as":"other"}`)
	type look struct {
		is   string
		wish coord.ObjectBackend
	}
	var looks []look
	for _, wish := range []coord.ObjectBackend{{Settings: anew}, {Settings: anew, Told: true}, {Settings: entry("x").Settings, Told: true}} {
		for _, is := range []string{"x, a", "a, x > b (closed)", "a, b > x"} {
			looks = append(looks, look{is, wish})
		}
	}
	for _, l := range looks {
		is := l.is
		record := recordOf(is)
		later := map[string]json.RawMessage{"later": json.RawMessage(`1`)}
		record.In.Extra, record.Extra = later, later
		step, err := move.Next(move.Look{Record: record, Wish: l.wish, Name: nameOf, Now: noon,
			Nodes: []move.Node{{Name: "node-a", Says: hears()}}})
		if err != nil || step.Write == nil || step.Pass {
			t.Fatalf("%s: %+v, %v", is, step, err)
		}
		want := recordOf(is)
		want.In.Extra, want.Extra = later, later
		for _, b := range []*coord.ObjectBackend{&want.In, &want.Also[0], want.Next} {
			if b == nil {
				continue
			}
			if name, _ := nameOf(*b); name == "x" {
				b.Settings, b.Told = l.wish.Settings, l.wish.Told
			}
		}
		if !reflect.DeepEqual(*step.Write, want) {
			t.Errorf("%s: it writes %+v\nwant %+v", is, *step.Write, want)
		}
	}
}

// WHAT CAN'T BE READ MOVES NOTHING: a wish that this build doesn't know, and nodes of which nobody knows whether they run. A store of a later
// build among those that are left is named by all that the record says of it.
//
// Mutations: take a wish that can't be read for a new store; take it that no node is in the way where none is known.
func TestNothingMovesOnAGuess(t *testing.T) {
	t.Parallel()
	unknown := coord.ObjectBackend{Settings: json.RawMessage(`{"later":true}`)}
	read := func(b coord.ObjectBackend) (string, error) {
		name, err := nameOf(b)
		if err == nil && name == "" {
			err = errors.New("no store that this build knows")
		}
		return name, err
	}
	nodes := []move.Node{{Name: "node-a", Says: hears()}}
	if step, err := move.Next(move.Look{Record: recordOf("a"), Wish: unknown, Name: read, Nodes: nodes, Now: noon}); err == nil {
		t.Errorf("toward a store that it can't read: %+v", step)
	}
	if step, err := move.Next(move.Look{Record: recordOf("a > b"), Wish: entry("b"), Name: read, Now: noon}); err == nil {
		t.Errorf("with no node known to run: %+v", step)
	}
	record := recordOf("b, a (closed)")
	record.Also = append(record.Also, unknown)
	given := move.Look{Record: record, Wish: entry("b"), Name: read, Nodes: nodes, Now: noon, Without: []string{`{"later":true}`},
		Passed: &move.Passed{Version: record.Version, Err: errDenied, Ended: noon}}
	step, err := move.Next(given)
	if err != nil || step.Write == nil || saidOf(*step.Write) != "b, a (closed)" {
		t.Errorf("with that one given up: %+v, %v", step, err)
	}
}
