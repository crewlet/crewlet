# ADR-3245: Seats are spread by what their agents use, not by number

- **Status:** accepted
- **Authority:** `internal/seat/placement`
- **Enforced-by:**
  - `internal/seat/placement.TestAFleetThatRestartsKeepsItsArrangement`
  - `internal/seat/placement.TestASeatIsGivenOnlyWhereThatIsWorthAnInterruptedAgent`
  - `internal/seat/placement.TestNothingIsGivenToANodeThatWouldNotStartIt`
  - `internal/seat.TestSeatsFallByWhatTheyUseAndWhatEachNodeHas`
  - `internal/seat.TestAFleetOfHostsComesToRest`
  - `internal/seat.TestAFleetAtRestIsNotLookedAt`
  - `internal/sandbox.TestASeatsLoadIsWhatItsRunsUseOnAverage`
  - `internal/engine.TestSeatsAreSpreadByWhatTheirRunsCameTo`
  - `internal/engine.TestThePresenceLeaseAtItsWorstFitsItsBound`
  - `internal/seat.TestASeatANodeCannotKeepGoesToAPeerAtOnce`
  - `internal/seat/placement.TestASeatIsGivenOnlyWhereItThenFalls`
- **Tag-status:** unreleased

## The decision

A run starts on the node that holds its agent, so what evens a fleet out is where the
agents are. They are spread by what their runs use of a machine, against what each
machine has for runs, and nobody sets a weight or a number.

- **Every node works out the whole arrangement and does its own part.** The inputs are
  tables all of them read alike: the nodes' rows, the seats' leases and what each seat's
  runs used. There is no coordinator to elect and no plan to store; the lease alone
  says who holds a seat, so a node that read a moment late costs one refused claim.
- **What an agent uses is an average over days**, its idle time averaged in: processor
  time, and memory for as long as it was held. A run counts for half after a week. It is
  kept in the seat's record beside what its boxes used at most (ADR-0194), which answers
  another question: how much room its next run needs.
- **A free agent goes back where it was**, unless that would leave the fleet clearly
  uneven. A node waits half a minute for the one an agent falls to, longer while that one
  takes others and no other is ready, and a node says itself what it will not take, so that
  nobody waits for that.
- **An agent is given away only where that is worth interrupting it**: both nodes end up
  less full than the giving one was, and the taking one under three quarters of that.
  Simulated for 8 to 60 agents on 2 to 6 alike machines, over twelve weeks in which their
  loads drift, a fleet moves one agent in one and a half to ten weeks. At nine tenths it
  moves three to six times as many, for a fullest machine at most a thirtieth less full.
- **And only to a node that will serve it**: the one every node then deals it to, by the
  same rule as any free agent, or it would lie there with nobody. A node says which agents
  it failed to start or could not keep, and each failure counts for longer than the last,
  from a quarter of an hour to a day. Without that, an agent one node cannot start would be
  stopped and sent there at every chance, because its move is often the one that evens the
  fleet out most.
- **How full a node is only ever compares nodes.** It refuses no agent a place: one that
  only one node may run goes there however full it is. What a run may take of a full
  machine is ADR-3163's.

## Why the obvious alternative is wrong

The obvious shape is an even number of agents a node, `ceil(agents / nodes)`. One agent
that builds a large project uses more than twenty that write messages, so an even number
is an uneven fleet: in the same simulation the fullest machine carries 1.4 to 2.0 times
what the average one does, against 1.1 to 1.4 times spread by load. An even number also
gives a machine with twice the cores no more agents than its neighbour.

The other shape spreads by what the nodes are using now. A reading of this minute moves
agents after every build, and each move interrupts one.

A coordinator that decides for all would be simpler to reason about and one more thing
to elect, to fail over and to disagree with its nodes about who is alive.

## What this does not decide

Which nodes an agent may run on (`role.placement`), how many runs a node or an agent has
at once (ADR-3163, ADR-0169), and adding or removing machines where the whole fleet is
the wrong size.
