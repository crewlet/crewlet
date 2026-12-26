package issuereport

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// goroutine is one stack as [runtime.Stack] prints it, innermost first.
func goroutine(functions ...string) string {
	var b strings.Builder
	b.WriteString("goroutine 41 [chan receive, 1 minutes]:\n")
	for _, fn := range functions {
		b.WriteString(fn + "(0x140001, {0x2a, 0x3})\n\t/srv/acme/build/x.go:42 +0x1c\n")
	}
	b.WriteString("created by " + dutyFunctions[WedgedSeats][0] + " in goroutine 1\n\t/srv/acme/build/x.go:9 +0x9\n\n")
	return b.String()
}

// hungHeartbeat is a node's stacks with its heartbeat hung in a renew, among others.
var hungHeartbeat = goroutine(modulePrefix+"internal/api.serve") +
	goroutine("sync.(*Mutex).Lock", modulePrefix+"internal/coord/kv.(*Store).Renew",
		modulePrefix+"internal/seat.(*Host).Heartbeat", dutyFunctions[WedgedSeats][0]) +
	goroutine(modulePrefix+"internal/seat.(*Host).sweepLoop")

// EVERY DUTY IS FOUND BY A FUNCTION THE SOURCE HAS: renamed, no wedge would say where it hung.
func TestEveryDutysFunctionIsInTheSource(t *testing.T) {
	t.Parallel()
	for _, duty := range wedgedDuties {
		if len(dutyFunctions[duty]) == 0 {
			t.Errorf("%s has no function to be found by", duty)
		}
		for _, fn := range dutyFunctions[duty] {
			dir, name := "cmd/crewlet", strings.TrimPrefix(fn, "main.")
			if rest, ok := strings.CutPrefix(fn, modulePrefix); ok {
				dir, name, _ = strings.Cut(rest, ".")
			}
			if !declared(t, filepath.Join(sourcetree.Root(t), filepath.FromSlash(dir)), name) {
				t.Errorf("%s: %s declares no %s", duty, dir, name)
			}
		}
	}
}

// A WEDGE NAMES THE PLACE OF THE ONE GOROUTINE ITS DUTY RUNS IN, and none where none or
// several do, since a guess would send a maintainer to the wrong one. A place an outside
// party can reach is held, wherever in the stack it lies.
//
// Mutations, each red: take the first goroutine, or the last of several; count one that both
// of a stop's functions are on twice; judge only the frames a report carries.
func TestAWedgeNamesTheOneGoroutineItsDutyRunsIn(t *testing.T) {
	t.Parallel()
	loop := dutyFunctions[WedgedSeats][0]
	in := func(names ...string) []string {
		out := make([]string, 0, len(names)+1)
		for _, name := range names {
			out = append(out, modulePrefix+name)
		}
		return append(out, loop)
	}
	deep := in("internal/a.f", "internal/b.f", "internal/c.f", "internal/d.f", "internal/e.f", "internal/tools.(*Surface).Call")
	for name, c := range map[string]struct {
		stacks string
		site   Site
		frames int
		held   bool
	}{
		"among others":                {hungHeartbeat, "internal/coord/kv.(*Store).Renew", 3, false},
		"the last printed, cut short": {strings.TrimRight(goroutine(in("internal/a.f")...), "\n"), "internal/a.f", 2, false},
		"no stacks":                   {"", "", 0, false},
		"nobody runs the duty":        {goroutine(modulePrefix + "internal/a.f"), "", 0, false},
		"two run it":                  {goroutine(in("internal/a.f")...) + goroutine(in("internal/b.f")...), "", 0, false},
		"below what a report carries, a tool call": {goroutine(deep...), "internal/a.f", maxFrames, true},
	} {
		mark := wedgeOf(WedgedSeats, []byte(c.stacks))
		signal := wedgeSignal(mark)
		if signal.Location.Site != c.site || len(signal.Frames) != c.frames || signal.Held != c.held {
			t.Errorf("%s: at %q, %d frames, held %v; want %q, %d, %v", name, signal.Location.Site, len(signal.Frames),
				signal.Held, c.site, c.frames, c.held)
		}
	}
	// A STOP IS ONE GOROUTINE, though the binary's function and the engine's are both on it.
	stop := goroutine(modulePrefix+"internal/store.(*DB).Close", dutyFunctions[WedgedStop][1], dutyFunctions[WedgedStop][0], "main.main")
	if got := wedgeSignal(wedgeOf(WedgedStop, []byte(stop))); got.Location.Site != "internal/store.(*DB).Close" {
		t.Errorf("a stop is said to hang at %q", got.Location.Site)
	}
}

