package queries

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT EACH NODE'S MACHINE DID, for thirty days, a node that is gone included: off the
// advisor log, which one node writes it to for all of them. Apart from `fleet`, which
// says what each does now and is answered where that log can't be read.

// MachineLog is the advisor log's reads of what the machines did, this node's copy or a
// data node's.
type MachineLog interface {
	MachineHistories(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.MachineKept, int, error)
	MachineHistory(ctx context.Context, q advisordomain.MachineQuery,
		fresh statelog.Freshness) (advisordomain.MachineHistory, bool, error)
}

// MachineStretch is from when until when what a machine did is kept.
type MachineStretch struct {
	From  time.Time `json:"from"`
	Until time.Time `json:"until"`
}

// MachineKept is a node whose machine has a history, and from when until when it does.
type MachineKept struct {
	Node string `json:"node"`
	MachineStretch
}

// MachineHistories is every node whose machine has a history, the last heard of first:
// Total counts them where there are more than one answer lists.
type MachineHistories struct {
	Nodes []MachineKept `json:"nodes"`
	Total int           `json:"total"`
}

// MachineHistory is a stretch of one machine's history, in steps of StepSeconds. A step
// with no reading is left out: At says which are there.
type MachineHistory struct {
	Node        string    `json:"node"`
	From        time.Time `json:"from"`
	Until       time.Time `json:"until"`
	StepSeconds int64     `json:"step_seconds"`
	// Kept is all there is of this machine, however much of it this stretch shows.
	Kept MachineStretch `json:"kept"`
	machine.History
}

// defaultMachinePoints is how many points a history has at the most where a caller names
// none: a chart's width in places a pointer can tell apart, and a step a person would
// say for each window (a minute, ten, an hour, four hours).
const defaultMachinePoints = 180

// machineHistories answers `machine_histories`.
func (s Sources) machineHistories(ctx context.Context, _ Params) (any, error) {
	kept, total, err := s.Machines.MachineHistories(ctx, advisorFresh)
	if err != nil {
		return nil, machinesUnreadable(err)
	}
	out := MachineHistories{Nodes: make([]MachineKept, len(kept)), Total: total}
	for i, k := range kept {
		out.Nodes[i] = MachineKept{Node: k.Node, MachineStretch: MachineStretch{From: k.From, Until: k.Until}}
	}
	return out, nil
}

// machineHistory answers `machine_history`: the `window=` of what `node=`'s machine did
// that ends at `until=`, in `points=` steps at the most.
func (s Sources) machineHistory(ctx context.Context, p Params) (any, error) {
	node := strings.TrimSpace(p.String("node"))
	if node == "" {
		return nil, badParams("node", node, nil)
	}
	window := advisordomain.MachineDay
	if raw := p.String("window"); raw != "" {
		window = advisordomain.MachineWindow(raw)
	}
	if !window.Valid() {
		return nil, badParams("window", string(window), names(advisordomain.MachineWindows))
	}
	until, err := instantParam(p, "until")
	if err != nil {
		return nil, err
	}
	points := defaultMachinePoints
	if p.Has("points") {
		n, whole := p.WholeInt("points")
		if !whole || n < advisordomain.MinMachinePoints || n > advisordomain.MaxMachinePoints {
			return nil, badParams("points", p.String("points"), []string{"a whole number from " +
				strconv.Itoa(advisordomain.MinMachinePoints) + " to " + strconv.Itoa(advisordomain.MaxMachinePoints)})
		}
		points = int(n)
	}
	h, found, err := s.Machines.MachineHistory(ctx,
		advisordomain.MachineQuery{Node: node, Window: window, Until: until, Points: points}, advisorFresh)
	switch {
	case errors.Is(err, advisordomain.ErrInvalid):
		return nil, fmt.Errorf("%w: %s", ErrBadParams, advisordomain.Sentence(err))
	case err != nil:
		return nil, machinesUnreadable(err)
	case !found:
		return nil, &NotFound{Reason: "machine_history", Detail: "Nothing is kept of a node called " + strconv.Quote(node) +
			". What a node's machine did is kept from a minute or two after it's first measured, for 30 days."}
	}
	return MachineHistory{Node: node, From: h.From, Until: h.Until, StepSeconds: int64(h.Step / time.Second),
		Kept: MachineStretch{From: h.Kept.From, Until: h.Kept.Until}, History: machine.HistoryOf(h.Steps)}, nil
}

// machinesUnreadable is a read of the machines' history that failed, said as this node's
// condition.
func machinesUnreadable(err error) error {
	return fmt.Errorf("%w: what the machines did could not be read: %w", ErrUnavailable, err)
}
