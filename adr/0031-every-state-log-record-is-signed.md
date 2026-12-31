# ADR-0031: Every state-log record is signed, and the framework verifies before a domain decodes

- **Status:** accepted
- **Authority:** `internal/recordseal`
- **Enforced-by:**
  - `internal/statelog.TestTheApplierIsHandedTheBodyAndTheTableTheFrame`
  - `internal/recordseal.TestATamperedRecordIsRefusedPermanently`
  - `internal/recordseal.TestTheRecordSealLinksNothingOfTheEngine`
  - `internal/engine.TestTheChangeFeedOpensTheFrameBeforeADomainDecodes`
  - `internal/engine.TestATamperedFrameIsStillAcknowledgedAndWakesNobody`
  - `internal/engine.TestAFrameUnderAKeyThisNodeLacksIsDeferredToANodeThatHoldsIt`
  - `internal/estate.TestARequestTheFleetDidNotSignRunsNothing`
  - `internal/estate.TestARequestUnderAKeyThisNodeDoesNotHoldIsAskedElsewhere`
  - `internal/estate.TestAReplyTheRouterCannotBelieveIsNoAnswer`
  - `internal/estate.TestEnvelopeDomainsNeverVerifyAsEachOther`
  - `internal/signedask.TestARequestTheFleetDidNotSignIsBelievedInNothing`
  - `internal/signedask.TestAReplyIsBelievedOnlyWhenBoundToTheQuestion`
  - `internal/engine.TestARemovalTheFleetDidNotSignRemovesNothing`
  - `internal/engine.TestOnlyANoteTheFleetSignedReachesATurn`
  - `internal/engine.TestEveryInstructionChannelSignsInDomainsOfItsOwn`
  - `internal/engine.TestEverySignedChannelTheTreeBuildsIsClaimed`
  - `internal/sandbox.TestAnAnswerOpensOnlyAsTheAnswerToTheQuestionItWasSealedFor`
  - `internal/sandbox.TestAnAnswerWhoseSealDoesNotOpenIsHandedToNoTurn`
  - `internal/sandbox.TestAnAnswerUnderAKeyThisNodeDoesNotHoldWaitsForANodeThatHoldsIt`
  - `internal/sandbox.TestALeadSealOpensOnlyOnTheTurnAndPlaceItWasSealedFor`
  - `internal/sandbox.TestALeadUnderAKeyThisNodeLacksIsKeptForANodeThatHoldsIt`
  - `internal/sandbox.TestOnlyALeadOfANamedJobInItsKindsShapeIsSealedOrOpened`
  - `internal/sandbox.TestALeadOfAKindThisBuildDoesNotKnowIsUnreadHereNotUnopened`
  - `internal/engine.TestAResumeOpensTheLeadsItsJobsBriefTold`
  - `internal/engine.TestAnUnsealedNoteOnARowReachesNoModel`
  - `internal/engine.TestANoteSealedForAnotherTurnIsNotDelivered`
  - `internal/engine.TestANoteUnderAnUnheldKeyWaitsAndNamesTheHeldKeys`
  - `internal/engine.TestAnAnchorThatDoesNotOpenDecidesNoAuthority`
  - `internal/engine.TestARelayedAnswerTheFleetDidNotSignNeverReachesASocket`
  - `internal/engine.TestARelayServerAnswersOnlyAnAskTheFleetSigned`
  - `internal/engine.TestABoxReadTheFleetDidNotSignReadsNothing`
  - `internal/httprelay.TestAnOpenTheFleetDidNotSignRunsNothing`
  - `internal/assistant/live.TestAFrameTheFleetDidNotSealIsDropped`
  - `internal/estate.TestADataNodeRunsNothingOfARequestItsBuildCannotReadWhole`
  - `internal/signedask.TestARequestIsTakenOnceUntilItsDeadlinePlusItsChannelsAllowance`
  - `internal/engine.TestAnAssistantFrameSealedOnAClockAnHourBehindIsShown`
  - `internal/assistant/live.TestACopyOfAFrameShowsNothingTwiceOrOutOfOrder`
  - `internal/signedask.TestAOneWayFrameIsBelievedUntilItsExpiryPlusItsChannelsAllowance`
  - `internal/browser/screen.TestAViewTheFleetDidNotSignIsAnsweredWithNothing`
  - `internal/browser/screen.TestAFrameTheFleetDidNotSealShowsNothing`
  - `internal/browser/screen.TestOnlyTheIncarnationTheSeatsLeaseNamesAnswersAView`
  - `internal/browser/screen.TestANodesOlderWatchOrUnwatchChangesNothing`
  - `internal/browser/screen.TestAWatchOrAnUnwatchLandingLateNeverUndoesANewerOneOfItsNode`
  - `internal/browser/screen.TestAFollowerTakesOnlyTheHubItsReplyNamedAndOnlyNewer`
  - `internal/browser/screen.TestANodeAsksOneLaunchsHolderAtMostOnceAFloor`
  - `internal/browser/screen.TestAnAskOutlivesTheReaderThatStartedIt`
  - `internal/estate.TestARequestIsAdmittedUntilItsDeadlinePlusTheEstatesAllowance`
  - `internal/codesearch.TestASearchIsAdmittedUntilItsDeadlinePlusTheChannelsAllowance`
  - `internal/codesearch.TestAGitletNodeASearchDoesNotAssignKeepsNoID`
  - `internal/engine.TestAnMCPTestIsAdmittedUntilItsDeadlinePlusTheChannelsAllowance`
  - `internal/engine.TestANodeAnMCPTestDoesNotAskKeepsNoID`
  - `internal/engine.TestARelayAskIsAdmittedUntilItsDeadlinePlusTheChannelsAllowance`
  - `internal/engine.TestANoteIsAdmittedUntilItsDeadlinePlusTheChannelsAllowance`
  - `internal/engine.TestABrokerRequestIsAdmittedUntilItsDeadlinePlusTheChannelsAllowance`
  - `internal/httprelay.TestARelayedRequestIsAdmittedUntilItsDeadlinePlusItsChannelsAllowance`
  - `internal/assistant/live.TestAReplayAndAStopAreAdmittedUntilTheirDeadlinePlusTheChannelsAllowance`
  - `internal/assistant/live.TestAStopNotForThisProcessRunsNothingAndKeepsNoID`
  - `internal/assistant/live.TestAStopReplayedAfterARestartStopsNothing`
  - `internal/assistant/live.TestAStopFollowsARestartOnce`
  - `internal/assistant/live.TestTwoProcessesUnderOneNodeIDLeaveAStopUnknown`
  - `internal/assistant/live.TestAReplaysReadEndsWithItsAskersWait`
  - `internal/assistant/live.TestADrainingNodeStillStopsItsTurns`
  - `internal/assistant/live.TestASilentRunnerIsGoneOnlyOnceItsLeaseIs`
  - `internal/assistant/live.TestAStopOfARowNamingNoProcessIsAnError`
  - `internal/assistant.TestAStopOfAResumedTurnReachesTheResumingProcess`
  - `internal/engine.TestANodeANoteIsNotForKeepsNoID`
  - `internal/engine.TestASeatsMCPTestIsTakenOnlyByItsHolder`
  - the compiler: the allowance is an argument of `signedask.New` and `signedask.NewOneWay`, so a channel built without one does not compile
  - `internal/estate.TestAWriteReplayedAfterItsNodeRestartsRunsOnce`
  - `internal/engine.TestARemovalReplayedAfterTheMemberRestartsRemovesNothing`
  - `internal/engine.TestEverySignedAskChannelSaysWhatAReplayAfterARestartDoes`
  - `internal/browser/screen.TestAChangeAGestureHereStoredEndsTheSharedReadOfItsLaunch`
  - `internal/api/browserapi.TestEveryChangeAGestureStoresIsToldToTheViewsAndNothingElse`
  - `internal/browser/control.TestAnInputTheFleetDidNotSignPlaysNothing`
  - `internal/browser/control.TestOnlyTheSeatsHolderAnswersAnInputAndAMoveIsAskedAgain`
  - `internal/browser/control.TestABatchIsQueuedOnceAndARetryJoinsItsOutcome`
  - `internal/browser/control.TestAnInputNamingAMemberThisBuildDoesNotDeclareRunsNothing`
  - `internal/browser/control.TestABatchOnALeaseReadLongerAgoThanARenewalIsQueuedOnlyAfterARead`
  - `internal/statelog.TestAKeyIsLookedForBeforeARecordUnderItIsJudged`
  - `internal/statelog.TestWhatWaitedForAKeyIsAppliedOnceItIsThere`
  - `internal/engine.TestALogLooksForAKeyAmongTheFleets`
