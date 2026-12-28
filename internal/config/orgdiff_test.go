package config_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// diffBase is the document every case edits: a root CEO, an Engineering
// division the CTO leads holding a Platform team, and a Design team beside it.
const diffBase = `
name: Acme
providers:
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: CEO
    handle: ceo
    llm: zulu
units:
  - name: Engineering
    id: engineering
    lead: cto
    project: ENG
    roles:
      - name: CTO
        handle: cto
        llm: zulu
    children:
      - name: Platform
        id: platform
        purpose: keep the lights on
        roles:
          - name: Staff Engineer
            handle: staff-eng
            llm: zulu
            mcp_env:
              github:
                GITHUB_TOKEN: ${PLATFORM_GITHUB}
          - name: SRE
            handle: sre
            llm: zulu
  - name: Design
    id: design
    lead: designer
    project: DSN
    roles:
      - name: Designer
        handle: designer
        llm: zulu
`

// parse is one document, as a write's prepared company would be: read and
// its identities minted, and not yet validated — a write is judged before
// it is validated.
func parse(t *testing.T, doc string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return c
}

// edit is the base document with one textual replacement, which the case
// asserts actually happened.
func edit(t *testing.T, old, replacement string) *config.Company {
	t.Helper()
	if !strings.Contains(diffBase, old) {
		t.Fatalf("the fixture has no %q to replace", old)
	}
	return parse(t, strings.Replace(diffBase, old, replacement, 1))
}

// only is the one change a diff holds, failing when it holds any other count.
func only(t *testing.T, d config.OrgDiff) config.OrgChange {
	t.Helper()
	if len(d.Changes) != 1 {
		t.Fatalf("changes = %+v, want exactly one", d.Changes)
	}
	return d.Changes[0]
}

// touches renders a change's places as side/unit/why/value, for comparison.
func touches(c config.OrgChange) []string {
	var out []string
	for _, t := range c.Touches {
		out = append(out, string(t.Side)+"/"+t.Unit+"/"+t.Why+"/"+t.Value)
	}
	return out
}

// AN UNCHANGED DOCUMENT CHANGES NOTHING.
//
// The control every other case rests on: a diff that reported something for
// the same document twice would refuse a lead every write.
func TestTheSameDocumentDiffsToNothing(t *testing.T) {
	t.Parallel()
	d := config.DiffOrg(parse(t, diffBase), parse(t, diffBase))
	if len(d.Changes) != 0 || len(d.Settings) != 0 {
		t.Errorf("an unchanged document diffed to %+v, settings %v", d.Changes, d.Settings)
	}
	if d.Before == nil || d.After == nil {
		t.Error("the diff carries no organization to decide its places in")
	}
}

// EVERY OP REACHES THE PLACES ITS SIDE OF THE WRITE HOLDS IT IN.
//
// An addition is placed where it lands, a removal where it was, a move at
// both ends, and an edit of a seat in its unit on both sides. A unit is placed
// in its PARENT, which is what keeps a lead from removing or moving the top
// unit they lead.
func TestEachOpReachesItsPlaces(t *testing.T) {
	t.Parallel()
	base := parse(t, diffBase)
	for _, c := range []struct {
		name    string
		after   *config.Company
		id      string
		op      config.OrgOp
		touches []string
	}{
		{"a seat added", edit(t, "          - name: SRE\n", "          - name: Intern\n            handle: intern\n            llm: zulu\n          - name: SRE\n"),
			"intern", config.OrgAdded, []string{"after/platform/place/"}},
		{"a seat removed", edit(t, "          - name: SRE\n            handle: sre\n            llm: zulu\n", ""),
			"sre", config.OrgRemoved, []string{"before/platform/place/"}},
		{"a seat edited", edit(t, "            handle: sre\n", "            handle: sre\n            goal: keep it up\n"),
			"sre", config.OrgChanged, []string{"before/platform/place/", "after/platform/place/"}},
		{"a unit removed is placed in its parent", edit(t, "  - name: Design\n    id: design\n    lead: designer\n    project: DSN\n    roles:\n      - name: Designer\n        handle: designer\n        llm: zulu\n", ""),
			"design", config.OrgRemoved, []string{"before//place/"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := config.DiffOrg(base, c.after)
			var change config.OrgChange
			for _, ch := range d.Changes {
				if ch.ID == c.id {
					change = ch
				}
			}
			if change.Op != c.op || !slices.Equal(touches(change), c.touches) {
				t.Errorf("%s = %s %v, want %s %v (all changes: %+v)",
					c.id, change.Op, touches(change), c.op, c.touches, d.Changes)
			}
		})
	}
}

