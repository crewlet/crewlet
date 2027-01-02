package engine

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"slices"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
)

// reportCompanyAdvisories logs every advisory the applied revision raises
// ([config.Company.AdvisoryWarnings], [BoxCredentialWarnings]) as a
// config_advisory line at WARN, in the document's order.
//
// AT APPLY, on every node ([reportDanglingRefs] has why): a company seeded
// from `-company` or `-import-company` is answered to nobody, so this is its
// only report. Only the company's own advisories: dangling references,
// admission rules and Tier A warnings each log under their own name
// ([Engine.warnTiers]), and repeating them here would warn twice about one fact.
//
// The fields are `crewlet run`'s Tier A advisories' (`config` names the tier,
// so one query finds both), plus the revision, the epoch, and the seat or unit.
func reportCompanyAdvisories(ctx context.Context, logger *slog.Logger,
	target coord.Activation, cfg *config.Company,
) {
	for _, w := range slices.Concat(cfg.AdvisoryWarnings(), BoxCredentialWarnings(cfg)) {
		attrs := []slog.Attr{
			slog.String("config", "company"),
			slog.String("revision", target.RevisionID),
			slog.Int64("epoch", target.Epoch),
			slog.String("path", w.Path),
			slog.String("detail", w.Message),
		}
		if w.Seat != "" {
			attrs = append(attrs, slog.String("seat", w.Seat))
		}
		if w.Unit != "" {
			attrs = append(attrs, slog.String("unit", w.Unit))
		}
		logger.LogAttrs(ctx, slog.LevelWarn, "config_advisory", attrs...)
	}
}

// bridgeGap is a cell this company's executors launch in whose boxes reach none
// of their agents' tools from this node, why, and what to set so they do.
type bridgeGap struct {
	cell config.Placement
	// seat is the first seat whose executor launches in the cell, and
	// seats how many do.
	seat  string
	seats int
	fix   string
	why   error
}

// bridgeGaps is every cell the company's executors launch in whose boxes
// reach none of their tools, by outOfReach ([Engine.toolsOutOfReach]).
//
// The cells are [config.Company.SeatBoxes]', not the catalogue's default
// alone: a fallback member's `run_in` is launched in too, and is the one an
// operator forgets.
func bridgeGaps(cfg *config.Company, outOfReach func(config.Placement) (fix string, why error)) []bridgeGap {
	var gaps []bridgeGap
	at := map[config.Placement]int{}
	for box := range cfg.SeatBoxes() {
		if box.Cell == "" {
			continue
		}
		// One box per seat per cell, so a cell seen again is another seat.
		if i, seen := at[box.Cell]; seen {
			gaps[i].seats++
			continue
		}
		if fix, why := outOfReach(box.Cell); why != nil {
			at[box.Cell] = len(gaps)
			gaps = append(gaps, bridgeGap{cell: box.Cell, seat: box.Seat.Handle, seats: 1, fix: fix, why: why})
		}
	}
	return gaps
}

// reportBridgeGaps logs, at WARN, one executor_bridge_unreachable line per cell
// [bridgeGaps] finds for c.
//
// ONCE A COMPANY AND CELL, from the probe that follows its apply, not per turn:
// every launch in such a cell is refused with the same fix (the refusal stays —
// a run that cannot call a tool must not start), and a line per turn buries it.
// NOT BEFORE THE FLEET'S OWN ADDRESS WAS ASKED FOR, where the cell waits on it
// alone ([mcpbridge.ErrNotAsked]). ONLY ON A NODE THAT RUNS SEATS: no other node
// launches a run, so the line there would be about its peers' runs.
func (e *Engine) reportBridgeGaps(ctx context.Context, c *Company) {
	if c == nil || c.Config == nil || !e.profile.RunsSeats() {
		return
	}
	if e.reach.saidOf != c {
		e.reach.saidOf, e.reach.said = c, map[config.Placement]bool{}
	}
	for _, gap := range bridgeGaps(c.Config, e.toolsOutOfReach) {
		if e.reach.said[gap.cell] || errors.Is(gap.why, mcpbridge.ErrNotAsked) {
			continue
		}
		e.reach.said[gap.cell] = true
		log.WarnContext(ctx, "executor_bridge_unreachable", "cell", string(gap.cell), "seat", gap.seat,
			"seats", gap.seats, "error", gap.why.Error(), "detail", "every executor run this node launches in the "+
				string(gap.cell)+" cell is refused. "+gap.fix)
	}
}

// reportContainerReach logs [ContainerReachWarnings] for the applied revision
// against this node's Tier A and host, as config_advisory lines at WARN: at
// apply, because only this node knows both halves (its bind and the company's
// cells). `config` names the tier the remedy is written in.
func reportContainerReach(ctx context.Context, logger *slog.Logger,
	target coord.Activation, boot *config.Bootstrap, cfg *config.Company,
) {
	for _, w := range ContainerReachWarnings(boot, cfg, runtime.GOOS) {
		logger.LogAttrs(ctx, slog.LevelWarn, "config_advisory",
			slog.String("config", "bootstrap"),
			slog.String("revision", target.RevisionID),
			slog.Int64("epoch", target.Epoch),
			slog.String("path", w.Path),
			slog.String("detail", w.Message))
	}
}
