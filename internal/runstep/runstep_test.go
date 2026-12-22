package runstep_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
	"github.com/crewlet/crewlet/internal/runstep"
)

// run feeds a tally a run told as lines: "<tool> <given>" is a call that went
// well, "! " before it one that failed with what follows " => ".
func run(calls ...string) *runstep.Tally {
	t := &runstep.Tally{}
	for i, c := range calls {
		c, failed := strings.CutPrefix(c, "! ")
		c, why, _ := strings.Cut(c, " => ")
		tool, given, _ := strings.Cut(c, " ")
		t.Call(i+1, tool, activityline.Redact(given), []byte(given))
		if failed {
			t.Failed(i+1, activityline.Redact(why))
		} else {
			t.OK(i + 1)
		}
	}
	return t
}

// A STEP IS ONE CALL, TOLD WHERE IT FAILED: how often, how late in the run,
// whether it worked after that, and why it last failed. A call that went well
// is told nowhere, and the same tool given something else is another step.
//
// Mutations, each red: tell every call; tell calls apart by their tool alone;
// keep the first failure's reason or number; let a failure after a success read
// as worked, or a success before one.
func TestAStepIsOneCallToldWhereItFailed(t *testing.T) {
	t.Parallel()
	steps, dropped := run(
		"Bash go vet ./...",
		"! Bash go test ./a => Exit code 1\nfirst reason",
		"Bash go test ./b",
		"! Bash go test ./a => Exit code 2\n--- FAIL: TestX\nFAIL\ta\t0.1s",
		"Bash go test ./a",
		"! Edit main.go => File has not been read yet",
		"Edit main.go",
		"! Edit main.go => File has been modified since",
	).Steps()
	want := []runstep.Step{
		{Tool: "Bash", Call: "go test ./a", Made: 3, Failed: 2, Worked: true, At: 4, Of: 8,
			First: "Exit code 2 (+2 more line(s))", Last: "FAIL a 0.1s"},
		{Tool: "Edit", Call: "main.go", Made: 3, Failed: 2, At: 8, Of: 8, First: "File has been modified since"},
	}
	if !slices.Equal(steps, want) || dropped != 0 {
		t.Errorf("steps = %+v, %d dropped\nwant    %+v", steps, dropped, want)
	}
}

// TWO CALLS THAT READ ALIKE AND WERE GIVEN TWO THINGS ARE TWO: a second edit of
// a file that goes well is no sign the first worked, and ten edits of it are no
// call made over and over. What sets them apart is on no line of either.
//
// Mutation: tell calls apart by the words their step says.
func TestCallsGivenDifferentThingsAreDifferentCalls(t *testing.T) {
	t.Parallel()
	var tally runstep.Tally
	edit := func(seq int, given string) { tally.Call(seq, "Edit", "main.go", []byte(given)) }
	edit(1, `{"file_path":"main.go","old_string":"a"}`)
	tally.Failed(1, "String to replace not found in file")
	for seq := 2; seq <= runstep.Repeated+1; seq++ {
		edit(seq, fmt.Sprintf(`{"file_path":"main.go","old_string":"%d"}`, seq))
		tally.OK(seq)
	}
	steps, _ := tally.Steps()
	want := []runstep.Step{{Tool: "Edit", Call: "main.go", Made: 1, Failed: 1, At: 1, Of: runstep.Repeated + 1,
		First: "String to replace not found in file"}}
	if !slices.Equal(steps, want) {
		t.Errorf("steps = %+v\nwant    %+v", steps, want)
	}
}

// A CALL MADE TEN TIMES IS TOLD though none failed, and nine times is not. One
// whose stream says nothing of what it was given is never the same call again:
// ten of them are ten calls, and each of those that fails is a step of its own.
//
// Mutations, each red: tell a call at nine; merge the calls, or the failures,
// whose input the stream does not say.
func TestACallMadeOverAndOverIsTold(t *testing.T) {
	t.Parallel()
	calls := slices.Concat(slices.Repeat([]string{"Bash sleep 60"}, runstep.Repeated),
		slices.Repeat([]string{"Bash git status"}, runstep.Repeated-1),
		slices.Repeat([]string{"shell"}, 2*runstep.Repeated), []string{"! shell => denied", "! shell => refused"})
	steps, _ := run(calls...).Steps()
	want := []runstep.Step{
		{Tool: "Bash", Call: "sleep 60", Made: 10, At: 10, Of: 41},
		{Tool: "shell", Made: 1, Failed: 1, At: 40, Of: 41, First: "denied"},
		{Tool: "shell", Made: 1, Failed: 1, At: 41, Of: 41, First: "refused"},
	}
	if !slices.Equal(steps, want) {
		t.Errorf("steps = %+v\nwant    %+v", steps, want)
	}
}

