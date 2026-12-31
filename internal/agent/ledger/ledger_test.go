package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/textcut"
)

func TestValuesThatFitKeepTheirNativeType(t *testing.T) {
	t.Parallel()
	// A number that survives must stay a number. Round-tripping every value
	// through its JSON rendering would turn 42 into "42", and a ledger that
	// restates the arguments with different types misreports what was sent.
	got := renderArgs(map[string]any{"count": 42, "ok": true}, Format(nil))
	var back map[string]any
	if err := json.Unmarshal([]byte(got), &back); err != nil {
		t.Fatalf("rendered args are not JSON: %v (%s)", err, got)
	}
	if _, isString := back["count"].(string); isString {
		t.Errorf("a fitting number was stringified: %s", got)
	}
	if _, isString := back["ok"].(string); isString {
		t.Errorf("a fitting bool was stringified: %s", got)
	}
}

func TestZeroOptionsIsTheVerbatimContract(t *testing.T) {
	t.Parallel()
	// Review's single-iteration evidence log passes the zero value and
	// depends on getting every character back. If the zero value ever
	// starts eliding, the reviewer judges a summary and calls it evidence.
	body := strings.Repeat("y", 3000)
	got := FormatCalls([]Call{{Name: "post", Args: map[string]any{"text": body}}}, FormatOptions{})
	if !strings.Contains(got, body) {
		t.Error("the zero FormatOptions elided; Review's evidence is no longer verbatim")
	}
}

func TestOnlyReadsAreEverDropped(t *testing.T) {
	t.Parallel()
	// A write is the whole reason the ledger exists. However many calls a
	// busy round makes, every write renders and only reads are capped.
	var calls []Call
	for range 20 {
		calls = append(calls, Call{Name: "jira_get_issue"})
	}
	calls = append(calls, Call{Name: "slack_post", Args: map[string]any{"channel": "C1"}})

	got := FormatCalls(calls, Format([]string{"jira_get_issue"}))
	if strings.Count(got, "jira_get_issue") != MaxReadCalls {
		t.Errorf("reads rendered = %d, want the cap %d", strings.Count(got, "jira_get_issue"), MaxReadCalls)
	}
	if !strings.Contains(got, "slack_post") {
		t.Error("the write was dropped to fit the read cap")
	}
	if !strings.Contains(got, "further read call(s) omitted") {
		t.Error("dropped reads were not reported, so the line reads as complete")
	}

	// The counterfactual: 20 WRITES all render. Without this the assertion
	// above passes for a cap that drops everything past 12.
	var writes []Call
	for range 20 {
		writes = append(writes, Call{Name: "slack_post"})
	}
	if n := strings.Count(FormatCalls(writes, Format(nil)), "slack_post"); n != 20 {
		t.Errorf("writes rendered = %d, want all 20", n)
	}
}

// ONE READ CAP SERVES EVERY GROUP OF A RENDER. A brief that tells one round's
// calls under several headings (a continuation's calls after its save and its
// late calls) renders them as groups, and the cap counts the reads of all of
// them together, spent in the order the groups come: a group shows the reads
// the groups before it left, and its own omitted line counts its own reads
// left out. Every write renders, and an empty group still says "(none)". The reads the groups show are those one list of the
// same calls shows, in the same order.
//
// Mutation: count the reads of each group from zero, and the render shows all
// twenty-one reads where the cap is twelve. Spend the groups in reverse, or
// count a write against the cap, and the lines below are wrong.
func TestOneReadCapServesEveryGroup(t *testing.T) {
	t.Parallel()
	read := func(n int) Call { return Call{Name: "get", Args: map[string]any{"n": n}} }
	write := func(group int) Call { return Call{Name: "post", Args: map[string]any{"group": group}} }
	opts := Format([]string{"get"})
	var groups [][]Call
	made := 0
	for g, reads := range []int{8, 8, 3, 2} {
		var calls []Call
		for range reads {
			made++
			calls = append(calls, read(made))
		}
		if g < 3 {
			calls = append(calls, write(g))
		}
		groups = append(groups, calls)
	}
	groups = append(groups, nil)
	line := func(call Call) string { return FormatCalls([]Call{call}, opts) }

	got := FormatCallGroups(groups, opts)
	if len(got) != len(groups) {
		t.Fatalf("%d renders for %d groups", len(got), len(groups))
	}
	if reads := strings.Count(strings.Join(got, "\n"), "(read)"); reads != MaxReadCalls {
		t.Errorf("the groups show %d reads in all, want the one cap of %d:\n%s", reads, MaxReadCalls,
			strings.Join(got, "\n---\n"))
	}
	for g, want := range []struct {
		shown   []int
		omitted string
	}{
		{shown: []int{1, 8}},
		{shown: []int{9, 12}, omitted: "(+4 further read call(s) omitted)"},
		{omitted: "(+3 further read call(s) omitted)"},
		{omitted: "(+2 further read call(s) omitted)"},
	} {
		for n := 1; n <= 21; n++ {
			shown := len(want.shown) == 2 && n >= want.shown[0] && n <= want.shown[1]
			if strings.Contains(got[g], line(read(n))) != shown {
				t.Errorf("group %d shows read %d: %t, want %t:\n%s", g, n, !shown, shown, got[g])
			}
		}
		if want.omitted == "" && strings.Contains(got[g], "omitted") {
			t.Errorf("group %d counts reads it showed as omitted:\n%s", g, got[g])
		}
		if want.omitted != "" && !strings.Contains(got[g], want.omitted) {
			t.Errorf("group %d does not say %q:\n%s", g, want.omitted, got[g])
		}
		if g < 3 && !strings.Contains(got[g], line(write(g))) {
			t.Errorf("group %d dropped its write to fit the read cap:\n%s", g, got[g])
		}
	}
	if got[3] != "- (+2 further read call(s) omitted)" {
		t.Errorf("a group whose every read is past the cap reads %q, want its omitted line alone", got[3])
	}
	if got[4] != noCalls {
		t.Errorf("an empty group reads %q, want %q", got[4], noCalls)
	}

	one, told := FormatCalls(slices.Concat(groups...), opts), strings.Join(got, "\n")
	at, inOne := -1, -1
	for n := 1; n <= 21; n++ {
		if strings.Contains(one, line(read(n))) != strings.Contains(told, line(read(n))) {
			t.Errorf("read %d is shown by one of the render and the list of the same calls, not both", n)
		}
		if n > MaxReadCalls {
			continue
		}
		next, nextInOne := strings.Index(told, line(read(n))), strings.Index(one, line(read(n)))
		if next < at || nextInOne < inOne {
			t.Errorf("read %d is shown out of the order its calls come in:\n%s", n, told)
		}
		at, inOne = next, nextInOne
	}
}

