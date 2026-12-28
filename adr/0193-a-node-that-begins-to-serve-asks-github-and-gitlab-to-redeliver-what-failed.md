# ADR-0193: A node that begins to serve asks GitHub and GitLab to redeliver what failed

- **Status:** accepted
- **Authority:** `internal/redeliver`
- **Enforced-by:**
  - `internal/redeliver.TestTheMemoryOutlastsEveryVendorsRedeliveryWindow`
  - `internal/redeliver.TestPendingAsksOnlyForADeliveryNoTryOfWhichSucceededAndWhoseNewestFailedRetryably`
  - `internal/redeliver.TestADrainSkipsWhatTheFleetTookAndWhatWasAskedForMaxAsksTimes`
  - `internal/redeliver.TestADrainStopsAtTheFirstAskThatFails`
  - `internal/redeliver.TestASynchronousRedeliveryTheFleetDidNotTakeStopsTheHook`
  - `internal/redeliver.TestADrainWakesASwitchedOffHookBeforeItAsks`
  - `internal/redeliver.TestAsksAreSpacedAtTheHooksPace`
  - `internal/redeliver.TestOfTwoNodesStartingTogetherOneDrainsAHook`
  - `internal/redeliver.TestTheSecondRoundAsksAgainOnceAClaimsLifeHasPassed`
  - `internal/redeliver.TestABeatAfterAnHourWithNoNodeServingRecordsTheAbsence`
  - `internal/redeliver.TestQuietAppsNamesTheAppsThatTookNothingSinceTheEdgeReturned`
  - `internal/redeliver.TestAFailureFromBeforeTheMemoryBeganIsNotAsked`
  - `internal/redeliver.TestARoundWithNoRecordOfTheMemoryAsksForNothingOlderThanItself`
  - `internal/redeliver.TestABeatRecordsWhenTheMemoryBeganOnceAndAgainAfterALoss`
  - `internal/redeliver.TestTheHooksOfOneCredentialShareOneClaimThatFailsClosed`
  - `internal/redeliver.TestOnePaceSpacesTheAsksOfEveryHookOfACredential`
  - `internal/redeliver.TestARateLimitEndsTheCredentialsRoundAndAFailedAskOnlyItsHook`
  - `internal/redeliver.TestARoundAsksACredentialAtMostItsLimit`
  - `internal/api/webhooks.TestAGitHubRedeliveryDaysLaterIsADuplicateNotANewDelivery`
  - `internal/api/webhooks.TestAGitLabDeliveryIsKnownByItsSignedWebhookIDNotItsRequestUUID`
  - `internal/api/webhooks.TestADeliveryAnotherRequestHoldsAndNobodyTookIsAnswered503`
  - `internal/api/webhooks.TestAGitLabTestPushIsAnswered2xx`
  - `internal/api/webhooks.TestASlackAppsDeliveryIsRemembered`
  - `internal/api/webhooks.TestAnUnreadableMemoryTakesTheDelivery`
  - `internal/gitlab.TestAPassWakesAHookGitLabStoppedCallingAndNamesIt`
  - `internal/gitlab.TestAFailedEventListingAsksForServerFailuresDownToTheWindow`
  - `internal/gitlab.TestAFailedEventListingStopsAtFiftyPages`
  - `internal/gitlab.TestTheCatchUpsCallsOnAGroupHook`
  - `internal/gitlab.TestARateLimitedResendNamesItsWait`
  - `internal/github.TestADeliveryListingFollowsItsCursorDownToTheWindow`
  - `internal/github.TestAnAppHookListingSignsEachPageAndAMissingHookReadsAsNone`
  - `internal/github.TestARateLimitedRefusalNamesItsWait`
  - `internal/engine.TestAGitLabResendCountsAsAnAskOfItsDelivery`
  - `internal/engine.TestTheWebhookEdgeStopsWhenToldAndADrainingNodeStartsNone`
  - `internal/engine.TestAHookAWakeSwitchedBackOnIsReportedForGitLabsWindow`
  - `internal/engine.TestASlackAppQuietSinceTheEdgeWasAwayIsReported`
  - `internal/api.TestReadyIsTheVerdictTheProbeAnswers`
  - `internal/engine.TestTheCatchUpStartsOnceTheNodeIsReady`
  - `internal/engine.TestAGitLabDeliveryResentBeforeTheMemoryBeganIsNotAskedAgain`
  - `internal/engine.TestCatchUpTargetsAreTheHooksThatDeliverHere`
  - `internal/engine.TestOnlyAnAppHookThatDeliversHereIsATarget`
  - `internal/engine.TestAVendorsRateLimitReadsAsARest`
  - `internal/redeliver.TestOfAnAddressWithSeveralHooksOnlyTheFailingOneIsLetBe`
  - `internal/redeliver.TestAnIDOfAnyLengthIsRemembered`
  - `internal/engine.TestTheVendorsWebhooksAreCaughtUpOnAlike`
  - `internal/engine.TestAModulesAddressesAreCaughtUpOn`
  - `internal/module/connection.TestAModulesAddressIsCaughtUpOnAlike`
  - `internal/module/connection.TestWhichAddressesAreCaughtUpOn`
  - `internal/module/ask.TestAVendorThatAsksToWaitIsNotAskedOn`
  - `internal/api/webhooks.TestAModulesDeliverySentAgainDaysLaterIsADuplicate`