// A CALL TOLD AGAIN WITH WHAT IT WAS GIVEN IS THAT CALL, one and not two, however
// often it is told: some harnesses name a command only as its result comes. It is
// then the same call as any other made with those words.
//
// Mutations, each red: count a second telling as a call; keep the first,
// unnamed one beside it.
func TestACallToldAgainIsThatCall(t *testing.T) {
	t.Parallel()
	var tally runstep.Tally
	for seq := 1; seq <= runstep.Repeated; seq++ {
		tally.Call(seq, "bash", "", nil)
		tally.Call(seq, "bash", "make test", []byte("make test"))
		tally.Call(seq, "bash", "make test", []byte("make test"))
		if seq == 1 {
			tally.Failed(seq, "exit code 2")
		} else {
			tally.OK(seq)
		}
	}
	tally.Call(runstep.Repeated+1, "bash", "", nil)
	tally.Failed(runstep.Repeated+1, "denied")
	steps, _ := tally.Steps()
	want := []runstep.Step{
		{Tool: "bash", Call: "make test", Made: runstep.Repeated, Failed: 1, Worked: true, At: 1, Of: runstep.Repeated + 1,
			First: "exit code 2"},
		{Tool: "bash", Made: 1, Failed: 1, At: runstep.Repeated + 1, Of: runstep.Repeated + 1, First: "denied"},
	}
	if !slices.Equal(steps, want) {
		t.Errorf("steps = %+v\nwant    %+v", steps, want)
	}
}

// A RESULT COUNTS WHERE ITS CALL WAS MADE, however late it comes: a command left
// running is told as failed or gone well only as it ends, by when the run may
// have made the same call again. The step says the last of them to fail, and
// worked only where a later one went well.
//
// Mutations, each red: take the last told for the last to fail; take any that
// went well for one that did so later, or only those told after the failure;
// forget those told before the step was.
func TestAResultCountsWhereItsCallWasMade(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		// results is the calls' in the order they came: 2 is the second's, gone
		// well, and -2 the second's, failed.
		results []int
		want    runstep.Step
	}{
		{[]int{2, -1}, runstep.Step{Failed: 1, Worked: true, At: 1}},
		{[]int{-2, -1}, runstep.Step{Failed: 2, At: 2}},
		{[]int{-2, 3, -1}, runstep.Step{Failed: 2, Worked: true, At: 2}},
		{[]int{-3, 2, 1}, runstep.Step{Failed: 1, At: 3}},
		{[]int{-1, 2, -3}, runstep.Step{Failed: 2, At: 3}},
		{[]int{1, 2, 3, 5, 6, 7, 8, 9, 10, -4}, runstep.Step{Failed: 1, Worked: true, At: 4}},
	} {
		var tally runstep.Tally
		calls := max(3, len(tc.results))
		for seq := 1; seq <= calls; seq++ {
			tally.Call(seq, "Bash", "make test", []byte("make test"))
		}
		for _, r := range tc.results {
			if r > 0 {
				tally.OK(r)
			} else {
				tally.Failed(-r, activityline.Redact(fmt.Sprintf("reason %d", -r)))
			}
		}
		want := tc.want
		want.Tool, want.Call, want.Made, want.Of = "Bash", "make test", calls, calls
		want.First = fmt.Sprintf("reason %d", want.At)
		if steps, _ := tally.Steps(); !slices.Equal(steps, []runstep.Step{want}) {
			t.Errorf("results %v: steps = %+v\nwant %+v", tc.results, steps, want)
		}
	}
}

