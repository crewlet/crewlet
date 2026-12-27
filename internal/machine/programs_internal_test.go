package machine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// seenAt is one process that a case has the machine run, by its pid and its parent's.
func seenAt(pid, parent int, name string) procgroup.Seen {
	return procgroup.Seen{Program: name, User: "7", Spent: procgroup.Spent{Parent: parent,
		Running: procgroup.Running{PID: pid, Start: procgroup.StartTime(strconv.Itoa(pid))}}}
}

// A PROGRAM IS THE NEAREST'S ABOVE IT THAT SAYS: a box of this node's, by what its process was started with or by the
// control group of its container, or this process. So what an engine makes that is tested in a box is the box's; what
// this one starts for itself is its own, wherever it runs itself; and a box that this node knows nothing of is one.
//
// Mutation: go by a process's own variable alone, and what a box's build started is nobody's; or by the variable before
// this process, and an engine in another's box is all that box's; or take whatever started the engine for its own.
func TestAProgramIsWhoseItRunsFor(t *testing.T) {
	t.Parallel()
	in := func(s procgroup.Seen, mark string, groups ...string) procgroup.Seen {
		s.Mark, s.Groups = mark, groups
		return s
	}
	kernels := seenAt(2, 0, "kworker/0:1-events")
	kernels.Kernel = true
	all := []procgroup.Seen{
		seenAt(1, 0, "systemd"), kernels,
		seenAt(9, 1, "crewlet"),                               // `crewlet run`
		in(seenAt(10, 9, "crewlet"), "outer"),                 // this process, in a box of another's
		in(seenAt(11, 10, "git"), "outer"),                    // what it started
		in(seenAt(20, 10, "claude"), "mine"),                  // a direct box's
		seenAt(21, 20, "sh"),                                  // and what cleared its environment there
		in(seenAt(22, 21, "node"), "inner"),                   // a box of an engine tested in it
		in(seenAt(30, 1, "node"), "mine"),                     // one that the box left running
		in(seenAt(40, 1, "sh"), "", "/docker/abc"),            // a container's first
		in(seenAt(41, 40, "codex"), "", "/docker/abc/nested"), // and one in a group within its own
		in(seenAt(42, 1, "sh"), "", "/docker/abcdef"),         // another container
		in(seenAt(50, 1, "sh"), "left"),                       // a box that nobody here knows
		seenAt(60, 1, "crewlet"),                              // another node's, on this machine
		seenAt(61, 62, "a"), seenAt(62, 61, "b"),              // two that a table read as it changed ties in a ring
		in(seenAt(70, 1, "postgres"), "", "/system.slice/postgresql.service", "/a:b"), // a service
	}
	known := []CountedBox{{Box: Box{ID: "mine", Agent: "dana", TurnID: "t1"}},
		{Box: Box{ID: "contained", Check: "lint"}, Group: "/docker/abc"}, {Box: Box{ID: "unread", Check: "vet"}}}
	mine, contained := owned{OfBox, boxOf{ID: "mine", Agent: "dana", TurnID: "t1"}}, owned{OfBox, boxOf{ID: "contained", Check: "lint"}}
	other := owned{of: OfOther}
	want := map[int]owned{1: other, 2: {of: OfKernel}, 9: {of: OfEngine}, 10: {of: OfEngine}, 11: {of: OfEngine},
		20: mine, 21: mine, 22: mine, 30: mine, 40: contained, 41: contained, 42: other, 50: {OfBox, boxOf{ID: "left"}},
		60: other, 61: other, 62: other, 70: other}
	if got := ownersOf(10, all, known); !maps.Equal(got, want) {
		for pid := range want {
			if got[pid] != want[pid] {
				t.Errorf("process %d is %+v, want %+v", pid, got[pid], want[pid])
			}
		}
	}
	// An engine that something else started, with no `crewlet run` above it.
	alone := ownersOf(10, []procgroup.Seen{seenAt(1, 0, "systemd"), seenAt(10, 1, "crewlet")}, nil)
	if want := map[int]owned{1: other, 10: {of: OfEngine}}; !maps.Equal(alone, want) {
		t.Errorf("under systemd they are %+v, want %+v", alone, want)
	}
}

