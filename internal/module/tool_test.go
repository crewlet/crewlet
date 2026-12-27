package module_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// refund is a tool from the second level on, whose every call an administrator allows.
const refund = `  refund:
    about: Give a customer their money back.
    from: operate
    args:
      ticket: {about: The ticket}
      note: {about: What the customer reads, optional: true}
    asks: {for: spend, to: "refund ticket {args.ticket}", final: true}
    post: "{company.url}/api/tickets/{args.ticket}/refunds"
    json: {note: "{args.note}"}
`

// WHO HAS A TOOL, AND WHETHER SOMEBODY IS ASKED FIRST, are the file's to say. A tool that
// says neither is every agent's and is called at once.
func TestAToolSaysWhoHasItAndWhomItAsks(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(levelled(t) + refund))
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := d.Tool("refund")
	if a := tool.Asks; a == nil || a.For != growth.ClassSpend || a.To.String() != "refund ticket {args.ticket}" || !a.Final {
		t.Errorf("it asks %+v", a)
	}
	for level, has := range map[string]bool{"": false, "read": false, "operate": true, "admin": true, "owner": false} {
		if got := d.AtLeast(level, tool.From); got != has {
			t.Errorf("an agent of the level %q has it: %v, want %v", level, got, has)
		}
	}
	report, _ := d.Tool("report")
	if report.Asks != nil || !d.AtLeast("", report.From) {
		t.Errorf("a tool that says nothing of either asks %+v, from %q on", report.Asks, report.From)
	}
	for level, label := range map[string]string{"": "Read", "operate": "Operate", "owner": "owner"} {
		if got := d.LevelLabel(level); got != label {
			t.Errorf("the level %q is called %q, want %q", level, got, label)
		}
	}
	bare, err := module.Parse([]byte(moduletest.Desk))
	if err != nil {
		t.Fatal(err)
	}
	if !bare.AtLeast("", "") {
		t.Error("where there are no levels an agent has no tools")
	}
}

// WHAT AN ADMINISTRATOR IS ASKED HOLDS TOGETHER, or the file is refused: the question is
// always whole, and what is allowed is always one request that changes something.
func TestAToolThatAsksWronglyIsRefused(t *testing.T) {
	t.Parallel()
	const (
		asks = `    asks: {for: spend, to: "refund ticket {args.ticket}", final: true}` + "\n"
		post = "    post: \"{company.url}/api/tickets/{args.ticket}/refunds\"\n    json: {note: \"{args.note}\"}\n"
	)
	to := func(text string) []string { return []string{"refund ticket {args.ticket}", text} }
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"a level there is none of":      {[]string{"from: operate", "from: owner"}, `is from the level "owner" on, which is none of the levels`},
		"a reason there is none of":     {[]string{"for: spend", "for: fun"}, `is "fun": choose "public", "spend" or "admin"`},
		"no reason":                     {[]string{"for: spend, ", ""}, `asks needs "for"`},
		"no question":                   {[]string{asks, "    asks: {for: spend}\n"}, `asks needs "to"`},
		"a sentence":                    {to("refund ticket {args.ticket}."), `ends in "."`},
		"a whole question":              {to("refund ticket {args.ticket}?"), `ends in "?"`},
		"what may not be said":          {to("refund it with {args.note}"), "names {args.note}, which may have no value"},
		"what nobody says":              {to("refund {args.customer}"), "names {args.customer}, which is none of its arguments"},
		"what the connection holds":     {to("refund as {company.owner}"), "names {company.owner}, which nothing here fills"},
		"a read":                        {[]string{post, "    get: \"{company.url}/api/tickets/{args.ticket}\"\n"}, "asks before a GET, which changes nothing"},
		"a search":                      {[]string{post, "    writes: false\n" + post}, "says writes beside asks"},
		"the argument the engine gives": {[]string{"      note: {about", "      reason: {about: Why}\n      note: {about"}, "has an argument called reason"},
	} {
		file := refund
		for i := 0; i+1 < len(c.replace); i += 2 {
			if n := strings.Count(file, c.replace[i]); n != 1 {
				t.Fatalf("%s: %q stands there %d times", name, c.replace[i], n)
			}
			file = strings.Replace(file, c.replace[i], c.replace[i+1], 1)
		}
		_, err := module.Parse([]byte(levelled(t) + file))
		if _, ok := errors.AsType[*module.Invalid](err); !ok || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: it says %v, want %q", name, err, c.want)
		}
	}
	if _, err := module.Parse([]byte(moduletest.Desk + refund)); err == nil || !strings.Contains(err.Error(), "is none of the levels") {
		t.Errorf("a level where there are none: %v", err)
	}
	programmed := strings.Replace(levelled(t), "\nhosts:", "\nprogram: {protocol: 1}\nhosts:", 1) +
		strings.Replace(refund, post, "    by: program\n    writes: true\n", 1)
	if _, err := module.Parse([]byte(programmed)); err == nil || !strings.Contains(err.Error(), "only a tool with a request of its own can") {
		t.Errorf("a program's tool that asks: %v", err)
	}
}