// A MOVE REACHES BOTH ENDS, and a unit's seats move with it without changing.
//
// Moving Platform from Engineering to Design is one change, placed in its
// parent on each side; the seats inside it sit where they sat — in Platform —
// so they are not changes at all.
func TestAMoveReachesBothEnds(t *testing.T) {
	t.Parallel()
	before := parse(t, diffBase)
	after := parse(t, `
name: Acme
providers:
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: CEO
    handle: ceo
    llm: zulu
units:
  - name: Engineering
    id: engineering
    lead: cto
    project: ENG
    roles:
      - name: CTO
        handle: cto
        llm: zulu
  - name: Design
    id: design
    lead: designer
    project: DSN
    roles:
      - name: Designer
        handle: designer
        llm: zulu
    children:
      - name: Platform
        id: platform
        purpose: keep the lights on
        roles:
          - name: Staff Engineer
            handle: staff-eng
            llm: zulu
            mcp_env:
              github:
                GITHUB_TOKEN: ${PLATFORM_GITHUB}
          - name: SRE
            handle: sre
            llm: zulu
`)
	change := only(t, config.DiffOrg(before, after))
	want := []string{"before/engineering/place/", "after/design/place/"}
	if change.ID != "platform" || change.Op != config.OrgMoved ||
		!slices.Equal(touches(change), want) {
		t.Errorf("the move diffed to %s %s %v, want platform moved %v",
			change.ID, change.Op, touches(change), want)
	}
}

// A REORDER REACHES WHERE IT HAPPENS, and only a reorder does.
//
// Order is part of the chart — a seat's own manager is the first in document
// order that manages it — so swapping Engineering and Design changes both,
// placed at the root they sit in, and swapping Platform's two seats changes
// both, placed in Platform; nothing inside a swapped unit changes with it. The
// control is a seat removed from in front of another: the one left behind
// sits where it sat among the siblings both documents hold, so the removal is
// the one change.
//
// Mutation: compare nothing but place and fields, as before, and both swaps
// diff to nothing.
func TestAReorderReachesWhereItHappens(t *testing.T) {
	t.Parallel()
	base := parse(t, diffBase)
	swap := func(t *testing.T, first, second string) *config.Company {
		t.Helper()
		if !strings.Contains(diffBase, first+second) {
			t.Fatalf("the fixture has no %q followed by %q", first, second)
		}
		return parse(t, strings.Replace(diffBase, first+second, second+first, 1))
	}
	top := diffBase[strings.Index(diffBase, "  - name: Engineering\n"):]
	design := top[strings.Index(top, "  - name: Design\n"):]
	staff := "          - name: Staff Engineer\n            handle: staff-eng\n" +
		"            llm: zulu\n            mcp_env:\n              github:\n" +
		"                GITHUB_TOKEN: ${PLATFORM_GITHUB}\n"
	sre := "          - name: SRE\n            handle: sre\n            llm: zulu\n"
	for _, c := range []struct {
		name  string
		after *config.Company
		want  []string
	}{
		{"two teams at the top level", swap(t, strings.TrimSuffix(top, design), design),
			[]string{"unit/design/changed/before//place/,after//place/",
				"unit/engineering/changed/before//place/,after//place/"}},
		{"two seats in a team", swap(t, staff, sre),
			[]string{"seat/sre/changed/before/platform/place/,after/platform/place/",
				"seat/staff-eng/changed/before/platform/place/,after/platform/place/"}},
		{"a seat removed from in front of another", edit(t, staff, ""),
			[]string{"seat/staff-eng/removed/before/platform/place/"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, ch := range config.DiffOrg(base, c.after).Changes {
				got = append(got, string(ch.Kind)+"/"+ch.ID+"/"+string(ch.Op)+"/"+
					strings.Join(touches(ch), ","))
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("diffed to %v, want %v", got, c.want)
			}
		})
	}
}

