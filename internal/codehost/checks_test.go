package codehost_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/codehost"
)

// report is one report, of who by.
func report(name, by string, result codehost.Result) codehost.Report {
	return codehost.Report{Name: name, By: by, Result: result}
}

// A CHECK STANDS AS THE WORST THAT ANYBODY IT TAKES SAYS OF IT, since a host blocks a
// merge on any of them, and one that a reporter may have said something about where the
// account can't look is unread, which is not the same as reported by nobody.
//
// Mutation: let one reporter's pass outweigh another's failure, or leave out what the
// account may not read, and a merge that CI never passed is allowed.
func TestACheckStandsAsTheWorstAnybodySays(t *testing.T) {
	t.Parallel()
	runs, statuses := codehost.Unread{Needs: "Checks"}, codehost.Unread{Needs: "Commit statuses", Unnamed: true}
	for _, tc := range []struct {
		name    string
		by      string
		reports []codehost.Report
		unread  []codehost.Unread
		want    codehost.Standing
	}{
		{"nobody reported it", "", nil, nil, codehost.CheckMissing},
		{"another check's report", "", []codehost.Report{report("lint", "7", codehost.Passed)}, nil, codehost.CheckMissing},
		{"in another case", "", []codehost.Report{report("CI", "7", codehost.Passed)}, nil, codehost.CheckMissing},
		{"passed", "", []codehost.Report{report("ci", "7", codehost.Passed)}, nil, codehost.CheckPassed},
		{"passed by somebody unnamed", "", []codehost.Report{report("ci", "", codehost.Passed)}, nil, codehost.CheckPassed},
		{"skipped, which a host lets stand", "", []codehost.Report{report("ci", "7", codehost.Skipped)}, nil,
			codehost.CheckPassed},
		{"passed by one and failed by another", "", []codehost.Report{report("ci", "7", codehost.Passed),
			report("ci", "8", codehost.Failed)}, nil, codehost.CheckFailed},
		{"passed by one and running at another", "", []codehost.Report{report("ci", "7", codehost.Passed),
			report("ci", "", codehost.Pending)}, nil, codehost.CheckPending},
		{"failed by one and running at another", "", []codehost.Report{report("ci", "7", codehost.Pending),
			report("ci", "8", codehost.Failed)}, nil, codehost.CheckFailed},
		{"passed as far as could be read", "", []codehost.Report{report("ci", "7", codehost.Passed)},
			[]codehost.Unread{statuses}, codehost.CheckUnread},
		{"failed as far as could be read", "", []codehost.Report{report("ci", "7", codehost.Failed)},
			[]codehost.Unread{statuses}, codehost.CheckFailed},
		{"bound, by its reporter", "7", []codehost.Report{report("ci", "7", codehost.Passed),
			report("ci", "8", codehost.Failed)}, nil, codehost.CheckPassed},
		{"bound, by another", "7", []codehost.Report{report("ci", "8", codehost.Passed)}, nil, codehost.CheckMissing},
		{"bound, by somebody unnamed", "7", []codehost.Report{report("ci", "", codehost.Passed)}, nil,
			codehost.CheckMissing},
		{"bound, where only what is unnamed is unread", "7", []codehost.Report{report("ci", "7", codehost.Passed)},
			[]codehost.Unread{statuses}, codehost.CheckPassed},
		{"bound, where its reporter's are unread", "7", nil, []codehost.Unread{runs}, codehost.CheckUnread},
	} {
		got := codehost.Checks{Required: []codehost.Required{{Name: "ci", By: tc.by}}, Reports: tc.reports,
			Unread: tc.unread}.Judge(nil)
		if len(got) != 1 || got[0].Standing != tc.want {
			t.Errorf("%s: stands as %+v, want %s", tc.name, got, tc.want)
		}
	}
}

// WHAT IS MISSING TO READ A CHECK IS NAMED, each permission once and none that couldn't
// have shown it anyway.
func TestAnUnreadCheckNamesWhatIsMissing(t *testing.T) {
	t.Parallel()
	got := codehost.Checks{Required: []codehost.Required{{Name: "ci"}, {Name: "ci", By: "7"}},
		Unread: []codehost.Unread{{Needs: "Checks"}, {Needs: "Commit statuses", Unnamed: true}}}.Judge(nil)
	if !slices.Equal(got[0].Unread, []string{"Checks", "Commit statuses"}) || !slices.Equal(got[1].Unread, []string{"Checks"}) {
		t.Errorf("ci from anybody needs %v and ci from one app %v", got[0].Unread, got[1].Unread)
	}
}