// WHAT ONE TOOK IS HOW FAR ITS COUNTS MOVED, over the time between its own two readings. What ended meanwhile counts for
// the nearest above it that is still there, without what it had had before: a build's compilers are the build's, and
// none of their time from before anybody looked. A figure can be short of what one took and is never past it.
//
// Mutation: leave out what a child had had before, and a build whose compiler ended after an hour took that hour in two
// seconds; or take it off a process that is gone too, and it is.
func TestWhatEndedMeanwhileIsItsParents(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	const s = time.Second
	had := func(pid, parent int, cpu, waited time.Duration, moved *procgroup.Moved) procgroup.Spent {
		of := seenAt(pid, parent, "").Spent
		of.At, of.CPU, of.Waited, of.Moved = began, cpu, waited, moved
		return of
	}
	has := func(pid, parent int, cpu, waited time.Duration, moved *procgroup.Moved) procgroup.Seen {
		of := seenAt(pid, parent, "")
		of.Spent = had(pid, parent, cpu, waited, moved)
		of.At, of.Began = began.Add(2*s), began.Add(-time.Hour)
		return of
	}
	since := func(of procgroup.Seen, at time.Duration) procgroup.Seen { of.Began = began.Add(at); return of }
	over := func(of procgroup.Seen) procgroup.Seen { of.Exited = true; return of }
	reused := has(12, 1, 1*s, 0, nil)
	reused.Start = "again"
	before := []procgroup.Spent{
		had(1, 0, 100*s, 1000*s, nil),
		had(10, 1, 10*s, 5*s, &procgroup.Moved{Read: 1000, Written: 0}), // a build
		had(11, 10, 0, 600*s, &procgroup.Moved{Read: 10_000}),           // a shell of it, gone
		had(13, 11, 3600*s, 0, &procgroup.Moved{Written: 5000}),         // and its compiler
		had(12, 1, 50*s, 0, nil),
		had(14, 1, 5*s, 0, nil), had(15, 14, 7*s, 0, nil), // one that took no notice of a child's end
		had(16, 1, 9*s, 0, nil), had(17, 16, 1*s, 0, nil),
		had(18, 1, 4*s, 0, &procgroup.Moved{Read: 100}),
	}
	after := []procgroup.Seen{
		has(1, 0, 101*s, 1000*s, nil),
		has(10, 1, 12*s, 4207*s, &procgroup.Moved{Read: 15_000, Written: 7000}), // 2 of its own, and 2 of what ended
		reused, // its pid, given out again
		since(has(19, 1, 3*s, s, &procgroup.Moved{Written: 6000}), 0), // one that began
		has(14, 1, 6*s, 0, nil),                                  // 1 of its own, and nothing owed is taken off that
		has(16, 1, 10*s, 0, nil), over(has(17, 16, 4*s, 0, nil)), // whose child has ended, and it wasn't told yet
		has(18, 1, 4*s, 0, &procgroup.Moved{Read: 50}), // a count that fell
	}
	want := map[int]rate{1: {cores: 0.5}, 10: {2, &[2]int64{2000, 1000}}, 19: {2, &[2]int64{0, 3000}}, 14: {cores: 0.5},
		16: {cores: 2}, 18: {0, &[2]int64{}}}
	got := ratesOf(before, after, began)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("each took %s,\nwant %s", said(got), said(want))
	}
}

func said(rates map[int]rate) string {
	var out strings.Builder
	for _, pid := range slices.Sorted(maps.Keys(rates)) {
		moved := "nothing told"
		if m := rates[pid].moved; m != nil {
			moved = fmt.Sprint(*m)
		}
		fmt.Fprintf(&out, "%d: %.2f %s; ", pid, rates[pid].cores, moved)
	}
	return out.String()
}

