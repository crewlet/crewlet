package module_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const (
	levels = `  access:
    levels:
      - {value: read, label: Read, note: Sees everything., is: [viewer, guest]}
      - {value: operate, label: Operate}
      - {value: admin, label: Admin, administers: true, is: OWNER}
`
	readsLevel = "    level: roles[].name\n"
)

// levelled is the desk whose agents have levels, with each pair's first text put
// in the place of its second.
func levelled(t *testing.T, pairs ...string) string {
	t.Helper()
	const account = "    account: {id: id}\n"
	file := strings.Replace(moduletest.Desk, "agent:\n", "agent:\n"+levels, 1)
	file = strings.Replace(file, account, account+readsLevel, 1)
	for pair := range slices.Chunk(pairs, 2) {
		if strings.Count(file, pair[0]) != 1 {
			t.Fatalf("the desk does not have this once:\n%s", pair[0])
		}
		file = strings.Replace(file, pair[0], pair[1], 1)
	}
	return file
}

// AN UNSAID LEVEL IS THE LEAST and an unknown one is none: neither is ever read
// as more than somebody chose.
func TestALevelIsReadLeastFirst(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(levelled(t)))
	if err != nil {
		t.Fatal(err)
	}
	access := d.Agent.Access
	for value, want := range map[string]string{"": "Read", "read": "Read", "operate": "Operate", "admin": "Admin", "owner": ""} {
		if got, ok := access.Level(value); got.Label != want || ok != (want != "") {
			t.Errorf("the level %q is %q (%v), want %q", value, got.Label, ok, want)
		}
	}
	if admin, _ := access.Level("admin"); !admin.Administers {
		t.Error("the level that administers does not say so")
	}
	if operate, _ := access.Level("operate"); operate.Administers {
		t.Error("a level that does not administer says that it does")
	}
	if _, ok := (*module.Access)(nil).Level(""); ok {
		t.Error("a module with no levels has one")
	}
}

// AN ACCOUNT HAS THE MOST OF WHAT ITS VENDOR NAMES, and no level where it names
// none the module knows: read as the least, one with an unknown role would look
// lower than it may be.
func TestAnAccountHoldsTheMostItsVendorNames(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(levelled(t)))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		said []string
		want string
	}{
		{[]string{"guest"}, "read"},
		{[]string{"operate", "viewer"}, "operate"},
		{[]string{"OWNER", "viewer"}, "admin"},
		{[]string{"owner"}, ""},
		{[]string{"read"}, ""},
		{nil, ""},
	} {
		if got, ok := d.Agent.Access.Held(c.said); got.Value != c.want || ok != (c.want != "") {
			t.Errorf("an account called %q holds %q (%v), want %q", c.said, got.Value, ok, c.want)
		}
	}
}

// LEVELS THE ENGINE COULD NOT TELL APART, or could not read back from the
// vendor, are refused with the line they stand in.
func TestLevelsThatCannotBeToldAreRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"nothing reads them":       {[]string{readsLevel, ""}, "nothing says which one an account holds"},
		"a reading of none":        {[]string{levels, ""}, "the agent has none: write them under access"},
		"no level at all":          {[]string{levels, "  access: {}\n"}, "says nothing an agent may do there"},
		"two of one value":         {[]string{"value: operate", "value: read"}, `is "read", which a level before it is`},
		"two the vendor names one": {[]string{"is: OWNER", "is: guest"}, `what the vendor calls "guest", as a level before it is`},
		"one named as another":     {[]string{"is: OWNER", "is: operate"}, `what the vendor calls "operate", as a level before it is`},
		"a value that is no name":  {[]string{"value: operate", "value: Can operate"}, "must be small letters, digits and single underscores"},
		"a level with no label":    {[]string{"value: operate, label: Operate", "value: operate"}, `needs "label"`},
		"a company that has one":   {[]string{"    keeps: {team: team.name}\n", "    keeps: {team: team.name}\n    level: team.plan\n"}, "level"},
	} {
		_, err := module.Parse([]byte(levelled(t, c.replace...)))
		var invalid *module.Invalid
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %v, want %q", name, err, c.want)
		}
	}
}

