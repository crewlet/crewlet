package types

import "slices"

// SpendDay is one budget day's share of a spend record ([AgentPhaseCompleted],
// [ExecutorCollected], [AuxiliarySpend]): what was charged in the day window
// labelled Day (`2026-09-23`, the company's day on the fleet's time), and the
// provider calls counted there. A record carries one per day its spend was
// charged in, in label order, and usage counts each in its own day (ADR-0020):
// a phase running across midnight is counted in both days, as its budget
// counted it. Tokens are a breakdown of the record's totals, never an addition
// to them.
type SpendDay struct {
	Day              string `json:"day"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
	TotalTokens      int    `json:"total_tokens"`
	// Calls is the charges that landed in the day. The store holds a
	// record's calls to its own count, the newest day taking what the older
	// ones leave.
	Calls int `json:"calls"`
}

// SpendGap is how a run's spend figure falls short of what it spent, where
// the runner could not read it whole: [SpendUnknown], no figure at all, or
// [SpendCut], a figure that is a lower bound. The zero value is no gap, which
// is never the same as a spend of zero.
//
// A SUM KEEPS A COUNT, NOT A KIND: a turn or a day holding gapped runs says
// how many ([TurnTokens.Gapped]), and a reader draws it as unknown where the
// figure is zero and "at least" the figure otherwise (the dashboard's
// spendFigure, dashboard/src/lib/spend.ts). A cap
// counts the figure as it stands, so unread spend counts as zero against it
// (docs/guides/budgets-and-spend.md, "Spend Crewlet could not read").
type SpendGap string

// The gaps this build writes.
const (
	SpendUnknown SpendGap = "unknown"
	SpendCut     SpendGap = "cut"
)

// SpendGaps is the closed set.
var SpendGaps = []SpendGap{SpendUnknown, SpendCut}

// Valid reports whether g is one of [SpendGaps]. The zero value is not: it is
// no gap.
func (g SpendGap) Valid() bool { return slices.Contains(SpendGaps, g) }

// Gapped reports whether g marks a gap: any value but the zero one, so a kind
// a newer build writes still marks its run's figure short.
func (g SpendGap) Gapped() bool { return g != "" }

// SpendUnreadWords is the one sentence the budgets guide, the `spend_unread`
// alarm and the dashboard say of spend a runner could not read, word for word
// (TestTheUnreadSpendSentenceIsSaidAlike).
const SpendUnreadWords = "Spend Crewlet could not read counts as zero against a seat's cap, " +
	"so the seat can spend past its cap by that much."