// The shown groups are what the render prints. A caller naming the calls a
// render left out (internal/agent/runner's leftOut) reads [ShownCallGroups],
// never a rule of its own. Each group's shown calls are exactly those its render
// prints a line for, the very values given, in order; reads past the one cap,
// counted across groups, are each group's LAST reads, as many as its omitted
// line counts; a write is never left out; a group whose reads all fall past
// the cap shows its writes alone.
//
// Mutation: count each group's reads from zero, and the groups show more reads
// than the one cap; leave out a write, or leave out a group's first reads
// rather than its last, and a group's shown calls are not
// what its render is to print.
func TestTheShownGroupsAreWhatTheRenderPrints(t *testing.T) {
	t.Parallel()
	read := func(n int) Call { return Call{Name: "get", Args: map[string]any{"n": n}} }
	write := func(group int) Call { return Call{Name: "post", Args: map[string]any{"group": group}} }
	opts := Format([]string{"get"})
	var groups [][]Call
	made := 0
	for g, reads := range []int{8, 8, 3} {
		calls := []Call{write(g)}
		for range reads {
			made++
			calls = append(calls, read(made))
		}
		groups = append(groups, append(calls, write(g+10)))
	}
	groups = append(groups, nil)

	shown := ShownCallGroups(groups, opts)
	rendered := FormatCallGroups(groups, opts)
	if len(shown) != len(groups) || len(rendered) != len(groups) {
		t.Fatalf("%d shown groups and %d renders for %d groups", len(shown), len(rendered), len(groups))
	}
	reads := 0
	for g, group := range groups {
		lines := 0
		for _, line := range strings.Split(rendered[g], "\n") {
			if strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "- (+") {
				lines++
			}
		}
		if lines != len(shown[g]) {
			t.Errorf("group %d prints %d call lines and shows %d calls:\n%s", g, lines, len(shown[g]), rendered[g])
		}
		// IN THE GROUP'S ORDER, THE VERY VALUES: a walk beside the group finds
		// every shown call where it comes, and what it passes over is left out.
		next, leftOut := 0, 0
		for _, call := range group {
			if next < len(shown[g]) && reflect.DeepEqual(call, shown[g][next]) {
				if !strings.Contains(rendered[g], FormatCalls([]Call{call}, opts)) {
					t.Errorf("group %d shows %+v and prints no line of it:\n%s", g, call, rendered[g])
				}
				if call.Name == "get" {
					reads++
					if leftOut > 0 {
						t.Errorf("group %d shows read %+v after a read it left out: the reads past the cap "+
							"are not its last", g, call)
					}
				}
				next++
				continue
			}
			if call.Name != "get" {
				t.Errorf("group %d leaves out %+v, which is no read", g, call)
				continue
			}
			leftOut++
		}
		if next != len(shown[g]) {
			t.Errorf("group %d shows calls that are not the group's own, in its order: %+v", g, shown[g])
		}
		if omitted := fmt.Sprintf("(+%d further read call(s) omitted)", leftOut); leftOut > 0 &&
			!strings.Contains(rendered[g], omitted) || leftOut == 0 && strings.Contains(rendered[g], "omitted") {
			t.Errorf("group %d leaves out %d reads, and its render does not count them so:\n%s", g, leftOut,
				rendered[g])
		}
	}
	if reads != MaxReadCalls {
		t.Errorf("the groups show %d reads in all, want the one cap of %d", reads, MaxReadCalls)
	}
	if want := []Call{write(2), write(12)}; !reflect.DeepEqual(shown[2], want) {
		t.Errorf("a group whose every read falls past the cap shows %+v, want its writes alone, %+v", shown[2],
			want)
	}
	if len(shown[3]) != 0 {
		t.Errorf("an empty group shows %+v", shown[3])
	}
}