- **Cost-when-tried:** both readers shipped handing the frame on, and neither failed as a signature bug. The applier put the framed bytes on `Record.Payload`, which every domain decodes, so every record came back `invalid character 'c' looking for beginning of value` from inside the apply transaction — the position never moved, health read the node as BEHIND rather than broken, and it shed its seats to a peer that would have done the same. The change feed read the same bytes and acknowledged each one under its own rule for a record it cannot decode, so every notification in the company stopped.
- **Tag-status:** unreleased

## The decision

The broker has no authentication of its own. It binds no listener on the
default topology, but a fleet clusters its embedded members over a port, and a
record on a state log is not a message — it is what every data node APPLIES.
Rows every data node derives identically, a seat's environment, a person's
grants.
An unsigned record on such a log is an instruction anyone who can reach the
cluster port may write.

So the FRAMEWORK signs, on the way to the appender, and the FRAMEWORK verifies,
before any domain decodes. A domain never sees the frame and never sees a byte
this fleet did not write. The key is one of the fleet's own (ADR-4456), which the
key in a node's file opens, which is why a node with none in its file refuses to
start rather than running one log signed and another not.

The frame itself — the keyring it is derived from, the signer, the verifier
and the three verdicts below — is `internal/recordseal`'s, a leaf that imports
nothing of the engine, because every channel this decision reaches past the
logs seals under the same frame and none of them reads a log. What is the
state log's is the framework's half: every record sealed on its way to the
appender, every record opened before a domain decodes it.

