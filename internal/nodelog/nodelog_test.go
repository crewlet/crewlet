package nodelog

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
)

// began is when the logs of these cases begin.
var began = time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)

// after is so long after that.
func after(d time.Duration) time.Time { return began.Add(d) }

// said is one line that a case's node logged.
type said struct {
	at        time.Time
	level     slog.Level
	component string
	name      string
	attrs     []any
}

// logOf is the log of a node that logged lines, in the order they were written, with whatever else a case puts
// into the file by raw.
func logOf(t *testing.T, lines ...said) *Log {
	t.Helper()
	l := Open(filepath.Join(t.TempDir(), "crewlet.db"), io.Discard)
	t.Cleanup(func() { _ = l.Close() })
	h := slog.NewJSONHandler(l, nil)
	for _, line := range lines {
		r := slog.NewRecord(line.at, line.level, line.name, 0)
		r.Add("component", line.component)
		r.Add(line.attrs...)
		if err := h.Handle(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func reads(t *testing.T, l *Log, q Query) Answer {
	t.Helper()
	out, err := l.Read(t.Context(), q)
	if err != nil {
		t.Fatalf("asked %+v: %v", q, err)
	}
	return out
}

// told is an answer's lines, each as its minute, its name and what it says.
func told(a Answer) (out []string) {
	for _, l := range a.Lines {
		says := logging.Said{Error: l.Error, Detail: l.Detail, Rest: l.Said}
		out = append(out, strings.TrimSpace(l.At.Format("15:04 ")+l.Name+" "+says.String()))
	}
	return out
}

// counted is an answer's names, each as its level, its name and how many there are.
func counted(a Answer) (out []string) {
	for _, n := range a.Names {
		out = append(out, fmt.Sprintf("%s %s.%s %d", n.Level, n.Component, n.Name, n.Lines))
	}
	return out
}

// AN ANSWER HOLDS WHAT WAS ASKED FOR AND NOTHING ELSE: the lines from where the window begins up to where it ends, at
// the level and above, that hold every word as its reader sees them, the newest first; and how many of each name
// there are, the worst first. How far back the log goes it says whatever was asked. Whoever asks for the sentences
// alone isn't told whose they are, by a search neither.
//
// Mutations: take the line at the window's end, or leave out the one at its beginning; take a line below the level;
// ask for one word of several; match a word against what the file holds, or in its own case alone; count what doesn't
// match; give the rest of a line to who asks for its sentences; find words there for them.
func TestAQuestionIsAnsweredWithItsOwnLines(t *testing.T) {
	t.Parallel()
	l := logOf(t,
		said{began, slog.LevelInfo, "engine", "engine_starting", []any{"node", "node-a"}},
		said{after(10 * time.Minute), slog.LevelWarn, "queue", "broker_slow", nil},
		said{after(20 * time.Minute), slog.LevelError, "seat", "turn_failed", []any{"seat", "eng.alice", "error", "No route"}},
		said{after(21 * time.Minute), slog.LevelError, "seat", "turn_failed", []any{"seat", "eng.bob"}},
		said{after(30 * time.Minute), slog.LevelInfo, "seat", "turn_ended", []any{"seat", "eng.alice"}},
	)
	const alice, bob = `09:20 turn_failed seat=eng.alice error="No route"`, "09:21 turn_failed seat=eng.bob"
	all := Query{Since: began, Until: after(time.Hour)}
	for name, tc := range map[string]struct {
		ask   func(q *Query)
		lines []string
		names []string
	}{
		"all of it": {func(*Query) {},
			[]string{"09:30 turn_ended seat=eng.alice", bob, alice, "09:10 broker_slow", "09:00 engine_starting node=node-a"},
			[]string{"error seat.turn_failed 2", "warn queue.broker_slow 1", "info engine.engine_starting 1", "info seat.turn_ended 1"}},
		"a window": {func(q *Query) { q.Since, q.Until = after(10*time.Minute), after(21*time.Minute) },
			[]string{alice, "09:10 broker_slow"}, []string{"error seat.turn_failed 1", "warn queue.broker_slow 1"}},
		"warnings and worse": {func(q *Query) { q.Level = logging.LevelWarn },
			[]string{bob, alice, "09:10 broker_slow"}, []string{"error seat.turn_failed 2", "warn queue.broker_slow 1"}},
		"words of one seat": {func(q *Query) { q.Words = "  ALICE seat Turn" },
			[]string{"09:30 turn_ended seat=eng.alice", alice}, []string{"error seat.turn_failed 1", "info seat.turn_ended 1"}},
		"words as they were printed": {func(q *Query) { q.Words = `error="No route"` },
			[]string{alice}, []string{"error seat.turn_failed 1"}},
		"words of what it failed with": {func(q *Query) { q.Words = "no ROUTE" },
			[]string{alice}, []string{"error seat.turn_failed 1"}},
		"words that no line holds": {func(q *Query) { q.Words = "eng.carol" }, nil, nil},
		"the sentences alone": {func(q *Query) { q.Level, q.Sentences = logging.LevelError, true },
			[]string{"09:21 turn_failed", `09:20 turn_failed error="No route"`}, []string{"error seat.turn_failed 2"}},
		"words of a sentence alone": {func(q *Query) { q.Words, q.Sentences = "turn_failed route", true },
			[]string{`09:20 turn_failed error="No route"`}, []string{"error seat.turn_failed 1"}},
		"whose the sentences are": {func(q *Query) { q.Words, q.Sentences = "eng.alice", true }, nil, nil},
		"a window after them all": {func(q *Query) { q.Since = after(31 * time.Minute) }, nil, nil},
	} {
		q := all
		tc.ask(&q)
		got := reads(t, l, q)
		if !slices.Equal(told(got), tc.lines) || !slices.Equal(counted(got), tc.names) || got.Total != len(tc.lines) ||
			got.NamesTotal != len(tc.names) || !got.Next.IsZero() {
			t.Errorf("%s: %d lines of %d names, on from %v\n%q\n%q, want\n%q\n%q", name, got.Total, got.NamesTotal, got.Next,
				told(got), counted(got), tc.lines, tc.names)
		}
		if !got.Since.Equal(q.Since) || !got.Until.Equal(q.Until) || !got.KeptSince.Equal(began) || got.Lines == nil || got.Names == nil {
			t.Errorf("%s: answered of %v to %v, with lines kept since %v", name, got.Since, got.Until, got.KeptSince)
		}
	}

	both := reads(t, l, all).Names[0]
	if !both.First.Equal(after(20*time.Minute)) || !both.Last.Equal(after(21*time.Minute)) {
		t.Errorf("a name's lines are said to be from %v to %v", both.First, both.Last)
	}
	if empty := reads(t, logOf(t), all); !empty.KeptSince.IsZero() || empty.Lines == nil || empty.Total != 0 {
		t.Errorf("a log that holds nothing answers %+v", empty)
	}
}

// WHO ASKS NOTHING IN PARTICULAR IS TOLD OF THE LAST HOUR, by the node's clock.
//
// Mutations: begin with the log itself; answer with every line there is.
func TestWithNoWindowTheLastHourIsAnswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		lines := []said{{at: now.Add(-Window - time.Second), name: "too_old"}}
		for i := range DefaultLines + 5 {
			lines = append(lines, said{at: now.Add(-Window + time.Duration(i)*time.Second), name: "a_line", attrs: []any{"n", i}})
		}
		got := reads(t, logOf(t, lines...), Query{})
		if !got.Until.Equal(now) || !got.Since.Equal(now.Add(-Window)) || got.Total != DefaultLines+5 || len(got.Lines) != DefaultLines ||
			got.Lines[0].Said != fmt.Sprintf("n=%d", DefaultLines+4) {
			t.Errorf("answered %d of %d lines from %v to %v", len(got.Lines), got.Total, got.Since, got.Until)
		}
	})
}

