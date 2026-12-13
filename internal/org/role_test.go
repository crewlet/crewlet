package org

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// human returns a minimal valid human seat, with mutators applied.
func human(mutate ...func(*Role)) *Role {
	r := &Role{
		Name:    "Sarah Chen",
		Kind:    KindHuman,
		Email:   "sarah@example.com",
		Contact: &HumanContact{SlackUserID: "U0HUMAN"},
	}
	for _, m := range mutate {
		m(r)
	}
	return r
}

// lookupFrom builds an EnvLookup over a fixed map, so identity resolution
// is exercised without touching the process environment — which is what
// keeps these tests parallel.
func lookupFrom(vars map[string]string) EnvLookup {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

func TestHandleDerivationAndOverride(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		role     Role
		want     string
		wantFail bool
	}{
		{name: "derived from the name", role: Role{Name: "Sarah Chen"}, want: "sarah-chen"},
		{name: "explicit wins", role: Role{Name: "Senior Backend Engineer", DeclaredHandle: "sbe"}, want: "sbe"},
		{name: "explicit digits and hyphens", role: Role{Name: "Sarah", DeclaredHandle: "sarah-2"}, want: "sarah-2"},
		{name: "underscores rejected", role: Role{Name: "Sarah", DeclaredHandle: "Sarah_Chen"}, want: "Sarah_Chen", wantFail: true},
		{name: "leading hyphen rejected", role: Role{Name: "Sarah", DeclaredHandle: "-sarah"}, want: "-sarah", wantFail: true},
		{
			// The seat would derive no agent id and own no inbox: in the
			// chart, unreachable from everywhere else.
			name: "a name that slugifies to nothing", role: Role{Name: "###"}, want: "", wantFail: true,
		},
		{
			// A LOGIN'S SHAPE IS NEVER A SEAT'S: a dot is a person's
			// login separator, and a name carrying one is resolved in
			// the identity directory rather than the chart.
			name: "a person's login shape rejected", role: Role{Name: "Jane",
				DeclaredHandle: "jane.doe"}, want: "jane.doe", wantFail: true,
		},
		{
			name: "a machine's login shape rejected", role: Role{Name: "CI",
				DeclaredHandle: "ci:release"}, want: "ci:release", wantFail: true,
		},
		{
			// THE WIDTH EVERY HANDLE SHARES, at the bound and one past it —
			// declared, and derived from a long name, which is the one way
			// a slug fails the grammar and used to reach the chart before
			// anything refused it.
			name: "a handle at the width bound", role: Role{Name: "Wide",
				DeclaredHandle: strings.Repeat("a", 64)},
			want: strings.Repeat("a", 64),
		},
		{
			name: "a declared handle past the width bound", role: Role{Name: "Wide",
				DeclaredHandle: strings.Repeat("a", 65)},
			want: strings.Repeat("a", 65), wantFail: true,
		},
		{
			name: "a name whose slug is past the width bound",
			role: Role{Name: strings.Repeat("Word ", 14)},
			want: strings.TrimSuffix(strings.Repeat("word-", 14), "-"), wantFail: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.role.Handle(); got != tc.want {
				t.Errorf("Handle() = %q, want %q", got, tc.want)
			}
			err := tc.role.Validate()
			if got := errors.Is(err, ErrInvalidHandle); got != tc.wantFail {
				t.Errorf("ErrInvalidHandle = %v, want %v (err: %v)", got, tc.wantFail, err)
			}
		})
	}
}

// TestMalformedHandleSuggestsAFix: the error has to be actionable, because
// the alternative is a seat that fails during engine start when external-id
// registration rejects the handle.
func TestMalformedHandleSuggestsAFix(t *testing.T) {
	t.Parallel()
	err := (&Role{Name: "Sarah", DeclaredHandle: "Sarah_Chen"}).Validate()
	if err == nil || !strings.Contains(err.Error(), `"sarah-chen"`) {
		t.Errorf("error does not suggest the slugified handle: %v", err)
	}
}

