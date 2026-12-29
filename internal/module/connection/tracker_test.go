package connection_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/org"
)

// working is the programmed desk as a tracker, whose items have an address of its own.
func working(t *testing.T) string {
	t.Helper()
	return strings.Replace(programmed(t), "      about: ticket.id\n", "      about: ticket.id\n      work: {id: ticket.id}\n", 1) +
		"\njobs:\n  tracker: {by: program, items: \"{company.url}/tickets/{key}\"}\n"
}

// projects are the chart's: one that a unit has, and one that four write in.
var projects = []org.Declared{{Scope: "ENG", By: []string{"Engineering"}}, {Scope: "OPS", By: []string{"Ops", "Ada", "Bo", "Cy"}}}

// trackerLook is a look at the desk, whose program is content with the company and answers
// about its projects with answer.
func trackerLook(t *testing.T, asked *[]string, answer any, err error) *look {
	t.Helper()
	l := lookAsking(t, working(t), ready, variables{"KEY": "sk-1", signer: "made"}, fine, asktest.Program{
		"company": func(context.Context, asktest.Question) (any, error) { return map[string]any{}, nil },
		"tracker_projects": func(_ context.Context, q asktest.Question) (any, error) {
			var question ask.ProjectsQuestion
			if err := q.Into(&question); err != nil {
				return nil, err
			}
			*asked = append(*asked, question.Keys...)
			return answer, err
		},
	})
	l.pass.Projects = projects
	return l
}

// TestAProjectTheTrackerLacksIsSaid holds a key with a typo in it to being told to somebody
// with the places it stands in, since nothing else shows that work there reaches nobody.
func TestAProjectTheTrackerLacksIsSaid(t *testing.T) {
	var asked []string
	l := trackerLook(t, &asked, map[string]any{"projects": []string{}}, nil)
	if got, want := l.found(t), []string{"ingress_blocked ENG", "ingress_blocked OPS"}; !slices.Equal(got, want) {
		t.Errorf("it finds %q, want %q", got, want)
	}
	findings, _ := l.Converge(t.Context(), l.pass)
	if d := findings[1].Detail; !strings.Contains(d, `"Ops", "Ada", "Bo" and 1 more`) {
		t.Errorf("it does not say who has the project: %s", d)
	}
	l = trackerLook(t, &asked, map[string]any{"projects": []string{"ENG", "OPS"}}, nil)
	if got := l.found(t); len(got) > 0 {
		t.Errorf("with both there it finds %q", got)
	}
}

// TestAFailedLookAtTheProjectsIsNoMissingProject holds a program that failed, and a vendor
// that won't say, to findings of their own, beside which the pass goes on.
func TestAFailedLookAtTheProjectsIsNoMissingProject(t *testing.T) {
	var asked []string
	for name, c := range map[string]struct {
		answer any
		err    error
		want   string
	}{
		"it failed": {nil, errors.New("it stops here"), "ingress_pending integrations.desk"},
		"it is told no": {map[string]any{"refused": map[string]string{"said": "The key may not list projects."}}, nil,
			"ingress_blocked integrations.desk"},
	} {
		if got := trackerLook(t, &asked, c.answer, c.err).found(t); !slices.Equal(got, []string{c.want}) {
			t.Errorf("where %s it finds %q, want %q", name, got, c.want)
		}
	}
}

// TestOnlyTheCompanysTrackerIsAskedForItsProjects holds the question to the connection that
// the company named: the chart's projects are no other app's.
func TestOnlyTheCompanysTrackerIsAskedForItsProjects(t *testing.T) {
	var asked []string
	l := trackerLook(t, &asked, map[string]any{"projects": []string{}}, nil)
	l.pass.Projects = nil
	if got := l.found(t); len(got) > 0 || len(asked) > 0 {
		t.Errorf("a connection beside the tracker is asked about %q and finds %q", asked, got)
	}
	l.pass.Projects = projects
	l.found(t)
	if !slices.Equal(asked, []string{"ENG", "OPS"}) {
		t.Errorf("the tracker is asked about %q", asked)
	}
}

// TestLinksToItemsAreReadOffTheCompanysAnswers holds links to where the company's own are.
func TestLinksToItemsAreReadOffTheCompanysAnswers(t *testing.T) {
	var asked []string
	l := trackerLook(t, &asked, nil, nil)
	if _, forms := l.Items(l.kept.read); len(forms) != 1 || forms[0].Address != "https://desk.example.com/tickets/{key}" {
		t.Errorf("they are %+v", forms)
	}
	other := newLook(t, ready, variables{"KEY": "sk-1"}, answers(http.StatusOK, "{}"))
	if base, forms := other.Items(other.kept.read); base != "" || forms != nil {
		t.Errorf("a desk that keeps no work has %q %+v", base, forms)
	}
}