// A CHECK THE COMPANY DECLARES ITSELF PASSES ONLY AS ONE THAT SOMEBODY NAMED RAN AND
// PASSED: the host may enforce nothing there, so a skipped one is inconclusive and one
// that nobody signed is missing.
//
// Mutation: judge a declared check as the host judges a required one, and a check that CI
// never ran lets a delegate merge.
func TestADeclaredCheckPassesOnlyAsOneSomebodyRan(t *testing.T) {
	t.Parallel()
	c := codehost.Checks{Reports: []codehost.Report{report("ran", "7", codehost.Passed),
		report("skipped", "7", codehost.Skipped), report("skipped", "8", codehost.Pending),
		report("running", "7", codehost.Pending), report("failed", "7", codehost.Failed),
		report("failed", "8", codehost.Skipped), report("unsigned", "", codehost.Passed)},
		Unread: []codehost.Unread{{Needs: "Commit statuses", Unnamed: true}}}
	want := map[string]codehost.Standing{"ran": codehost.CheckPassed, "skipped": codehost.CheckInconclusive,
		"running": codehost.CheckPending, "failed": codehost.CheckFailed, "unsigned": codehost.CheckMissing,
		"nobody's": codehost.CheckMissing}
	got := c.Judge([]string{"ran", "skipped", "running", "failed", "unsigned", "nobody's"})
	if len(got) != len(want) {
		t.Fatalf("%d checks stand, want %d: %+v", len(got), len(want), got)
	}
	for _, k := range got {
		if k.Standing != want[k.Name] || !k.Declared {
			t.Errorf("%s stands as %s (declared %v), want %s", k.Name, k.Standing, k.Declared, want[k.Name])
		}
	}
}

// ONE NAME THAT THE HOST AND THE COMPANY BOTH REQUIRE IS TWO CHECKS, each judged by its
// own rule, as one bound to a reporter and one from anybody are. All of them come sorted,
// the same one once, and a blank name never.
func TestEachRequirementIsOneCheckInOrder(t *testing.T) {
	t.Parallel()
	c := codehost.Checks{
		Required: []codehost.Required{{Name: "lint"}, {Name: "ci", By: "7"}, {Name: " "}, {Name: "ci"}, {Name: "ci"}},
		Reports:  []codehost.Report{report("ci", "7", codehost.Skipped), report("lint", "7", codehost.Passed)},
	}
	type stands struct {
		name, by string
		declared bool
		as       codehost.Standing
	}
	var got []stands
	for _, k := range c.Judge([]string{"ci", "ci", ""}) {
		got = append(got, stands{k.Name, k.By, k.Declared, k.Standing})
	}
	want := []stands{{"ci", "", false, codehost.CheckPassed}, {"ci", "", true, codehost.CheckInconclusive},
		{"ci", "7", false, codehost.CheckPassed}, {"lint", "", false, codehost.CheckPassed}}
	if !slices.Equal(got, want) {
		t.Errorf("the checks are\n%+v, want\n%+v", got, want)
	}
}

// A WORD OFF THE WIRE IS A VALUE, and only those named are valid.
func TestTheWordsAreClosed(t *testing.T) {
	t.Parallel()
	valid := func(what string, words []string, is func(string) bool) {
		for _, w := range words {
			if !is(w) {
				t.Errorf("%s %q is not valid", what, w)
			}
		}
		if is("Passed") || is("dirty") {
			t.Errorf("a %s takes any word", what)
		}
	}
	valid("standing", texts(codehost.Standings), func(s string) bool { return codehost.Standing(s).Valid() })
	valid("result", texts(codehost.Results), func(s string) bool { return codehost.Result(s).Valid() })
	valid("state", texts(codehost.States), func(s string) bool { return codehost.State(s).Valid() })
	valid("merging", texts(codehost.Mergings), func(s string) bool { return codehost.Merging(s).Valid() })
}

// texts are words as text.
func texts[T ~string](words []T) []string {
	out := make([]string, 0, len(words))
	for _, w := range words {
		out = append(out, string(w))
	}
	return out
}