func TestSeatKindDefaultsToAgent(t *testing.T) {
	t.Parallel()
	r := &Role{Name: "Engineer"}
	if r.IsHuman() || !r.IsAgent() {
		t.Error("an unannotated seat is not an agent seat")
	}
	if err := r.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
	if err := (&Role{Name: "X", Kind: "robot"}).Validate(); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("Validate() = %v, want ErrUnknownKind", err)
	}
}

// TestHumanSeatRejectsEveryRuntimeField is the contract from
// docs/concepts/humans-in-the-org.md: a human seat is never spawned, so
// every field that only a running seat could use is dead config on one.
func TestHumanSeatRejectsEveryRuntimeField(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		set   func(*Role)
	}{
		{"llm", func(r *Role) { r.LLM = ProviderKeys{"gpt-4o"} }},
		{"llm_review", func(r *Role) { r.LLMReview = ProviderKeys{"gpt-4o"} }},
		{"llm_subagent", func(r *Role) { r.LLMSubagent = ProviderKeys{"gpt-4o"} }},
		{"llm_auxiliary", func(r *Role) { r.LLMAuxiliary = ProviderKeys{"gpt-4o"} }},
		{"llm_judge", func(r *Role) { r.LLMJudge = ProviderKeys{"gpt-4o"} }},
		{"llm_triage", func(r *Role) { r.LLMTriage = ProviderKeys{"gpt-4o"} }},
		{"sandbox", func(r *Role) { r.Sandbox = &RoleSandbox{Env: map[string]string{"GITHUB_TOKEN": "${T}"}} }},
		{"token_budget", func(r *Role) { r.TokenBudget = TokenCeilings{period.Day: 1000} }},
		{"learning_enabled", func(r *Role) { r.LearningEnabled = On() }},
		{"schedules", func(r *Role) {
			r.Schedules = []Schedule{{Name: "standup", Cron: "0 9 * * *", Task: "post"}}
		}},
		{"placement", func(r *Role) { r.Placement = placement.SeatPlacement{Node: "n1"} }},
		{"integrations.slack", func(r *Role) { r.Slack = SlackIdentity{BotToken: "xoxb-1"} }},
		{"project", func(r *Role) { r.Project = "ENG" }},
		{"space", func(r *Role) { r.Space = "ENG" }},
		{"mcp_env", func(r *Role) { r.MCPEnv = MCPEnv{"atlassian": {"JIRA_USERNAME": "s"}} }},
		{"behavioral_guidelines", func(r *Role) { r.BehavioralGuidelines = []string{"Reply fast"} }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			err := human(tc.set).Validate()
			if !errors.Is(err, ErrHumanSeatField) {
				t.Fatalf("Validate() = %v, want ErrHumanSeatField", err)
			}
			// The message names the field an operator wrote, not a Go one:
			// its whole job is pointing at a line in their config. The WHOLE
			// key, and nothing else: a message ending in "slack" contains
			// "slack" and still names a key no seat has, because a seat's
			// chat apps are written under integrations — and one ending in
			// "integrations.jira" names a key no seat has either, because a
			// seat's project is written at the top of the seat.
			if !strings.HasSuffix(err.Error(), ": "+tc.field) {
				t.Errorf("error does not name exactly %q: %v", tc.field, err)
			}
			// And it is LOCATED at that key: the config layer extends the
			// seat's path with these segments and a form marks the field they
			// name, so a label that is not the authored key pins the refusal
			// to a line the document does not have.
			var seatErr *SeatError
			if !errors.As(err, &seatErr) {
				t.Fatalf("Validate() = %v, want a *SeatError", err)
			}
			var want []any
			for _, part := range strings.Split(tc.field, ".") {
				want = append(want, part)
			}
			if !slices.Equal(seatErr.Field, want) {
				t.Errorf("located at %#v, want %#v", seatErr.Field, want)
			}
		})
	}
	// A learning_enabled explicitly set to FALSE is still config a human
	// seat must not carry — the tri-state is what makes that detectable.
	if err := human(func(r *Role) { r.LearningEnabled = Off() }).Validate(); !errors.Is(err, ErrHumanSeatField) {
		t.Errorf("learning_enabled: false accepted on a human seat: %v", err)
	}
	// A placement of labels alone is a constraint as much as a pin is.
	labels := human(func(r *Role) { r.Placement = placement.SeatPlacement{Labels: map[string]string{"zone": "eu"}} })
	if err := labels.Validate(); !errors.Is(err, ErrHumanSeatField) {
		t.Errorf("placement: {labels: …} accepted on a human seat: %v", err)
	}
}

