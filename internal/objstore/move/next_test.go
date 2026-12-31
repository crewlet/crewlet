package move_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// recordOf is the record that [saidOf] says so, at version 7. What is to be emptied can be from noon on.
func recordOf(said string) coord.ObjectBackends {
	r := coord.ObjectBackends{Version: 7}
	said, mark, emptied := strings.Cut(said, " ~")
	if emptied {
		r.Emptying = &coord.Emptying{From: fleettime.New(func() time.Time { return noon }, nil).DeadlineIn(0)}
		r.Emptying.Through, _ = strconv.ParseUint(mark, 10, 64)
	}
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
			name, givenUp := strings.CutSuffix(name, "!")
			b := entry(name)
			b.GivenUp = givenUp
			r.Also = append(r.Also, b)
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
	unanswered := func(store string) *move.Passed {
		return &move.Passed{Version: 7, Err: errDenied, Silent: store, Ended: noon}
	}
	// open is a pass that brought all but what the store called a, which was given up, left open to it as to the others that asked before it.
	open := func(asked int, ago time.Duration) *move.Passed {
		return &move.Passed{Version: 7, Report: move.Report{Proven: true, Open: errDenied}, Open: "a", Asked: asked, Ended: noon.Add(-ago)}
	}
	const twice, once = "a, which was given up, is asked 2 more times for what it hasn't given back: access denied",
		"a, which was given up, is asked 1 more time for what it hasn't given back: access denied"
	const emptied, roomless = "what the files left behind in the broker's own bucket is being taken away first",
		"the broker's own bucket is given room for files first"
	for name, tc := range map[string]struct {
		is, wish string
		b        *whereabouts.State // what the second of two nodes says, that it goes by the record where a case says nothing
		silent   bool               // it says nothing
		hinders  string
		rests    bool  // the store that the fleet keeps itself has no room for files
		unread   error // whether it has can't be told
		passed   *move.Passed
		writes   string
		pass     bool
		last     bool // it is the last to ask a store that was given up
		waits    string
		goesBy   bool
		unheard  bool   // they are there, and a node hasn't said yet that it reaches them
		store    string // the one whose answers they wait for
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
		"there, and one hasn't heard":   {is: "a", wish: "a", b: hears(at(6)), waits: `whether node-b can use a isn't known yet`, unheard: true},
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
		"a store that doesn't answer":    {is: "b, a (closed)", wish: "b", passed: unanswered("a"), waits: "the files can't be copied: access denied", store: "a"},
		"given up, and one puts there":   {is: "b, a!", wish: "b", b: hears(puts(1)), pass: true, waits: "1 upload is still going where the files were", goesBy: true},
		"given up before a pass":         {is: "b, a! (closed)", wish: "b", pass: true},
		"given up, and it gave all back": {is: "b, a! (closed)", wish: "b", passed: done(7), writes: "b"},
		"it left some open":              {is: "b, a! (closed)", wish: "b", passed: open(1, move.Again-1), waits: twice, goesBy: true},
		"and is asked again":             {is: "b, a! (closed)", wish: "b", passed: open(1, move.Again), pass: true, waits: twice, goesBy: true},
		"it left some open again":        {is: "b, a! (closed)", wish: "b", passed: open(2, move.Again-1), waits: once, goesBy: true},
		"and is asked for the last time": {is: "b, a! (closed)", wish: "b", passed: open(2, move.Again), pass: true, last: true, waits: once, goesBy: true},
		"the last pass, made again": {is: "b, a! (closed)", wish: "b", passed: &move.Passed{Version: 7, Err: errDenied, Asked: 2, Ended: noon.Add(-move.Again)},
			pass: true, last: true, waits: "the files can't be copied: access denied"},
		"it left some open, and others failed": {is: "b, a! (closed)", wish: "b", passed: failed(move.Report{Open: errDenied, Proven: true,
			Failed: lacks(1, "", errDenied)}, nil, 0), waits: `"files/x" couldn't be copied: access denied`},
		"it left some open, and rows can't be read": {is: "b, a! (closed)", wish: "b", passed: failed(move.Report{Open: errDenied, Unread: "node-c's log"}, nil, 0),
			waits: "whether every file is there can't be told: node-c's log"},
		"one of two is given up":  {is: "c, b, a! (closed)", wish: "c", passed: unanswered("b"), waits: "the files can't be copied: access denied", store: "b"},
		"given up, and wanted":    {is: "b, a! (closed)", wish: "a", writes: "b, a (closed)"},
		"both are given up":       {is: "c, b!, a! (closed)", wish: "c", passed: open(1, 0), waits: twice, goesBy: true},
		"it waits for more first": {is: "b, a > c (closed)", wish: "c", b: hears(cant("c")), passed: unanswered("a"), waits: `node-b can't use c: access denied`},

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

		// Back into the one that the fleet keeps itself, or past it.
		"back to one that isn't emptied yet":   {is: "b ~", wish: "a", writes: "b > a"},
		"back to one that is being emptied":    {is: "b ~7", wish: "a", waits: emptied, goesBy: true},
		"back to that and not to a third":      {is: "b > c ~7", wish: "a", waits: emptied, goesBy: true},
		"back to that while they are copied":   {is: "b, c (closed) ~7", wish: "a", pass: true, waits: emptied, goesBy: true},
		"back to that past one that is silent": {is: "b, c (closed) ~7", wish: "a", passed: unanswered("c"), waits: emptied, goesBy: true},
		"to a third while one isn't emptied":   {is: "b ~", wish: "c", writes: "b > c ~"},
		"to a third while one is":              {is: "b ~7", wish: "c", writes: "b > c ~7"},
		"back to one that has room again":      {is: "b > a", wish: "a", writes: "a, b"},
		"back to one that has none yet":        {is: "b > a", wish: "a", rests: true, waits: roomless, goesBy: true},
		"back to that while others are copied": {is: "b, c > a (closed)", wish: "a", rests: true, pass: true, waits: roomless, goesBy: true},
		"back to one that may have none":       {is: "b > a", wish: "a", unread: errDenied, waits: "how much room there is in the broker's own bucket can't be told: access denied"},
		"back to one that a node can't open":   {is: "b > a", wish: "a", rests: true, b: hears(cant("a")), waits: `node-b can't use a: access denied`},
		"to a third while one has no room":     {is: "b > c", wish: "c", rests: true, unread: errDenied, writes: "c, b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := tc.b
			if b == nil && !tc.silent {
				b = hears()
			}
			record := recordOf(tc.is)
			step, err := move.Next(move.Look{Record: record, Wish: entry(tc.wish), Hinders: tc.hinders, Name: nameOf, Own: "a", OwnRests: tc.rests,
				OwnUnread: tc.unread, Passed: tc.passed, Now: noon,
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
			if writes != tc.writes || step.Pass != tc.pass || step.Last != tc.last || step.Waits != tc.waits || step.GoesBy != tc.goesBy || step.Silent != tc.store {
				t.Errorf("what comes next is to write %q, a pass %v (the last: %v), and %q (of %q), which goes by: %v\nwant %q, %v (%v) and %q (%q), %v",
					writes, step.Pass, step.Last, step.Waits, step.Silent, step.GoesBy, tc.writes, tc.pass, tc.last, tc.waits, tc.store, tc.goesBy)
			}
			if step.Unheard != tc.unheard {
				t.Errorf("it is said to wait only for a node to hear of it: %v, want %v", step.Unheard, tc.unheard)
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

// ONLY A STORE THAT THE FILES ARE ON THEIR WAY OUT OF IS GIVEN UP, by its name: neither the one that new ones go into, or are to, nor one that this
// build can't read. All else that the record says stays, and the record that was read as it was.
//
// Mutations: give up whichever has the name; take what can't be read for it; write into the record that was read.
func TestOnlyAStoreThatIsLeftIsGivenUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ is, store, writes string }{
		{"b, a", "a", "b, a!"},
		{"c, b, a (closed)", "b", "c, b!, a (closed)"},
		{"b, a > c (closed)", "a", "b, a! > c (closed)"},
		{"b, a! (closed)", "a", "b, a! (closed)"},
		{"b, a", "b", ""},
		{"b, a > c", "c", ""},
		{"b, a", "d", ""},
		{"b", "a", ""},
	} {
		record := recordOf(tc.is)
		without, left := move.GiveUp(record, tc.store, nameOf)
		if writes := saidOf(without); left != (tc.writes != "") || left && writes != tc.writes || without.Version != record.Version {
			t.Errorf("%s given up while the record says %q: %q, %v; want %q", tc.store, tc.is, writes, left, tc.writes)
		}
		if !reflect.DeepEqual(record, recordOf(tc.is)) {
			t.Errorf("the record that was read says %q afterwards, want %q", saidOf(record), tc.is)
		}
	}
	record := recordOf("b, a")
	record.Also = append(record.Also, unknown)
	if without, left := move.GiveUp(record, string(unknown.Settings), readable); left {
		t.Errorf("one that this build can't read was given up: %+v", without)
	}
}

// unknown is a store of a later build, and readable [nameOf] of one that this build knows.
var unknown = coord.ObjectBackend{Settings: json.RawMessage(`{"later":true}`)}

func readable(b coord.ObjectBackend) (string, error) {
	name, err := nameOf(b)
	if err == nil && name == "" {
		err = errors.New("no store that this build knows")
	}
	return name, err
}

// WHAT CAN'T BE READ MOVES NOTHING: a wish that this build doesn't know, and nodes of which nobody knows whether they run. A store of a later
// build that the files are in is named by all that the record says of it.
//
// Mutations: take a wish that can't be read for a new store; take it that no node is in the way where none is known.
func TestNothingMovesOnAGuess(t *testing.T) {
	t.Parallel()
	nodes := []move.Node{{Name: "node-a", Says: hears()}}
	if step, err := move.Next(move.Look{Record: recordOf("a"), Wish: unknown, Name: readable, Nodes: nodes, Now: noon}); err == nil {
		t.Errorf("toward a store that it can't read: %+v", step)
	}
	if step, err := move.Next(move.Look{Record: recordOf("a > b"), Wish: entry("b"), Name: readable, Now: noon}); err == nil {
		t.Errorf("with no node known to run: %+v", step)
	}
	record := recordOf("c, b, a (closed)")
	record.In = unknown
	step, err := move.Next(move.Look{Record: record, Wish: entry("d"), Name: readable, Nodes: nodes, Now: noon})
	if err != nil || !step.Pass || !strings.HasSuffix(step.Waits, `all go into {"later":true} first`) {
		t.Errorf("out of one that it can't read: %+v, %v", step, err)
	}
}
