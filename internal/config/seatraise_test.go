package config

import (
	"iter"
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/secrets"
)

// raisesOf is what turning before into after raises, each as
// `<seat> <field> <kind>`, with ` new` for an agent before does not hold.
func raisesOf(before, after *Company) []string {
	var out []string
	for _, r := range DiffOrg(before, after).Raised {
		said := r.Seat + " " + r.Field() + " " + string(r.Kind)
		if r.New {
			said += " new"
		}
		out = append(out, said)
	}
	return out
}

// agent is a company of one agent, dev, with these integrations.
func agent(in RoleIntegrations) *Company {
	return &Company{Name: "Acme", Roles: []Role{{Name: "Dev", Handle: "dev", Integrations: in}}}
}

// yes and no are a block's `enabled`, on and off.
func yes() *bool { on := true; return &on }
func no() *bool  { on := false; return &on }

// engineBlocks is every block a seat holds at one of the engine's own
// integrations. A part in a connected module is of no field of its own:
// TestAModuleTurnedOnForAnAgentIsARaise holds it.
func engineBlocks() iter.Seq[reflect.StructField] {
	return func(yield func(reflect.StructField) bool) {
		for f := range reflect.TypeFor[RoleIntegrations]().Fields() {
			if !inlined(f) && !yield(f) {
				return
			}
		}
	}
}

// blockFields is every seat block's fields, by lane.
func blockFields(visit func(lane string, field reflect.StructField)) {
	for f := range engineBlocks() {
		for field := range f.Type.Elem().Fields() {
			visit(jsonName(f), field)
		}
	}
}

// EVERY LIST OF A SEAT'S BLOCK SAYS WHAT ITS ABSENCE REACHES, since emptying one
// that means everything widens and emptying one that means nothing narrows. A
// list added to a block without an answer fails here, and the two answers the
// document's own rules give (a lane whose agents must name an entry) agree.
func TestEveryListOfASeatBlockSaysWhatItsAbsenceReaches(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	blockFields(func(lane string, field reflect.StructField) {
		if kind := field.Type.Kind(); kind != reflect.Slice && kind != reflect.Map {
			return
		}
		list := lane + "." + jsonName(field)
		seen[list] = true
		says, stated := seatListAbsence[list]
		if !stated {
			t.Errorf("%s has no entry in seatListAbsence: say whether an empty one reaches nothing or everything", list)
			return
		}
		role := &Role{}
		f, _ := reflect.TypeFor[RoleIntegrations]().FieldByNameFunc(func(name string) bool {
			held, _ := reflect.TypeFor[RoleIntegrations]().FieldByName(name)
			return jsonName(held) == lane
		})
		reflect.ValueOf(&role.Integrations).Elem().FieldByIndex(f.Index).Set(reflect.New(f.Type.Elem()))
		if key, _ := role.SeatScope(lane); key == jsonName(field) && SeatScopeRequired(lane) != (says == reachesNothing) {
			t.Errorf("%s: SeatScopeRequired is %v, which its entry in seatListAbsence denies", list, SeatScopeRequired(lane))
		}
	})
	for list := range seatListAbsence {
		if !seen[list] {
			t.Errorf("seatListAbsence names %s, which no seat block holds", list)
		}
	}
	if len(seen) < 10 {
		t.Fatalf("found %d lists, so this sweep holds nothing", len(seen))
	}
}

// AN INTEGRATION ADDED TOMORROW IS COVERED THE DAY IT IS: every block a seat can
// hold is a lane, turning it on is a raise, and holding it off is none.
func TestTurningAnyIntegrationOnForAnAgentIsARaise(t *testing.T) {
	t.Parallel()
	var lanes []string
	for f := range engineBlocks() {
		lane := jsonName(f)
		lanes = append(lanes, lane)
		block := func(on *bool) *Company {
			c := agent(RoleIntegrations{})
			made := reflect.New(f.Type.Elem())
			made.Elem().FieldByName("Enabled").Set(reflect.ValueOf(on))
			reflect.ValueOf(&c.Roles[0].Integrations).Elem().FieldByIndex(f.Index).Set(made)
			return c
		}
		want := []string{"dev integrations." + lane + ".enabled on"}
		for name, before := range map[string]*Company{"no block": agent(RoleIntegrations{}), "off": block(no())} {
			if got := raisesOf(before, block(yes())); !slices.Equal(got, want) {
				t.Errorf("%s from %s to on: raised %v, want %v", lane, name, got, want)
			}
		}
		for name, after := range map[string]*Company{"no block": agent(RoleIntegrations{}), "off": block(no()), "on": block(yes())} {
			if got := raisesOf(block(yes()), after); got != nil {
				t.Errorf("%s from on to %s: raised %v, want nothing", lane, name, got)
			}
		}
	}
	slices.Sort(lanes)
	if known := slices.Sorted(slices.Values(SeatAccessLanes())); !slices.Equal(lanes, known) {
		t.Errorf("a seat holds blocks %v and SeatAccessLanes lists %v", lanes, known)
	}
}