// THE LAST LINE IS THE LAST THAT SAYS SOMETHING: past a bare word or a closing
// brace an error ends on, to one of several words; the last word where no line
// has more; and nothing where the first line is all there is.
//
// Mutation: take the last line as it stands.
func TestTheLastLineIsTheLastThatSaysSomething(t *testing.T) {
	t.Parallel()
	for why, want := range map[string]string{
		"Exit code 1\nmake: *** [Makefile:9: test] Error 1\n":   "make: *** [Makefile:9: test] Error 1",
		"Exit code 1\n--- FAIL: TestX (0.00s)\n\nFAIL\n":        "--- FAIL: TestX (0.00s)",
		"{\n  \"error\": \"no such tool\"\n}":                   `"error": "no such tool"`,
		"Exit code 1\none\ntwo":                                 "two",
		"command not found: gh":                                 "",
		"Exit code 1\n\n\n":                                     "",
		"Exit code 1\n" + strings.Repeat("a long line ", 1<<16): strings.Repeat("a long line ", 13) + "a…",
	} {
		steps, _ := run("! Bash x => " + why).Steps()
		if len(steps) != 1 || steps[0].Last != want {
			t.Errorf("of %.60q the last line is %+v, want %q", why, steps, want)
		}
	}
}

// A RESULT WHOSE CALL WAS NEVER READ NAMES NO STEP, and one read twice counts
// once: a line past the reader's bound is skipped, so a result can come alone.
//
// Mutation: keep a call open once it is answered.
func TestAResultAnswersItsOwnCallOnce(t *testing.T) {
	t.Parallel()
	var tally runstep.Tally
	tally.Failed(1, "no call")
	tally.OK(2)
	tally.Call(3, "Bash", "make", []byte("make"))
	tally.Failed(3, "first")
	tally.Failed(3, "again")
	tally.OK(3)
	steps, dropped := tally.Steps()
	want := []runstep.Step{{Tool: "Bash", Call: "make", Made: 1, Failed: 1, At: 3, Of: 3, First: "first"}}
	if !slices.Equal(steps, want) || dropped != 0 {
		t.Errorf("steps = %+v, %d dropped; want %+v", steps, dropped, want)
	}
}

// A FAILURE TOLD AGAIN IS THE ONE IT WAS, in the words it is told by last: a
// harness may first say that a command failed and only later how. It counts once,
// and a step that tells a later failure keeps that one's.
//
// Mutation: count it again, or retell a step whichever call it tells.
func TestAFailureToldAgainIsTheOneItWas(t *testing.T) {
	t.Parallel()
	tally := run("! Bash make => one\n" + runstep.Cut)
	tally.Retell(1, "exit code 2: one\ntwo tests failed")
	want := runstep.Step{Tool: "Bash", Call: "make", Made: 1, Failed: 1, At: 1, Of: 1,
		First: "exit code 2: one (+1 more line(s))", Last: "two tests failed"}
	if steps, _ := tally.Steps(); !slices.Equal(steps, []runstep.Step{want}) {
		t.Errorf("steps = %+v, want %+v", steps, want)
	}
	tally.Call(2, "Bash", "make", []byte("make"))
	tally.Failed(2, "no space left")
	tally.Retell(1, "exit code 2: one")
	want.Made, want.Failed, want.At, want.Of, want.First, want.Last = 2, 2, 2, 2, "no space left", ""
	if steps, _ := tally.Steps(); !slices.Equal(steps, []runstep.Step{want}) {
		t.Errorf("steps = %+v, want %+v", steps, want)
	}
}

// NO SECRET REACHES A STEP, in the call or in either line of why it failed, and
// none is cut into a piece no rule recognises, whether a tally told the step or a
// box did.
//
// Mutations, each red: cut a tally's text before it is redacted
// ([activityline.Redact]); cut a box's before it is.
func TestNoSecretReachesAStep(t *testing.T) {
	t.Parallel()
	for _, shape := range redacttest.Shapes() {
		across := shape.Across(runstep.LineLimit)
		steps, _ := run("! Bash curl -H 'Authorization: Bearer "+shape.Sample+"' https://example.com => refused "+
			shape.Sample+"\n"+across+" was refused", "! Bash "+across+" => "+across).Steps()
		bound, _ := runstep.Bound([]runstep.Step{
			{Tool: "Bash", Call: "echo " + shape.Sample, Made: 1, Failed: 1, At: 1, Of: 2, First: "refused " + shape.Sample},
			{Tool: "Bash", Call: across, Made: 1, Failed: 1, At: 2, Of: 2, First: across, Last: across}}, 0)
		if len(steps) != 2 || len(bound) != 2 {
			t.Errorf("%s: %d steps and %d bound, want two of each", shape.Name, len(steps), len(bound))
		}
		for _, s := range slices.Concat(steps, bound) {
			for _, text := range []string{s.Tool, s.Call, s.First, s.Last} {
				if shape.In(text) {
					t.Errorf("%s: a step carries the credential: %q", shape.Name, text)
				}
			}
		}
	}
}

