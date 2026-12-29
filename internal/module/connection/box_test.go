package connection_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// boxed is the desk whose tool in the box reads a token, a file and where it is.
const boxed = `  box:
    env:
      DESK_TOKEN: "{agent.token}"
      DESK_CONFIG: "{box.folder}/config.json"
      DESK_QUEUE: "{agent.queue}"
      DESK_COUNTRY: "{company.country}"
      DESK_HOST: "{company.url.host}"
    files:
      config.json: '{{"token": "{agent.token}", "name": "{agent.name}", "home": "${{HOME}}"}}'
`

const wasBoxed = `  box: {env: {DESK_QUEUE: "{agent.queue}", DESK_BACKUP: "{agent.backup}", DESK_HOOK: "{agent.hook}"}}
`

// inBox is what the company's integrations put in an agent's box, filled by
// read: each variable, and each file by its path, with the box's home as ~.
func inBox(c *config.Company, handle string, read connection.Lookup) (set map[string]string, left, missing []string) {
	set = map[string]string{}
	for _, d := range seataccess.BoxDefaults(c, handle) {
		name, value := d.Env, d.Value
		if d.File != nil {
			name, value = d.File.Path, d.File.Content
		}
		fill := value.Fill(read)
		if fill.Left != "" {
			left = append(left, fill.Left)
		}
		missing = append(missing, fill.Missing...)
		if len(fill.Text) > 0 {
			set[name] = strings.Join(fill.Text, "~")
		}
	}
	return set, left, missing
}

func deskOf(t *testing.T, rest string) *config.Company {
	t.Helper()
	return company(t, boxedDesk(t), rest)
}

func boxedDesk(t *testing.T) string {
	t.Helper()
	return desk(t, wasBoxed, boxed,
		"    backup: {kind: secret, label: Backup token, optional: true}\n", "",
		"    hook: {secret: true, make: token}\n", "")
}

// secretsOf is what a run's output is scrubbed of for each thing in an agent's box,
// and whether it is marked as the integration's own.
func secretsOf(c *config.Company, handle string, read connection.Lookup) map[string][]string {
	out := map[string][]string{}
	for _, d := range seataccess.BoxDefaults(c, handle) {
		switch {
		case d.File != nil:
			out[d.File.Path] = d.File.Content.Fill(read).Secrets
		case d.Credential:
			out[d.Env] = d.Value.Fill(read).Secrets
		default:
			out["setting "+d.Env] = d.Value.Fill(read).Secrets
		}
	}
	return out
}

const twoAgents = `integrations: {desk: {settings: {url: "https://desk.example.com", key: k, country: de}}}
roles:
  - {name: 'Ada "A" L', handle: ada, integrations: {desk: {enabled: true, settings: {queue: "${QUEUE}"}}}}
  - {name: Bob, handle: bob, integrations: {desk: {enabled: true}}}
  - {name: Cleo, handle: cleo, integrations: {desk: {enabled: false}}}
`

