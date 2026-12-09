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
// since its epoch began, every data node, seat and person summed. It names no
// seat, person or model.
type OperateUsageTotals struct {
	Source     string         `json:"source"`
	Epoch      string         `json:"epoch"`
	ObservedAt time.Time      `json:"observed_at"`
	Meters     []OperateMeter `json:"meters"`
}

// OperateMeter is one meter's total.
type OperateMeter struct {
	Name  string `json:"name"`
	Total int64  `json:"total"`
}

// The meters the totals count, every one listed on every answer.
const (
	MeterAgentRuns       = "agent_runs"
	MeterComputeSeconds  = "compute_seconds"
	MeterLLMInputTokens  = "llm_input_tokens"
	MeterLLMOutputTokens = "llm_output_tokens"
	MeterToolCalls       = "tool_calls"

	// The kubernetes boxes' meters (ADR-0197): box time in seconds, and CPU
	// in millicore-seconds and memory in MiB-seconds above the default box
	// size.
	MeterBoxSeconds            = "box_seconds"
	MeterBoxCPUAboveDefault    = "box_cpu_above_default_millicore_seconds"
	MeterBoxMemoryAboveDefault = "box_memory_above_default_mib_seconds"
)

// usageTotalsAttempts bounds the compare-and-set on the epoch's high-water
// mark: a lost one is another node's answer landing between this one's read
// and write, so eight is eight answers racing one before this one says 503.
const usageTotalsAttempts = 8

// usageTotalsBackoff is the step of the jittered wait after a lost
// compare-and-set (up to the step times the attempts so far): racing answers
// land a store round trip apart, a few milliseconds, and the jitter parts them.
const usageTotalsBackoff = 5 * time.Millisecond

// meterTotals is a copy's meters by name; compute_seconds is the busy time in
// whole seconds, rounded down.
func meterTotals(m usage.Meters) map[string]int64 {
	return map[string]int64{
		MeterAgentRuns:       m.AgentRuns,
		MeterComputeSeconds:  m.BusyMS / 1000,
		MeterLLMInputTokens:  m.InputTokens,
		MeterLLMOutputTokens: m.OutputTokens,
		MeterToolCalls:       m.ToolCalls,
	}
}

// boxMeterTotals is the box meter's figures by name, each in whole seconds,
// rounded down once summed.
func boxMeterTotals(f coord.BoxMeterFigures) map[string]int64 {
	return map[string]int64{
		MeterBoxSeconds:            f.BoxMS / 1000,
		MeterBoxCPUAboveDefault:    f.CPUMilliMS / 1000,
		MeterBoxMemoryAboveDefault: f.MemoryMiBMS / 1000,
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
// the epoch's high-water mark (ADR-0190, ADR-0197): the next mark, whether it
// must be written, and whether either proves the totals went back, which mints
// a new epoch. boxes must be read after mark: the box meter's figures only
// grow and are read from the store's leader, so any below the mark prove the
// store lost them.
func settleUsageTotals(mark coord.UsageTotalsMark, copied usage.Totals, boxes map[string]int64, now time.Time) (
	next coord.UsageTotalsMark, write, wentBack bool) {

	seen, at := meterTotals(copied.Meters), copied.At
	answered := maps.Clone(seen)
	maps.Copy(answered, boxes)
	if mark.Totals == nil {
		next = mark
		next.Totals, next.Generation, next.Sequence = answered, at.Generation, at.Seq
		return next, true, false
	}
	// A COPY AT OR PAST THE MARK'S POSITION holds every record the mark's
	// totals were read from, so holding less proves those records are gone.
	if (at.Generation == mark.Generation && at.Seq >= mark.Sequence && below(seen, mark.Totals)) ||
		below(boxes, mark.Totals) {
		next = coord.MintUsageTotalsSeries(now).Epoch
		next.Totals, next.Generation, next.Sequence = answered, at.Generation, at.Seq
		next.Version = mark.Version
		return next, true, true
	}
	next = mark
	next.Totals = maps.Clone(mark.Totals)
	for name, total := range answered {
		if total > next.Totals[name] {
			next.Totals[name], write = total, true
		}
	}
	if !write {
		return mark, false, false
	}
	// THE MARK'S POSITION IS ITS NEWEST CONTRIBUTOR'S, so any copy at or past
	// it holds at least every total the mark does.
	if (at.Generation == mark.Generation && at.Seq > mark.Sequence) ||
		(at.Generation > mark.Generation && !below(seen, mark.Totals)) {
		next.Generation, next.Sequence = at.Generation, at.Seq
	}
	return next, true, false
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
		if a.operate.Boxes != nil {
			if boxes, err = coord.BoxMeterTotals(ctx, a.operate.Boxes); err != nil {
				unavailable("the box meter", err)
				return
			}
		}
		next, write, wentBack := settleUsageTotals(series.Epoch, copied, boxMeterTotals(boxes), a.now())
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
			ObservedAt: a.now().UTC(), Meters: operateMeters(next.Totals)})
		return
	}
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, 1, httpjson.Detail{
		"detail": "the usage totals' high-water mark moved under every attempt to raise it; ask again"})
}
