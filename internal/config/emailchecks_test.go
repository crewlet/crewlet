package config_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// checkModels is the providers a check of email is pointed at below: three entries a
// helper can run on, one it can't, and a fleet of each kind.
const checkModels = `name: Acme
providers:
  llm:
    one: {model: sonnet}
    two: {model: haiku}
    three: {harness: opencode, model: maker/large}
    tools: {harness: codex, model: gpt}
  llm_fleets:
    both: {name: Both, members: [one, two]}
    first: {name: First, members: [one]}
    mixed: {name: Mixed, members: [tools]}
    none: {name: Nobody}
`

// EACH CHECK'S MODEL IS HELD TO THE ONE RULE OF A HELPER'S, at its own setting and whether
// or not email is on: an entry or a fleet the company has, on a harness that runs with no
// tool of its own.
//
// Mutation: hold only one of the two to it.
func TestACheckOfEmailRunsOnWhatAHelperCanRunOn(t *testing.T) {
	t.Parallel()
	for _, setting := range []string{"model", "second_model"} {
		for ref, want := range map[string]struct{ kind, says string }{
			"ghost":       {"unknown_value", `"ghost" is not a configured provider`},
			"fleet:ghost": {"unknown_value", `"fleet:ghost" names no fleet`},
			"tools":       {"conflict", "a helper runs only on a harness the engine can run with no tool of its own"},
			"fleet:mixed": {"conflict", "a helper runs only on a harness the engine can run with no tool of its own"},
		} {
			problems := emailProblems(t, checkModels+"email: {checks: {"+setting+": '"+ref+"'}}\n")
			oneProblem(t, problems, "email.checks."+setting, want.kind, want.says)
			if ref == "tools" && len(problems) == 1 && !strings.Contains(problems[0].Said, "a check of email") {
				t.Errorf("a person is told %q of %s, want it to name what the model can't run", problems[0].Said, setting)
			}
		}
		for _, ref := range []string{"one", "three", "fleet:both", "fleet:none"} {
			if problems := emailProblems(t, checkModels+"email: {checks: {"+setting+": '"+ref+"'}}\n"); len(problems) > 0 {
				t.Errorf("%s: %s is refused: %+v", setting, ref, problems)
			}
		}
	}
}

// A MODEL IS NEVER ITS OWN SECOND OPINION: whatever entry the first check could run on, the
// second can't, by itself or as a member of its fleet.
//
// Mutation: compare what is written alone, or the first members alone.
func TestTheSecondCheckSharesNoEntryWithTheFirst(t *testing.T) {
	t.Parallel()
	checks := func(first, second string) string {
		return checkModels + "email: {checks: {model: '" + first + "', second_model: '" + second + "'}}\n"
	}
	for _, tc := range []struct{ first, second, shared string }{
		{"one", "one", `"one"`},
		{"fleet:both", "fleet:both", `"fleet:both"`},
		{"fleet:none", "fleet:none", `"fleet:none"`},
		{"fleet:both", "two", `"two"`},
		{"two", "fleet:both", `"two"`},
		{"fleet:first", "fleet:both", `"one"`},
	} {
		oneProblem(t, emailProblems(t, checks(tc.first, tc.second)), "email.checks.second_model", "conflict",
			"both checks could run on "+tc.shared+":")
	}
	for _, tc := range [][2]string{{"one", "two"}, {"fleet:both", "three"}, {"fleet:first", "two"}, {"one", "fleet:none"}} {
		if problems := emailProblems(t, checks(tc[0], tc[1])); len(problems) > 0 {
			t.Errorf("%s with %s is refused: %+v", tc[0], tc[1], problems)
		}
	}
}

