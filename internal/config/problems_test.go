package config_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// parsed decodes a document without validating it.
func parsed(t *testing.T, doc string) *config.Company {
	t.Helper()
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return cfg
}

// located is what a test asserts about one problem.
type located struct {
	path, kind, seat, unit string
}

func locatedOf(problems []config.Problem, messageHas string) []located {
	var out []located
	for _, p := range problems {
		if strings.Contains(p.Message, messageHas) {
			out = append(out, located{p.Path, p.Kind, p.Seat, p.Unit})
		}
	}
	return out
}

// EVERY RULE THE ORG MODEL CHECKS IS PLACED WHERE IT WAS WRITTEN, by the entity
// it is about rather than by its name. The mistakes a person makes while
// building a chart are exactly the ones that make names ambiguous, so each case
// here is one a name could not have located.
func TestAnOrgRuleIsLocatedWhereItWasWritten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		doc        string
		messageHas string
		want       []located
	}{
		{
			name: "a seat with no name, among others",
			doc: "name: Acme\nunits:\n  - name: Eng\n    roles:\n      - name: Lead\n" +
				"      - goal: ship\n",
			messageHas: "name must not be empty",
			want:       []located{{"units[0].roles[1].name", "missing", "", ""}},
		},
		{
			name:       "a unit with no name",
			doc:        "name: Acme\nunits:\n  - name: Eng\n    children:\n      - purpose: x\n",
			messageHas: "unit: name must not be empty",
			want:       []located{{"units[0].children[0].name", "missing", "", ""}},
		},
		{
			// Normalization moves a root seat into the unit its `unit:`
			// names; the problem stays where the seat was written.
			name: "a root seat placed by its unit reference",
			doc: "name: Acme\nroles:\n  - name: Dev\n    unit: Eng\n    kind: robot\n" +
				"units:\n  - name: Eng\n    roles:\n      - name: Lead\n",
			messageHas: "unknown seat kind",
			want:       []located{{"roles[0].kind", "unknown_value", "dev", ""}},
		},
		{
			// A name that slugifies to nothing derives no handle, so the
			// problem carries no seat and only its position locates it.
			name:       "a name that yields no handle",
			doc:        "name: Acme\nroles:\n  - name: Ops\n  - name: \"!!!\"\n",
			messageHas: "yields no handle",
			want:       []located{{"roles[1].name", "unknown_value", "", ""}},
		},
		{
			name: "a schedule's cron on a unit",
			doc: "name: Acme\nunits:\n  - name: Eng\n    roles:\n      - name: Dev\n" +
				"    schedules:\n      - {name: a, cron: \"0 9 * * *\", task: t}\n" +
				"      - {name: b, cron: \"0 9 * *\", task: t}\n",
			messageHas: "needs 5 fields",
			want:       []located{{"units[0].schedules[1].cron", "shape", "", "Eng"}},
		},
		{
			name: "a contact identity embedding a reference",
			doc: "name: Acme\nroles:\n  - name: Sarah\n    kind: human\n" +
				"    contact: {slack_user_id: \"U${SUFFIX}\"}\n",
			messageHas: "embeds a ${VAR}",
			want:       []located{{"roles[0].contact.slack_user_id", "unknown_value", "sarah", ""}},
		},
		{
			// ONE LINE, ONE PROBLEM PER SEAT, each at the name that seat
			// wrote: two seats of one name that declare no handle derive
			// one, and it is the HANDLE they collide on — a name alone is
			// prose and collides with nothing.
			// AT THE HANDLE, which is the seat's identity and the field
			// to change — here written in from a name both seats carry,
			// since neither declares one.
			name: "two seats of one name deriving one handle",
			doc: "name: Acme\nroles:\n  - name: Software Engineer\n" +
				"units:\n  - name: Eng\n    roles:\n      - name: Software Engineer\n",
			messageHas: "duplicate handle",
			want: []located{
				{"roles[0].handle", "conflict", "software-engineer", ""},
				{"units[0].roles[0].handle", "conflict", "software-engineer", ""},
			},
		},
		{
			// A written handle and one written in from a name collide the
			// same way, at the handle.
			name: "two seats on one handle",
			doc: "name: Acme\nroles:\n  - name: Dev\n" +
				"units:\n  - name: Eng\n    roles:\n      - name: Developer\n        handle: dev\n",
			messageHas: "duplicate handle",
			want: []located{
				{"roles[0].handle", "conflict", "dev", ""},
				{"units[0].roles[0].handle", "conflict", "dev", ""},
			},
		},
		{
			// AT THE ID, which is the unit's key and the field to change —
			// here minted from a name both units carry, since neither
			// declares one.
			name: "two units on one key",
			doc: "name: Acme\nunits:\n  - name: Eng\n    children:\n      - name: Platform\n" +
				"  - name: Product\n    children:\n      - name: Platform\n",
			messageHas: "duplicate unit key",
			want: []located{
				{"units[0].children[0].id", "conflict", "", "Platform"},
				{"units[1].children[0].id", "conflict", "", "Platform"},
			},
		},
		{
			// A rule the config layer checks inside a seat carries the seat
			// its path sits in.
			name: "a config rule inside a nested seat",
			doc: "name: Acme\nunits:\n  - name: Eng\n    roles:\n      - name: Dev\n" +
				"        integrations:\n          slack: {bot_token: \"xoxb-${REST}\"}\n",
			messageHas: "bot_token",
			want:       []located{{"units[0].roles[0].integrations.slack.bot_token", "shape", "dev", ""}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := parsed(t, tc.doc).Validate()
			problems := config.Problems(err)
			if got := locatedOf(problems, tc.messageHas); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("problems naming %q = %+v, want %+v\nall: %+v", tc.messageHas, got, tc.want, problems)
			}
			assertProblemsAreTheRefusal(t, err, problems)
		})
	}
}