// A HEARTBEAT THAT WAITS FOR ITS PASS HANGS WHERE THE PASS DOES, where all of it that is left
// stands in one function; and at its own wait otherwise. Held whichever stack is exposed.
//
// Mutations, each red: never look at the pass; take the first of several; count a goroutine a
// hook started; look at the pass of a loop that waits for something else; judge one stack.
func TestAHeartbeatHangsWhereItsPassDoes(t *testing.T) {
	t.Parallel()
	seats := modulePrefix + "internal/seat."
	loop, renewal := dutyFunctions[WedgedSeats][0], []string{seats + "(*Host).renewOne", seats + "(*Host).renewAll.func1", "sync.(*WaitGroup).Go.func1"}
	waits := goroutine(heartbeatPass, loop)
	joins := goroutine("sync.runtime_SemacquireWaitGroup", "sync.(*WaitGroup).Wait", heartbeatPass, loop)
	locks := goroutine("sync.(*Mutex).Lock", heartbeatPass, loop)
	renewing := func(at ...string) string {
		return goroutine(slices.Concat(prefixed(at), renewal)...)
	}
	claims := goroutine(modulePrefix+"internal/coord/kv.(*Store).TryAcquire", seats+"(*Host).renewNodePresence", seats+"(*Host).Heartbeat.func1")
	hooks := goroutine(modulePrefix+"internal/node.(*Node).serve", modulePrefix+"internal/node.(*Node).attach.func1")
	const pass, store = Site("internal/seat.(*Host).Heartbeat"), "internal/coord/kv.(*Store).Renew"
	for name, c := range map[string]struct {
		stacks string
		site   Site
		held   bool
	}{
		"one renewal, the others answered": {waits + renewing(store), store, false},
		"several, in one function":         {renewing(store) + waits + renewing(store), store, false},
		"beside a goroutine of a hook's":   {waits + hooks + renewing(store), store, false},
		"in two functions":                 {waits + renewing(store) + renewing("internal/jsapi.(*Conn).request"), pass, false},
		"the presence's claim alone":       {joins + claims, "internal/coord/kv.(*Store).TryAcquire", false},
		"the claim, and a renewal":         {waits + claims + renewing(store), pass, false},
		"nothing of the pass is left":      {joins, pass, false},
		"at a symbol the compiler made up": {waits + renewing("internal/x.init.func1"), pass, false},
		"on a lock, a renewal still out":   {locks + renewing(store), pass, false},
		"in a hook, a renewal still out":   {goroutine(modulePrefix+"internal/node.(*Node).lost", heartbeatPass, loop) + renewing(store), "internal/node.(*Node).lost", false},
		"one of them through exposed code": {waits + renewing(store) + renewing(store, "internal/tools.(*Surface).Call"), store, true},
		"two loops, and a renewal":         {waits + waits + renewing(store), "", false},
	} {
		signal := wedgeSignal(wedgeOf(WedgedSeats, []byte(c.stacks)))
		if signal.Location.Site != c.site || signal.Held != c.held {
			t.Errorf("%s: at %q, held %v; want %q, %v", name, signal.Location.Site, signal.Held, c.site, c.held)
		}
	}
	// A STOP STARTED HALF THE ENGINE, so what is left of that proves nothing.
	stop := goroutine("sync.(*WaitGroup).Wait", modulePrefix+"internal/node.(*Node).Stop", dutyFunctions[WedgedStop][1])
	if got := wedgeSignal(wedgeOf(WedgedStop, []byte(stop+renewing(store)))).Location.Site; got != "internal/node.(*Node).Stop" {
		t.Errorf("a stop beside a renewal is said to hang at %q", got)
	}
}

// prefixed is functions of the module's as the runtime names them.
func prefixed(functions []string) []string {
	out := make([]string, 0, len(functions))
	for _, fn := range functions {
		out = append(out, modulePrefix+fn)
	}
	return out
}

// A MARK IS HELD BY WHAT THE BUILD THAT READS IT KNOWS TOO: its writer may have been an older
// one, which did not yet know the code to be exposed.
func TestAWedgeIsHeldByTheBuildThatReadsIt(t *testing.T) {
	t.Parallel()
	exposed := Frame{Function: "internal/tools.(*Surface).Call", File: "internal/tools/x.go", Line: 4}
	own := Frame{Function: "internal/a.f", File: "internal/a/x.go", Line: 4}
	for name, c := range map[string]struct {
		mark wedgeMark
		held bool
	}{
		"held as written":         {wedgeMark{Duty: WedgedSeats, Frames: []Frame{own}, Held: true}, true},
		"exposed to its reader":   {wedgeMark{Duty: WedgedSeats, Frames: []Frame{own, exposed}}, true},
		"exposed to neither":      {wedgeMark{Duty: WedgedSeats, Frames: []Frame{own}}, false},
		"without a place, unheld": {wedgeMark{Duty: WedgedSeats}, false},
	} {
		if got := wedgeSignal(c.mark).Held; got != c.held {
			t.Errorf("%s: held = %v, want %v", name, got, c.held)
		}
	}
}