// THE PROCESSES OF A PROGRAM ARE ONE ROW for each owner of one: how many, since when, and what they take together, the
// memory that they share counted once. A user is named for another's program alone, and once each is looked up.
//
// Mutations: add up what each holds of the memory made to be shared, and a database with thirty connections holds thirty
// times its cache; say that a figure which wasn't read is nothing.
func TestTheProcessesOfAProgramAreOneRow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	make := func(pid int, name string, began time.Duration, held, shared int64) procgroup.Seen {
		s := seenAt(pid, 1, name)
		s.Began, s.Held, s.Shared, s.Swapped, s.Stuck = at.Add(began), held, shared, new(int64(1)), new(pid%2)
		return s
	}
	worker, disk, ended := make(5, "kworker/3:1-events", 0, 0, 0), make(6, "jbd2/dm-0-8", 0, 0, 0), make(7, "postgres", 0, 1000, 1000)
	worker.Kernel, disk.Kernel, ended.Exited = true, true, true
	engine := make(4, "node\x1b[2J\n", 0, 5, 0)
	engine.Swapped, engine.Stuck = nil, nil // Not read, as on macOS.
	all := []procgroup.Seen{make(1, "postgres", 2*time.Second, 10, 500), make(2, "postgres", time.Second, 20, 400),
		make(3, "postgres", 3*time.Second, 30, 0), engine, worker, disk, ended}
	owners := map[int]owned{1: {of: OfOther}, 2: {of: OfOther}, 3: {OfBox, boxOf{ID: "b", Agent: "dana", TurnID: "t"}},
		4: {of: OfEngine}, 5: {of: OfKernel}, 6: {of: OfKernel}, 7: {of: OfOther}}
	rates := map[int]rate{1: {1.004, &[2]int64{10, 1}}, 2: {0.5, &[2]int64{20, 2}}, 4: {cores: 0.25}, 7: {cores: 9}}
	asked := 0
	w := &watcher{login: func(uid string) string { asked++; return "user " + uid }}
	got := w.grouped(owners, rates, all)
	slices.SortFunc(got, func(a, b Program) int { return strings.Compare(a.Name+a.Box, b.Name+b.Box) })
	uses := func(cores float64, memory int64) Share { return Share{Cores: &cores, Memory: &memory} }
	want := []Program{
		{Name: "jbd2", Of: OfKernel, Count: 1, Since: at, Share: uses(0, 0), Swapped: new(int64(1)), Stuck: new(0)},
		{Name: "kworker", Of: OfKernel, Count: 1, Since: at, Share: uses(0, 0), Swapped: new(int64(1)), Stuck: new(1)},
		{Name: "node?[2J?", Of: OfEngine, Count: 1, Since: at, Share: uses(0.25, 5)},
		{Name: "postgres", Of: OfOther, User: "user 7", Count: 2, Since: at.Add(time.Second), Share: uses(1.5, 530),
			Swapped: new(int64(2)), Stuck: new(1), Read: new(int64(30)), Written: new(int64(3))},
		{Name: "postgres", Of: OfBox, Box: "b", Agent: "dana", TurnID: "t", Count: 1, Since: at.Add(3 * time.Second),
			Share: uses(0, 30), Swapped: new(int64(1)), Stuck: new(1)},
	}
	if !reflect.DeepEqual(got, want) || asked != 1 {
		t.Errorf("having looked up %d users the rows are\n%+v\nwant\n%+v", asked, got, want)
	}
}

// THE PROGRAMS THAT TAKE MOST ARE LISTED, by the larger share of what the machine has, of its processors or of its
// memory, and the others together after them: how many, and what they take, so that nothing is left out unsaid.
//
// Mutation: go by the processors alone, and what fills the memory is among the rest.
func TestTheProgramsThatTakeMostAreListed(t *testing.T) {
	t.Parallel()
	row := func(name string, cores float64, memory int64) Program {
		return Program{Name: name, Of: OfOther, Count: 2, Share: Share{Cores: &cores, Memory: &memory}}
	}
	all := []Program{row("idle", 0, 10), row("busy", 3, 10), row("full", 0.1, 900), row("both", 2, 450)}
	for i := range programsListed {
		all = append(all, row(fmt.Sprintf("small %02d", i), 0.01, 0))
	}
	p := Programs{CPU: &CPU{Cores: 4}, Memory: &Memory{Total: 1000}}
	p.list(all)
	var names []string
	for _, a := range p.Programs {
		names = append(names, a.Name)
	}
	if len(names) != programsListed || !slices.Equal(names[:5], []string{"full", "busy", "both", "idle", "small 00"}) {
		t.Errorf("listed are %v", names)
	}
	if want := (&Rest{Programs: 4, Count: 8, Share: Share{Cores: new(0.04), Memory: new(int64(0))}}); !reflect.DeepEqual(p.Rest, want) {
		t.Errorf("the rest is %+v, want %+v", p.Rest, want)
	}
	unmeasured := Programs{CPU: &CPU{Cores: 4}}
	if unmeasured.list([]Program{row("full", 0.1, 900), row("busy", 3, 10)}); unmeasured.Rest != nil || len(unmeasured.Programs) != 2 ||
		unmeasured.Programs[0].Name != "busy" {
		t.Errorf("of a machine that doesn't say what memory it has are listed %+v, and the rest %+v", unmeasured.Programs, unmeasured.Rest)
	}
}

// tells is a Crewlet that has boxes and says so.
func tells(boxes ...CountedBox) func(context.Context) (Counted, error) {
	return func(context.Context) (Counted, error) { return Counted{Boxes: boxes}, nil }
}