- **Tag-status:** unreleased

## The decision

Webhooks reach the engine directly, and nothing in front of it stores them. A
delivery that arrives while a node drains or boots is answered 503 with a
`Retry-After`, as before, and waits at its vendor. Slack and Jira send it
again on their own; GitHub and GitLab do not. So a node that begins to serve
asks, once its own readiness verdict holds (the one `/ready` answers), GitHub
(an app's, an organization's and a repository's hooks, kept three days) and
GitLab (a group's and a project's hooks, kept seven days, GitLab 17.4 and
later) to redeliver each logged delivery that got no answer or a 5xx, and
again one claim's life later. A redelivery re-enters through the signed edge
like the original: nothing a vendor's API returns is published as a delivery,
and no relay's word decides when or whether a delivery arrived.

The app of an installed module joins them where the module's file says that it
keeps what it sent, and for how long (`webhook.missed`, a week at most). Its
program is asked two things: what the app tried to deliver to an address, and to
have one of those sent again. Which are owed, how many are asked for and at what
pace the engine decides for every vendor alike, by one memory of what the fleet
took. A program that found and resent them in one step would decide it in each
module anew, without that memory.

A vendor limits the credential, not the hook, so the hooks of one credential
(the organization token's, each agent app's own, the GitLab group Owner
token's) are drained under one fleet claim, at one pace, within one round's
hundred asks. A refusal for the vendor's rate limit ends that credential's
round and rests it for the wait the vendor named, a minute when it named
none; a rest past the second round leaves the rest to the next start. Other
credentials are unaffected, since GitHub limits an app apart from a token.

The edge remembers every delivery it took of a vendor that is asked, by the
vendor's own id, in a coordination bucket whose age is `coord.DeliveryRetention`
(eight days, past GitLab's seven), so a redelivery is answered `duplicate`
however late it comes. A claim another request holds and nobody remembers yet
is answered 503, never `duplicate`. GitLab's id is the signed `webhook-id`,
which a resend keeps; the unsigned `X-Gitlab-Event-UUID` it keyed on before
names the request behind an event, so it merged two events of one request and
split a resend from its original. The edge record holds when the memory began,
written with the record, so again for a lost bucket, and a catch-up leaves any
failure whose newest attempt is older: GitLab lists failures only, so a resend
a person made before the memory began would otherwise be asked for again. GitLab stops calling a hook that fails four
times in a row, and for good after forty: the catch-up and the integration
pass wake such a hook with a test delivery, and the GitLab integration
reports the span, as `deliveries_missed`, for the seven days GitLab keeps the
failures that switched it off. Slack switches an app's events off
after an hour of failures, and the Integrations page reports, as
`deliveries_missed`, each Slack app that took nothing since an hour or more in
which no node served.

## Why the obvious alternative is wrong

The obvious alternative is to run the catch-up inside the integration loop's
GitHub and GitLab passes, which already hold the credentials and run on one
node. A pass runs on the node holding the loop, under a deadline its lease is
never renewed past, and a node that restarts cannot wake another node's pass.
GitLab allows five resends a minute for every hook of a group, so a drain
outlives the deadline, and a restart of a node that does not hold the loop
would ask for nothing. Each credential's hooks are drained instead by the node
that begins to serve, under a fleet claim of their own, so of the nodes
starting together one asks.

The other obvious alternative is to read the missed objects back through the
vendor's API and publish them as events. That puts unsigned payloads on the
path every signed delivery takes, and invents events the vendor never sent.
What GitLab did not send while it held a hook off it never logged, and no API
reads it back: the engine reports the span instead.

## What this does not decide

How a failure that happens while a node serves (a broker outage answering
503) is recovered: the next node to begin serving asks for it, since every
start reads the whole of each vendor's window. A delivery a person
redelivers by hand after it was taken is answered `duplicate`; asking again
for one the engine never took still works. Slack's switched-off events can
only be switched back on by a person; the engine reports, it does not act.
An absence longer than `coord.DeliveryRetention` leaves no record and is not
reported. The Slack advisory measures an hour in which no node served, not an
hour in which deliveries failed while a node served (a broker outage answering
503): no API reports Slack's switch, and the edge records only its own
absence.

Known limits, recorded rather than handled:

- A redelivery is the delivery as it was: a catch-up replays up to three days
  of GitHub failures and seven of GitLab's, and a week-old mention wakes its
  seat now. Marking or skipping a late redelivery is left open.
- The heartbeat says a node's listener is up, not that its deliveries succeed:
  a node answering 503 while unconfigured still beats, and a coordination
  outage of over an hour while nodes serve records an absence that did not
  happen, so a Slack advisory that is not needed.
- The memory's start vouches only for what this release's nodes took. During
  a rolling upgrade a node of an earlier release takes a resend without
  remembering it; a success whose memory write failed (the edge fails open) is
  not remembered either; and a delivery that succeeded before the memory began
  and failed on a later resend shows only the later failure. Each may be asked
  for once more.
- A fleet that served nothing for longer than `coord.DeliveryRetention` loses
  the edge record with the memory, and its next start asks for nothing from
  before it.
