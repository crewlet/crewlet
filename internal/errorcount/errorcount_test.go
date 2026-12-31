package errorcount

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// began is when the cases' node starts counting.
var began = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)

// on is a counter on a clock the case moves, and what logs one line on it.
func on(t *testing.T) (c *Counter, at func(time.Duration), logs func(event, component, text string)) {
	t.Helper()
	now := began
	c = New(func() time.Time { return now })
	return c, func(since time.Duration) { now = began.Add(since) },
		func(event, component, text string) {
			c.Observe(logging.ErrorLine{At: now, Component: component, Event: event, Text: text})
		}
}

// A NAME IS COUNTED OVER THE LAST HOUR, each minute's lines leaving it as that minute
// does, so what stopped is forgotten and what goes on is not: a count that emptied all at
// once would call a fault over that had only passed the hour. It began when the first line
// came that no hour of quiet lies behind, and its words are the newest line's.
//
// Mutation: never empty a minute, empty the whole hour at once, keep the first line's
// words, or keep when it began across an hour of quiet.
func TestANameIsCountedOverTheLastHour(t *testing.T) {
	t.Parallel()
	c, at, logs := on(t)
	logs("code_repos_not_applied", "gitlet", "timeout")
	logs("code_repos_not_applied", "gitlet", "timeout")
	at(30 * time.Minute)
	logs("code_repos_not_applied", "gitlet", "no space left")
	logs("schedule_claim_failed", "schedule", "timeout")
	last := began.Add(30 * time.Minute)
	repos := Count{Name: "code_repos_not_applied", Component: "gitlet", Lines: 3, Since: began, Last: last,
		Text: "no space left"}
	claim := Count{Name: "schedule_claim_failed", Component: "schedule", Lines: 1, Since: last, Last: last, Text: "timeout"}

	for _, step := range []struct {
		at   time.Duration
		want []Count
	}{
		{30 * time.Minute, []Count{repos, claim}},
		{59*time.Minute + 59*time.Second, []Count{repos, claim}},
		{Within, []Count{with(repos, 1), claim}},
		{89 * time.Minute, []Count{with(repos, 1), claim}},
		{90 * time.Minute, nil},
	} {
		at(step.at)
		if got := c.Counts(); !reflect.DeepEqual(got, step.want) {
			t.Errorf("%s after it began: %+v, want %+v", step.at, got, step.want)
		}
	}

	// Nobody asks for the count between these two, so the first is still there to go on from.
	logs("code_repos_not_applied", "gitlet", "timeout")
	at(5 * time.Hour)
	logs("code_repos_not_applied", "gitlet", "read-only")
	again := began.Add(5 * time.Hour)
	want := []Count{{Name: "code_repos_not_applied", Component: "gitlet", Lines: 1, Since: again, Last: again,
		Text: "read-only"}}
	if got := c.Counts(); !reflect.DeepEqual(got, want) {
		t.Errorf("after hours of quiet: %+v, want it begun again: %+v", got, want)
	}
}

func with(c Count, lines int) Count {
	c.Lines = lines
	return c
}

// A NAME KEEPS COMING BACK UNTIL AN HOUR PASSES WITHOUT IT, once it came five times within
// one. A duty that fails every twelve minutes is five lines in one hour and four in the
// next, so judged by the hour alone it would be a finding that opens and closes all day.
//
// Mutation: judge it by the lines of the last hour, keep it on the word of an hour long
// past, or take five over any span for five within an hour.
func TestANameKeepsComingBackUntilAnHourWithoutIt(t *testing.T) {
	t.Parallel()
	const event = "code_repos_not_applied"
	c, at, logs := on(t)
	recurring := func() bool {
		counts := c.Counts()
		return len(counts) == 1 && counts[0].Recurring
	}
	for i := range 2 * Often {
		at(time.Duration(i) * 16 * time.Minute)
		if logs(event, "gitlet", ""); recurring() {
			t.Fatalf("%d lines sixteen minutes apart are taken for a name that keeps coming back", i+1)
		}
	}
	at(10 * time.Hour)
	for i := range Often {
		if recurring() {
			t.Fatalf("%d lines within the hour are taken for a name that keeps coming back", i)
		}
		logs(event, "gitlet", "")
	}
	for _, since := range []time.Duration{0, 59 * time.Minute} {
		if at(10*time.Hour + since); !recurring() {
			t.Errorf("%v after its fifth line within an hour it no longer keeps coming back", since)
		}
	}
	logs(event, "gitlet", "")
	if at(11*time.Hour + 30*time.Minute); !recurring() || c.Counts()[0].Lines != 1 {
		t.Errorf("one more within the hour, and it counts %+v", c.Counts())
	}
	if logs(event, "gitlet", ""); !recurring() {
		t.Errorf("its second line of the hour, and it counts %+v", c.Counts())
	}
	at(12*time.Hour + 30*time.Minute)
	if logs(event, "gitlet", ""); recurring() {
		t.Error("an hour passed without it, and its next line finds it coming back")
	}
}

