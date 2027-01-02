package notify_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
)

// knownAt is the fixture company, whose person has this account at the tracker.
func knownAt(account string) *org.Organization {
	o := company()
	o.Roles[2].Contact.Accounts = map[string]string{"tracker": account}
	return o
}

// A PERSON IS KNOWN AT A CONNECTED APP BY THE ACCOUNT ON THEIR SEAT, in whatever case
// the app writes it: an agent reads who acted and whose words it is given, and its turn
// is titled with them. Somebody who may not be reached is a stranger there.
func TestAPersonIsKnownByTheirAccountAtAnApp(t *testing.T) {
	t.Parallel()
	o := knownAt("u-Dana")
	m := newModuleRigIn(t, o)
	asked := func() *types.ExternalNotification {
		woke, _ := m.send(t, comment(7, "U-dana", "@ana look"))
		wantWoken(t, "Dana's comment", woke, "backend-engineer")
		return woke["backend-engineer"]
	}
	fence := func(n *types.ExternalNotification) string {
		fences := provenance.Fences(n.Body, provenance.Boundary(n.FenceBoundary))
		if len(fences) != 1 {
			t.Fatalf("the comment is not in one fence:\n%s", n.Body)
		}
		opening, _, _ := strings.Cut(fences[0], "\n")
		return opening
	}
	n := asked()
	if !strings.Contains(n.Body, "**By:** Dana Founder") || n.SenderName != "Dana Founder" {
		t.Errorf("the agent is told it was %q:\n%s", n.SenderName, n.Body)
	}
	if open := fence(n); !strings.Contains(open, "dana-founder") || strings.Contains(open, "trust=external") {
		t.Errorf("Dana's words are fenced as %s", open)
	}

	m.reg.ReconcileHumanContacts(o, env(nil), notify.StandingOf([]notify.Holder{
		{Seat: "dana-founder", Stage: iam.StageSuspended}}))
	n = asked()
	if open := fence(n); strings.Contains(n.Body, "Dana") || n.SenderName != "" || !strings.Contains(open, "trust=external") {
		t.Errorf("a suspended person's account is still theirs (%q, %s):\n%s", n.SenderName, open, n.Body)
	}
}

// AN ACCOUNT THE ENGINE SIGNED IN AS IS THAT AGENT'S, whatever a person's seat says of
// it: its own acts would otherwise read as that person's word, and wake it.
func TestAnAgentsOwnAccountIsNoPersons(t *testing.T) {
	t.Parallel()
	m := newModuleRigIn(t, knownAt("u-ana"))
	who := func() string {
		party, _ := m.reg.ByExternalID("tracker", "U-Ana")
		return party.Handle
	}
	if got := who(); got != "backend-engineer" {
		t.Errorf("the agent's account is %q's", got)
	}
	woke, _ := m.send(t, comment(7, "u-ana", "@ana look"))
	wantWoken(t, "the agent's own comment", woke)
	m.reg.SetAccounts(notify.Accounts{"tracker": {}})
	if got := who(); got != "dana-founder" {
		t.Errorf("once no agent has the account it is %q's", got)
	}
}

// CASE TELLS TWO ACCOUNTS APART WHERE THE APP SAYS SO, for a person and an agent alike,
// and a reconcile withdraws an account in the spelling it was registered under.
func TestAnAppSaysWhetherCaseTellsAccountsApart(t *testing.T) {
	t.Parallel()
	for name, ignore := range map[string]bool{"an app that ignores case": true, "one that does not": false} {
		o := knownAt("U-Dana")
		o.PeopleApps = map[string]org.PeopleApp{"tracker": {Title: "Tracker", IgnoreCase: ignore}}
		o.Normalize()
		r := notify.NewRegistry(o)
		r.ReconcileHumanContacts(o, env(nil), notify.Standing{})
		r.SetAccounts(notify.Accounts{"tracker": {"backend-engineer": {IDs: []string{"U-Ana"}}}})
		for id, want := range map[string]string{"U-Dana": "dana-founder", "U-Ana": "backend-engineer"} {
			if party, _ := r.ByExternalID("tracker", id); party.Handle != want {
				t.Errorf("%s: %s is %q", name, id, party.Handle)
			}
			if _, other := r.ByExternalID("tracker", strings.ToUpper(id)); other != ignore {
				t.Errorf("%s: %s is known in another case: %v", name, id, other)
			}
		}
		o.Roles[2].Contact.Accounts = nil
		known := func(id string) bool { _, ok := r.ByExternalID("tracker", id); return ok }
		if rec := r.ReconcileHumanContacts(o, env(nil), notify.Standing{}); rec.Withdrawn != 1 || known("U-Dana") {
			t.Errorf("%s: with the account gone from the seat, Dana is known by it: %+v", name, rec)
		}
		// Whoever keeps an account here writes it as the app does, and takes it back so.
		if err := r.Register("tracker", "U-Lee", "dana-founder"); err != nil || !known("U-Lee") {
			t.Errorf("%s: an account registered as the app writes it is not known by that: %v", name, err)
		}
		if !r.Unregister("tracker", "U-Lee", "dana-founder") || known("U-Lee") {
			t.Errorf("%s: an account taken back as the app writes it stays", name)
		}
	}
}

