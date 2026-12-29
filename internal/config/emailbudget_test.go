package config_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// AN EMAIL BUDGET IS REFUSED FOR WHAT A TOKEN BUDGET IS REFUSED FOR, IN ITS WORDS, but for
// what is counted and for the default that a direction without a figure has: in both
// directions, wherever one is written, and through both doors a document comes in by.
//
// Mutation: read a direction by a decoder of its own, leave one of the places out of
// config's validateEmailBudgets, the seats inside a unit among them, or hand one direction
// the other's words.
func TestAnEmailBudgetIsRefusedAsATokenBudgetIs(t *testing.T) {
	t.Parallel()
	type refusal struct {
		below, kind, says string
		line              int
	}
	// refusalsOf is what doc is refused for, each told from the budget at at on.
	refusalsOf := func(doc, at string) []refusal {
		_, err := config.ParseCompany([]byte("name: Acme\n" + doc + "\n"))
		var out []refusal
		for _, p := range config.Problems(err) {
			below, inside := strings.CutPrefix(p.Path, at)
			if !inside {
				t.Fatalf("%s is refused at %s, want only what is wrong at %s", doc, p.Path, at)
			}
			out = append(out, refusal{below, p.Kind, strings.TrimPrefix(p.Message, p.Path+": "), p.Line})
		}
		return out
	}
	for _, way := range []struct {
		key        string
		day, month int
	}{{"received", 200, 4000}, {"sent", 1000, 20000}} {
		words := strings.NewReplacer("token_budget", way.key, "token", "email",
			"40000000", strconv.Itoa(way.month), "2000000", strconv.Itoa(way.day))
		for _, value := range []string{"10000000", "0", "-3", "[1, 2]", "lots", "{dya: 5}",
			"{day: many}", "{day: 0}", "{week: -5}", "{day: 3, month: 0}"} {
			want := refusalsOf("token_budget: "+value, "token_budget")
			if len(want) == 0 {
				t.Fatalf("token_budget: %s is admitted, so it shows nothing", value)
			}
			for i := range want {
				want[i].says = words.Replace(want[i].says)
				if want[i].kind == "out_of_range" {
					want[i].says += ", or for the default where no other window has one"
				}
			}
			for place, doc := range map[string]string{
				"email.budget":          "email: {budget: {%s: %s}}",
				"email.seat_budget":     "email: {seat_budget: {%s: %s}}",
				"roles[0].email_budget": "roles: [{name: Dev, email_budget: {%s: %s}}]",
				"units[0].children[0].roles[0].email_budget": "units: [{name: Eng, id: eng, children: " +
					"[{name: Web, id: web, roles: [{name: Dev, email_budget: {%s: %s}}]}]}]",
			} {
				got := refusalsOf(fmt.Sprintf(doc, way.key, value), place+"."+way.key)
				if !slices.Equal(got, want) {
					t.Errorf("%s.%s: %s is refused as\n%+v\nwant\n%+v", place, way.key, value, got, want)
				}
			}
		}
		for _, value := range []string{`10000000`, `0`, `[1, 2]`, `"lots"`, `{"day": "many"}`} {
			_, twin := config.DecodeCompany([]byte(`{"name": "Acme", "token_budget": ` + value + `}`))
			_, err := config.DecodeCompany([]byte(`{"name": "Acme", "email": {"budget": {"` + way.key + `": ` + value + `}}}`))
			if twin == nil || err == nil || err.Error() != words.Replace(twin.Error()) {
				t.Errorf("stored, %s: %s is refused as\n%v\nwant the words of\n%v", way.key, value, err, twin)
			}
		}
	}
}

