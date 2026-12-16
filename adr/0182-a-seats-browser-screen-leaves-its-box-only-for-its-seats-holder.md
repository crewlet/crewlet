# ADR-0182: A seat's browser screen leaves its box only for its seat's holder

- **Status:** accepted
- **Authority:** `internal/browser/screen`
- **Enforced-by:**
  - `internal/browser/screen.TestTheBoxsScreenReachesTheHubOnlyWhileWatched`
  - `internal/api/mcpbridge.TestTheBrowserRoutesReachTheHubOnlyThroughTheirToken`
  - `internal/api/mcpbridge.TestABrowserCallReachingItsOpeningAsItEndsIsTurnedAwayToAskAgain`
  - `internal/api/mcpbridge.TestABrowserPostIsRelayedToTheSeatsHolder`
  - `internal/sandbox/executor.TestARelayStartsOnTheTokenOfTheSessionItsBoxStarted`
  - `internal/sandbox/executor.TestEveryRunnersJobRunsItsRelayBesideItsHarness`
  - `internal/sandbox.TestOnlyAReadyBrowserAtOrAboveTheFloorIsWiredToItsRun`
  - `internal/browser.TestAFrameIsTakenOnlyWhereItsBytesAreTheJPEGItsMetadataNames`
  - `internal/browser/boxhelper/live.TestNoFrameLeavesTheBoxWhileNobodyWatches`
  - `internal/browser/boxhelper/live.TestTheRelayCarriesItsTokenOnNoCommandLineAndInNoLog`
  - `internal/browser/screen.TestOnlyTheIncarnationTheSeatsLeaseNamesAnswersAView`
  - `internal/browser/screen.TestNothingIsBroadcastWhileNobodyWatches`
  - `internal/browser/screen.TestAFollowerTakesOnlyTheHubItsReplyNamedAndOnlyNewer`
  - `internal/browser/screen.TestOnlyTheRecordEndsAStream`
  - `internal/browser/screen.TestTheQueryCarriesNoWordOfThePage`
  - `internal/browser/screen.TestABoxsPostOnOneNodeReachesAViewerThroughTheHolder`
  - `internal/browser/screen.TestTheBoxsScreenReachesAPersonsStreamAcrossTheFleet`
  - `internal/engine.TestAViewerOnAnotherNodeIsShownTheScreenOfAJobThisNodeHolds`
  - `internal/api/browserapi.TestTheStreamIsServedInertUnderAFixedType`
  - `internal/api/browserapi.TestEachWatchSessionIsAuditedOnceWhenItStartsAndOnceWhenItEnds`
  - `internal/api/browserapi.TestAWatchThatCannotBeRecordedShowsNothing`
  - `internal/api/browserapi.TestAStreamIsOpenedOnlyByARequestThatNamesItsReader`
  - `internal/e2e.TestAPersonWatchesASeatsBrowserThroughItsParkInAContainer`
  - `internal/browser/screen.TestAStreamEndsOnceItsRunsEndingIsDecided`
  - `internal/browser/screen.TestAStreamStaysOpenThroughItsRunsCollection`
  - `internal/browser/screen.TestAJobLostWithABoxNothingReadsAgainEndsItsWatchAtItsClaim`
- **Measured:** on 2026-11-28, on a 12-core Linux host, on Chrome for Testing 153.0.8010.52 and 157.0.8103.50, the suite's pins, and Playwright's expected 159.0.8154.6, each launched as a box's supervisor launches it: a screencast started over a still page as a box's screen starts one, with every frame and each acknowledged as it comes, sends exactly one frame (the suite's still-page case, run at each), and captures of an unchanged page encode to the same bytes (60 of 60 alike over 30 s on 159, in a container box), the two facts a box's screen rests on to leave a still page to a screencast and capture a page only while it changes; at each pin with its Node, outside a container, the supervisor and Chromium together held 2 to 22 MiB more resident while the screen was watched at up to two frames a second than while it was not, on a still page and on one that moves; on 2026-11-26, on a 12-core Linux host outside a container, at each pinned Chromium with its Node, a job's relay held 56 to 65 MiB resident, and the supervisor 3 to 10 MiB more with its live view attached than without it; and on 2026-11-29, in a container box of the engine's own launch on the same host, at Playwright's expected Chromium 159.0.8154.6: the supervisor's boot held through the box's pause and its job's continuation, the box's frames and states went on numbered past the last, a job's relay held 56 to 66 MiB resident, the supervisor with its live view 107 to 111 MiB, and while a person watched the screen at up to two frames a second, the supervisor and Chromium together held 1 to 9 MiB more resident than while nobody did, on a still page and on one that moved, and the box spent 6 to 8% of one core more on the one that moved and nothing measurable on the still one
- **Tag-status:** unreleased

## The decision

**A box's browser screen leaves the box only through its job's relay, to the
job's hub on the node holding its seat, under the run's own bridge token.** The
relay is one process for each job, which the job's script starts beside the
harness on the token of the session its box started, and ends with the harness.
It posts what the box's browser shows (frames, the state of its tabs, a
check-in) to the bridge's browser routes under that token, which any node
relays to the seat's holder as it relays the run's tool calls, and it holds one
poll whose answer says whether anybody watches.