// A CHECK ON A FLEET WITH NO MODEL IS A CHECK THAT IS MISSING once email is on: it would
// never answer.
//
// Mutation: ask config's checkMissing for a written name alone.
func TestAFleetWithNoModelIsNoCheckOfEmail(t *testing.T) {
	t.Parallel()
	fleet := strings.Replace(emailCompany, "  sandbox:\n", "  llm_fleets:\n    none: {name: Nobody}\n  sandbox:\n", 1)
	for setting, line := range map[string]string{"model": "    model: big\n", "second_model": "    second_model: other\n"} {
		doc := strings.Replace(fleet, line, "    "+setting+": fleet:none\n", 1)
		oneProblem(t, emailProblems(t, doc), "email.checks."+setting, "missing",
			"email can't be on while the fleet Nobody has no model in it")
		if problems := emailProblems(t, strings.Replace(doc, "enabled: true", "enabled: false", 1)); len(problems) > 0 {
			t.Errorf("with email off, %s on a fleet with no model is refused: %+v", setting, problems)
		}
	}
}

// THE CHECKS' TOKENS ARE BUDGETED AS THE COMPANY'S ARE: the same refusals, at their own
// setting.
//
// Mutation: leave the budget out of config's validateEmailChecks.
func TestTheChecksTokenBudgetIsRefusedAsTheCompanysIs(t *testing.T) {
	t.Parallel()
	refusals := func(doc string) []config.Problem {
		_, err := config.ParseCompany([]byte("name: Acme\n" + doc + "\n"))
		return config.Problems(err)
	}
	for _, value := range []string{"10000000", "0", "{day: 0}", "{week: -5}", "{dya: 5}", "{day: 3, month: 0}"} {
		want, got := refusals("token_budget: "+value), refusals("email: {checks: {token_budget: "+value+"}}")
		if len(want) == 0 || len(got) != len(want) {
			t.Fatalf("token_budget: %s is refused for %+v, and the checks' for %+v", value, want, got)
		}
		for i := range want {
			below := strings.TrimPrefix(want[i].Path, "token_budget")
			says := strings.TrimPrefix(want[i].Message, want[i].Path+": ")
			if got[i].Path != "email.checks.token_budget"+below || got[i].Kind != want[i].Kind ||
				strings.TrimPrefix(got[i].Message, got[i].Path+": ") != says {
				t.Errorf("the checks' budget %s is refused as %+v, want what the company's is: %+v", value, got[i], want[i])
			}
		}
	}
	c := parsed(t, "name: Acme\nemail: {checks: {token_budget: {day: 7}}}")
	if got := c.Email.Checks.TokenBudget.Ceilings(); len(got) != 1 || got["day"] != 7 {
		t.Errorf("the checks are held to %v, want 7 a day", got)
	}
}

// WHAT MUST NEVER LEAVE IS A TEXT EVERY CHECK CAN CARRY: at most 4,000 characters, however
// many bytes they take, and never a credential. Such a text speaks of credentials, and a
// line that does may read as one, so each is refused by its number and never its words, or
// by the text where only several lines together are one.
//
// Mutation: count bytes, leave out the search for a credential, or name the first line of
// several alone.
func TestWhatMustNeverLeaveIsHeldToWhatACheckCanCarry(t *testing.T) {
	t.Parallel()
	refused := func(text string) []config.Problem {
		return emailProblems(t, "name: Acme\nemail:\n  checks:\n    never_send: "+strconv.Quote(text)+"\n")
	}
	if problems := refused(strings.Repeat("ß", config.MaxNeverSend)); len(problems) > 0 {
		t.Errorf("a text of %d characters is refused: %+v", config.MaxNeverSend, problems)
	}
	oneProblem(t, refused(strings.Repeat("ß", config.MaxNeverSend+1)), "email.checks.never_send", "out_of_range",
		fmt.Sprintf("runs to %d characters; shorten it to at most %d, since the check of every email that goes to somebody outside reads all of it",
			config.MaxNeverSend+1, config.MaxNeverSend))

	secret := "ghp_" + strings.Repeat("a1B2", 9)
	key := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat(strings.Repeat("Ab3d", 16)+"\n", 4) + "-----END RSA PRIVATE KEY-----"
	for name, tc := range map[string]struct {
		text string
		at   []string
	}{
		"prices alone":               {"Prices we have not published.\nPasswords, API keys and tokens.", nil},
		"in a text of one line":      {"Our key " + secret + " and our prices.", []string{"the text"}},
		"in lines among others":      {"Our prices.\npassword: never write one down\nWho left.\nOur key " + secret, []string{"line 2 of the text", "line 4 of the text"}},
		"over several lines at once": {"Our prices.\n" + key, []string{"the text"}},
	} {
		problems := refused(tc.text)
		var at []string
		for _, p := range problems {
			place, why, said := strings.Cut(strings.TrimPrefix(p.Message, "email.checks.never_send: conflicting settings: "), " holds what looks like a credential; ")
			if !said || p.Path != "email.checks.never_send" || p.Kind != "conflict" ||
				!strings.HasSuffix(why, "since the text reaches a model with every email that goes to somebody outside") {
				t.Errorf("%s: refused for %+v, want a credential named by its line, and who reads the text", name, p)
			}
			at = append(at, place)
		}
		if !slices.Equal(at, tc.at) {
			t.Errorf("%s: a credential is refused at %q, want %q", name, at, tc.at)
		}
		if said := fmt.Sprint(problems); strings.Contains(said, secret) || strings.Contains(said, "never write") || strings.Contains(said, "Ab3d") {
			t.Errorf("%s: the refusal repeats what it found: %s", name, said)
		}
	}
}