func TestHumanSeatKeepsItsDescriptiveFields(t *testing.T) {
	t.Parallel()
	// These are ROUTING CONTEXT, not decoration: they render into a lead's
	// roster and into colleague lookups, which is how work reaches the
	// person who owns it.
	r := human(func(r *Role) {
		r.Title = "Founder"
		r.Goal = "Keep the team unblocked"
		r.Backstory = "20 years in infrastructure"
		r.Responsibilities = []string{"Approvals", "Vendor calls"}
		r.Availability = "CET business hours; replies within ~4h"
		r.Manages = []string{"Dev"}
	})
	if err := r.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// A HUMAN SEAT WITH NO CONTACT IDENTITY IS A LEGITIMATE SEAT.
//
// A person who works through the dashboard — bound to the seat in the identity
// directory, and never on the company's chat — has no account to write into a
// contact block, so a rule refusing the seat refused the person. Whether
// anybody can be MESSAGED there is a different question, and it is the
// company's warnings' (an `advisory` at the seat's `contact`), which name the
// seat without refusing the company that holds it.
func TestAHumanSeatNeedsNoContactIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		contact *HumanContact
	}{
		{"absent", nil},
		{"empty block", &HumanContact{}},
		{"whitespace only", &HumanContact{SlackUserID: "   "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := human(func(r *Role) { r.Contact = tc.contact })
			r.Contact.Normalize()
			if err := r.Validate(); err != nil {
				t.Errorf("Validate() = %v, want nil — a person reached only "+
					"through the dashboard holds a legitimate seat", err)
			}
		})
	}
}

// A ${VAR} REFERENCE IS A DECLARED IDENTITY. The id is instance specific and
// lives in the environment rather than in a committed file, so a seat whose
// ids are all references is reachable — which is what keeps the company's
// warnings from reporting it unreachable before the variable is even read.
func TestAReferenceIsADeclaredContactIdentity(t *testing.T) {
	t.Parallel()
	c := &HumanContact{GitLabUsername: "${GL_FOUNDER_USERNAME}"}
	if c.IsEmpty() {
		t.Error("IsEmpty() = true for a contact holding a reference, want false")
	}
	for _, empty := range []*HumanContact{nil, {}} {
		if !empty.IsEmpty() {
			t.Errorf("IsEmpty() = false for %+v, want true", empty)
		}
	}
}

func TestAgentSeatRejectsHumanOnlyFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		set   func(*Role)
	}{
		{"contact", func(r *Role) { r.Contact = &HumanContact{SlackUserID: "U1"} }},
		{"availability", func(r *Role) { r.Availability = "9-5 CET" }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			r := &Role{Name: "Engineer"}
			tc.set(r)
			err := r.Validate()
			if !errors.Is(err, ErrAgentSeatField) {
				t.Fatalf("Validate() = %v, want ErrAgentSeatField", err)
			}
			if !strings.Contains(err.Error(), "kind: human") {
				t.Errorf("error does not suggest the likely fix: %v", err)
			}
		})
	}
}