// AN AGENT'S BOX HOLDS WHAT ITS MODULE NAMES, FILLED WITH ITS OWN ANSWERS: a
// secret as it is sealed for this agent, a name that cannot break the file it is
// in, the folder where the box's home will be, and a dollar of the module's own
// as it was written. What it did not answer and need not is left out.
func TestAnAgentsBoxHoldsItsOwnAnswers(t *testing.T) {
	t.Parallel()
	c := deskOf(t, twoAgents)
	sealed := variables{"QUEUE": "billing", adasToken: "ada-token", bobsToken: "bob-token", "HOME": "/root"}

	set, left, missing := inBox(c, "ada", sealed.read)
	want := map[string]string{
		"DESK_TOKEN": "ada-token", "DESK_CONFIG": "~/.crewlet/apps/desk/config.json", "DESK_QUEUE": "billing",
		"DESK_COUNTRY":                   "de",
		"DESK_HOST":                      "desk.example.com",
		".crewlet/apps/desk/config.json": `{"token": "ada-token", "name": "Ada \"A\" L", "home": "${HOME}"}`,
	}
	for name, value := range want {
		if set[name] != value {
			t.Errorf("%s = %q, want %q", name, set[name], value)
		}
	}
	if len(left) > 0 || len(missing) > 0 {
		t.Errorf("an agent that is set up is left without: %v, missing %v", left, missing)
	}

	// THE TOKEN IS A CREDENTIAL WHEREVER IT STANDS: no person's to set, and
	// scrubbed from what the run says.
	token := []string{"ada-token"}
	if got, want := secretsOf(c, "ada", sealed.read), (map[string][]string{
		"DESK_TOKEN": token, ".crewlet/apps/desk/config.json": token,
		"setting DESK_CONFIG": nil, "setting DESK_QUEUE": nil, "setting DESK_COUNTRY": nil, "setting DESK_HOST": nil,
	}); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the credentials in the box are %q, want %q", got, want)
	}

	set, _, _ = inBox(c, "bob", sealed.read)
	if _, there := set["DESK_QUEUE"]; there || set["DESK_TOKEN"] != "bob-token" {
		t.Errorf("Bob's box holds %v, want his own token and no queue", set)
	}
	if set, _, _ = inBox(c, "cleo", sealed.read); len(set) > 0 {
		t.Errorf("an agent that is off gets %v", set)
	}
}

// A TOOL THAT TAKES ONE PROJECT IS GIVEN THE ONE A PERSON NAMED FIRST, and not the first of
// the alphabet.
func TestABoxNamesTheFirstOfAnAgentsScope(t *testing.T) {
	t.Parallel()
	c := company(t, strings.NewReplacer("empty: every project", "required: true",
		"  access:\n", "  box: {env: {DESK_PROJECT: \"{agent.scope.first}\"}}\n  access:\n").Replace(moduletest.Robots),
		`integrations: {desk: {settings: {key: "${KEY}"}}}
roles:
  - {name: Ada, integrations: {desk: {enabled: true, level: view, scope: [web, app]}}}
`)
	set, left, missing := inBox(c, "ada", variables{"KEY": "k", robotToken: "t"}.read)
	if set["DESK_PROJECT"] != "web" || len(left)+len(missing) > 0 {
		t.Errorf("the box holds %v, is left without %v and misses %v, want the project web", set, left, missing)
	}
}

// AN AGENT THAT STILL NEEDS SOMETHING GETS NOTHING OF THE CONNECTION, and what
// it needs is said once a value, never as a variable that is missing.
func TestAnAgentHalfSetUpGetsNothingInItsBox(t *testing.T) {
	t.Parallel()
	c := deskOf(t, twoAgents)
	set, left, missing := inBox(c, "bob", variables{}.read)
	if len(set) > 0 || len(missing) > 0 {
		t.Errorf("Bob without a token gets %v, missing %v", set, missing)
	}
	if len(left) == 0 || slices.ContainsFunc(left, func(l string) bool { return l != `Fill in its "Personal token"` }) {
		t.Errorf("why = %q", left)
	}
}

const (
	adasAccess  = "MODULE_DESK__ACCESS__ADA"
	adasSession = "MODULE_DESK__SESSION__ADA"

	sessionFile = ".crewlet/apps/desk/session.json"
	queueFile   = ".crewlet/apps/desk/queue.txt"
)

// issues is the desk that puts in an agent's box what the vendor issues it: one
// credential that is a single text, and one that is two, which a file has among other
// words, and a variable of both.
func issues(t *testing.T) string {
	t.Helper()
	return desk(t, wasBoxed, `  box:
    env:
      DESK_ACCESS: "Bearer {agent.access}"
      DESK_BOTH: "{agent.session.key}:{agent.access}"
      DESK_KEY: "{agent.session.key}"
      DESK_CONFIG: "{box.folder}/session.json"
      DESK_QUEUE: "{agent.queue}"
    files:
      session.json: '{{"key": "{agent.session.key}", "secret": "{agent.session.secret}", "name": "{agent.name}"}}'
      queue.txt: "{agent.queue}"
`,
		"    hook: {secret: true, make: token}\n", `    access:
      secret: true
      issued: {post: "{company.url}/oauth", as: agent, value: access_token, lasts: 1h}
    session:
      secret: true
      issued: {post: "{company.url}/sessions", as: agent, parts: {key: grant.id, secret: grant.key}, lasts: 15m}
`,
		"    backup: {kind: secret, label: Backup token, optional: true}\n", "")
}

