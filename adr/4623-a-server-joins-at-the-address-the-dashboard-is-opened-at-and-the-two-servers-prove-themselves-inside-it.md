# ADR-4623: A server joins at the address the dashboard is opened at, and the two servers prove themselves inside it

- **Status:** accepted
- **Authority:** `internal/fleetlink`
- **Enforced-by:**
  - `internal/fleetlink.TestAServerWithOtherKeysNeverReachesTheBroker`
  - `internal/fleetlink.TestAServerTalksToNoBrokerOfAnotherCompany`
  - `internal/fleetlink.TestTheFarEndSaysWhatItsBrokerHasTaken`
  - `internal/fleetlink.TestALinkIsNeverIdleForAMinute`
  - `internal/fleetlink.TestWhatTakesMinutesToCrossArrives`
  - `internal/fleetlink.TestALinkWhoseFarEndTakesNothingEnds`
  - `internal/fleetlink.TestAStrangerIsTurnedAwayByTheirRequest`
  - `internal/nodetls.TestANodeWithoutTheKeysProvesNothing`
  - `internal/nodetls.TestARotationOfTheKeysKeepsEveryNodeProven`
  - `internal/nodetls.TestAPassIsTakenFromTheKeysHoldersAlone`
  - `internal/queue/jetstream.TestALeafJoinsOverTheAPIOfAMember`
  - `internal/queue/jetstream.TestTheListenerForTheAPIIsThisHostsAlone`
  - `internal/queue/jetstream.TestALeafThatCannotProveItselfDialsNoAPI`
  - `internal/api.TestTheAPITakesTheLinkOfAnotherNode`
  - `internal/api.TestAStartingNodeTakesLinksOnceItsBrokerRuns`
  - `internal/engine.TestAMemberThatServesTheAPILetsNodesInByIt`
  - `internal/engine.TestTheWayInIsOpenBeforeANodeHasRecovered`
  - `internal/e2e.TestANodeThatKnowsTheDashboardsAddressAloneJoinsTheFleet`
- **Measured:** on a GitHub runner with four processors that had both ends, so no wire between them, as the median of three runs. A small request and its reply took 233 µs at the median through the API, and 161 µs over the leaf port. A GiB went to the member at 205 MiB/s and came from it at 338, against 442 and 455. The server had both of its links 0.10 s after its start either way.
- **Tag-status:** unreleased

## The decision

A server that runs agents and keeps no data reaches its company by one thing, a leaf link to a
member's broker. That took a port on a member: named in its file, opened by a restart, and let
through whatever stands between the two.

Now `stream.leaf.urls` also takes the address that the dashboard is opened at. The server asks
for a WebSocket at `/fleet/link` there, and whichever node answers hands what comes in to the
leaf listener of its own broker, which for this alone listens on the host's loopback. A member
that serves the API takes such links, with nothing in its file that says so.

**The two nodes speak TLS with each other inside the WebSocket.** Each makes itself a
certificate at its start, signed by an authority that every node derives from its
`secrets.keys`, and takes no other. So the route asks for no sign-in, whoever lacks the keys is
turned away before the broker hears of it, and a proxy that ends the address's own TLS reads
nothing of what passes.

The leaf link has TLS of its own inside that (ADR-0094), which proves the member alone. This one
stays, since it proves the caller before nats-server reads a byte of theirs, and the address is
open to everybody.

**A stranger is turned away by their request.** Proving takes two round trips and a place for
as long, and anybody reaches the address. Were strangers given places, as many as they ask for
would take memory, and a bound would let them keep the company's own servers out. So the
request shows a pass, a word derived from the same keys, and nothing is held for whoever shows
none. It proves nobody: a proxy reads it, and on plain HTTP so does anybody on the way. Whoever
shows a stolen one still fails the proof, which has ten seconds.

**Each end says what it has passed on.** A wait across a link ends by whether the link still
moves (ADR-0155), which a node reads at its own socket. A proxy acknowledges what it only
holds, so here each end counts what it has handed to the broker behind it, and says so four
times a second while that grows. It says so every 25 seconds in any case, so the link is never
idle to what stands in between. WebSocket's own pings would end a link that is only slow: the
library gives an answer five seconds to go out, behind a message that can take minutes.

**A link is taken as soon as the broker runs**, while its node still starts, and for as long as
it runs, while its node drains. A restart parts the servers for no longer than the broker is
away, as on the leaf port.

## Why the obvious alternative is wrong

**nats-server takes leaves over a WebSocket by itself.** Its listener for them is one more port,
or else its parsers, ahead of any proof, are open to everybody who reaches the dashboard. It has
no word for what it has taken, so a proxy between the two would hide a member that stopped
reading.

**A secret in the request alone**, in place of the certificates, proves one end and not the
other, and leaves what passes readable wherever the address's TLS ends.

**A signed pass that runs out** would be worth less to whoever reads it, and would keep out a
machine whose clock is wrong. It needs the fleet's time, which no node has yet when its broker
starts.

**A private network between the servers**, or a login from one to the other, takes an
administrator on both.

## What this does not decide

What the route port and the leaf port carry is ADR-0094's to say. How a new server comes by its file and its keys isn't decided here either.

## Amendments to earlier records

[ADR-0094](0094-the-fleets-broker-admits-only-a-key-derived-from-secrets-keys.md): a leaf link
that comes through a member's API is encrypted, and each end of it has proven itself to the
other. The leaf's nkey is asked for behind that as before.

[ADR-0155](0155-a-wait-across-a-link-ends-for-silence-only-when-the-link-carries-nothing.md): a
link through a member's API is read by what the member says it has taken, so a proxy may end TCP
in between.

[ADR-0031](0031-every-state-log-record-is-signed.md): on the default topology too the broker
listens now, on loopback and for leaf links alone. Its decision stands.