The rule is stated for READERS of a log, not for appliers, and that is the
clause the tree keeps needing: the applier is not the only one. The change feed
is a second consumer over the same stream, and anything that later reads those
bytes is a third. Each opens the frame first, and what travels onward is the
BODY.

That has a shape in the types, and it is where both failures landed.
`Record.Payload` is the BODY, because every applier decodes it; the framed form
is a private field the framework keeps, because a retained record is
re-verified by the build that can finally read it rather than trusted because
an earlier build once looked at it. A reader handed one where it wanted the
other does not fail as a signature problem — it fails as its own decoder
rejecting every record in the company.

Two failures, and only one is recoverable. A key this node does not hold is a
fact about THIS NODE, which may not have heard of one that came into use a
moment ago. So it looks for the key in the fleet's store, and a record whose key
is not there either is RETAINED and applied once it is — the disposition a record
from a newer build gets, because both mean "this node cannot read this yet". A
MAC that fails under a key the node DOES hold is a fact about the RECORD, no
operator action makes it true, and the applier stops.

## Why the obvious alternative is wrong

The obvious alternative is each domain signing its own records, beside the
encoding it already owns. That is one implementation per domain of a rule
identical for all of them, in files nothing compares — and the domain that
forgot would be indistinguishable from the ones that did not, because an
unsigned record looks exactly like a record from a build predating the rule.
ADR-0008 is the general form; this is the case where the failure is silent
rather than merely duplicated.

The second alternative is a bool. It collapses the two failures, and they have
opposite dispositions: a caller handed `false` has to guess whether to retain
the record or stop the node, and either guess is a real incident — retaining a
forged record applies whatever was written to follow it, and stopping on an
unknown key takes the fleet down for the length of a rotation.

The third is deriving the key from the whole keyring rather than naming one in
the frame. Then every node that had loaded a different key SET would derive a
different key and refuse every peer's records for the length of a rolling
rotation, which is precisely when a fleet is least able to absorb it.

## What this does not decide

It does not make the log confidential. A frame authenticates; it does not
encrypt, and the records are readable by anything that can reach the stream.
Encryption at rest is the company document's, under the same keyring, and is
a separate decision.

It does not extend to the event queue's own envelope, which carries data rather
than instructions and round-trips unknown types by ADR-0006 — a custody batch
included, which carries a node without data's events to the data node that
keeps them (ADR-0025) and is an event envelope like any other — nor to the
coordination store, whose writes are guarded by a compare-and-set rather than
by a signature.

It DOES extend past the logs to every channel whose messages are
instructions — a request a node CARRIES OUT over the queue's ephemeral verbs —
and they are these:

- **the estate service**: a node without data reaches the estate through a node
  that holds it (ADR-0025), and that node runs a write AS the actor the request
  names, so an unsigned request is the same instruction anyone who can reach
  the cluster port may write, one hop before the record;
- **the fleet broker's membership**: a member removes a voter from the broker's
  metadata group through its own system account, the one action the design
  keeps off the account every anonymous connection is bound to — so an unsigned
  request changes the quorum every election runs on, past every check the
  operator's route makes on the asking node;
- **a note to a running turn**: the running node offers a person's note to the
  turn AS that person, on the asking node's decision that they may steer it —
  so an unsigned request puts words in front of a running agent under anybody's
  name;
- **a read of a run's box asked of its host**: a `direct` or `container` box is
  touched only on the host of the node that launched it
  ([ADR-0065](0065-a-local-box-is-driven-by-the-node-that-launched-it.md)), so
  a seat's holder on another node asks that host to read the box, and the host
  reads it back and pauses it, as the collection it is part of does. So an
  unsigned request has a run's box read back and paused at anybody's word;
- **the box bridge's relay**: a box's tool call lands on any node that serves
  the API, and that node relays it to the node holding the run's session
  ([ADR-0056](0056-a-box-reaches-its-run-through-any-node.md)), which runs it
  AS whoever the call's token names and writes the answer back as frames the
  first node hands to the box as the holder's. Both directions are
  instructions: an unsigned OPEN calls a running seat's tools as that seat,
  and an unsigned frame answers a box in its holder's place;