// EVERY FIELD OF EVERY BLOCK IS JUDGED: said on an agent already on, where it
// was not said before, each is a raise, but a credential, which is refused as
// one, and the few that narrow what a silent block gives.
func TestSayingAnyFieldOfASeatBlockIsARaise(t *testing.T) {
	t.Parallel()
	narrows := []string{
		"github.repos", "gitlab.projects", "jira.projects", "confluence.spaces", // everything until listed
		"google_analytics.role", // operate, narrowed
	}
	judged := 0
	blockFields(func(lane string, field reflect.StructField) {
		name := jsonName(field)
		if name == "enabled" || secrets.Field(field) {
			return
		}
		block := func(say bool) *Company {
			c := agent(RoleIntegrations{})
			in := reflect.ValueOf(&c.Roles[0].Integrations).Elem()
			for i := range in.NumField() {
				if jsonName(in.Type().Field(i)) != lane {
					continue
				}
				in.Field(i).Set(reflect.New(in.Type().Field(i).Type.Elem()))
				b := in.Field(i).Elem()
				b.FieldByName("Enabled").Set(reflect.ValueOf(yes()))
				if lane == "google_analytics" {
					b.FieldByName("Level").SetString("operate")
				}
				if say {
					fillField(t, lane, b.FieldByIndex(field.Index), field)
				}
			}
			return c
		}
		got := raisesOf(block(false), block(true))
		if slices.Contains(narrows, lane+"."+name) {
			if got != nil {
				t.Errorf("%s.%s: raised %v, want nothing", lane, name, got)
			}
			return
		}
		judged++
		if len(got) != 1 {
			t.Errorf("%s.%s: raised %v, want it named once", lane, name, got)
		}
	})
	if judged < 30 {
		t.Fatalf("judged %d fields, so this sweep holds nothing", judged)
	}
}

// fillField gives a block's field a value that says something: a lane's highest
// level where it orders them.
func fillField(t *testing.T, lane string, v reflect.Value, field reflect.StructField) {
	t.Helper()
	switch v := v.Addr().Interface().(type) {
	case *string:
		*v = "x"
		if order := seatLevels(lane); jsonName(field) == "level" && order != nil {
			*v = order[len(order)-1]
		}
		if lane == "google_analytics" && jsonName(field) == "role" {
			*v = GoogleAnalyticsMarketer
		}
	case *bool:
		*v = true
	case *int:
		*v = GitLabRoleOwner
	case *int64:
		*v = 7
	case *[]string:
		*v = []string{"x"}
	case *[]SeatGrant:
		*v = []SeatGrant{{ID: "g1", Permission: "x"}}
	case *map[string]GitHubAccess:
		*v = map[string]GitHubAccess{GitHubPermIssues: GitHubRead}
	default:
		t.Fatalf("%s.%s is a %s this sweep cannot fill: teach it, and raisedField what the field gives",
			lane, jsonName(field), field.Type)
	}
}

