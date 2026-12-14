package ledger

import "strconv"

// Payload budgets, applied ONLY to the cross-round ledger — never to Review's
// single-iteration evidence log, which stays verbatim by contract.
//
// BUDGET PAYLOADS, NEVER STRUCTURE. A payload (a body, page HTML, a diff, an
// error document) is unbounded and buries the lines that answer the ledger's
// question. Structure (the round's account, the draft, the reviewer's
// correction, the trigger, the reply) is carried VERBATIM: a correction cut
// mid-instruction loses the engine-critical part, with no surface to go back to.
// A payload past its budget is shown by its size and digest, NEVER CUT, since a
// cut keeps its opening, which the next round reads as the call.
const (
	// ValueLimit is the budget for an argument VALUE and for a failed call's
	// error. Identifiers are what say WHICH delivery fired — channel names,
	// issue keys, page ids, handles, thread timestamps, URLs — and a long
	// page URL with query parameters runs to ~180 runes, so a value of 200
	// is carried as itself, and only a body, a document or an error page is
	// past it.
	ValueLimit = 200

	// MaxReadCalls caps rendered tool-call lines per phase per round. Only
	// positively-known READS are ever omitted, and the line says how many: a
	// read is re-runnable by construction, and the prompt permits re-running
	// exactly those, so an omitted read is a call the next round can make
	// again rather than a fact it has lost. A write is the whole reason the
	// ledger exists and is never omitted, however many there are. Execute's
	// base round cap is 20 and its extension ceiling 40, so a busy round can
	// log dozens of calls; 12 covers the recon a normal round does while
	// keeping one block skimmable.
	MaxReadCalls = 12
)

func itoa(n int) string { return strconv.Itoa(n) }