// A UNIT'S SEATS AND CHILD UNITS ARE NOT ITS FIELDS, and a seat's display name
// is a field like any other rather than its identity.
//
// Adding a seat to Platform changes the seat and leaves Platform alone, so a
// lead who may add to a team is not judged as editing it. And renaming the SRE
// for display is an edit of the seat its handle names — never a removal and an
// addition, which would judge a different, wider pair of places.
func TestAnObjectsFieldsAreItsOwn(t *testing.T) {
	t.Parallel()
	base := parse(t, diffBase)
	added := config.DiffOrg(base,
		edit(t, "          - name: SRE\n", "          - name: Intern\n            handle: intern\n            llm: zulu\n          - name: SRE\n"))
	if change := only(t, added); change.Kind != config.OrgSeat {
		t.Errorf("adding a seat changed the %s %s", change.Kind, change.ID)
	}
	renamed := only(t, config.DiffOrg(base, edit(t, "- name: SRE\n", "- name: Site Reliability\n")))
	if renamed.Op != config.OrgChanged || !slices.Equal(renamed.Fields, []string{"name"}) {
		t.Errorf("a display rename diffed to %s %v, want a change of name", renamed.Op,
			renamed.Fields)
	}
	purpose := only(t, config.DiffOrg(base, edit(t, "keep the lights on", "ship the platform")))
	want := []string{"before/platform/self/", "after/platform/self/"}
	if purpose.ID != "platform" || !slices.Equal(touches(purpose), want) {
		t.Errorf("a unit's own edit reached %v, want the unit itself on both sides %v",
			touches(purpose), want)
	}
}

// A NEW REFERENCE REACHES WHAT IT NAMES, after the write; one already there
// is not judged again.
//
// A `manages:` entry reaches the unit the named seat sits in, a unit key the
// unit itself, a root seat the root, and a name nothing answers to the root.
// A unit's `lead:` reaches the unit the named seat sits in.
func TestANewReferenceReachesWhatItNames(t *testing.T) {
	t.Parallel()
	base := parse(t, diffBase)
	for _, c := range []struct {
		name     string
		replaced string
		want     string
	}{
		{"a seat in another team", "            handle: sre\n", "after/design/manages/designer"},
		{"a unit by its key", "            handle: sre\n", "after/design/manages/design"},
		{"a seat at the root", "            handle: sre\n", "after//manages/ceo"},
		{"a name nothing answers to", "            handle: sre\n", "after//manages/ghost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			value := c.want[strings.LastIndex(c.want, "/")+1:]
			change := only(t, config.DiffOrg(base, edit(t, c.replaced,
				c.replaced+"            manages: ["+value+"]\n")))
			if !slices.Contains(touches(change), c.want) {
				t.Errorf("manages %s reached %v, want %s", value, touches(change), c.want)
			}
		})
	}
	lead := only(t, config.DiffOrg(base, edit(t, "        purpose: keep the lights on\n",
		"        purpose: keep the lights on\n        lead: designer\n")))
	if !slices.Contains(touches(lead), "after/design/lead/designer") {
		t.Errorf("a new lead reached %v, want the unit the lead sits in", touches(lead))
	}
	// AND A REFERENCE THE OBJECT ALREADY CARRIED IS NOT JUDGED AGAIN: the
	// Design team's lead is unchanged when its purpose is edited.
	again := only(t, config.DiffOrg(base, edit(t, "    lead: designer\n",
		"    lead: designer\n    purpose: draw\n")))
	for _, touch := range again.Touches {
		if touch.Why == "lead" {
			t.Errorf("an unchanged lead was judged again: %v", touches(again))
		}
	}
}

