package queries_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// gitHub is the company's code host.
var gitHub = codehost.Host{Connection: "github", Title: "GitHub", Noun: "pull request"}

// ruleCode is the company's GitHub, which reads acme/api whole and refuses acme/locked's
// checks, and all of acme/shut and acme/hidden in words of its own; any other repository no
// agent's account covers. off is a company without one, and noAccounts one whose agents have
// no account there.
type ruleCode struct{ off, noAccounts bool }

func (g ruleCode) Connected() []codehost.Host {
	if g.off {
		return nil
	}
	return []codehost.Host{gitHub}
}

func (g ruleCode) Repositories(context.Context) []codehost.Listing {
	switch {
	case g.off:
		return nil
	case g.noAccounts:
		return []codehost.Listing{{Host: gitHub, Err: codehost.ErrUnreached}}
	}
	return []codehost.Listing{{Host: gitHub, Repositories: []codehost.Listed{{Path: "acme/api", Branch: "main"},
		{Path: "acme/old", Branch: "master", Archived: true}}}}
}

func (g ruleCode) RepositoryAt(path string) (codehost.Repository, error) {
	switch {
	case g.off:
		return codehost.Repository{}, codehost.ErrNone
	case !strings.HasPrefix(path, "acme/"):
		return codehost.Repository{}, fmt.Errorf("%w: %s", codehost.ErrOutside, path)
	}
	return codehost.Repository{Host: gitHub, Path: path}, nil
}

func (g ruleCode) Branches(_ context.Context, r codehost.Repository) ([]string, bool, error) {
	if r.Path == "acme/api" || r.Path == "acme/locked" {
		return []string{"main", "release"}, true, nil
	}
	if r.Path == "acme/hidden" {
		return nil, false, &codehost.Forbidden{Said: "There is no such project", Err: errors.New("404")}
	}
	if r.Path == "acme/shut" {
		return nil, false, &codehost.Forbidden{Said: "This account sees no such repository", Remedy: "Give it access there", Err: errors.New("404")}
	}
	return nil, false, codehost.ErrUnreached
}

func (g ruleCode) CheckNames(_ context.Context, r codehost.Repository, _ string) ([]string, error) {
	if r.Path == "acme/locked" {
		return nil, &codehost.Forbidden{Remedy: "Give one Checks (Read-only)", Err: errors.New("403")}
	}
	return []string{"lint", "test"}, nil
}

// askRuleCode asks one of the form's questions as an administrator.
func askRuleCode(t *testing.T, g queries.DelegatedCode, what string, params map[string]any) (map[string]any, error) {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), DelegatedCode: g})
	raw, err := r.Answer(asSeat(t, "admin", iam.GrantAdmin), what, params)
	if err != nil {
		return nil, err
	}
	return asMap(t, raw), nil
}

// WHY NOTHING COULD BE READ IS SAID IN WORDS a person can act on: give an agent an
// account there, give it what the read needs, or the owner is not the company's, and
// typing the name is always left open.
func TestTheRuleFormSaysWhyAListCouldNotBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, what string
		params     map[string]any
		want       string
	}{
		{"not covered", "delegated_branches", map[string]any{"repo": "acme/gone"}, "at GitHub: give an agent's account access there"},
		{"not covered, in groups", "delegated_branches", map[string]any{"repo": "acme/platform/api"}, "No agent could read acme/platform/api's branches at GitHub"},
		{"without a remedy", "delegated_branches", map[string]any{"repo": "acme/hidden"}, "There is no such project. Give an agent's account access there, or type the name."},
		{"not the company's", "delegated_branches", map[string]any{"repo": "other/api"}, "not one the company names at its code host"},
		{"no Checks", "delegated_checks", map[string]any{"repo": "acme/locked", "branch": "main"}, "No agent may read the checks on acme/locked's main at GitHub. Give one Checks (Read-only), or type the name."},
		{"in the host's words", "delegated_branches", map[string]any{"repo": "acme/shut"}, "No agent may read acme/shut's branches at GitHub: This account sees no such repository. Give it access there, or type the name."},
	} {
		body, err := askRuleCode(t, ruleCode{}, tc.what, tc.params)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if unread, _ := body["unread"].(string); !strings.Contains(unread, tc.want) {
			t.Errorf("%s: unread is %q, want it to say %q", tc.name, unread, tc.want)
		}
	}
	body, err := askRuleCode(t, ruleCode{off: true}, "delegated_repositories", nil)
	if err != nil || body["connected"] != false || body["unread"] != nil {
		t.Errorf("a company with no code host answered %v (%v), want not connected and nothing unread", body, err)
	}
}

// twoHosts is a company with a second code host, which does not answer.
type twoHosts struct{ ruleCode }

func (twoHosts) Repositories(ctx context.Context) []codehost.Listing {
	return append(ruleCode{}.Repositories(ctx), codehost.Listing{Host: codehost.Host{Connection: "forge", Title: "Forge"},
		Err: errors.New("forge: 502")})
}

// A CODE HOST THAT DOES NOT ANSWER IS NAMED BESIDE WHAT THE OTHERS LIST, which a rule can
// still name.
//
// Mutation: answer the first failure in place of the list, and nothing can be picked while
// one host is down.
func TestAHostThatDoesNotAnswerLeavesTheOthersToPickFrom(t *testing.T) {
	t.Parallel()
	body, err := askRuleCode(t, twoHosts{}, "delegated_repositories", nil)
	if err != nil {
		t.Fatal(err)
	}
	if repos, _ := body["repos"].([]any); len(repos) != 2 || body["connected"] != true {
		t.Errorf("with one host down the form offers %v (connected %v)", repos, body["connected"])
	}
	if want := "Forge did not answer for the company's repositories just now. Try again, or type the name."; body["unread"] != want {
		t.Errorf("unread is %q, want %q", body["unread"], want)
	}
}

// A REPOSITORY IS OWNER/NAME, or has groups between the two, AND A BRANCH A BRANCH
// NAME, refused as the parameter it is, before a code host is asked.
func TestTheRuleFormsQuestionsRefuseBadParameters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		what   string
		params map[string]any
	}{
		{"delegated_branches", nil},
		{"delegated_branches", map[string]any{"repo": "api"}},
		{"delegated_branches", map[string]any{"repo": "acme//api"}},
		{"delegated_branches", map[string]any{"repo": "acme/api/"}},
		{"delegated_checks", map[string]any{"repo": "acme/api"}},
		{"delegated_checks", map[string]any{"repo": "acme/api", "branch": "bad..name"}},
	} {
		if _, err := askRuleCode(t, ruleCode{}, tc.what, tc.params); !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("%s %v answered %v, want bad_params", tc.what, tc.params, err)
		}
	}
}