// The seven rules that refuse a key on a human seat, by their messages: the org
// model's, over every field a running seat alone reads, and the config
// layer's six admission rules: over its code access tier and its own GitHub
// App, which nothing running reads off a human seat, over the health grant,
// which the chart answers for an agent only, over its avatar, which the org
// model carries no field for, over its email budget, since only an agent has an
// address, and over an integration account the engine manages for a seat, which
// a human seat does not hold.
const (
	agentOnlyOnHuman  = "agent-only field set on a human seat"
	codeAccessOnHuman = "a human seat has no code access tier"
	githubAppOnHuman  = "a human seat has no GitHub App"
	healthOnHuman     = "a human seat carries no health grant"
	avatarOnHuman     = "a human seat is drawn as the person it is"
	emailsOnHuman     = "a human seat has no email budget"

	seatAccessOnHumanSeat = "a human seat holds no account the engine manages"
)

// humanSeatRules is every rule that refuses a key on a human seat: the org
// model's, then the config layer's six.
var humanSeatRules = []string{agentOnlyOnHuman, codeAccessOnHuman, githubAppOnHuman,
	healthOnHuman, avatarOnHuman, emailsOnHuman, seatAccessOnHumanSeat}

// humanSeatKey is one key a seat is authored with, as a human seat would
// carry it.
type humanSeatKey struct {
	// key is the authored key, dotted under `integrations:`.
	key string
	// value is the key's value, in YAML flow style.
	value string
	// refusal is the message of the rule that refuses the key on a human
	// seat, or empty where a human seat keeps it.
	refusal string
}