// A BUDGET THAT DOESN'T SAY WHICH EMAILS IT COUNTS IS TOLD WHAT TO WRITE, wherever it
// stands: one written as a budget of tokens is, a number or its windows, and any other
// shape. Another name is told that no setting has it, and a null budget is one left out.
//
// Mutation: hand config's budget to the strict decoder as it comes.
func TestAnEmailBudgetSaysWhichEmailsItCounts(t *testing.T) {
	t.Parallel()
	for place, doc := range map[string]string{
		"email.budget":          "email: {budget: %s}",
		"email.seat_budget":     "email: {seat_budget: %s}",
		"roles[0].email_budget": "roles: [{name: Dev, email_budget: %s}]",
	} {
		refused := func(value string) []config.Problem {
			_, err := config.ParseCompany([]byte("name: Acme\n" + fmt.Sprintf(doc, value) + "\n"))
			return config.Problems(err)
		}
		for _, value := range []string{"200", "lots", "[1, 2]", "{day: 200}", "{month: }", "{sent: {day: 5}, week: 9}"} {
			problems := refused(value)
			oneProblem(t, problems, place, "shape", "write its ceilings under `received`, `sent` or both, "+
				"e.g. `{received: {day: 200}, sent: {day: 1000}}`")
			if len(problems) == 1 && problems[0].Line != 2 {
				t.Errorf("%s: %s is refused at line %d, want 2", place, value, problems[0].Line)
			}
		}
		oneProblem(t, refused("{outgoing: {day: 5}}"), place+".outgoing", "unknown_field", "Check the spelling")
		oneProblem(t, refused("{received: day}"), place+".received", "shape", "received must be a mapping of ceilings")
		for _, value := range []string{"", "{}", "{sent: {day: 5}}", "{sent: {day: }, received: }"} {
			if problems := refused(value); len(problems) > 0 {
				t.Errorf("%s: %q is refused: %+v", place, value, problems)
			}
		}
	}
	anchored := parsed(t, "name: Acme\nemail: {budget: &all {sent: {day: 5}}, seat_budget: *all}")
	if got := anchored.Email.SeatBudget; got.Sent.Day == nil || !reflect.DeepEqual(got, anchored.Email.Budget) {
		t.Errorf("a budget named twice is read as %+v, want %+v", got, anchored.Email.Budget)
	}
}