// AGENTS THAT WORK THERE AS THE COMPANY have no account a level could be read from. The
// engine holds each to its level by the tools it gives, and a program to its scope.
func TestAgentsWithoutAnAccountMayHaveLevels(t *testing.T) {
	t.Parallel()
	const (
		levels  = "    levels:\n      - {value: read, label: Read}\n      - {value: file, label: File}\n"
		scope   = levels + "    scope: {label: Queues, one: queue, empty: every queue}\n"
		reports = "    as: company\n    post: \"{company.url}/api/reports\"\n" +
			"    json: {country: \"{company.country}\", owner: \"{company.owner}\", tags: \"{company.tags}\", quiet: \"{company.quiet}\"}\n"
		asked   = "    by: program\n    writes: true\n"
		program = "program: {protocol: 1}\nauth:\n"
		from    = "    from: file\n"
	)
	begins, ends := strings.Index(moduletest.Desk, "\nagent:\n"), strings.Index(moduletest.Desk, "\nauth:\n")
	file := moduletest.Desk[:begins] + "\nagent:\n  access:\n" + levels + moduletest.Desk[ends+1:]
	file = strings.Replace(file, "  agent: {headers: {Authorization: \"Bearer {agent.token}\"}}\n", "", 1)
	file = strings.Replace(file, "    about: File a report.\n", "    about: File a report.\n"+from, 1)
	shared := func(edits ...string) (*module.Definition, error) {
		is := file
		for edit := range slices.Chunk(edits, 2) {
			if strings.Count(is, edit[0]) != 1 {
				t.Fatalf("the desk does not have this once:\n%s", edit[0])
			}
			is = strings.Replace(is, edit[0], edit[1], 1)
		}
		return module.Parse([]byte(is))
	}
	d, err := shared()
	if err != nil {
		t.Fatal(err)
	}
	if !d.AsCompany() || !d.AtLeast("file", "file") || d.AtLeast("", "file") {
		t.Error("the desk's agents have accounts there, or levels that are none")
	}
	if d, err = shared(levels, scope, "auth:\n", program, reports, asked); err != nil || !d.AsCompany() || !d.Offers() {
		t.Errorf("queues that a program holds its agents to: %v", err)
	}
	for name, file := range map[string]string{
		"a pasted token": moduletest.Desk, "one the program looks up": moduletest.Forge, "one it makes": moduletest.Robots,
	} {
		if own, err := module.Parse([]byte(file)); err != nil || own.AsCompany() {
			t.Errorf("with %s an agent has no account of its own: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		edits []string
		want  string
	}{
		"a level that gives nothing":     {[]string{from, ""}, `has the level "file", which gives an agent nothing`},
		"the vendor's word for a level":  {[]string{"label: File}", "label: File, is: OWNER}"}, "is what the vendor calls the level, and the agents have no account"},
		"levels from the program":        {[]string{levels, "    levels: program\n", from, "", "auth:\n", program}, "has levels that the program lists, which are an account's"},
		"what to tick for one":           {[]string{"label: Read}", "label: Read, permissions: [see]}", "label: File}", "label: File, permissions: [write]}"}, "has permissions, which are an account's"},
		"how to change one":              {[]string{levels, levels + "    changes: {level: [\"Give {agent} {level}\"]}\n"}, "has changes, which are an account's"},
		"a scope with nobody to hold it": {[]string{levels, scope}, "has a scope, and nobody to hold an agent to it"},
		"a tool that knows of no scope":  {[]string{levels, scope, "auth:\n", program}, "is made whatever the scope of the agent that calls it"},
	} {
		if _, err := shared(c.edits...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %v, want %q", name, err, c.want)
		}
	}
}

// WHAT ONLY THE PROGRAM CAN READ BACK OR CHANGE needs the program to do so, and what it
// does is not written down twice.
func TestWhatAProgramDoesForAgentsHoldsTogether(t *testing.T) {
	t.Parallel()
	const (
		makes = "    by: program\n    levels:\n"
		reach = ", empty: every project"
		looks = "  check: {by: program}\n  access:\n"
		trips = "    trips: {install: {by: program, label: Install}}\n"
	)
	if _, err := module.Parse([]byte(moduletest.Robots)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		was, is string
		want    string
	}{
		"a look beside the program's own":  {"  access:\n", looks, "leave check out"},
		"whose account a person's is":      {"  access:\n" + makes, "  check: {by: program, account: {id: id, shared: true}}\n  access:\n    levels:\n", "account.id is the program's to say"},
		"a scope nothing reads":            {makes, "    levels:\n", "has what only the program can read back"},
		"changes to a person's account":    {"  access:\n" + makes, looks + "    levels:\n", "an account that a person makes and changes"},
		"the vendor's word for a level":    {"label: View,", "label: View, is: viewer,", "answers with the level's own value"},
		"a sentence for no change of its":  {"    rotates: true\n    changes:\n", "    changes:\n      rotate: [Renew it]\n", `the change "rotate", which an agent of this module never has`},
		"a change there is not":            {"      remove:", "      enlarge:", "enlarge"},
		"a scope that says nothing of all": {reach, "", `needs "empty", what an agent that names none reaches`},
		"a scope that says both":           {reach, reach + ", required: true", "every agent has to name one"},
		"what an agent leaves behind":      {"\nagent:\n", "\nagent:\n  leaves: It stays there.\n", "say it as a note of access.changes"},
		"a refusal in more than a line":    {"refusal: 403 and", "refusal: |\n        403\n        and", "must be one line"},
		"a permission's name at length":    {"permission: a ", "permission: a " + strings.Repeat("very ", 40), "160"},
		"a trip for a person's account":    {"  access:\n" + makes, looks + trips + "    levels:\n", "no step of it waits for them"},
		"a trip nobody answers for":        {"    rotates: true\n", "    trips: {install: {label: Install}}\n    rotates: true\n", `needs "by"`},
		"a trip whose button says nothing": {"    rotates: true\n", "    trips: {install: {by: program}}\n    rotates: true\n", `needs "label"`},
		"a trip by no name":                {"    rotates: true\n", "    trips: {Install: {by: program, label: Install}}\n    rotates: true\n", "must be named in small letters"},
	} {
		if strings.Count(moduletest.Robots, c.was) != 1 {
			t.Fatalf("%s: the definition has %q %d times", name, c.was, strings.Count(moduletest.Robots, c.was))
		}
		_, err := module.Parse([]byte(strings.Replace(moduletest.Robots, c.was, c.is, 1)))
		var invalid *module.Invalid
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %v, want %q", name, err, c.want)
		}
	}
}

// WHAT THE VENDOR GIVES OUT ONCE IS AN AGENT'S SECRET THAT THE PROGRAM BRINGS: anything else can
// be had again. An agent with nothing but that loses none of it as it is turned off, so the file
// has no revoke to word.
func TestWhatIsGivenOutOnceIsTheProgramsToBring(t *testing.T) {
	t.Parallel()
	const (
		token   = "    token: {label: Token, secret: true, by: program}\n"
		once    = "    token: {label: Token, secret: true, by: program, once: true}\n"
		session = "    session: {label: Session, secret: true, by: program}\n"
		changes = "    changes:\n"
		revoke  = changes + "      revoke: [\"Delete the session of {account}\"]\n"
		wrong   = "is given out once, which only a secret that the program brings can be"
	)
	robots := func(pairs ...string) []byte {
		t.Helper()
		for pair := range slices.Chunk(pairs, 2) {
			if strings.Count(moduletest.Robots, pair[0]) != 1 {
				t.Fatalf("the definition does not have this once:\n%s", pair[0])
			}
		}
		return []byte(strings.NewReplacer(pairs...).Replace(moduletest.Robots))
	}
	for name, c := range map[string]struct {
		file      []byte
		revocable bool
	}{
		"alone":                         {robots(token, once), false},
		"beside one it can bring again": {robots(token, once+session, changes, revoke), true},
		"not given out once":            {robots(token, strings.Replace(once, "once: true", "once: false", 1), changes, revoke), true},
	} {
		d, err := module.Parse(c.file)
		if err != nil || !d.Agent.Brings() || d.Agent.Revocable() != c.revocable {
			t.Errorf("%s: a revoke has something to delete: want %t of %+v, %v", name, c.revocable, d, err)
		}
	}
	for name, c := range map[string]struct {
		file []byte
		want string
	}{
		"one that is no secret":        {robots(token, strings.Replace(once, "secret: true, ", "", 1)), wrong},
		"one that the engine makes":    {robots(token, strings.Replace(once, "by: program", "make: token", 1)), wrong},
		"one of the company's":         {robots("  check: {by: program}\n", "  check: {by: program}\n  keeps: {hook: {label: Hook, secret: true, by: program, once: true}}\n"), "company.keeps.hook.once is for an agent's secret"},
		"a sentence for what never is": {robots(token, once, changes, revoke), `the change "revoke", which an agent of this module never has`},
	} {
		_, err := module.Parse(c.file)
		if _, invalid := errors.AsType[*module.Invalid](err); !invalid || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %v, want %q", name, err, c.want)
		}
	}
}

