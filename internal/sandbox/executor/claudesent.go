package executor

import "context"

// WHAT A RESUMED SESSION'S FIRST REQUEST SENDS, read off the order its load
// hands the records ([threadChain.EachOrder]), by 2.1.330's F2n @324017533, yXt
// @321777000 and gVi @327685722, read as data. It sends nothing before the last
// compaction; a reply's records as one message, where its first stands; a result
// only in the message right after its call's reply, once (whyLateResult); and no
// virtual reply. A call with no result it leaves out or sends beside words of its
// own (whyUnanswered); the other records of its reply it sends.
//
// WHERE THE STRUCTURE DOES NOT SAY, CANNOT TELL: a record is sent only where
// every order sends it, and one that is not known to be sent is told again,
// which costs words. Only a wrong handedYes would lose any.

// Sent is whether the first request of the resumed session sends record h, and
// SentWhy why, or why not. A record the load does not hand for certain keeps
// that answer ([threadChain.Handed]). An attachment is answered for reaching
// the request's builder: what the request says of its type is its reader's to
// know; a system record never is (whySystem).
func (c *threadChain) Sent(h chainHandle) handedness {
	sent, _ := c.sentVerdict(h)
	return sent
}

// SentWhy is why record h is sent, is not, or cannot be told ([threadChain.Sent]).
func (c *threadChain) SentWhy(h chainHandle) chainWhy {
	_, why := c.sentVerdict(h)
	return why
}

func (c *threadChain) sentVerdict(h chainHandle) (handedness, chainWhy) {
	handed, why := c.verdict(h)
	if handed != handedYes {
		return handed, why
	}
	return c.sent[h-1].answer()
}

// decideSent answers [threadChain.Sent] of every record, once every order is
// decided: each order's answer where all give one, else whyOrder.
func (c *threadChain) decideSent(ctx context.Context) error {
	c.sent = make([]chainVerdict, len(c.recs))
	var calls []sentCall
	for n, o := range c.orders {
		if err := ctx.Err(); err != nil {
			return err
		}
		if calls == nil {
			calls = make([]sentCall, len(c.carried))
		} else {
			clear(calls)
		}
		c.sentIn(o, calls, func(h chainHandle, v chainVerdict) {
			if at := &c.sent[h-1]; n == 0 {
				*at = v
			} else if *at != v {
				*at = chainVerdict{handed: verdictUnknown, why: whyAt(whyOrder)}
			}
		})
	}
	return nil
}

// sentCall is one call id's blocks in an order: the first record making the
// call and the first answering it, by place from 1, the turn its reply opened
// at, and whether another makes it again.
type sentCall struct {
	use, result int32
	at          sentTurn
	again       bool
}

// sentTurn is a place among an order's messages: the replies opened up to it, the
// records up to it that are neither a reply nor results alone, and where the
// newest of those replies opened, from 1.
type sentTurn struct{ replies, others, opened int32 }

// sentIn answers each record of o, by structure alone.
func (c *threadChain) sentIn(o chainOrder, calls []sentCall, each func(chainHandle, chainVerdict)) {
	verdict := func(handed uint8, why chainWhy) chainVerdict { return chainVerdict{handed: handed, why: whyAt(why)} }
	var (
		sent      = verdict(verdictYes, whySent)
		compacted = verdict(verdictNo, whyCompacted)
		start     int
		turns     = make([]sentTurn, o.Len()) // up to each place
		// opened is where each reply's first record stands, which its later ones
		// join, whatever replies stand between.
		opened = map[chainReplyID]sentTurn{}
		// paired is, up to each place, where the newest reply opened that holds an
		// answered call.
		paired = make([]int32, o.Len())
	)
	for i := o.Len() - 1; i >= 0; i-- {
		if c.is(o.At(i), kindBoundary) {
			start = i + 1
			break
		}
	}
	for i := range start {
		each(o.At(i), compacted)
	}
	var now sentTurn
	for i := start; i < o.Len(); i++ {
		h := o.At(i)
		switch r := c.recs[h-1]; {
		case r.kind&(kindAssistant|kindVirtual) == kindAssistant:
			at, joins := opened[r.reply]
			if r.reply == 0 || !joins {
				now.replies, now.opened = now.replies+1, int32(i+1)
				at = now
				opened[r.reply] = now
			}
			for _, id := range c.callsOf(h) {
				if call := &calls[id-1]; call.use == 0 {
					call.use, call.at = int32(i+1), at
				} else {
					call.again = true
				}
			}
		case r.kind&(kindUser|kindResult|kindVirtual) == kindUser|kindResult:
			for _, id := range c.callsOf(h) {
				if call := &calls[id-1]; call.result == 0 {
					call.result = int32(i + 1)
				}
			}
		case r.kind&(kindUser|kindAssistant) != 0:
			now.others++
		}
		turns[i] = now
	}
	for i, newest := start, int32(0); i < o.Len(); i++ {
		if h := o.At(i); c.recs[h-1].kind&(kindUse|kindVirtual) == kindUse {
			for _, id := range c.callsOf(h) {
				if calls[id-1].result != 0 {
					newest = max(newest, calls[id-1].at.opened)
				}
			}
		}
		paired[i] = newest
	}
	// answered is what becomes of one block, of a record at place i.
	use := func(_ int, id chainCallID) chainVerdict {
		switch call := calls[id-1]; {
		case call.again:
			return verdict(verdictUnknown, whyPart)
		case call.result == 0:
			return verdict(verdictUnknown, whyUnanswered)
		case call.result < call.at.opened:
			return verdict(verdictUnknown, whyBetween)
		}
		return sent
	}
	result := func(i int, id chainCallID) chainVerdict {
		call := calls[id-1]
		switch {
		case call.use == 0, call.result != int32(i+1):
			return verdict(verdictNo, whyNoCall)
		case call.again:
			return verdict(verdictUnknown, whyPart)
		case call.at.opened > int32(i+1):
			return verdict(verdictUnknown, whyBetween)
		case turns[i].others != call.at.others:
			return verdict(verdictUnknown, whyBetween)
		case turns[i].replies != call.at.replies && paired[i] <= call.at.opened:
			// Past replies whose calls all went, it is sent beside its own.
			return verdict(verdictUnknown, whyLateResult)
		case turns[i].replies != call.at.replies:
			return verdict(verdictNo, whyLateResult)
		}
		return sent
	}
	for i := start; i < o.Len(); i++ {
		h := o.At(i)
		r := c.recs[h-1]
		answer := sent
		switch {
		case r.kind&kindSystem != 0:
			answer = verdict(verdictUnknown, whySystem)
		case r.kind&(kindUse|kindVirtual) == kindUse|kindVirtual:
			answer = verdict(verdictNo, whyVirtual)
		case r.kind&kindVirtual != 0:
			answer = verdict(verdictUnknown, whyVirtual)
		case r.kind&kindUse != 0:
			answer = c.sentBlocks(h, i, use)
		case r.kind&kindResult != 0:
			answer = c.sentBlocks(h, i, result)
		}
		each(h, answer)
	}
}

// sentBlocks is the answer of record h, at place i, by its blocks' own: theirs
// where they share one, else whyPart.
func (c *threadChain) sentBlocks(h chainHandle, i int, block func(int, chainCallID) chainVerdict) chainVerdict {
	var answer chainVerdict
	for n, id := range c.callsOf(h) {
		if v := block(i, id); n == 0 {
			answer = v
		} else if v != answer {
			return chainVerdict{handed: verdictUnknown, why: whyAt(whyPart)}
		}
	}
	return answer
}
