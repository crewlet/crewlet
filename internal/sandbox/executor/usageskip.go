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
func (d *copilotEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	return d.skips.gap(spentOf(d))
}

func (d *kimiEvents) spendGap() (types.SpendGap, types.SpendGapWhy) { return d.skips.gap(spentOf(d)) }

func (d *hermesEvents) spendGap() (types.SpendGap, types.SpendGapWhy) { return d.skips.gap(spentOf(d)) }

func (d *museEvents) spendGap() (types.SpendGap, types.SpendGapWhy) { return d.skips.gap(spentOf(d)) }

func (d *piEvents) spendGap() (types.SpendGap, types.SpendGapWhy) { return d.skips.gap(spentOf(d)) }

func (d *grokEvents) spendGap() (types.SpendGap, types.SpendGapWhy) { return d.skips.gap(spentOf(d)) }

// spentOf is what d's own spend read states, none where it states none.
func spentOf(d runSpender) runSpend {
	spent, _ := d.runSpend()
	return spent
}
