package ask

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

const (
	// projectsWithin bounds a question about the company's projects, which a pass asks
	// beside its others ([setup.PassDeadline]).
	projectsWithin = time.Minute

	// maxProjects is how many one question names. A company with more is asked about in
	// several.
	maxProjects = 100
)

// ProjectsQuestion asks which of these projects the tracker has, each by the key that the
// company wrote for a unit or an agent, in capital letters.
type ProjectsQuestion struct {
	Question
	Keys []string `json:"keys"`

	// Agents are those to look as, for a program that does ([module.Program.AsAgents]).
	Agents []Agent `json:"agents,omitempty"`
}

// ProjectsAnswer is which of them it has.
type ProjectsAnswer struct {
	// Projects are their keys, in any case. One that is left out is not there, or not
	// for whoever the program looked as.
	Projects []string `json:"projects"`

	// Refused is why nothing could be said.
	Refused *Refused `json:"refused,omitempty"`

	of []string
}

// Lacking has the program say which of these projects the tracker does not have. A vendor
// that won't say is a [*Refused].
//
// NONE IS LACKING where an agent's account could show more than was looked with, which is
// so before any agent is on there: it may be there for that one.
func (a *Asker) Lacking(ctx context.Context, projects []string) ([]string, error) {
	var lacking []string
	for keys := range slices.Chunk(projects, maxProjects) {
		may, as, all, err := a.looks(ctx, projectsWithin)
		if errors.Is(err, ErrNobody) || errors.Is(err, errUnread) || err == nil && !all {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		asked, err := a.question(ctx, DoProjects, projectsWithin)
		if err != nil {
			return nil, err
		}
		answer := &ProjectsAnswer{of: keys}
		if err := a.ask(ctx, DoProjects, may, ProjectsQuestion{Question: asked, Keys: keys, Agents: as}, answer); err != nil {
			return nil, err
		}
		if answer.Refused != nil {
			return nil, answer.Refused
		}
		for _, key := range keys {
			if !named(answer.Projects, key) {
				lacking = append(lacking, key)
			}
		}
	}
	return lacking, nil
}

func (p *ProjectsAnswer) judge(*module.Definition) error {
	if p.Refused != nil {
		return p.Refused.judge()
	}
	if p.Projects == nil {
		// A PROGRAM THAT SAYS NOTHING OF THEM would have every project missing.
		return errors.New("has no projects: name those of the keys that are there, or none in an empty list")
	}
	for _, key := range p.Projects {
		if !named(p.of, key) {
			return fmt.Errorf("names the project %q, which is none that was asked about", Said(key))
		}
	}
	return nil
}

func named(keys []string, key string) bool {
	return slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, key) })
}