// AN ACCOUNT IS KNOWN AT ITS OWN CONNECTION ALONE, whatever two connections are called:
// what an agent is known by as a bot is kept under a name none can have.
func TestAnAccountIsKnownAtItsConnectionAlone(t *testing.T) {
	t.Parallel()
	o := company()
	o.Roles[2].Contact.Accounts = map[string]string{"tracker_bot": "u-dana"}
	o.PeopleApps = map[string]org.PeopleApp{"tracker": {Title: "Tracker"}, "tracker_bot": {Title: "Tracker bot"}}
	o.Normalize()
	r := notify.NewRegistry(o)
	r.ReconcileHumanContacts(o, env(nil), notify.Standing{})
	if _, ok := r.ByExternalID("tracker_bot", "u-dana"); !ok {
		t.Error("Dana is not known where the account is")
	}
	if party, ok := r.ByExternalID("tracker", "u-dana"); ok {
		t.Errorf("the account is %s's at another connection too", party.Handle)
	}
}

// noTriage is the file where nobody is chosen for an issue that is changed and that nobody owns.
var noTriage = []string{`because: You were assigned, waits: true}
        - {agent: "{company.triage}", because: Nobody owns it, otherwise: true}
        - {project: project.key, because: It is in your unit's project, otherwise: true}
      by: actor.id
`, `because: You were assigned, waits: true}
        - {project: project.key, because: It is in your unit's project, otherwise: true}
      by: actor.id
`}

// AN EVENT IN A UNIT'S SPACE OR PROJECT REACHES ITS LEAD, by the key in any case, and
// nobody where no unit has it, two leads could be meant, or a person leads it.
func TestAnEventReachesWhoLeadsWhereItHappened(t *testing.T) {
	t.Parallel()
	unit := func(name, lead string) *org.Unit {
		return &org.Unit{Name: name, Lead: lead, Space: "docs", Project: "web"}
	}
	page := `{"type":"page","page":{"id":"p-1","title":"Plan","space":{"key":"Docs"}},"actor":{"id":"u-x"}}`
	for name, tc := range map[string]struct {
		units []*org.Unit
		body  string
		want  []string
		why   string
	}{
		"a page of a unit's":              {[]*org.Unit{unit("Web", "backend-engineer")}, page, []string{"backend-engineer"}, "It is in your unit's space."},
		"an issue of a unit's":            {[]*org.Unit{unit("Web", "backend-engineer")}, issue(1, `[]`, `[]`), []string{"backend-engineer"}, "It is in your unit's project."},
		"an issue that somebody has":      {[]*org.Unit{unit("Web", "backend-engineer")}, issue(1, `[{"id":"u-lee"}]`, `[]`), []string{"engineering-lead"}, "You were assigned."},
		"a page of two with one lead":     {[]*org.Unit{unit("Web", "backend-engineer"), unit("App", "backend-engineer")}, page, []string{"backend-engineer"}, ""},
		"a page of two with two leads":    {[]*org.Unit{unit("Web", "backend-engineer"), unit("App", "engineering-lead")}, page, nil, ""},
		"a page nobody has":               {nil, page, nil, ""},
		"a page of a unit a person leads": {[]*org.Unit{unit("Web", "dana-founder")}, page, nil, ""},
	} {
		o := company()
		o.Units = tc.units
		woke, _ := newModuleRigIn(t, o, noTriage...).send(t, tc.body)
		wantWoken(t, name, woke, tc.want...)
		for _, handle := range tc.want {
			if n := woke[handle]; !strings.Contains(n.Body, tc.why) || n.Addressed != strings.Contains(tc.why, "assigned") {
				t.Errorf("%s: %s reads (an answer awaited: %v)\n%s", name, handle, n.Addressed, n.Body)
			}
		}
	}
}

// A LEAD IS TOLD OF WHAT NOBODY NEARER HAS, AND NOT DRAWN INTO IT: once it hands the thing
// on, all that is done to it is another's to hear.
func TestALeadDoesNotFollowWhatItIsToldOf(t *testing.T) {
	t.Parallel()
	o := company()
	o.Units = []*org.Unit{{Name: "Web", Lead: "backend-engineer", Project: "web"}}
	m := newModuleRigIn(t, o, append(commentFollows("false"),
		noTriage...)...)
	woke, _ := m.send(t, issue(7, `[]`, `[]`))
	wantWoken(t, "an issue nobody has", woke, "backend-engineer")
	m.send(t, comment(7, "u-ana", "@lee, yours"))
	woke, _ = m.send(t, comment(7, "u-x", "and this"))
	wantWoken(t, "what comes after the lead handed it on", woke, "engineering-lead")
}

