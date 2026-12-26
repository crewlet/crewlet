# ADR-3656: A consumer a node makes for itself says whose it is

- **Status:** accepted
- **Authority:** `internal/jsapi`
- **Enforced-by:**
  - `internal/jsapi.TestANodesNextProcessClearsWhatItsEarlierOnesLeft`
  - `internal/jsapi.TestAClientOfNoEngineProcessClearsNothing`
  - `internal/jsapi.TestAListingThatFailsCostsItsStreamAlone`
  - `internal/jsprovision.TestEveryConsumerAskedForBesideTheOneReadIsGivenUp`
  - `internal/queue/jetstream.TestAReadersOwnConsumerSaysWhoseItIs`
  - `internal/queue/jetstream.TestAReaderWhoseConsumerWasLostAsksForAnother`
  - `internal/queue/jetstream.TestAStoppedQueueLeavesNoConsumerOfItsOwn`
  - `internal/coord/kv.TestABucketWatchsConsumerSaysWhoseItIs`
  - `internal/objstore/natsobj.TestAGetGivesUpEveryConsumerItAskedFor`
  - `internal/backup.TestAReadPastTheCopyWhoseConsumerWasLostAsksForAnother`
  - `internal/engine.TestAStartClearsWhatTheNodesEarlierProcessesLeft`
  - `internal/engine.TestAStartThatCannotReadItsNodesPresenceClearsNothing`
  - `internal/engine.TestALookNobodyAnswersEndsAtItsBound`
  - `internal/queue/jetstream.TestAStopReturnsOnceTheBrokerTookItsRemovals`
- **Measured:** three servers of a release build with twelve agents, which hold 42 such consumers at rest. One killed sixty times, 1 s after each start: 123 after ten kills and 245 at most, 56 at most with this. Killed 8 s after each start: 72 after ten kills and 143 after sixty, 47 at most with this. All three stopped and started in turn, sixty times: 113 after ten and 493 after sixty, 46 at most with this
- **Tag-status:** unreleased

## The decision

What a node reads from the broker for itself alone (a listing, a watch, a live feed, a
download) goes through a consumer nobody else reads. The broker keeps it until somebody
removes it or it has stood idle for its time.

So its name says what it is for, which node made it, and which process of that node. That is
enough for each of them to go with its process:

- **Whoever makes one gives it up when done**, and every other ask it made for it too: one
  whose answer was lost with a member is made once that member is back, for nobody.
- **A node that stops gives up what it still reads through**, before its connection closes.
- **A node that was killed can't, so its next process does it.** It has the broker remove
  what the node's other processes made, as soon as it can read who holds the node's presence
  and before it makes a lasting consumer of its own. So however soon a node fails after each
  start, it leaves no more behind than the start before it did.

Whoever holds the presence lease is the node, so that process's consumers are spared: a
second server given the same id would otherwise deafen the one at work each time it starts.
Where the broker doesn't say who holds it, nothing is removed, and the node starts all the
same.

A client of no engine process, a command's or a guest's, names nobody and clears nothing.

## Why the obvious alternatives are wrong

**Leaving it to the broker's idle time** is what it is there for, and it is the backstop
still. But one member holds each of these consumers and counts its idle time, from the start
again whenever that member starts. On a member that never stays up that long it never runs
out. So a server that failed soon after each start left more at every one, and once a stream
held as many as its server allows, nats-server's default a thousand, no node of the fleet
could start.

**Clearing once the node holds its presence** is safe without asking who does. A node claims
it at the end of its start, so one that fails before that, which leaves the most, never
clears.

**One fixed name for each purpose**, taken over by the node's next process, needs no look. Two
servers with one id would take it from each other for as long as both run, and one made on a
member that is gone can't be made again elsewhere under its name.

**Asking each earlier process whether it lives** costs a question on the wire, and a wait for
the answer that a process whose link is still forming misses. The lease has answered it.

**A duty of the fleet that sweeps them** needs a node that is up. A company's only server,
failing at each start, never is.

## What this does not decide

**How long the broker keeps an idle one.** Each reader chooses that. It is what removes a
consumer that no process gave up and no start has found yet.

**The consumers that outlast a process**, a mailbox's or a state log's. They are durable, and
no start removes one.

**A consumer the client library makes by itself**, where it begins a coordination watch again
after ten seconds of silence. It has a name of the library's own, so no start knows it. The
broker removes it five seconds after its reader is gone, so a node that lives long enough to
have one lives long enough to lose it.
