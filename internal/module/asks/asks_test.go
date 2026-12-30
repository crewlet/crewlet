package asks_test

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// tracker is the made-up module that uses every part of the format, with each
// pair of edits made to its file.
func tracker(t *testing.T, edits ...string) asks.Asks { return of(t, "tracker", edits...) }

func of(t *testing.T, name string, edits ...string) asks.Asks {
	t.Helper()
	file, err := os.ReadFile("../testdata/" + name + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(file)
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(text, edits[i]) {
			t.Fatalf("the file has no %q", edits[i])
		}
		text = strings.ReplaceAll(text, edits[i], edits[i+1])
	}
	d, err := module.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return asks.Of(d)
}

func TestEverythingAModuleAsksForIsNamed(t *testing.T) {
	t.Parallel()
	got := tracker(t)
	// WHAT AN EVENT'S WAKES STAND FOR is for the comparison alone.
	var events []string
	for _, e := range got.Events {
		events = append(events, e.Did+": "+strings.Join(e.Told, "|"))
		if len(e.Wakes) == 0 {
			t.Errorf("%q wakes nobody", e.Did)
		}
	}
	if want := []string{"Somebody commented: Answer the comment if it asks you something.|You were named|The issue is labelled with you",
		"An issue was opened: You were assigned|Nobody owns it|It is in your unit's project",
		"An issue was changed: You were assigned|Nobody owns it|It is in your unit's project",
		"A build you started failed: Find out why it failed and fix it.",
		"The workspace's settings changed: ",
		"A page changed: It is in your unit's space"}; !slices.Equal(events, want) {
		t.Errorf("events\n %q\nwant\n %q", events, want)
	}
	// SAID ONCE where two ways to wake somebody give the same reason.
	if same := tracker(t, "Nobody owns it", "You were assigned").Events[1].Told; !slices.Equal(same, []string{"You were assigned", "It is in your unit's project"}) {
		t.Errorf("two ways with one reason say %q", same)
	}
	got.Events = nil
	want := asks.Asks{
		Hosts: []string{"<Workspace>.tracker.example.com", "mcp.tracker.example.com",
			// EUROPE'S AND AMERICA'S, and no MCP host for America, which
			// the definition gives none.
			"files-eu.example.com", "files.example.com", "mcp-eu.example.com"},
		Links: []string{},
		Secrets: []asks.Secret{{Name: "api_key", Label: "API key"},
			// ONLY UNDER ONE ANSWER, so a company can do without it.
			{Name: "audit_key", Label: "Audit key", Optional: true}, {Name: "token", Label: "Personal token", Agents: true}},
		People: &asks.People{Label: "Tracker user ID", Mention: "@[{id}]",
			Hint: vendortext.Of(vendortext.W("Open "), vendortext.UI("Profile"), vendortext.W(" in the tracker and copy the ID."))},
		Box: []string{"TRACKER_TOKEN", "TRACKER_CONFIG", "config.json"},
		Git: []string{"git.files-eu.example.com", "git.files.example.com"},
		Tools: []asks.Tool{{Name: "comment", About: "Comment on an issue.", Writes: true},
			{Name: "find_issues", About: "Search issues by their words."},
			{Name: "attach", About: "Attach a text file to an issue.", Writes: true}},
		Checks: []asks.Check{{Name: "issue_state", About: "The state of an issue.", Said: "Issue {args.issue} is {state}."}},
		Atlas:  []asks.AtlasPart{}, Owns: []string{}, Permissions: []asks.Permission{},
		Servers: []string{"tracker", "regional"}, Runs: []asks.Run{}, Trips: []asks.Trip{}, Jobs: []asks.Job{}, Products: []asks.Product{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("asks for\n %+v\nwant\n %+v", got, want)
	}
	if audit := tracker(t, "label: Audit key, only: {plan: enterprise}", "label: Audit key, optional: true",
		"nobody owns, optional: true", "nobody owns, optional: true, only: {plan: enterprise}").Secrets[1]; audit != want.Secrets[1] {
		t.Errorf("a secret that nobody has to give is asked for as %+v", audit)
	}
}

// trackersCheck is what the company's answers are tried with.
const trackersCheck = `  check:
    get: https://{company.workspace}.tracker.example.com/api/team
    headers: {X-Region: "{company.region}"}
    keeps: {team: team.name}
`

// WHERE PEOPLE ARE SENT IS AGREED TO, each host once and apart from where requests go,
// and an update that sends them elsewhere asks again.
func TestWhereAModulesPagesAreIsAskedFor(t *testing.T) {
	t.Parallel()
	const pages = `pages:
  home: {label: Overview, url: "https://app.example.com/"}
  usage: {label: Usage, url: "https://app.example.com/usage"}
  issues: {label: Issues, url: "https://{company.workspace}.tracker.example.com/issues"}
`
	before, now := tracker(t), tracker(t, "\nhosts:", "\n"+pages+"hosts:")
	if want := []string{"app.example.com", "<Workspace>.tracker.example.com"}; !slices.Equal(now.Links, want) {
		t.Errorf("links to %q, want %q", now.Links, want)
	}
	if beyond := now.Beyond(before); !slices.Equal(beyond.Links, now.Links) || len(beyond.Hosts) != 0 || beyond.None() {
		t.Errorf("newly asks for %+v", beyond)
	}
}

// SO IS WHERE A CHAT'S MESSAGES ARE, with what its program finds out in the place of it.
func TestWhereAChatsMessagesAreIsAskedFor(t *testing.T) {
	t.Parallel()
	for file, want := range map[string][]string{moduletest.Lounge: {}, moduletest.LoungeLinked(): {"<Workspace>.lounge.example.com"}} {
		d, err := module.Parse([]byte(file))
		if err != nil {
			t.Fatal(err)
		}
		if got := asks.Of(d).Links; !slices.Equal(got, want) {
			t.Errorf("links to %q, want %q", got, want)
		}
	}
}

// WHAT GOES ON THE ATLAS IS AGREED TO, with whose it is said to be, and so is a module
// saying which names there are the company's: an update that does so newly asks again.
func TestWhatAModulePutsOnTheAtlasIsAskedFor(t *testing.T) {
	t.Parallel()
	now := of(t, "meter")
	projects, alerts := asks.AtlasPart{Name: "projects", Label: "Projects", As: "meter"}, asks.AtlasPart{Name: "alerts", Label: "Alerts", As: "meter"}
	if !slices.Equal(now.Atlas, []asks.AtlasPart{projects, alerts}) || !slices.Equal(now.Owns, []string{"domain"}) {
		t.Fatalf("asks for %+v, and says %q are the company's", now.Atlas, now.Owns)
	}
	for name, c := range map[string]struct {
		edits []string // to the version before
		atlas []asks.AtlasPart
		owns  []string
	}{
		"nothing":      {nil, []asks.AtlasPart{}, []string{}},
		"a part":       {[]string{"    alerts:\n", "    alarms:\n"}, []asks.AtlasPart{alerts}, []string{}},
		"a label":      {[]string{"label: Alerts", "label: Alarms"}, []asks.AtlasPart{}, []string{}},
		"whose it is":  {[]string{"atlas:\n  parts:", "atlas:\n  vendor: acme\n  parts:"}, []asks.AtlasPart{projects, alerts}, []string{}},
		"what is ours": {[]string{"  owns: domain\n", ""}, []asks.AtlasPart{}, []string{"domain"}},
	} {
		got := now.Beyond(of(t, "meter", c.edits...))
		if !slices.Equal(got.Atlas, c.atlas) || !slices.Equal(got.Owns, c.owns) || got.None() != (len(c.atlas)+len(c.owns) == 0) {
			t.Errorf("%s: asks for %+v and %q", name, got.Atlas, got.Owns)
		}
	}
}

// A PROGRAM THAT MAKES ACCOUNTS FOR THE AGENTS IS AGREED TO FOR IT, and one that
// begins to with an update is asked about anew.
func TestAProgramThatMakesAccountsIsAgreedToForIt(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(moduletest.Robots))
	if err != nil {
		t.Fatal(err)
	}
	now := asks.Of(d)
	before := now
	before.Accounts = false
	if got := now.Beyond(before); !got.Accounts || got.None() {
		t.Errorf("an update that begins to make them asks for %+v", got)
	}
	for name, was := range map[string]asks.Asks{"makes them as before": now, "no longer makes them": before} {
		if got := was.Beyond(now); !got.None() {
			t.Errorf("an update that %s asks for %+v", name, got)
		}
	}
}

