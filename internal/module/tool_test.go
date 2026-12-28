package module_test

import (
	"encoding/json"
	"errors"
	"reflect"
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
    asks: {for: admin, to: "refund ticket {args.ticket}", final: true}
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
	if a := tool.Asks; a == nil || a.For != growth.ClassAdmin || a.To.String() != "refund ticket {args.ticket}" || !a.Final {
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
		asks = `    asks: {for: admin, to: "refund ticket {args.ticket}", final: true}` + "\n"
		post = "    post: \"{company.url}/api/tickets/{args.ticket}/refunds\"\n    json: {note: \"{args.note}\"}\n"
	)
	to := func(text string) []string { return []string{"refund ticket {args.ticket}", text} }
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"a level there is none of":      {[]string{"from: operate", "from: owner"}, `is from the level "owner" on, which is none of the levels`},
		"a reason there is none of":     {[]string{"for: admin", "for: fun"}, `is "fun": choose "public", "spend" or "admin"`},
		"no reason":                     {[]string{"for: admin, ", ""}, `asks needs "for"`},
		"no question":                   {[]string{asks, "    asks: {for: admin}\n"}, `needs "to" in asks`},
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
}

// A PROGRAM SAYS OF EACH CALL what it does and whether it can be undone, so the file does
// not, and only says how much may be asked for. That what asks changes something goes
// without saying.
func TestAProgramsToolMayAsk(t *testing.T) {
	t.Parallel()
	file := strings.Replace(levelled(t), "\nhosts:", "\nprogram: {protocol: 1}\nhosts:", 1) + `  move:
    about: Move a ticket.
    args: {ticket: {about: The ticket}}
    from: operate
    by: program
    asks: {for: admin}
`
	d, err := module.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	if move, _ := d.Tool("move"); move.Asks == nil || move.Asks.For != growth.ClassAdmin || !move.Asks.To.IsZero() || !move.Request.Writes ||
		move.From != "operate" {
		t.Errorf("it is read as %+v, which asks %+v", move, move.Asks)
	}
	for says, change := range map[string][2]string{
		"its program says both of each call": {"{for: admin}", "{for: admin, final: true}"},
		"says to or final in asks":           {"{for: admin}", `{for: admin, to: "move it"}`},
		"says writes beside asks":            {"    by: program\n", "    by: program\n    writes: true\n"},
		"has a request of its own":           {"    by: program\n", "    by: program\n    post: \"{company.url}/api/moves\"\n"},
	} {
		if _, err := module.Parse([]byte(strings.Replace(file, change[0], change[1], 1))); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("it is taken with %q, or not told that it %s: %v", change[1], says, err)
		}
	}
}

// AN ARGUMENT IS WHAT ITS KIND SAYS, however the agent spelled it, and one that is no
// spelling of its kind stays as it is, for the check of the call to refuse.
//
// Mutation: hand each on as it came, and a program reads a text where its module has a list.
func TestAnArgumentIsReadAsItsKind(t *testing.T) {
	t.Parallel()
	none := map[string]any{}
	for kind, c := range map[module.ArgKind][][2]any{
		module.ArgText: {{"12", "12"}, {json.Number("12.50"), "12.50"}, {12.0, "12"}, {true, "true"}, {"", ""}, {none, none}},
		module.ArgNumber: {{"90", json.Number("90")}, {" +5 ", json.Number("5")}, {"0.5", 0.5}, {"9007199254740993", json.Number("9007199254740993")},
			{json.Number("9007199254740993"), json.Number("9007199254740993")}, {json.Number("1.50"), json.Number("1.50")}, {2.0, 2.0},
			{"soon", "soon"}, {"", ""}, {true, true}},
		module.ArgToggle: {{true, true}, {false, false}, {"true", "true"}},
		module.ArgList: {{"eu", []any{"eu"}}, {"eu, urgent", []any{"eu", "urgent"}}, {[]any{"b, c", 7.0, "b, c", ""}, []any{"b, c", "7", "b, c", ""}},
			{"", []any{}}, {none, none}},
		module.ArgFile:  {{"artifact:7f3a/shots/phone.png", "artifact:7f3a/shots/phone.png"}},
		module.ArgFiles: {{"artifact:7f3a/a.png, artifact:7f3a/b.png", []any{"artifact:7f3a/a.png", "artifact:7f3a/b.png"}}},
	} {
		tool := module.Tool{Args: []module.Arg{{Name: "a", Kind: kind}, {Name: "left_out", Kind: kind}}}
		for _, v := range c {
			args := map[string]any{"a": v[0], module.AskReason: 7.0}
			if got := tool.Given(args); !reflect.DeepEqual(got, map[string]any{"a": v[1], module.AskReason: 7.0}) {
				t.Errorf("%#v for a %s is read as %#v, want %#v", v[0], kind, got["a"], v[1])
			}
			if !reflect.DeepEqual(args["a"], v[0]) {
				t.Errorf("what the agent gave for a %s has become %#v", kind, args["a"])
			}
		}
	}
}

// ONLY A PLAN SENDS A FILE: it says which request has it, and it is what an administrator is
// asked about. So no other tool takes one.
//
// Mutation: take one for any tool, and an agent names a file that nothing asks about or
// nothing sends.
func TestOnlyAPlannedCallTakesAFile(t *testing.T) {
	t.Parallel()
	const one, more = "picture: {about: What it shows, kind: file}", "more: {about: More of them, kind: files, optional: true}"
	for kind, left := range map[module.ArgKind]string{module.ArgFile: more, module.ArgFiles: one} {
		file := strings.NewReplacer(", "+left, "").Replace(moduletest.Pictures())
		d, err := module.Parse([]byte(file))
		if err != nil {
			t.Fatal(err)
		}
		attach, _ := d.Tool("attach")
		report, _ := d.Tool("report")
		if a := attach.Args[1]; len(attach.Args) != 2 || a.Kind != kind || !attach.TakesFile() || report.TakesFile() {
			t.Errorf("a %s is read as %+v, which takes a file: %t; the report does: %t", kind, a, attach.TakesFile(), report.TakesFile())
		}
		const says = "tools.attach takes a file, which only the plan of a program can send: it needs by: program and asks"
		for name, change := range map[string][2]string{
			"it asks nobody":      {"    asks: {for: public}\n", "    writes: true\n"},
			"no program plans it": {"    by: program\n    asks: {for: public}\n", "    asks: {for: public, to: attach it}\n    post: \"{company.url}/api/files\"\n"},
			"it only calls":       {"    by: program\n    asks: {for: public}\n", "    post: \"{company.url}/api/files\"\n"},
		} {
			if _, err := module.Parse([]byte(strings.Replace(file, change[0], change[1], 1))); err == nil || !strings.Contains(err.Error(), says) {
				t.Errorf("for %s where %s, it says %v", kind, name, err)
			}
		}
	}
}
