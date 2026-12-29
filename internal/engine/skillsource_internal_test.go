package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// WHERE A COMPANY'S SKILLS COME FROM FOLLOWS THE APPLIED DOCUMENT AND THE
// RUNNING WIRING. Each case pins the backend and the container the sync loop
// compares, and that the source says it cannot be read here: one that claims
// readable and is not would walk nothing and say nothing.
func TestTheSkillSourceFollowsTheAppliedCompanyAndTheWiring(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		company    *config.Company
		backend    string
		container  string
		unreadable bool
	}{{
		name:      "an unconfigured node reads nothing and says nothing",
		company:   nil,
		container: "",
	}, {
		name: "a company on Doclet without it running cannot be read",
		company: &config.Company{
			Knowledge: config.Knowledge{Backend: config.KnowledgeDoclet},
		},
		backend:    "native",
		container:  config.DefaultSkillsContainer,
		unreadable: true,
	}, {
		name: "a company with no knowledge backend turns skills off",
		company: &config.Company{
			Knowledge: config.Knowledge{Backend: config.KnowledgeNone},
		},
		backend:   "none",
		container: "",
	}, {
		name: "an empty skills container turns skills off",
		company: &config.Company{
			Knowledge: config.Knowledge{
				Backend: "desk", SkillsContainer: new(string),
			},
		},
		backend:   "desk",
		container: "",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{}
			var company *Company
			if tc.company != nil {
				company = &Company{Config: tc.company}
			}

			src := e.skillSource(company)
			if src.Backend != tc.backend || src.Container != tc.container {
				t.Errorf("source = backend %q container %q, want %q/%q",
					src.Backend, src.Container, tc.backend, tc.container)
			}
			if src.Walk != nil || src.Page != nil {
				t.Error("a source this node runs nothing for says that it can be read")
			}
			if unreadable := src.Unreadable != ""; unreadable != tc.unreadable {
				t.Errorf("unreadable reason %q, want one: %v", src.Unreadable, tc.unreadable)
			}
		})
	}
}