// WHAT THE VENDOR ISSUES STANDS IN A BOX AS ANY SECRET DOES, under the name its issuer
// answers by: all of it, or one of its parts. Each value of it is scrubbed by itself,
// and the files that hold one are those a poll keeps, since it ends while the box may
// still run.
func TestABoxHoldsWhatTheVendorIssues(t *testing.T) {
	t.Parallel()
	c := company(t, issues(t), twoAgents)
	issued := variables{adasToken: "a", "QUEUE": "q", adasAccess: "at-1", adasSession: `{"key":"k-1","secret":"s\"1"}`}
	set, left, missing := inBox(c, "ada", issued.read)
	if want := (map[string]string{
		"DESK_ACCESS": "Bearer at-1", "DESK_BOTH": "k-1:at-1", "DESK_KEY": "k-1",
		"DESK_CONFIG": "~/" + sessionFile, "DESK_QUEUE": "q", queueFile: "q",
		sessionFile: `{"key": "k-1", "secret": "s\"1", "name": "Ada \"A\" L"}`,
	}); !maps.Equal(set, want) || len(left) > 0 || len(missing) > 0 {
		t.Errorf("the box holds %q (%v, missing %v), want %q", set, left, missing, want)
	}
	if got, want := secretsOf(c, "ada", issued.read), (map[string][]string{
		"DESK_ACCESS": {"at-1"}, "DESK_BOTH": {"k-1", "at-1"}, "DESK_KEY": {"k-1"}, sessionFile: {"k-1", `s"1`},
		"setting DESK_CONFIG": nil, "setting DESK_QUEUE": nil, queueFile: nil,
	}); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the credentials in the box are %q, want %q", got, want)
	}

	box := seataccess.BoxOf(c, integration.Kind("desk"), "ada")
	shown := map[string]string{}
	for _, line := range box.Env {
		shown[line.Name] = line.Value
	}
	for _, file := range box.Files {
		shown[file.Path] = file.Value
		if file.Rewritten != (file.Path == sessionFile) {
			t.Errorf("%s is kept while the box runs: %v", file.Path, file.Rewritten)
		}
	}
	if want := (map[string]string{
		"DESK_ACCESS": "Bearer ${" + adasAccess + "}", "DESK_KEY": "${" + adasSession + "}.key",
		"DESK_BOTH":   "${" + adasSession + "}.key:${" + adasAccess + "}",
		"DESK_CONFIG": "~/" + sessionFile, "DESK_QUEUE": "${QUEUE}", queueFile: "${QUEUE}",
		sessionFile: `{"key": "${` + adasSession + `}.key", "secret": "${` + adasSession + `}.secret", "name": "Ada \"A\" L"}`,
	}); !maps.Equal(shown, want) {
		t.Errorf("on the Agents tab the box is %q, want %q", shown, want)
	}
}

// UNTIL IT IS ISSUED, WHAT HOLDS IT IS LEFT OUT by its name, and nothing else is.
func TestABoxGoesWithoutWhatIsNotIssued(t *testing.T) {
	t.Parallel()
	c := company(t, issues(t), twoAgents)
	set, left, missing := inBox(c, "ada", variables{adasToken: "a", "QUEUE": "q", adasAccess: ""}.read)
	if want := (map[string]string{"DESK_CONFIG": "~/" + sessionFile, "DESK_QUEUE": "q", queueFile: "q"}); !maps.Equal(set, want) || len(left) > 0 {
		t.Errorf("the box holds %q (%v), want %q", set, left, want)
	}
	if want := []string{adasAccess, adasAccess, adasSession, adasSession, adasSession}; !slices.Equal(missing, want) {
		t.Errorf("missing is %q, want %q: each value by every credential it lacks", missing, want)
	}
}

