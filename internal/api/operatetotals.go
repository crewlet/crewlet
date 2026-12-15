package api

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/usage"
)

// OperateUsageTotals is GET /operate/v1/usage/totals: the company's usage
// since its epoch began, every data node, seat and person summed, and each
// agent's busy seconds by its seat's derived id. It names no person or model.
type OperateUsageTotals struct {
	Source     string         `json:"source"`
	Epoch      string         `json:"epoch"`
	ObservedAt time.Time      `json:"observed_at"`
	Meters     []OperateMeter `json:"meters"`
	// Agents is every agent's busy seconds, by id, at most
	// [coord.MaxUsageAgents]; AgentsElided how many more the estate holds,
	// whose seconds are in `busy_seconds` alone (ADR-0207).
	Agents       []OperateAgent `json:"agents"`
	AgentsElided int            `json:"agents_elided"`
}

// OperateAgent is one agent's busy seconds since the epoch began.
type OperateAgent struct {
	AgentID     string `json:"agent_id"`
	BusySeconds int64  `json:"busy_seconds"`
}

// OperateMeter is one meter's total.
type OperateMeter struct {
	Name  string `json:"name"`
	Total int64  `json:"total"`
}

// The meters the totals count, every one listed on every answer.
const (
	MeterAgentRuns       = "agent_runs"
	MeterBusySeconds     = "busy_seconds"
	MeterComputeSeconds  = "compute_seconds"
	MeterLLMInputTokens  = "llm_input_tokens"
	MeterLLMOutputTokens = "llm_output_tokens"
	MeterToolCalls       = "tool_calls"

	// The kubernetes boxes' meters (ADR-0197): box time in seconds, CPU in
	// millicore-seconds and memory in MiB-seconds above the default box
	// size, and the storage their homes held in GiB-seconds.
	MeterBoxSeconds            = "box_seconds"
	MeterBoxCPUAboveDefault    = "box_cpu_above_default_millicore_seconds"
	MeterBoxMemoryAboveDefault = "box_memory_above_default_mib_seconds"
	MeterBoxHomeStorage        = "box_home_gib_seconds"
)

// usageTotalsAttempts bounds the compare-and-set on the epoch's high-water
// mark: a lost one is another node's answer landing between this one's read
// and write, so eight is eight answers racing one before this one says 503.
const usageTotalsAttempts = 8

// usageTotalsBackoff is the step of the jittered wait after a lost
// compare-and-set (up to the step times the attempts so far): racing answers
// land a store round trip apart, a few milliseconds, and the jitter parts them.
const usageTotalsBackoff = 5 * time.Millisecond

// meterTotals is a copy's meters by name; compute_seconds is the seat time in
// whole seconds, rounded down, and busy_seconds the sum of its agents'
// ([agentSeconds]).
func meterTotals(m usage.Meters) map[string]int64 {
	var busy int64
	for _, s := range agentSeconds(m.Agents) {
		busy += s
	}
	return map[string]int64{
		MeterAgentRuns:       m.AgentRuns,
		MeterBusySeconds:     busy,
		MeterComputeSeconds:  m.BusyMS / 1000,
		MeterLLMInputTokens:  m.InputTokens,
		MeterLLMOutputTokens: m.OutputTokens,
		MeterToolCalls:       m.ToolCalls,
	}
}

// agentSeconds is a copy's working time per agent in whole seconds, each
// rounded down, so the agents sum to busy_seconds exactly.
func agentSeconds(ms map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(ms))
	for id, v := range ms {
		out[id] = v / 1000
	}
	return out
}

// keptAgents is agents held to [coord.MaxUsageAgents], the largest totals
// kept (ties by id), and how many it left out.
func keptAgents(agents map[string]int64) (map[string]int64, int) {
	if len(agents) <= coord.MaxUsageAgents {
		return agents, 0
	}
	ids := slices.Collect(maps.Keys(agents))
	slices.SortFunc(ids, func(a, b string) int { return cmp.Or(cmp.Compare(agents[b], agents[a]), cmp.Compare(a, b)) })
	kept := make(map[string]int64, coord.MaxUsageAgents)
	for _, id := range ids[:coord.MaxUsageAgents] {
		kept[id] = agents[id]
	}
	return kept, len(ids) - coord.MaxUsageAgents
}

