package ask

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
)

// TestAProjectIsMissingOnlyWhereTheProgramSaysSo holds a missing project to an answer that
// was given: a program that says nothing of them, or names another, has none missing.
func TestAProjectIsMissingOnlyWhereTheProgramSaysSo(t *testing.T) {
	for name, c := range map[string]struct {
		answer  any
		lacking []string
		want    string // the failure, or empty
	}{
		"all are there":         {map[string]any{"projects": []string{"ENG", "OPS"}}, nil, ""},
		"one is not":            {map[string]any{"projects": []string{"OPS"}}, []string{"ENG"}, ""},
		"none is":               {map[string]any{"projects": []string{}}, []string{"ENG", "OPS"}, ""},
		"in the vendor's case":  {map[string]any{"projects": []string{"eng", "Ops"}}, nil, ""},
		"it says nothing":       {map[string]any{}, nil, "has no projects"},
		"one nobody asked for":  {map[string]any{"projects": []string{"ENG", "WEB"}}, nil, `names the project "WEB"`},
		"in a shape of its own": {map[string]any{"missing": []string{"ENG"}}, nil, "not in the shape of one"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			var write error
			b.program["tracker_projects"] = answering(&write, c.answer)
			lacking, err := b.Lacking(t.Context(), []string{"ENG", "OPS"})
			if write == nil || b.requests() != "" {
				t.Errorf("a look at the projects could write: %v, %q", write, b.requests())
			}
			if c.want != "" {
				if run := failed(t, err); run.Reason != host.Broke || !strings.Contains(run.Why, c.want) {
					t.Errorf("says %v, want %q", run, c.want)
				}
				return
			}
			if err != nil || !slices.Equal(lacking, c.lacking) {
				t.Errorf("lacks %q, %v; want %q", lacking, err, c.lacking)
			}
		})
	}
	b := newBench(t)
	b.program["tracker_projects"] = func(context.Context, asktest.Question) (any, error) {
		return map[string]any{"refused": map[string]string{"said": "The key may not list projects."}}, nil
	}
	_, err := b.Lacking(t.Context(), []string{"ENG"})
	if refused, ok := errors.AsType[*Refused](err); !ok || refused.Said != "The key may not list projects." {
		t.Errorf("a vendor that won't say is %v", err)
	}
}

// TestEveryProjectIsAskedAbout holds a company with more projects than one question names to
// being asked about whole.
func TestEveryProjectIsAskedAbout(t *testing.T) {
	b := newBench(t)
	var asked []int
	b.program["tracker_projects"] = func(_ context.Context, q asktest.Question) (any, error) {
		var question ProjectsQuestion
		if err := q.Into(&question); err != nil {
			return nil, err
		}
		asked = append(asked, len(question.Keys))
		there := slices.DeleteFunc(question.Keys, func(key string) bool { return key == "P3" || key == "P"+strconv.Itoa(maxProjects) })
		return map[string]any{"projects": there}, nil
	}
	keys := make([]string, maxProjects+1)
	for i := range keys {
		keys[i] = "P" + strconv.Itoa(i)
	}
	lacking, err := b.Lacking(t.Context(), keys)
	if want := []string{"P3", "P" + strconv.Itoa(maxProjects)}; err != nil || !slices.Equal(lacking, want) {
		t.Errorf("lacks %q, %v; want %q", lacking, err, want)
	}
	if !slices.Equal(asked, []int{maxProjects, 1}) {
		t.Errorf("the questions name %v projects", asked)
	}
}

// TestNoProjectIsMissingForAnAgentThatWasNotAsked holds a program that looks as the agents
// to those it could look as: a project may be there for one whose account nobody read.
func TestNoProjectIsMissingForAnAgentThatWasNotAsked(t *testing.T) {
	for name, c := range map[string]struct {
		agents  []string
		all     bool
		asked   bool
		lacking []string
	}{
		"everybody was":   {[]string{"bo", "ada"}, true, true, []string{"ENG"}},
		"one was not":     {[]string{"bo"}, false, false, nil},
		"nobody was read": {nil, false, false, nil},
		"nobody is on":    {nil, true, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			b := looking(t)
			b.agents = func() ([]string, bool, error) { return c.agents, c.all, nil }
			var as []string
			b.program["tracker_projects"] = func(_ context.Context, q asktest.Question) (any, error) {
				var question ProjectsQuestion
				if err := q.Into(&question); err != nil {
					return nil, err
				}
				for _, a := range question.Agents {
					as = append(as, a.Handle)
				}
				return map[string]any{"projects": []string{}}, nil
			}
			lacking, err := b.Lacking(t.Context(), []string{"ENG"})
			if err != nil || !slices.Equal(lacking, c.lacking) {
				t.Errorf("lacks %q, %v; want %q", lacking, err, c.lacking)
			}
			if c.asked != (len(as) > 0) || c.asked && !slices.Equal(as, c.agents) {
				t.Errorf("it was asked as %q", as)
			}
		})
	}
	b, lost := looking(t), errors.New("the store is away")
	b.agents = func() ([]string, bool, error) { return nil, false, lost }
	if _, err := b.Lacking(t.Context(), []string{"ENG"}); !errors.Is(err, lost) {
		t.Errorf("a store that did not answer is %v", err)
	}
}
