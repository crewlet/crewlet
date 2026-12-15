// Package workkey is THE work-key grammar: what identifies the unit of work
// a turn did.
//
// A turn is NOT identified by its turn id. Two nodes that both run the same
// trigger mint two turn ids, so anything keyed on one records the duplicate
// rather than collapsing it. What IS stable across a re-run is the set of
// trigger events the turn was dispatched for — the same identity the
// completion ledger keys on, derived here so the two cannot disagree.
//
// The turn's events and its executor-log rows carry it, so a reader can tell
// one unit of work run twice from two units of work. This package derives it;
// it does not carry it. There is no ambient work key on the turn's context: a
// third carrier of an identity that can disagree with the real ones is worse
// than none.
//
// # The empty key is the honest default
//
// A turn with no ledgerable trigger (a sub-agent, a sandbox resume running in
// a later task than the dispatch that bound the key) has no cross-node
// duplicate to collapse. (A scheduled fire is not one: it is a task
// assignment, which the completion ledger records, so its key is derived from
// its fire.)
//
// # It is not the turn id, and the difference is load-bearing
//
// A turn id names ONE RUN. A trigger whose turn fails without acting is naked
// and redelivered, so one work key legitimately produces several runs, which
// is exactly why a record that must speak for the unit of work keys on this
// and not on the run. The two were one value once; ADR-0017 records what that
// cost.
//
// This package imports nothing else from the engine, for the same reason the
// topic grammar does not: a producer and a consumer that disagree about an
// identity never raise, they just quietly record two of everything.
package workkey

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

// keyChars is how much of the digest is kept. 32 hex chars is 128 bits of a
// SHA-256 — far past any collision concern for the number of turns a company
// will ever run, and short enough to read in a log line.
const keyChars = 32

// Derive returns one stable key for the set of triggers a turn was
// dispatched for.
//
// Sorted and deduplicated before hashing, so the key depends on WHICH events
// the turn covered and not on the order a broker happened to deliver them —
// two nodes handed the same batch in different orders must derive the same
// key. Empty ids are dropped; an empty input yields an empty key, which is
// the honest "nothing to collapse" answer rather than a hash of nothing.
func Derive(eventIDs []string) string {
	cleaned := make([]string, 0, len(eventIDs))
	for _, id := range eventIDs {
		if id = strings.TrimSpace(id); id != "" {
			cleaned = append(cleaned, id)
		}
	}
	if len(cleaned) == 0 {
		return ""
	}
	slices.Sort(cleaned)
	cleaned = slices.Compact(cleaned)

	sum := sha256.Sum256([]byte(strings.Join(cleaned, "\n")))
	return hex.EncodeToString(sum[:])[:keyChars]
}