// A TOOL'S WORDS CANNOT WRITE A STEP: every text of one is a single line,
// whatever a terminal, a model or JSON takes for a line's end.
//
// Mutation: leave a separator as it is.
func TestEveryTextOfAStepIsOneLine(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"\r", "\v", "\f", "\x1b[2K", "\u0085", "\u2028", "\u2029", "\x00"} {
		tally := &runstep.Tally{}
		tally.Call(1, "Bash"+end+"2.", activityline.Redacted("make"+end+"2. Bash: x"), []byte("make"))
		tally.Failed(1, activityline.Redacted("no"+end+"2. Bash: y\nlast one"+end+"3. Bash: z"))
		steps, _ := tally.Steps()
		if len(steps) != 1 {
			t.Fatalf("%q: steps = %+v", end, steps)
		}
		for _, text := range []string{steps[0].Tool, steps[0].Call, steps[0].First, steps[0].Last} {
			if strings.ContainsAny(text, "\n\r\v\f\x1b\x00\u0085\u2028\u2029") || !strings.Contains(text, " ") {
				t.Errorf("%q: a step's text is %q, want it on one line", end, text)
			}
		}
	}
}

// A LIST KEEPS ITS NEWEST STEPS WITHIN BOTH ITS BOUNDS, oldest first, and says
// how many it leaves out; a list already within them is kept whole.
//
// Mutations, each red: keep the oldest; leave either bound out; lose the count.
func TestAListKeepsItsNewestWithinItsBounds(t *testing.T) {
	t.Parallel()
	step := func(i int, text string) runstep.Step {
		call := fmt.Sprintf("%02d %s", i, text)
		return runstep.Step{Tool: "Bash", Call: call[:min(len(call), runstep.LineLimit)], Made: 1, Failed: 1, At: i,
			Of: 99, First: text, Last: text}
	}
	for name, text := range map[string]string{"short": "no", "long": strings.Repeat("<", runstep.LineLimit)} {
		var steps []runstep.Step
		for i := range 2 * runstep.MaxSteps {
			steps = append(steps, step(i+1, text))
		}
		kept, dropped := runstep.Keep(steps)
		raw, err := json.Marshal(kept)
		if err != nil {
			t.Fatal(err)
		}
		if len(kept) == 0 || len(kept) > runstep.MaxSteps || len(raw) > runstep.MaxListBytes+2 ||
			!slices.Equal(kept, steps[dropped:]) {
			t.Errorf("%s: kept %d steps weighing %d, %d dropped; want the newest within %d and %d bytes", name,
				len(kept), len(raw), dropped, runstep.MaxSteps, runstep.MaxListBytes)
		}
		if name == "short" && len(kept) != runstep.MaxSteps {
			t.Errorf("short steps: kept %d, want all %d the count allows", len(kept), runstep.MaxSteps)
		}
		if again, left := runstep.Bound(kept, dropped); !slices.Equal(again, kept) || left != dropped {
			t.Errorf("%s: a bounded list bounded again is %d steps and %d dropped, want %d and %d", name, len(again),
				left, len(kept), dropped)
		}
	}
}