// WHOSE ACCOUNT AN AGENT WORKS WITH THAT NOBODY CHOSE FOR changes with the file, so an update
// asks either way: for its own account, or for the company's, which it moves to.
func TestAnUpdateThatMovesAgentsToAnotherAccountAsks(t *testing.T) {
	t.Parallel()
	read := func(file string) asks.Asks {
		t.Helper()
		d, err := module.Parse([]byte(file))
		if err != nil {
			t.Fatal(err)
		}
		return asks.Of(d)
	}
	some, every, always := read(moduletest.Shared("default")), read(moduletest.Shared("allowed")), read(moduletest.Robots)
	for name, c := range map[string]struct {
		before, now      asks.Asks
		accounts, chosen bool
	}{
		"an install":                          {asks.Asks{}, some, true, true},
		"an install with one for every agent": {asks.Asks{}, every, true, false},
		"the company's to an agent's own":     {some, every, true, false},
		"the company's to an own one always":  {some, always, true, false},
		"an agent's own to the company's":     {every, some, false, true},
		"an own one always to the company's":  {always, some, false, true},
		"the company's again":                 {some, some, false, false},
		"an own one, and now with a choice":   {always, every, false, false},
	} {
		got := c.now.Beyond(c.before)
		if got.Accounts != c.accounts || got.AccountsChosen != c.chosen {
			t.Errorf("%s asks for accounts %t and chosen ones %t, want %t and %t", name, got.Accounts, got.AccountsChosen, c.accounts, c.chosen)
		}
		if got.Permissions = nil; got.None() == (c.accounts || c.chosen) {
			t.Errorf("%s says that it asks for nothing: %t", name, got.None())
		}
	}
}