// A CHANGE OF AN AGENT'S ACCOUNT MAY FIND WHAT IS THE COMPANY'S TOO, such as who owns it
// there, so a value that only a change brings is brought.
func TestAChangeMayBringAValueOfTheCompanys(t *testing.T) {
	t.Parallel()
	const was = "  check: {by: program}\n"
	if strings.Count(moduletest.Robots, was) != 1 {
		t.Fatalf("the definition has %q %d times", was, strings.Count(moduletest.Robots, was))
	}
	file := strings.Replace(moduletest.Robots, was, "  keeps:\n    owner: {label: Owner, by: program}\n", 1)
	if _, err := module.Parse([]byte(file)); err != nil {
		t.Error(err)
	}
}

// SEVERAL AGENTS MAY SHARE AN ACCOUNT, whoever looks at it, unless an event has to name one
// of them by it.
func TestWhenAgentsMayShareAnAccount(t *testing.T) {
	t.Parallel()
	const own = "    account: {id: id}\n"
	byProgram := strings.NewReplacer("hosts:", "program: {protocol: 1}\nhosts:",
		"    get: \"{company.url}/api/me\"\n"+own, "    by: program\n    account: {shared: true}\n").Replace(moduletest.Desk)
	for name, definition := range map[string]string{
		"the file looks":    strings.Replace(moduletest.Desk, own, "    account: {id: id, shared: true}\n", 1),
		"the program looks": byProgram,
	} {
		d, err := module.Parse([]byte(definition))
		if err != nil || !d.SharedAccounts() {
			t.Errorf("%s: it is read as shared: %t, %v", name, err == nil && d.SharedAccounts(), err)
		}
		if _, err := module.Parse([]byte(strings.Replace(definition, "      by: nobody\n", "      by: author.id\n", 1))); err == nil ||
			!strings.Contains(err.Error(), "several agents may share one") {
			t.Errorf("%s, and an event names one: %v", name, err)
		}
	}
	if d, err := module.Parse([]byte(moduletest.Desk)); err != nil || d.SharedAccounts() {
		t.Errorf("unsaid, an account is shared: %v", err)
	}
	if _, err := module.Parse([]byte(strings.Replace(moduletest.Desk, own, "    account: {shared: true}\n", 1))); err == nil ||
		!strings.Contains(err.Error(), `needs "id"`) {
		t.Errorf("an account without an id, where the file looks: %v", err)
	}
}

