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

// SpendGapWhy is why a run's spend was not read whole: one of Crewlet's own
// phrases, a closed set, so no harness's words ever reach the launch record or
// a person's screen, and nothing here needs fencing.
type SpendGapWhy string

// The reasons this build writes, each set by one reader of a run's spend.
const (
	SpendWhyNoResult           SpendGapWhy = "result line missing"
	SpendWhyModelUsageUnread   SpendGapWhy = "per-model usage unread"
	SpendWhySubagentsUnsaid    SpendGapWhy = "sub-agents' usage unstated"
	SpendWhyRolloutUnread      SpendGapWhy = "rollout line past the read bound"
	SpendWhyRolloutLineTorn    SpendGapWhy = "rollout line torn"
	SpendWhyNoResponse         SpendGapWhy = "completed turn states no response"
	SpendWhyResponsesUnread    SpendGapWhy = "responses past the read bound"
	SpendWhyReportBefore       SpendGapWhy = "opening report missing"
	SpendWhyReportsMissing     SpendGapWhy = "opening and closing reports missing"
	SpendWhyReportAfter        SpendGapWhy = "closing report missing"
	SpendWhySessionUnlisted    SpendGapWhy = "run's session not listed"
	SpendWhySessionsPastList   SpendGapWhy = "sessions past the listed bound"
	SpendWhyStreamUnended      SpendGapWhy = "event stream still being written"
	SpendWhyStreamChanged      SpendGapWhy = "event stream changed while read"
	SpendWhyStreamRefused      SpendGapWhy = "event stream refused by its box"
	SpendWhyNothingStated      SpendGapWhy = "requests made, no spend stated"
	SpendWhyRecordMissing      SpendGapWhy = "request record missing"
	SpendWhyRecordBehind       SpendGapWhy = "request record behind its stream"
	SpendWhyRecordChanged      SpendGapWhy = "request record changed while read"
	SpendWhyRecordRefused      SpendGapWhy = "request record refused by its box"
	SpendWhyRecordUnreached    SpendGapWhy = "request record not read before its script ended"
	SpendWhyRecordLineUnread   SpendGapWhy = "request record line unread"
	SpendWhyRecordTokensUnread SpendGapWhy = "request's tokens unread in its record"
	SpendWhyUsageLineUnread    SpendGapWhy = "usage line past the read bound"
	SpendWhyEndedUnsaid        SpendGapWhy = "stream ended with no result"
	SpendWhyInterrupted        SpendGapWhy = "run interrupted while it worked"
	SpendWhyStreamMissing      SpendGapWhy = "event stream holds no event"
	SpendWhyBoxLost            SpendGapWhy = "box lost before it was read"
	SpendWhyStopUnread         SpendGapWhy = "stopped run's box unread"
	SpendWhyMemoryUncounted    SpendGapWhy = "memory requests uncounted"
	SpendWhySearchUncounted    SpendGapWhy = "web search requests uncounted"
	SpendWhyUsageLineMissing   SpendGapWhy = "usage line missing"
	SpendWhyUsageTotalUnread   SpendGapWhy = "usage total unread"
	SpendWhyCompactionUnread   SpendGapWhy = "compaction's usage unread"
	SpendWhyRequestLogsUnread  SpendGapWhy = "request logs unread"
	SpendWhyRequestLogPartial  SpendGapWhy = "request log line unread"
	SpendWhySubagentCut        SpendGapWhy = "sub-agent cut while working"
	SpendWhySummaryUnstated    SpendGapWhy = "step limit's summary states no usage"
	SpendWhyDeliveryFailed     SpendGapWhy = "sub-agents' delivery turn failed"
	SpendWhyNoteTurnFailed     SpendGapWhy = "turn given the engine's note failed"
	SpendWhyRequestLost        SpendGapWhy = "lost request sent again"
	SpendWhyReplyDropped       SpendGapWhy = "reply dropped for a newer message"
	SpendWhySideUnanswered     SpendGapWhy = "side request left unanswered"
	SpendWhyRecallLogMissing   SpendGapWhy = "recall log missing"
	SpendWhyLostUnread         SpendGapWhy = "lost requests not read on this release"
	SpendWhyJobKilled          SpendGapWhy = "closing record lost when its job was killed"
)

// SpendGapWhys is the closed set.
var SpendGapWhys = []SpendGapWhy{SpendWhyNoResult, SpendWhyModelUsageUnread, SpendWhySubagentsUnsaid,
	SpendWhyRolloutUnread, SpendWhyRolloutLineTorn, SpendWhyNoResponse, SpendWhyResponsesUnread,
	SpendWhyReportBefore, SpendWhyReportsMissing, SpendWhyReportAfter, SpendWhySessionUnlisted,
	SpendWhySessionsPastList, SpendWhyStreamUnended, SpendWhyStreamChanged,
	SpendWhyStreamRefused, SpendWhyNothingStated, SpendWhyRecordMissing, SpendWhyRecordBehind,
	SpendWhyRecordChanged, SpendWhyRecordRefused, SpendWhyRecordUnreached, SpendWhyRecordLineUnread,
	SpendWhyRecordTokensUnread,
	SpendWhyUsageLineUnread, SpendWhyEndedUnsaid, SpendWhyInterrupted, SpendWhyStreamMissing, SpendWhyBoxLost, SpendWhyStopUnread,
	SpendWhyMemoryUncounted, SpendWhySearchUncounted, SpendWhyUsageLineMissing, SpendWhyUsageTotalUnread, SpendWhyCompactionUnread, SpendWhyRequestLogsUnread, SpendWhyRequestLogPartial,
	SpendWhySubagentCut, SpendWhySummaryUnstated, SpendWhyDeliveryFailed, SpendWhyNoteTurnFailed, SpendWhyRequestLost,
	SpendWhyReplyDropped,
	SpendWhySideUnanswered, SpendWhyRecallLogMissing, SpendWhyLostUnread, SpendWhyJobKilled}

// Valid reports whether w is one of [SpendGapWhys]: a reason a newer build
// writes is a value this one shows as it stands, never a panic.
func (w SpendGapWhy) Valid() bool { return slices.Contains(SpendGapWhys, w) }

// Expected reports whether a gap for w asks nothing of anybody, so it raises no
// `spend_unread`: what its run's own end or a message to it makes, every request
// it finished read, or what its harness's documented memory pass (ADR-0211) or web
// search spends where nothing counts it. A reply dropped for a message, and memory
// or a search uncounted, always; a request cut off, or a side request given up, where the
// run was stopped, by a person or a limit, or finished by itself; and a
// sub-agent cut off where it was stopped. The same cut by a crash or the
// kernel's kill is not, nor is any other.
func (w SpendGapWhy) Expected(stopped, finished bool) bool {
	switch w {
	case SpendWhyReplyDropped, SpendWhyMemoryUncounted, SpendWhySearchUncounted:
		return true
	case SpendWhyInterrupted, SpendWhySideUnanswered:
		return stopped || finished
	case SpendWhySubagentCut:
		return stopped
	}
	return false
}

// SpendUnreadWords is the one sentence the budgets guide, the `spend_unread`
// alarm and the dashboard say of spend a runner could not read, word for word
// (TestTheUnreadSpendSentenceIsSaidAlike).
const SpendUnreadWords = "Spend Crewlet could not read counts as zero against a seat's cap, " +
	"so the seat can spend past its cap by that much."