// WHAT A LEAD KEEPS AND WHAT IS AN ADMINISTRATOR'S, lane by lane: a change that
// can be shown to give less is no raise, and any other is.
func TestAnAgentsAccessIsRaisedWhereItGivesMore(t *testing.T) {
	t.Parallel()
	gitlab := func(on *bool, level int, projects ...string) RoleIntegrations {
		return RoleIntegrations{GitLab: &RoleGitLab{Enabled: on, AccessLevel: level, Projects: projects}}
	}
	github := func(permissions map[string]GitHubAccess, repos ...string) RoleIntegrations {
		return RoleIntegrations{GitHub: &RoleGitHub{Enabled: yes(), Permissions: permissions, Repos: repos}}
	}
	jira := func(role string, projects ...string) RoleIntegrations {
		return RoleIntegrations{Jira: &RoleJira{Enabled: yes(), ProjectRole: role, Projects: projects}}
	}
	confluence := func(role string, ops []string, spaces ...string) RoleIntegrations {
		return RoleIntegrations{Confluence: &RoleConfluence{Enabled: yes(), SpaceRole: role, Operations: ops, Spaces: spaces}}
	}
	datadog := func(on *bool, role string) RoleIntegrations {
		return RoleIntegrations{Datadog: &RoleDatadog{Enabled: on, Role: role}}
	}
	cloudflare := func(level string, grants ...SeatGrant) RoleIntegrations {
		return RoleIntegrations{Cloudflare: &RoleCloudflare{Enabled: yes(), Level: level, Grants: grants}}
	}
	ssh := func(level string, hosts ...string) RoleIntegrations {
		return RoleIntegrations{SSH: &RoleSSH{Enabled: yes(), Level: level, Hosts: hosts}}
	}
	analytics := func(level, role string) RoleIntegrations {
		return RoleIntegrations{GoogleAnalytics: &RoleGoogleAnalytics{Enabled: yes(), Level: level, Role: role,
			Properties: []string{"1"}}}
	}
	meta := func(whole bool, accounts ...string) RoleIntegrations {
		return RoleIntegrations{MetaAds: &RoleMetaAds{Enabled: yes(), BusinessResources: whole, AdAccounts: accounts}}
	}
	admob := func(accounts ...string) RoleIntegrations {
		return RoleIntegrations{AdMob: &RoleAdMob{Enabled: yes(), Accounts: accounts}}
	}
	dns := SeatGrant{ID: "g1", Permission: "DNS Write", Scope: []string{"a.example.com"}}
	wider := SeatGrant{ID: "g1", Permission: "DNS Write"}
	read, write := map[string]GitHubAccess{"contents": GitHubRead}, map[string]GitHubAccess{"contents": GitHubWrite}

	for _, tc := range []struct {
		name          string
		before, after RoleIntegrations
		want          string
	}{
		{"gitlab raised", gitlab(yes(), 20), gitlab(yes(), 30), "gitlab.access_level level"},
		{"gitlab lowered", gitlab(yes(), 30), gitlab(yes(), 20), ""},
		{"gitlab from reporter to planner", gitlab(yes(), 20), gitlab(yes(), 15), "gitlab.access_level level"},
		{"gitlab from developer to planner", gitlab(yes(), 30), gitlab(yes(), 15), ""},
		{"gitlab level cleared while on", gitlab(yes(), 20), gitlab(yes(), 0), "gitlab.access_level level"},
		{"gitlab to a custom role", gitlab(yes(), 50),
			RoleIntegrations{GitLab: &RoleGitLab{Enabled: yes(), MemberRoleID: 7}}, "gitlab.access_level level"},
		{"gitlab raised while off", gitlab(no(), 20), gitlab(no(), 30), "gitlab.access_level level"},
		{"gitlab turned off and raised", gitlab(yes(), 20), gitlab(no(), 30), "gitlab.access_level level"},
		{"gitlab cleared while off", gitlab(no(), 20, "a/b"), gitlab(no(), 0), ""},
		{"gitlab its projects emptied while off", gitlab(no(), 20, "a/b"), gitlab(no(), 20), "gitlab.projects scope"},
		{"gitlab turned off and its projects emptied", gitlab(yes(), 20, "a/b"), gitlab(no(), 20), "gitlab.projects scope"},
		{"gitlab turned off with nothing else said", gitlab(yes(), 20, "a/b"), gitlab(no(), 0), ""},
		{"gitlab removed", gitlab(yes(), 20), RoleIntegrations{}, ""},
		{"gitlab narrowed to projects", gitlab(yes(), 20), gitlab(yes(), 20, "a/b"), ""},
		{"gitlab a project taken out", gitlab(yes(), 20, "a/b", "a/c"), gitlab(yes(), 20, "a/b"), ""},
		{"gitlab projects reordered", gitlab(yes(), 20, "a/b", "a/c"), gitlab(yes(), 20, "a/c", "a/b"), ""},
		{"gitlab a project added", gitlab(yes(), 20, "a/b"), gitlab(yes(), 20, "a/b", "a/c"), "gitlab.projects scope"},
		{"gitlab the last project taken out", gitlab(yes(), 20, "a/b"), gitlab(yes(), 20), "gitlab.projects scope"},

		{"github write", github(read), github(write), "github.permissions permission"},
		{"github read", github(write), github(read), ""},
		{"github no permission", github(read), github(nil), ""},
		{"github the last repository taken out", github(read, "a/b"), github(read), "github.repos scope"},

		{"jira another role", jira("10001"), jira("10002"), "jira.project_role level"},
		{"jira no role", jira("10001", "OPS"), jira(""), ""},
		{"jira a role", jira(""), jira("10001"), "jira.project_role level"},
		{"jira a project respelled", jira("10001", "ops"), jira("10001", "OPS"), ""},
		{"jira every project", jira("10001", "OPS"), jira("10001"), "jira.projects scope"},

		{"confluence an operation taken out", confluence("", []string{"read:space", "create:page"}),
			confluence("", []string{"read:space"}), ""},
		{"confluence an operation added", confluence("", []string{"read:space"}),
			confluence("", []string{"read:space", "create:page"}), "confluence.operations level"},
		{"confluence neither", confluence("role", nil, "ENG"), confluence("", nil), ""},
		{"confluence another role", confluence("role", nil), confluence("other", nil), "confluence.space_role level"},

		{"datadog another role", datadog(yes(), "std"), datadog(yes(), "ro"), "datadog.role level"},
		{"datadog role cleared", datadog(yes(), "std"), datadog(yes(), ""), "datadog.role level"},
		{"datadog off", datadog(yes(), "std"), datadog(no(), "std"), ""},

		{"cloudflare raised", cloudflare("operate"), cloudflare("secure"), "cloudflare.level level"},
		{"cloudflare its default written out", cloudflare(""), cloudflare("read"), ""},
		{"cloudflare lowered to its default", cloudflare("operate"), cloudflare(""), ""},
		{"cloudflare an unknown level", cloudflare("read"), cloudflare("root"), "cloudflare.level level"},
		{"cloudflare a grant", cloudflare("read"), cloudflare("read", dns), "cloudflare.grants grant"},
		{"cloudflare a grant taken out", cloudflare("read", dns), cloudflare("read"), ""},
		{"cloudflare a grant widened", cloudflare("read", dns), cloudflare("read", wider), "cloudflare.grants grant"},

		{"ssh a server added", ssh("read", "a"), ssh("read", "a", "b"), "ssh.hosts scope"},
		{"ssh a server taken out", ssh("operate", "a", "b"), ssh("read", "a"), ""},

		{"analytics operate as marketer", analytics("operate", ""), analytics("operate", "marketer"), ""},
		{"analytics marketer to operate", analytics("operate", "marketer"), analytics("operate", ""),
			"google_analytics.role level"},
		{"analytics marketer to read", analytics("operate", "marketer"), analytics("read", ""), ""},
		{"analytics read to marketer", analytics("read", ""), analytics("operate", "marketer"),
			"google_analytics.level level"},

		{"meta what no ad account owns", meta(false, "act_1"), meta(true, "act_1"), "meta_ads.business_resources scope"},
		{"meta its ad accounts alone", meta(true, "act_1"), meta(false, "act_1"), ""},
		{"meta an ad account respelled", meta(false, "1"), meta(false, "act_1"), ""},
		{"admob an account added", admob("pub-1"), admob("pub-1", "pub-2"), "admob.accounts scope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var want []string
			if tc.want != "" {
				want = []string{"dev integrations." + tc.want}
			}
			if got := raisesOf(agent(tc.before), agent(tc.after)); !slices.Equal(got, want) {
				t.Errorf("raised %v, want %v", got, want)
			}
		})
	}
}