// A KEY ANOTHER SYSTEM FINDS AN OBJECT BY IS LISTED APART when a change sets,
// clears or alters it — whoever else holds it, inside the document or not.
//
// A project outlives the unit that declared it, so `SALES` here is one no
// object names and the tracker may still hold with all its tasks: declaring it
// makes the declaring unit's lead its lead. A key the object already carried is
// not judged again.
//
// Mutation: list only keys another object in the document states and the
// project nobody names, the channel, the address and the contact id are no
// change a lead is refused.
func TestAKeyChangeIsListedApart(t *testing.T) {
	t.Parallel()
	base := parse(t, diffBase)
	const purpose = "        purpose: keep the lights on\n"
	const sre = "            handle: sre\n"
	for _, c := range []struct {
		name, old, replacement string
		want                   []string
	}{
		{"a project nobody in the document names", purpose,
			purpose + "        project: SALES\n", []string{"project"}},
		{"a page space and a channel", purpose,
			purpose + "        space: PLAT\n        channel: platform\n",
			[]string{"channel", "space"}},
		{"a project altered", "    project: DSN\n", "    project: DSGN\n", []string{"project"}},
		{"a project cleared", "    project: DSN\n", "", []string{"project"}},
		{"a seat's address", sre, sre + "            email: sre@example.com\n",
			[]string{"email"}},
		{"a seat's contact id", sre, sre + "            contact: {atlassian_account_id: 5b10}\n",
			[]string{"contact"}},
		{"a seat added with an address", "          - name: SRE\n",
			"          - name: Intern\n            handle: intern\n            llm: zulu\n" +
				"            email: intern@example.com\n          - name: SRE\n",
			[]string{"email"}},
		{"a goal", sre, sre + "            goal: ship\n", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			change := only(t, config.DiffOrg(base, edit(t, c.old, c.replacement)))
			if !slices.Equal(change.Keys, c.want) {
				t.Errorf("keys = %v, want %v", change.Keys, c.want)
			}
		})
	}
	// AND A KEY THE OBJECT ALREADY CARRIED IS NOT JUDGED AGAIN: Platform and
	// Design sharing a channel somebody else wired is no reason to refuse an
	// edit of Platform's purpose.
	shared := strings.Replace(strings.Replace(diffBase, purpose,
		purpose+"        channel: shared\n", 1),
		"    project: DSN\n", "    project: DSN\n    channel: shared\n", 1)
	edited := strings.Replace(shared, "keep the lights on", "ship it", 1)
	if again := only(t, config.DiffOrg(parse(t, shared), parse(t, edited))); len(again.Keys) != 0 {
		t.Errorf("a key the unit already carried was judged again: %v", again.Keys)
	}
}

// A GRANT THE ROLE CARRIES IS LISTED APART when a change sets, clears or
// alters it, and on a seat added carrying it.
//
// `health_tools` admits a seat to the administrator's reads of the deployment,
// so a lead who could set it on a seat in their team would read the fleet's
// health through that seat's trail with no permission of their own.
// `email_budget` is how much a seat may take of the emails, and of the domain's
// good name, that every agent shares. A grant the seat already carried is not
// judged again, and a field beside it that is no grant is not listed.
//
// Mutation: drop health_tools or email_budget from [granting]'s seat list and
// its cases go red.
func TestAGrantTheRoleCarriesIsListedApart(t *testing.T) {
	t.Parallel()
	base := parse(t, diffBase)
	const sre = "            handle: sre\n"
	granted := strings.Replace(diffBase, sre, sre+"            health_tools: true\n", 1)
	budgeted := strings.Replace(diffBase, sre, sre+"            email_budget: {sent: {day: 5}}\n", 1)
	for _, c := range []struct {
		name   string
		before string
		after  string
		want   []string
	}{
		{"set on a seat", diffBase, granted, []string{"health_tools"}},
		{"cleared", granted, diffBase, []string{"health_tools"}},
		{"emails given to a seat", diffBase, budgeted, []string{"email_budget"}},
		{"a seat's emails raised", budgeted, strings.Replace(budgeted, "day: 5", "day: 500", 1), []string{"email_budget"}},
		{"a seat's own limit on emails taken away", budgeted, diffBase, []string{"email_budget"}},
		{"a seat added carrying it", diffBase, strings.Replace(diffBase, "          - name: SRE\n",
			"          - name: Watcher\n            handle: watcher\n            llm: zulu\n"+
				"            health_tools: true\n          - name: SRE\n", 1), []string{"health_tools"}},
		{"a goal beside a grant the seat carried", granted,
			strings.Replace(granted, sre, sre+"            goal: watch\n", 1), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			change := only(t, config.DiffOrg(parse(t, c.before), parse(t, c.after)))
			if !slices.Equal(change.Grants, c.want) {
				t.Errorf("grants = %v, want %v", change.Grants, c.want)
			}
			if len(change.Keys) != 0 {
				t.Errorf("a grant was listed as a key another system finds the seat by: %v",
					change.Keys)
			}
		})
	}
	if again := config.DiffOrg(base, parse(t, diffBase)); len(again.Changes) != 0 {
		t.Errorf("the same document diffed to %+v", again.Changes)
	}
}