// NOTHING RUNS A CHECK WHILE NO AGENT HAS EMAIL, whatever the settings name: neither model
// is handed out, and the engine builds no run of either. The settings still name their
// entries, so removing one asks what becomes of the check.
//
// Mutation: leave the checks' `part` out of the helpers' list, or hand out a model without
// asking whether email is on.
func TestNoModelChecksEmailWhileNoAgentHasIt(t *testing.T) {
	t.Parallel()
	for name, doc := range map[string]string{
		"email on":  emailCompany,
		"email off": strings.Replace(emailCompany, "enabled: true", "enabled: false", 1),
	} {
		c := parsed(t, doc)
		first, firstErr := c.EmailCheckModel()
		second, secondErr := c.EmailSecondCheckModel()
		keys, on := c.HelperKeys(), len(c.HelpersOn("big"))+len(c.HelpersOn("other"))
		if c.EmailOn() {
			if first != "big" || second != "other" || firstErr != nil || secondErr != nil ||
				!slices.Equal(keys, []string{"big", "other"}) || on != 2 {
				t.Errorf("%s: the checks run on %q (%v) and %q (%v), and helpers on %q, want big and other",
					name, first, firstErr, second, secondErr, keys)
			}
		} else if first != "" || second != "" || !errors.Is(firstErr, config.ErrEmailOff) ||
			!errors.Is(secondErr, config.ErrEmailOff) || len(keys) > 0 || on > 0 {
			t.Errorf("%s: the checks run on %q (%v) and %q (%v), and helpers on %q, want nothing",
				name, first, firstErr, second, secondErr, keys)
		}
		for key, job := range map[string]config.ProviderJob{"big": config.JobEmailCheck, "other": config.JobEmailSecondCheck} {
			if !slices.ContainsFunc(c.ProviderReferences(key), func(r config.ProviderReference) bool { return r.Job == job }) {
				t.Errorf("%s: the settings that name %s are %+v, want %s among them", name, key, c.ProviderReferences(key), job)
			}
		}
	}
}

