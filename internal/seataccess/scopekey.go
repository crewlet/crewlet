package seataccess

import (
	"slices"

	"github.com/crewlet/crewlet/internal/config"
)

// ScopeKey is a scope entry as two are compared ([config.SeatScopeKey]).
//
// ONE SPELLING ON BOTH SIDES of every comparison: a seat's list, the
// connection's reach ([Options.Reaches]) and what the vendor holds, so an entry
// written with a space beside it does not read as drift on every pass.
func ScopeKey(entry string) string { return config.SeatScopeKey(entry) }

// Keyed is [Desired.Normalized] with each scope entry as two are compared
// ([ScopeKey]), which is the form the document is read and written in, the
// ledger records and the plan compares.
func (d Desired) Keyed() Desired {
	out := d.Normalized()
	if len(out.Scope) == 0 {
		return out
	}
	keys := make([]string, 0, len(out.Scope))
	for _, entry := range out.Scope {
		keys = append(keys, ScopeKey(entry))
	}
	out.Scope = normalSet(keys)
	return out
}

// Reaches reports an entry within what the company's connection reaches: any
// entry where the connection does not list its reach ([Options.ScopeOpen]),
// and otherwise one of [Options.Scope], both compared by [ScopeKey].
func (o Options) Reaches(entry string) bool {
	if o.ScopeOpen {
		return true
	}
	key := ScopeKey(entry)
	return key != "" && slices.ContainsFunc(o.Scope, func(s string) bool {
		return ScopeKey(s) == key
	})
}