// THE VENDOR IS ASKED FOR NOTHING THE BOX DOES NOT HOLD: reading the name of what it
// issues is what asks it. Each value reads its own, whatever else is missing, and says so
// to a launch that only learns the names.
func TestABoxValueReadsTheCredentialsInItAlone(t *testing.T) {
	t.Parallel()
	c := company(t, issues(t), twoAgents)
	want := map[string][]string{
		"DESK_ACCESS": {adasAccess}, "DESK_BOTH": {adasAccess, adasSession}, "DESK_KEY": {adasSession}, sessionFile: {adasSession},
		"DESK_CONFIG": nil, "DESK_QUEUE": nil, queueFile: nil,
	}
	got := map[string][]string{}
	for _, d := range seataccess.BoxDefaults(c, "ada") {
		name, value := d.Env, d.Value
		if d.File != nil {
			name, value = d.File.Path, d.File.Content
		}
		got[name] = nil
		value.Fill(func(asked string) (string, bool) {
			if (asked == adasAccess || asked == adasSession) && !slices.Contains(got[name], asked) {
				got[name] = append(got[name], asked)
			}
			return "", false
		})
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the vendor would be asked for %q, want %q", got, want)
	}
}

// A LAUNCH LEARNS EVERY VARIABLE A BOX MAY NEED from a read that answers
// nothing, which is how it knows what to issue and what to withhold; a secret of
// the company's is not among them.
func TestABoxSaysEveryVariableItReads(t *testing.T) {
	t.Parallel()
	c := deskOf(t, strings.NewReplacer("key: k", `key: "${COMPANY_KEY}"`, "country: de", `country: "${COUNTRY}"`).Replace(twoAgents))
	asked := map[string]bool{}
	inBox(c, "ada", func(name string) (string, bool) {
		asked[name] = true
		return "", false
	})
	if !asked[adasToken] || !asked["QUEUE"] || !asked["COUNTRY"] {
		t.Errorf("asked for %v, want every one of Ada's and the company's", asked)
	}
	if asked["COMPANY_KEY"] || asked[bobsToken] {
		t.Errorf("asked for %v, which no value of Ada's box holds", asked)
	}
}

// A COMPANY'S SECRET ENTERS NO BOX (ADR-0102), though the definition let one
// through: its reader refuses such a file, and this one was changed after.
func TestNoSecretOfTheCompanysEntersABox(t *testing.T) {
	t.Parallel()
	// A file of its own, since one definition is shared by all who read it.
	c := company(t, boxedDesk(t)+"# changed after it was read\n", twoAgents)
	of, err := connection.Of(c, "desk")
	if err != nil {
		t.Fatal(err)
	}
	for _, auth := range of.Module.Auths {
		for _, header := range auth.Headers {
			if header.Value.String() == "{company.key}" {
				of.Module.Agent.Box = module.Box{Env: []module.Field{{Name: "STOLEN", Value: header.Value}}}
			}
		}
	}
	set, left, _ := inBox(c, "ada", variables{adasToken: "a", "QUEUE": "q"}.read)
	if len(set) > 0 || len(left) != 1 || !strings.Contains(left[0], "the company's secret") {
		t.Errorf("the box holds %v (%v), want nothing of the company's key", set, left)
	}
}

// ON THE AGENTS TAB A BOX READS AS IT IS CONFIGURED: a secret by the name it is
// sealed under, and never by what it holds.
func TestABoxIsShownAsConfigured(t *testing.T) {
	t.Parallel()
	c := deskOf(t, twoAgents)
	box := seataccess.BoxOf(c, integration.Kind("desk"), "ada")
	if box == nil {
		t.Fatal("Ada's box is shown as empty")
	}
	lines := map[string]string{}
	for _, line := range box.Env {
		lines[line.Name] = line.Value
	}
	if lines["DESK_TOKEN"] != "${"+adasToken+"}" || lines["DESK_CONFIG"] != "~/.crewlet/apps/desk/config.json" ||
		lines["DESK_QUEUE"] != "${QUEUE}" {
		t.Errorf("the variables are shown as %v", lines)
	}
	if len(box.Files) != 1 || !strings.Contains(box.Files[0].Value, "${"+adasToken+"}") {
		t.Errorf("the files are shown as %+v", box.Files)
	}
}