- **a person's assistant turn on another node**: a node following or stopping
  a Dashboard Assistant turn asks the node running it for the frames its
  client missed, or to stop it, and the running node carries either out for
  the person the request names, on the asking node's word that they asked
  ([ADR-0053](0053-an-assistant-conversation-belongs-to-its-owner.md)). So an
  unsigned request stops anybody's turn, and an unsigned answer ends one in
  its runner's place.

Each signs every request and every reply under the same keyring, in key
domains of its own (`estate`, `fleet.broker`, `seat.steer`, `sandbox.box_read`,
`sandbox.box_read_held`, `mcpbridge.open`, `mcpbridge.frame`, `assistant.replay` and `assistant.stop`,
each split into a `.request` and a `.reply`), so a frame lifted off one
channel — or off a log — never verifies on another; each binds a request to an
id and a deadline inside the signature and a reply to the request it answers,
because a signature says the fleet wrote the bytes and not that it wrote them
now or for this question; and each judges what arrives by the same two failures
with the dispositions a channel allows: a key the receiving node does not hold
answers that the request DID NOT RUN, so the asker moves on to a node that
holds it rather than counting a refusal — or, where only one node can take it,
as only the node running a turn can take its note, answers that it took
nothing, which the asking node refuses under no wait, its tool telling the
assistant that called it that the node's keys are what to fix (a person at the
dashboard is answered in the refusal's code alone, ADR-0060), and as only a
box's host can read the box, answers nothing, so
the asker hears a host that did not answer and the host's own waiter
announces the run again on its schedule — and a MAC that fails under a key it holds is refused
and logged at error, because no holder will ever accept it. The rule has ONE
implementation, `internal/signedask`, for ADR-0008's reason: every channel
keeping its own copy of the binding and the dispositions is how one of them
would come to believe a reply it never asked for.

The scatters that only READ — the fleet's history, a search slice, a
sandbox's live tail — are not instructions and are not signed
by this decision; what a party on the broker can do there is what it can do on
any subject it reaches, and keeping both ports private is the operator's half
(SECURITY.md). The exemption is for an answer that is READ: handed back to the
one caller that asked, as the answer to the question it put, and asked again
the next time it is wanted. A scatter whose answer a node DISPLAYS as another
node's content of its own accord — pushes, unasked, to every screen it holds as
what somebody just said, wrote or is doing, with no question of the viewer's
behind it and nothing but a later re-read to correct it — is not exempt,
however much it only reads, because a forged answer there is not a wrong reply
to one question but words shown under somebody's name to everybody watching;
the amendments below for presence, the live relay and the assistant's frames
are the channels that rule reaches.

It does not decide what a reader does once verification fails — only that it
must not decode. The change feed derives no wake from such a record: a frame
whose MAC fails under a key the node holds is acknowledged and skipped, and a
frame sealed under a key the node does not hold is handed back for a peer that
holds it, and dead-lettered whole once it is an hour old — never acknowledged
bare, since the feed's consumer is the fleet's and an acknowledgement here
would lose the wake on every node ([ADR-0012](0012-a-wake-is-derived-not-published.md)'s
amendment). The applier retains or stops. Both follow from what each can do
with a record it cannot attribute, and neither is forced by this record.

## Amendment: presence frames are sealed too

Signing reaches one channel that is not a state log. An artifact presence frame
([ADR-0038](0038-presence-is-told-never-stored.md)) names a person, and its
reader acts on it by showing that person in a room, so a forged one is not
harmless the way a forged read answer is. Every presence frame a node
broadcasts is sealed one way under the fleet keyring, in a key domain of its
own, with a short validity inside the seal, through the same
`internal/signedask` implementation (which gains a one-way form beside request
and reply); a frame that does not open shows nobody.

## Amendment: an answer to a parked run is sealed on its row

The coordination store stays outside the rule as a store: its writes are the
coordinator's bookkeeping, decided between writers by compare-and-set. One
value it holds is not bookkeeping. A person's answer to an executor parked on
a question waits on the run's row until a node resumes the run, and the resumed
turn hands it to the run's coding CLI as that person's words and names who gave
them — an instruction, the same as a note to a running turn. So the node that
records it seals it under the fleet keyring, in a key domain of its own
(`seat.run.answer`), bound to the run, the question it answers and the
deliveries it was made of, and the row carries the words and the answerer only
inside that seal. Every reader opens it before using anything of it, with the
two failures' dispositions: a key the node does not hold leaves the answer
recorded and owed until a node that holds it takes the seat, and a seal that
does not open as an answer to that question is never handed to a turn or
attributed to anybody — it is logged at error and let go of, and the run waits
on its question again. The detail is `internal/sandbox`'s (answerseal.go).

## Amendment: what carried a run's session on is sealed beside its record