// A CHECK IS HELD TO ITS OWN RULES AGAIN WHERE ITS MODEL IS HANDED OUT, since a stored
// revision that breaks one runs. That no agent has email is said before any of them.
//
// Mutation: hand either model out without asking one of its rules.
func TestACheckThatBreaksARuleIsHandedNoModel(t *testing.T) {
	t.Parallel()
	const first, second = "    model: big\n", "    second_model: other\n"
	doc := strings.Replace(emailCompany, "  sandbox:\n",
		"    tools: {harness: codex, model: gpt}\n  llm_fleets:\n    none: {name: Nobody}\n  sandbox:\n", 1)
	for _, tc := range []struct{ line, now, says string }{
		{first, "", "email can't be on without it"},
		{first, "    model: fleet:none\n", "has no model in it"},
		{first, "    model: tools\n", "no tool of its own"},
		{second, "", "email can't be on without it"},
		{second, "    second_model: fleet:none\n", "has no model in it"},
		{second, "    second_model: tools\n", "no tool of its own"},
		{second, "    second_model: big\n", "one that agrees with itself is no second"},
	} {
		c := parsed(t, strings.Replace(doc, tc.line, tc.now, 1))
		handed := c.EmailCheckModel
		if tc.line == second {
			handed = c.EmailSecondCheckModel
		}
		got, err := handed()
		right := errors.Is(err, config.ErrEmailOff)
		if c.EmailOn() {
			right = err != nil && strings.Contains(err.Error(), tc.says)
		}
		if got != "" || !right {
			t.Errorf("with %q for %q, a check runs on %q (%v), want it refused: %q", tc.now, tc.line, got, err, tc.says)
		}
	}
}

// TWO CHECKS THAT MAY MAKE THE SAME MISTAKE ARE WARNED OF, NEVER REFUSED, by what the settings
// say and no more: one model that both can run, whoever makes it, or else one provider that all
// their models come from, with a provider that sells several makers' never called a maker. The
// mistake is to refuse a good email: that takes both, and to let one in either is enough.
//
// Mutation: judge the first member of a fleet alone, call a gateway's model the harness's
// own, take the provider for the maker of a model of three parts, a variable for a
// provider, one name behind two gateways for one model, or give a trick as the reason.
func TestTwoChecksThatMayMakeTheSameMistakeAreWarnedOf(t *testing.T) {
	t.Parallel()
	of := func(model string) string { return "{harness: opencode, model: '" + model + "'}" }
	behind := func(gateway string) string {
		return "{model: sonnet, env: {ANTHROPIC_BASE_URL: 'https://" + gateway + ".example.com'}}"
	}
	const own = "{model: sonnet}"
	custom := "{harness: custom, model: a, overrides: " + config.RunnerlessProfile + "}"
	for name, tc := range map[string]struct{ first, second, member, model, provider string }{
		"two of a harness's own":             {own, "{model: haiku}", "", "", "anthropic"},
		"its own, and by name":               {own, of("Anthropic/large"), "", "", "anthropic"},
		"two of one provider":                {of("maker/large"), of("maker/small"), "", "", "maker"},
		"two at a seller of several makers'": {of("seller/alpha-large"), of("seller/beta-large"), "", "", "seller"},
		"behind another provider":            {of("seller/maker/large"), of("maker/small"), "", "", "maker"},
		"all of a fleet's":                   {of("maker/large"), of("maker/small"), of("seller/maker/tiny"), "", "maker"},
		"two providers":                      {of("maker/large"), of("another/large"), "", "", ""},
		"two makers behind one provider":     {of("seller/maker/large"), of("seller/another/large"), "", "", ""},
		"a fleet with one of another's":      {of("maker/large"), of("maker/small"), of("another/large"), "", ""},
		"one behind a gateway":               {own, "{model: haiku, env: {ANTHROPIC_BASE_URL: 'https://gateway.example.com'}}", "", "", ""},
		"two that nobody can see":            {of("${CHECK_MODEL}"), of("${SECOND_MODEL}"), "", "", ""},
		"a provider nobody can see":          {of("${MAKER}/large"), of("${MAKER}/small"), "", "", ""},
		"two of more parts":                  {of("a/b/c/d"), of("a/b/c/e"), "", "", ""},
		"a harness that runs whatever it is": {custom, custom, "", "", ""},

		"one model twice":              {own, own, "", "sonnet", ""},
		"one model of one provider":    {of("maker/large"), of("maker/large"), "", "maker/large", ""},
		"one model of a fleet's":       {own, "{model: haiku}", own, "sonnet", ""},
		"one model of one variable's":  {of("${CHECK_MODEL}"), of("${CHECK_MODEL}"), "", "${CHECK_MODEL}", ""},
		"one model of more parts":      {of("a/b/c/d"), of("a/b/c/d"), "", "a/b/c/d", ""},
		"one model behind one gateway": {behind("one"), behind("one"), "", "sonnet", ""},
		"one name behind two gateways": {behind("one"), behind("two"), "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			second, entries := "b", "    a: "+tc.first+"\n    b: "+tc.second+"\n"
			fleets := ""
			if tc.member != "" {
				second, entries, fleets = "fleet:crew", entries+"    c: "+tc.member+"\n",
					"  llm_fleets:\n    crew: {name: Crew, members: [b, c]}\n"
			}
			c := parsed(t, "name: Acme\nproviders:\n  llm:\n"+entries+fleets+
				"email: {checks: {model: a, second_model: '"+second+"'}}\n")
			var got []config.Warning
			for _, w := range c.AdvisoryWarnings() {
				if strings.HasPrefix(w.Path, "email.checks") {
					got = append(got, w)
				}
			}
			item, says := tc.model, fmt.Sprintf("can both run the model %q: an email that comes in is refused only "+
				"where the two agree, and a model agrees with itself, also where it is wrong. Have the second", tc.model)
			person := "A model agrees with itself, also where it is wrong, so one mistake turns a good email away."
			if tc.provider != "" {
				item, says = tc.provider, fmt.Sprintf("run models that all come from %q: an email that comes in is "+
					"refused only where the two agree, and models from one maker often make the same mistake. "+
					"Unless these come from different makers", tc.provider)
				person = "Models from one maker often make the same mistake, which turns a good email away."
			}
			if item == "" {
				if len(got) > 0 {
					t.Errorf("warned of %+v, want nothing said of models the settings tell apart or don't tell", got)
				}
				return
			}
			if len(got) != 1 || got[0].Path != "email.checks.second_model" || got[0].Item != item ||
				!strings.Contains(got[0].Message, says) || !strings.HasPrefix(got[0].Person, person) {
				t.Errorf("warnings = %+v, want one at email.checks.second_model saying %q, and %q to a person", got, says, person)
			}
			if problems := config.Problems(c.Validate()); len(problems) > 0 {
				t.Errorf("refused, not warned about: %+v", problems)
			}
		})
	}
	for _, alone := range []string{"model", "second_model"} {
		if found := emailWarnings(t, "providers: {llm: {a: {model: sonnet}}}\nemail: {checks: {"+alone+": a}}"); len(found) > 0 {
			t.Errorf("one check alone, by %s, is warned about: %+v", alone, found)
		}
	}
}

