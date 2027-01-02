# What the host says of its machine and goes by.
BREAKS = [
 ('what failed is kept without what it runs in', 'internal/seat/sweep.go', '\t\tif me.Fit(s) < placement.Unfit {', '\t\tif s.Placement.Matches(h.nodeID, h.profile.Labels) {', './internal/seat/', 'TestANodeForgetsItsFailuresOfSeatsItMayRunNoMore'),
 ('what failed is forgotten without a sign-in', 'internal/seat/sweep.go', '\t\tif me.Fit(s) < placement.Unfit {', '\t\tif me.Fit(s) < placement.Unsigned {', './internal/seat/', 'TestANodeForgetsItsFailuresOfSeatsItMayRunNoMore'),
 ('said with the next heartbeat', 'internal/seat/sweep.go', ' || !slices.Equal(h.lacking, lacking)\n', '\n', './internal/seat/', 'TestANodeGivesUpWhatItsMachineCannotRun'),
 ('the first row says nothing of it', 'internal/seat/host.go', '\th.stand(false, !h.admits(ctx))\n', '\tadmits := h.admits(ctx)\n\th.mu.Lock()\n\th.closed = !admits\n\th.mu.Unlock()\n', './internal/seat/', 'TestANodesFirstRowSaysWhatItLacks'),
 ('its row does not say it', 'internal/seat/sweep.go', 'me.Starting, me.Lacks = h.withdrawn, h.closed, h.starting, h.lacking', 'me.Starting = h.withdrawn, h.closed, h.starting', './internal/seat/', 'TestANodeGivesUpWhatItsMachineCannotRun|TestANodesFirstRowSaysWhatItLacks'),
 ('the hook is not asked', 'internal/seat/host.go', '\t\tlacks:           cfg.Lacks,\n', '', './internal/seat/', 'TestANodeGivesUpWhatItsMachineCannotRun|TestANodesFirstRowSaysWhatItLacks|TestAWaitingAgentIsNotLookedForOnEveryPass'),
 ('said at every look', 'internal/seat/sweep.go', '\tif len(waits) > 0 && !maps.Equal(waits, h.seen.waiting) {', '\tif len(waits) > 0 {', './internal/seat/', 'TestAWaitingAgentIsNotLookedForOnEveryPass'),
 ('not kept which wait', 'internal/seat/sweep.go', '\th.seen.waiting = waits\n', '', './internal/seat/', 'TestAWaitingAgentIsNotLookedForOnEveryPass'),
 ('it does not say for which node', 'internal/seat/sweep.go', '\t\twaits[handle] = last[handle]\n', '\t\twaits[handle] = ""\n', './internal/seat/', 'TestAWaitingAgentIsNotLookedForOnEveryPass'),
 ('what is missing of every seat', 'internal/seat/sweep.go', 'len(missing) > 0 && slices.Contains(named, seat.Handle) {', 'len(missing) > 0 {', './internal/seat/', 'TestASeatNobodyCanRunIsSaidWithWhatIsMissing'),
 ('nothing missing said', 'internal/seat/sweep.go', '\t\t\t"missing", missingFor(plan, seats, plan.Unplaceable),\n', '', './internal/seat/', 'TestASeatNobodyCanRunIsSaidWithWhatIsMissing'),
 ('a waiting seat looked for on every pass', 'internal/seat/sweep.go', 'len(plan.Placeable())-h.stillWaiting(plan)', 'len(plan.Placeable())', './internal/seat/', 'TestAWaitingAgentIsNotLookedForOnEveryPass'),
 ('waiting whatever the company says by now', 'internal/seat/host.go', 'waited && !h.removed(last) && plan.Waits(seat, last) {', 'waited && !h.removed(last) {', './internal/seat/', 'TestAWaitingAgentIsNotLookedForOnEveryPass'),
 ('counted as waiting for one that is removed', 'internal/seat/host.go', 'waited && !h.removed(last) && plan.Waits(seat, last) {', 'waited && plan.Waits(seat, last) {', './internal/seat/', 'TestNoAgentWaitsForARemovedNode'),
 ('waiting for one that is removed', 'internal/seat/sweep.go', 'ok && !h.removed(node) {', 'ok {', './internal/seat/', 'TestNoAgentWaitsForARemovedNode'),
]
