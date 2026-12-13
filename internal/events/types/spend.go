package types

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
	CacheReadTokens  int    `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int    `json:"cache_write_tokens,omitempty"`
	TotalTokens      int    `json:"total_tokens"`
	// Calls is the charges that landed in the day. The store holds a
	// record's calls to its own count, the newest day taking what the older
	// ones leave.
	Calls int `json:"calls"`
}