// A TITLE IS ONE LINE beside the name, on any seat: it renders inline in a
// roster row and the "Reports to:" line, so a line break ends that line in
// the middle and a blank one renders as an empty pair of parentheses.
func TestATitleIsOneShortLineOnAnySeat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		title string
		want  error
	}{
		{"none", "", nil},
		{"a job", "Software Engineer", nil},
		{"at the limit", strings.Repeat("é", MaxTitleLen), nil},
		{"past the limit", strings.Repeat("é", MaxTitleLen+1), ErrInvalidTitle},
		{"blank", "   ", ErrInvalidTitle},
		{"two lines", "Engineer\nand on call", ErrInvalidTitle},
		{"a tab", "Engineer\tBackend", ErrInvalidTitle},
		{"a line separator", "Engineer\u2028and on call", ErrInvalidTitle},
		{"a paragraph separator", "Engineer\u2029and on call", ErrInvalidTitle},
		{"a space no line breaks at", "Head\u00a0of\u2009Ops", nil},
	} {
		for kind, seat := range map[string]*Role{"agent": {Name: "Ada"}, "human": human()} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				r := *seat
				r.Title = tc.title
				err := r.Validate()
				if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
					t.Fatalf("Validate() with title %q = %v, want %v", tc.title, err, tc.want)
				}
				if tc.want == nil {
					return
				}
				var se *SeatError
				if !errors.As(err, &se) || !slices.Equal(se.Field, []any{"title"}) {
					t.Errorf("Validate() = %v, want a SeatError at [title]", err)
				}
			})
		}
	}
}

func TestRoleValidateReportsEveryProblemAtOnce(t *testing.T) {
	t.Parallel()
	// A config author fixing one field per round trip is the failure mode
	// aggregation exists to prevent.
	r := human(func(r *Role) {
		r.DeclaredHandle = "Sarah_Chen"
		r.TokenBudget = TokenCeilings{period.Week: 10}
		r.Contact = &HumanContact{SlackUserID: "U${SUFFIX}"}
	})
	err := r.Validate()
	for _, want := range []error{ErrInvalidHandle, ErrHumanSeatField, ErrEmbeddedEnvRef} {
		if !errors.Is(err, want) {
			t.Errorf("Validate() = %v, missing %v", err, want)
		}
	}
}

func TestNamelessSeatIsRejected(t *testing.T) {
	t.Parallel()
	// A seat with no name derives no handle, and therefore no agent id and
	// no inbox: it is in the chart and unreachable from everywhere else.
	if err := (&Role{}).Validate(); !errors.Is(err, ErrMissingName) {
		t.Errorf("Validate() = %v, want ErrMissingName", err)
	}
}

func TestContactNormalization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   HumanContact
		want HumanContact
	}{
		{
			// Each platform compares these without case, so a capital
			// here names the same account.
			name: "case-insensitive accounts are lowercased",
			in:   HumanContact{GitHubLogin: "JaneDoe", GitLabUsername: "Jane.Doe"},
			want: HumanContact{GitHubLogin: "janedoe", GitLabUsername: "jane.doe"},
		},
		{
			name: "opaque ids keep their case",
			in:   HumanContact{SlackUserID: "U0HUMAN", AtlassianAccountID: "5b10AC8d"},
			want: HumanContact{SlackUserID: "U0HUMAN", AtlassianAccountID: "5b10AC8d"},
		},
		{
			name: "whitespace is never part of an identity",
			in:   HumanContact{SlackUserID: "  U1  ", GitHubLogin: "  JaneDoe "},
			want: HumanContact{SlackUserID: "U1", GitHubLogin: "janedoe"},
		},
		{
			// Lowercasing a reference would make it permanently
			// unresolvable: variable names are case-sensitive.
			name: "a whole ${VAR} reference is stored verbatim",
			in:   HumanContact{GitHubLogin: "${GH_FOUNDER_LOGIN}", GitLabUsername: " ${GL_FOUNDER_USERNAME} "},
			want: HumanContact{GitHubLogin: "${GH_FOUNDER_LOGIN}", GitLabUsername: "${GL_FOUNDER_USERNAME}"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.in
			got.Normalize()
			if got != tc.want {
				t.Errorf("Normalize() = %+v, want %+v", got, tc.want)
			}
			// Idempotent: normalisation runs on every config apply.
			again := got
			again.Normalize()
			if again != got {
				t.Errorf("second Normalize() changed %+v to %+v", got, again)
			}
		})
	}
}