// EACH DIRECTION IS HELD TO THE NEAREST BUDGET THAT HAS A FIGURE FOR IT, AS A WHOLE: an
// agent's own role, else every agent's, else the default, and the company to its own or
// the default. One with no figure is none, however it is written, so nothing that takes a
// figure away, and no line left unfinished, lifts a limit.
//
// Mutation: let a direction with a figure keep the windows of its default, let one with
// none lift the limit, take both directions from whichever budget is there, or give one
// agent's budget to every one.
func TestAnEmailBudgetIsAnsweredByTheNearestThatIsWritten(t *testing.T) {
	t.Parallel()
	type ceilings = map[period.Period]int
	var (
		company = config.EmailCeilings{Received: ceilings{period.Day: 200}, Sent: ceilings{period.Day: 1000}}
		agents  = config.EmailCeilings{Sent: ceilings{period.Day: 100}}
	)
	for name, tc := range map[string]struct {
		email, own    string
		company, seat config.EmailCeilings
	}{
		"nothing written":         {"", "", company, agents},
		"empty blocks":            {"{budget: {}, seat_budget: {}}", "{}", company, agents},
		"directions left at null": {"{budget: {received: , sent: }, seat_budget: {sent: }}", "{sent: }", company, agents},
		"directions left empty":   {"{budget: {received: {}, sent: {}}, seat_budget: {received: {}, sent: {}}}", "{received: {}, sent: {}}", company, agents},
		"figures left out":        {"{budget: {received: {month: }, sent: {day: }}, seat_budget: {sent: {day: , week: }}}", "{sent: {day: }}", company, agents},
		"the company's own week":  {"{budget: {received: {week: 500}}}", "", config.EmailCeilings{Received: ceilings{period.Week: 500}, Sent: company.Sent}, agents},
		"every agent's received":  {"{seat_budget: {received: {day: 80}}}", "", company, config.EmailCeilings{Received: ceilings{period.Day: 80}, Sent: agents.Sent}},
		"every agent's month":     {"{seat_budget: {sent: {month: 500}}}", "", company, config.EmailCeilings{Sent: ceilings{period.Month: 500}}},
		"one agent's own sent": {"{seat_budget: {received: {day: 80}, sent: {day: 5}}}", "{sent: {day: 150, month: 2000}}", company,
			config.EmailCeilings{Received: ceilings{period.Day: 80}, Sent: ceilings{period.Day: 150, period.Month: 2000}}},
		"one agent's own left empty": {"{seat_budget: {received: {day: 80}, sent: {day: 5}}}", "{received: {}, sent: {day: }}", company,
			config.EmailCeilings{Received: ceilings{period.Day: 80}, Sent: ceilings{period.Day: 5}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := "name: Acme\nemail: " + tc.email + "\nunits: [{name: Eng, id: eng, roles: [{name: Dev, email_budget: " + tc.own +
				"}]}]\nroles: [{name: Ops}, {name: Lee, handle: lee, kind: human}]\n"
			c := parsed(t, doc)
			if problems := config.Problems(c.Validate()); len(problems) > 0 {
				t.Fatalf("refused for %+v", problems)
			}
			if got := c.EmailCeilings(); !sameCeilings(got, tc.company) {
				t.Errorf("the company is held to %v, want %v", got, tc.company)
			}
			if got := c.SeatEmailCeilings("dev"); !sameCeilings(got, tc.seat) {
				t.Errorf("the agent is held to %v, want %v", got, tc.seat)
			}
			c.Units[0].Roles[0].EmailBudget = config.EmailBudget{}
			every := c.SeatEmailCeilings("dev")
			for _, handle := range []string{"ops", "lee", "nobody"} {
				if got := c.SeatEmailCeilings(handle); !sameCeilings(got, every) {
					t.Errorf("%s is held to %v, want every agent's %v", handle, got, every)
				}
			}
		})
	}
}

// WHOEVER HAS TO RAISE A LIMIT IS TOLD WHERE IT STANDS: at the agent's role where that has a figure
// for this direction, and otherwise at every agent's, also where the default holds.
//
// Mutation: say that a direction without a figure is the role's own.
func TestTheSettingOfAnEmailBudgetIsNamed(t *testing.T) {
	t.Parallel()
	c := parsed(t, "name: Acme\nemail: {seat_budget: {received: {day: 9}}}\n"+
		"roles: [{name: Dev, email_budget: {sent: {week: 5}, received: {}}}, {name: Ops}]")
	for _, tc := range []struct {
		handle, direction, key string
		own                    bool
	}{
		{"", "received", "email.budget.received", true},
		{"", "sent", "email.budget.sent", true},
		{"dev", "sent", "email_budget.sent", true},
		{"dev", "received", "email.seat_budget.received", false},
		{"ops", "sent", "email.seat_budget.sent", false},
		{"gone", "sent", "email.seat_budget.sent", false},
	} {
		if key, own := c.EmailBudgetKey(tc.handle, tc.direction); key != tc.key || own != tc.own {
			t.Errorf("%q, %s: %s, own %t; want %s, %t", tc.handle, tc.direction, key, own, tc.key, tc.own)
		}
	}
}

// sameCeilings is whether a and b hold both directions to the same, no limit told from a
// limit on no window.
func sameCeilings(a, b config.EmailCeilings) bool {
	return maps.Equal(a.Received, b.Received) && maps.Equal(a.Sent, b.Sent) &&
		(a.Received == nil) == (b.Received == nil) && (a.Sent == nil) == (b.Sent == nil)
}