// humanSeatKeys is EVERY key a seat is authored with — bar the name, kind and
// contact that every human seat writes — with the org model's refusals in the
// order its message lists them.
var humanSeatKeys = []humanSeatKey{
	{"availability", "CET business hours", ""},
	{"handle", "sarah", ""},
	{"email", "sarah@example.com", ""},
	{"unit", "Eng", ""},
	{"title", "Founder", ""},
	{"goal", "Keep the team unblocked", ""},
	{"backstory", "Twenty years in infrastructure", ""},
	{"responsibilities", "[Approvals]", ""},
	{"manages", "[Dev]", ""},
	{"llm", "main", agentOnlyOnHuman},
	{"llm_review", "main", agentOnlyOnHuman},
	{"llm_intake", "main", agentOnlyOnHuman},
	{"sandbox", "{max_turns: 5}", agentOnlyOnHuman},
	{"token_budget", "{day: 5}", agentOnlyOnHuman},
	{"schedules", `[{name: digest, cron: "0 9 * * *", task: post}]`, agentOnlyOnHuman},
	{"placement", "{node: n1}", agentOnlyOnHuman},
	{"integrations.slack", `{bot_token: "${SARAH_SLACK_BOT}", signing_secret: "${SARAH_SLACK_SIGNING}"}`, agentOnlyOnHuman},
	{"project", "ENG", agentOnlyOnHuman},
	{"space", "DOCS", agentOnlyOnHuman},
	{"mcp_env", "{atlassian: {JIRA_USERNAME: sarah}}", agentOnlyOnHuman},
	{"mcp_limits", "{atlassian: {enabled: false}}", agentOnlyOnHuman},
	{"behavioral_guidelines", "[Reply fast]", agentOnlyOnHuman},
	{"code", "{access: review}", codeAccessOnHuman},
	{"integrations.github", "{enabled: false}", githubAppOnHuman},
	{"health_tools", "true", healthOnHuman},
	{"integrations.datadog", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.gitlab", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.jira", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.confluence", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.cloudflare", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.expo", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.digitalocean", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.scaleway", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.aws", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.google_cloud", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.ssh", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.meta_ads", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.google_analytics", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.admob", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.adsense", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.app_store_connect", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.apple_ads", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.google_ads", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.search_console", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations.google_play", "{enabled: false}", seatAccessOnHumanSeat},
	{"integrations." + anyModule, "{enabled: false}", seatAccessOnHumanSeat},
	{"avatar", "{character: hexlet, color: cyan}", avatarOnHuman},
	{"email_budget", "{sent: {day: 5}}", emailsOnHuman},
}

// humanSeatWith is a company whose first seat is a human one carrying keys,
// beside a unit and an agent seat for its references to name.
func humanSeatWith(keys ...humanSeatKey) string {
	return seatWith("    kind: human\n    contact: {slack_user_id: U0SARAH}\n", keys...)
}

// seatWith is a company whose first seat, Sarah, is written with head and then
// keys, beside a unit and an agent seat for its references to name.
func seatWith(head string, keys ...humanSeatKey) string {
	var b, integrations strings.Builder
	b.WriteString("name: Acme\nunits:\n  - name: Eng\nroles:\n  - name: Sarah\n" + head)
	for _, k := range keys {
		if sub, ok := strings.CutPrefix(k.key, "integrations."); ok {
			if integrations.Len() > 0 {
				integrations.WriteString(", ")
			}
			integrations.WriteString(sub + ": " + k.value)
			continue
		}
		b.WriteString("    " + k.key + ": " + k.value + "\n")
	}
	if integrations.Len() > 0 {
		b.WriteString("    integrations: {" + integrations.String() + "}\n")
	}
	b.WriteString("  - name: Dev\n")
	return b.String()
}

// A HUMAN SEAT'S AGENT-ONLY KEYS ARE REFUSED WHERE THEY WERE WRITTEN, each named
// as the operator wrote it, and EVERY KEY A SEAT IS AUTHORED WITH IS ACCOUNTED
// FOR. The org model labels each field it refuses and this layer extends the
// seat's path with the label, so a label that is not the authored key pins the
// refusal to a line the document does not have — `integrations.jira` for a
// seat's top-level `project`, which also reads as the company's Jira block. And
// a seat key nobody classified is how an agent-only one went unrefused:
// `placement` validated on a human seat, a constraint on a claim that never
// happens.
func TestEveryAgentOnlyKeyIsRefusedOnAHumanSeatWhereItWasWritten(t *testing.T) {
	t.Parallel()

	t.Run("every seat key is classified", func(t *testing.T) {
		t.Parallel()
		classified := []string{"name", "kind", "contact"}
		for _, k := range humanSeatKeys {
			classified = append(classified, k.key)
		}
		var authored []string
		for _, f := range authoredSeatFields(t) {
			authored = append(authored, f.key)
		}
		slices.Sort(classified)
		slices.Sort(authored)
		if !slices.Equal(classified, authored) {
			t.Errorf("classified seat keys %v, want the authored ones %v: say whether a "+
				"human seat keeps each, and which rule refuses it if not", classified, authored)
		}
	})

	for _, k := range humanSeatKeys {
		t.Run(k.key, func(t *testing.T) {
			t.Parallel()
			problems := config.Problems(parsed(t, humanSeatWith(k)).Validate())
			var got []located
			for _, rule := range humanSeatRules {
				got = append(got, locatedOf(problems, rule)...)
			}
			var want []located
			if k.refusal != "" {
				want = []located{{"roles[0]." + k.key, "conflict", "sarah", ""}}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("human-seat refusals = %+v, want %+v\nall: %+v", got, want, problems)
			}
			for _, p := range problems {
				if strings.Contains(p.Message, agentOnlyOnHuman) && !strings.HasSuffix(p.Message, ": "+k.key) {
					t.Errorf("refusal does not name exactly %q: %s", k.key, p.Message)
				}
			}
		})
	}

	// ONE MESSAGE NAMES THEM ALL, at the seat, in the table's order — so the
	// org model refuses exactly the keys the table says it does, and nothing
	// the table says a human seat keeps.
	t.Run("every key at once", func(t *testing.T) {
		t.Parallel()
		problems := config.Problems(parsed(t, humanSeatWith(humanSeatKeys...)).Validate())
		var refused []string
		for _, k := range humanSeatKeys {
			if k.refusal == agentOnlyOnHuman {
				refused = append(refused, k.key)
			}
		}
		want := []located{{"roles[0]", "conflict", "sarah", ""}}
		if got := locatedOf(problems, agentOnlyOnHuman); !reflect.DeepEqual(got, want) {
			t.Fatalf("agent-only refusals = %+v, want %+v\nall: %+v", got, want, problems)
		}
		for _, p := range problems {
			if strings.Contains(p.Message, agentOnlyOnHuman) && !strings.HasSuffix(p.Message, ": "+strings.Join(refused, ", ")) {
				t.Errorf("refusal lists other keys than %v: %s", refused, p.Message)
			}
		}
		want = []located{{"roles[0].code", "conflict", "sarah", ""}}
		if got := locatedOf(problems, codeAccessOnHuman); !reflect.DeepEqual(got, want) {
			t.Errorf("code access refusals = %+v, want %+v", got, want)
		}
		want = []located{{"roles[0].integrations.github", "conflict", "sarah", ""}}
		if got := locatedOf(problems, githubAppOnHuman); !reflect.DeepEqual(got, want) {
			t.Errorf("GitHub App refusals = %+v, want %+v", got, want)
		}
		want = []located{{"roles[0].health_tools", "conflict", "sarah", ""}}
		if got := locatedOf(problems, healthOnHuman); !reflect.DeepEqual(got, want) {
			t.Errorf("health grant refusals = %+v, want %+v", got, want)
		}
		want = []located{{"roles[0].avatar", "conflict", "sarah", ""}}
		if got := locatedOf(problems, avatarOnHuman); !reflect.DeepEqual(got, want) {
			t.Errorf("avatar refusals = %+v, want %+v", got, want)
		}
	})
}

// seatField is one key a seat is authored with and the field that decodes it.
type seatField struct {
	key   string
	field reflect.StructField
}

// anyModule stands for the name of any module a company connected.
const anyModule = "stripe"

// authoredSeatFields is every key a seat is authored with, in config.Role's
// order, a seat's own integrations by their dotted key.
func authoredSeatFields(t *testing.T) []seatField {
	t.Helper()
	var out []seatField
	role := reflect.TypeFor[config.Role]()
	for i := range role.NumField() {
		field := role.Field(i)
		key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if key == "" || key == "-" {
			t.Fatalf("config.Role.%s has no yaml key to classify", field.Name)
		}
		if field.Type != reflect.TypeFor[config.RoleIntegrations]() {
			out = append(out, seatField{key, field})
			continue
		}
		for j := range field.Type.NumField() {
			sub := field.Type.Field(j)
			name, _, _ := strings.Cut(sub.Tag.Get("yaml"), ",")
			out = append(out, seatField{key + "." + cmp.Or(name, anyModule), sub})
		}
	}
	return out
}

// assertProblemsAreTheRefusal holds the contract between the text and the
// structure: every problem's message is a whole line of the refusal, its
// segments are its path, and no line of the refusal goes unaccounted for.
func assertProblemsAreTheRefusal(t *testing.T, err error, problems []config.Problem) {
	t.Helper()
	lines := strings.Split(err.Error(), "\n")
	covered := make(map[string]bool, len(lines))
	for _, p := range problems {
		found := false
		for _, line := range lines {
			if line == p.Message {
				found, covered[line] = true, true
			}
		}
		if !found {
			t.Errorf("problem message %q is not a line of the refusal:\n%v", p.Message, err)
		}
		if p.Segments.String() != p.Path {
			t.Errorf("segments %#v render %q, not the path %q", p.Segments, p.Segments.String(), p.Path)
		}
		if p.Path == "" && p.Segments != nil {
			t.Errorf("a problem with no path carries segments %#v", p.Segments)
		}
	}
	for _, line := range lines {
		if !covered[line] {
			t.Errorf("line %q of the refusal is no problem's message", line)
		}
	}
}

// A RULE ABOUT ONE SEAT OR UNIT RENDERS LED BY ITS PATH, like every rule the
// config layer reports, so a refusal's text says where as well as what. A
// seat with no name used to be reported twice, once by each layer; it is
// reported once, by the org model, at the name.
func TestAnOrgRuleIsReportedOnceLedByItsPath(t *testing.T) {
	t.Parallel()
	err := parsed(t, "name: Acme\nroles:\n  - goal: ship\n").Validate()
	if err == nil {
		t.Fatal("a seat with no name validated")
	}
	if got, want := err.Error(), "roles[0].name: role: name must not be empty"; got != want {
		t.Errorf("refusal = %q, want %q", got, want)
	}
}

// THE KINDS ARE A CLOSED SET WITH A FALLBACK, and the org model's rules land
// in it rather than in the fallback. An error nothing classifies has no place
// in the document and says `invalid`, never an empty kind.
func TestEveryProblemHasAKind(t *testing.T) {
	t.Parallel()
	got := config.Problems(errors.New("could not open company.yaml"))
	want := []config.Problem{{Kind: "invalid", Message: "could not open company.yaml"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Problems() = %+v, want %+v", got, want)
	}
	raw, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	// The wire form the dashboard and the CLI's consumers code against: a
	// document-level problem has a null segment list, and the optional
	// locators are omitted rather than empty.
	if want := `{"path":"","segments":null,"kind":"invalid","message":"could not open company.yaml"}`; string(raw) != want {
		t.Errorf("JSON = %s, want %s", raw, want)
	}
}

// EVERY ORG RULE HAS THE KIND THE CONTRACT NAMES. A consumer branches on the
// kind (a form marks a missing value differently from two things that cannot
// both hold), so a sentinel that fell out of the classification table would
// arrive as `invalid` with nothing else wrong: the message would still read
// right and every located-problem test would still pass. One document per
// sentinel, and the kind of the problem that rule produced.
func TestEveryOrgRuleHasTheKindTheContractNames(t *testing.T) {
	t.Parallel()
	human := "kind: human\n    contact: {slack_user_id: U0SARAH}\n"
	for _, tc := range []struct {
		rule, doc, kind string
	}{
		{"name must not be empty", "name: Acme\nroles:\n  - goal: ship\n", "missing"},
		{"unknown seat kind", "name: Acme\nroles:\n  - name: Dev\n    kind: robot\n", "unknown_value"},
		{"handle must match", "name: Acme\nroles:\n  - name: Dev\n    handle: Dev!\n", "unknown_value"},
		{"value embeds a ${VAR} reference",
			"name: Acme\nroles:\n  - name: Sarah\n    kind: human\n    contact: {slack_user_id: \"U${S}\"}\n",
			"unknown_value"},
		{"duplicate handle",
			"name: Acme\nroles:\n  - name: Dev\n  - name: Developer\n    handle: dev\n", "conflict"},
		// Two seats on one account carries ErrDuplicateIdentity ALONE — no
		// handle collided — so a missing table entry reports it as
		// `invalid`.
		{"duplicate contact identity",
			"name: Acme\nroles:\n  - name: Sarah\n    kind: human\n" +
				"    contact: {slack_user_id: U0F}\n  - name: Ada\n    kind: human\n" +
				"    contact: {slack_user_id: U0F}\n",
			"conflict"},
		// The id minted from `Platform` and the one `Product` wrote are
		// one key.
		{"duplicate unit key", "name: Acme\nunits:\n  - name: Platform\n  - name: Product\n    id: platform\n",
			"conflict"},
		{"agent-only field set on a human seat",
			"name: Acme\nroles:\n  - name: Sarah\n    " + human + "    token_budget: {day: 5}\n", "conflict"},
		{"human-only field set on an agent seat",
			"name: Acme\nroles:\n  - name: Dev\n    availability: mornings\n", "conflict"},
		{"schedule has no runner",
			"name: Acme\nunits:\n  - name: Design\n    roles:\n      - name: Sarah\n        " +
				strings.ReplaceAll(human, "\n    ", "\n        ") +
				"    schedules:\n      - {name: digest, cron: \"0 9 * * *\", task: post}\n",
			"conflict"},
		{"unit reference on a seat inside another unit",
			"name: Acme\nunits:\n  - name: Eng\n    roles:\n      - name: Dev\n        unit: Product\n" +
				"  - name: Product\n",
			"conflict"},
		{"invalid schedule",
			"name: Acme\nroles:\n  - name: Dev\n    schedules:\n      - {name: a, cron: \"x\", task: t}\n",
			"shape"},
		{"title must be one line",
			"name: Acme\nroles:\n  - name: Ada\n    title: \"Engineer\\nand on call\"\n", "shape"},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			t.Parallel()
			var kinds []string
			for _, p := range config.Problems(parsed(t, tc.doc).Validate()) {
				if strings.Contains(p.Message, tc.rule) {
					kinds = append(kinds, p.Kind)
				}
			}
			if len(kinds) == 0 {
				t.Fatalf("no problem reports %q for:\n%s", tc.rule, tc.doc)
			}
			for _, kind := range kinds {
				if kind != tc.kind {
					t.Errorf("%q is a %s problem, want %s", tc.rule, kind, tc.kind)
				}
			}
		})
	}
}

