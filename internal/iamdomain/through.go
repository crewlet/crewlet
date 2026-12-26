package iamdomain

import (
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Through is the position a node's identity rows are current through, with the
// creation instant of the log it is a position on
// ([statelog.Runner.ReachedOn]). The two travel together because a log made
// anew counts from 1 again: a position without its log compares as plausible
// and orders wrongly.
type Through struct {
	At      statelog.Position
	KeyedTo time.Time
}

// Known reports whether it names a position at all. UNKNOWN IS NOT ZERO: a copy
// that has applied nothing of a log it can name is known, at 0, and one that
// cannot name its log says nothing about what it held.
func (t Through) Known() bool { return !t.KeyedTo.IsZero() }

// Covers reports whether rows current through t hold everything rows current
// through earlier did, a revocation included.
//
// ON ONE LOG by position, or on a later GENERATION, which an operator's reanchor
// alone advances so that every position before it is safely stale
// ([statelog.Position]). Across two logs of one generation, and where either is
// unknown, nothing orders the two, and the answer is no.
func (t Through) Covers(earlier Through) bool {
	switch {
	case !t.Known() || !earlier.Known():
		return false
	case t.At.Generation > earlier.At.Generation:
		return true
	case statelog.IdentityOf(earlier.KeyedTo, t.KeyedTo, true) != statelog.StreamSame:
		return false
	}
	return t.At.Packed() >= earlier.At.Packed()
}

// Behind reports whether rows current through t come to hold later by applying
// more: an earlier position on the same log, or an earlier generation. Neither
// orders two logs of one generation, so it is not [Through.Covers] reversed.
func (t Through) Behind(later Through) bool {
	return t.Known() && later.Known() && !t.Covers(later) &&
		(t.At.Generation < later.At.Generation ||
			statelog.IdentityOf(t.KeyedTo, later.KeyedTo, true) == statelog.StreamSame)
}

// Supersedes reports whether an answer from rows current through t may stand after
// one from rows current through earlier: they hold everything those did, or are
// another log's, made later in the same generation. Of two logs the later made is
// the one the company writes; what the earlier one held went with it.
func (t Through) Supersedes(earlier Through) bool {
	return t.Covers(earlier) || t.Known() && earlier.Known() &&
		t.At.Generation == earlier.At.Generation && t.KeyedTo.After(earlier.KeyedTo) &&
		statelog.IdentityOf(earlier.KeyedTo, t.KeyedTo, true) != statelog.StreamSame
}

// ThroughOf is the rows a principal was composed from, as a position here.
func ThroughOf(at iam.RowsAt) Through {
	return Through{At: statelog.Unpack(Domain{}.Stream().Name, int64(at.Position)), KeyedTo: at.Log}
}

// Through is the position this node's rows are current through, and on which
// log. Read BEFORE a snapshot it bounds from below what that snapshot holds.
func (r *Reader) Through() Through {
	at, keyedTo := r.reachedOn()
	return Through{At: at, KeyedTo: keyedTo}
}