// THE MACHINE IS WATCHED FOR ITS TIME, its own figures over the same time beside the programs', and longer only where the
// boxes take longer to be told. What it can't say is said. Nobody waits on for a question that was given up.
//
// Mutation: read the second time at once, and nothing took anything; or leave out that the boxes couldn't be listed, and
// an agent's own work reads as somebody else's.
func TestTheMachineIsWatchedForItsTime(t *testing.T) {
	t.Parallel()
	for what, tc := range map[string]struct {
		uses    func(context.Context) (Counted, error)
		takes   time.Duration
		hidden  procgroup.Unshown
		seconds float64
		unseen  []Unseen
		of      Owner
	}{
		"nothing hidden, and no box": {uses: tells(CountedBox{Contained: true, Use: used(0, 0)}), seconds: 2, of: OfOther},
		"boxes that take a while": {uses: tells(CountedBox{Box: Box{ID: "b"}, Contained: true, Group: "/docker/b"}),
			takes: 3 * time.Second, seconds: 3, of: OfBox},
		"a container on another machine": {uses: tells(CountedBox{Contained: true, Use: used(0, 1)}), seconds: 2,
			unseen: []Unseen{UnseenBoxes}, of: OfOther},
		"a container that couldn't say": {uses: tells(CountedBox{Contained: true}), seconds: 2,
			unseen: []Unseen{UnseenBoxes}, of: OfOther},
		"nothing that knows of a box": {seconds: 2, unseen: []Unseen{UnseenBoxes}, of: OfOther},
		"boxes that couldn't be listed": {uses: func(context.Context) (Counted, error) { return Counted{}, errors.New("no runtime") },
			hidden: procgroup.Unshown{OtherUsers: true, Outside: true}, seconds: 2,
			unseen: []Unseen{UnseenBoxes, UnseenOtherUsers, UnseenOutside}, of: OfOther},
	} {
		t.Run(what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				w := &watcher{self: 10, hides: func() (procgroup.Unshown, error) { return tc.hidden, nil }, login: strings.Clone,
					look: func([]Dir) (look, error) {
						l := cores(4, cpuTicks{busy: uint64(time.Since(start) / time.Second * 100), idle: uint64(time.Since(start) / time.Second * 300)})
						return l, errors.New("a figure that this machine has none of")
					},
					spent: func(context.Context) ([]procgroup.Spent, error) {
						s := seenAt(20, 1, "").Spent
						s.At = time.Now()
						return []procgroup.Spent{s}, nil
					},
					all: func(_ context.Context, mark string) ([]procgroup.Seen, error) {
						s := seenAt(20, 1, "node")
						s.At, s.CPU, s.Groups = time.Now(), time.Since(start)*3/2, []string{"/docker/b"}
						if mark != "BOX" {
							t.Errorf("asked for the variable %q", mark)
						}
						return []procgroup.Seen{s}, nil
					}}
				uses := tc.uses
				if tc.takes > 0 {
					uses = func(ctx context.Context) (Counted, error) {
						time.Sleep(tc.takes)
						return tc.uses(ctx)
					}
				}
				got, err := w.watch(t.Context(), "BOX", uses)
				if err != nil {
					t.Fatal(err)
				}
				if got.Seconds != tc.seconds || !got.At.Equal(time.Now()) || !slices.Equal(got.Unseen, tc.unseen) || got.CPU == nil ||
					got.CPU.Used == nil || *got.CPU.Used != 1 {
					t.Errorf("watched for %v s until %v (now %v), the machine %+v, unseen %v", got.Seconds, got.At, time.Now(), got.CPU, got.Unseen)
				}
				if len(got.Programs) != 1 || *got.Programs[0].Cores != 1.5 || got.Programs[0].Of != tc.of {
					t.Errorf("the programs are %+v", got.Programs)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, giveUp := context.WithTimeout(t.Context(), time.Second)
		defer giveUp()
		w := &watcher{hides: procgroup.Hides, look: func([]Dir) (look, error) { return look{}, nil },
			spent: func(context.Context) ([]procgroup.Spent, error) { return nil, nil }}
		if got, err := w.watch(ctx, "", nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a question given up is answered %+v (%v)", got, err)
		}
	})
}

// THIS MACHINE'S PROGRAMS ARE READ: this process among them, whose work in that time is what it is said to take.
//
// Mutation: read what it had before its own beginning as this time's.
func TestThisMachinesProgramsAreRead(t *testing.T) {
	t.Parallel()
	working, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		for working.Err() == nil { //nolint:revive // It keeps a processor busy.
		}
	}()
	got, err := ReadPrograms(t.Context(), "CREWLET_MACHINE_NO_BOX", nil)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(got.Programs, func(p Program) bool { return p.Of == OfEngine })
	if at < 0 || got.Programs[at].Count < 1 || got.Programs[at].Cores == nil || *got.Programs[at].Cores <= 0 ||
		*got.Programs[at].Memory <= 0 {
		t.Fatalf("this process (%d) works and isn't said to: %+v", os.Getpid(), got.Programs)
	}
	if got.CPU == nil || got.Memory == nil || got.Seconds < watchedFor.Seconds() {
		t.Errorf("of the machine it is said %+v and %+v, over %v seconds", got.CPU, got.Memory, got.Seconds)
	}
}
