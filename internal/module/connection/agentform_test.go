package connection_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/setup/setuptest"
)

// adas is Ada's form at the desk, by each question's field.
func adas(c *connection.Connection, read connection.Lookup) map[string]setup.Requirement {
	out := map[string]setup.Requirement{}
	for _, r := range c.Requirements("ada", read) {
		out[r.Field] = r
	}
	return out
}

// AN AGENT HAS A FORM OF ITS OWN, written to its own part of the document. What
// it signs in with is written there nowhere, under no name either: it is kept
// for that agent, and neither another's nor one a person names there by hand is
// shown for it.
func TestAnAgentsFormIsItsOwn(t *testing.T) {
	t.Parallel()
	c := connected(t, staffed, `integrations: {desk: {}}
roles:
  - {name: Ada, integrations: {desk: {enabled: true, settings: {queue: billing, token: "${SHARED}"}}}}
  - {name: Bob}
`)
	sealed := variables{bobsToken: "bobs", "MODULE_DESK__TOKEN": "nobodys", adasToken: "", "SHARED": "everybodys", adasBackup: "very-secret"}
	form := adas(c, sealed.read)
	for field, want := range map[string]struct {
		path, secret, stored string
		required, satisfied  bool
	}{
		connection.OnField: {"integrations.desk.enabled", "", "true", false, true},
		"backup":           {"integrations.desk.settings.backup", adasBackup, "${" + adasBackup + "}", false, true},
		"queue":            {"integrations.desk.settings.queue", "", "billing", false, true},
		"token":            {"integrations.desk.settings.token", adasToken, "", true, false},
	} {
		r := form[field]
		if r.ConfigPath != want.path || r.SecretName != want.secret || r.SealedOnly != (want.secret != "") ||
			r.Stored != want.stored || r.Required != want.required || r.Satisfied() != want.satisfied {
			t.Errorf("%s is asked as %+v, want %+v", field, r, want)
		}
	}
	if got := c.ToFillIn("ada", sealed.read); got != `Fill in its "Personal token"` {
		t.Errorf("it still needs %q", got)
	}
	if len(form) != 4 {
		t.Errorf("it asks %d questions, want the module's three and whether the agent is on", len(form))
	}
	if said, err := json.Marshal(c.Requirements("ada", sealed.read)); err != nil || strings.Contains(string(said), "very-secret") {
		t.Errorf("the form says a secret (%v):\n%s", err, said)
	}
	if on := form[connection.OnField]; !on.Hidden || on.Default != "true" {
		t.Errorf("whether it is on is asked as %+v", on)
	}
	if off := c.Requirements("bob", sealed.read)[0]; off.Field != connection.OnField || off.Present || off.Stored != "false" {
		t.Errorf("of an agent that is off it says %+v", off)
	}
	if says := form["queue"].ValueProblem("Not A Queue"); !strings.Contains(says, "small letters") {
		t.Errorf("a wrong queue says %q", says)
	}
	if says := form["token"].ValueProblem("${SHARED}"); !strings.Contains(says, "paste it here") {
		t.Errorf("a name typed for the token says %q", says)
	}
}