// A WAKE NAMES THE ITEM ITS EVENT IS ABOUT BY THE CONNECTION AND THE ID WHOLE: one cut
// short, or that the end of a turn can't record, would be another item's or lost on the
// way, so it is on none. Its key follows the connection's name, since Worklet may have a
// WEB-7 too, and one too long for the records is left out, as is one that hides a sign: a
// line of the engine's names the item as it is.
func TestAWakeNamesTheItemItsEventIsAbout(t *testing.T) {
	t.Parallel()
	const id = "9007199254740993"
	m := newModuleRig(t)
	item := func(old, now string) (types.WorkItem, bool) {
		woke, _ := m.send(t, strings.ReplaceAll(comment(7, "u-x", "@ana look"), old, now))
		return notify.ModuleWorkItem("tracker", woke["backend-engineer"].Metadata)
	}
	want := types.WorkItem{Backend: "tracker", ID: id, Key: "tracker/WEB-7", Project: "WEB"}
	if got, ok := item(id, id); !ok || got != want {
		t.Errorf("the wake names %+v (%v), want %+v", got, ok, want)
	}
	long := strings.Repeat("x", types.MaxAppItemBytes)
	if got, ok := item(id, `"`+long+`"`); !ok || got.ID != long {
		t.Errorf("the longest id is %+v (%v)", got, ok)
	}
	for name, other := range map[string]string{"one longer": long + "x", "two lines": `a\nb`, "a space at its end": "a ",
		"one an end can't record": "a&b", "none": ""} {
		if got, ok := item(id, `"`+other+`"`); ok {
			t.Errorf("%s: the wake names %+v", name, got)
		}
	}
	woke, _ := m.send(t, audit("a-1"))
	if got, ok := notify.ModuleWorkItem("tracker", woke["engineering-lead"].Metadata); ok {
		t.Errorf("an event about no item names %+v", got)
	}
	// Its key is what its project is called, so one text is read as both.
	m = newModuleRig(t, `key: "{project.key}-{issue.number}", project: project.key}
      answer`, `key: project.key, project: project.key}
      answer`)
	for name, tc := range map[string]struct{ says, key, project string }{
		"the longest key":      {long[:192], "tracker/" + long[:192], long[:192]},
		"a key one longer":     {long[:193], "", long[:193]},
		"the longest project":  {long, "", long},
		"a project one longer": {long + "x", "", ""},
		"what JSON escapes":    {strings.Repeat("<", 34), "", ""},
		"two lines":            {`a\n b`, "tracker/a b", "a b"},
		"a space":              {" ", "", ""},
		"a sign nobody sees":   {"WEB\u202e", "", ""},
	} {
		if got, ok := item("WEB", tc.says); !ok || got.Key != tc.key || got.Project != tc.project {
			t.Errorf("%s: the wake names %+v (%v)", name, got, ok)
		}
	}
}

// THE WIDEST ITEM OF A CONNECTED APP FITS WHAT HOLDS THE LEAST OF ONE: past a meet's room
// no seat woken by the app could call one, and past an end's the turn is recorded as on
// nothing.
func TestTheWidestItemOfAnAppFitsEveryRecord(t *testing.T) {
	t.Parallel()
	word := strings.Repeat("x", types.MaxAppItemBytes)
	widest := types.WorkItem{Backend: types.WorkBackend(strings.Repeat("a", module.MaxName)), ID: word, Key: word, Project: word}
	written, err := json.Marshal(widest)
	if err != nil || len(written) > coord.MaxMeetWorkItemBytes {
		t.Errorf("it takes %d bytes of the %d in a meet (%v)", len(written), coord.MaxMeetWorkItemBytes, err)
	}
	if !executorkeep.WorkItemWithin(widest.Ref()) {
		t.Errorf("an end records no reference of %d bytes", len(widest.Ref()))
	}
}

// A PERSON'S ISSUE IS NOBODY'S FOR THE LEAD TO PICK UP: whoever the company chose for what
// nobody owns isn't woken for it, and is for that of a stranger, or of a person who may not
// be reached.
func TestAPersonsIssueIsNoOrphan(t *testing.T) {
	t.Parallel()
	o := knownAt("u-Dana")
	m := newModuleRigIn(t, o)
	const danas = `[{"id":"U-dana"}]`
	woke, _ := m.send(t, issue(1, danas, `[]`))
	wantWoken(t, "Dana's issue", woke)
	woke, _ = m.send(t, issue(2, `[{"id":"u-outsider"}]`, `[]`))
	wantWoken(t, "an outsider's issue", woke, "engineering-lead")

	// An agent's id that no sync has signed in with is no person's.
	if err := m.reg.Register("tracker", "u-old", "engineering-lead"); err != nil {
		t.Fatal(err)
	}
	if got := m.reg.PeopleOn("tracker"); !slices.Equal(got, []string{"u-dana"}) {
		t.Errorf("the people there are %q", got)
	}

	m.reg.ReconcileHumanContacts(o, env(nil), notify.StandingOf([]notify.Holder{
		{Seat: "dana-founder", Stage: iam.StageSuspended}}))
	woke, _ = m.send(t, issue(3, danas, `[]`))
	wantWoken(t, "a suspended person's issue", woke, "engineering-lead")
}
