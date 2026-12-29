package module

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"
)

func shapeOf(pattern string) *Shape {
	return &Shape{Pattern: regexp.MustCompile(`\A(?:` + pattern + `)\z`), source: `(?:` + pattern + `)`}
}

// THE TWO SIDES ARE HELD BY ONE FILE: the patterns of the published modules'
// settings, each with a value that fits and one that doesn't. Here the engine
// takes and refuses them and writes what a browser is given; wrongForm.test.ts
// has that take and refuse the same two.
func TestAPatternForTheBrowserIsTheOneItsSuiteRuns(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/browserpatterns.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Pattern, Browser, Fits, Wrong string }
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no patterns to hold")
	}
	for _, c := range cases {
		s := shapeOf(c.Pattern)
		if !s.Pattern.MatchString(c.Fits) || s.Pattern.MatchString(c.Wrong) {
			t.Errorf("%s has to take %q and refuse %q", c.Pattern, c.Fits, c.Wrong)
		}
		if got := s.InBrowser(); got == "" || got != c.Browser {
			t.Errorf("%s is sent as\n%s\nand the file has\n%s", c.Pattern, got, c.Browser)
		}
	}
}

// WHAT A BROWSER COULD TAKE VERY LONG OVER, or reads otherwise, is left to the save.
func TestAPatternABrowserIsNotGiven(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{
		`([a-z]+)+`, `(a|aa)*`, `(a?){20}`, `((-[a-z]+)?x)+`, // more ways with every turn
		`[a-z]+(/[a-z]+)*`, // harmless, and the price of a rule this short
		`\bacme`, `acme$`, `.+`, `(?i:acme)`,
	} {
		if got := shapeOf(pattern).InBrowser(); got != "" {
			t.Errorf("%s is sent as %s", pattern, got)
		}
	}
	if got := (*Shape)(nil).InBrowser(); got != "" {
		t.Errorf("no shape is sent as %s", got)
	}
}