// THE FORM OF AN AGENT THAT IS OFF SAYS WHAT SAVING IT GIVES, and what of that is chosen
// elsewhere: the module's first level where nobody chose one, the document's word where it has
// one, and what is still missing where nothing can be reached without it. One that is on has its
// access already, and a module with nothing to choose has nothing to say.
//
// ONE THAT CAN'T BE ON LIKE THAT IS HELD: a save would be refused, by the document for want of
// a reach and by the vendor's account for want of a level.
//
// Mutations: say it of an agent that is on; name the first level where the document has another;
// hold nobody.
func TestWhatSavingAnAgentsFormTurnsItOnWith(t *testing.T) {
	t.Parallel()
	const reaches, required = "one: project, empty: every project}", "one: project, required: true}"
	robots, narrowed := moduletest.Pasted(), strings.Replace(moduletest.Pasted(), reaches, required, 1)
	before, rest, _ := strings.Cut(narrowed, "    levels:\n")
	_, after, _ := strings.Cut(rest, "    scope:")
	listed := before + "    levels: program\n    scope:" + after
	levelled := strings.Replace(robots, "    scope: {label: Projects, "+reaches+"\n", "", 1)
	for name, c := range map[string]struct {
		file, block, says, choose string
		held                      bool
	}{
		"nothing chosen":                  {levelled, "", "Saving turns Ada on at View.", "another level", false},
		"nothing chosen, and a scope":     {robots, "", "Saving turns Ada on at View for every project.", "another level and its projects", false},
		"a level and a scope chosen":      {robots, "enabled: false, level: admin, scope: [p2, p1]", "Saving turns Ada on at Admin for p1 and p2.", "another level and its projects", false},
		"nothing chosen, and it has to":   {narrowed, "", "With no project chosen, Ada can't be turned on at Acme Robots.", "Ada's projects", true},
		"a scope chosen where it has to":  {narrowed, "enabled: false, scope: [p1]", "Saving turns Ada on at View for p1.", "another level and its projects", false},
		"the vendor's levels":             {listed, "", "With no level and no project chosen, Ada can't be turned on at Acme Robots.", "Ada's level and projects", true},
		"one of the vendor's levels":      {listed, "enabled: false, level: owner, scope: [p1]", "Saving turns Ada on at owner for p1.", "another level and its projects", false},
		"no permissions":                  {moduletest.Hub, "", "Saving turns Ada on with no permissions for every repository the app is installed on.", "its permissions and its repositories", false},
		"permissions chosen":              {moduletest.Hub, "enabled: false, permissions: {issues: write}", "Saving turns Ada on with Issues: Read and write for every repository the app is installed on.", "its permissions and its repositories", false},
		"on":                              {robots, "enabled: true", "", "", false},
		"a module with nothing to choose": {moduletest.Desk, "", "", "", false},
	} {
		role := "{name: Ada}"
		if c.block != "" {
			role = "{name: Ada, integrations: {desk: {" + c.block + "}}}"
		}
		got := connected(t, c.file, "integrations: {desk: {}}\nroles: ["+role+"]\n").TurnsOn("ada")
		if want := (connection.TurnsOn{Says: c.says, Choose: c.choose, Held: c.held}); (got != nil) != (c.says != "") || got != nil && *got != want {
			t.Errorf("%s: it says %+v, want %+v", name, got, want)
		}
	}
}

// WHAT THE MODULE'S FILE DOES NOT NAME HAS THE NAME CREWLET KNEW LAST, on the form and in what a
// test of it says. The names are read for such a one alone, as each form of the company is made.
//
// Mutations: say its id; read the names whatever the form is about.
func TestAnAgentsFormNamesWhatTheVendorListed(t *testing.T) {
	t.Parallel()
	before, rest, _ := strings.Cut(moduletest.Pasted(), "    levels:\n")
	_, after, _ := strings.Cut(rest, "    scope:")
	listed := before + "    levels: program\n    scope:" + after
	names := seataccess.Options{UnlistedLevels: []seataccess.Level{{ID: "r7", Name: "Release manager"}},
		ScopeNames: map[string]string{"p1": "Storefront"}}
	for name, c := range map[string]struct {
		file, block, says string
		asked             bool
	}{
		"both the vendor's":        {listed, "level: r7, scope: [p1]", "Saving turns Ada on at Release manager for Storefront.", true},
		"never named":              {listed, "level: r8, scope: [p2]", "Saving turns Ada on at r8 for p2.", true},
		"the file's level, no one": {moduletest.Pasted(), "level: admin", "Saving turns Ada on at Admin for every project.", false},
	} {
		of := connected(t, c.file, "integrations: {desk: {}}\nroles: [{name: Ada, integrations: {desk: {enabled: false, "+c.block+"}}}]\n")
		asked := false
		of.LastNamed = func() seataccess.Options { asked = true; return names }
		if got := of.TurnsOn("ada"); got == nil || got.Says != c.says || asked != c.asked {
			t.Errorf("%s: it says %+v and asked for names: %v, want %q and %v", name, got, asked, c.says, c.asked)
		}
	}
}

// WHAT ONE AGENT STILL NEEDS IS SAID OF THAT AGENT, and of none that is off.
func TestWhatAnAgentStillNeeds(t *testing.T) {
	t.Parallel()
	c := connected(t, strings.Replace(staffed, "label: Backup token, optional: true", "label: Backup token", 1), `integrations: {desk: {}}
roles:
  - {name: Ada, integrations: {desk: {enabled: true}}}
  - {name: Bob, integrations: {desk: {enabled: false}}}
`)
	for _, tc := range []struct {
		handle string
		sealed variables
		want   string
	}{
		{"ada", nil, `Fill in its "Backup token" and "Personal token"`},
		{"ada", variables{adasBackup: "b"}, `Fill in its "Personal token"`},
		{"ada", variables{adasBackup: "b", adasToken: "a"}, ""},
		{"bob", nil, ""},
	} {
		if got := c.ToFillIn(tc.handle, tc.sealed.read); got != tc.want {
			t.Errorf("%s with %v still needs %q, want %q", tc.handle, tc.sealed, got, tc.want)
		}
	}
}

