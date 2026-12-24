package executor

import "github.com/crewlet/crewlet/internal/events/types"

// usageSkips is what a decoder that reads its run's spend off its own stream
// notes of a usage line past the read bound ([Decoder.Skipped]) whose figures
// it could not read: the request is still counted, its tokens are not, so the
// run's spend is short by them ([spendGapper]).
type usageSkips struct{ skipped bool }

// skip notes one such line.
func (u *usageSkips) skip() { u.skipped = true }

// gap is the run's [types.SpendGap] of spent, what the decoder read: none
// where no usage line was skipped, else [shortBy].
func (u usageSkips) gap(spent runSpend) (types.SpendGap, types.SpendGapWhy) {
	if !u.skipped {
		return "", ""
	}
	return shortBy(spent, types.SpendWhyUsageLineUnread)
}

// shortBy is a figure of spent known to fall short, for why: cut where it
// states some spend, unknown where it states none.
func shortBy(spent runSpend, why types.SpendGapWhy) (types.SpendGap, types.SpendGapWhy) {
	if spent.input+spent.output+spent.cacheRead+spent.cacheWrite == 0 {
		return types.SpendUnknown, why
	}
	return types.SpendCut, why
}

// spendGap implements [spendGapper] for each decoder that reads its run's
// spend off usage lines of its own stream: a skipped one's tokens are unread.
func (d *kimiEvents) spendGap() (types.SpendGap, types.SpendGapWhy) { return d.skips.gap(spentOf(d)) }

// spendGap implements [spendGapper]. AN AGENT AT ITS STEP LIMIT ASKS ONCE MORE,
// for a summary, and again where that answer is empty: neither the plugin nor
// the session store states what those requests spent (measured on 0.23.3), so a
// run that met its limit, or whose sub-agent did, is short. So is one whose
// store could not be held against its record ([hermesRecord.hold]).
func (d *hermesEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	if gap, why := d.skips.gap(spentOf(d)); gap != "" {
		return gap, why
	}
	switch {
	case d.limited || d.roundCapped():
		return shortBy(spentOf(d), types.SpendWhySummaryUnstated)
	case d.record.behind:
		return shortBy(spentOf(d), types.SpendWhyUsageTotalUnread)
	}
	return "", ""
}

func (d *piEvents) spendGap() (types.SpendGap, types.SpendGapWhy) { return d.skips.gap(spentOf(d)) }

// spentOf is what d's own spend read states, none where it states none.
func spentOf(d runSpender) runSpend {
	spent, _ := d.runSpend()
	return spent
}

// spendGap implements [spendGapper]: a skipped usage line's tokens are unread,
// and so are those of a compaction the stream started that no line states,
// as a run killed mid-compaction leaves.
func (d *copilotEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	if gap, why := d.skips.gap(spentOf(d)); gap != "" || d.compactions <= d.compacted {
		return gap, why
	}
	return shortBy(spentOf(d), types.SpendWhyCompactionUnread)
}

// spendGap implements [spendGapper]: a skipped usage line's tokens are unread,
// and so are those of a compaction's candidate whose metrics did not read
// ([museCompactions]), and a request a subagent cut as the run ended made,
// which no record answers ([museEvents.childCutMidRequest]).
func (d *museEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	if gap, why := d.skips.gap(spentOf(d)); gap != "" {
		return gap, why
	}
	switch {
	case d.compactions.unread:
		return shortBy(spentOf(d), types.SpendWhyCompactionUnread)
	case d.marked && d.childCutMidRequest():
		return shortBy(spentOf(d), types.SpendWhySubagentCut)
	}
	return "", ""
}

// spendGap implements [spendGapper]. A run charged its daemon logs whole
// misses nothing, its memory's capture requests among them (measured); one
// charged its stream's `usage` lines in their place misses the title's, each
// compaction's and each capture's requests ([grokEvents.runSpend]), and a
// skipped usage line's tokens besides. Where neither holds, a run whose
// memory-v2 Dream ran made requests no daemon log measures
// ([grokMemoryWritten]): that gap raises nothing, so it is named last, never
// over one that raises.
func (d *grokEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	if !d.daemonFigure() {
		if gap, why := d.skips.gap(spentOf(d)); gap != "" {
			return gap, why
		}
		if d.daemon.partial {
			return shortBy(spentOf(d), types.SpendWhyRequestLogPartial)
		}
		return shortBy(spentOf(d), types.SpendWhyRequestLogsUnread)
	}
	if d.memory {
		return shortBy(spentOf(d), types.SpendWhyMemoryUncounted)
	}
	return "", ""
}
