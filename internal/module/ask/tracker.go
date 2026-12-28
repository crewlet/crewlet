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
	// keysWithin bounds a question about the company's projects, or its page spaces, which
	// a pass asks beside its others ([setup.PassDeadline]).
	keysWithin = time.Minute

	// keysAtOnce is how many one question names. A company with more is asked about in
	// several.
	keysAtOnce = 100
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
	return a.lacking(ctx, projects, func(may allowed, as []Agent, keys []string) ([]string, error) {
		asked, err := a.question(ctx, DoProjects, keysWithin)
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
		return answer.Projects, nil
	})
}

// lacking is which of the company's keys are not among those that there says are.
func (a *Asker) lacking(ctx context.Context, all []string,
	there func(may allowed, as []Agent, keys []string) ([]string, error)) ([]string, error) {

	var lacking []string
	for keys := range slices.Chunk(all, keysAtOnce) {
		may, as, every, err := a.looks(ctx, keysWithin)
		if errors.Is(err, ErrNobody) || errors.Is(err, errUnread) || err == nil && !every {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		has, err := there(may, as, keys)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			if !named(has, key) {
				lacking = append(lacking, key)
			}
		}
	}
	return lacking, nil
}

func (p *ProjectsAnswer) judge(*module.Definition) error {
	return judgeKeys("project", p.Projects, p.of, p.Refused)
}

// judgeKeys holds the keys that a program says are there to those it was asked about.
func judgeKeys(what string, there, of []string, refused *Refused) error {
	if refused != nil {
		return refused.judge()
	}
	if there == nil {
		// A PROGRAM THAT SAYS NOTHING OF THEM would have every one missing.
		return fmt.Errorf("has no %ss: name those of the keys that are there, or none in an empty list", what)
	}
	for _, key := range there {
		if !named(of, key) {
			return fmt.Errorf("names the %s %q, which is none that was asked about", what, Said(key))
		}
	}
	return nil
}

func named(keys []string, key string) bool {
	return slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, key) })
}