// GOING ON FROM A PAGE GIVES EVERY LINE ONCE, however many share an instant and in whatever order they were written:
// where the next begins is a time, and a page cut within one would lose the rest of it or say some twice.
//
// Mutations: cut a page at its number of lines; have the last instant given in the next page too; have a page that one
// instant fills be the last; have a line's place be where it was written.
func TestGoingOnFromAPageGivesEveryLineOnce(t *testing.T) {
	t.Parallel()
	rnd := rand.New(rand.NewPCG(1, 2))
	var lines []said
	var want []string
	for i := range 400 {
		at := after(time.Duration(rnd.IntN(4)+i/4) * time.Second) // Four in each second, or near it.
		lines = append(lines, said{at: at, name: "a_line", attrs: []any{"n", i}})
		want = append(want, fmt.Sprintf("n=%d", i))
	}
	l := logOf(t, lines...)
	for _, limit := range []int{1, 3, 7, 100} {
		var got []string
		q := Query{Since: began, Until: after(time.Hour), Limit: limit}
		for pages := 0; ; pages++ {
			page := reads(t, l, q)
			instants := map[time.Time]bool{}
			for _, line := range page.Lines {
				got = append(got, line.Said)
				instants[line.At] = true
			}
			if !slices.IsSortedFunc(page.Lines, func(a, b Line) int { return b.At.Compare(a.At) }) { //fixedwait:stated the lines' own times
				t.Fatalf("a page of %d isn't in the order of its times", limit)
			}
			if len(page.Lines) == 0 || len(page.Lines) > limit && len(instants) > 1 || pages > len(lines) {
				t.Fatalf("page %d of %d holds %d lines of %d instants", pages, limit, len(page.Lines), len(instants))
			}
			if page.Next.IsZero() {
				break
			}
			q.Until = page.Next
		}
		slices.SortFunc(got, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) })
		if !slices.Equal(got, want) {
			t.Errorf("%d at a time, the lines given are %d, want each of the %d once", limit, len(got), len(want))
		}
	}
}