// operateAgents lists agents sorted by id.
func operateAgents(agents map[string]int64) []OperateAgent {
	out := make([]OperateAgent, 0, len(agents))
	for _, id := range slices.Sorted(maps.Keys(agents)) {
		out = append(out, OperateAgent{AgentID: id, BusySeconds: agents[id]})
	}
	return out
}

// boxMeterTotals is the box meter's figures, each in whole seconds rounded
// down once summed, and the box home meter's total in GiB-seconds, by name.
func boxMeterTotals(f coord.BoxMeterFigures, homeGiBSeconds int64) map[string]int64 {
	return map[string]int64{
		MeterBoxSeconds:            f.BoxMS / 1000,
		MeterBoxCPUAboveDefault:    f.CPUMilliMS / 1000,
		MeterBoxMemoryAboveDefault: f.MemoryMiBMS / 1000,
		MeterBoxHomeStorage:        homeGiBSeconds,
	}
}

// operateMeters lists totals sorted by name.
func operateMeters(totals map[string]int64) []OperateMeter {
	out := make([]OperateMeter, 0, len(totals))
	for name, total := range totals {
		out = append(out, OperateMeter{Name: name, Total: total})
	}
	slices.SortFunc(out, func(a, b OperateMeter) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// below reports a meter the copy holds less of than the mark, among the
// meters the copy counts: one only a newer build counts is no evidence.
func below(seen, held map[string]int64) bool {
	for name, total := range seen {
		if mark, ok := held[name]; ok && total < mark {
			return true
		}
	}
	return false
}

// settleUsageTotals is what an answer from a copy and the box meter makes of
// the epoch's high-water mark (ADR-0190, ADR-0197, ADR-0207): the next mark,
// how many agents it left out, whether it must be written, and whether either
// proves the totals went back, which mints a new epoch. boxes must be read
// after mark: the box meter's figures only grow and are read from the store's
// leader, so any below the mark prove the store lost them. Each agent's total
// is kept as a meter's is; busy_seconds is the sum of every agent's, listed
// or left out, and never below the mark's.
func settleUsageTotals(mark coord.UsageTotalsMark, copied usage.Totals, boxes map[string]int64, now time.Time) (
	next coord.UsageTotalsMark, elided int, write, wentBack bool) {

	seen, at := meterTotals(copied.Meters), copied.At
	seenAgents := agentSeconds(copied.Agents)
	answered := maps.Clone(seen)
	maps.Copy(answered, boxes)
	if mark.Totals == nil {
		next = mark
		next.Totals, next.Generation, next.Sequence = answered, at.Generation, at.Seq
		next.Agents, elided = keptAgents(seenAgents)
		return next, elided, true, false
	}
	// A COPY AT OR PAST THE MARK'S POSITION holds every record the mark's
	// totals were read from, so holding less proves those records are gone.
	if (at.Generation == mark.Generation && at.Seq >= mark.Sequence &&
		(below(seen, mark.Totals) || below(seenAgents, mark.Agents))) || below(boxes, mark.Totals) {
		next = coord.MintUsageTotalsSeries(now).Epoch
		next.Totals, next.Generation, next.Sequence = answered, at.Generation, at.Seq
		next.Agents, elided = keptAgents(seenAgents)
		next.Version = mark.Version
		return next, elided, true, true
	}
	next = mark
	next.Totals = maps.Clone(mark.Totals)
	// EVERY AGENT JOINED WITH THE MARK FIRST, so busy_seconds sums the
	// agents as answered.
	joined := maps.Clone(mark.Agents)
	if joined == nil {
		joined = map[string]int64{}
	}
	for id, total := range seenAgents {
		joined[id] = max(joined[id], total)
	}
	var busy int64
	for _, total := range joined {
		busy += total
	}
	answered[MeterBusySeconds] = busy
	for name, total := range answered {
		if total > next.Totals[name] {
			next.Totals[name], write = total, true
		}
	}
	next.Agents, elided = keptAgents(joined)
	if !maps.Equal(next.Agents, mark.Agents) && len(next.Agents)+len(mark.Agents) > 0 {
		write = true
	}
	if !write {
		return mark, elided, false, false
	}
	// THE MARK'S POSITION IS ITS NEWEST CONTRIBUTOR'S, so any copy at or past
	// it holds at least every total the mark does.
	if (at.Generation == mark.Generation && at.Seq > mark.Sequence) ||
		(at.Generation > mark.Generation && !below(seen, mark.Totals) && !below(seenAgents, mark.Agents)) {
		next.Generation, next.Sequence = at.Generation, at.Seq
	}
	return next, elided, true, false
}

// serveOperateUsageTotals answers the larger, meter by meter, of this node's
// copy and the epoch's largest answered totals, raising those first, or 503
// while it can read either not at all: never a partial body.
func (a *App) serveOperateUsageTotals(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	unavailable := func(what string, err error) {
		writeQueryError(w, r, "operate usage totals", fmt.Errorf("%w: %s: %w", queries.ErrUnavailable, what, err))
	}
	for attempt := range usageTotalsAttempts {
		series, err := a.operate.Totals.AgreeUsageTotals(ctx, coord.MintUsageTotalsSeries(a.now()))
		if err != nil {
			unavailable("the usage totals series", err)
			return
		}
		copied, err := a.sources.UsageTotals(ctx)
		if err != nil {
			unavailable("the usage totals", err)
			return
		}
		// THE BOX METER AFTER THE SERIES, so it holds at least every box
		// figure the mark was raised to.
		var boxes coord.BoxMeterFigures
		var homes int64
		if a.operate.Boxes != nil {
			if boxes, err = coord.BoxMeterTotals(ctx, a.operate.Boxes); err != nil {
				unavailable("the box meter", err)
				return
			}
			if homes, err = coord.BoxHomeMeterTotal(ctx, a.operate.Boxes); err != nil {
				unavailable("the box home meter", err)
				return
			}
		}
		next, elided, write, wentBack := settleUsageTotals(series.Epoch, copied, boxMeterTotals(boxes, homes),
			a.now())
		if write {
			var landed bool
			if next, landed, err = a.operate.Totals.SetUsageTotalsEpoch(ctx, next); err != nil {
				unavailable("the usage totals' high-water mark", err)
				return
			}
			if !landed {
				wait := time.NewTimer(rand.N(usageTotalsBackoff * time.Duration(attempt+1)))
				select {
				case <-ctx.Done():
					wait.Stop()
					unavailable("the usage totals' high-water mark", ctx.Err())
					return
				case <-wait.C:
				}
				continue
			}
		}
		if wentBack {
			log.WarnContext(r.Context(), "operate_usage_totals_went_back", "epoch", series.Epoch.Value, "minted", next.Value,
				"position", copied.At.String(), "detail", "this node's usage copy has applied the log past "+
					"the position the epoch's largest totals were read at and holds less, or the box meter "+
					"holds less than the epoch's largest totals, so the totals went back (a restore that kept "+
					"the epoch); a new epoch begins at what the copy and the box meter hold")
		}
		writeJSON(w, http.StatusOK, OperateUsageTotals{Source: series.Source.Value, Epoch: next.Value,
			ObservedAt: a.now().UTC(), Meters: operateMeters(next.Totals), Agents: operateAgents(next.Agents),
			AgentsElided: elided})
		return
	}
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, 1, httpjson.Detail{
		"detail": "the usage totals' high-water mark moved under every attempt to raise it; ask again"})
}