// A STEP HOLDS ITS OWN WORDS AND NOT THE OUTPUT THEY ARE FROM: a tally is held
// as long as its run, and a line cut out of a tool's output keeps all of it in
// memory, uncounted by what charges the run's reading for its bytes.
//
// Mutation: keep a line as it was cut ([strings.Clone]).
func TestAStepHoldsNothingOfTheOutputItIsFrom(t *testing.T) {
	t.Parallel()
	given := activityline.Redacted("make test")
	why := activityline.Redacted("Exit code 1\n" + strings.Repeat("x\n", 1<<10) + "the last line")
	var tally runstep.Tally
	tally.Call(1, "Bash", given, []byte(given))
	tally.Failed(1, why)
	steps, _ := tally.Steps()
	if len(steps) != 1 || steps[0].Call != "make test" || steps[0].Last != "the last line" {
		t.Fatalf("steps = %+v", steps)
	}
	for name, part := range map[string]struct{ of, held string }{
		"the call":      {string(given), steps[0].Call},
		"the last line": {string(why), steps[0].Last},
	} {
		from := uintptr(unsafe.Pointer(unsafe.StringData(part.of)))
		if at := uintptr(unsafe.Pointer(unsafe.StringData(part.held))); at >= from && at < from+uintptr(len(part.of)) {
			t.Errorf("%s of a step is a part of the %d bytes it is from, which it keeps in memory", name, len(part.of))
		}
	}
}

// A LONG RUN KEEPS WHAT WENT WRONG EARLY IN IT: past the calls a tally tells
// apart it forgets the ones that went well, and a step it does forget is
// counted.
//
// Mutations, each red: hold the steps among the counts, forgotten with them;
// forget a step uncounted.
func TestALongRunKeepsWhatWentWrongEarly(t *testing.T) {
	t.Parallel()
	calls := []string{"! Bash first => broke"}
	for i := range 20_000 {
		calls = append(calls, fmt.Sprintf("Read file-%d", i))
	}
	steps, dropped := run(calls...).Steps()
	if len(steps) != 1 || steps[0].Call != "first" || steps[0].Of != len(calls) || dropped != 0 {
		t.Errorf("after %d calls the steps are %+v, %d dropped; want the first call's failure", len(calls), steps, dropped)
	}
	calls = calls[:0]
	for i := range 20_000 {
		calls = append(calls, fmt.Sprintf("! Bash step-%d => broke", i))
	}
	steps, dropped = run(calls...).Steps()
	if len(steps) != runstep.MaxSteps || dropped != len(calls)-runstep.MaxSteps ||
		steps[len(steps)-1].Call != "step-19999" {
		t.Errorf("of %d failed steps %d are kept and %d counted, want the newest %d and every other counted", len(calls),
			len(steps), dropped, runstep.MaxSteps)
	}
}

// A STEP NO TALLY COULD HAVE TOLD IS DROPPED where a runner's list is bounded:
// its figures are a box's word, and one that contradicts itself says nothing.
//
// Mutation: take a step's figures as they are.
func TestAStepNoTallyCouldHaveToldIsDropped(t *testing.T) {
	t.Parallel()
	good := runstep.Step{Tool: "Bash", Call: "make", Made: 2, Failed: 1, Worked: true, At: 3, Of: 9, First: "no"}
	for name, spoil := range map[string]func(*runstep.Step){
		"neither failed nor repeated": func(s *runstep.Step) { s.Failed, s.Worked = 0, false },
		"failed below none":           func(s *runstep.Step) { s.Failed, s.Made, s.Worked = -1, 10, false },
		"failed more than made":       func(s *runstep.Step) { s.Failed = 3 },
		"made more than the run":      func(s *runstep.Step) { s.Made = 10 },
		"at no call":                  func(s *runstep.Step) { s.At = 0 },
		"past the run":                func(s *runstep.Step) { s.At = 10 },
		"worked again, never failed":  func(s *runstep.Step) { s.Failed, s.Made, s.Of = 0, 10, 10 },
	} {
		bad := good
		spoil(&bad)
		if kept, dropped := runstep.Bound([]runstep.Step{good, bad}, -5); !slices.Equal(kept, []runstep.Step{good}) ||
			dropped != 0 {
			t.Errorf("%s: kept %+v, %d dropped; want the good step alone and none", name, kept, dropped)
		}
	}
	if kept, _ := runstep.Bound([]runstep.Step{{Made: 1, Failed: 1, At: 1, Of: 1}}, 0); len(kept) != 1 ||
		kept[0].Tool != "tool" {
		t.Errorf("a step naming no tool = %+v, want it told as a tool", kept)
	}
}
