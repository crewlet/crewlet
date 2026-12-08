# ADR-0188: A remote box is driven over an open protocol by the node that launched it

- **Status:** accepted
- **Authority:** `internal/boxproto`
- **Enforced-by:**
  - `internal/sandbox.TestARemoteBoxKeepsTheFileContract`
  - `internal/sandbox.TestARemoteBoxRunsCommandsAndJobsInItsHome`
  - `internal/sandbox.TestAPausedRemoteBoxIsWokenOnlyByConnect`
  - `internal/sandbox.TestANodeListsOnlyTheRemoteBoxesItMade`
  - `internal/sandbox.TestARemoteBoxBelongsToTheCredentialThatMadeIt`
  - `internal/sandbox.TestARemoteBoxNobodyTouchesIsBoundedByItsLeases`
  - `internal/sandbox.TestARemoteBoxWhoseCreateWasNotAnsweredIsStillBounded`
  - `internal/sandbox.TestARemoteRefusalIsClassedByWhatClearsIt`
  - `internal/sandbox.TestAnUnknownRemoteRefusalIsClassedByItsStatus`
  - `internal/sandbox.TestAHangingRemoteServiceIsCutOffAndACallersCancelIsItsOwn`
  - `internal/sandbox.TestAHostileServiceNeverCarriesTheTokenOut`
  - `internal/boxproto.TestABoxServiceIsReachedOverTLSOffThisHost`
- **Tag-status:** unreleased

## The decision

**An executor's box may run on a box service the engine does not run, which
the engine drives over the remote box protocol (`internal/boxproto`): an
authenticated HTTP API with one route per method of a box.** The engine asks
the service to make a box, run a command or a detached job in it, read and
write its files, keep it, pause and resume it, and remove it. Any service that
answers every route is a backend: the protocol names no runtime or scheduler,
and how a service isolates and sizes a box is its own decision. The engine's
side is `internal/sandbox`'s `BoxService`, and `internal/sandbox/remotetest` is
a reference service over any of the engine's own backends (its routes of one
box are `internal/boxserve`'s), so the suites that certify a local box certify
the protocol too.

**The service, and the token the engine presents to it, are trusted with
everything a box holds.** A box is made with its run's environment, which
carries the credential its harness signs in with and any the seat's
configuration hands it, so whoever runs the service can read them. The token is
a secret of the engine's configuration: it is sent only to the configured
service, over https (http to a loopback host alone), never followed through a
redirect, never handed to a box and never logged. No word the service writes
leaves the engine's client either: its errors name the route, the status and
what the engine says in closed words (a known code, a file's kind, a known
state, a count of versions, why a request went unanswered), never a message,
body, header, redirect target or version name, and an id only as an opaque
handle holding no spelling of the token, so nothing a service echoes can carry
the token into a log, the status record or a person's screen. A box belongs to
the account the token authenticates: every other account is told it is gone and
lists none of it. A service rotates a token by accepting a second one for the
same account until the engine's configuration carries it, so running boxes stay
reachable.

**The node that launched a remote box drives it, as it drives a local one
([ADR-0065](0065-a-local-box-is-driven-by-the-node-that-launched-it.md)).** It
makes the box under an owner name unique among the engines the account serves,
polls and keeps it, reads it for a seat's holder on another node that asks over
the broker, and sweeps the boxes listed under its name that no run names any
more. A node that left for good loses its runs after the host grace
(`providers.sandbox.host_grace_seconds`), as a local host's do: that is the
window in which the engine gives up on a remote box too.

**A box's two leases are the one deliberate clock on a remote box.** Nothing
else times a run out (ADR-0065's rule that no box has a timer holds for the
engine); the leases bound only what nobody drives any more. A running box
untouched for the host grace plus a margin of four poll intervals, and a paused
one untouched for its pause TTL as well, are removed by the service. The
margin covers the poll before a node left and the one after it returns, and
two more for a store or service slow to answer, so a node that returns inside
the host grace finds its boxes still there, and one that does not has its runs
recorded lost about when its boxes go.

**A remote box reaches its run only at the fleet's published addresses.** It is
on no network of the engine host, so it dials the tool bridge at
`CREWLET_MCP_BRIDGE_URL`
([ADR-0056](0056-a-box-reaches-its-run-through-any-node.md)), Gitlet at
`CREWLET_BOX_GIT_URL` with its run's token
([ADR-0093](0093-a-box-reaches-git-with-its-runs-credential.md)) and the
telemetry receiver at its address, each as written. Every request the box makes
is admitted by the per-run token it was handed, never by the service's
credential. A login file of the engine host (a subscription harness sign-in) is
never sent to a service; a remote box's harness signs in with a credential its
entry hands the box's environment.

**The engine's own controls map onto the routes it already has.** A person's
stop, a stop of a seat's running work and `POST /operate/v1/stop-boxes` end the
job through the box (`end`, then `kill`) and remove the box with the run's
ending (`DELETE`). `role.sandbox.max_concurrent_runs` still bounds a seat's runs
on the engine's side; a service at its own capacity answers `at_capacity`,
which holds the launch as a provider that did not answer, rather than failing
it. No browser runs in a remote box: it is not on the engine's kernel
([ADR-0181](0181-a-seats-browser-runs-only-in-a-container-box-off-its-hosts-network.md)).

## Why the obvious alternative is wrong

The obvious alternative is a backend per platform: a client in the engine for
one scheduler, or one vendor's sandbox SDK. Each would put one platform's API,
credentials and failure modes into every engine build, and the next platform
would need another. A box is already a small, closed surface (the `Sandbox`
interface), so speaking that surface over HTTP keeps the engine ignorant of
where boxes run, lets a service be written in any language against one page,
and lets the reference service and the engine's existing contract suites prove
a service before an engine depends on it.

The other obvious shape is to let any node drive any remote box, since the
service is reachable from all of them. Every rule about who polls, collects,
keeps and reclaims a box is keyed on the launching node today; a second rule for
remote boxes would be two models of one run, and the cases ADR-0065 settles
(two readers of one job, a host silent on its store) would each need a second
answer.

## What this does not decide

How a service isolates, sizes, schedules or images a box, what network its
boxes are on, and how many boxes it runs at once: those are the service's. How
an operator wires a service to the engine (its credential, the network path
between them) belongs to that operator.