// THE SETTINGS AND THE PAGES NAME THE DEFAULTS THAT APPLY, so nobody plans on a figure that is not
// the one an agent is held to.
//
// Mutation: change one of config's defaults, or its figure in a description or on a page.
func TestTheEmailSettingsNameTheirDefaults(t *testing.T) {
	t.Parallel()
	c := parsed(t, "name: Acme\nroles: [{name: Dev}]")
	company, seat := c.EmailCeilings(), c.SeatEmailCeilings("dev")
	received, sent, each := company.Received[period.Day], company.Sent[period.Day], seat.Sent[period.Day]
	for field, says := range map[string]string{
		"Budget":     fmt.Sprintf("%d received and %d sent a day", received, sent),
		"SeatBudget": fmt.Sprintf("%d sent a day, and no limit on what an agent receives", each),
	} {
		f, _ := reflect.TypeFor[config.Email]().FieldByName(field)
		if desc := f.Tag.Get("desc"); !strings.Contains(desc, says) {
			t.Errorf("%s says %q, want it to name %q", field, desc, says)
		}
	}
	for page, says := range map[string][]string{
		"docs/getting-started/configuration.md": {
			fmt.Sprintf("| `budget` | %d received and %d sent a day |", received, sent),
			fmt.Sprintf("| `seat_budget` | %d sent a day |", each),
		},
		"docs/guides/email.md": {
			fmt.Sprintf("receives %d emails a day and sends %d, and each agent sends %d.", received, sent, each),
			fmt.Sprintf(" of %d, but begins at", received), // what one firm has of it (internal/email/book)
		},
	} {
		raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(page)))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range says {
			if !strings.Contains(string(raw), want) {
				t.Errorf("%s doesn't say %q", page, want)
			}
		}
	}
	if seat.Received != nil {
		t.Errorf("an agent may receive %v, want no limit of its own", seat.Received)
	}
}

// AN EMAIL BUDGET SURVIVES EVERY FORM A REVISION TAKES, every window of it.
//
// Mutation: give a window or a direction one name in YAML and another in JSON.
func TestAnEmailBudgetSurvivesTheStoreAndExport(t *testing.T) {
	t.Parallel()
	original := parsed(t, "name: Acme\nemail: {budget: {received: {day: 7, month: 90}, sent: {week: 8}}, "+
		"seat_budget: {received: {week: 5}}}\nroles: [{name: Dev, email_budget: {received: {month: 6}, sent: {day: 3}}}]\n")
	same := func(c *config.Company, via string) {
		if !reflect.DeepEqual(c.Email, original.Email) || !reflect.DeepEqual(c.Roles[0].EmailBudget, original.Roles[0].EmailBudget) {
			t.Errorf("%s: %+v and %+v, want %+v and %+v", via, c.Email, c.Roles[0].EmailBudget,
				original.Email, original.Roles[0].EmailBudget)
		}
	}
	same(original.Redact(), "the redacted read")
	stored, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := config.DecodeCompany(stored)
	if err != nil {
		t.Fatal(err)
	}
	same(decoded, "the stored form")
	exported, err := config.EncodeCompanyYAML(original)
	if err != nil {
		t.Fatal(err)
	}
	same(parsed(t, string(exported)), "the export")
}

