package main

import (
	"bufio"
	"encoding/json"
	"strings"
	"testing"
)

// said is one record of a package's stream: a line of output filed under a
// test, or, with an action, that test's (or, with no test, the package's) own.
type said struct{ action, test, line string }

// rendered reads a stream of one package's records and answers what the gate
// printed of it.
func rendered(t *testing.T, records ...said) (report, string) {
	t.Helper()
	var stream strings.Builder
	for _, rec := range records {
		e := map[string]string{"Action": "output", "Package": "github.com/crewlet/crewlet/internal/x"}
		if rec.action != "" {
			e["Action"] = rec.action
		}
		if rec.test != "" {
			e["Test"] = rec.test
		}
		if rec.line != "" {
			e["Output"] = rec.line + "\n"
		}
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		stream.Write(append(b, '\n'))
	}
	var out strings.Builder
	r := read(bufio.NewScanner(strings.NewReader(stream.String())), &out)
	return r, out.String()
}

// once fails unless text holds want exactly once, and answers where.
func once(t *testing.T, text, want string) int {
	t.Helper()
	if n := strings.Count(text, want); n != 1 {
		t.Fatalf("%d times, want once:\n%s\nin:\n%s", n, want, text)
	}
	return strings.Index(text, want)
}

// A RACE REPORT IS PRINTED WHOLE, ONCE AND BEFORE THE TESTS IT FAILS, WHOEVER
// IT IS FILED UNDER. The stream is the shape a run on main left, sixty tests
// failed and no report: the report's lines under a test that had passed, an
// indented one under that test's parent, and the rest under the test a `===`
// switched to in the middle of it.
//
// Mutation: hold a report's lines in the buffer of the test each is filed
// under, and what fell under a passing one is gone.
func TestARaceReportIsPrintedWholeWhoeverItIsFiledUnder(t *testing.T) {
	t.Parallel()
	r, out := rendered(t,
		said{action: "run", test: "TestDone"},
		said{action: "run", test: "TestDone/a_case"},
		said{action: "run", test: "TestOther"},
		said{test: "TestDone/a_case", line: "noise from a passing test"},
		said{test: "TestOther", line: "    other_test.go:7: said before"},
		said{test: "TestDone/a_case", line: "    --- PASS: TestDone/a_case (0.01s)"},
		said{test: "TestDone/a_case", line: raceFence},
		said{test: "TestDone/a_case", line: raceWarning},
		said{test: "TestDone/a_case", line: "Write at 0x00c000120018 by goroutine 41:"},
		said{test: "TestDone/a_case", line: "  internal/x.(*Box).stop()"},
		said{test: "TestDone", line: "      /src/box.go:12 +0x44"},
		said{action: "pass", test: "TestDone/a_case"},
		said{test: "TestOther", line: "=== CONT  TestOther"},
		said{test: "TestOther", line: ""},
		said{test: "TestOther", line: "Previous read at 0x00c000120018 by goroutine 40:"},
		said{test: "TestOther", line: raceFence},
		said{test: "TestOther", line: "    testing.go:1867: race detected during execution of test"},
		said{test: "TestOther", line: "--- FAIL: TestOther (0.02s)"},
		said{action: "fail", test: "TestOther"},
		said{action: "pass", test: "TestDone"},
		said{line: "FAIL"},
		said{action: "fail"},
	)
	at := once(t, out, strings.Join([]string{raceFence, raceWarning,
		"Write at 0x00c000120018 by goroutine 41:", "  internal/x.(*Box).stop()", "      /src/box.go:12 +0x44",
		"Previous read at 0x00c000120018 by goroutine 40:", raceFence, ""}, "\n"))
	once(t, out, raceWarning)
	for _, own := range []string{"other_test.go:7: said before", "=== CONT  TestOther",
		"    testing.go:1867: race detected during execution of test", "--- FAIL: TestOther"} {
		if once(t, out, own) < at {
			t.Errorf("%q is printed before the race that failed its test:\n%s", own, out)
		}
	}
	if strings.Contains(out, "noise from a passing test") {
		t.Errorf("a passing test's own output came back with the report:\n%s", out)
	}
	if r.races != 1 {
		t.Errorf("races = %d, want the one reported", r.races)
	}
	if _, verdict := Verdict(r, nil, false); !strings.Contains(verdict, "1 data race(s)") {
		t.Errorf("the verdict does not say a race was reported: %s", verdict)
	}
}

