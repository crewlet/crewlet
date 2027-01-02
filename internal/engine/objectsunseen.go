package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// What a node cannot see that may name an object ([Engine.unseen]).
//
// The object store's passes judge an object by THIS BUILD's declared tables
// (internal/objstore/references), so mid-rollout or after a rollback they would
// delete as nobody's an object only another build's log names: one a newer build
// added, or one retired since that an older node still runs. (A record this build
// cannot decode is refused already.) Two witnesses:
//   - THE POSITION REGISTER: a node the fleet counts ([Engine.countedOn]) running a
//     log this build does not register. An evicted node holds nothing back; an
//     offline one does, as it holds the trim, and so does one whose row can't be read.
//   - THIS NODE'S OWN COPY, migrated by a newer build before a rollback: its register
//     row names only the logs it runs now, so with one data node it is the only witness.

// unseen is what may name an object that this node cannot read, in a
// sentence, or "" where there is nothing (see the file comment). Asked before a
// collection's first judgement ([collect.Options.Unseen]) and by a final migration.
//
// AN ANSWER IT CANNOT HAVE IS AN ERROR, never "": the caller then judges
// nothing, so a store blip costs a pass and never an object.
func (e *Engine) unseen(ctx context.Context) (string, error) {
	if e.backends == nil || e.backends.Fleet == nil || e.backends.Coord == nil {
		return "", errors.New("this node has no coordination store to read the fleet's logs from")
	}
	rows, unread, err := e.backends.Fleet.ReadablePositions(ctx)
	if err != nil {
		return "", fmt.Errorf("read the position register: %w", err)
	}
	// LISTED NOW ([Engine.holdersOf]), not the snapshot loop's watched view:
	// this answer licenses deletions, and a view up to a heartbeat old may
	// miss a live node whose row has not landed.
	live, err := e.holdersOf().LiveData(ctx)
	if err != nil {
		return "", fmt.Errorf("list the live data nodes: %w", err)
	}
	var why []string
	counted := e.countedOn(ctx, slices.Concat(rows, mayHoldEveryLog(unread)), live, e.domainLogReading)
	why = append(why, foreignLogs(rows, counted, registeredNames())...)
	why = append(why, hiddenLogs(unread, counted)...)
	if e.backends.Store != nil {
		versions, err := e.backends.Store.Replicated().Reader().ForeignMigrations(ctx)
		if err != nil {
			return "", fmt.Errorf("read this node's copy of the estate: %w", err)
		}
		if len(versions) > 0 {
			why = append(why, fmt.Sprintf("this node's copy of the estate was migrated "+
				"by a newer build (%s), whose tables this build cannot read; run that "+
				"build again here, or restore a backup taken by this one",
				words.And(versions)))
		}
	}
	return strings.Join(why, "; "), nil
}

// hiddenLogs is the sentence the collector reports of the nodes in counted among unread, whose rows can't be read: each
// may run a log that this build doesn't. None where every one of them is evicted.
func hiddenLogs(unread []string, counted map[string]bool) []string {
	var nodes []string
	for _, node := range unread {
		if counted[node] {
			nodes = append(nodes, node)
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("the position register's row of data node %s can't be read, so which logs run there can't be told, and a "+
		"newer build's may name objects: upgrade this node if a newer build runs there, start a node that is down once, which "+
		"writes its row again, or evict one that is gone for good (`crewlet retention evict`), which gives up what only its rows hold", words.And(nodes))}
}

// foreignLogs is every state log a node in counted runs that known does not
// name, each as the sentence the collector reports, in log order. An uncounted
// node's row is not read: an evicted node's newer logs hold nothing back.
func foreignLogs(rows []coord.NodePositions, counted map[string]bool, known []string) []string {
	runs := map[string][]string{}
	for _, row := range rows {
		if !counted[row.NodeID] {
			continue
		}
		for name := range row.Domains {
			if !slices.Contains(known, name) {
				runs[name] = append(runs[name], row.NodeID)
			}
		}
	}
	out := make([]string, 0, len(runs))
	for _, name := range slices.Sorted(maps.Keys(runs)) {
		nodes := runs[name]
		slices.Sort(nodes)
		who := "data node " + words.And(nodes) + " runs"
		if len(nodes) > 1 {
			who = "data nodes " + words.And(nodes) + " run"
		}
		out = append(out, fmt.Sprintf("%s the state log %q, which this build does not; "+
			"its rows may name objects until every data node runs the same build",
			who, name))
	}
	return out
}

// countedOn is every node the fleet counts on at least one log this build
// registers, from the register's rows and the live data nodes given: each log's
// [statelog.CountedSet], less the nodes this node's copy of the estate has
// evicted on that log, past the window on the log's clock as clockOf reads it, and on
// a log that carries no evictions, less those evicted on every log that does.
// ONE READING for [Engine.counted] and [Engine.unseen], so the snapshot loop
// and the collector never disagree about who the fleet is.
//
// A log whose eviction rows or clock cannot be read subtracts none: counting
// more holds a deletion back rather than letting one through.
func (e *Engine) countedOn(ctx context.Context, rows []coord.NodePositions,
	live []statelog.Presence, clockOf logReader) map[string]bool {

	var db *store.DB
	if e.backends != nil {
		db = e.backends.Store
	}
	var carry []heldLog
	var none []statelog.Domain
	for _, domain := range registeredDomains() {
		if domain.ClaimsIdentity() {
			carry = append(carry, heldLog{domain: domain, running: e.runningOf(domain)})
		} else {
			none = append(none, domain)
		}
	}
	logs := evictionsOn(ctx, db, carry, func(ctx context.Context, on heldLog) coord.LogReading {
		return clockOf(ctx, on.domain.Name())
	})
	counted := map[string]bool{}
	for i, on := range logs {
		for _, n := range statelog.CountedSet(on.Clock, reportedPositions(rows, carry[i].domain.Name()), live, on.Tombstones) {
			counted[n.NodeID] = true
		}
	}
	gone := statelog.EvictedFromAll(logs)
	for _, domain := range none {
		for _, n := range statelog.CountedLess(reportedPositions(rows, domain.Name()), live, gone) {
			counted[n.NodeID] = true
		}
	}
	return counted
}