// WHAT A MODULE'S WORD IS TAKEN FOR IS AGREED TO: one that hosts the company's code decides
// what a merge waits on. What it tells the engine of there is part of that and wakes nobody,
// so it stands under no event. One that is the company's chat takes the place of another,
// and what it says was said there an agent believes.
func TestThePartsAModuleAnswersForAreAgreedTo(t *testing.T) {
	t.Parallel()
	version := func(text string) asks.Asks {
		t.Helper()
		d, err := module.Parse([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return asks.Of(d)
	}
	now := version(moduletest.Forge)
	var events []string
	for _, e := range now.Events {
		events = append(events, e.Did)
	}
	if !slices.Equal(now.Jobs, []asks.Job{asks.JobCodeHost, asks.JobCodeFiles}) || !slices.Equal(events, []string{"Somebody commented", "A check of what you pushed has failed"}) {
		t.Errorf("it answers for %q and wakes agents when %q", now.Jobs, events)
	}
	if quiet := version(strings.Replace(moduletest.Forge, "    files: true\n", "", 1)); !slices.Equal(quiet.Jobs, []asks.Job{asks.JobCodeHost}) {
		t.Errorf("without files it answers for %q", quiet.Jobs)
	}
	if chat := version(moduletest.Lounge); !slices.Equal(chat.Jobs, []asks.Job{asks.JobChat, asks.JobChatThread}) {
		t.Errorf("a chat answers for %q", chat.Jobs)
	}
	if deaf := version(strings.Replace(moduletest.Lounge, "    thread: {by: program}\n", "", 1)); !slices.Equal(deaf.Jobs, []asks.Job{asks.JobChat}) {
		t.Errorf("a chat that reads no thread answers for %q", deaf.Jobs)
	}
	if work := version(moduletest.Backlog()); !slices.Equal(work.Jobs, []asks.Job{asks.JobTracker}) {
		t.Errorf("a tracker answers for %q", work.Jobs)
	}
	if wiki := version(moduletest.Shelf); !slices.Equal(wiki.Jobs, []asks.Job{asks.JobKnowledge}) {
		t.Errorf("a wiki answers for %q", wiki.Jobs)
	}
	before := now
	before.Jobs = nil
	if got := now.Beyond(before); !slices.Equal(got.Jobs, now.Jobs) || got.None() {
		t.Errorf("an update that begins to asks for %+v", got)
	}
	for name, was := range map[string]asks.Asks{"answers for it as before": now, "no longer does": before} {
		if got := was.Beyond(now); !got.None() {
			t.Errorf("an update that %s asks for %+v", name, got)
		}
	}
}

// AN UPDATE IS AGREED TO FOR WHAT IT CAN NEWLY DO OR REACH, and never for how
// it is worded, which is shown instead.
func TestAnUpdateAsksOnlyForWhatIsNew(t *testing.T) {
	t.Parallel()
	before := tracker(t)
	for name, tc := range map[string]struct {
		edits []string
		// more is what the answer names, by its kind, and words what is
		// reworded, by what it is of.
		more, words []string
	}{
		"nothing":            {[]string{"version: 1.4.0", "version: 1.5.0"}, nil, nil},
		"a host":             {[]string{"files-eu", "files-de"}, []string{"files-de.example.com", "git.files-de.example.com"}, nil},
		"a secret":           {[]string{"api_key", "admin_key"}, []string{"admin_key"}, nil},
		"a secret's label":   {[]string{"label: API key", "label: Admin key"}, nil, nil},
		"a variable":         {[]string{"TRACKER_TOKEN:", "TRACKER_KEY:"}, []string{"TRACKER_KEY"}, nil},
		"a server":           {[]string{"    regional: {url", "    local: {url"}, []string{"local"}, nil},
		"git's sign-in":      {[]string{"host: \"git.{company.region.files}", "host: \"git.{company.region.mcp}"}, []string{"git.mcp-eu.example.com"}, nil},
		"a tool that writes": {[]string{"    writes: false\n", ""}, []string{"find_issues"}, nil},
		"a wider event":      {[]string{"action: edited", "action: [edited, moved]"}, []string{"An issue was changed"}, nil},
		"somebody it wakes":  {[]string{"      for: build.started_by.id\n", "      for: [build.started_by.id, build.owner.id]\n"}, []string{"A build you started failed"}, nil},
		"another project":    {[]string{"{project: project.key, because", "{project: issue.team.key, because"}, []string{"An issue was opened", "An issue was changed"}, nil},
		"another space":      {[]string{"{space: page.space.key", "{space: page.home.key"}, []string{"A page changed"}, nil},
		"nobody more":        {[]string{"        - {followers: true}\n", "", "      follows: 168h\n", ""}, nil, nil},
		"a tool's words":     {[]string{"Comment on an issue.", "Say something on an issue."}, nil, []string{"comment"}},
		"a check":            {[]string{"  issue_state:", "  issue_status:"}, []string{"issue_status"}, nil},
		"a check's words":    {[]string{"The state of an issue.", "What an issue has come to."}, nil, []string{"issue_state"}},
		"a check's sentence": {[]string{"is {state}.", "stands at {state}."}, nil, []string{"issue_state"}},
		"an event's words":   {[]string{"You were named", "You were asked"}, nil, []string{"Somebody commented"}},
		"a mention":          {[]string{`mention: "@[{id}]"`, `mention: "@{id}"`}, nil, []string{"Tracker user ID"}},
		"a person's words":   {[]string{"label: Tracker user ID", "label: Tracker ID", "Open **Profile**", "Go to **Profile**"}, nil, nil},
		"a program": {[]string{"\nhosts:", "\nprogram: {protocol: 1}\nhosts:", trackersCheck, "  check: {by: program}\n",
			"    team: {label: Team}\n", ""}, []string{"a program"}, nil},
	} {
		after := tracker(t, tc.edits...)
		got := after.Beyond(before)
		var more, words []string
		more = append(more, got.Hosts...)
		for _, s := range got.Secrets {
			more = append(more, s.Name)
		}
		more = slices.Concat(more, got.Box, got.Git, got.Servers)
		for _, x := range got.Tools {
			more = append(more, x.Name)
		}
		for _, c := range got.Checks {
			more = append(more, c.Name)
		}
		for _, e := range got.Events {
			more = append(more, e.Did)
		}
		if got.Program {
			more = append(more, "a program")
		}
		if got.None() != (len(more) == 0) {
			t.Errorf("%s: asking for %q is said to be nothing: %v", name, more, got.None())
		}
		for _, r := range after.Reworded(before) {
			words = append(words, r.Of)
		}
		if !slices.Equal(more, tc.more) || !slices.Equal(words, tc.words) || got.None() != (len(tc.more) == 0) {
			t.Errorf("an update with %s new asks for %q and rewords %q, want %q and %q", name, more, words, tc.more, tc.words)
		}
	}
	// ANOTHER PROGRAM reaches the hosts the last one did, and asks for nothing.
	programmed := []string{"\nhosts:", "\nprogram: {protocol: 1}\nhosts:", trackersCheck, "  check: {by: program}\n", "    team: {label: Team}\n", ""}
	if more := tracker(t, append(programmed, "version: 1.4.0", "version: 1.5.0")...).Beyond(tracker(t, programmed...)); !more.None() {
		t.Errorf("a program in the place of another asks for %+v", more)
	}
	// AN ACCOUNT OF EACH PERSON'S is asked for by the first version that has a use for it.
	file, err := os.ReadFile("../testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(file), "\npeople:\n")
	block, _, _ := strings.Cut(rest, "\nauth:\n")
	nobody := tracker(t, "people:\n"+block+"\n", "")
	if more := before.Beyond(nobody); more.People == nil || more.None() || len(before.Reworded(nobody)) != 0 {
		t.Errorf("the first version to ask each person for their account asks for %+v", more)
	}
	if more := nobody.Beyond(before); !more.None() {
		t.Errorf("one that asks nobody any more asks for %+v", more)
	}
	// AND BACK: a tool that stops writing asks for nothing.
	if more := before.Beyond(tracker(t, "    writes: false\n", "")); !more.None() {
		t.Errorf("a tool that only reads now asks for %+v", more)
	}
}

// A MODULE THAT ENDS WHAT A PERSON PASTED IS AGREED TO FOR IT, since a token that also
// works somewhere else stops there too.
func TestAModuleThatEndsTokensIsAgreedToForIt(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(strings.Replace(moduletest.Desk, "\nauth:\n",
		"\n  revoke: {post: \"{company.url}/api/tokens/end\", as: ending}\nauth:\n  ending: {form: {token: \"{agent.token}\"}}\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	now := asks.Of(d)
	before := now
	before.Ends = false
	if got := now.Beyond(before); !got.Ends || got.None() {
		t.Errorf("an update that begins to end them asks for %+v", got)
	}
	if got := before.Beyond(now); !got.None() {
		t.Errorf("an update that no longer does asks for %+v", got)
	}
}

// WHAT SOMEBODY IS SENT TO THE VENDOR FOR IS AGREED TO, since what they approve there an
// agent works with: another trip is asked about anew, and another word for one isn't.
func TestAModuleIsAgreedToForItsTrips(t *testing.T) {
	t.Parallel()
	read := func(edits ...string) asks.Asks {
		t.Helper()
		d, err := module.Parse([]byte(strings.NewReplacer(edits...).Replace(moduletest.Visits())))
		if err != nil {
			t.Fatal(err)
		}
		return asks.Of(d)
	}
	create, approve := asks.Trip{Name: "create", Label: "Create the robot at Acme"}, asks.Trip{Name: "approve", Label: "Approve the robot at Acme"}
	now := read()
	if !slices.Equal(now.Trips, []asks.Trip{create, approve}) {
		t.Errorf("asks for %+v", now.Trips)
	}
	if got := now.Beyond(read("      approve: {by: program, label: Approve the robot at Acme}\n", "")); !slices.Equal(got.Trips, []asks.Trip{approve}) || got.None() {
		t.Errorf("one trip more asks for %+v", got)
	}
	if got := now.Beyond(read("Approve the robot at Acme", "Approve it")); !got.None() {
		t.Errorf("another word for a trip asks for %+v", got)
	}
}

// WHAT SOMEBODY SIGNS IN FOR IS AGREED TO, with all that an agent's level may need later:
// what goes out with it is done as them. An update asks for the scopes it adds alone, and not
// for another word.
func TestAModuleIsAgreedToForItsSignIn(t *testing.T) {
	t.Parallel()
	read := func(edits ...string) asks.Asks {
		t.Helper()
		d, err := module.Parse([]byte(strings.NewReplacer(edits...).Replace(moduletest.Club)))
		if err != nil {
			t.Fatal(err)
		}
		return asks.Of(d)
	}
	now := read()
	if s := now.SignIn; s == nil || s.Label != "Sign in to the club" || s.Hint.String() != "As somebody who may invite members." ||
		!slices.Equal(s.Scopes, []string{"members.read", "invitations.write"}) || s.Optional {
		t.Fatalf("asks for %+v", s)
	}
	const scopes, signed = "        scopes: [members.read]\n", `auth:
  company: {headers: {Authorization: "Bearer {company.token}"}}`
	programs := []string{signed, `program: {protocol: 1}
auth:
  company: {headers: {X-Key: "{company.client_secret}"}}
  person: {headers: {Authorization: "Bearer {company.token}"}}`,
		"{label: Club}", "{label: Club, by: program}",
		"  check:\n    get: \"{company.url}/api/club\"\n    keeps: {club: name}\n", "  check: {by: program}\n"}
	needed, spare := read(programs...), read(append(programs, scopes, scopes+"        optional: true\n")...)
	if needed.SignIn.Optional || !spare.SignIn.Optional {
		t.Errorf("one that somebody has to do is asked for as %+v, and one that nobody has to as %+v", needed.SignIn, spare.SignIn)
	}
	if got := needed.Beyond(spare); got.SignIn == nil || got.SignIn.Optional || len(got.SignIn.Scopes) > 0 || got.None() {
		t.Errorf("one that somebody has to do now is asked for as %+v", got.SignIn)
	}
	if got := spare.Beyond(needed); !got.None() {
		t.Errorf("one that nobody has to do any more is asked for as %+v", got.SignIn)
	}
	if got := spare.Beyond(spare); !got.None() {
		t.Errorf("the same that nobody has to do is asked for as %+v", got.SignIn)
	}
	before := read(", scopes: [invitations.write]", "")
	if got := now.Beyond(before); got.SignIn == nil || !slices.Equal(got.SignIn.Scopes, []string{"invitations.write"}) || got.None() {
		t.Errorf("a level that needs more asks for %+v", got.SignIn)
	}
	for name, was := range map[string]asks.Asks{"the same": now, "another word": read("Sign in to the club", "Sign in there")} {
		if got := now.Beyond(was); got.SignIn != nil || !got.None() {
			t.Errorf("after %s it asks for %+v", name, got)
		}
	}
	if got := before.Beyond(now); !got.None() {
		t.Errorf("one scope less asks for %+v", got)
	}
}

// WHAT A PERSON IS GIVEN TO RUN IS AGREED TO, since it runs with all the rights they have at
// the vendor.
func TestAModuleIsAgreedToForWhatAPersonRuns(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(moduletest.Cloud))
	if err != nil {
		t.Fatal(err)
	}
	now := asks.Of(d)
	if want := []asks.Run{{Name: "anchor", Label: "Setup script"}}; !slices.Equal(now.Runs, want) {
		t.Errorf("asks for %+v, want %+v", now.Runs, want)
	}
	for language, pasted := range map[module.Language]bool{module.LanguageShell: false, module.LanguageSQL: false,
		module.LanguageText: true, module.LanguageJSON: true, module.LanguageYAML: true} {
		d, err := module.Parse([]byte(strings.Replace(moduletest.Cloud, "language: sh", "language: "+string(language), 1)))
		if err != nil {
			t.Fatal(err)
		}
		other := asks.Of(d)
		if other.Runs[0].Text != pasted {
			t.Errorf("a text in %s is one to paste: %t, want %t", language, other.Runs[0].Text, pasted)
		}
		// A TEXT THAT BECOMES A SCRIPT IS MORE, and a script that becomes a text isn't.
		if got := now.Beyond(other); got.None() == pasted {
			t.Errorf("a script after one in %s asks for %+v", language, got)
		}
		if got := other.Beyond(now); !got.None() {
			t.Errorf("one in %s after a script asks for %+v", language, got)
		}
	}
	before := now
	before.Runs = nil
	if got := now.Beyond(before); !slices.Equal(got.Runs, now.Runs) || got.None() {
		t.Errorf("an update that begins to asks for %+v", got)
	}
	if got := now.Beyond(now); !got.None() {
		t.Errorf("an update without one more asks for %+v", got)
	}
}

// A MODULE WHOSE AGENTS MAY ASK TO SPEND IS AGREED TO FOR IT, once: by the first version with
// a tool that does. Whoever sets the caps reads what account is meant.
func TestAModuleThatSpendsIsAgreedToForIt(t *testing.T) {
	t.Parallel()
	of := func(file string) asks.Asks {
		t.Helper()
		d, err := module.Parse([]byte(file))
		if err != nil {
			t.Fatal(err)
		}
		return asks.Of(d)
	}
	before, now := of(moduletest.Desk), of(moduletest.Budgets())
	want := &asks.Spend{Label: "Ad account", Example: "act_1234567890", Note: "Acme Desk may spend more than a daily budget on a single day.",
		Hint: vendortext.Of(vendortext.W("The number after "), vendortext.UI("act_"), vendortext.W(" in the address of the desk's ads."))}
	if before.Spend != nil || !reflect.DeepEqual(now.Spend, want) {
		t.Errorf("it asks for %+v, and the one that spends for %+v", before.Spend, now.Spend)
	}
	if more := now.Beyond(before); !reflect.DeepEqual(more.Spend, want) {
		t.Errorf("an update that begins to spend asks for %+v", more)
	}
	if (asks.Asks{Spend: want}).None() {
		t.Error("asking to spend is asking for nothing")
	}
	other := now
	other.Spend = &asks.Spend{Label: "Billing account"}
	for name, more := range map[string]asks.Asks{"no longer spends": before.Beyond(now), "says it otherwise": other.Beyond(now)} {
		if !more.None() {
			t.Errorf("an update that %s asks for %+v", name, more)
		}
	}
}

// A TOOL IS AGREED TO FOR WHO HAS IT AND WHO IS ASKED, and one that asks nobody any more,
// or that agents of a lower level have now, is asked about anew.
func TestAToolIsAgreedToForWhoIsAsked(t *testing.T) {
	t.Parallel()
	const (
		asked  = "    asks: {for: admin, to: refund it}\n"
		chosen = "    by: program\n    asks: {for: admin}\n"
	)
	version := func(from, rest string, changed ...string) asks.Asks {
		t.Helper()
		if rest != chosen {
			rest += "    post: https://api.robots.example.com/refunds\n"
		}
		d, err := module.Parse([]byte(strings.NewReplacer(changed...).Replace(moduletest.Robots) +
			"\ntools:\n  refund:\n    about: Give it back.\n" + from + rest))
		if err != nil {
			t.Fatal(err)
		}
		return asks.Of(d)
	}
	now := version("    from: build\n", asked)
	if tool := now.Tools[0]; tool.Asks != asks.AsksEach || tool.From != "Build" || !tool.Writes {
		t.Errorf("it asks for %+v", tool)
	}
	for name, c := range map[string]struct {
		from, rest string
		new        bool
	}{
		"as before":            {"    from: build\n", asked, false},
		"asks nobody any more": {"    from: build\n", "", true},
		"its program chooses":  {"    from: build\n", chosen, true},
		"from a lower level":   {"    from: view\n", asked, true},
		"from no level":        {"", asked, true},
		"from a higher level":  {"    from: admin\n", asked, false},
	} {
		if got := version(c.from, c.rest).Beyond(now); (len(got.Tools) == 1) != c.new || got.None() == c.new {
			t.Errorf("%s: an update asks for %+v", name, got.Tools)
		}
	}
	if got := now.Beyond(version("    from: build\n", "")); !got.None() {
		t.Errorf("one that asks from now on is asked about: %+v", got.Tools)
	}
	some := version("    from: build\n", chosen)
	if got := some.Tools[0]; got.Asks != asks.AsksSome || !got.Writes {
		t.Errorf("one whose program chooses asks for %+v", got)
	}
	if got := now.Beyond(some); !got.None() {
		t.Errorf("one that asks about each from now on is asked about: %+v", got.Tools)
	}
	if got := version("    from: build\n", "").Beyond(some); len(got.Tools) != 1 {
		t.Error("one that asks about none any more is not asked about")
	}
	// A LEVEL ADDED BEFORE THE OTHERS moves each of them up, and not who has the tool.
	const first = "      - {value: view, "
	added := []string{first, "      - {value: peek, label: Peek}\n" + first}
	for from, isNew := range map[string]bool{"build": false, "view": true, "peek": true} {
		if got := version("    from: "+from+"\n", asked, added...).Beyond(now); (len(got.Tools) == 1) != isNew {
			t.Errorf("from %s, with a level before the others, an update asks for %+v", from, got.Tools)
		}
	}
}

// suite is what the made-up module with products asks for, with each pair of edits made to
// its files.
func suite(t *testing.T, edits ...string) asks.Asks {
	t.Helper()
	bundle := moduletest.Suite()
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(bundle, edits[i]) {
			t.Fatalf("the files have no %q", edits[i])
		}
		bundle = strings.ReplaceAll(bundle, edits[i], edits[i+1])
	}
	d, err := module.ParseAll(moduletest.Unbundled(bundle))
	if err != nil {
		t.Fatal(err)
	}
	return asks.Of(d)
}

// WHAT EACH PRODUCT ASKS FOR IS TOLD APART FROM ITS MODULE'S, and a person agrees to it by the
// product: two may each have a tool called the same, and one is new where the other is not.
func TestAProductIsAgreedToByItself(t *testing.T) {
	t.Parallel()
	got := suite(t)
	if !got.Program || !slices.Equal(got.Hosts, []string{"api.suite.example.com"}) || len(got.Tools) > 0 || len(got.Products) != 2 {
		t.Fatalf("the module itself asks for %+v", got)
	}
	mail, ads := got.Products[0], got.Products[1]
	if mail.Name != "suite_mail" || mail.Title != "Acme Mail" || mail.Summary == "" || mail.Category != module.CategorySupport || mail.Asks.Program ||
		!mail.Asks.Accounts ||
		!slices.Equal(mail.Asks.Hosts, []string{"mail-eu.suite.example.com", "mail-us.suite.example.com"}) {
		t.Errorf("the first product asks for %+v", mail)
	}
	if want := []asks.Secret{{Name: "token", Label: "Token", Agents: true}}; ads.Name != "suite_ads" || ads.Asks.Accounts ||
		!slices.Equal(ads.Asks.Secrets, want) || len(ads.Asks.Tools) != 1 || ads.Asks.Tools[0].Name != "spent" {
		t.Errorf("the second product asks for %+v", ads)
	}
	if again := got.Beyond(suite(t)); !again.None() || len(again.Products) > 0 {
		t.Errorf("the same version asks for %+v beyond itself", again)
	}

	const tool = "What the ads cost in a month."
	moved := suite(t, "ads.suite.example.com", "adverts.suite.example.com").Beyond(got)
	if len(moved.Hosts) > 0 || len(moved.Products) != 1 || moved.Products[0].Name != "suite_ads" ||
		!slices.Equal(moved.Products[0].Asks.Hosts, []string{"adverts.suite.example.com"}) || len(moved.Products[0].Asks.Tools) > 0 {
		t.Errorf("with another host for one product it asks for %+v more", moved)
	}
	alone := got
	alone.Products = got.Products[:1]
	if new := got.Beyond(alone); new.None() || new.Program || len(new.Products) != 1 || !reflect.DeepEqual(new.Products[0], ads) {
		t.Errorf("with a product more it asks for %+v more", new)
	}
	// ONE THAT ASKS FOR NOTHING IS NEW ALL THE SAME.
	more := got
	more.Products = append(slices.Clip(got.Products), asks.Product{Name: "suite_notes", Title: "Acme Notes"})
	if new := more.Beyond(got); new.None() || len(new.Products) != 1 || new.Products[0].Name != "suite_notes" {
		t.Errorf("with a product more that asks for nothing it asks for %+v more", new)
	}
	reworded := suite(t, tool, "The month's bill.")
	if beyond := reworded.Beyond(got); !beyond.None() {
		t.Errorf("another wording is something new: %+v", beyond)
	}
	want := []asks.Rewording{{Of: "Acme Ads: spent", Was: []string{tool}, Now: []string{"The month's bill."}}}
	if got := reworded.Reworded(got); !reflect.DeepEqual(got, want) {
		t.Errorf("reworded are %+v, want %+v", got, want)
	}
}

// A PRODUCT SAYS ONLY WHAT ITS MODULE DOESN'T, since the module is connected before it.
// Mutation: leave `beside` out of `Of` and this is red.
func TestAProductDoesntRepeatItsModulesHosts(t *testing.T) {
	t.Parallel()
	got := suite(t, "hosts: [ads.suite.example.com]", "hosts: [api.suite.example.com, ads.suite.example.com]",
		"https://ads.suite.example.com/v1/me", "https://api.suite.example.com/v1/me")
	if ads := got.Products[1].Asks; !slices.Equal(got.Hosts, []string{"api.suite.example.com"}) ||
		!slices.Equal(ads.Hosts, []string{"ads.suite.example.com"}) {
		t.Errorf("the module talks to %q, and its product besides to %q", got.Hosts, ads.Hosts)
	}
	if more := got.Beyond(suite(t)); !more.None() {
		t.Errorf("a product that talks to its module's host too asks for %+v more", more)
	}
}

func TestATypedAddressIsNamedByItsField(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{
		"<Site address>":          "the address you give as Site address",
		"api.example.com":         "api.example.com",
		"<Workspace>.example.com": "<Workspace>.example.com",
		"<Region>.<Zone>":         "<Region>.<Zone>",
	} {
		if got := asks.HostSaid(host); got != want {
			t.Errorf("%s is told as %q, want %q", host, got, want)
		}
	}
}

// WHAT AN AGENT CAN BE GIVEN THERE IS AGREED TO, and one more of it with an update is
// asked about, by its name and not by its words.
func TestThePermissionsAnAgentCanBeGivenAreAgreedTo(t *testing.T) {
	t.Parallel()
	version := func(changed ...string) asks.Asks {
		t.Helper()
		d, err := module.Parse([]byte(strings.NewReplacer(changed...).Replace(moduletest.Hub)))
		if err != nil {
			t.Fatal(err)
		}
		return asks.Of(d)
	}
	now := version()
	if want := []asks.Permission{{Name: "contents", Label: "Contents"}, {Name: "issues", Label: "Issues"}, {Name: "workflows", Label: "Workflows"}}; !slices.Equal(now.Permissions, want) {
		t.Errorf("it asks for %+v, want %+v", now.Permissions, want)
	}
	const issues = "      issues: {label: Issues}\n"
	if got := now.Beyond(version(issues, "")); len(got.Permissions) != 1 || got.Permissions[0].Name != "issues" || got.None() {
		t.Errorf("an update with one more asks for %+v", got)
	}
	if got := version(issues, "      issues: {label: Tickets}\n").Beyond(now); !got.None() {
		t.Errorf("an update with another word for one asks for %+v", got)
	}
}

// AN ADDRESS'S DEFAULT IS A HOST THE AUTHOR CHOSE, so it is shown beside what somebody may
// type in its place, and an update that moves it is asked about.
func TestADefaultAddressIsAgreedTo(t *testing.T) {
	t.Parallel()
	const line = `default: "https://club.example.com"`
	read := func(with string) asks.Asks {
		t.Helper()
		d, err := module.Parse([]byte(strings.Replace(moduletest.Club, line, with, 1)))
		if err != nil {
			t.Fatal(err)
		}
		return asks.Of(d)
	}
	now := read(line)
	if want := []string{"club.example.com", "<Address>"}; !slices.Equal(now.Hosts, want) {
		t.Fatalf("the hosts are %q, want %q", now.Hosts, want)
	}
	if got := read(`default: "https://Club.example.net:8443/api"`).Beyond(now); !slices.Equal(got.Hosts, []string{"club.example.net:8443"}) || got.None() {
		t.Errorf("an update that moves the default asks for %q", got.Hosts)
	}
	if got := read("").Hosts; !slices.Equal(got, []string{"<Address>"}) {
		t.Errorf("without a default the hosts are %q", got)
	}
}

// A HOST WHOSE NAME A PROGRAM CHOOSES A PART OF is shown with each word it may choose, and
// with the part's name where a pattern says what may stand there.
func TestAHostAProgramCompletesIsShownInFull(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(moduletest.Cloud))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"signin.eu-1.cloud.example", "signin.us-1.cloud.example", "api.eu-1.cloud.example", "api.us-1.cloud.example",
		"tokens.cloud.example", "tools.eu-1.cloud.example",
		"compute.<region>.cloud.example", "compute.<region>.cloud.example.us", "queues.<region>.cloud.example", "queues.<region>.cloud.example.us"}
	if got := asks.Of(d).Hosts; !slices.Equal(got, want) {
		t.Errorf("the hosts are\n%q, want\n%q", got, want)
	}
}