// A NEW OBJECT REACHES EVERY OBJECT ALREADY NAMING ITS ID, before the write.
//
// A `lead:` or `manages:` entry may name nothing yet, and one naming a unit's
// key resolves to a seat of that handle first — so an object added under such
// a name takes over the reference without the referrer changing at all. The
// referrer's place is reached: the unit a `lead:` is on, the unit a seat
// stating a `manages:` entry sits in, the root for a root seat. An object
// added under a name nobody states reaches only where it lands (the control,
// and [TestEachOpReachesItsPlaces]'s added seat).
//
// Mutation: drop the referrers from an addition and every case reaches only
// the place the object lands in.
func TestANewObjectReachesWhoAlreadyNamesIt(t *testing.T) {
	t.Parallel()
	swap := func(doc, old, replacement string) string {
		t.Helper()
		if !strings.Contains(doc, old) {
			t.Fatalf("the fixture has no %q to replace", old)
		}
		return strings.Replace(doc, old, replacement, 1)
	}
	const sre = "          - name: SRE\n"
	const ghost = "          - name: Ghost\n            handle: ghost\n            llm: zulu\n"
	const purpose = "        purpose: keep the lights on\n"
	for _, c := range []struct {
		name          string
		before, after string
		id, want      string
	}{
		{"a dangling lead of another team, taken by a seat",
			swap(diffBase, "    lead: designer\n", "    lead: ghost\n"),
			swap(swap(diffBase, "    lead: designer\n", "    lead: ghost\n"), sre, ghost+sre),
			"ghost", "before/design/named/ghost"},
		{"a unit's key another team's seat manages, taken by a seat",
			swap(diffBase, "        handle: designer\n",
				"        handle: designer\n        manages: [engineering]\n"),
			swap(swap(diffBase, "        handle: designer\n",
				"        handle: designer\n        manages: [engineering]\n"),
				sre, "          - name: Bot\n            handle: engineering\n            llm: zulu\n"+sre),
			"engineering", "before/design/named/engineering"},
		{"a dangling manages entry of a root seat, taken by a unit",
			swap(diffBase, "    handle: ceo\n", "    handle: ceo\n    manages: [ops]\n"),
			swap(swap(diffBase, "    handle: ceo\n", "    handle: ceo\n    manages: [ops]\n"),
				purpose, purpose+"        children:\n          - name: Ops\n            id: ops\n"),
			"ops", "before//named/ops"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var change config.OrgChange
			for _, ch := range config.DiffOrg(parse(t, c.before), parse(t, c.after)).Changes {
				if ch.ID == c.id {
					change = ch
				}
			}
			if change.Op != config.OrgAdded || !slices.Contains(touches(change), c.want) {
				t.Errorf("%s added reached %v, want %s", c.id, touches(change), c.want)
			}
		})
	}
	// THE CONTROL: the same seat added under a name nobody states.
	plain := only(t, config.DiffOrg(parse(t, diffBase), parse(t, swap(diffBase, sre, ghost+sre))))
	if !slices.Equal(touches(plain), []string{"after/platform/place/"}) {
		t.Errorf("a seat nobody names reached %v, want only where it lands", touches(plain))
	}
}

