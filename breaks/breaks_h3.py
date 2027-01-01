# What the host says of its machine and goes by (sub-piece 3).
H, W = "internal/seat/host.go", "internal/seat/sweep.go"
K = "./internal/seat/"
GIVES, FIRST = "TestANodeGivesUpWhatItsMachineCannotRun", "TestANodesFirstRowSaysWhatItLacks"
WAITS, SIM, SAYS = "TestAWaitingAgentIsNotLookedForOnEveryPass", "TestAFleetOfHostsComesToRest", "TestASeatNobodyCanRunIsSaidWithWhatIsMissing"
FORGETS = "TestANodeForgetsItsFailuresOfSeatsItMayRunNoMore"
BREAKS = [
 ("what failed is kept without what it runs in", W, "		if me.Fit(s) < placement.Unfit {", "		if s.Placement.Matches(h.nodeID, h.profile.Labels) {", K, FORGETS),
 ("what failed is forgotten without a sign-in", W, "		if me.Fit(s) < placement.Unfit {", "		if me.Fit(s) < placement.Unsigned {", K, FORGETS),
 ("said with the next heartbeat", W, " || !slices.Equal(h.lacking, lacking)\n", "\n", K, GIVES),
 ("the first row says nothing of it", H, "	h.stand(false, !h.admits(ctx))\n", "	admits := h.admits(ctx)\n	h.mu.Lock()\n	h.closed = !admits\n	h.mu.Unlock()\n", K, FIRST),
 ("its row does not say it", W, "me.Starting, me.Lacks = h.withdrawn, h.closed, h.starting, h.lacking", "me.Starting = h.withdrawn, h.closed, h.starting", K, GIVES + "|" + FIRST),
 ("the hook is not asked", H, "		lacks:           cfg.Lacks,\n", "", K, GIVES + "|" + FIRST + "|" + WAITS),
 ("a waiting seat looked for on every pass", W, "len(plan.Placeable())-h.seen.stillWaiting(plan)", "len(plan.Placeable())", K, WAITS),
 ("waiting whatever the company says by now", H, "	for _, seat := range plan.Placeable() {\n		if last, waited := l.waiting[seat.Handle]; waited && plan.Waits(seat, last) {\n			n++\n		}\n	}\n	return n\n", "	return len(l.waiting)\n", K, WAITS),
 ("said at every look", W, "	if len(waits) > 0 && !maps.Equal(waits, h.seen.waiting) {", "	if len(waits) > 0 {", K, WAITS),
 ("not kept which wait", W, "	h.seen.waiting = waits\n", "", K, WAITS),
 ("it does not say for which node", W, "		waits[handle] = last[handle]\n", "		waits[handle] = \"\"\n", K, WAITS),
 ("what is missing of every seat", W, "len(missing) > 0 && slices.Contains(named, seat.Handle) {", "len(missing) > 0 {", K, SAYS),
 ("nothing missing said", W, "			\"missing\", missingFor(plan, seats, plan.Unplaceable),\n", "", K, SAYS),
]
