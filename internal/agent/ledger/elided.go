package ledger

import (
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/incarnation"
)

// Elided is calls a record did not keep, by identity: how many of a run's calls
// to Name asked for Digest, and how many of those failed.
//
// A dropped middle (internal/sandbox's MaxBridgeCalls) must stay counted: the
// run's call log counts later calls against it, so an operation id derived after
// the drop matches the undropped run's (internal/agent/turnctx's CallLog).
// An empty Digest means unknown arguments (over-counts Name when seeded), an
// empty Name an unknown tool (over-counts all); both err safe.
// Unfinished counts [Call.Unfinished] calls, each also in Failed: a bare failure
// count would tell the next round a call that may have taken effect did nothing.
// The JSON tags are a wire format, carried across a park.
type Elided struct {
	Name       string `json:"name,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Calls      int    `json:"calls"`
	Failed     int    `json:"failed,omitempty"`
	Unfinished int    `json:"unfinished,omitempty"`

	// Written is when the model wrote the last of them that succeeded
	// ([Call.WrittenAt]), zero where that is not known, and WrittenClock whose
	// clock read it ([Call.WrittenClock]).
	Written      time.Time `json:"written,omitzero"`
	WrittenClock string    `json:"written_clock,omitempty"`
}

// Wrote is e with last, the last of its calls that succeeded, written too: the
// later kept, and last where two clocks do not order them
// ([incarnation.Instant.Latest]).
func (e Elided) Wrote(last incarnation.Instant) Elided {
	kept := incarnation.Instant{At: e.Written, Clock: e.WrittenClock}.Latest(last)
	e.Written, e.WrittenClock = kept.At, kept.Clock
	return e
}

// Called is what a delivery check reads of calls a record did not keep: one
// successful call per tool that succeeded at least once among them, and one
// failed call per tool none of whose calls succeeded — names and outcomes,
// which is everything [Call] a delivery check reads.
//
// FOR A CHECK, NEVER FOR A RENDER: a call here carries no arguments, and drawn
// as a ledger line it would read as a call made with none. [FormatElided] is
// how they are shown.
//
// A count with no name is no call of any tool, and is left out: what it means
// for a delivery is the reader's to decide (an incomplete record).
func Called(elided []Elided) []Call {
	succeeded, written := map[string]bool{}, map[string]Elided{}
	var names []string
	for _, e := range elided {
		if e.Name == "" || e.Calls <= 0 {
			continue
		}
		if _, seen := succeeded[e.Name]; !seen {
			names = append(names, e.Name)
		}
		succeeded[e.Name] = succeeded[e.Name] || e.Calls > e.Failed
		written[e.Name] = written[e.Name].Wrote(incarnation.Instant{At: e.Written, Clock: e.WrittenClock})
	}
	out := make([]Call, 0, len(names))
	for _, name := range names {
		out = append(out, Call{Name: name, Failed: !succeeded[name],
			WrittenAt: written[name].Written, WrittenClock: written[name].WrittenClock})
	}
	return out
}

// Count is how many calls a tally counts.
func Count(elided []Elided) int {
	n := 0
	for _, e := range elided {
		n += max(e.Calls, 0)
	}
	return n
}

// FormatElided is the line saying what a record did not keep of a run's calls,
// or "" for none: how many, by tool, how many failed, how many are unknown. It
// is said rather than hidden: a silently skipping log lies about the run.
//
// A call of unknown outcome is never said to have failed ([Elided.Unfinished]):
// the line says it may have taken effect, to be checked before repeating,
// because a run told it failed makes it again.
func FormatElided(elided []Elided) string {
	return tallyLine(elided, furtherCalls)
}

// furtherCalls opens [FormatElided]'s line.
func furtherCalls(total int) string {
	return "- (+" + itoa(total) + " further call(s) the run made, which its record did not keep"
}

// tallyLine is the line counting the calls of a tally, or "" for none: opening
// says what they are, handed their total, and the rest is [FormatElided]'s —
// by tool, the failures and the unknown outcomes apart.
func tallyLine(elided []Elided, opening func(total int) string) string {
	type tally struct{ calls, failed, unfinished int }
	byName := map[string]*tally{}
	var names []string
	total, unnamed, unfinished := 0, 0, 0
	for _, e := range elided {
		if e.Calls <= 0 {
			continue
		}
		total += e.Calls
		unfinished += max(e.Unfinished, 0)
		if e.Name == "" {
			unnamed += e.Calls
			continue
		}
		t, ok := byName[e.Name]
		if !ok {
			t = &tally{}
			byName[e.Name] = t
			names = append(names, e.Name)
		}
		t.calls += e.Calls
		t.failed += e.Failed
		t.unfinished += max(e.Unfinished, 0)
	}
	if total == 0 {
		return ""
	}
	slices.Sort(names)
	parts := make([]string, 0, len(names)+1)
	for _, name := range names {
		t := byName[name]
		var outcomes []string
		if failed := t.failed - t.unfinished; failed > 0 {
			outcomes = append(outcomes, itoa(failed)+" failed")
		}
		if t.unfinished > 0 {
			outcomes = append(outcomes, itoa(t.unfinished)+" whose outcome is unknown")
		}
		part := name + " ×" + itoa(t.calls)
		if len(outcomes) > 0 {
			part += " (" + strings.Join(outcomes, ", ") + ")"
		}
		parts = append(parts, part)
	}
	if unnamed > 0 {
		parts = append(parts, itoa(unnamed)+" to tools the record did not keep either")
	}
	line := opening(total)
	if len(parts) > 0 {
		line += ": " + strings.Join(parts, ", ")
	}
	if unfinished > 0 {
		line += "; " + unknownOutcome
	}
	return line + ")"
}

// unknownOutcome is what [FormatElided] says of the calls it counts whose
// outcome nobody knows, in the words a listed one answers with
// (internal/agent/runner's UnfinishedNote).
const unknownOutcome = "a call whose outcome is unknown may have taken effect: check whether it did " +
	"before making it again"
