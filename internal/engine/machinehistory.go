package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT EVERY NODE'S MACHINE DID IS KEPT BY ONE NODE AT A TIME (advisordomain, "What a
// machine did"). It counts each node's newest reading (machine.go) into that node's
// minute, and writes the minute of them all once it is over: so a node that died is in
// the minute it died in, which it could not have written. What is lost is this node's
// to lose: the minute it was counting when it went, and what was read until a peer
// took the duty.

// machineHistoryDutyName is the fleet singleton that counts, on the `worker:{duty}`
// lease ([Engine.workerDuty]). Two holders keep a minute once: its operation is derived
// from it.
const machineHistoryDutyName = "machine-history"

// machineHistoryDutyTTL is three passes, the ratio every singleton here uses: a pass
// comes as often as a node measures its machine.
const machineHistoryDutyTTL = 3 * coord.ReconcileInterval

// maxUnkeptMinutes is how many records wait here for a log that takes none: an hour's,
// of a fleet one record holds the machines of.
const maxUnkeptMinutes = 60

// machineHistory is the minute this node is counting, while it holds the duty, and
// those before it the log has yet to take.
type machineHistory struct {
	claim  schedule.DutyFunc // nil on a node with no fleet, which always holds it
	rows   func(context.Context) ([]coord.NodeStatusRecord, error)
	writes func() (estate.AdvisorWriter, bool)
	now    func() time.Time // the fleet's time

	// minute is the one being counted, and did what each node's machine did in it.
	minute time.Time
	did    map[string]machine.Summary
	// counted is when each node's newest reading counted was taken, by its own clock,
	// so that one read twice is counted once.
	counted map[string]time.Time
	// unkept is each record of a minute that is over, oldest first.
	unkept []advisordomain.Machines

	loop *loop
}

// startMachineHistory arms the duty, on a node whose roles let it hold one.
func (e *Engine) startMachineHistory(ctx context.Context) {
	if e.backends == nil || e.backends.Fleet == nil || !e.profile.RunsWorkers() {
		return
	}
	h := &machineHistory{
		claim: e.workerDuty(machineHistoryDutyName, machineHistoryDutyTTL),
		rows: func(ctx context.Context) ([]coord.NodeStatusRecord, error) {
			return e.backends.Fleet.NodeStatusRecords(ctx, coord.NodeStatusRead{Machine: true})
		},
		writes: e.AdvisorWrites,
		now:    func() time.Time { return coord.CutAt(e.FleetTime()) },
	}
	said := ""
	h.loop = startLoop(ctx, sleep, func(ctx context.Context) time.Duration {
		if err := h.pass(ctx); ctx.Err() == nil {
			said = sayFailing(ctx, said, err, "machine_history_unkept", "machine_history_kept_again",
				"what the machines did waits on this node, an hour of it at most, and is lost if the node stops")
		}
		return coord.ReconcileInterval
	})
	e.machineHistory = h
}

// stopMachineHistory ends the duty, waiting out a pass in flight. Nil-safe.
func (e *Engine) stopMachineHistory() {
	if e.machineHistory != nil {
		e.machineHistory.loop.stop()
		e.machineHistory = nil
	}
}

// pass counts what every node's machine says now, where the duty is this node's, and
// writes the minutes that are over, whoever counts the next.
func (h *machineHistory) pass(ctx context.Context) error {
	held, err := true, error(nil)
	if h.claim != nil {
		held, err = h.claim(ctx)
	}
	if err != nil {
		return err
	}
	if !held {
		h.minute, h.did, h.counted = time.Time{}, nil, nil
		return h.keep(ctx)
	}
	records, err := h.rows(ctx)
	if err == nil {
		h.count(records)
	}
	return errors.Join(err, h.keep(ctx))
}

// count adds each node's newest reading to its part of the minute it is now, once the
// minute before is over. A NODE SEEN FOR THE FIRST TIME IS ONLY REMEMBERED: its row may
// be all that is left of one that died hours ago.
func (h *machineHistory) count(records []coord.NodeStatusRecord) {
	if minute := h.now().Truncate(time.Minute); movedOn(h.minute, minute) {
		h.unkept = append(h.unkept, advisordomain.MachinesOf(h.minute, h.did)...)
		h.minute, h.did = minute, map[string]machine.Summary{}
	}
	counted := make(map[string]time.Time, len(records))
	for _, r := range records {
		if r.Machine == nil {
			continue
		}
		last, known := h.counted[r.Node]
		switch {
		case !known:
			last = r.Machine.At
		case movedOn(last, r.Machine.At):
			last = r.Machine.At
			h.did[r.Node] = h.did[r.Node].Add(machine.Summarize(*r.Machine))
		}
		counted[r.Node] = last
	}
	h.counted = counted
}

// movedOn reports whether to is a clock's later reading than from. One a little earlier
// is not: a clock set back over from, or a replica of the store that is behind.
func movedOn(from, to time.Time) bool {
	by := to.Sub(from)
	return by > 0 || by < -time.Minute
}

// keep writes the records of the minutes that are over, oldest first, up to the first
// the log does not take, and drops the oldest past [maxUnkeptMinutes].
func (h *machineHistory) keep(ctx context.Context) error {
	if len(h.unkept) == 0 {
		return nil
	}
	defer func() { h.unkept = slices.Clone(h.unkept[max(0, len(h.unkept)-maxUnkeptMinutes):]) }()
	w, reaches := h.writes()
	if !reaches {
		return errNoAdvisorLog
	}
	for len(h.unkept) > 0 {
		m := h.unkept[0]
		_, err := w.RecordMachines(ctx, advisordomain.Call{By: duty.Engine,
			OpID: statelog.DeriveOpID(m.Minute, "advisor_machines", strconv.Itoa(m.Part))}, m)
		if err != nil && !errors.Is(err, advisordomain.ErrExists) {
			return err
		}
		h.unkept = h.unkept[1:]
	}
	return nil
}