// A READ ENDS WHERE ITS WINDOW BEGINS, but for the lines that two goroutines wrote in the other order: a day of
// lines is not gone through for the last minute of them.
//
// Mutations: go on to the beginning of the log; stop at the first line that is older than the window.
func TestAReadGoesNoFurtherBackThanItsWindow(t *testing.T) {
	t.Parallel()
	f := newFinding(Query{Since: began, Until: after(time.Hour)}.at(began))
	for at, goesOn := range map[time.Duration]bool{0: true, -time.Second: true, -outOfOrder: true, -outOfOrder - time.Nanosecond: false} {
		raw := fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"a_line","component":"engine"}`, after(at).Format(time.RFC3339Nano))
		if got := f.line([]byte(raw)); got != goesOn {
			t.Errorf("at a line of %v beside the window's beginning, it goes on: %t", at, got)
		}
	}
	if f.total != 1 {
		t.Errorf("%d lines are in the window, want the one at its beginning", f.total)
	}
}

// WHAT A FAILURE LEFT IN THE FILE ISN'T THE END OF IT: half a line, from a full disk or a crash, is passed over, and
// those around it are answered.
//
// Mutation: end at a line that can't be read; fail.
func TestHalfALineIsPassedOver(t *testing.T) {
	t.Parallel()
	l := logOf(t, said{at: began, name: "before"})
	for _, raw := range []string{"\x00\x00\x00\n", `{"time":"2026-04-01T09:00:01Z","level":"INFO","msg":"ha` + "\n", "\n"} {
		if _, err := l.Write([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	h := slog.NewJSONHandler(l, nil)
	if err := h.Handle(t.Context(), slog.NewRecord(after(time.Minute), slog.LevelInfo, "afterwards", 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write([]byte(`{"time":"2026-04-01T09:0`)); err != nil { // Being written, or never to be.
		t.Fatal(err)
	}
	if got := told(reads(t, l, Query{Since: began, Until: after(time.Hour)})); !slices.Equal(got, []string{"09:01 afterwards", "09:00 before"}) {
		t.Errorf("around half a line are %q", got)
	}
}

// AN ANSWER IS BOUNDED IN BYTES AS WELL: it crosses from node to node as one message, and one line can hold a stack.
// What is left out is on the next page.
//
// Mutations: bound the lines alone; leave one line at any length; end without saying where to go on.
func TestAnAnswerIsBoundedInBytes(t *testing.T) {
	t.Parallel()
	const n = 40
	long := strings.Repeat("x", 100<<10)
	var lines []said
	for i := range n {
		lines = append(lines, said{at: after(time.Duration(i) * time.Second), name: "a_stack",
			attrs: []any{"n", i, "stack", long, "error", long, "detail", long}})
	}
	l := logOf(t, lines...)
	q, given := Query{Since: began, Until: after(time.Hour), Limit: n}, 0
	for {
		page := reads(t, l, q)
		size := 0
		for _, line := range page.Lines {
			if max(len(line.Said), len(line.Error), len(line.Detail)) > maxSaidBytes || line.Error == "" || line.Detail == "" ||
				!strings.HasPrefix(line.Said, fmt.Sprintf("n=%d ", n-1-given)) {
				t.Fatalf("line %d says %d, %d and %d bytes: %.20q", given, len(line.Said), len(line.Error), len(line.Detail), line.Said)
			}
			size, given = size+len(line.Said)+len(line.Error)+len(line.Detail), given+1
		}
		if size > maxAnswerBytes || page.Total != n-given+len(page.Lines) {
			t.Errorf("a page says %d bytes of %d lines", size, page.Total)
		}
		if page.Next.IsZero() {
			break
		}
		q.Until = page.Next
	}
	if given != n {
		t.Errorf("%d lines were given of %d", given, n)
	}
}

// EVERY LINE OF A FILE IS READ, THE LAST FIRST, wherever a block of it ends and however long one is.
//
// Mutations: drop what a block begins with; put it before the rest of its line; read one block.
func TestEveryLineOfAFileIsReadFromItsEnd(t *testing.T) {
	t.Parallel()
	rnd := rand.New(rand.NewPCG(3, 4))
	var file bytes.Buffer
	var want []string
	for i := range 3000 {
		size := rnd.IntN(700)
		if i%1000 == 500 {
			size = 2*block + rnd.IntN(block) // Longer than any one read.
		}
		line := fmt.Sprintf("%d %s", i, strings.Repeat(string(rune('a'+i%26)), size))
		file.WriteString(line + "\n")
		want = append(want, line)
	}
	file.WriteString("\n\nno end")
	want = append(want, "no end")
	slices.Reverse(want)

	for name, stop := range map[string]int{"all of it": len(want) + 1, "until enough": 1700, "the last": 1} {
		var got []string
		more, err := backward(t.Context(), bytes.NewReader(file.Bytes()), int64(file.Len()), func(raw []byte) bool {
			got = append(got, string(raw))
			return len(got) < stop
		})
		if err != nil || more != (stop > len(want)) || !slices.Equal(got, want[:min(stop, len(want))]) {
			t.Errorf("%s: %d lines of %d, more: %t (%v)", name, len(got), len(want), more, err)
		}
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if _, err := backward(ended, bytes.NewReader(file.Bytes()), int64(file.Len()), func([]byte) bool { return true }); !errors.Is(err, context.Canceled) {
		t.Errorf("a read that nobody waits for any more goes on: %v", err)
	}
}

// A NODE WITH NO DISK KEEPS NO LOG, and says that rather than that nothing happened.
//
// Mutation: answer with no lines; keep a file named after no store.
func TestANodeWithItsStoreInMemoryKeepsNoLog(t *testing.T) {
	t.Parallel()
	for _, store := range []string{"", ":memory:", ":memory:?cache=shared"} {
		l := Open(store, io.Discard)
		if l != nil {
			t.Errorf("a store at %q has a log beside it", store)
		}
		if _, err := l.Read(t.Context(), Query{}); !errors.Is(err, ErrNotKept) {
			t.Errorf("asked of a store at %q: %v", store, err)
		}
	}
}

// Mutation: answer what can't be asked with no lines, which says that nothing was logged.
func TestAQuestionNoLogAnswersIsRefused(t *testing.T) {
	t.Parallel()
	l := logOf(t)
	for name, q := range map[string]Query{
		"debug":              {Level: logging.LevelDebug},
		"no level":           {Level: "loud"},
		"less than no line":  {Limit: -1},
		"too many":           {Limit: MaxLines + 1},
		"it ends as begun":   {Since: began, Until: began},
		"it ends beforehand": {Since: after(time.Second), Until: began},
	} {
		if says, err := l.Read(t.Context(), q); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: answered %+v (%v)", name, says, err)
		}
	}
}

// ONE READ AT A TIME, and who waits for another's is gone with their own patience.
//
// Mutation: read beside another; wait for ever.
func TestAReadWaitsForTheOneBefore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := logOf(t)
		l.reading <- struct{}{} // Another's.
		asked, gone := context.WithCancel(t.Context())
		answered := make(chan error)
		go func() {
			_, err := l.Read(asked, Query{})
			answered <- err
		}()
		synctest.Wait()
		select {
		case err := <-answered:
			t.Fatalf("a read beside another is answered: %v", err)
		default:
		}
		gone()
		if err := <-answered; !errors.Is(err, context.Canceled) {
			t.Errorf("a read that nobody waits for any more: %v", err)
		}
		<-l.reading
		for range 2 {
			reads(t, l, Query{})
		}
	})
}

// WHAT A PROCESS LOGGED IS THERE FOR THE NEXT ONE of the same node, which is asked what the last one ended with.
//
// Mutations: begin the file anew; read lines in another shape than the one they are kept in.
func TestTheNextProcessAnswersWithTheLastOnesLines(t *testing.T) {
	store := filepath.Join(t.TempDir(), "crewlet.db")
	logging.Configure(slog.LevelError, logging.FormatText, io.Discard)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, io.Discard) })
	for _, says := range []func(log *slog.Logger){
		func(log *slog.Logger) {
			log.Error("run_failed", "error", errors.New("the disk is full"), "after", time.Minute)
		},
		func(log *slog.Logger) { log.Info("engine_starting") },
	} {
		l := Open(store, io.Discard)
		logging.SetKept(l)
		says(logging.Get("cli"))
		logging.SetKept(nil)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	l := Open(store, io.Discard)
	t.Cleanup(func() { _ = l.Close() })
	got := reads(t, l, Query{})
	want := []Line{{Level: logging.LevelInfo, Component: "cli", Name: "engine_starting"},
		{Level: logging.LevelError, Component: "cli", Name: "run_failed", Error: "the disk is full", Said: "after=1m0s"}}
	for i := range got.Lines {
		got.Lines[i].At = time.Time{}
	}
	if !slices.Equal(got.Lines, want) {
		t.Errorf("the next process answers %+v, want %+v", got.Lines, want)
	}
}
