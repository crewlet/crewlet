# ADR-0214: A text names another tool only to a reader offered it

- **Status:** accepted
- **Authority:** `internal/tools`
- **Enforced-by:**
  - `internal/engine.TestARunIsToldOfTheCommentAndAccessToolsOnlyWhereItsCompanyRunsWorklet`
  - `internal/tools.TestADescriptionNamesAnotherToolOnlyToAReaderOfferedIt`
  - `internal/agent/builtin.TestEveryDescriptionNamesOnlyToolsItsCatalogueOffers`
  - `internal/agent/builtin.TestAnAnswerNamesAnotherToolOnlyToACallerOfferedIt`
  - `internal/agent/builtin.TestAnArgumentsSourceIsSaidBesideItsSchema`
  - `internal/agent/builtin.TestMyWorkPromisesTheCallThatAnswersAQuestionExactlyWhereItsAnswerHandsIt`
  - `internal/sandbox.TestARunIsToldOfTheWorkItLeavesRunningOnlyWhereItIsListedTheChoice`
  - `internal/tools.TestACallCarriesItsCallersOffer`
  - `internal/tools.TestAnOfferIsOneCalls`
  - `internal/api/mcpbridge.TestARunIsToldOfAToolOnlyWhereItsBridgeListsIt`
  - `internal/engine.TestARunIsToldOfFinishRunOnlyWhereItsBridgeListsIt`
  - `internal/agent/builtin.TestAPageCommentNamesTheCommentToolOnlyToAReaderOfferedIt`
  - `internal/agent/builtin.TestAskAndWaitNamesTheCommentToolOnlyToARunOfferedIt`
  - `internal/agent/builtin.TestAskAndWaitNamesFinishRunOnlyToARunOfferedIt`
  - `internal/agent/builtin.TestCancelFollowUpNamesTheOtherFollowUpToolsOnlyToAReaderOfferedThem`
  - `internal/agent/builtin.TestWithdrawAskDescribesOnlyWhatItsSeatHas`
  - `internal/agent/builtin.TestAGrowthRefusalNamesAToolToAskWithOnlyWhereTheSeatIsOfferedIt`
  - `internal/agent/builtin.TestACallAboveItsToolIsSentToTheOneForIt`
  - `internal/agent/builtin.TestAnArtifactCommentAskingAPersonIsRefusedNamingOnlyItsCallersTools`
  - `internal/agent/builtin.TestNoAuthorsDecisionMayOfferAGrant`
  - `internal/capability.TestYourAccessNamesRequestAccessOnlyToASeatOfferedIt`
  - `internal/engine.TestTheAskBriefNamesWhomTheParkCanResolve`
  - `internal/sandbox.TestARunIsToldHowToAskAPersonForTheToolsItIsListed`
  - `internal/growth.TestTheWayUpNamesAToolToAskWithOnlyWhereTheSeatIsOfferedIt`
  - `internal/growth.TestAMethodOutsideAToolIsToldApartByWhereItIs`
  - `internal/growth.TestAClassToolSaysWhatLiesAboveIt`
  - `internal/growth.TestAToolsDescriptionNamesNoToolAboveItsClass`
  - `internal/growth.TestACuratedToolNamesTheToolThatMakesWhatLiesPastItOnlyToAReaderOfferedIt`
  - `internal/growth.TestACuratedToolsThenIsWhatItsWordsSayLiesPastIt`
  - `internal/api.TestABuiltinsRowReadsAsItsSeatsExecutorRunsAreToldIt`
  - `internal/api/operator.TestAnAssistantIsToldOfAnotherToolOnlyWhereItsCatalogueOffersIt`
  - `internal/sandbox/executor.TestTheSeatsMemorySectionNamesNoToolALaunchDecides`
  - `internal/advisor/modelpass.TestARunIsToldOnlyOfToolsItHas`
- **Cost-when-tried:** held one site at a time, it drifted: a browser run's paragraph named `comment_on_work_item` only where the run held it while the ask brief beside it named the tool to every run, and "Your access" named `request_access` "where your tools include it" to every seat of a company that registers none.
- **Tag-status:** unreleased

## The decision

A text a model reads names another tool only where that model is offered the
tool: a tool's description, a run's or a seat's standing instructions, a
result and a refusal alike. Each is written from its reader's tools (a
surface's active names; a run's listing, which its bridge renders every
description among and puts on every call, so a tool the surface holds and the
bridge does not list, `finish_run` where the box never asks, is named to no
such run; an operator's catalogue, which its dispatch renders every
description among and puts on every call; the seat's epoch registry less what
is withheld from it), never from the company's tracker, a flag or a case per
site; a text that cannot learn its reader's tools names none, and says what
every reader holds instead, a message. A text written before its reader's tools
are known, as a seat's executor prompt is before a launch picks the member of
its chain, names none of the tools a launch decides; the launch writes those
lines from what the run is listed. An argument's schema is not rendered among
a reader's tools, so it names none its catalogue may lack: its description
says where. Every half a catalogue is built from may be absent, so a text holds
to this whichever is. An offer is one call's: a call made from within another
carries its own caller's. `internal/tools` carries the mechanism
(`DescribedAmong`, `WithOffered`, `WithListed`, `Offers`,
`Surface.ToolDefsListed`); a package whose text names a tool takes the reader's
offer from it, or from its caller where it cannot import it.

## Why the obvious alternative is wrong

A branch on the company's tracker reads the wrong fact: a seat's tools are cut
for other reasons too (a builtin withheld from its role, a phase offering
fewer), and the branch would still name a tool to a seat that lacks it. A
hedge in the text ("where your tools include it") names the tool to every
reader, and a model told to call a tool calls it.

## What this does not decide

Which tools a reader is offered: `builtin.Register`, `builtin.OperatorTools`,
the withheld builtins and each phase's surface decide that. Text a person reads
(the dashboard, the documentation) describes every tool, and a tool may name
itself. What a reader is handed as it was written is not rewritten for its
tools: text somebody else wrote, fenced (ADR-0040); the seat's own past
sessions, which `list_sessions` and `read_session` fence and Hermes Agent's
`session_search` hands its model unfenced (ADR-0073); and the seat's harness
memory, which travels with it unfenced (ADR-0211). Ask Crewlet's model is
handed its own catalogue and prompt (`internal/assistant`), which no surface of
`internal/tools` serves.