// AN AGENT'S STEPS SAY WHO IT IS and what the company answered, which its form
// does not hold. What it asks itself stays for it to fill, and a link nobody can
// finish yet is no link.
func TestTheStepsOfAnAgentsForm(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ settings, words, link string }{
		"all answered": {
			`country: "${COUNTRY}", plan: pro`,
			"Under Ada Lovelace, on the pro plan in d/e, create a token for {queue}.",
			"https://desk.example.com/d%2Fe/api-pro/ada-lovelace?to={queue}",
		},
		"a default": {
			`country: de`,
			"Under Ada Lovelace, on the team plan in de, create a token for {queue}.",
			"https://desk.example.com/de/api/ada-lovelace?to={queue}",
		},
		"one is not": {
			``,
			"Under Ada Lovelace, on the team plan in the company's country, create a token for {queue}.",
			"",
		},
		"one leads up": {
			`country: ".."`,
			"Under Ada Lovelace, on the team plan in .., create a token for {queue}.",
			"",
		},
	} {
		c := connected(t, strings.Replace(staffed, `, shape: {pattern: "[a-z]{2}", says: two small letters}`, "", 1),
			"integrations: {desk: {settings: {"+tc.settings+"}}}\nroles: [{name: Ada Lovelace}]\n")
		steps := c.Steps("ada-lovelace", variables{"COUNTRY": "d/e"}.read)
		if len(steps) != 1 {
			t.Fatalf("%s: the steps are %+v", name, steps)
		}
		var links []string
		for _, part := range steps[0].Text {
			if part.URL != "" {
				links = append(links, part.URL)
			}
		}
		if got := steps[0].Text.String(); got != tc.words || strings.Join(links, " ") != tc.link {
			t.Errorf("%s: it says %q, linked to %q", name, got, links)
		}
	}
}

