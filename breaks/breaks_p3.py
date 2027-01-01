# Planted mistakes in internal/seat/placement: what a node lacks, and where a seat goes for it.
N, P, S = "internal/seat/placement/needs.go", "internal/seat/placement/placement.go", "internal/seat/placement/spread.go"
K = "./internal/seat/placement/"
FIT = "TestANodeServesASeatAsTheWorstOfWhatItLacksLets"
MISS = "TestWhatASeatMissesIsNamed"
ROW = "TestARowSaysFirstWhatKeepsASeatAway"
META = "TestWhatANodeLacksReadsOffItsRow"
COMPUTE = "TestComputeSaysWhereASeatMayGoAndWhereItMayStay"
FREE = "TestAFreeSeatFallsToTheNodeThatServesItBest"
FEW = "TestASeatThatOneNodeServesBestIsDealtBeforeAHeavierOne"
WAIT = "TestASeatWaitsForItsNodeWhereNoOtherIsSignedIn"
LONG = "TestASeatWaitsLongerForANodeThatServesItBetter"
GOES = "TestASeatGoesWhereItIsServedBetter"
NOW = "TestASeatIsGivenOnlyWhereItIsServedBetterNow"
EVEN = "TestASeatIsEvenedOutOnlyAmongNodesThatServeItAsWell"
SIM = "FuzzAFleetComesToRest"
OVER = "TestThePlanAsSeenFromOutsideTheFleet"
BREAKS = [
 ("every sign-in of a group wanted", N, "return len(group) > 0 && !slices.ContainsFunc(group, func(t Thing) bool { return !slices.Contains(lacks, t) })", "return slices.ContainsFunc(group, func(t Thing) bool { return slices.Contains(lacks, t) })", K, FIT),
 ("a group that names nothing is missing", N, "return len(group) > 0 && !slices", "return !slices", K, FIT),
 ("the placement left out of the one question", N, "	if !s.Placement.Matches(n.ID, n.Labels) {", "	if s.Placement.Node == \"nobody\" {", K, FIT),
 ("one thing said twice", N, "if _, twice := seen[t]; !twice {", "if _, twice := seen[t]; !twice || twice {", K, MISS + "|" + ROW),
 ("things said as the seats list them", N, "range slices.Sorted(slices.Values(list)) {", "range list {", K, ROW),
 ("the tools said first", N, "inOrder(runs, signIns, tools), has)", "inOrder(tools, signIns, runs), has)", K, ROW),
 ("a list dropped for one entry", N, "				out = append(out, Thing(s))\n			}", "				out = append(out, Thing(s))\n			} else {\n				return nil\n			}", K, META),
 ("the row doesn't say it", P, "	if len(n.Lacks) > 0 {", "	if len(n.Lacks) > 9 {", K, "TestProfileRoundTripsThroughLeaseMeta"),
 ("a seat may go wherever it may be", P, "range []Fit{Short, Unsigned} {", "range []Fit{Unsigned} {", K, COMPUTE),
 ("a seat may go nowhere while nobody is signed in", P, "range []Fit{Short, Unsigned} {", "range []Fit{Short} {", K, COMPUTE),
 ("no seat waits", P, "	if last == \"\" || seat.Placement.Node != \"\" ||", "	if last != \"\" || seat.Placement.Node != \"\" ||", K, WAIT),
 ("a seat waits wherever nobody is signed in", P, "	return i < 0 || !slices.Contains(p.homes[seat.Handle], i) && seat.Placement.Matches(last, p.Nodes[i].Labels)", "	return i < 0 || seat.Placement.Matches(last, p.Nodes[i].Labels)", K, WAIT),
 ("a seat waits for a node its placement leaves out", P, "	return i < 0 || !slices.Contains(p.homes[seat.Handle], i) && seat.Placement.Matches(last, p.Nodes[i].Labels)", "	return i < 0 || !slices.Contains(p.homes[seat.Handle], i)", K, WAIT),
 ("a pinned seat waits for another", P, "	if last == \"\" || seat.Placement.Node != \"\" ||", "	if last == \"\" ||", K, WAIT),
 ("a seat waits though one is signed in", P, " || p.Best(seat.Handle) != Unsigned {", " {", K, WAIT + "|" + FREE),
 ("how full before how well", S, "			cmp.Compare(serve.at(i), serve.at(best)),\n			cmp.Compare(n.with(load), f.nodes[best].with(load))) < 0 {", "			cmp.Compare(n.with(load), f.nodes[best].with(load)),\n			cmp.Compare(serve.at(i), serve.at(best))) < 0 {", K, FREE),
 ("how well before how often it failed", S, "			cmp.Compare(n.failures(seat.ID), f.nodes[best].failures(seat.ID)),\n			cmp.Compare(n.rest, f.nodes[best].rest),\n			cmp.Compare(serve.at(i), serve.at(best)),", "			cmp.Compare(serve.at(i), serve.at(best)),\n			cmp.Compare(n.failures(seat.ID), f.nodes[best].failures(seat.ID)),\n			cmp.Compare(n.rest, f.nodes[best].rest),", K, FREE),
 ("back to its last node whatever that lacks", S, "	if at >= 0 && f.rank(seat, at).compare(best) > 0 {", "	if at >= 0 && f.nodes[at].failures(seat.ID) > best.failures {", K, FREE),
 ("every node counted as a choice", S, "		if f.fits[seat.Handle].at(i) == best {", "		if f.fits[seat.Handle].at(i) >= best {", K, FEW),
 ("a waiting seat dealt all the same", S, "			delete(s.falls, seat.Handle)\n			continue\n", "			delete(s.falls, seat.Handle)\n", K, WAIT),
 ("nobody told of a waiting seat", S, "			waiting = append(waiting, seat.Handle)\n", "", K, WAIT),
 ("passed over for one that serves it worse", S, "return ready && !passed && id != x.to && serve.at(i) <= atMost", "return ready && !passed && id != x.to && serve.at(i) <= max(atMost, Unfit)", K, LONG),
 ("given for its tools to one that serves it as well", S, "func(i int) bool { return serve.at(i) < here(seat) })", "func(i int) bool { return i != f.me && serve.at(i) <= here(seat) })", K, GOES + "|" + EVEN),
 ("the first in name given, not the worst served", S, "			if to < 0 || found && cmp.Or(cmp.Compare(here(out.seat), here(seat)),\n				cmp.Compare(serve.at(to), f.fits[out.seat.Handle].at(out.to))) >= 0 {", "			if to < 0 || found {", K, GOES),
 ("given to the emptiest that serves it better", S, ("			cmp.Compare(serve.at(i), serve.at(to)),\n			cmp.Compare(nodes[i].with(load), nodes[to].with(load))) < 0) {", "	load, serve := f.weighs[seat.Handle], f.fits[seat.Handle]\n	to := -1"), ("			cmp.Compare(nodes[i].with(load), nodes[to].with(load))) < 0) {", "	load := f.weighs[seat.Handle]\n	to := -1"), K, GOES),
 ("said to be for what the other lacks too", S, "		func(t Thing) bool { return slices.Contains(lacks, t) })", "		func(t Thing) bool { return slices.Contains(lacks, t) && m.to < 0 })", K, GOES),
 ("given where it then doesn't fall", S, "			if f.home(seat, f.last(seat, f.nodes[to].ID, &free), &free) == to {", "			if free.to == \"\" {", K, NOW),
 ("two given for their tools in a pass", S, "		move.For = f.gains(own)\n		return []Move{move}, true", "		move.For = f.gains(own)\n		moves = []Move{move}\n		if next, more := f.better(without(free, own.seat), may); more {\n			moves = append(moves, f.move(next))\n		}\n		return moves, true", K, GOES),
 ("an evening move beside it", S, "		return []Move{move}, true\n	}\n	left := make", "		moves, free = []Move{move}, without(free, own.seat)\n	}\n	left := make", K, GOES),
 ("given to a node that is busy", S, "		if busy[f.me] || !open[own.to] {", "		if busy[f.me] {", K, NOW),
 ("given while this node is busy", S, "		if busy[f.me] || !open[own.to] {", "		if !open[own.to] {", K, NOW),
 ("given to one that lately failed it", S, "failed == before && nodes[i].failures(seat.ID) == 0 && (to < 0", "(failed == before || failed) && (to < 0", K, NOW + "|TestNothingIsGivenToANodeThatWouldNotStartIt"),
 ("nothing says what it is given for", S, "		move.For = f.gains(own)\n", "", K, GOES),
 ("no other look after it", S, "		return []Move{move}, true\n	}\n	left := make", "		return []Move{move}, false\n	}\n	left := make", K, GOES + "|" + NOW),
 ("evened out to one that serves it worse", S, "return i != from && serve.at(i) == serve.at(from) })", "return i != from && serve.at(i) >= serve.at(from) })", K, EVEN),
 ("evened out to one that serves it better", S, "return i != from && serve.at(i) == serve.at(from) })", "return i != from && serve.at(i) <= serve.at(from) })", K, EVEN + "|" + SIM),
 ("evened out beside a better one", S, "		return !nodes[i].Closed && f.rank(m.seat, i).compare(f.rank(m.seat, m.to)) < 0 ||\n			f.draws", "		return f.draws", K, EVEN),
 ("a tool's program judged like the work's", N, "	case len(among(n.Tools, lacks)) > 0:\n		return Short", "	case len(among(n.Tools, lacks)) > 0:\n		return Unfit", K, FIT),
 ("a sign-in before the cell", N, "	case len(among(n.Runs, lacks)) > 0:\n		return Unfit\n	case len(n.unsigned(lacks)) > 0:\n		return Unsigned\n", "	case len(n.unsigned(lacks)) > 0:\n		return Unsigned\n	case len(among(n.Runs, lacks)) > 0:\n		return Unfit\n", K, FIT),
 ("what is missing of a group named beside the one there", N, "		if hasNone(group, lacks) {\n			out = append(out, group...)\n		}", "		out = append(out, among(group, lacks)...)", K, MISS),
 ("what the seat doesn't need named", N, "	return inOrder(among(n.Runs, lacks), n.unsigned(lacks), among(n.Tools, lacks))", "	return inOrder(among(n.Runs, lacks), n.unsigned(lacks), lacks)", K, MISS),
 ("a missing tool keeps it away", N, "	return inOrder(n.unsigned(lacks))\n", "	return inOrder(n.unsigned(lacks), among(n.Tools, lacks))\n", K, MISS),
 ("a sign-in named beside the cell that keeps it away", N, "	if runs := among(n.Runs, lacks); len(runs) > 0 {\n		return inOrder(runs)\n	}", "	if runs := among(n.Runs, lacks); len(runs) > 0 {\n		return inOrder(runs, n.unsigned(lacks))\n	}", K, MISS),
 ("no sign-in keeps it away", N, "	return inOrder(n.unsigned(lacks))\n", "	return nil\n", K, MISS),
 ("a row that is never cut", N, "err != nil || bytes > MaxLacksBytes {", "err != nil {", K, ROW),
 ("a name counted by its own bytes", N, "		if bytes += len(raw) + len(\",\"); err", "		if bytes += len(t) + len(raw)*0 + 3; err", K, ROW),
 ("a row cut before it is full", N, "err != nil || bytes > MaxLacksBytes {", "err != nil || bytes > MaxLacksBytes/2 {", K, ROW),
 ("kept only where it might be taken", P, "		if slices.ContainsFunc(named, func(i int) bool { return plan.Nodes[i].ID == me && serve.at(i) < Unfit }) {", "		if slices.ContainsFunc(homes, func(i int) bool { return plan.Nodes[i].ID == me && serve.at(i) < Unfit }) {", K, COMPUTE),
 ("kept where it cannot run", P, "plan.Nodes[i].ID == me && serve.at(i) < Unfit }", "plan.Nodes[i].ID == me && serve.at(i) <= Unfit }", K, COMPUTE),
 ("whoever asks holds a seat", P, "func Over(seats []Seat, live []NodeProfile) Plan { return weigh(seats, \"\", seatRunners(live)) }", "func Over(seats []Seat, live []NodeProfile) Plan { return weigh(seats, live[0].ID, seatRunners(live)) }", K, OVER),
 ("whoever asks counted as a node", P, "func Over(seats []Seat, live []NodeProfile) Plan { return weigh(seats, \"\", seatRunners(live)) }", "func Over(seats []Seat, live []NodeProfile) Plan { return Compute(seats, NodeProfile{}, live) }", K, OVER),
 ("a node that takes no seats named as a home", P, "func Over(seats []Seat, live []NodeProfile) Plan { return weigh(seats, \"\", seatRunners(live)) }", "func Over(seats []Seat, live []NodeProfile) Plan { return weigh(seats, \"\", live) }", K, OVER),
 ("kept from a node that its placement leaves out", P, "		if !seat.Placement.Matches(n.ID, n.Labels) {\n			continue\n		}\n		if missing", "		if missing", K, OVER),
 ("kept from a node that could take it", P, "		if missing := seat.Needs.KeptBy(n.Lacks); len(missing) > 0 {", "		if missing := seat.Needs.KeptBy(n.Lacks); len(missing) >= 0 {", K, OVER),
 ("kept from a node for want of a tool", P, "		if missing := seat.Needs.KeptBy(n.Lacks); len(missing) > 0 {", "		if missing := seat.Needs.Missing(n.Lacks); len(missing) > 0 {", K, OVER),
]