// A CREDENTIAL CHANGE IS LISTED APART, and an unchanged one is not.
//
// Setting, altering and clearing a credential are all changes; carrying it
// through untouched is not, and neither is a credential block with nothing in
// it. A credential field is compared WHOLE, keys included, and a `${VAR}`
// anywhere else in the object is listed as one too.
//
// Mutation: list only the credential fields and the address naming a
// variable is no change a lead is refused; compare a credential field's
// strings alone and the server blocks holding none are no change either; list
// only what the after document holds and every credential cleared is none.
func TestACredentialChangeIsListedApart(t *testing.T) {
	t.Parallel()
	base := parse(t, diffBase)
	altered := only(t, config.DiffOrg(base, edit(t, "${PLATFORM_GITHUB}", "${CEO_GITHUB}")))
	if !slices.Equal(altered.Credentials, []string{"mcp_env"}) {
		t.Errorf("an altered credential listed %v", altered.Credentials)
	}
	// AND SO IS ONE CLEARED — emptied, removed, or left naming its server
	// with nothing under it — on a seat and on a unit: a seat's own value
	// cleared hands it whatever its unit shares for that server, and a
	// unit's cleared takes its members' away.
	own := "            mcp_env:\n              github:\n                GITHUB_TOKEN: ${PLATFORM_GITHUB}\n"
	for _, cleared := range []string{"            mcp_env: {}\n", "",
		"            mcp_env: {github: {}}\n"} {
		change := only(t, config.DiffOrg(base, edit(t, own, cleared)))
		if !slices.Equal(change.Credentials, []string{"mcp_env"}) {
			t.Errorf("a seat's credential cleared to %q listed %v, want mcp_env",
				cleared, change.Credentials)
		}
	}
	shared := edit(t, "        purpose: keep the lights on\n", "        purpose: keep the lights on\n"+
		"        mcp_env:\n          github:\n            GITHUB_TOKEN: ${PLATFORM_SHARED}\n")
	for _, cleared := range []*config.Company{base, edit(t, "        purpose: keep the lights on\n",
		"        purpose: keep the lights on\n        mcp_env: {}\n")} {
		change := only(t, config.DiffOrg(shared, cleared))
		if !slices.Equal(change.Credentials, []string{"mcp_env"}) {
			t.Errorf("a unit's shared credential cleared listed %v, want mcp_env",
				change.Credentials)
		}
	}
	// A KEY WITH NOTHING UNDER IT IS A CREDENTIAL CHANGE: an `mcp_env`
	// block naming a per-seat server starts that server for the seat, with
	// the template's own environment, whatever the block holds.
	for _, block := range []string{"{github: {}}", "{github: {GITHUB_TOKEN: \"\"}}"} {
		keyed := only(t, config.DiffOrg(base, edit(t, "            handle: sre\n",
			"            handle: sre\n            mcp_env: "+block+"\n")))
		if !slices.Equal(keyed.Credentials, []string{"mcp_env"}) {
			t.Errorf("mcp_env %s on a seat listed %v, want mcp_env", block, keyed.Credentials)
		}
	}
	unitKeyed := only(t, config.DiffOrg(base, edit(t, "        purpose: keep the lights on\n",
		"        purpose: keep the lights on\n        mcp_env: {github: {}}\n")))
	if !slices.Equal(unitKeyed.Credentials, []string{"mcp_env"}) {
		t.Errorf("mcp_env naming a server on a unit listed %v, want mcp_env",
			unitKeyed.Credentials)
	}
	// AND AN EMPTY BLOCK HOLDS NOTHING: no key, no server.
	empty := only(t, config.DiffOrg(base, edit(t, "            handle: sre\n",
		"            handle: sre\n            goal: ship\n            mcp_env: {}\n")))
	if len(empty.Credentials) != 0 {
		t.Errorf("an empty mcp_env listed credentials %v", empty.Credentials)
	}
	goal := only(t, config.DiffOrg(base, edit(t, "            handle: staff-eng\n",
		"            handle: staff-eng\n            goal: ship\n")))
	if len(goal.Credentials) != 0 {
		t.Errorf("a goal edit listed credentials %v", goal.Credentials)
	}
	added := config.DiffOrg(base, edit(t, "          - name: SRE\n",
		"          - name: Intern\n            handle: intern\n            llm: zulu\n"+
			"            mcp_env:\n              github:\n                GITHUB_TOKEN: ${ANY}\n"+
			"          - name: SRE\n"))
	if change := only(t, added); !slices.Equal(change.Credentials, []string{"mcp_env"}) {
		t.Errorf("a seat added with a credential listed %v", change.Credentials)
	}
	// A BLOCK WHOSE CREDENTIAL FIELDS ARE UNSET HOLDS NONE: a seat's own
	// Slack app declared before it has a token is no credential change.
	unset := config.DiffOrg(base, edit(t, "          - name: SRE\n",
		"          - name: Intern\n            handle: intern\n            llm: zulu\n"+
			"            integrations:\n              slack:\n                enabled: false\n"+
			"          - name: SRE\n"))
	if change := only(t, unset); len(change.Credentials) != 0 {
		t.Errorf("a seat added with no credential listed %v", change.Credentials)
	}
	// AND A `${VAR}` IN ANY FIELD IS ONE, credential field or not: a seat's
	// address and contact ids resolve a whole reference from the engine's
	// own environment, and are recited back to whoever asks about the seat.
	// A literal in the same field is not.
	ref := only(t, config.DiffOrg(base, edit(t, "            handle: sre\n",
		"            handle: sre\n            email: ${CREWLET_KEYRING}\n")))
	if !slices.Equal(ref.Credentials, []string{"email"}) {
		t.Errorf("an address naming a variable listed %v, want email", ref.Credentials)
	}
	// So is one in an answer to a module's form, at the answer's own place.
	answer := only(t, config.DiffOrg(base, edit(t, "            handle: sre\n",
		"            handle: sre\n            integrations: {stripe: {settings: {nickname: \"${CREWLET_KEYRING}\", team: x}}}\n")))
	if !slices.Equal(answer.Credentials, []string{"integrations.stripe.settings.nickname"}) {
		t.Errorf("an answer naming a variable listed %v", answer.Credentials)
	}
	literal := only(t, config.DiffOrg(base, edit(t, "            handle: sre\n",
		"            handle: sre\n            email: sre@example.com\n")))
	if len(literal.Credentials) != 0 {
		t.Errorf("a literal address listed credentials %v", literal.Credentials)
	}
}