func TestContactRejectsEmbeddedEnvRefs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		in    HumanContact
	}{
		{"github_login", HumanContact{GitHubLogin: "acme-${GH_SUFFIX}"}},
		{"slack_user_id", HumanContact{SlackUserID: "U${SLACK_SUFFIX}"}},
		// Two adjacent whole references still resolve to a concatenation,
		// which is not an identity.
		{"gitlab_username", HumanContact{GitLabUsername: "${A}${B}"}},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			c := tc.in
			c.Normalize()
			err := c.Validate()
			if !errors.Is(err, ErrEmbeddedEnvRef) {
				t.Fatalf("Validate() = %v, want ErrEmbeddedEnvRef", err)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("error does not name %q: %v", tc.field, err)
			}
		})
	}
}

// TestResolvedIdentitiesEnumeration pins the transport table: one Atlassian
// account id answers for both Jira and Confluence, and the order is the one
// registration and rendering walk.
func TestResolvedIdentitiesEnumeration(t *testing.T) {
	t.Parallel()
	c := HumanContact{SlackUserID: "U1", AtlassianAccountID: "abc", GitHubLogin: "jane"}
	got := c.ResolvedIdentities(lookupFrom(nil))
	want := []Identity{
		{TransportSlack, "U1"},
		{TransportJira, "abc"},
		{TransportConfluence, "abc"},
		{TransportGitHub, "jane"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("ResolvedIdentities() = %v, want %v", got, want)
	}
}

// TestIdentitiesAreConfigVerbatim: the operator-facing view shows what the
// file says, references and all — the resolved view is a different question
// and a different method.
func TestIdentitiesAreConfigVerbatim(t *testing.T) {
	t.Parallel()
	c := HumanContact{SlackUserID: "U1", GitLabUsername: "${GL_FOUNDER_USERNAME}"}
	want := []Identity{{TransportSlack, "U1"}, {TransportGitLab, "${GL_FOUNDER_USERNAME}"}}
	if got := c.Identities(); !slices.Equal(got, want) {
		t.Errorf("Identities() = %v, want %v", got, want)
	}
	if got := (*HumanContact)(nil).Identities(); got != nil {
		t.Errorf("nil contact yielded %v", got)
	}
}

func TestResolvedIdentitiesResolveThenNormalize(t *testing.T) {
	t.Parallel()
	c := HumanContact{SlackUserID: "U1", GitLabUsername: "${GL_FOUNDER_USERNAME}"}
	env := lookupFrom(map[string]string{"GL_FOUNDER_USERNAME": " Jane.Doe-0000 "})
	got := c.ResolvedIdentities(env)
	want := []Identity{{TransportSlack, "U1"}, {TransportGitLab, "jane.doe-0000"}}
	if !slices.Equal(got, want) {
		t.Errorf("ResolvedIdentities() = %v, want %v", got, want)
	}
}

// TestResolvedIdentitiesOmitUnresolved: emitting the raw ${VAR} text would
// poison registration and mention markup with a string no payload can ever
// match, and the symptom would be a person who mysteriously never gets
// mentioned.
func TestResolvedIdentitiesOmitUnresolved(t *testing.T) {
	t.Parallel()
	c := HumanContact{SlackUserID: "U1", GitLabUsername: "${GL_FOUNDER_USERNAME}"}
	for _, tc := range []struct {
		name string
		env  EnvLookup
	}{
		{"unset", lookupFrom(nil)},
		{"set but empty", lookupFrom(map[string]string{"GL_FOUNDER_USERNAME": "  "})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := c.ResolvedIdentities(tc.env)
			if !slices.Equal(got, []Identity{{TransportSlack, "U1"}}) {
				t.Errorf("ResolvedIdentities() = %v, want only the slack identity", got)
			}
		})
	}
	// The declared-but-unresolved identity still counts for validation:
	// the operator committed to it, the environment just has not caught up.
	if c.IsEmpty() {
		t.Error("a contact carrying only a reference reads as empty")
	}
}