// AN ADDRESS OF ITS OWN HAS THE STEPS THAT ANNOUNCE IT, and what the engine made
// for the agent beside them, by its name alone.
func TestWhatAnAgentIsGiven(t *testing.T) {
	t.Parallel()
	c := connected(t, strings.NewReplacer(
		"webhook:\n  steps:\n    - Under **Webhooks**, add the address with the signing secret.\n",
		"webhook:\n  address: agent\n  steps:\n    - Under **Webhooks** of {agent.name}, add the address.\n",
		"{company.signing_secret}", "{agent.hook}", "    signing_secret: {secret: true, make: token}\n", "",
	).Replace(staffed), "integrations: {desk: {}}\nroles: [{name: Ada, integrations: {desk: {enabled: true}}}]\n")
	if got := c.Announce("", nil); len(got) != 0 {
		t.Errorf("the company's form announces %+v", got)
	}
	announce := c.Announce("ada", nil)
	if len(announce) != 1 || announce[0].Text.String() != "Under Webhooks of Ada, add the address." {
		t.Errorf("the agent's says %+v", announce)
	}
	got := c.Kept("ada", variables{adasHook: "signs", adasMail: "ada@example.com", "MODULE_DESK__HOOK__BOB": "bobs"}.read)
	want := []connection.Kept{
		{Label: "Hook", Made: true, SecretName: adasHook, Present: true},
		{Label: "Mailbox", Value: "ada@example.com", SecretName: adasMail, Present: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("it keeps\n%+v\nwant\n%+v", got, want)
	}
}

// AN AGENT'S TEST SIGNS IN AS THE AGENT and says who that is, where the vendor
// does: nothing else on the form shows a person they pasted another account's
// token.
func TestAnAgentsTestSaysWhoItIs(t *testing.T) {
	t.Parallel()
	const doc = "integrations: {desk: {settings: {url: \"${DESK}\"}}}\nroles: [{name: Ada}]\n"
	c := connected(t, desk(t, `get: "{company.url}/api/me"`, `get: "{company.url}/api/users/{agent.handle}"`), doc)
	asked, named := make(chan string, 1), `, "name": "Ada"`
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.URL.Path + " " + r.Header.Get("Authorization")
		answers(http.StatusOK, `{"id": "U1", "mailbox": "a@example.com"`+named+`}`)(w, r)
	}))
	defer vendor.Close()
	typed := setup.Check{Field: "token", Value: func(field string) string { return map[string]string{"token": "pat-typed"}[field] }}
	verdict, err := c.Probe("ada", variables{"DESK": vendor.URL, adasToken: "pat-stored"}.read, connection.Means{})(t.Context(), typed)
	if err != nil {
		t.Fatal(err)
	}
	setuptest.Said(t, "an agent's test", verdict, "pat-typed")
	if said := setuptest.Spoken(verdict); verdict.Outcome != setup.VerifyWorks || !strings.Contains(said, "Signs in as: Ada") {
		t.Errorf("it says %s: %s", verdict.Outcome, said)
	}
	if got := <-asked; got != "/api/users/ada Bearer pat-typed" {
		t.Errorf("the vendor was asked %q", got)
	}
	named = ""
	if verdict, err = c.Probe("ada", variables{"DESK": vendor.URL}.read, connection.Means{})(t.Context(), typed); err != nil {
		t.Fatal(err)
	}
	if said := setuptest.Spoken(verdict); verdict.Outcome != setup.VerifyWorks || strings.Contains(said, "Signs in as") {
		t.Errorf("where the vendor names nobody it says %s: %s", verdict.Outcome, said)
	}
	// THE COMPANY'S HALF IS NOT ON THIS FORM, so a person is sent to it.
	if _, err := c.Probe("ada", variables{}.read, connection.Means{})(t.Context(), typed); err == nil || err.Error() != "Finish the company's own setup of Acme Desk first." {
		t.Errorf("without the company's address it says %v", err)
	}
	if fields := slices.DeleteFunc(c.Requirements("ada", nil), func(r setup.Requirement) bool { return !r.Checkable }); len(fields) != 1 || fields[0].Field != "token" {
		t.Errorf("the tests are on %+v", fields)
	}

	setuptest.Run(t, setuptest.Vendor{
		App: "Acme Desk", Requirements: c.Requirements("ada", nil),
		Probe: func(srv *httptest.Server) setup.Probe {
			return c.Probe("ada", variables{"DESK": srv.URL}.read, connection.Means{})
		},
		Values: func(*httptest.Server) map[string]string { return nil },
		Accept: answers(http.StatusOK, `{"id": "U1", "name": "Ada"}`),
		Refuse: answers(http.StatusUnauthorized, `{"error": "No such token."}`),
		Outage: answers(http.StatusInternalServerError, "oops"),
	})
}

// AN AGENT HAS A FORM ONLY WHERE THE MODULE HAS A PART FOR IT.
func TestWhichModuleHasSomethingForEachAgent(t *testing.T) {
	t.Parallel()
	for definition, want := range map[string]bool{staffed: true, unstaffed(t): false} {
		if got := connected(t, definition, "roles: [{name: Ada}]\n").EachAgent(); got != want {
			t.Errorf("it is %v, want %v, of:\n%s", got, want, definition)
		}
	}
}

// A STEP NAMES THE AGENT'S LEVEL and what to tick for it, as it is chosen now.
func TestAStepNamesWhatToTickForTheLevel(t *testing.T) {
	t.Parallel()
	file := strings.NewReplacer("label: Read, is: viewer", "label: Read, is: viewer, permissions: [ticket:read]",
		"is: [agent, lead]", "is: [agent, lead], permissions: [ticket:write]",
		"is: OWNER,", "is: OWNER, permissions: [user:write],",
		"create a token for {agent.queue}.", "create a token for {agent.level}. Tick {agent.permissions}, and not {agent.never}.").Replace(deskLevels(t))
	c := connected(t, file, "integrations: {desk: {settings: {url: \"${DESK}\"}}}\nroles: [{name: Ada, integrations: {desk: {enabled: true, level: answer}}}]\n")
	said, _ := json.Marshal(c.Steps("ada", variables{"DESK": "https://desk.example.com"}.read))
	if want := "create a token for Answer. Tick ticket: read, write, and not user: write."; !strings.Contains(string(said), want) {
		t.Errorf("the step says %s, want %q", said, want)
	}
}