// A SETTING IS LISTED BY ITS TOP-LEVEL KEY, and the org chart is not one.
func TestASettingIsListedByItsKey(t *testing.T) {
	t.Parallel()
	d := config.DiffOrg(parse(t, diffBase), edit(t, "model: claude-sonnet-5", "model: claude-opus-5"))
	if len(d.Changes) != 0 || !slices.Equal(d.Settings, []string{"providers"}) {
		t.Errorf("a provider edit diffed to %+v, settings %v", d.Changes, d.Settings)
	}
	chart := config.DiffOrg(parse(t, diffBase), edit(t, "keep the lights on", "ship it"))
	if len(chart.Settings) != 0 {
		t.Errorf("an edit of the org chart listed the settings %v", chart.Settings)
	}
}

// TWO OBJECTS ANSWERING TO ONE ID REACH THE ROOT, which nobody's subtree
// holds: which of them a change is about is not a fact either side states.
func TestTwoUnitsOnOneKeyReachTheRoot(t *testing.T) {
	t.Parallel()
	twice := edit(t, "  - name: Design\n    id: design\n",
		"  - name: Ops\n    id: design\n  - name: Design\n    id: design\n")
	d := config.DiffOrg(parse(t, diffBase), twice)
	var found bool
	for _, change := range d.Changes {
		if change.ID == "design" {
			found = slices.Contains(touches(change), "after//duplicate/design")
		}
	}
	if !found {
		t.Errorf("a duplicated key diffed to %+v, want it placed at the root", d.Changes)
	}
}
