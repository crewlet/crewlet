package module_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

func hub(t *testing.T) *module.Definition {
	t.Helper()
	d, err := module.Parse([]byte(moduletest.Hub))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

type held = map[string]module.PermissionLevel

// WHAT AN AGENT WAS GIVEN STANDS IN A REQUEST AS IT IS: the permissions as an object with
// what every agent has, and the scope as a list, or a named part of each of its entries.
func TestARequestNamesWhatAnAgentWasGiven(t *testing.T) {
	t.Parallel()
	d := hub(t)
	give := held{"contents": module.PermissionWrite, "issues": module.PermissionRead}
	for name, c := range map[string]struct {
		place string
		held  held
		scope []string
		want  any
		there bool
	}{
		"permissions":           {"agent.permissions", give, nil, map[string]any{"metadata": "read", "contents": "write", "issues": "read"}, true},
		"none":                  {"agent.permissions", nil, nil, map[string]any{"metadata": "read"}, true},
		"a scope":               {"agent.scope", nil, []string{"acme/web", "acme/app"}, []any{"acme/app", "acme/web"}, true},
		"a part of each":        {"agent.scope.repo", nil, []string{"acme/web"}, []any{"web"}, true},
		"an entry without it":   {"agent.scope.repo", nil, []string{"web"}, []any{"web"}, true},
		"no scope":              {"agent.scope", nil, nil, []any{}, false},
		"the first entry":       {"agent.scope.first", nil, []string{"acme/web", "acme/app"}, "acme/web", true},
		"the first of none":     {"agent.scope.first", nil, nil, nil, false},
		"something else":        {"agent.token", give, nil, nil, false},
		"the company's by name": {"company.permissions", give, nil, nil, false},
	} {
		if got, there := d.Given(c.place, c.held, slices.Sorted(slices.Values(c.scope)), c.scope); there != c.there || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: {%s} is %v (%v), want %v (%v)", name, c.place, got, there, c.want, c.there)
		}
	}
	if got, _ := d.Given("agent.scope.first", nil, []string{"acme/app"}, []string{"acme/web", "acme/app"}); got != "acme/app" {
		t.Errorf("of an agent that does not have the first that a person named yet, the first is %v", got)
	}
	d.Agent.Access.Scope.Required = true
	if got, there := d.Given("agent.scope", nil, nil, nil); !there || len(got.([]any)) != 0 {
		t.Errorf("a scope that has to be named and is not is %v (%v), and has to be missed", got, there)
	}
}

// THE FIRST ENTRY IS A SINGLE VALUE that every agent has.
func TestTheFirstOfAScopeStandsWhereOneValueGoes(t *testing.T) {
	t.Parallel()
	const (
		scope  = `scope: {label: Projects, one: project, empty: every project}`
		needed = `scope: {label: Projects, one: project, required: true}`
		access = "  access:\n"
		box    = "  box: {env: {DESK_PROJECT: \"{agent.scope.first}\", DESK_PAGE: \"https://example.com/{agent.scope.first}/home\"}}\n"
	)
	for name, c := range map[string]struct{ scope, before, want string }{
		"in a box":                  {needed, box, ""},
		"where an agent has none":   {scope, box, "takes a scope with required: true"},
		"as a group of the scope's": {strings.Replace(needed, "}", `, shape: {pattern: "(?P<first>[a-z]+)", says: letters}}`, 1), "", `a group "first"`},
	} {
		if strings.Count(moduletest.Robots, scope) != 1 || strings.Count(moduletest.Robots, access) != 1 {
			t.Fatalf("%s: the definition has another scope", name)
		}
		_, err := module.Parse([]byte(strings.NewReplacer(scope, c.scope, access, c.before+access).Replace(moduletest.Robots)))
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: read with %v, want %q", name, err, c.want)
		}
	}
}