// TestContactFieldTableIsConsistent guards the indices the transport table
// is written against: a reordered field list would silently register Slack
// ids as GitHub logins.
func TestContactFieldTableIsConsistent(t *testing.T) {
	t.Parallel()
	want := []string{
		"slack_user_id", "atlassian_account_id",
		"github_login", "gitlab_username",
	}
	for i, key := range want {
		if contactFields[i].key != key {
			t.Fatalf("contactFields[%d] = %q, want %q", i, contactFields[i].key, key)
		}
	}
	if len(contactFields) != len(want) {
		t.Fatalf("contactFields has %d entries, want %d", len(contactFields), len(want))
	}
	// Every transport must address a field that exists, and the ones that
	// share an account id must share the field.
	for _, t2 := range contactTransports {
		if t2.field < 0 || t2.field >= len(contactFields) {
			t.Fatalf("transport %q addresses field %d", t2.transport, t2.field)
		}
	}
	if contactFields[fieldAtlassianAccountID].key != "atlassian_account_id" {
		t.Error("jira and confluence no longer share the atlassian account id")
	}
}

// A SEAT'S CEILING IS ONE TOKEN OR MORE, UNDER A CALENDAR WINDOW.
//
// A `{"year": 5}` decodes into a key the budget's counters have no window
// for, and a ceiling of 0 is a seat that may never spend. So the rule is the
// seat's own, in the sentence a company file's author reads, at the key to
// change. A human seat's budget is refused whole, and its ceilings are not
// reported again inside a key that has to go. Mutation: drop the check from the
// field faults, or let a 0 through Faults, and a case here fails.
func TestASeatsCeilingIsOneTokenOrMoreUnderAWindow(t *testing.T) {
	t.Parallel()
	agent := func(ceilings TokenCeilings) *Role {
		return &Role{Name: "Ada", Kind: KindAgent, TokenBudget: ceilings}
	}
	for name, tc := range map[string]struct {
		ceilings TokenCeilings
		field    []any
		rule     error
		says     string
	}{
		"a day of 0": {TokenCeilings{period.Day: 0}, []any{"token_budget", "day"},
			ErrTokenCeiling, "remove `token_budget.day` for no daily ceiling"},
		"a negative week": {TokenCeilings{period.Week: -5, period.Month: 10},
			[]any{"token_budget", "week"}, ErrTokenCeiling,
			"remove `token_budget.week` for no weekly ceiling"},
		"a year": {TokenCeilings{period.Period("year"): 5},
			[]any{"token_budget", "year"}, ErrUnknownWindow,
			"remove `token_budget.year`"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for verb, err := range map[string]error{
				"Validate": agent(tc.ceilings).Validate(),
			} {
				var seatErr *SeatError
				if !errors.As(err, &seatErr) || !errors.Is(err, tc.rule) {
					t.Fatalf("%s() = %v, want a seat error for %v", verb, err, tc.rule)
				}
				if !slices.Equal(seatErr.Field, tc.field) {
					t.Errorf("%s() reports the fault at %v, want %v", verb, seatErr.Field, tc.field)
				}
				if !strings.Contains(err.Error(), tc.says) {
					t.Errorf("%s() = %q, want it to say %q", verb, err, tc.says)
				}
			}
		})
	}

	// THE COUNTERFACTUAL: one token is a ceiling, and an absent window is no
	// ceiling at all rather than a fault.
	if err := agent(TokenCeilings{period.Day: 1}).Validate(); err != nil {
		t.Errorf("a ceiling of one token was refused: %v", err)
	}
	if err := agent(nil).Validate(); err != nil {
		t.Errorf("a seat with no budget was refused: %v", err)
	}
	// A HUMAN SEAT'S BUDGET IS REFUSED WHOLE, once.
	err := human(func(r *Role) { r.TokenBudget = TokenCeilings{period.Day: 0} }).Validate()
	if !errors.Is(err, ErrHumanSeatField) || errors.Is(err, ErrTokenCeiling) {
		t.Errorf("a human seat's 0 ceiling = %v, want the human-seat conflict alone", err)
	}
}
