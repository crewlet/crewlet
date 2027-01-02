# ADR-4657: An agent goes only to a server that has what its work runs on, and no missing sign-in stops one that runs

- **Status:** accepted
- **Authority:** `internal/seat/placement`
- **Enforced-by:**
  - `internal/seat/placement.TestANodeServesASeatAsTheWorstOfWhatItLacksLets`
  - `internal/seat/placement.TestAFreeSeatFallsToTheNodeThatServesItBest`
  - `internal/seat/placement.TestASeatWaitsForItsNodeWhereNoOtherIsSignedIn`
  - `internal/seat/placement.TestWhatANodeLacksReadsOffItsRow`
  - `internal/seat.TestANodeGivesUpWhatItsMachineCannotRun`
  - `internal/seat.TestANodesFirstRowSaysWhatItLacks`
  - `internal/seat.TestNoAgentWaitsForARemovedNode`
  - `internal/engine.TestAnAgentNeedsWhatItsWorkRunsOn`
  - `internal/engine.TestEveryNodeWorksOutTheSameNeeds`
  - `internal/engine.TestAFleetsWorkGoesToTheMembersThatTheNodeCanRun`
  - `internal/engine.TestANodeSaysWhatItsMachineIsWithout`
  - `internal/engine.TestWhatIsMissedForAMomentMovesNoAgent`
  - `internal/engine.TestNoAgentIsTakenBeforeTheMachineIsRead`
  - `internal/engine.TestAnAgentWaitsForANodeWithItsHarness`
  - `internal/engine.TestARestoreOntoOneServerWaitsForNoOther`
  - `internal/engine.TestAMachineOutsideTheClusterTakesTheCompany`
  - `internal/engine.TestAgentsThatNoNodeCanRunAreFoundByWhatTheirModelsRunIn`
  - `internal/providers/llm/harness.TestAnAnsweredCallOutdoesAReadingThatFindsNoSignIn`
  - `internal/providers/llm/harness.TestAnAnswerSpeaksForNoSignInThatChangedMeanwhile`
  - `internal/sandbox.TestAHostWithoutAContainerRuntimeRefusesItsBoxesAlone`
  - `internal/sandbox.TestADirectBoxFindsWhatTheEngineFinds`
  - `internal/sandbox/executor.TestEveryRunStartsTheProgramItsProfileNames`
  - `internal/api/queries.TestTheFleetSaysWhatKeepsAnAgentFromEveryNode`
- **Tag-status:** unreleased

## The decision

An agent went to any server that its `placement` allows, by load alone. One without the
program of the agent's model, without a container runtime or without the model's sign-in took
it all the same, and each of its runs failed there while another server could have done it. So
every server had to be made like the others before it joined, or each agent be given a
placement by hand.

Now every node works out from the company's settings what each agent's work runs on, and says
on its presence row what of that its own machine is without. Each node weighs every agent
against every row alike, so they agree without asking each other, as they do on load
(ADR-3245).

- **The cell and the programs that its work runs in are needed.** A node without one of them
  never runs the agent. Where no node has them the agent waits, and the dashboard and an alarm
  say which node is without what.
- **A model's sign-in is a reason to move, never to stop.** The agent goes where its model is
  signed in, and one that runs stays where it is. Where no node is signed in, it waits for the
  one it was on, until somebody removes that one or restores the company without it. A harness
  can be signed in by a way that the engine doesn't see, so a call that was answered outdoes a
  reading that finds no sign-in.
- **A tool server's program decides between nodes that are alike in the rest.** An agent does
  most of its work without one tool.
- **Of several models that can do the work, one is enough.** An LLM fleet's members may start
  other programs, and run in other cells. The agent goes wherever one of them can run, and the
  fleet's balancer leaves out those that can't on that node.

**Only what is certain is a need.** One too many keeps an agent from a node where it would
work, and nobody can tell why; one left out shows as work that failed on that node and says
what it lacked, as before. So the programs of a fallback are none, nor is one that a box's own
setup may install.

**A row names what is missing, never what is there.** What a machine has is endless, and what
it lacks of what this company's agents need is mostly nothing. A kind of thing that a build
doesn't know is one that no agent it weighs needs, so two builds can share a fleet.

**What is missed for a moment moves nobody.** A daemon restarts, a harness is replaced by its
newer self. A node says that something has gone only after two minutes without it, and that it
is there as soon as it is.

**A machine that can't make a cell takes the company's settings all the same.** It was refused
them, or didn't start, over a cell that no agent of its own might ever use. Now only a box
asked of it is refused, and no agent that needs one is given to it.

## Why the obvious alternatives are wrong

- **Labels that a person gives each node** say what somebody once wrote, and go stale with the
  first harness that is installed or removed. They stay for what no machine can tell: who pays
  for it, where it stands, what it may be used for.
- **Hand on a run that can't start** to a node where it can: what a seat is doing is held by
  the one node that runs the seat, so it's the seat that has to move, and it would move again
  at each run.
- **Refuse a node that lacks anything**: then adding a server means making it like the others,
  which is what this is to spare.
- **Install what is missing**: a harness comes under its maker's terms, a container runtime
  takes the machine's administrator, and Crewlet has neither's word.
- **Keep an agent off a node where its model isn't signed in**: a reading that is wrong would
  stop every agent of that model at once, on every node.