A run keeps what carried each session of it on beside its record, for a later
brief to a session that may lack it to tell again (ADR-0073's amendment on a
session's leads): an answer to its question in the words of the person who gave
it, a held call with what it returned, a review, the turn's task. An answer told
again is told as that person's words, an instruction as it was the first time,
so each lead is signed under the fleet keyring in a key domain of its own
(`seat.run.lead`): no frame of another channel opens as a lead, and no lead as
an answer. It is signed and not encrypted, as an answer is, and a held call's
result inside it rides as its row sealed it, under the call's own AEAD. The seal
binds the turn, the job whose brief first told the lead, that job's place among
the turn's launches, the lead's kind and the round it carried on: moved onto
another turn, job or place, or named as another kind or round, it does not open.
It never binds where it is kept: a lead is sealed once and kept as sealed beside
the run's record, never sealed again however often a later job takes its own
leads in beside it. Every reader opens it before it uses anything of it, with
the two failures' dispositions, and one difference from an answer's: a key the
node does not hold is a fact about the node, so the lead is told as one that
cannot be read here and stays where it is kept for a node that holds the key,
but NOTHING WAITS for that node, as an owed answer does. An answer is the
instruction a run parked for; a lead told again is a message the session may
already show, so a resume held for it would hold the run for a message it may
not need. A seal that does not open under a key the node holds, or opens as
another job's lead or as words its kind does not carry, is a fact about the
record: none of it is told, it is logged at error, and it stays where it is kept
until the bound on the run's leads drops it. A lead of a kind the node's build
does not know is this build's fact, told as one that cannot be read here, as a
key it lacks is. The detail is `internal/sandbox`'s (leadseal.go).

## Amendment: a note to an executor is sealed on its record

A person's note to a turn whose executor is out waits on the run's record in
the coordination store ([ADR-0067](0067-a-note-to-an-executor-waits-sealed-on-its-record.md)),
and is still an instruction: the run's CLI or the review reads it as that
person's words. So the node that files it seals it under the fleet keyring, in
a key domain of its own (`seat.steer.note`), bound to the turn and the note's
id, and the record names the seat a person's authority is decided on only
inside a seal of its own (`seat.steer.seat`). Every reader opens both before
using either, with the two failures' dispositions: a key the node does not hold
leaves the note waiting, with a warning naming the keys the node holds, and
refuses a decision on the anchor as unavailable under no wait, the condition
of the fleet the steer channel's own unheld key is; a seal that does not open, or
opens as another turn's or another note's, is never handed to a model, carried
or attributed, and is logged at error. A wake the engine hands such a run, a
message about its work, is signed the same way in a domain of its own
(`seat.wake.item`), bound to the turn, its job and the wake, with the same two
dispositions. The detail is `internal/engine`'s (runsteer.go, wakeitem.go).

## Amendment: the live relay is sealed too

The live relay (internal/engine, `liverelay.go`) is a scatter that only reads:
a data node whose own copy is out of service asks a sound peer what that peer's
appliers committed, so its sockets hear the company while its own appliers are
not trusted. It shipped unsigned under the exemption above, and it is not one
of its readers: what a follower takes from an answer is pushed to every socket
on its node as the peer's appliers' work — a chat batch's excerpts and the
people it mentions, a datastore batch's documents whole — so anybody who could
reach the cluster or the leaf port could answer a follower before its server
did and show words in a room under anybody's name, or values in a shared
table, on every screen of that node until each read the rows again.

So the relay is a request-and-reply channel of `internal/signedask`, in key
domains of its own (`live.relay.request` and `live.relay.reply`): every ask is
signed and bound to an id drawn for it and a deadline, a server answers from
its ring only an ask the fleet signed and has not answered before, and a
follower believes only an answer signed for the ask it sent. A channel rather
than the one-way form presence uses, because the relay is an ask and one
answer to it, and an answer is worth believing only as the answer to THIS ask:
one way, a captured answer would be believed by any follower asking inside its
validity. An answer a follower cannot believe is no answer — passed over while
the follower goes on waiting for its server's own, since the transport names no
sender and a forged reply that ended the ask would let anybody move every
follower off every server — and a server that never sends a believable one is
a silent peer, which the relay already handles by asking another.

## Amendment: the assistant's frames are sealed too

A Dashboard Assistant turn streams to its person from the node running it, and
a person whose stream lands on another node follows the turn there: the running
node broadcasts each frame on the turn's own subject, and every node following
it streams what it hears to the person
([ADR-0053](0053-an-assistant-conversation-belongs-to-its-owner.md)). What a
node does with such a frame is show it to the person as their own turn, so a
forged one would put words in their conversation. Every frame is sealed one
way, as presence is, in a key domain of its own (`assistant.frame`) with a
short validity inside the seal, through the same `internal/signedask`
implementation, and a frame that does not open is dropped. It is encrypted
under the keyring's AEAD before it is sealed, with the turn as associated
data, because it carries what the person asked and what their reads returned,
and a seal hides nothing. The replay that fills a follower's gaps and the Stop
are instruction channels, listed above.

A frame's validity is the running node's instant, judged on the following
node's clock, and two machines' clocks stand up to two hours apart before
`clock_skew` is raised, so a follower whose clock ran more than the validity
ahead refused every frame and showed the turn only at each keepalive's replay.
The channel states an allowance for two clocks (`live.FrameClockAllowance`,
two hours, an argument of `signedask.NewOneWay` as of `signedask.New`), and
a follower believes a frame until its validity and that allowance have passed
by its own clock. A copy replayed inside them, which opens on its own turn
alone, shows nothing twice and nothing out of order: a follower writes a frame
only as the seq after the last it wrote, which is the frame the running node
numbered there, and a copy further on makes it ask the running node for what
it missed, as a lost frame does.

## Amendment: the embedded broker authenticates its connections

The premise this record opens with — the broker has no authentication of its
own — no longer holds for the embedded broker: since
[ADR-0094](0094-the-fleets-broker-admits-only-a-key-derived-from-secrets-keys.md)
it admits only a route, a leaf link or an operator presenting a key derived from
the same keyring, and a node's own clients in process. The decision stands
unchanged, and its opening paragraph is kept as the reason it was written. The
admission is per connection, and only as private as the network a route's
password crosses in clear once per connection; an external cluster admits whom
its operator chooses. So a record, an instruction or a presence frame is still
believed on its own signature or seal, never on the connection it arrived by.

## Amendment: a code search of several repositories is a fourth instruction channel

The scatters this record leaves unsigned only read. A code search of several
repositories (`internal/codesearch`) reads too, but every Gitlet node carries it
out AS THE ASKER THE REQUEST NAMES: each repository it is assigned is read
through the node's own reads by object id, which judge that asker's grant from
the node's chart, and the lines go back to whoever asked. So the request is an
instruction by this record's own test — a node acts on who it names — and an
unsigned one would let any client of the broker read any repository as any seat
or person. It is a `signedask.Channel` in key domains of its own
(`code.search.request`, `code.search.reply`), held with the other three by
`internal/engine.TestEveryInstructionChannelSignsInDomainsOfItsOwn`. A search
that names one repository is not a fourth scatter: it is a read through the
estate's keyed walk, under the estate service's own signature.

## Amendment: a signed estate request runs as it was signed, or not at all

A data node runs an estate write AS the actor its signed request names, and
decoded into the serving build's own types, a signed request was carried out
SHORT wherever the asking node's build had added to it: an actor whose
provenance carried a field the data node's build did not declare — the apps an
operator's credential used, which hold the turn the write wakes (ADR-0109) — ran
without it, so the write the log recorded was an instruction the fleet never
signed. The actor now crosses as one of the operation's inputs beside its
arguments, still inside the signed body, and a data node decodes both refusing
any key its build does not declare (ADR-0025's amendment): what the fleet signed
runs whole, or runs nowhere, and the asking node asks a data node that can read
it.

## Amendment: an MCP server's test is an instruction channel, and every signing call is held to the list

A node asked to test an MCP server (`internal/engine`, `mcpcheck.go`) launches
the server's command, or dials its address, as the company and with the
credentials the server is started with, and a draft's entry travels in the
request. So the request is an instruction by this record's own test, and it was
signed from the start, in key domains of its own (`mcp.check.request`,
`mcp.check.reply`). Nothing compared them with any other channel's:
`internal/engine.TestEveryInstructionChannelSignsInDomainsOfItsOwn` holds apart
the channels it builds, and it did not build this one, so a channel built later
under the same name would have verified its frames with nothing failing. It
builds this one now, and the list is held to the tree:
`internal/engine.TestEverySignedChannelTheTreeBuildsIsClaimed` reads every call
in the module's non-test source that names a key domain (signedask's `New` and
`NewOneWay`, recordseal's `NewSigner` and `NewVerifier`) with its types,
follows a name handed to a constructor out to the constant its callers give,
and refuses a domain the list does not claim, one a state log signs in, and one
that two functions build. A name it cannot read fails it, unless the gate says
why the function spelling it signs only in claimed domains: today a state
log's own signers, a probe of the record keyring at boot, and a backup's
verifiers, each in a registered log's domain.

## Amendment: a request's deadline is judged within its channel's allowance for two clocks

A request's deadline is the instant, by the SENDING node's clock, after which
nobody waits for its answer, and the taking node judged it on its OWN clock
with nothing between them. Two machines' clocks stand apart — each up to
`objstore.AssumedClockSkew` from the fleet's before any node raises
`clock_skew`, so two of them up to twice that — and a taking node ahead of its
sender by more than a request's wait refused every request as stale, and the
sender heard silence. A channel now states how far it lets the two clocks
stand apart (an argument of `signedask.New`), and its
taking node admits a request until the deadline plus that allowance by its own
clock.

THE GUARD'S MEMORY MOVES WITH THE ADMISSION: an id is remembered until the
deadline plus the allowance, never only to the deadline, or a replay arriving
after its bucket ended, but inside the allowance, would be taken again. What a
wider window costs is a longer replay window at a node that restarted inside
it — its guard lives in memory, so it has forgotten the ids it took — and what
a replay does there is the channel's own receiver's: a read the run's record
licenses is not a write run again as the actor it names. So the allowance is
PER CHANNEL, never one loosening for every channel, and zero unless a channel
states one: a channel built without it judges the sender's deadline on the
taking node's clock exactly as before, and each states its own once the record
that owns it has weighed what a replay there does. The box read is the first to
state one (`sandbox.BoxReadClockAllowance`, two hours), weighed in ADR-0065's
amendment "a box read carries its asker's wait, and its host takes it as it
arrives".

## Amendment: a watch of a seat's browser is an instruction, and its screen is sealed one way within two clocks' allowance

A person's watch of a seat's browser is asked of the node holding the seat,
which then has the box's browser show its screen to the fleet and lists the
person as watching, on the asking node's word
([ADR-0182](0182-a-seats-browser-screen-leaves-its-box-only-for-its-seats-holder.md)).
So the watch is an instruction channel, signed in key domains of its own
(`browser.view.request`, `browser.view.reply`), on one subject per node; a read
of the browser's state is asked on it too, and takes no lease. What the holder
broadcasts while watched, the newest frame and state, is shown to people as the
box's browser, so it is sealed one way, in a domain of its own
(`browser.frame`), and not encrypted: the pages a watched browser shows cross
the fleet network in clear, in the broadcast and in a watch's reply. Both
channels state an allowance for two clocks (`screen.ClockAllowance`, two
hours), the one-way channel through `signedask.NewOneWay` as a request channel
states one through `signedask.New`.

What a replay does there: nothing. The holder takes each request once, until
its deadline and the allowance have passed, and only the process the request
names takes it: another process of its node, one restarted since the request
was sent among them, answers `moved` before any hub is asked. So a copy of a
watch, an unwatch or a read changes nothing at any holder, restarted or not.
What the allowance admits is a request held back in transit, taken once when it
lands. A node's watches and unwatches carry the number it drew as it decided
each, and a hub refuses one older than the node's live lease, or than its
unwatch for thirty seconds after it (`screen.WatchLapse`), so a late unwatch
drops only a lease of a watch its node decided before it, and a late watch
landing once neither holds keeps the screen on, listing its people, for at most
thirty seconds. A broadcast is believed until its validity, thirty seconds, and
the allowance have passed, two hours and thirty seconds at most, and a copy
shows nothing: a follower takes only the hub its newest reply named, and only
what is newer than it took. Another hub's message, the followed hub's `closed`,
or a message past a gap in its numbers, copies included, brings the follower's
next renewal forward, to no sooner than a second after the last began
(`renewFloor`), so a sustained replay holds it at one ask a second.

The ids the holder keeps through the allowance are bounded by that pace. A node
asks one launch's holder at most once a second, a watch, a renewal or an unwatch
alike, across one follower of the launch and the next, and reads it at most once
in ten seconds, whatever its readers do (`readReuse`): one ask serves every
reader, and none of them leaving cuts it short. A change to who controls the
browser that a person's gesture stored on the node ends that sharing
(`Reader.Forget`), so their next read there asks afresh: at most one ask more a
change, each a write of theirs to the coordination store. So over the two hours
the holder keeps an id, one launch and viewer node leave it at most 7,200 ids
of watches and unwatches and 720 of reads, 7,920 in all, about 0.8 MB at about
a hundred bytes an id, and one more a change its gestures stored; a follower
renewing at its pace, every ten seconds, leaves 720.

## Amendment: every request channel states its allowance

The allowance for two clocks is an argument of `signedask.New` and
`signedask.NewOneWay`, with no default, so a channel built without one does not
compile; a negative one is refused. This replaces "zero unless a channel states
one" above: a channel that stated none judged its sender's deadline on the
taking node's clock alone, so a taking node ahead of its sender by more than
the request's wait refused every request, and its sender heard silence. Each
channel names its allowance as a constant in its own package, beside what a
request taken inside it does there.

Ten channels take two hours (`2 * objstore.AssumedClockSkew`): the estate's,
code search's, an MCP server's test, the live relay, a note to a running turn,
the box bridge's opens and frames, Ask Crewlet's replay and stop, and the fleet
broker's. The box read, the browser's two channels, presence and Ask Crewlet's
frames keep the allowances their amendments weighed.

What the wider window admits is held per channel:

- A code search, an MCP server's test and a note to a running turn are judged
  addressed before the take (`signedask.Channel.AdmitTo`): a Gitlet node the
  search assigns no repository, a node a shared server's test does not name, a
  node not holding the seat a seat's test names, and a node that neither runs
  nor remembers a note's turn keep no id. A node that restarted inside a test's
  window has forgotten the ids it took, so it may run that test once more, a
  draft's included: the test a person with authority over the entry asked for,
  on a node the request names.
- An Ask Crewlet stop names the process the turn's row recorded
  (`{node}:{boot}`, the owner of its node's presence lease when the turn started
  or resumed), and only that process takes it: a copy replayed after a restart
  names an earlier boot, so no process takes it again. Another boot of the
  node answers `restarted`, naming the boot it runs now, which the asker asks
  once more; a second `restarted` is two processes under one node id, not
  believed, logged once per pair of boots and counted
  (`crewlet.assistant.duplicate_boots`). A stop naming no node, or no node's
  boot, stops nothing anywhere, and a row naming none leaves the stop
  unavailable. A stop nobody answers reads the runner gone only once the
  process its row names holds no Ask Crewlet runner lease
  (`coord.ClassAssistantRunner`), and a replay, which names a node, once no
  process of that node holds one; a process holds it from its fleet's start
  until it has ended every turn it ran, through a drain that gives presence up.
- An estate request and a fleet broker request name the process they are asked
  of (`{node}:{boot}`, the owner of its node's presence lease), judged before
  the take: a copy replayed after a restart names an earlier boot and runs
  nothing, so a write runs once though its id is held in memory alone. Every
  signed channel the tree builds either names the boot a replay would have to
  reach, with a test showing a later boot runs nothing, or states why a copy
  run again after a restart is accepted; an unlisted channel fails the suite.
- An Ask Crewlet replay carries its asker's wait, which the running node counts
  from the request's arrival on its own clock to end its read while the asker
  still listens, whatever either clock reads. A replay carrying no wait is
  refused.

## Amendment: a person's hand-back of a seat's browser is an instruction

A person hands a seat's browser back through any node, which asks the node
holding the seat to carry it out: that node ends the person's control and
hands the box their note, which the agent reads as their words
([ADR-0191](0191-a-person-takes-a-seats-browser-under-a-lease-and-its-box-holds-the-agent-off.md)'s
amendment). So the hand-back is an instruction channel, signed in key domains
of its own (`browser.input.request`, `browser.input.reply`), on one subject per
node, a request read whole or not at all; the signed-channel gate counts 35
domains past the state logs' with its two. It states the view channel's
allowance for two clocks, two hours (`control.InputClockAllowance`), for that
channel's reason.

What a replay does there: nothing. The holder takes each request once, until
its deadline and the allowance have passed, under the guard every signed
channel keeps, and only the process the request names takes it: another
process of its node, one restarted since the request was sent among them,
answers `moved` before any job is asked. And a job carries a hand-back out as
a compare-and-set at the hold's epoch for the owner the request names, so a
copy that reached one would end nothing the first ended, tell no note twice,
and end no later hold, nor another person's. The guard keeps a few ids a hold,
since a person hands a hold back once, at about 20 bytes an id.

## Amendment: a person's input to a seat's browser is applied once, under its hold

A person's batch of input to a seat's browser crosses the hand-back's channel,
asked of the node holding the seat, whose job queues it for the box
([ADR-0191](0191-a-person-takes-a-seats-browser-under-a-lease-and-its-box-holds-the-agent-off.md)'s
amendment "a person acts in a seat's browser they hold"). The guard is its
replay rule, as every signed channel's, and the batch's own name, its job, its
hold's epoch and its number from 1, keeps a copy past the guard from acting
twice:

- **A batch applies once.** The holder's job keeps a record of each batch it
  queued under a hold, answering a retry from it or joining it while it waits,
  and the box keeps its own record of the hold's last 64 answers, which a batch
  that reaches it again, after a seat move too, is answered from. One older
  than the box's record, or given up past its gap, applies nothing, answered
  `out_of_order`.
- **Only under its hold.** The holder queues a batch only for the owner and
  epoch its own read of the lease names, a read made within one renewal period
  (`coord.BrowserControlRenewEvery`), and only once the box holds that epoch;
  the box applies it only while that hold holds. A copy that outlives its hold
  applies nothing.

**The guard's memory at the batch rate.** The guard keeps an id about two hours
and five minutes (the channel's clock allowance, the request's deadline and at
most one of its five-minute buckets) at about 20 bytes. One browser acted in
without pause at a job's 20 batches a second leaves about 150,000 ids, 3 MB; a
node at its input bucket's 200 a second, about 1.5 million, 30 MB. Real input
comes in bursts of a few batches a second, so a few hundred KB is typical. A
batch past a bucket is refused `too_fast` and still holds its id, as any signed
request does: the bound is the rate people send at, which a client keeping to
`Retry-After` holds to the buckets'.

**Why not a channel with no id memory.** The batch's name already makes a
replay apply nothing, but a channel that kept no ids would change a rule every
signed channel shares for one channel's memory, and a replayed batch older
than the box's record would then cost its person's bucket and a waiting slot
before the box answered it.
