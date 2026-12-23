package engine

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// WHAT THIS NODE KNOWS ABOUT ITS MODELS, as its status record publishes it: one
// row per entry of the active revision, from the entry's sign-in [harness.Plan]
// (sit-out, last answer, last failure, limit windows), the provider park and the
// login watcher.
//
// On the status record for the reason [coord.NodeStatusRecord.MCP] is: this is
// the node's own memory, and one listing of the records answers the Models page
// for the fleet, with no per-node fan-out and its partial answers.
//
// Read within a pass of the record's writer: every input is in memory, the
// sign-in route reads the login's files, and nothing here runs a process.

// modelStatus is this node's model rows, nil for a node that runs no model.
func (e *Engine) modelStatus(ctx context.Context) []coord.ModelStatus {
	c := e.Company()
	if c == nil || c.Config == nil || c.Models == nil || len(c.Config.Providers.LLM) == 0 {
		return nil
	}
	parked := e.parkedByEntry()
	now := e.now()
	homes, running := e.fleetHomes(now), e.fleetRunning(now)
	keys := slices.Sorted(maps.Keys(c.Config.Providers.LLM))
	rows := make([]coord.ModelStatus, 0, len(keys))
	for _, key := range keys {
		row := coord.ModelStatus{Key: key, SignIn: "none", Parked: parked[key], ParkedCount: len(parked[key]),
			Homes: homes[key], Running: running[key]}
		for _, p := range row.Parked {
			if row.ParkedSince.IsZero() || p.Since.Before(row.ParkedSince) {
				row.ParkedSince = p.Since
			}
		}
		if len(row.Parked) > 0 {
			row.ParkedFor = now.Sub(row.ParkedSince)
		}
		provider, ok := c.Models.Provider(key)
		if !ok {
			rows = append(rows, row)
			continue
		}
		agent, isHarness := provider.(*harness.Provider)
		if !isHarness {
			rows = append(rows, row)
			continue
		}
		row.Plan = agent.SignInID().Short()
		route, resolves := agent.SignInRoute(ctx)
		row.SignIn, row.Resolves = string(route), resolves
		// THE VERDICT A FLEET'S PICK READS ([harness.Provider.KnownUnready]), kept
		// current on this pass's context so the pick itself waits on nothing.
		_ = agent.Unready(ctx)
		state := agent.Plan().State(now)
		row.SittingOut = sitOutFor(state, agent.ModelArgument(), now)
		row.LastAnswer = state.LastAnswer
		// A TEST'S ANSWER stands for the model's own until a call of its own is heard.
		if v := e.verifiedAt(key, now); v.After(row.LastAnswer) {
			row.LastAnswer = v
		}
		if !row.LastAnswer.IsZero() {
			row.AnsweredAgo = ago(row.LastAnswer, now)
		}
		if f := state.LastFailure; f != nil {
			row.LastFailure = &coord.ModelFailure{Kind: f.Kind.String(), At: f.At, Ago: ago(f.At, now), Said: f.Said}
		}
		row.HostLogin = e.hostLoginOf(key)
		row.Limits = limitsAt(state.Limits, now)
		rows = append(rows, row)
	}
	return rows
}

// sitOutFor is the window an entry on model sits out: the plan-wide one, which
// holds every model, else the one scoped to the entry's own model argument; a
// window scoped to another model does not hold this entry. Its time left is
// as of now, the state's instant, which every reader carries from the row's
// stamp ([coord.ModelStatus.SitOutLeft]).
func sitOutFor(state harness.PlanState, model string, now time.Time) *coord.ModelSitOut {
	for _, out := range state.SittingOut {
		if out.Model != "" && out.Model != model {
			continue
		}
		return &coord.ModelSitOut{Until: out.Until, ResetsAt: out.ResetsAt, Since: out.Since,
			Left: out.Until.Sub(now), Window: string(out.Window), Of: out.Of, Said: out.Said}
	}
	return nil
}

// EVERY WINDOW A SIGN-IN KEEPS FITS ITS ROW, the name of the models it is of
// whole, or this does not compile.
const (
	_ = uint(coord.MaxModelLimits - harness.MaxLimits)
	_ = uint(coord.MaxModelLimitModelBytes - harnessprofile.MaxLimitModelBytes)
)

// limitsAt is a plan's windows on the wire as of now, the state's instant:
// each reading's age and what is left of its window then, which every reader
// carries from the row's stamp ([coord.ModelStatus.LimitAge],
// [coord.ModelStatus.LimitLeft]), as [sitOutFor] does a sit-out's. Only the
// readings this node made: one heard from another node is that node's to
// publish, and published here it would come back to it restated
// ([harness.Limit.Heard]).
func limitsAt(limits []harness.Limit, now time.Time) []coord.ModelLimit {
	var out []coord.ModelLimit
	for _, l := range limits {
		if l.Heard {
			continue
		}
		row := coord.ModelLimit{Window: string(l.Window), Hours: l.Hours, Model: l.Model, State: string(l.State),
			Used: l.Used, ResetsAt: l.ResetsAt, Seen: l.Seen, SeenAgo: ago(l.Seen, now), Read: l.Read}
		if !l.ResetsAt.IsZero() {
			in := l.ResetsAt.Sub(now)
			row.ResetsIn = &in
		}
		out = append(out, row)
	}
	return out
}

// ago is how long before now this node's own instant t was, never negative.
func ago(t, now time.Time) time.Duration { return max(now.Sub(t), 0) }

// fleetHomes is every seat job's LLM fleet home this node keeps, under the
// member it names, the most recent first, each aged as of now: what the
// status record's model rows publish ([coord.ModelStatus.Homes]).
func (e *Engine) fleetHomes(now time.Time) map[string][]coord.FleetHome {
	out := map[string][]coord.FleetHome{}
	if e.ledger == nil {
		return out
	}
	for _, h := range e.ledger.Homes() {
		out[h.Member] = append(out[h.Member], coord.FleetHome{Fleet: h.Fleet, Subject: h.Subject,
			Job: h.Job.Job, At: h.At, Ago: ago(h.At, now)})
	}
	return out
}

// fleetRunning is every job's work in flight on this node, under the entry it
// runs on, the longest running first, each aged as of now
// ([coord.ModelStatus.Running]).
func (e *Engine) fleetRunning(now time.Time) map[string][]coord.FleetRunning {
	out := map[string][]coord.FleetRunning{}
	if e.ledger == nil {
		return out
	}
	for _, r := range e.ledger.Running() {
		out[r.Member] = append(out[r.Member], coord.FleetRunning{Fleet: r.Fleet, Subject: r.Subject,
			Job: r.Job.Job, Since: r.Since, Ago: ago(r.Since, now)})
	}
	return out
}