// A REPORT FILED UNDER A TEST THAT FAILS IS PRINTED ONCE TOO, above what that
// test says itself.
//
// Mutation: keep a report's lines, or the fence that opens it, in the buffers
// as well, and the failing test prints them again.
func TestARaceReportUnderAFailingTestIsPrintedOnce(t *testing.T) {
	t.Parallel()
	_, out := rendered(t,
		said{action: "run", test: "TestRaces"},
		said{test: "TestRaces", line: "    races_test.go:3: said before"},
		said{test: "TestRaces", line: raceFence},
		said{test: "TestRaces", line: raceWarning},
		said{test: "TestRaces", line: "Read at 0x01 by goroutine 1:"},
		said{test: "TestRaces", line: raceFence},
		said{test: "TestRaces", line: "    testing.go:1867: race detected during execution of test"},
		said{action: "fail", test: "TestRaces"},
		said{action: "fail"},
	)
	at := once(t, out, strings.Join([]string{raceFence, raceWarning, "Read at 0x01 by goroutine 1:", raceFence, ""}, "\n"))
	once(t, out, "Read at 0x01")
	if n := strings.Count(out, raceFence); n != 2 {
		t.Errorf("%d fences, want the report's two:\n%s", n, out)
	}
	if once(t, out, "races_test.go:3: said before") < at {
		t.Errorf("the failing test is printed before the race:\n%s", out)
	}
}

// EACH RACE IS A REPORT OF ITS OWN, and one the binary died in the middle of
// is printed as far as it got, with or without the package's own record.
//
// Mutation: print a report only at the line that ends it, and the second is
// lost.
func TestARaceReportCutShortIsPrinted(t *testing.T) {
	t.Parallel()
	for name, last := range map[string][]said{
		"the package failed": {{action: "pass", test: "TestDone"}, {action: "fail"}},
		"the stream stopped": {{action: "pass", test: "TestDone"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, out := rendered(t, append([]said{
				{action: "run", test: "TestDone"},
				{test: "TestDone", line: raceFence},
				{test: "TestDone", line: raceWarning},
				{test: "TestDone", line: "Read at 0x01 by goroutine 1:"},
				{test: "TestDone", line: raceFence},
				{test: "TestDone", line: raceFence},
				{test: "TestDone", line: raceWarning},
				{test: "TestDone", line: "Read at 0x02 by goroutine 2:"},
			}, last...)...)
			first, second := once(t, out, "Read at 0x01"), once(t, out, "Read at 0x02")
			if first > second || r.races != 2 || strings.Count(out, "=== RACE in internal/x") != 2 {
				t.Errorf("races = %d, want two reports in order:\n%s", r.races, out)
			}
		})
	}
}

// THE RUNTIME'S LAST WORDS ARE PRINTED WHOLE AND ONCE, where some of them were
// filed under a test that had passed. A binary that ended by itself, passed or
// failed, had none: a test of it only printed such words.
//
// Mutation: drop a passing test's buffer whatever it holds, and the panic is
// gone while the stack below it stands under a test that has nothing to do
// with it. Take the words for the runtime's in a binary that ended by itself,
// and an unrelated failure prints them as a death.
func TestTheRuntimesLastWordsAreNotDroppedWithAPassingTest(t *testing.T) {
	t.Parallel()
	for _, death := range []string{"panic: send on closed channel", "fatal error: concurrent map writes"} {
		t.Run(death, func(t *testing.T) {
			t.Parallel()
			stream := []said{
				{action: "run", test: "TestDone"},
				{action: "run", test: "TestRuns"},
				{test: "TestDone", line: "noise from a passing test"},
				{test: "TestRuns", line: "    runs_test.go:3: said before"},
				{test: "TestDone", line: "--- PASS: TestDone (0.01s)"},
				{test: "TestDone", line: death},
				{action: "pass", test: "TestDone"},
				{test: "TestRuns", line: "=== CONT  TestRuns"},
				{test: "TestRuns", line: "goroutine 41 [running]:"},
				{test: "TestRuns", line: "\t/src/box.go:12 +0x44"},
			}
			r, out := rendered(t, append(stream, said{line: "FAIL\tinternal/x\t0.1s"}, said{action: "fail"})...)
			once(t, out, death+"\ngoroutine 41 [running]:\n\t/src/box.go:12 +0x44\n")
			once(t, out, "goroutine 41 [running]:")
			once(t, out, "runs_test.go:3: said before")
			if strings.Contains(out, "noise from a passing test") {
				t.Errorf("a passing test's own output came back with the panic:\n%s", out)
			}
			if r.orphaned != 1 {
				t.Errorf("orphaned = %d, want the one test the binary died under", r.orphaned)
			}

			_, out = rendered(t, append(stream, said{action: "pass", test: "TestRuns"}, said{line: "PASS"}, said{action: "pass"})...)
			if strings.Contains(out, death) {
				t.Errorf("a package that passed printed its test's words:\n%s", out)
			}

			_, out = rendered(t, append(stream, said{action: "fail", test: "TestRuns"}, said{line: "FAIL"},
				said{line: "FAIL\tinternal/x\t0.1s"}, said{action: "fail"})...)
			if strings.Contains(out, "=== DIED") || strings.Contains(out, death) {
				t.Errorf("a binary that ended by itself is said to have died of what a passing test printed:\n%s", out)
			}
			once(t, out, "=== CONT  TestRuns\ngoroutine 41 [running]:\n\t/src/box.go:12 +0x44\n")
		})
	}
}