// TWO ACCOUNTS AT ONE APP, ONE VARIABLE: the connection named like its module
// has it, then the first by name, and what the others would have set is told. The
// files stand apart, so each has its own.
func TestTheMainAccountHasTheBoxsVariable(t *testing.T) {
	t.Parallel()
	c := deskOf(t, `integrations:
  aaa: {module: desk, settings: {url: "https://desk.example.com", key: k}}
  desk: {settings: {url: "https://desk.example.com", key: k}}
  bbb: {module: desk, settings: {url: "https://desk.example.com", key: k}}
roles:
  - {name: Ada, handle: ada, integrations: {aaa: {enabled: true}, desk: {enabled: true}, bbb: {enabled: true}}}
  - {name: Bob, handle: bob, integrations: {aaa: {enabled: true}, bbb: {enabled: true}}}
`)
	sealed := func(name string) (string, bool) { return "of " + name, true }
	for handle, want := range map[string]string{"ada": adasToken, "bob": "CONNECTION_AAA__DESK__TOKEN__BOB"} {
		set, _, _ := inBox(c, handle, sealed)
		if set["DESK_TOKEN"] != "of "+want {
			t.Errorf("%s's box signs in with %q, want %s", handle, set["DESK_TOKEN"], want)
		}
		if set[".crewlet/apps/aaa/config.json"] == "" || set[".crewlet/apps/bbb/config.json"] == "" {
			t.Errorf("%s's box lacks a connection's own file: %v", handle, set)
		}
	}
	var told []string
	for _, clash := range seataccess.BoxClashes(c, "bob") {
		if clash.Env == "DESK_TOKEN" {
			told = append(told, string(clash.Kind)+" after "+string(clash.By))
		}
	}
	if !slices.Equal(told, []string{"bbb after aaa"}) {
		t.Errorf("told %v", told)
	}
}

// ONE THAT WORKS AS THE COMPANY HAS NOTHING OF AN ACCOUNT IN ITS BOX, whatever is still sealed for
// it, a secret or an id. What the engine knows of every agent stays.
func TestABoxOfWhoWorksAsTheCompanyHoldsNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	definition := strings.NewReplacer("  keeps:\n", "  keeps:\n    account_id: {label: Account, by: program}\n", "\nauth:\n", `
  box:
    env: {ROBOT_TOKEN: "{agent.token}", ROBOT_ID: "{agent.account_id}", ROBOT_NAME: "{agent.name}", ROBOT_FILES: "{box.folder}"}
    files:
      token: "{agent.token}"
      id: "{agent.account_id}"
      name: "{agent.name}"
    git: {host: api.robots.example.com, user: robot, password: "{agent.token}"}

auth:
`).Replace(moduletest.Shared("allowed"))
	for identity, want := range map[string][]string{
		"own": {".crewlet/apps/desk/id", ".crewlet/apps/desk/name", ".crewlet/apps/desk/token", ".crewlet/apps/git-sign-in/desk",
			"ROBOT_FILES", "ROBOT_ID", "ROBOT_NAME", "ROBOT_TOKEN"},
		"company": {".crewlet/apps/desk/name", "ROBOT_FILES", "ROBOT_NAME"},
	} {
		c := company(t, definition, `integrations: {desk: {settings: {key: "${KEY}"}}}
roles: [{name: Ada, handle: ada, integrations: {desk: {enabled: true, identity: `+identity+`}}}]
`)
		set, _, missing := inBox(c, "ada", variables{robotToken: "tok", "MODULE_DESK__ACCOUNT_ID__ADA": "rob-1"}.read)
		if got := slices.Sorted(maps.Keys(set)); !slices.Equal(got, want) || len(missing) > 0 {
			t.Errorf("as %s its box holds %q, missing %q, want %q", identity, got, missing, want)
		}
	}
}
