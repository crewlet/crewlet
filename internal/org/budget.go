package org

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/crewlet/crewlet/internal/period"
)

// TokenCeilings is a token budget as the engine reads it: for each calendar
// window that is capped, the most one scope — the whole company, or one seat
// — may spend inside it.
//
// An absent period is uncapped, the ONLY way a window is left open: a ceiling
// of 0 would read as "unlimited" or "nothing", so the authored form refuses
// one below a token (config.TokenBudget). [CeilingFaults] is the one
// statement of what a ceiling may be.
//
// Windows are the company calendar's ([period]): local day, ISO week, calendar
// month. A charge carries this map to the fleet's counters as coord.Caps
// (ADR-0019).
type TokenCeilings map[period.Period]int

// ErrCeiling is a window capped below one of what its budget counts, which is no
// ceiling.
var ErrCeiling = errors.New("ceiling below one")

// ErrUnknownWindow is a budget keyed by something that is not one of the
// company calendar's windows.
var ErrUnknownWindow = errors.New("not a calendar window")

// Counted is what a budget counts and the key its ceilings are written under, as
// its refusals name them: every budget is held to one rule ([CeilingFaults]) and
// refused in its own words.
type Counted struct {
	// Unit is one of what is counted ("token").
	Unit string
	// Key is the key the windows stand under ("token_budget").
	Key string
	// Default is whether a budget with no window at all is held to a default, which
	// whoever takes the last one away then gets.
	Default bool
}

// CountedTokens is what a token budget counts.
var CountedTokens = Counted{Unit: "token", Key: "token_budget"}

// CeilingFault is one key of a budget that is not a ceiling.
//
// ITS SENTENCE NAMES THE KEY TO CHANGE AND THE REMEDY, whichever door the
// budget came through: an author reads it against a company file, an
// operator against a `PUT /config/roles/{handle}` body, and in both the line
// to change is `<key>.<window>`. The PATH to that key is the caller's
// to place — a company's own block, a seat at the root or in a unit — so the
// sentence leads with the key rather than with where it sits.
type CeilingFault struct {
	// Window is the key, which is a [period.Period] that may not be Valid.
	Window period.Period
	// Ceiling is the value written under it.
	Ceiling int
	// Of is what the budget counts.
	Of Counted
}

// Error is the sentence a caller places at the key.
func (f CeilingFault) Error() string {
	if !f.Window.Valid() {
		return fmt.Sprintf("%q is not a calendar window: a budget caps a `day`, "+
			"a `week` or a `month`, each optional — remove `%s.%s`, or "+
			"write the ceiling under the window it should reset on",
			string(f.Window), f.Of.Key, string(f.Window))
	}
	said := fmt.Sprintf("must be at least 1 %s, got %d: a window is left "+
		"without a ceiling by leaving its key out, never by writing 0 — remove "+
		"`%s.%s` for no %s ceiling", f.Of.Unit, f.Ceiling, f.Of.Key, f.Window, adjective(f.Window))
	if f.Of.Default {
		said += ", or for the default where no other window has one"
	}
	return said
}

// Unwrap is the rule broken: [ErrUnknownWindow] for a key that is no window,
// [ErrCeiling] for a window capped below one.
func (f CeilingFault) Unwrap() error {
	if !f.Window.Valid() {
		return ErrUnknownWindow
	}
	return ErrCeiling
}

// Faults is every key of c that is not a ceiling ([CeilingFaults]).
func (c TokenCeilings) Faults() []CeilingFault { return CeilingFaults(c, CountedTokens) }

// CeilingFaults is every key of a budget of what that is not a ceiling: the
// calendar's windows shortest first, then every key that is no window, in byte
// order — so a budget with two faults names them in the same order on every read.
//
// A CEILING OF ONE IS THE SMALLEST, and there is no other bound: one number read
// two opposite ways — 0 as "unlimited" and as "nothing" — is how a company that
// meant to stop a seat leaves it spending, so neither reading is offered, and an
// uncapped window is one whose key is absent.
func CeilingFaults(ceilings map[period.Period]int, what Counted) []CeilingFault {
	var out []CeilingFault
	for _, window := range period.Periods {
		if ceiling, capped := ceilings[window]; capped && ceiling < 1 {
			out = append(out, CeilingFault{Window: window, Ceiling: ceiling, Of: what})
		}
	}
	var unknown []period.Period
	for window := range ceilings {
		if !window.Valid() {
			unknown = append(unknown, window)
		}
	}
	slices.Sort(unknown)
	for _, window := range unknown {
		out = append(out, CeilingFault{Window: window, Ceiling: ceilings[window], Of: what})
	}
	return out
}

// adjective is how a sentence names a window's ceiling: "no daily ceiling".
func adjective(p period.Period) string {
	switch p {
	case period.Day:
		return "daily"
	case period.Week:
		return "weekly"
	case period.Month:
		return "monthly"
	}
	return strconv.Quote(string(p))
}
