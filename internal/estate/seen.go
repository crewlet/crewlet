package estate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// seenLook is how long a node waits for rows an answer about who may act was read
// from before it asks whether the log holds them at all ([Backend.Beyond]).
//
// HALF THE READ BUDGET, which leaves the other half for the barrier (60 ms healthy)
// and for this node to reach the end it found: question, end and answer fit one
// [CallerAttempt], which is the budget and a reply's margin. An applier is
// milliseconds behind its peers, so a sound one is there long before.
const seenLook = statelog.ReadBudget / 2

// identityRows is what a data node says of its identity rows before it answers who
// may act from them.
type identityRows struct {
	// through is how far they go, read BEFORE the answer is, so what is read after
	// holds at least that much. Unknown where the node can't say.
	through iamdomain.Through

	// end is where the log ends, where what the asker saw lies past it.
	end iamdomain.Through

	// why is what keeps the node from answering, empty where it may; waited is the
	// position it waited its whole bound for in vain ([reply.Waited]).
	why    string
	waited []statelog.Position
}

// sinceSeen is this node's identity rows, once they are no older than those the
// asker's last answer about who may act came from.
//
// WHAT WAS SEEN PAST THE LOG'S END WOULD LOCK THE ASKER OUT: a log restored from an
// older copy has lost it, and no node ever gets there. So a node still behind it
// after [seenLook] asks for the end, answers once it holds that, and tells the asker
// ([reply.End]). A node that can't say where the end is, or whose own rows are past
// it, only waits.
func sinceSeen(ctx context.Context, self string, b Backend, seen iamdomain.Through, spent statelog.Spent) identityRows {
	if b.Identity == nil {
		// The operation says it holds none.
		return identityRows{}
	}
	rows := identityRows{through: b.Identity.Through()}
	switch {
	case !seen.Known() || rows.through.Supersedes(seen):
		return rows
	case b.Reached == nil || !rows.through.Behind(seen):
		// ANOTHER LOG'S, MADE EARLIER, or nobody knows whose: nothing to wait for.
		rows.why = fmt.Sprintf("%s's identity rows are not known to hold what the asking node's last "+
			"answer was read from, at %s", self, seen.At)
		return rows
	}
	asked, budget, paid := time.Now(), statelog.ReadBudget, spent.WaitedFor(seen.At)
	if paid {
		budget = 0
	}
	whole, cancel, bound := statelog.WaitWithin(ctx, budget)
	defer cancel()
	goal := seen
	if !paid && b.Beyond != nil {
		first, stop := context.WithTimeout(whole, seenLook)
		behind := b.Reached(first, seen.At)
		stop()
		if errors.Is(behind, context.DeadlineExceeded) && whole.Err() == nil {
			end, beyond, err := b.Beyond(whole, seen.At, asked)
			switch {
			case err != nil:
				log.DebugContext(ctx, "estate_log_end_unknown", "node", self, "position", seen.At.String(),
					"error", err)
			case beyond && end.Packed() > rows.through.At.Packed():
				goal = iamdomain.Through{At: end, KeyedTo: seen.KeyedTo}
				rows.end = goal
				log.WarnContext(ctx, "estate_seen_past_log_end", "node", self, "position", seen.At.String(),
					"end", end.String(), "detail", "a node was answered from identity rows the log no longer "+
						"holds, so it goes by the log's end from now on; a broker restored from an older copy "+
						"loses what came after it")
			}
		}
	}
	behind := b.Reached(whole, goal.At)
	// WHERE THE ROWS ARE IS READ AGAIN, whatever ended the wait.
	if rows.through = b.Identity.Through(); rows.through.Supersedes(goal) {
		return rows
	}
	switch {
	case errors.Is(behind, statelog.ErrWaitAbandoned):
		rows.why = fmt.Sprintf("%s stopped applying its log before it reached %s", self, goal.At)
	case paid:
		rows.why = fmt.Sprintf("%s has not applied %s, which a node asked before it already waited a whole "+
			"bound for — so it waited for nothing", self, goal.At)
	default:
		rows.why = fmt.Sprintf("%s has not applied %s within %s", self, goal.At, bound)
		rows.waited = []statelog.Position{goal.At}
	}
	return rows
}