// A CEILING ON THE CHECKS' TOKENS THAT IS NEVER REACHED IS WARNED ABOUT, as a seat's is:
// within its own budget, and against the company's, which counts all the checks spend.
//
// Mutation: leave out either judgement.
func TestACeilingOnTheChecksTokensThatIsNeverReachedIsWarnedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ doc, path, item, says string }{
		"at the company's": {"token_budget: {day: 500}\nemail: {checks: {token_budget: {day: 500}}}", "email.checks.token_budget.day",
			"daily limit", "email.checks.token_budget.day (500) is at or above the company's (500), so it can never refuse a check: " +
				"everything the checks spend is the company's spend too"},
		"at a longer one of its own": {"email: {checks: {token_budget: {day: 500, week: 500}}}", "email.checks.token_budget.day",
			"email checks daily limit", "token_budget.day (500) is at or above token_budget.week (500)"},
	} {
		found := emailWarnings(t, tc.doc)
		if len(found) != 1 || found[0].Path != tc.path || found[0].Item != tc.item || !strings.Contains(found[0].Message, tc.says) {
			t.Errorf("%s: warnings = %+v, want one at %s about the %s, saying %q", name, found, tc.path, tc.item, tc.says)
		}
	}
	if found := emailWarnings(t, "token_budget: {day: 500}\nemail: {checks: {token_budget: {day: 499}}}"); len(found) > 0 {
		t.Errorf("a ceiling below the company's is warned about: %+v", found)
	}
}