// A CLOCK THAT READS EARLIER THAN IT DID COSTS NO LINE, and brings nothing down: a line is
// counted on the goroutine that logs it. It counts in the minute already reached, and
// leaves the hour with that minute's others.
//
// Mutation: go by the clock's reading as it stands, or by the count's beginning where the
// reading is before it.
func TestAClockThatGoesBackCostsNoLine(t *testing.T) {
	t.Parallel()
	c, at, logs := on(t)
	for _, since := range []time.Duration{10 * time.Minute, 5 * time.Minute, -26*365*24*time.Hour - 13*time.Minute} {
		at(since)
		logs("code_repos_not_applied", "gitlet", "")
	}
	for _, step := range []struct {
		at    time.Duration
		lines int
	}{{69 * time.Minute, 3}, {70 * time.Minute, 0}} {
		at(step.at)
		lines := 0
		for _, n := range c.Counts() {
			lines += n.Lines
		}
		if lines != step.lines {
			t.Errorf("%s after it began, %d lines are counted, want %d", step.at, lines, step.lines)
		}
	}
}

// WHAT KEEPS COMING BACK IS FIRST, IN THE ORDER IT BEGAN, and the rest by how often it
// came. A node says only so many of its errors (coord.MaxNodeErrors), and one broken thing
// sets off many names at once: by how often each came, the ones it says would change with
// every minute of one outage, each change closing a finding and opening another.
//
// Mutation: order them all by how often they came, or let one that came four times stand
// among those that keep coming back.
func TestWhatKeepsComingBackIsFirst(t *testing.T) {
	t.Parallel()
	c, at, logs := on(t)
	came := func(event string, times int) {
		for range times {
			logs(event, "any", "")
		}
	}
	came("four_times", Often-1)
	at(time.Minute)
	came("began_first", Often)
	at(2 * time.Minute)
	came("began_later_and_louder", 4*Often)
	came("once", 1)
	var got []string
	for _, n := range c.Counts() {
		got = append(got, n.Name)
	}
	if want := []string{"began_first", "began_later_and_louder", "four_times", "once"}; !slices.Equal(got, want) {
		t.Errorf("in the order %v, want %v", got, want)
	}
}

// ONE CAUSE IS FOUND ONCE: a name an integration's finding or an alarm already tells of, a
// turn that failed, and a failure the engine recognises as its own defect, are not counted
// as well. Nor is a sentence a library logs, which is no name to count by, nor more names
// than the engine has, which are somebody's data in the place of one. The words of a line
// that is counted are held to a bound: they can quote a body of any length.
//
// Mutation: count every line, drop the bound on names, or keep a line's words whole.
func TestWhatIsToldAnotherWayIsNotCounted(t *testing.T) {
	t.Parallel()
	c, _, logs := on(t)
	for _, event := range []string{"webhook_no_secret_configured", "mcp_server_failed", "turn_abandoned", "dead_lettered",
		"tool_panicked", "code_hook_panic", "http: TLS handshake error from 192.0.2.7", "", strings.Repeat("a", 65)} {
		logs(event, "any", "")
	}
	if got := c.Counts(); len(got) != 0 {
		t.Errorf("counted %+v, want none of them", got)
	}
	for i := range maxNames + 5 {
		logs("seat_"+strconv.Itoa(i), "seat", strings.Repeat("a", 2*maxTextBytes))
	}
	got := c.Counts()
	if len(got) != maxNames {
		t.Fatalf("counted %d names, want at most %d", len(got), maxNames)
	}
	if len(got[0].Text) != maxTextBytes {
		t.Errorf("a line's words are kept as %d bytes, want at most %d", len(got[0].Text), maxTextBytes)
	}
}

// EVERY NAME LEFT OUT IS ONE THE ENGINE LOGS AT ERROR. A line somebody renames is no longer
// told of by its old name, so its table row says nothing and the new name is counted: a
// vendor's outage would then be found as Crewlet's own fault.
//
// Mutation: misspell one name in any table.
func TestEveryNameLeftOutIsLogged(t *testing.T) {
	t.Parallel()
	missing := map[string]bool{}
	for _, table := range []map[string]bool{outside, failedTurn, defects} {
		for event := range table {
			if missing[event] {
				t.Errorf("%s is left out for two reasons", event)
			}
			missing[event] = true
		}
	}
	root := sourcetree.Root(t)
	for _, dir := range []string{"internal", "cmd"} {
		err := sourcetree.Walk(filepath.Join(root, dir), func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") ||
				strings.HasSuffix(filepath.Dir(file), "errorcount") {
				return err
			}
			src, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(slices.Collect(maps.Keys(missing)), func(event string) bool {
				return bytes.Contains(src, []byte(strconv.Quote(event)))
			}) {
				for _, event := range errorLines(t, file, src) {
					delete(missing, event)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	for _, event := range slices.Sorted(maps.Keys(missing)) {
		t.Errorf("%s is left out of the count and no line at error is named that", event)
	}
}

// errorLines is the name of every line src logs at error.
func errorLines(t *testing.T, file string, src []byte) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var out []string
	ast.Inspect(parsed, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		method, ok := call.Fun.(*ast.SelectorExpr)
		at := map[string]int{"Error": 0, "ErrorContext": 1}
		if i, logs := at[methodName(method)]; ok && logs && len(call.Args) > i {
			if lit, ok := call.Args[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if event, err := strconv.Unquote(lit.Value); err == nil {
					out = append(out, event)
				}
			}
		}
		return true
	})
	return out
}

func methodName(s *ast.SelectorExpr) string {
	if s == nil {
		return ""
	}
	return s.Sel.Name
}