There is one hub for each bridge opening of a job whose launch asked for a
browser, held in memory alone. It charges every post to its job's limits and
its node's before it reads it, refuses one past any bound, never decodes a
frame past its header, keeps the newest of each, and decides nothing from what
the box says. It serves only once the job's ensure answered ready at or above
the floor (Chromium 153), so a browser withheld or below it has no live view.
An opening that has ended tells the relay to ask again, never to leave. Nothing
is captured while nobody watches.

## Why the obvious alternatives are wrong

**A DevTools connection from the engine to the box's browser.** It would make
the engine a second DevTools client (ADR-0165) and open a port into every
browser box, whose browser the helper launches over a pipe with none
(ADR-0181). The relay carries pictures and a tab list, never the protocol.

**A credential of the relay's own.** It would be a second thing to mint, hand
over and end beside the run's token, which already names the job and its seat,
says which session its box started (one of the job's two tokens), and ends with
the opening. Under another credential the screen could outlive the run, or
speak for a session the box never started.

**A hub on whichever node a post lands on.** One job's screen would be split
across nodes, each with a newest frame and a watch of its own, and its limits
with it. The holder already serves the run; the fleet's relay brings every post
there.

**Frames over the notes poll.** The notes route is the harness's, its poll held
for what the model reads next. While somebody watches, a box posts frames paced
to two a second, or ten while a person holds its browser and it plays their
input and takes that rate, under bounds and rates of their own, and nothing the
box sends about its browser belongs on the route the model's notes take.

**A relay step in each runner's session gate.** Eleven gates choose a session
each in its own way, and a step in each would be eleven copies of one rule. The
one shared step reads the choice every gate already records.

## What this does not decide

Where a seat's browser may run, which is ADR-0181's; and whether a person
watching may act in the browser, which a watch does not give: taking control
of it is
[ADR-0191](0191-a-person-takes-a-seats-browser-under-a-lease-and-its-box-holds-the-agent-off.md)'s.

## Amendment: the screen reaches a person through the seat's holder

**A person's watch is a signed lease the seat's holder takes for the watcher's
node.** One follower a job on a viewer's node, whatever streams of it the node
serves, renews a watch every ten seconds on the holder's own subject, signed
([ADR-0031](0031-every-state-log-record-is-signed.md)); only the process the
seat's lease names answers it, through the bridge's own verdict on the job's
opening, and the lease lapses at thirty seconds. A node's watches and unwatches
carry the number it drew as it decided each, and the hub refuses one older than
the node's live lease, or than its unwatch for thirty seconds after it. While a
lease lives the hub broadcasts its newest frame and state, sealed one way, not
encrypted, and numbered by its id and its count, on the job's own subject, and
it says once that it closed. The follower takes only the hub its newest reply
named, and only what is newer than it took, so a seat that moves is followed to
its next holder. Only the run's record ends a stream: a launch it neither runs
nor keeps the box of (a job lost with a box nothing reads again keeps none), one
whose ending is decided, or one with no browser to show. Until then a box it
keeps, claimed by the run's collection or held by a park on a question, is shown
`box_paused` and stays watched. The state of a browser is asked of the holder
the same way, taking no lease: neither its answer nor the question
`executor_browser` carries a word of the page.

**Only a person who leads the seat, or an administrator, watches**
(`executors.browser.watch`): never an agent seat, and never the assistant
([ADR-0052](0052-every-authority-row-says-what-the-assistant-may-do-with-it.md)),
since a page can show a credential in clear. Each watch is one session,
recorded as it starts, before the seat's holder is asked or anything is shown,
and as it ends; one whose start cannot be recorded is refused, its holder never
asked. A stream is opened only by a request that names its reader, so no page
elsewhere starts one. It is held to its credential by the rule that holds a
socket, and served inert under a fixed type no browser renders
([ADR-0153](0153-a-repositorys-bytes-are-served-inert-on-the-dashboards-origin.md)).

**Why the alternatives are wrong.** A poll per frame would ask the holder
twice a second for every viewer, where one lease a node serves them all. A
registry of screens beside the bridge's openings would be a second record of
which job runs where, and the openings already know. One fleet-wide subject
for watches would have every node hear every node's, where each holder's own
subject reaches only it. Frames unsealed would let anything the broker admits
show a person a page the box never showed: ADR-0031 exempts only an answer its
own asker reads. And the socket carries JSON to every subscriber of a room,
where a screen is binary and one person's, a read under
[ADR-0024](0024-the-dashboard-acts-as-the-principal-its-session-resolves-to.md).
