package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/check"
)

// Probes are the vendor probes the company's credentials hold, each with what
// runs it as the engine reads that integration; nil offers none, and a plan's
// vendor probe is refused as held by no credential.
type Probes func(ctx context.Context) (check.Probes, map[string]check.Prober)

// planCheckGap is the least time between two runs of one step's check by one
// person: a vendor probe spends the integration's allowance, and a second
// press inside it answers what the first did.
const planCheckGap = 10 * time.Second

// routeReader reads an engine route as the person, through the turn's or the
// plan route's grant.
type routeReader struct {
	dispatcher exec.Dispatcher
	read       exec.Grant
}

// Get implements [check.RouteReader].
func (r routeReader) Get(ctx context.Context, path string) ([]byte, error) {
	resp, err := r.dispatcher.Do(ctx, r.read, exec.Request{Method: http.MethodGet, Path: path})
	switch {
	case err != nil:
		return nil, err
	case !cards.Permitted(resp.Status):
		return nil, fmt.Errorf("the route answered %d", resp.Status)
	}
	return resp.Body, nil
}

// specOf decodes a plan step's check, every field one its kind takes.
func specOf(raw map[string]any) (check.Spec, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return check.Spec{}, err
	}
	var s check.Spec
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return check.Spec{}, fmt.Errorf("%w: %w", check.ErrInvalid, err)
	}
	return s, nil
}

// canonical is s as a step stores it.
func canonical(s check.Spec) map[string]any {
	b, _ := json.Marshal(s)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

// Check implements [plan.Binder]: a check of one of the kinds a plan runs as
// the person, held to the routes the API documents, the integration's
// requirements, the probes the company's credentials hold, its values and its
// public hosts.
func (b *binder) Check(ctx context.Context, raw map[string]any) (map[string]any, error) {
	s, err := specOf(raw)
	if err != nil {
		return nil, err
	}
	switch {
	case s.Kind == check.KindAgent:
		return nil, fmt.Errorf("an agent's check is asked on a work item; say in verify who " +
			"will confirm it")
	case s.Cond.Op == check.OpChanged:
		return nil, fmt.Errorf("a change is watched, not checked once; check what it should become")
	}
	bounds := b.s.t.svc.checkBounds(ctx, b.s.t.read, s.Integration)
	values := map[string]map[string][]string{}
	if s.Integration != "" {
		values[s.Integration] = b.valuesOf(ctx, s.Integration)
	}
	bounds.Values = values
	if err := s.Validate(bounds); err != nil {
		return nil, err
	}
	return canonical(s), nil
}

// checkBounds are what a plan's check is held to for the person reading
// through read: kind's requirements, the routes the API documents, the probes
// held and the company's public hosts. Values are the caller's.
func (s *Service) checkBounds(ctx context.Context, read exec.Grant, kind string) check.Bounds {
	b := check.Bounds{Route: s.documentedRead, Requirements: map[string][]string{}}
	if kind != "" {
		if resp, err := s.dispatcher.Do(ctx, read, catalog.SetupRead(kind)); err == nil && resp.Status == http.StatusOK {
			var setup plan.Setup
			if json.Unmarshal(resp.Body, &setup) == nil {
				for _, r := range setup.Requirements {
					b.Requirements[kind] = append(b.Requirements[kind], r.Field)
				}
			}
		}
	}
	if s.probes != nil {
		b.Probes, _ = s.probes(ctx)
	}
	c, _ := s.company()
	b.Hosts = check.HostsOf(c, nil, nil)
	return b
}

// documentedRead reports whether pattern is a GET route of the API's table.
func (s *Service) documentedRead(pattern string) bool {
	t, ok := s.catalogue.(interface{ Table() *catalog.RouteTable })
	if !ok || t.Table() == nil {
		return false
	}
	r, found := t.Table().Lookup(pattern)
	return found && r.Method() == http.MethodGet
}

// runCheck makes a plan step's check once as the person reading through
// read, answered in the plan's words.
func (s *Service) runCheck(ctx context.Context, read exec.Grant, step wire.PlanStep) (wire.PlanCheck, error) {
	spec, err := specOf(step.CheckSpec)
	if err != nil {
		return wire.PlanCheck{}, err
	}
	env := check.Env{Routes: routeReader{dispatcher: s.dispatcher, read: read}, Now: s.now}
	if s.probes != nil {
		env.Probes, env.Probers = s.probes(ctx)
	}
	c, _ := s.company()
	env.Hosts = check.HostsOf(c, nil, nil)
	result, err := check.Evaluate(ctx, spec, env, nil)
	if err != nil && result.Outcome == "" {
		return wire.PlanCheck{}, err
	}
	outcome := map[check.Outcome]wire.PlanCheckOutcome{check.OutcomePassed: wire.PlanCheckDone,
		check.OutcomeFailed: wire.PlanCheckMissing}[result.Outcome]
	if outcome == "" {
		outcome = wire.PlanCheckUnchecked
	}
	return wire.PlanCheck{Outcome: outcome, Said: result.Said, At: s.now().UTC().Format(time.RFC3339)}, nil
}