// WHO AN AGENT WORKS AS IS CHOSEN WHERE THERE IS A CHOICE, of a module whose program makes
// each an account, and only where whoever works as the company can be held to what it is given.
func TestAnAgentMayWorkAsTheCompanyWhereTheModuleSaysSo(t *testing.T) {
	t.Parallel()
	for use, want := range map[string]module.CompanyUse{"default": module.CompanyDefault, "allowed": module.CompanyAllowed} {
		if d, err := module.Parse([]byte(moduletest.Shared(use))); err != nil || d.CompanyOr() != want || d.AsCompany() {
			t.Errorf("%s: it is read as %v, %v", use, d, err)
		}
	}
	if d, err := module.Parse([]byte(moduletest.Robots)); err != nil || d.CompanyOr() != "" {
		t.Errorf("unsaid, there is a choice: %v", err)
	}
	const by = "    by: program\n    company: allowed\n"
	before, rest, _ := strings.Cut(moduletest.Robots, "    levels:\n")
	_, after, _ := strings.Cut(rest, "    scope:")
	listed := before + "    levels: program\n    scope:" + after
	_, jobs, _ := strings.Cut(moduletest.Forge, "\njobs:\n")
	hosts, _, _ := strings.Cut(jobs, "\n\n")
	for said, definition := range map[string]string{
		"default":                 moduletest.Shared("sometimes"),
		"only where the program":  levelled(t, "  access:\n", "  access:\n    company: allowed\n"),
		"has grants":              strings.Replace(moduletest.Robots, "    by: program\n", by, 1),
		"levels that the program": strings.Replace(listed, "    by: program\n", by, 1),
		"has permissions":         strings.Replace(moduletest.Hub, "    by: program\n", by, 1),
		"a chat or a code host":   moduletest.Shared("allowed") + "\njobs:\n" + hosts,
		"by program.looks_as":     strings.Replace(moduletest.Shared("allowed"), "\nprogram:\n", "\nprogram:\n  looks_as: agents\n", 1),
	} {
		if _, err := module.Parse([]byte(definition)); err == nil || !strings.Contains(err.Error(), said) {
			t.Errorf("a module that %q is about is read with %v", said, err)
		}
	}
}