// A note ends the line of the call it names, by the call's place in the group
// handed over (internal/agent/runner's calledAfter). The render leaves out a
// group's reads past the cap, a write after them still printed, so a note by
// place lands on that call's line and no other: a write's, a shown read's after
// the read marker, never a left-out read's, printed nowhere (the omitted line
// included). Lines without a note are unchanged and a note is the caller's
// words as given. [FormatCalls] reads its one group's notes.
//
// Mutation: index the notes by a line's position among the lines printed, and
// the write's note, past the last line printed, is lost; drop the note, and no line ends with it; print a left-out read's note on the
// omitted line, and words naming a call the brief never shows are told.
func TestANoteEndsTheLineOfTheCallItNames(t *testing.T) {
	t.Parallel()
	read := func(n int) Call { return Call{Name: "get", Args: map[string]any{"n": n}} }
	opts := Format([]string{"get"})
	var first []Call
	for n := 1; n <= MaxReadCalls-2; n++ {
		first = append(first, read(n))
	}
	first = append(first, Call{Name: "post", Args: map[string]any{"group": 0}})
	second := []Call{
		read(11), read(12), read(13), read(14),
		{Name: "post", Args: map[string]any{"group": 1}},
	}
	groups := [][]Call{first, second}
	const write, shownRead, leftOutRead = "(note on the write)", "(note on the shown read)",
		"(note on the left-out read)"

	plain := FormatCallGroups(groups, opts)
	opts.Notes = [][]string{nil, {1: shownRead, 3: leftOutRead, 4: write}}
	noted := FormatCallGroups(groups, opts)
	if !strings.Contains(plain[1], "omitted") {
		t.Fatalf("the second group leaves out no read past the cap, so the case tests nothing:\n%s", plain[1])
	}
	for g := range groups {
		before, after := strings.Split(plain[g], "\n"), strings.Split(noted[g], "\n")
		if len(before) != len(after) {
			t.Fatalf("group %d renders %d lines with notes and %d without:\n%s", g, len(after), len(before),
				noted[g])
		}
		for i := range before {
			want := before[i]
			switch before[i] {
			case FormatCalls([]Call{second[4]}, Format(nil)):
				want += " " + write
			case FormatCalls([]Call{read(12)}, Format([]string{"get"})):
				want += " " + shownRead
			}
			if after[i] != want {
				t.Errorf("group %d line %d reads %q, want %q", g, i, after[i], want)
			}
		}
	}
	told := strings.Join(noted, "\n")
	for _, note := range []string{write, shownRead} {
		if strings.Count(told, note) != 1 {
			t.Errorf("the note %q is told %d times, want once, on its call's line:\n%s", note,
				strings.Count(told, note), told)
		}
	}
	for _, note := range []string{leftOutRead} {
		if strings.Contains(told, note) {
			t.Errorf("the note %q names a call the render leaves out, and is told:\n%s", note, told)
		}
	}

	one := []Call{{Name: "post", Args: map[string]any{"channel": "C1"}}}
	if got, want := FormatCalls(one, FormatOptions{Notes: [][]string{{"(its own words)"}}}),
		`- post({"channel":"C1"}) → success (its own words)`; got != want {
		t.Errorf("FormatCalls with its one group's note reads %q, want %q", got, want)
	}
	for _, notes := range [][][]string{nil, {}, {nil, {"", ""}}, {{0: ""}}} {
		opts.Notes = notes
		if got := FormatCallGroups(groups, opts); !reflect.DeepEqual(got, plain) {
			t.Errorf("notes %q that give no words change the render:\n%s", notes, strings.Join(got, "\n"))
		}
	}
}