// A WEDGE IS HANDED OVER ONCE, on every build, and holds no argument, path or other
// goroutine's stack. Not parallel: a start arms the process's crash output.
func TestAWedgeIsHandedOverOnce(t *testing.T) {
	disarmed(t)
	dir := t.TempDir()
	n, err := OpenNextStart(dir, Origin{Build: Build{Version: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Wedged(WedgedSeats, []byte(hungHeartbeat)); err != nil {
		t.Fatal(err)
	}
	raw, err := n.taken(wedgeFile)
	if err != nil || strings.Contains(string(raw), "acme") || strings.Contains(string(raw), "0x") ||
		strings.Contains(string(raw), "sweepLoop") {
		t.Errorf("the mark holds more than its place: %s, %v", raw, err)
	}
	if err := n.Wedged(WedgedSeats, []byte(hungHeartbeat)); err != nil {
		t.Fatal(err)
	}
	next, err := OpenNextStart(dir, Origin{Build: Build{Version: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	want := wedgeSignal(wedgeOf(WedgedSeats, []byte(hungHeartbeat)))
	if left, err := next.Left(); err != nil || len(left) != 1 || !reflect.DeepEqual(left[0], want) {
		t.Errorf("handed over %+v, %v; want %+v", left, err, want)
	}
	if again, err := next.Left(); err != nil || len(again) != 0 {
		t.Errorf("handed over again: %+v, %v", again, err)
	}
	var none *NextStart
	if err := none.Wedged(WedgedSeats, nil); err != nil {
		t.Errorf("a node that keeps nothing: %v", err)
	}
}

// A MARK SOMEBODY CHANGED IS NO REPORT: every value is held to its shape again as it is read.
//
// Mutation: drop any one check of [wedgeIn], and its case goes red.
func TestAChangedWedgeMarkIsNoReport(t *testing.T) {
	t.Parallel()
	frame := `{"function":"internal/a.f","file":"internal/a/x.go","line":4}`
	for name, c := range map[string]struct {
		raw  string
		read bool
	}{
		"as it was written":       {`{"duty":"seats","frames":[` + frame + `]}`, true},
		"without a place":         {`{"duty":"stop"}`, true},
		"half a file":             {`{"duty":"seats","fra`, false},
		"a duty of another name":  {`{"duty":"acme payroll"}`, false},
		"a function with words":   {`{"duty":"seats","frames":[{"function":"acme payroll","file":"internal/a/x.go","line":4}]}`, false},
		"a file of another place": {`{"duty":"seats","frames":[{"function":"internal/a.f","file":"/srv/acme/x.go","line":4}]}`, false},
		"a line past any file's":  {`{"duty":"seats","frames":[{"function":"internal/a.f","file":"internal/a/x.go","line":99999999}]}`, false},
		"more frames than any":    {`{"duty":"seats","frames":[` + strings.Repeat(frame+",", maxFrames) + frame + `]}`, false},
	} {
		if _, ok := wedgeIn([]byte(c.raw)); ok != c.read {
			t.Errorf("%s: read = %v, want %v", name, ok, c.read)
		}
	}
}

// A HEARTBEAT AND A STOP THAT HANG IN ONE FUNCTION ARE TWO DEFECTS, each with its own record.
//
// Mutation: leave the duty out of the class's identity.
func TestADutyIsPartOfWhatHung(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	entry, _ := entryOf(ClassProcessWedged)
	for _, duty := range wedgedDuties {
		stacks := goroutine(modulePrefix+"internal/store.(*DB).Close", dutyFunctions[duty][0])
		r.report.Observe(context.Background(), wedgeSignal(wedgeOf(duty, []byte(stacks))))
	}
	const component, site = Component("internal/store"), Site("internal/store.(*DB).Close")
	for _, duty := range wedgedDuties {
		rec := r.settled(FingerprintOf(entry.ID, component, site, string(FactDuty)+"="+string(duty)))
		if rec.Status != coord.IssueReportFiled {
			t.Errorf("%s: record %+v, want its own report", duty, rec)
		}
	}
}

// A WEDGE IS A DEFECT WHATEVER ALARM STANDS: at the first revision no alarm was read yet, so
// one that waited for them would always be lost.
func TestAWedgeIsNeverShadowed(t *testing.T) {
	t.Parallel()
	if s := wedgeSignal(wedgeOf(WedgedStop, nil)); s.Shadowed || s.HandBack {
		t.Errorf("a wedge can be shadowed: %+v", s)
	}
}