// A LIMIT ON EMAILS THAT CAN NEVER REFUSE ONE IS WARNED ABOUT, AT ITS OWN KEY, as one on
// tokens is: within its own budget, and an agent's against what the company is held to,
// a default it never wrote included.
//
// Mutation: judge an agent's limit against what the company wrote alone or against the
// other direction's, or leave the seats inside a unit out.
func TestALimitOnEmailsThatCanNeverRefuseIsWarnedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ doc, path, seat, item, says string }{
		"the company's day at its week": {"email: {budget: {sent: {day: 500, week: 500}}}", "email.budget.sent.day", "",
			"company daily limit on sent emails", "sent.day (500) is at or above sent.week (500), so it can never refuse an email"},
		"every agent's month its days never fill": {"email: {seat_budget: {received: {day: 10, month: 310}}}", "email.seat_budget.received.month", "",
			"every agent's monthly limit on received emails", "received.month (310) can never refuse an email: the longest month is 31 days"},
		"every agent's day at the company's default": {"email: {seat_budget: {sent: {day: 1000}}}", "email.seat_budget.sent.day", "",
			"every agent's daily limit on sent emails", "email.seat_budget.sent.day (1000) is at or above the company's (1000), so it can never refuse an agent an email: every email an agent sends is the company's too, so the company's ceiling is reached first. Lower it below 1000"},
		"one agent's day above the company's default": {"roles: [{name: Dev, email_budget: {received: {day: 201}}}]", "roles[0].email_budget.received.day", "dev",
			"daily limit on received emails", `seat "dev"'s email_budget.received.day (201) is at or above the company's (200), so it can never refuse this seat an email: every email this seat receives is the company's too`},
		"one agent's day above the company's month": {"email: {budget: {sent: {month: 90}}}\nunits: [{name: Eng, id: eng, roles: [{name: Dev, email_budget: {sent: {day: 95}}}]}]",
			"units[0].roles[0].email_budget.sent.day", "dev", "daily limit on sent emails",
			"at or above the company's email.budget.sent.month (90), and a day lies inside one month"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			found := emailWarnings(t, tc.doc)
			if len(found) != 1 {
				t.Fatalf("warnings = %+v, want one at %s", found, tc.path)
			}
			w := found[0]
			if w.Path != tc.path || w.Kind != config.WarningAdvisory || w.Seat != tc.seat || w.Item != tc.item ||
				!strings.Contains(w.Message, tc.says) {
				t.Errorf("warning = %+v, want one at %s about %q, saying %q", w, tc.path, tc.item, tc.says)
			}
		})
	}
	for _, quiet := range []string{
		"email: {budget: {sent: {day: 50}}}",          // every agent's default is above it, and nobody wrote that
		"email: {seat_budget: {sent: {day: 999}}}",    // one under
		"email: {seat_budget: {received: {day: 80}}}", // holds
		"email: {budget: {sent: {month: 90000}}, seat_budget: {sent: {day: 5000}}}",
		"roles: [{name: Dev, email_budget: {sent: {day: 150}}}]",
	} {
		if found := emailWarnings(t, quiet); len(found) > 0 {
			t.Errorf("%s: warned about a limit that can refuse: %+v", quiet, found)
		}
	}
}

// emailWarnings is what the company of doc is warned of about emails.
func emailWarnings(t *testing.T, doc string) []config.Warning {
	t.Helper()
	c, err := config.ParseCompany([]byte("name: Acme\n" + doc + "\n"))
	if err != nil {
		t.Fatalf("%s: refused, not warned about: %v", doc, err)
	}
	var found []config.Warning
	for _, w := range c.AdvisoryWarnings() {
		if strings.Contains(w.Path, "email") {
			found = append(found, w)
		}
	}
	return found
}

// A PERSON'S SEAT CARRIES NO EMAIL BUDGET, whatever it says, and is told that alone. An
// empty one limits nothing and is none.
//
// Mutation: hold a person's budget to a budget's rules as well.
func TestAPersonsEmailBudgetIsRefusedOnce(t *testing.T) {
	t.Parallel()
	const person = "name: Acme\nroles: [{name: Lee, handle: lee, kind: human, email_budget: %s}]"
	for _, value := range []string{"{sent: {day: 5}}", "{received: {day: 0}}"} {
		problems := config.Problems(parsed(t, fmt.Sprintf(person, value)).Validate())
		oneProblem(t, problems, "roles[0].email_budget", "conflict", "only agents have an address")
	}
	for _, value := range []string{"", "{}", "{sent: }", "{sent: {}}"} {
		if problems := config.Problems(parsed(t, fmt.Sprintf(person, value)).Validate()); len(problems) > 0 {
			t.Errorf("email_budget: %q on a person's seat is refused: %+v", value, problems)
		}
	}
}