// A PARSER FAILURE'S MESSAGE IS THE WHOLE LINE, its line number included, and a
// document that does not parse at all names no place: an empty path with a
// null segment list, exactly as the wire contract states, rather than an empty
// array a consumer would read as the document root.
func TestAParserProblemCarriesItsLineAndNoSegmentsWhenUnplaced(t *testing.T) {
	t.Parallel()
	_, err := config.ParseCompanyDocument([]byte("name: Acme\n\nbackstroy: x\n"))
	problems := config.Problems(err)
	if len(problems) != 1 {
		t.Fatalf("problems = %+v, want one", problems)
	}
	if want := `backstroy: unknown field: "backstroy" isn't a setting. Check the spelling ` +
		`and the block it's under (line 3)`; problems[0].Message != want {
		t.Errorf("message = %q, want %q", problems[0].Message, want)
	}

	_, err = config.ParseCompanyDocument([]byte("name: Acme\nvision 2\npolicies: []\n"))
	problems = config.Problems(err)
	if len(problems) != 1 || problems[0].Path != "" {
		t.Fatalf("problems = %+v, want one with no path", problems)
	}
	raw, err := json.Marshal(problems[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"path":"","segments":null,`) {
		t.Errorf("an unplaced parser problem marshals as %s, want a null segment list", raw)
	}
}

// A REFERENCE THAT RESOLVES TO NOTHING IS LOCATED WHERE IT WAS WRITTEN: a lead
// at the unit's `lead`, a unit reference at the seat's `unit`, a manages entry
// at the index it was written at (normalization rewrites the list, so the
// normalized position is not it).
func TestReferenceWarningsAreLocatedWhereTheyWereWritten(t *testing.T) {
	t.Parallel()
	cfg := parsed(t, `
name: Acme
roles:
  - name: CEO
    manages: [eng, ghost]
  - name: Dev
    unit: nowhere
units:
  - name: Eng
    roles:
      - name: Lead
      - name: Engineer
    children:
      - name: Platform
        lead: phantom
`)
	type want struct {
		ref, path, seat, unit, from, to string
		segments                        config.Path
	}
	var got []want
	for _, w := range cfg.ReferenceWarnings() {
		if w.Kind != config.WarningDanglingReference || w.Message == "" {
			t.Errorf("warning %+v is not a dangling reference with a message", w)
		}
		got = append(got, want{w.Ref, w.Path, w.Seat, w.Unit, w.From, w.To, w.Segments})
	}
	expected := []want{
		{"unit", "roles[1].unit", "dev", "", "Dev", "nowhere", config.Path{"roles", 1, "unit"}},
		{"lead", "units[0].children[0].lead", "", "Platform", "Platform", "phantom",
			config.Path{"units", 0, "children", 0, "lead"}},
		{"manages", "roles[0].manages[1]", "ceo", "", "CEO", "ghost", config.Path{"roles", 0, "manages", 1}},
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("warnings =\n%+v\nwant\n%+v", got, expected)
	}
}

// A STORED REVISION'S ADMISSION VIOLATIONS ARE WARNINGS PLACED LIKE PROBLEMS.
//
// A reload or a revert re-activates a company under the runnable rules, and
// the answer still has to say which admission rules it breaks and where: the
// same places a write keeping them is refused at, one beside each entity a
// duplicate names, so a client draws a warning and a problem on the same node.
func TestAdmissionViolationsAreWarningsPlacedLikeTheirProblems(t *testing.T) {
	t.Parallel()
	cfg := parsed(t, `
name: Acme
units:
  - name: Platform
    roles:
      - name: Engineer
        handle: platform-engineer
  - name: Product
    children:
      - name: Platform
        roles:
          - name: Engineer
            handle: product-engineer
`)
	problems := config.Problems(cfg.ValidateAdmission())
	warnings := cfg.AdmissionWarnings()
	if len(problems) == 0 {
		t.Fatal("the fixture breaks no admission rule, so this proves nothing")
	}
	if len(warnings) != len(problems) {
		t.Fatalf("%d warnings for %d problems, want one per problem:\n%+v", len(warnings), len(problems), warnings)
	}
	for i, w := range warnings {
		p := problems[i]
		if w.Kind != config.WarningAdmission || w.Ref != "" || w.From != "" || w.To != "" {
			t.Errorf("warning %d = %+v, want an admission warning naming no reference", i, w)
		}
		if w.Path != p.Path || !reflect.DeepEqual(w.Segments, p.Segments) ||
			w.Seat != p.Seat || w.Unit != p.Unit || w.Message != p.Message {
			t.Errorf("warning %d = %+v, placed differently from its problem %+v", i, w, p)
		}
	}
	var paths []string
	for _, w := range warnings {
		paths = append(paths, w.Path)
	}
	// THE TWO UNITS, at the id each one's key is — minted from the shared
	// name — and NOT the two seats called Engineer: a name is prose.
	if want := []string{"units[0].id", "units[1].children[0].id"}; !reflect.DeepEqual(paths, want) {
		t.Errorf("admission warnings at %v, want exactly %v", paths, want)
	}

	// And Warnings is ONE list in a fixed order: the references, then
	// these, then the advisories. A caller that renders it top to bottom
	// reads what the document points at nothing before what it merely
	// leaves unsaid.
	want := append(cfg.ReferenceWarnings(), warnings...)
	want = append(want, cfg.AdvisoryWarnings()...)
	if all := cfg.Warnings(); !reflect.DeepEqual(all, want) {
		t.Errorf("Warnings = %+v,\nwant the references, then the admission warnings, then the advisories:\n%+v",
			all, want)
	}
}

// AN ADMITTED COMPANY CARRIES NO ADMISSION WARNING, so a write's answer holds
// its references alone.
func TestAnAdmittedCompanyHasNoAdmissionWarnings(t *testing.T) {
	t.Parallel()
	// A WELL-FORMED HANDLE THAT NAMES NOBODY, for the reason
	// TestDanglingReferencesAreReportedNotRejected states: a display name
	// in a reference is refused by its own admission rule, so a fixture
	// written that way would break this one's premise rather than test it.
	//
	// AND A REACHABLE PERSON'S SEAT, so the one warning counted is the
	// reference: a company with no human seat is advised that nobody can
	// join it. The agent holds health_tools for the same reason: a company
	// whose agents hear no alarm is advised so.
	cfg := parsed(t, "name: Acme\nroles:\n  - name: CEO\n    manages: [ghost]\n    health_tools: true\n"+
		"  - name: Founder\n    kind: human\n"+
		"    contact:\n      slack_user_id: U0FOUNDER\n")
	if err := cfg.ValidateAdmission(); err != nil {
		t.Fatalf("the fixture breaks an admission rule: %v", err)
	}
	if got := cfg.AdmissionWarnings(); len(got) != 0 {
		t.Errorf("admission warnings = %+v, want none", got)
	}
	if got := cfg.Warnings(); len(got) != 1 || got[0].Kind != config.WarningDanglingReference {
		t.Errorf("warnings = %+v, want the one dangling manages entry", got)
	}
}

// WITHOUT FAULTS AT THE PLACES A CALLER NAMES, EVERY OTHER FAULT STAYS.
//
// A write that knows why a masked credential could not be restored says so in
// its own words, and drops the validator's fault there rather than reporting
// one place twice. What it may not drop is anything else: a document with a
// masked key and a blank name is told about both. The validator places every
// fault it finds (a located error per fault), so the walk has to see through
// that as [config.Problems] does.
//
// Mutation: match only a bare fault, never a located one, and the masked key
// is reported twice; drop a whole join on its first match, and the blank name
// goes too.
func TestWithoutFaultsAtLeavesEveryOtherFault(t *testing.T) {
	t.Parallel()
	company := parsed(t, `
name: ""
providers:
  llm:
    zulu:
      model: claude-sonnet-5
      auth:
        token: "`+config.Redacted+`"
        credential_bundle: "${KEY}"
`)
	masked := company.UnresolvedMasks()
	if len(masked) != 1 {
		t.Fatalf("masks = %v, want the one key", masked)
	}
	invalid := company.Validate()
	pathsOf := func(err error) []string {
		var out []string
		for _, p := range config.Problems(err) {
			out = append(out, p.Path)
		}
		slices.Sort(out)
		return out
	}
	want := []string{"name", "providers.llm.zulu.auth.token"}
	if got := pathsOf(invalid); !slices.Equal(got, want) {
		t.Fatalf("the document's problems are at %v, want %v", got, want)
	}
	if got := pathsOf(config.WithoutFaultsAt(invalid, masked)); !slices.Equal(got,
		[]string{"name"}) {
		t.Errorf("without the masked key the problems are at %v, want the blank "+
			"name alone", got)
	}
	if got := pathsOf(config.WithoutFaultsAt(invalid, nil)); !slices.Equal(got, want) {
		t.Errorf("naming no place left the problems at %v, want %v", got, want)
	}
}