// TWO AGENTS MAY HAVE THE SAME FIRST ENTRY, so it never says who signs in.
func TestTheFirstOfAScopeIsNobodysName(t *testing.T) {
	t.Parallel()
	_, err := cloud(t,
		"\nagent:\n", "\nagent:\n  access: {levels: [{value: read, label: Read, note: Reads.}], scope: {label: Projects, one: project, required: true}}\n",
		`name: "acme-{company.slug}-seat-{agent.short}"`, `name: "acme-{company.slug}-seat-{agent.scope.first}"`)
	if want := "names {agent.scope.first}, and who signs in is said by"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a certificate for an agent's first project says %v, want %q", err, want)
	}
}

// WHICH PERMISSIONS CAN BE GIVEN IS THE PROGRAM'S TO SAY, also at an app where an agent is
// narrowed to nothing.
func TestAProgramSaysWhichPermissionsCanBeGiven(t *testing.T) {
	t.Parallel()
	d := hub(t)
	d.Agent.Access.Scope = nil
	if !d.Offers() {
		t.Error("a module with permissions and no scope has nothing for its program to offer")
	}
	d.Agent.Access.Permissions = nil
	if d.Offers() {
		t.Error("a module with neither has something for its program to offer")
	}
}

// PERMISSIONS THE ENGINE COULD NOT HOLD AN ACCOUNT TO, or that say two things, are refused
// with the line they stand in.
func TestPermissionsThatCannotBeGivenAreRefused(t *testing.T) {
	t.Parallel()
	const (
		issues = "      issues: {label: Issues}\n"
		needs  = "        needs: {contents: write}\n"
		body   = `json: {permissions: "{agent.permissions}", repositories: "{agent.scope.repo}"}`
	)
	for name, c := range map[string]struct {
		was, is string
		want    string
	}{
		"levels as well":            {"    permissions:\n", "    levels: [{value: read, label: Read}]\n    permissions:\n", "an agent has the one or the other"},
		"one with no label":         {issues, "      issues: {}\n", `needs "label"`},
		"only for reading":          {"only: write", "only: read", "write"},
		"a need of nobody":          {needs, "        needs: {pages: write}\n", `needs "pages", which is no other permission here`},
		"a need of itself":          {needs, "        needs: {workflows: write}\n", "which is no other permission here"},
		"a need nobody can have":    {issues, "      issues: {label: Issues, needs: {workflows: read}, because: it says so}\n", `needs "workflows" at read, which nobody can be given`},
		"a need and no why":         {"        because: a changed workflow is a push\n", "", "says needs and because together"},
		"always, and chosen":        {"always: {metadata: read}", "always: {issues: read}", `has "issues" under always`},
		"a map among other words":   {body, `json: {permissions: "all {agent.permissions}"}`, "only a JSON body takes one, and alone"},
		"a map in an address":       {"/v1/tokens\n", "/v1/tokens/{agent.permissions}\n", "only a JSON body takes one, and alone"},
		"a map in a header":         {"        as: app\n", "        as: app\n        headers: {X-Asks: \"{agent.permissions}\"}\n", "only a JSON body takes one, and alone"},
		"a list among other words":  {body, `json: {repositories: "all {agent.scope}"}`, "agent.scope"},
		"a part there is not":       {"{agent.scope.repo}", "{agent.scope.owner}", "which nothing here fills"},
		"a value of the same name":  {"    key: {label: App key,", "    permissions: {label: P, secret: true, by: program}\n    key: {label: App key,", "is a name the engine fills itself"},
		"what every one has, alone": {moduletest.Hub[strings.Index(moduletest.Hub, "    permissions:\n"):strings.Index(moduletest.Hub, "    always:")], "", "has no permissions"},
	} {
		if strings.Count(moduletest.Hub, c.was) != 1 {
			t.Fatalf("%s: the definition has %q %d times", name, c.was, strings.Count(moduletest.Hub, c.was))
		}
		_, err := module.Parse([]byte(strings.Replace(moduletest.Hub, c.was, c.is, 1)))
		var invalid *module.Invalid
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %v, want %q", name, err, c.want)
		}
	}
	person := strings.NewReplacer("  access:\n    by: program\n", "  access:\n").Replace(moduletest.Hub)
	if _, err := module.Parse([]byte(person)); err == nil || !strings.Contains(err.Error(), "gives permissions one by one, and only the program can read back") {
		t.Errorf("permissions of an account a person makes: %v", err)
	}
}