// A TOOL AND A SERVER TAKE AN ACCOUNT OF THE AGENT'S OWN where they sign with something the agent
// alone has, and also where they only name it: signed by the company, an id that is kept would
// still have them act on the account that is turned off. What the engine knows of every agent
// takes none.
func TestWhatTakesAnAccountOfTheAgentsOwn(t *testing.T) {
	t.Parallel()
	const signed, asks = "    as: company\n    post: \"{company.url}/api/reports\"\n", "country: \"{company.country}\", "
	for name, c := range map[string]struct {
		from, to string
		want     bool
	}{
		"as the company":           {signed, signed, false},
		"signs as the agent":       {signed, strings.Replace(signed, "company\n", "agent\n", 1), true},
		"an answer in its address": {signed, strings.Replace(signed, "reports", "{agent.desk}/reports", 1), true},
		"a header":                 {signed, signed + "    headers: {X-Desk: \"{agent.desk}\"}\n", true},
		"its body":                 {asks, "country: \"{agent.desk}\", ", true},
		"its handle":               {asks, "country: \"{agent.handle}\", ", false},
	} {
		definition := moduletest.Desk
		if strings.Contains(c.to, "agent.desk") { // else nothing uses it, which is refused
			definition = strings.Replace(definition, "label: Personal token}\n", "label: Personal token}\n    desk: {kind: text, label: Desk}\n", 1)
		}
		d, err := module.Parse([]byte(strings.Replace(definition, c.from, c.to, 1)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if report, _ := d.Tool("report"); d.NeedsOwn(report) != c.want {
			t.Errorf("%s: a tool takes an account of the agent's own: %t", name, !c.want)
		}
	}
	for server, want := range map[string]bool{
		`url: "https://api.robots.example.com/mcp", as: company`:                                    false,
		`url: "https://api.robots.example.com/mcp"`:                                                 true,
		`url: "https://api.robots.example.com/{agent.account_id}/mcp", as: company`:                 true,
		`url: "https://api.robots.example.com/{agent.handle}/mcp", as: company`:                     false,
		`url: "https://api.robots.example.com/mcp", as: company, meta: {who: "{agent.account_id}"}`: true,
	} {
		d, err := module.Parse([]byte(strings.NewReplacer("  keeps:\n", "  keeps:\n    account_id: {label: Account, by: program}\n",
			"\nauth:\n", "\n  servers:\n    notes: {"+server+"}\n\nauth:\n").Replace(moduletest.Shared("allowed"))))
		if err != nil {
			t.Fatalf("%s: %v", server, err)
		}
		if d.ServerNeedsOwn(&d.Agent.Servers[0]) != want {
			t.Errorf("{%s}: a server takes an account of the agent's own: %t", server, !want)
		}
	}
}

// WHAT A PERSON TICKS AT THE VENDOR IS ONE STORY: each level says what it adds to the one
// before it, and nothing of it is what no agent may have.
func TestThePermissionsOfEachLevelAgree(t *testing.T) {
	t.Parallel()
	const never = "\n    never: [billing:write]\n    changes: {level: [\"Make a token with the scopes of {level}, and paste it here\"]}\n"
	whole := []string{"is: [viewer, guest]}", "is: [viewer, guest], permissions: [droplet:read]}", "label: Operate}",
		"label: Operate, permissions: droplet:write}", "is: OWNER}\n", "is: OWNER, permissions: [user:write]}" + never}
	d, err := module.Parse([]byte(levelled(t, whole...)))
	if err != nil {
		t.Fatal(err)
	}
	if operate, _ := d.Agent.Access.Level("operate"); !slices.Equal(operate.Permissions, []string{"droplet:read", "droplet:write"}) ||
		!slices.Equal(d.Agent.Access.Never, []string{"billing:write"}) || len(d.Agent.Access.Changes["level"]) != 1 {
		t.Errorf("it is read as %+v", d.Agent.Access)
	}
	for level, want := range map[string][2]string{
		"":        {"droplet: read", "billing: write; droplet: write; user: write"},
		"operate": {"droplet: read, write", "billing: write; user: write"},
		"admin":   {"droplet: read, write; user: write", "billing: write"},
	} {
		tick, _ := d.LevelWords("permissions", level)
		never, _ := d.LevelWords("never", level)
		if tick != want[0] || never != want[1] {
			t.Errorf("for %q a person ticks %q and never %q", level, tick, never)
		}
	}
	good := levelled(t, whole...)
	for name, c := range map[string]struct{ was, is, want string }{
		"one level says nothing":    {", permissions: droplet:write}", "}", `not "operate": write under permissions what it adds`},
		"one of a lower level":      {"[user:write]", "[droplet:read, user:write]", `gives "droplet:read" at "admin", and at a level before it already`},
		"one that no agent may":     {"[billing:write]", "[user:write]", `gives "user:write" at a level, and has it under never`},
		"a step without the list":   {"\nagent:\n", "\nagent:\n  steps: [\"Tick {agent.grants}\"]\n", "names {agent.grants}, which nothing here fills"},
		"one twice":                 {"[billing:write]", "[billing:write, billing:write]", `is "billing:write", which is here already`},
		"a person makes no account": {"changes: {level: [", "changes: {create: [", "of an account that a person makes and changes"},
		"two steps for a person":    {"paste it here\"]", "paste it here\", \"Close the page\"]", "of an account that a person makes and changes"},
	} {
		if strings.Count(good, c.was) != 1 {
			t.Fatalf("%s: the desk has %q %d times", name, c.was, strings.Count(good, c.was))
		}
		if _, err := module.Parse([]byte(strings.Replace(good, c.was, c.is, 1))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %v, want %q", name, err, c.want)
		}
	}
	if _, err := module.Parse([]byte(levelled(t, "is: OWNER}\n", "is: OWNER}"+never))); err == nil ||
		!strings.Contains(err.Error(), "no level says under permissions what it gives") {
		t.Errorf("never beside no permissions: %v", err)
	}
	robots := strings.Replace(moduletest.Robots, "label: View,", "label: View, permissions: [a],", 1)
	if _, err := module.Parse([]byte(robots)); err == nil || !strings.Contains(err.Error(), "lists permissions for a person to tick") {
		t.Errorf("of an account the program makes: %v", err)
	}
}

// ONLY WHAT A PERSON PASTED FOR THE AGENT IS ENDED, by a request that says which.
func TestWhatIsEndedIsTheAgentsOwn(t *testing.T) {
	t.Parallel()
	const (
		revoke = "  revoke: {post: \"{company.url}/api/tokens/end\", as: ending}\n"
		pasted = "    token: {kind: secret, label: Personal token}\n"
		issued = "issued: {post: \"{company.url}/api/keys\", as: agent, lasts: 15m"
	)
	good := strings.Replace(moduletest.Desk, "\nauth:\n", "\n"+revoke+"auth:\n  ending: {form: {token: \"{agent.token}\"}}\n", 1)
	if d, err := module.Parse([]byte(good)); err != nil || !d.Revokes() {
		t.Fatalf("it is read as one that ends nothing: %v", err)
	}
	for name, c := range map[string]struct{ was, is, want string }{
		"one that only reads":      {"tokens/end\", as", "tokens/end\", writes: false, as", "agent.revoke only reads, and ends nothing"},
		"signed by the company":    {"as: ending}", "as: company}", "signs with no secret of the agent's"},
		"signed by nobody":         {"as: ending}", "as: nobody}", "signs with no secret of the agent's"},
		"a setting of that name":   {pasted, pasted + "    retired: {kind: secret, label: Old}\n", "choose another name"},
		"what the engine made":     {pasted, pasted + "  keeps:\n    hook: {secret: true, make: token}\n", "only what a person pasted is ended"},
		"what the vendor issued":   {pasted, pasted + "  keeps:\n    hook: {secret: true, " + issued + ", value: key}}\n", "only what a person pasted is ended"},
		"a part of what it issued": {pasted, pasted + "  keeps:\n    hook: {secret: true, " + issued + ", parts: {key: key}}}\n", "only what a person pasted is ended"},
	} {
		file := strings.Replace(good, c.was, c.is, 1)
		if strings.Contains(c.is, "hook:") {
			hook := "{agent.hook}"
			if strings.Contains(c.is, "parts:") {
				hook = "{agent.hook.key}"
			}
			file = strings.Replace(file, `ending: {form: {token: "{agent.token}"}}`, `ending: {form: {token: "{agent.token}", hook: "`+hook+`"}}`, 1)
		}
		if _, err := module.Parse([]byte(file)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %v, want %q", name, err, c.want)
		}
	}
	robots := strings.Replace(moduletest.Robots, "\nagent:\n", "\nagent:\n  revoke: {post: https://api.robots.example.com/end, as: nobody}\n", 1)
	if _, err := module.Parse([]byte(robots)); err == nil || !strings.Contains(err.Error(), "is for what a person pasted") {
		t.Errorf("where the program makes the account: %v", err)
	}
}

// TestATripIsFoundByItsName holds that a step can only wait for a trip the file has, by the
// words the file gives its button.
func TestATripIsFoundByItsName(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(moduletest.Visits()))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := d.Trip("approve"); !ok || got != (module.Trip{Name: "approve", Label: "Approve the robot at Acme"}) {
		t.Errorf("the trip reads %+v, %t", got, ok)
	}
	if want := []string{"create", "approve"}; len(d.Trips()) != 2 || d.Trips()[0].Name != want[0] || d.Trips()[1].Name != want[1] {
		t.Errorf("the trips are %+v", d.Trips())
	}
	for _, name := range []string{"", "Approve", "leave"} {
		if got, ok := d.Trip(name); ok {
			t.Errorf("there is a trip %q: %+v", name, got)
		}
	}
	robots, err := module.Parse([]byte(moduletest.Robots))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := robots.Trip("approve"); ok || robots.Trips() != nil {
		t.Errorf("a module without trips has %+v", got)
	}
}