// AN AGENT THE DOCUMENT DID NOT HOLD IS RAISED BY ARRIVING WITH AN INTEGRATION
// ON, and by nothing it does not say: no block is off. One under another handle
// is such an agent, and so is a person's seat made an agent's; one moved with
// its settings as they were is not.
func TestAnAgentThatArrivesWithAnIntegrationOnIsARaise(t *testing.T) {
	t.Parallel()
	on := RoleIntegrations{GitLab: &RoleGitLab{Enabled: yes(), AccessLevel: GitLabRoleReporter}}
	off := RoleIntegrations{GitLab: &RoleGitLab{Enabled: no()}}
	dev := Role{Name: "Dev", Handle: "dev", Integrations: on}
	company := func(rooted []Role, teamed ...Role) *Company {
		return &Company{Name: "Acme", Roles: rooted, Units: []Unit{{Name: "Eng", ID: "eng", Roles: teamed}}}
	}
	renamed, person := dev, dev
	renamed.Handle, person.Kind = "developer", org.KindHuman
	for _, tc := range []struct {
		name          string
		before, after *Company
		want          []string
	}{
		{"added on", company(nil), company(nil, dev), []string{"dev integrations.gitlab.enabled on new"}},
		{"added with no block", company(nil), company(nil, Role{Name: "Dev", Handle: "dev"}), nil},
		{"added off", company(nil), company(nil, Role{Name: "Dev", Handle: "dev", Integrations: off}), nil},
		{"under another handle", company(nil, dev), company(nil, renamed),
			[]string{"developer integrations.gitlab.enabled on new"}},
		{"a person's seat made an agent's", company(nil, person), company(nil, dev),
			[]string{"dev integrations.gitlab.enabled on new"}},
		{"moved", company([]Role{dev}), company(nil, dev), nil},
		{"removed", company(nil, dev), company(nil), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := raisesOf(tc.before, tc.after); !slices.Equal(got, tc.want) {
				t.Errorf("raised %v, want %v", got, tc.want)
			}
		})
	}
}