// THE PLACES ARE THE WALK THE RENDER DRAWS. [ShownIndices] names, per group,
// the places of exactly the calls the render prints a line for, ascending: a
// write's always, and the reads past the one cap,
// counted across the groups in order, each group's last. Two equal reads of
// one group either side of the cap are told apart by place alone, the earlier
// shown. [ShownCallGroups] is the calls at those places.
//
// Mutation: count each group's reads from zero, or leave out a group's first
// reads rather than its last, and a place is named whose
// call the render does not print, or one it prints is missing.
func TestShownIndicesIsTheWalkShownCallGroupsDraws(t *testing.T) {
	t.Parallel()
	read := func(n int) Call { return Call{Name: "get", Args: map[string]any{"n": n}} }
	opts := Format([]string{"get"})
	var first []Call
	for n := 1; n <= MaxReadCalls-1; n++ {
		first = append(first, read(n))
	}
	// THE SAME READ TWICE across the cap's edge: the first of them takes the
	// cap's last place, the second falls past it.
	second := []Call{{Name: "post", Args: map[string]any{"group": 1}}, read(99), read(99),
		{Name: "post", Args: map[string]any{"group": 2}}, read(100)}
	groups := [][]Call{first, second, nil}

	at := ShownIndices(groups, opts)
	shown := ShownCallGroups(groups, opts)
	rendered := FormatCallGroups(groups, opts)
	if len(at) != len(groups) {
		t.Fatalf("%d groups of places for %d groups", len(at), len(groups))
	}
	if want := [][]int{{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, {0, 1, 3}, {}}; !reflect.DeepEqual(at, want) {
		t.Errorf("the places shown are %v, want %v", at, want)
	}
	for g, group := range groups {
		lines := strings.Split(rendered[g], "\n")
		calls := make([]Call, 0, len(at[g]))
		for k, j := range at[g] {
			if k > 0 && j <= at[g][k-1] {
				t.Errorf("group %d's places %v do not ascend", g, at[g])
			}
			calls = append(calls, group[j])
			if k >= len(lines) || lines[k] != FormatCalls([]Call{group[j]}, opts) {
				t.Errorf("group %d's place %d is shown and its line is not the render's line %d:\n%s", g, j, k,
					rendered[g])
			}
		}
		if !reflect.DeepEqual(calls, shown[g]) {
			t.Errorf("group %d's calls at its places are %+v, and ShownCallGroups shows %+v", g, calls, shown[g])
		}
	}
	if !strings.Contains(rendered[1], "(+2 further read call(s) omitted)") {
		t.Errorf("the second group does not count its two reads past the cap:\n%s", rendered[1])
	}
}

// THE GROUPS SHOW NO PAYLOAD PAST ITS BUDGET. Every payload the groups show past
// ValueLimit is drawn by its size and digest, the read the one cap leaves out of
// the later group is not drawn at all, and no payload is drawn whole.
//
// Mutation: draw a payload past its budget whole, and the 400-byte run shows.
func TestTheGroupsShowNoPayloadPastItsBudget(t *testing.T) {
	t.Parallel()
	payload := func(n int) string { return fmt.Sprintf("%03d %s", n, strings.Repeat("p", 400)) }
	opts := Format([]string{"search"})
	var first, second []Call
	for n := range MaxReadCalls {
		first = append(first, Call{Name: "search", Args: map[string]any{"query": payload(n)}})
	}
	second = append(second,
		Call{Name: "search", Args: map[string]any{"query": payload(100)}},
		Call{Name: "post", Args: map[string]any{"text": payload(101)}},
		Call{Name: "post", Failed: true, Result: payload(102)},
	)
	told := strings.Join(FormatCallGroups([][]Call{first, second}, opts), "\n")
	for _, n := range []int{0, MaxReadCalls - 1, 101, 102} {
		if !strings.Contains(told, textcut.Omitted(payload(n))) {
			t.Errorf("payload %03d is shown and not omitted by its size:\n%s", n, told)
		}
	}
	if strings.Contains(told, textcut.Omitted(payload(100))) {
		t.Errorf("the read the cap leaves out is drawn:\n%s", told)
	}
	if strings.Contains(told, strings.Repeat("p", 400)) {
		t.Errorf("the groups show a payload past its budget whole:\n%s", told)
	}
}

func TestReadsAreMarkedSoTheNextRoundMayRerunThem(t *testing.T) {
	t.Parallel()
	// Results are never carried across rounds, so a read the next round
	// needs must be re-run. The marker is what lets the prompt permit
	// exactly that — telling a model "do not repeat" a read pushes it to
	// fabricate the data instead.
	got := FormatCalls([]Call{
		{Name: "jira_get_issue"},
		{Name: "slack_post"},
	}, Format([]string{"jira_get_issue"}))

	if !strings.Contains(got, "jira_get_issue() → success (read)") {
		t.Errorf("the read carries no marker:\n%s", got)
	}
	if strings.Contains(got, "slack_post() → success (read)") {
		t.Errorf("a write was marked as a read:\n%s", got)
	}
}

func TestNoCallsIsAnExplicitNone(t *testing.T) {
	t.Parallel()
	// An absent section reads as one the engine forgot to fill in. "(none)"
	// says the phase took no action, which is a fact the reviewer needs.
	if got := FormatCalls(nil, FormatOptions{}); got != "(none)" {
		t.Errorf("no calls rendered %q, want (none)", got)
	}
}

func TestFailureRendersAsFailureNotSuccess(t *testing.T) {
	t.Parallel()
	// Recorded, never inferred from the output text: a tool whose
	// successful result happens to begin "error:" is not a failure, and a
	// phase reading it as one loops trying to fix something that worked.
	got := FormatCalls([]Call{
		{Name: "slack_post", Failed: true, Result: "channel_not_found"},
		{Name: "jira_note", Result: "error: none found, which is fine"},
	}, Format(nil))

	if !strings.Contains(got, "slack_post() → error: channel_not_found") {
		t.Errorf("a failed call did not render as an error:\n%s", got)
	}
	if !strings.Contains(got, "jira_note() → success") {
		t.Errorf("a successful call whose output mentions an error was read as failed:\n%s", got)
	}
}

// A call of unknown outcome says no record keeps its arguments. A call in
// flight when its round was read keeps only its identity (Call.Unfinished);
// drawn `name()` it would read as a call with none, a different call, leaving a
// run nothing to check against. One carrying arguments is drawn with them, a
// plain failure with none is still `name()`, and a withheld call still says its
// arguments are sealed.
//
// Mutation: drop the clause, and the first line reads `set_status()`; draw
// every call with no arguments so, and the plain failure does too; draw it so
// whatever it carries, and the second line loses its arguments; let it win
// over a withheld call, and the sealed line goes.
func TestACallOfUnknownOutcomeSaysNoRecordKeepsItsArguments(t *testing.T) {
	t.Parallel()
	got := FormatCalls([]Call{
		{Name: "set_status", Result: "unknown", Failed: true, Digest: "d1", Unfinished: true},
		{Name: "set_status", Args: map[string]any{"status": "draft"}, Result: "unknown", Failed: true,
			Unfinished: true},
		{Name: "slack_post", Result: "channel_not_found", Failed: true},
		{Name: "close_issue", Result: "asked a person", Failed: true, Withheld: true, Unfinished: true},
	}, Format(nil))
	want := strings.Join([]string{
		"- set_status(arguments kept on no record) → error: unknown",
		`- set_status({"status":"draft"}) → error: unknown`,
		"- slack_post() → error: channel_not_found",
		"- close_issue(arguments sealed for a person's approval, kept on no record) → error: asked a person",
	}, "\n")
	if got != want {
		t.Errorf("the calls render\n%s\nwant\n%s", got, want)
	}
}

// TWO COMMANDS FOR ONE SERVER NEVER READ AS ONE CALL MADE TWICE, which a review sends
// back. A record of such a call keeps no command, so its line says where that is kept and
// that another call may be another; the server and the reason it does keep are drawn as
// any call's arguments are, and a call given no command says nothing of one.
//
// Mutation: drop the clause, and each command reads as one marker; word the line by the
// tool alone, and the last call claims a command; by the marker alone, and another tool's
// argument that spells it does.
func TestTwoCommandsForAServerNeverReadAsOneCallMadeTwice(t *testing.T) {
	t.Parallel()
	var calls []Call
	for _, c := range []Call{
		{Name: "ssh_read", Args: map[string]any{"host": "api-1", "command": "df -h"}},
		{Name: "ssh_read", Args: map[string]any{"host": "api-1", "command": "free -m"}},
		{Name: "ssh_operate", Args: map[string]any{"host": "api-1", "command": "tee f", "stdin": "x", "reason": "disk"}},
		{Name: "ssh_read", Args: map[string]any{"command": "df -h"}, Failed: true, Result: "no host"},
		{Name: "ssh_read", Args: map[string]any{"host": "api-1"}, Failed: true, Result: "no command"},
		{Name: "slack_post", Args: map[string]any{"text": kept.Unrecorded}},
	} {
		c.Args = kept.Arguments(c.Name, c.Args)
		calls = append(calls, c)
	}
	const elsewhere = "its command is kept on the servers' audit alone, so another such call may be another command"
	want := strings.Join([]string{
		`- ssh_read({"host":"api-1"}; ` + elsewhere + ") → success",
		`- ssh_read({"host":"api-1"}; ` + elsewhere + ") → success",
		`- ssh_operate({"host":"api-1","reason":"disk"}; ` + elsewhere + ") → success",
		"- ssh_read(" + elsewhere + ") → error: no host",
		`- ssh_read({"host":"api-1"}) → error: no command`,
		`- slack_post({"text":"(not kept on this record)"}) → success`,
	}, "\n")
	if got := FormatCalls(calls, Format(nil)); got != want {
		t.Errorf("the calls render\n%s\nwant\n%s", got, want)
	}
}

// A CALL WHOSE ARGUMENTS DID NOT READ BACK SAYS SO. A record that holds a
// call's arguments as text that does not read back (Call.ArgsUnread) says it
// was made with some and no longer says which; drawn `name()`, its line read
// as the tool called with none. So its line says they did not read back,
// whatever its arguments hold, as a withheld call's says they are sealed; a
// call its record says was made with none is still drawn `name()`; and a
// withheld call still says its arguments are sealed.
//
// Mutation: drop the clause, and the first line reads `jira_create()`; draw it
// so only where no arguments are held, and the second line shows them; let it
// win over a withheld call, and the sealed line goes.
func TestACallWhoseArgumentsDidNotReadBackSaysSo(t *testing.T) {
	t.Parallel()
	got := FormatCalls([]Call{
		{Name: "jira_create", Result: "created", Digest: "d1", ArgsUnread: true},
		{Name: "jira_create", Args: map[string]any{"summary": "a stray value"}, Result: "created",
			ArgsUnread: true},
		{Name: "jira_create", Result: "created"},
		{Name: "close_issue", Result: "asked a person", Failed: true, Withheld: true, ArgsUnread: true},
	}, Format(nil))
	want := strings.Join([]string{
		"- jira_create(arguments in text that could not be read) → success",
		"- jira_create(arguments in text that could not be read) → success",
		"- jira_create() → success",
		"- close_issue(arguments sealed for a person's approval, kept on no record) → error: asked a person",
	}, "\n")
	if got != want {
		t.Errorf("the calls render\n%s\nwant\n%s", got, want)
	}
}

func TestNoIterationsRendersNothing(t *testing.T) {
	t.Parallel()
	// The first round of every turn. Callers drop the whole section on an
	// empty string rather than emit a heading with nothing under it.
	if got := RenderIterations(nil); got != "" {
		t.Errorf("an empty ledger rendered %q", got)
	}
}

func TestARenderedIterationCarriesWhatTheNextRoundActsOn(t *testing.T) {
	t.Parallel()
	got := RenderIterations([]Iteration{{
		Iteration:     1,
		Intent:        "post the summary to #eng",
		Calls:         []Call{{Name: "slack_post", Args: map[string]any{"channel": "C0ENG"}}},
		Text:          "Posted the weekly summary.",
		ReviewNotes:   "the link was wrong, repost with the corrected one",
		CompletedWork: "the #eng post landed",
	}})

	for _, want := range []string{
		"### Iteration 1",
		"Set out to: post the summary to #eng",
		"Called:",
		"C0ENG",
		"Produced: Posted the weekly summary.",
		"Reviewer, on what already landed: the #eng post landed",
		"Reviewer's correction: the link was wrong",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestARoundThatCalledNothingSaysSo(t *testing.T) {
	t.Parallel()
	// A round where the executor silently made no calls is
	// indistinguishable from a rendering bug without an explicit "(none)".
	got := RenderIterations([]Iteration{{Iteration: 1, Intent: "triage"}})
	if !strings.Contains(got, "Called:\n(none)") {
		t.Errorf("a round that called nothing left no trace:\n%s", got)
	}
}

func TestAnIterationRoundTripsThroughJSON(t *testing.T) {
	t.Parallel()
	// A detached executor ends the turn's segment and its completion starts
	// a NEW one. Without this round-trip the resumed turn forgets every
	// earlier round and can re-fire its deliveries — the exact bug the
	// ledger exists to prevent, reached by a different road.
	want := Iteration{
		Iteration:     2,
		Intent:        "retry the post",
		Calls:         []Call{{Name: "slack_post", Args: map[string]any{"channel": "C0ENG"}, Failed: true, Result: "rate limited"}},
		Reads:         []string{"jira_get_issue"},
		Text:          "draft",
		CompletedWork: "nothing landed",
	}
	blob, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got Iteration
	if err := json.Unmarshal(blob, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if RenderIterations([]Iteration{got}) != RenderIterations([]Iteration{want}) {
		t.Errorf("round-trip changed what the ledger says:\n%s", blob)
	}
}

func TestARowFromAnOlderEngineDecodesToLessContextNotAnError(t *testing.T) {
	t.Parallel()
	// Losing a field costs the next round some of its account; raising would
	// cost it the whole turn.
	var it Iteration
	if err := json.Unmarshal([]byte(`{"iteration":3}`), &it); err != nil {
		t.Fatalf("a sparse row failed to decode: %v", err)
	}
	if it.Iteration != 3 {
		t.Errorf("iteration = %d, want 3", it.Iteration)
	}
}

// A LEDGER LINE IS READ, by the model every round and by a person on the seat
// screen. `json.Marshal` escapes `<`, `>` and `&` for an HTML document, and
// neither audience is one: a URL argument rendered `?a=1\\u0026b=2` costs six
// bytes of the budget this package exists to spend well, and reads as noise.
func TestRenderedArgumentsAreNotEscapedForHTML(t *testing.T) {
	t.Parallel()
	got := renderArgs(map[string]any{
		"url": "https://example.com/s?a=1&b=2",
		"md":  "<b>x</b>",
	}, FormatOptions{})
	if strings.Contains(got, `\u0026`) || strings.Contains(got, `\u003c`) {
		t.Errorf("renderArgs = %s, want the characters rather than their escapes", got)
	}
	if !strings.Contains(got, "?a=1&b=2") || !strings.Contains(got, "<b>x</b>") {
		t.Errorf("renderArgs = %s, want both arguments verbatim", got)
	}
	// STILL ONE LINE. A ledger is joined with newlines, so a stray one from
	// the encoder would split a call across two entries.
	if strings.Contains(got, "\n") {
		t.Errorf("renderArgs = %q, want one line", got)
	}
	// STILL JSON.
	var back map[string]any
	if err := json.Unmarshal([]byte(got), &back); err != nil {
		t.Fatalf("renderArgs produced something that is not JSON: %v", err)
	}
}

// AN OBJECT IS WEIGHED BY THE LINE'S OWN JSON, unescaped too. A value that is
// not a string is judged by its JSON, so judged by `json.Marshal`'s, an object
// of markup weighed six bytes for every `<`: one the line carries whole in fewer
// bytes than its budget would be omitted. Mutation: weigh the value with
// `json.Marshal` and the first half's object is omitted, the second half's text
// escaped.
func TestAnObjectArgumentIsWeighedByTheLinesOwnJSON(t *testing.T) {
	t.Parallel()
	markup := map[string]any{"html": strings.Repeat("<b>", 40)}
	if text, omitted := valueOver(markup, 150); omitted {
		t.Errorf("an object whose line is %d bytes was omitted at a budget of 150: %q",
			len(marshal(markup)), text)
	}
	text, omitted := valueOver(map[string]any{"html": strings.Repeat("<b>", 100)}, 150)
	if !omitted {
		t.Fatal("an object past its budget was carried whole")
	}
	if strings.Contains(text, `\u003c`) || !strings.Contains(text, "<b><b>") {
		t.Errorf("the object was weighed as %.80q, want the markup as written", text)
	}
}

// A PAYLOAD IS OMITTED AND THE DISCRIMINATOR IS NOT. The bug the per-value
// design prevents is still the one that matters — a line that kept the body
// but lost `channel` hides which of two posts happened — so the identifier is
// carried as itself, and the body is drawn by its size and digest in its place.
func TestAPayloadIsOmittedAndTheDiscriminatorIsNot(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("prose ", 400)
	got := FormatCalls([]Call{{Name: "slack_post", Args: map[string]any{"channel": "C0ENGINEERING", "text": body}}},
		Format(nil))
	if !strings.Contains(got, "C0ENGINEERING") {
		t.Errorf("the discriminating argument was lost:\n%s", got)
	}
	if !strings.Contains(got, textcut.Omitted(body)) {
		t.Errorf("the body is not drawn by its size in its place:\n%s", got)
	}
	if strings.Contains(got, body) {
		t.Error("the whole body rendered past its budget")
	}
}

// A PAYLOAD PAST ITS BUDGET IS NEVER CUT. A fragment reads as the payload — an
// error document's opening keeps its gateway preamble and loses the line naming
// the missing scope — so neither an argument nor an error past ValueLimit shows
// any of its words: the line says how much is missing and which text it was.
//
// Mutation: render a payload past its budget by its opening (textcut.Ellipsis),
// and its words show.
func TestAPayloadPastItsBudgetIsNeverCut(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("prose ", 400)
	errDoc := "<html>" + strings.Repeat("gateway ", 200) + "missing scope chat:write</html>"
	got := FormatCalls([]Call{
		{Name: "slack_post", Args: map[string]any{"text": body}},
		{Name: "slack_post", Args: map[string]any{"text": "hi"}, Failed: true, Result: errDoc},
	}, Format(nil))
	for _, fragment := range []string{"prose", "gateway", "<html>"} {
		if strings.Contains(got, fragment) {
			t.Errorf("a payload past its budget shows %q, a fragment of it:\n%s", fragment, got)
		}
	}
	if !strings.Contains(got, textcut.Omitted(errDoc)) {
		t.Errorf("the error is not drawn by its size and digest:\n%s", got)
	}
}

// AN IDENTIFIER IS JUDGED IN CHARACTERS, so a channel name in a script whose
// characters are three bytes each is carried as itself, never omitted for its
// bytes.
func TestAMultiByteIdentifierIsCarriedWhole(t *testing.T) {
	t.Parallel()
	channel := strings.Repeat("営", 150) // 150 runes, 450 bytes
	if got := FormatCalls([]Call{{Name: "post", Args: map[string]any{"channel": channel}}}, Format(nil)); !strings.Contains(got, channel) {
		t.Fatalf("a %d-rune identifier was not carried whole: %s", 150, got)
	}
}

// A VALUE IS SHOWN WHOLE EXACTLY WHERE ITS LINE SHOWS IT. ShowsWhole is what
// a caller comparing a told call with a held one reads to know which of the
// told call's values a model can compare, so it must agree with the line
// itself on every side of the budget: a value it calls whole that the line
// omits is an omission compared as the value, and a value it calls omitted
// that the line shows is a difference nobody sees. Each case renders one call
// and reads the value back off the line. Mutations: ShowsWhole always
// true, the long string and the long object red; always false, the short ones
// red; judged in bytes rather than runes, the multi-byte string red.
func TestAValueIsShownWholeExactlyWhereItsLineShowsIt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value any
		whole bool
	}{
		{"a string at the budget", strings.Repeat("a", ValueLimit), true},
		{"a string one rune past it", strings.Repeat("a", ValueLimit+1), false},
		{"multi-byte runes within it, past it in bytes", strings.Repeat("営", ValueLimit), true},
		{"multi-byte runes past it", strings.Repeat("営", ValueLimit+1), false},
		{"a number", 42, true},
		{"a short object", map[string]any{"path": "docs/a.md", "n": 3}, true},
		{"a long object", map[string]any{"rows": strings.Split(strings.Repeat("row,", 100), ",")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := []Call{{Name: "put", Args: map[string]any{"v": tc.value}}}
			opts := Format(nil)
			line := FormatCalls(calls, opts)
			args, ok := strings.CutPrefix(line, "- put(")
			if !ok {
				t.Fatalf("the line reads %q, want one line of put", line)
			}
			args, _, ok = strings.Cut(args, ") → ")
			if !ok {
				t.Fatalf("the line reads %q, want its outcome after its arguments", line)
			}
			var shown map[string]any
			if err := json.Unmarshal([]byte(args), &shown); err != nil {
				t.Fatalf("the line's arguments %q are not JSON: %v", args, err)
			}
			encoded, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var sent any
			if err := json.Unmarshal(encoded, &sent); err != nil {
				t.Fatal(err)
			}
			lineShowsIt := reflect.DeepEqual(shown["v"], sent)
			if lineShowsIt != tc.whole {
				t.Fatalf("the line shows the value whole: %v, want %v (the case is mislabelled or the render moved):\n%s",
					lineShowsIt, tc.whole, line)
			}
			if got := ShowsWhole(tc.value, opts); got != lineShowsIt {
				t.Errorf("ShowsWhole = %v, but the line shows the value whole: %v:\n%.300s", got, lineShowsIt, line)
			}
		})
	}
}

// A FAILED CALL'S ERROR IS OMITTED PAST ITS BUDGET; A SUCCESSFUL CALL'S RESULT
// IS NOT CARRIED AT ALL.
func TestARenderOmitsAFailedCallsErrorAndCarriesNoReadResult(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("e", 900)
	got := FormatCalls([]Call{
		{Name: "get", Result: long},
		{Name: "post", Failed: true, Result: long},
	}, Format(nil))
	if strings.Count(got, textcut.Omitted(long)) != 1 || strings.Contains(got, long) {
		t.Errorf("want the failed call's error alone, by its size:\n%s", got)
	}
}

// A NON-STRING VALUE PAST THE BUDGET IS OMITTED BY ITS JSON; under it, it keeps
// its native type.
func TestALargeObjectArgumentIsOmittedByItsJSON(t *testing.T) {
	t.Parallel()
	big := map[string]any{"rows": strings.Split(strings.Repeat("row,", 100), ",")}
	got := FormatCalls([]Call{{Name: "upsert", Args: map[string]any{"payload": big, "n": 3}}}, Format(nil))
	if !strings.Contains(got, textcut.Omitted(marshal(big))) || !strings.Contains(got, `"n":3`) {
		t.Fatalf("want the object by its JSON's size and the number as itself: %s", got)
	}
}

// A PRIOR ROUND'S OUTPUT RENDERS WHOLE, never from either end: it is the draft
// the next round exists to revise, and a cut draft reads as the whole draft.
//
// Mutation: bound the produced text (textcut.Ellipsis), and the draft's end is
// lost.
func TestAPriorRoundsOutputRendersWhole(t *testing.T) {
	t.Parallel()
	produced := strings.Repeat("the draft goes on ", 2000) + "\nTHE DRAFT ENDS HERE."
	if whole := RenderIterations([]Iteration{{Iteration: 1, Text: produced}}); !strings.Contains(whole, "Produced: "+produced) {
		t.Error("a round's output was cut")
	}
}
