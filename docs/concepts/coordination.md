
# Coordination

Crewlet keeps state in two places, and which one a fact belongs in is decided by a single question: **does the company have to agree on it, or does one node?**

- The **[store](#what-stays-node-local)** is the node's own database. One file, one process, exclusively owned. Nothing in it has to be safe against a peer.
- The **coordination store** is the fleet's shared slot. Everything that must be true for the *company* rather than for a process lives here.

Getting a fact into the wrong one is not a crash. It is a subsystem that looks correct on one node and is quietly wrong on four — which is how every entry in the table below arrived.

---

## The three-valued answer

Every question this layer answers has **three** outcomes, not two:

| Answer | Meaning |
|---|---|
| yes | The store said so. |
| no | The store said so. |
| **unknown** | The store could not be reached. |

Collapsing the third into `no` is the single most incident-hardened lesson in the engine. "I do not hold this seat" and "I could not ask whether I hold this seat" are different facts, and treating the second as the first tears a healthy company down over a two-second blip in a database.

So every call returns `(value, error)`, never a bare bool — and **each contract states which direction is safe for it**, because the safe direction is not the same for all of them:

| Contract | On an unreachable store | Why that direction |
|---|---|---|
| Rate valve | **Fails open** — deliver | A refused notification is dropped, not delayed: nothing redelivers it. A valve that shut whenever its store could not be read dropped every seat's notifications for as long as the store was away, and the valve exists to catch a loop, which an outage is not. A *busy* valve is never unknown — it always answers (below). |
| Delivery dedupe | **Fails open** — do not suppress | A claim that cannot be read has not suppressed anything. Suppressing on a read failure drops the delivery entirely, and nothing redelivers it. |
| Completion ledger | **Fails open** — do the work | The pre-ledger answer. Failing closed parks real work during an outage; the redundant turn is bounded and visible. |
| Lease renew | **Holds, briefly** | Ambiguity is not loss. The watchdog is what bounds it — see [Seat Ownership](seat-ownership.md). |
| Budget charge | **Fails closed** — stop the round | Money leaves the building for every token, and a counter that cannot be reached must not un-cap a company. An error is *not* a refusal, though: the caller fails the turn rather than telling an agent it is out of budget. |
| The activation pointer, on `/config` | **Fails closed** — `503 unavailable` with `Retry-After: 2` | Every config answer and every write's base is the pointer. Answered from the node's own record instead, a node behind its fleet hands out an entity-tag the fleet left, every write built on it loses its compare-and-set, and "the fleet has no company" tells a caller to create a company the fleet already runs. A raft election is over in seconds, which is what the retry waits out. |
| Browser control | **Fails closed**: no control is taken, renewed or ended on an unknown | A control the store has not recorded is not one, since every node judges it from the store alone; the caller is told the store could not be reached, and asks again ([A person's control of an agent's browser](#a-persons-control-of-an-agents-browser)). |
| Artifact upload claim and window | **Fails closed**: `503 unavailable`, nothing claimed, transferred or released early | A keyed publish runs only on a claim the store granted, and whether an upload's window is open is the store's word alone; a publish whose renewals go unanswered writes no version and keeps its files for the retry ([Uploads and quotas](artifacts.md#uploads-and-quotas)). |

**A *yes* is the store's word, read on no node's clock.** A lease a read hands out — one resource's, a class listing's, a node's own — was live by the store's clock as the store read its record, and a reader acts on it as it is: who holds a seat is the owner the store named. Its `expires_at` is the store's reading too, so a node that judged it again on its own clock would read every held lease as lapsed once that clock ran ahead of the store's by more than a lease's remaining time — at most its TTL, 45 seconds for a seat at the default — while machines may stand two hours apart before [`clock_skew`](../reference/alarms.md) is raised ([Every machine's clock](../guides/deployment.md#every-machines-clock)). Such a node would find no holder for any seat, and every box tool call relayed through it would wait out its bound and fail. How long a lease has left is the store's reading as well: its `expires_at` less the store's own clock, read for the lease's class, since a fleet's store keeps seats and presence in [`leases`](#what-the-fleet-shares) and every other lease in `duties`, each on its own clock. Held against the reader's clock instead, the fleet view and `fleet_health` would show every lease running out on a node ahead of the store, and a 45-second lease with an hour left on a node an hour behind. So no reader judges a lease it was handed: `coord.Holder` is the one reading of who holds a resource, `coord.TimeLeft` the one reading of how long a lease has left, and a walk of the engine's source refuses a read of a lease's deadline anywhere but the two store backends, their contract suite and `coord.TimeLeft`.

**A busy record is not an unreachable one.** A compare-and-swap that loses proves the store answered and that another writer's change landed first, so a count of lost races measures how many peers wrote, not whether the store works. So a loop's bound is the **head count** of the writers its key can have, never a guess at how busy the store is. A read-modify-write of a fleet record — the token counter, a meet's counts, a custody or object-store record — is coalesced per key on each node (as [Token budgets are windows](#token-budgets-are-windows) describes for the token counter), so its contenders are the nodes writing it; it and the loops that are no read-modify-write — a delivery claim, a follow, an unfollow — are each carried in up to 256 attempts, twice the 128 nodes a fleet key is bounded for, with a wait between two attempts counted in the round trips this node measures on the bucket. Two records have writers nothing else bounds and are carried in that same bound, each call its own loop, each round a decision the store takes again on the record as it then stands: an [executor](code-sandbox.md#durability-completion-and-observability)'s record, which every tool call its box makes writes — from as many as twenty subagents at once — beside its seat's own turns, a peer recovering it and a person's answer or stop; and a person's chat read state, which every tab and device they read in flushes. An attempt already sent is answered by what the store did with it ([A compare-and-set waits for the leader to decide](#a-compare-and-set-waits-for-the-leader-to-decide)). *Unknown* therefore means a store that did not answer, or a key written faster than the fleet's head count can serve — never one that is merely busy. Where what a write races is a known few, the loop keeps an exact count of its own, and running it out is *unknown*, never a refusal, since losing every round says nothing about who holds the record: a lease's contenders are the nodes contending one seat, a head count the placement model bounds (64 rounds); and a create loses past its second round only to a writer removing the key again inside its own read-to-write window, which nothing does repeatedly (8 rounds). The activation pointer's one unconditional write — `crewlet run -import-company`, replacing the company from a file — runs until its caller gives up, since each round it loses is another activation landing; every other activation is a compare-and-set against the revision it was built on, or create-only where it read no pointer, and losing is its answer ([Control Plane](control-plane.md#the-design)). The notification valve's bound is exact rather than shared: every race one of its callers loses is another caller's increment, so it reads a full window within its own limit of them — its limit and one more attempt — and always answers. The package doc of `internal/coord/kv` lists every loop, and `casline.go` there argues each bound.

**A listing obeys the same rule**, and it is the place it is easiest to lose.
Reading a whole bucket — the fleet's node statuses, the open meets, every
node's log position — either answers every key that was live throughout the
read or answers `unknown`, never a shorter list, on one broker or a cluster of
them alike, and at any size — past the 100,000 keys one answer of the index
holds, the index is read a page at a time, the pages overlapping (below). The
alternative is not hypothetical: a listing that reports what it managed to read, with no error,
hands every caller "there are no more records" when the truth is "the store
stopped answering". For the trim's published floor that reads as a fleet
needing nothing, which deletes records a node is still replaying.

**A listing is one ordered pass, certified against the stream's own key
index.** The pass carries each key together with its value — never a name
list followed by a fetch per name, which is what it was. That shape costs a
round trip per key on top of an ephemeral consumer created and destroyed per
call — paid continuously, since several of a node's fifteen-second duty loops
read a bucket on every tick.

**No state-log read, and no write a seat or a person's tool makes, waits on a
listing of the register.** The
state-log write fence reads the trim's published floor on every write at an
expectation of zero, a subject's first write among them, and it reads it
fresh, after the write's own read of its subject: a floor read before that, or
remembered from an earlier read, can miss the floor that licensed deleting the
subject's last record. So the fence reads its own domain's floor **by its
key**, as the `positions` stream's leader holds it — two or three small requests, and a
consumer only where [no member says that its copy is current](#the-three-valued-answer) —
beside its read of the log's ends, and
compares this node's checkpoint against the higher of that floor and the log's
first surviving sequence. Every other reader of the floors names the domains
it asks about too, each domain's key on its own, so the floor class is never
listed: a write waits for one request, where a listing is an index, a consumer
and its deliveries. What one read of each kind costs is
`BenchmarkAFloorRead`'s (`internal/coord/kv`): measured on a busy machine, one key
is one API request, 0.10–0.18 ms at the median on a member and 0.24–0.29 ms through a
leaf; a listing of the class is three and its deliveries, 1.02–1.17 ms and
1.69–2.30 ms. The register's other classes are listed —
by the node's own loops on their own clocks, and by the operator's gestures
(the retention report, a readmission, a backup, a retirement), each once per
gesture rather than once per request.

**The pass is read from the stream leader's own copy.** The broker puts an ordinary
consumer, and so the client library's watch, on any member's copy, and a member that [no
longer writes its copy of the stream](../guides/deployment.md#a-stream-that-is-no-longer-written)
goes on handing out what held when it stopped, as live: with one copy of three stopped, a
third of the listings would name a node gone for minutes, and a healthy node would give its
seats to it. So a pass has a consumer that only the leader makes, over its own copy, and an
answer by a server that made an ordinary one is no pass.

**A leader cut off from the others is not believed.** Such a member goes on
answering as the leader for up to twenty seconds, while they elect another after four and
store on. Its answer to the index says when it last heard from each copy, and one that heard
from no majority within three seconds is asked for again, as if there were no leader.

**A pass shows that its copy is whole.** A leader that was replaced can answer beside the new
one: for a moment once it is back from such a cut, and while its disk hangs for as long as
that lasts, also when its copy was taken out of the stream meanwhile and no answer names it
any more. So a pass counts only once its copy reaches the revision the index ended at, which
an older leader's doesn't, and a key read by itself only from a copy that shows the same
([below](#every-read-is-the-leaders)). Asked for a pass, both servers may
deliver to its one listener. Each numbers its deliveries from one, so a number that goes back
is a second server's, and that pass doesn't count either.
A listing of the whole bucket meets the bucket's newest message anyway. One of some keys asks
beside the index which key that message is on, and reads it along. Where it was removed since,
another was written as the two were asked, or its value may be large and would cross a link,
the consumer's heartbeat shows the end, a tenth of a second later.

**Up to about two seconds are left.** Where only the link between the leader and the member elected
in its place is cut, the old leader still hears from a majority, and leads on until a member
that reaches both refuses its next heartbeat. One whose machine was paused leads on for its
first moment. A listing then can lack what was written since the election.

**Nothing is mended in a pass.** One that did not come to its end, because its consumer was
refused, went silent or lost a delivery, or because the leader moved, is thrown away and
another is made. After three of those every key the index names is read from the leader by
itself, sixteen at a time, and the log says so once a bucket
(`coordination_listing_read_key_by_key`): slower, and as sure as any read of a key
([below](#what-a-leader-read-does-not-promise)). A broker whose server makes no such pass has every
key read by itself at once.

A pass on its own **cannot tell that it is complete**. It ends at the count
its consumer began with, and every bucket here keeps one
revision per key, so rewriting a key the pass has not reached yet removes the
revision it was about to deliver and appends the replacement *behind* that
end. A renew is exactly that rewrite, and every live lease takes one on
every heartbeat: measured against the embedded broker, with five presence
leases and three of them renewed in tight loops, 848 of 3,634 membership reads
missed at least one lease that was live the whole time — a live node that
looks gone to placement, or a positions row the trim's minimum never saw. So
every listing also reads the stream's per-subject index, narrowed by the same
filter and answered by the stream leader from the index its store keeps under
its own lock, and reads by itself any key the index names that the pass never
delivered. That read is the **stream leader's** too, or of a copy that shows it is as
current ([below](#every-read-is-the-leaders)), never the bucket's own `Get`: on these
buckets that is a direct get, served by any replica in the direct-get group, which
doesn't say how far its copy reaches, and a replica that has fallen behind stays
in that group and answers "not found" for a key the leader's index just named,
which silently undid the certification it was there to perform. An index
answered while the stream **has no leader** is never trusted: during an
election every member answers from its own store, and one that is behind names
fewer keys than the quorum holds. It is asked for again, as every leader read
is, so a listing waits an election out; where the election outlasts the read's
bound, the listing is **unavailable** — the third answer — never short.

**The record of the nodes away** has a second way to be read, because no node is told to
restart without it. A member that [no longer writes its list of
streams](../guides/deployment.md#a-stream-that-is-no-longer-written) refuses the reads of
the streams it leads until it restarts, and nobody else can answer them. The reader then
asks for a write at a revision that can't exist: the leader refuses it and names the newest
one, which any member's copy answers. Only a value counts, since a leader that names no
revision may hold a record it can't read.

A server that **can't open its files for a moment** (no file handles left, a
disk or a mount that fails it) runs on and answers "no message" for a record it
holds. So a read that finds nothing is checked against the key index, which the
server keeps in memory: a key the index still names is **unavailable**, never
absent, whether it was read alone or for a listing. Only a read that finds
nothing pays for the second question. A write that must find nothing, such as a
claim, asks the index first, because the server's own check misses such a record
too. The state logs' records and the dead letters are read the same way. The index
names keys and not positions, so a record asked for by its position is held against
what follows it, and the oldest record since an instant, which a log's trim keeps
from, against what stands right before it.

Two losses still read as absent: a record asked for by its position that is
**damaged** in a file that opens, and any record of a file the leading member has
**lost**, which its index lacks once it has started again, though the other
members hold it. Until then a key of that file is **unavailable**, even with the
file put back: restart that member. A reanchor of a restored state log refuses over
either, since such a log has no gaps of its own.

**A leader that was replaced goes on answering as one, and is not believed.** One cut off from
its peers does so for ten to twenty seconds, until the broker's lost-quorum check tells it, and
one whose disk hangs for as long as it hangs, through any node, also once its copy was taken out of
the stream and no answer names it any more. Nothing it says tells it from the leader. So **a message
is taken for a key's newest only where a copy shows that it reaches the stream's end**:

1. The node asks whoever takes itself for the leader for the key and, beside it, for the key index,
   which says where the stream ends. An index is taken only from a leader that heard from a majority
   within three seconds. A key it doesn't name is absent.
2. A message at that end, or past it, shows by itself how far its copy reaches.
3. For any other, a member is asked whether it holds a newer one. The answer is that message, or that
   there is none and where that member's copy ends. It counts from a copy that reaches the end, and it
   is small whatever the key holds. A copy that ends sooner, or holds nothing for the key, says nothing,
   and another is asked.

**The end is kept for half a second** for all reads of the bucket, so reads that follow one another ask
for it once: a read is mostly two requests, one after the other. **An answer can be up to half a second
old where a leader was replaced within it and doesn't know.** A key that isn't found is never absent by
an end that was kept: the index is asked anew. What the node itself wrote is an end too, so nothing is
read back from before its write. A leader that states a lower end than was heard is taken only once it
does so again after three seconds, which is longer than one that was replaced goes on: so a bucket that
lost its last messages is read again after that. An end is held against no other stream: a bucket that
was made anew counts from one again. What the node wrote to it before it first asked is held too, told
from a write to the bucket before by when the broker made this one. So where the broker's clock is ahead
of the node's, a write to a bucket made that short a time before can be missed until the node has read
the bucket once. A compare-and-set that lost ends what is kept, as does a write whose answer was lost,
so the next read asks anew.

**A member that says nothing**, because its disk hangs or it was just cut off, is waited for a round
trip and 30 ms. Then others are asked beside it, one every 30 ms and four in all, and a pass over the
leader's copy begins, as a listing makes one, for an account in which no member answers. Where an
external cluster refuses the first and its servers make no such pass (they make an ordinary consumer in
its place), a key is read from whoever answers as the leader, so a node may miss its own last write there
too, and the log says so once a bucket (`coordination_key_read_unproven`).

The moment that is left for a listing (above) is left here too.

**The fleet's other streams are held to the same.** The object a file's name holds is read as a
key is. The newest record of an object on a state log, which lets no other member answer, is read
as a listing is. A message at a given place is the same on every copy that has it, so one that is
found is taken as it comes. Only finding none there, or none after it, is held to a copy that
reaches the stream's end. A mailbox is the exception: no pass may be made over a work queue, so its
leader's word is taken. A letter that such a leader lacks stays, and a busy agent's node hears of it
within ten seconds after the new one leads. What a stream holds and where it ends is the word of a
leader that heard from a majority within three seconds.

A leader read **nobody answers is asked again**, never waited out. Only the
leader answers one — a key's last message, the key index, a lease bucket's
last write and clock — and a member that still believes in a leader its group
has just lost takes the request and returns without a word, so for the seconds
before it notices, every read sent through it is dropped rather than refused.
Sent as one request, such a read waited for its caller's whole budget — the
client's five seconds where the caller set none — for a reply nobody would
send; the object collector's first pass on a loaded fleet of three failed on
its read of the files bucket exactly so. So each read is asked as the engine
asks a metadata read, the state log's own leader reads among them: presumed
lost after a second, and **one more request every two seconds for as long as
none is answered**, every earlier one still outstanding and the first answer
from any of them taken — a leader behind a backlog answers late rather than
never, and the late answer is kept. That is so whether a read was dropped or
is only slow, and the broker processes every request it is sent, so a read
answered later than two seconds costs it a second request. Measured by
stepping down and by killing a three-member fleet's leader under a read loop
on every member: the first read on each other member was never answered at
all, and the one asked again two seconds later was answered by the new leader,
at 2.0 to 2.2 seconds — the common case, rather than the bound. Nor is an
election the broker *answers* an answer: a member that knows its group has no
leader replies "temporarily unavailable" at once, or gives a stream's info from
its own store, naming no leader, and the read is asked again a second later.
"No responders" is not one either: a node whose link to the broker is down
hears it at once, and its read is asked again every second, so a link that
comes back inside the read's bound is answered rather than failed.

How long a read is asked is the **bound it had as one request**: its
caller's own deadline, or, where the caller set none, the client's five
seconds, in which a read nobody answers is asked three times — at none, two
and four seconds — since every caller of it, a boot's steps and a duty's tick
among them, was sized against that. And no read is asked for longer than
**thirty seconds**, whatever its caller set — at most fifteen requests nobody
answers: past the longest silence the broker keeps — up to nine seconds of
election, and a leader cut off from its quorum stepping down ten seconds after
it lost it, at a check made every ten — a group in any state answers, so a
read still unanswered is asking a broker the node cannot reach. A read of a
domain log, which a caller with no deadline used to ask for ever, is held to
those thirty seconds. And a read whose answer is a whole stored message is
not asked again while that message could still be crossing a link: an
object's piece, read by a node whose connection to the broker crosses one —
a leaf, or any node of an external cluster — waits for a piece to cross at
the object store's floor first, and a state log's record read back by its
position there waits for the log's largest record, which for a log of
megabyte records outlasts the thirty seconds, so that read is asked once.
The read a writer waits on for a subject's newest record keeps the
two-second cadence, a request dropped across an election being the thing
it must recover from in seconds.

A **tombstone** the pass delivered is the key's answer, and costs no read: it is the
leader's own, so the key was gone while the listing ran.

A **lease that nobody holds** is asked for once more. Giving a lease up writes a value
rather than removing the key, and whether a lease has lapsed is judged by a clock read
after the pass, so one the pass delivers as given up, half claimed or lapsed may be held
by then. It is read again from the stream leader, whose record decides.

A pass can also **run out of messages before its count**: its last ones aged out, or a
marker another node's sweep purged. Its consumer says ten times a second that it has nothing
left, which ends the pass, and every key the index named that it had not delivered is read
from the leader like any other key it lost. The index is read
before the pass begins: across a link its answer would otherwise cross behind
the values the pass is already delivering.

A consumer that says nothing for **five seconds** (the broker's own idle interval for this kind
of consumer) is taken for lost, and another pass is made. Where a value the pass may deliver is
large, it may still be crossing: a node's link, or a slow route between two members. So after
four seconds of silence the reader asks the leader for a small word, which arrives behind
everything that leader had sent before it (where another member leads by then, its word can come
first, which costs one more pass). Only a pass still silent a second after that word is
lost. Until the word comes the reader goes on waiting, for as long as the largest value takes to
cross at the slowest pace allowed, as stored rather than base64-encoded: for the sandbox runs 185
seconds across a link, and about thirty between two members. Whatever arrives starts the wait again.
Where not even the word comes in all that time, what the leader sends may not get through at all,
though its answers do: a connection between two members can be dead while the one beside it works.
Another pass could wait as long, so every key is read by itself at once, not after three passes.

The marker sweep reads through a watch, headers alone: nothing
certifies it, it owes nobody a complete answer, and what it misses goes on its next tick.

The **watches** the store hands its callers all begin with exactly this
listing. Three follow a family of records, through one implementation: the
[seat pauses](agent-runtime.md#pausing-a-seat) every node follows, the
`chat reads` every node serving sockets pushes to a seat's own tabs from, and
the seat access ledger, from which every node knows
[who each agent is at an app](event-system.md#a-modules-event-wakes-agents). The
fourth follows one
[executor](code-sandbox.md#durability-completion-and-observability)'s record,
its listing over that record's key alone: the node serving the executor's tool
bridge opens it for the turn's notes. A first answer is
the one a node replaces its copy with, so it is certified like any other: a
pause the pass had not delivered when it ended is read from the leader rather
than left out, which would lift that seat's hold, and a pass that is lost is made
again rather than leaving the node with no answer
— and deferring every delivery it receives — until somebody next pauses or
resumes a seat. The changes then come from a consumer that begins right after the
revision the listing began at, so none can fall between the answer and the first
change, and a revision of a record no newer than the one the answer holds is not
passed on as a change — an older read
state pushed late would put a tab back on a cursor its person had moved past.
It costs what a listing costs, once for each watch a node starts — a family's
at boot, a run's each time the node takes the run up — and again whenever a
watch has to be re-opened.

A watch of a shared-state bucket is
the store's **own consumer**, not the client library's KV watch. That one has
the broker send a heartbeat every five seconds and starts its consumer over
when nothing arrived in ten; no heartbeat passes a value still crossing, so
across a link a value longer than ten seconds to arrive is cut and sent again
for ever. Measured, a run's record taking 20 or 25 seconds to cross never
arrived, and about four copies of it were carried in four times its crossing.
The store's consumer beats every five seconds as well, but a beat that is late
is no loss by itself. The node then asks the leader for a small word, as it does
in a pass, and only a consumer still silent a second after that word is lost.
So such a record arrives once, and a loss is noticed within some ten seconds, on
any link that isn't carrying something large at that moment. One lost before it
was made, with a broker member that left, costs
[two seconds](../guides/deployment.md#a-clustered-node-is-given-longer-to-create-them). The pass of
the sandbox runs' **standing** carries headers alone: the seat, the
handle's SHA-256 and the lease epoch a run's writer states as headers in the
same message as its record, which the boot's epoch floor and one seat's
listings read in place of the records. It keeps the runs' quiet,
since its headers wait behind any record its link is carrying. A record
that pass missed, or one stating none (an older version's write), is read
whole. A waiting harness memory lists by its **head** the same way, except that
one without a readable head fails the listing. Every crossing is counted for
one value on the link at
a time, as a write's is.

A key live from before the listing began until after it ended is therefore in
it, however often it was rewritten in between. A listing that fails at any step hands its caller nothing rather than the
half it read, and each key is handed over once, at the newest revision the
listing read. What a listing may do is **lag** — a key claimed or deleted while
it ran can be seen late, which is a placement that converges one tick later.

**A watch reads the copy of the member that leads its stream**, through a consumer
that member keeps in memory. So the consumer is gone once that member has restarted
or the bucket was put back, which the node sees within some ten seconds. It isn't
gone when another member takes over the lead, though the copy it reads may stand
still from then on, or hold what the others lost. So the node asks twice a minute
who leads, and gives the consumer up once that is another member.

The watch of a family, a run or a meet then begins another consumer from where it
was, and compares the keys' headers with what it had heard. Where the bucket still
holds all of that, as after most restarts, the watch goes on and no record is read
again. Where it doesn't, as in **a broker put back from an older copy of its store**,
the watch begins again with a whole listing, so the node holds what the store does,
whatever was written since. The other watches end there, and whoever reads them
begins anew: the leases', the marker sweep's, and the view by which a node takes no
seat [beside an older build](seat-ownership.md#mixed-version-fleets).

The certification costs one index read — one API request for each hundred
thousand keys of the class — and one leader read for each key the pass lost.
The lost keys are zero
without concurrent writes and bounded by the keys written while the listing
ran. It is a read per key only where three passes in a row were lost. The
[marker sweep](#removal-markers-are-swept) bounds the rest: a bucket with no age would
otherwise keep the marker of every record it ever removed, and every listing would be named
and delivered each one.

Past the broker's page size for that index, **100,000 keys under one
filter**, the index is read a page at a time, each page its own leader read,
asked again on its own while nobody answers it. The leader cuts every page out
of a list it sorts for that request alone, so a key removed before a page
boundary between two page reads shifts the next one back across it, into the
page already read; each later page is therefore asked from one key before
where the last ended, and must begin at or before the key the last ended on,
or it is asked again from further back. A key live throughout the read is
named by some page, so none is left uncertified at any size. What a page
costs grows with the class, since every page sorts all of it, which is the
measured figure in `internal/jsapi` (`BenchmarkASubjectListing`).

The batched direct get that would remove even the consumer is deliberately not
used here: it is served by any replica, so a follower behind an acknowledged
write can hide a row, and the trim floor is a *minimum* across rows — a row it
cannot see raises the floor and deletes records a node still needs. Measured
against a single-node broker it also returned empty answers for populated key
classes, because a KV bucket keeps one message per subject and that churn
leaves the per-subject *last-block* index it is resolved through stale. An
empty answer is the one this estate cannot survive, since "no rows" is
legitimate everywhere it is asked. And every key a certification reads again
is read from the stream's leader — see [Every read is the
leader's](#every-read-is-the-leaders), below.

That is why a **resource name is segmented**. A lease is named
`seat:{seat-id}`, `node:{id}`, `worker:{duty}`, `taker:{incarnation}`,
`assistant_runner:{incarnation}`, `browser_control:{launch}`, `upload_finalize:{record}` or `upload_window:{upload}`, and
the part before the colon is the **class**; the key it becomes carries that class as a subject token of
its own, so `seat` is a wildcard and the seats are addressable without the
nodes. The reads that pay for it run on a ticker: the fleet's membership read
asks for the presence leases — one class instead of every lease in the fleet —
and the sweep's
placement hints come from the `epochs` bucket — the one with no expiry at all,
holding a record for every resource the deployment has ever leased, which used
to be read whole every five seconds to find one node's seats.

**Every read of one key is the leader's too**, not only a certification's. A
claim reads its own write back to learn the store's deadline, a release —
and a renewal whose record moved since this node wrote it — reads the lease
before it writes, and the fleet's records are read by key — and each of those, answered by a replica that had not applied the write
yet, told its caller the write was never made. On a three-member cluster with
a hundred nodes claiming at once, 743 of 10,000 claims on fresh seats answered
"not held" for a lease that was then theirs until its TTL — a singleton duty
dark on every node, since the one that won believed a peer had it — and a
renew through a member that was behind answered "no longer yours", which a
node acts on by shedding the seat. So every single-key read goes to the stream
leader, and one the leader cannot answer — none elected, none reachable — is
**unavailable**, never "absent". It costs the hop to the leader: measured
in-process, 40–220 µs at the median where a replica's read took 25–135 µs, and
about half the read throughput through one node's connection. Ten thousand
seats renewing on the fifteen-second heartbeat used to spend a few percent of
it, a read a renewal; a renewal of a lease the node wrote last now reads
nothing ([below](#a-renewal-of-its-own-write-is-one-round-trip)), so what is
left is each presence's read-back and the reads of a renewal whose record
moved.

There is deliberately **no all-classes listing**. A class is one segment of a
name, so the empty one addresses nothing, and a read of it would answer with
an empty result rather than an error — which reads to a caller exactly like a
class with no members. Asking for a class that cannot address a key is
refused instead. For the same reason a resource may not have an empty segment:
`seat:` builds a key nothing can decode, so the lease would be written and
then returned by no listing at all, which every node reads as a free seat.

---

## Every read is the leader's

On a fleet every bucket is replicated (`stream.replicas`), and a write is
acknowledged once a quorum holds it, so replicas outside that quorum briefly
hold the bucket as it was. **Every coordination read is answered from the
bucket's stream leader**, which has applied every write it acknowledged. The
guarantee is *read-your-writes across the fleet*: a read reflects every write
acknowledged anywhere before the read began, but for
[a moment after the leader was replaced](#what-a-leader-read-does-not-promise), in which it
may miss what other nodes wrote. A read of a key never misses what its own node wrote, unless
[the broker's clock is ahead and it made the bucket a moment before](#the-three-valued-answer), or an
external cluster [has no way to show it](#the-three-valued-answer).

The client's own reads do not give that. Measured on a three-member cluster
under load:

| Read | What the client does | What it returned |
|---|---|---|
| A key | A *direct get*, which the server hands to a random replica (the bucket is created with `allow_direct` on) | The revision before an acknowledged write, 5–8 times in 100; a member cut off from the cluster answered from its own copy indefinitely |
| A listing | The client's watch: an ordered pass over a consumer the server places on a random member | The bucket without its newest write, up to 3 passes in 100 hosted on a follower; never on the leader |
| A create over a removed key | Reads the removal's marker with the same direct get before stepping over it | "Already exists", from a replica that had not seen the removal, for a key nobody had created |

None was an error. A charge was counted short, an executor's record just
written read back as absent, and the trim floor (a *minimum* over the position
rows) would rise over a row it could not see and delete records a node still
needed. So:

- **A key is read with `STREAM.MSG.GET`**, which only the stream leader
  answers, and the answer is [held to the stream's end](#the-three-valued-answer), so
  that one of a leader that was replaced isn't taken. A member that cannot see a leader
  answers so (`503`, error code 10008), never a stale value; one that has not noticed its leader is gone
  answers nothing. Either way the read is asked again until its bound, and is
  the third value only once the election outlasts it
  ([above](#the-three-valued-answer)).
- **A listing is read from the leader's copy and certified against its key index.** The
  stream's per-subject index is read from the leader before the pass, and every key it
  names that the pass did not deliver is read as a key is, before any row is
  handed to the caller (see [the listing](#the-three-valued-answer) above). One that holds
  nothing by then has gone (aged, removed) since. An index
  a leaderless member answers from its own store names no leader, and is asked
  for again the same way: the third value once the election outlasts the bound,
  never a short list.
- **A create's step over a removal reads the marker from the leader.**
- **A member's refusal never stands for the leader's word.** A member whose
  [copy stopped](../guides/deployment.md#a-stream-that-is-no-longer-written)
  while it led the stream refuses these reads until its node restarts, though
  another member leads and answers. Its refusal mostly comes first, and the
  JetStream API hands an asker the first answer alone. So every node's embedded
  broker also takes these requests under `$CREWLET.API`, where every answer
  comes back. A request that was refused is sent there next, and the asker
  listens past a refusal; one that was answered never goes there. Nobody reaches
  more by it: whoever can publish to `$CREWLET.API` can put the same requests to
  the JetStream API. A leaf node uses it across its link. An external cluster
  doesn't have it, so there the first answer counts. A removal that was refused
  may have been made all the same, by the leader; asked for again, it is
  answered as done, and counts nothing.
- **What a stream is set to, a member may say too.** A node that starts asks it
  of every stream and bucket it opens. The leader's word goes first. But where
  two of the three members that keep a stream are down, it has no leader, and
  the one left answers. Each has the settings from the cluster's metadata, not
  from its copy of the stream. So a node opens a stream that has no leader,
  though nothing can be written there until one of the two is back.
- **A state log is started from without its leader's word too**, as while it
  elects one, but only while the node's own reader of that log, a consumer on
  it, still has a leader. The reader's copies are on the members that keep the
  log. So where two of those three are down the reader has none either, and the
  start ends. A member says where the log stands. Its copy may lack the newest
  records, or still hold some that were trimmed, which the node finds at its
  first heartbeat with a leader: about a second after one leads, up to seven
  while another log has none, or twelve while a node's row in
  `statelog_positions` can't be read as well. Until it could hold its rows
  against the log it serves nothing of them and applies nothing to them. A read
  is refused `broker_unreachable`, as on any node while the log has no leader, a
  write `floor_unknown`, and a reanchor of that log says to run it again. So
  does going back to the node's own snapshot while any of its logs waits so. All
  of that clears by itself once each of them has a leader again.
- **To come up a node still needs a leader** for what it reads and writes as it
  starts: the `statelog_positions`, `objects`, `sandbox_runs` and `secrets`
  buckets, its mailbox's consumer, its own reader of each state log, and a state
  log where a node's row in `statelog_positions` can't be read or stands at a
  later generation than this node's rows, or where the trim's row is
  [damaged](../guides/retention.md#an-unreadable-trim-floor). Where one of them
  has none, the node ends, or for the secrets [waits](secret-store.md).
- **A changed setting is written back with all the others**, since the broker
  takes no part of them alone. A start changes one where the `duties` bucket
  keeps its records for a shorter time than the node needs, or the file bucket
  has no ceiling and the configuration names one. It reads them right before
  each request, from a leader that had just heard from a majority, so a node
  that was cut off takes back nothing that others have set since. Only a request
  that is on its way as they set it can. Where the stream has no leader the
  start ends, and its error names the bucket.

No other answer a caller gets is taken on a replica's word alone, even where a
stale one looked harmless: where one answers a read, the leader's index says how
far its copy has to reach.

**The buckets' own `allow_direct` setting is left as it is.** Turning it off
is an outage on a running fleet: a bucket keeps the configuration it was
created with, every client handle caches the flag when it binds, and once it
is off every read through a handle bound before the switch fails with `no responders`. In a rolling upgrade the first upgraded node to flip it would
take every coordination read from every node on the previous build. So the
guarantee is the reader's, and holds on a bucket an earlier build created. An
operator's own tooling (`nats kv get`, through a member's loopback client
listener on an embedded fleet —
[Reaching an embedded fleet's broker with the nats tool](../guides/deployment.md#reaching-an-embedded-fleets-broker-with-the-nats-tool))
still reads through any replica.

### A renewal of its own write is one round trip

A lease renewal is the one write a node makes of every lease it holds on every
heartbeat. It used to read its record from the leader first (to learn the
record was still there, still named this owner at this epoch, and the revision
to write at), then write: two round trips a seat. The store already knows all
three for a lease it holds, since the broker gave its own write a revision it
never hands out again. So the store keeps, per resource, the record it last
wrote and that revision, and a renewal is **one write at that revision**: it
lands only while the record is exactly that write, with no peer's claim,
release or reap since. A write refused on that comparison says only that the
record moved, so the renewal then reads it and decides as before; one nobody
answered is *unknown*. A node's presence, renewed by a claim, starts from the
same knowledge: its write and the read that returns the store's deadline, two
round trips rather than three.

**Only a record that cannot lapse while it can be read is renewed this way**:
a seat or presence lease taken for the whole age of `leases`, which the bucket
removes at its deadline, so a record still there is live. A record judged by
its own deadline against the store's clock (every lease in `duties`, and a
seat lease asked for less than the bucket's age) can lapse while still there,
and a lapsed lease is never renewed, only re-acquired at a new epoch. A write
at its revision would land on a lapsed lease, so its renewal still reads the
record and the store's clock first.

### What a leader read does not promise

A leader cut off from its quorum does not know it at once, and one whose disk hangs doesn't for as
long as it hangs. Its answers are not taken ([The three-valued answer](#the-three-valued-answer)),
but for one moment: **an answer can be up to half a second old where a leader was replaced within
it and doesn't know**, and about two seconds old where only its link to its successor is cut. That
goes for what other nodes wrote; a node's own writes are held against every read of a key that shows
how far its copy reaches. A listing is not held to them, so in that moment it may lack one.
Every **write** through such a leader fails, since it has nothing to commit against. This is the
isolated former leader the state logs' `linearizable` level is built around
([Read consistency](../guides/consistency.md#how-linearizable-actually-works)).
The coordination store pays no barrier append per read to close that moment, because
the decisions that cannot be taken back already carry one: each is a write to
the **same bucket** the read came from (a compare-and-set at the revision it
read, a mailbox retired at the version the sweep judged, the trim's floor,
published before the purge it licenses and licensing nothing when it cannot
be), and a former leader cannot commit that write. The reads that decide
nothing on their own (a follow check, the completion ledger, which fails open
by design) are wrong for at most that moment.

On a fleet whose buckets share their members (three nodes at three replicas,
the usual shape) a member without a quorum for one bucket has none for any,
so it cannot claim a duty either, and nothing it reads in that moment leads
anywhere. On a larger fleet the buckets are placed independently, and the
integration reconcile acts outside the store before it writes: its vendor call
comes before the status it records. A reconcile that read a former leader's
status may repeat a provisioning step the fleet already took, once, inside
that moment.

### What one key holds

**A value is at most 6,290,346 bytes** (`coord.MaxValueBytes`), on every
backend, and at most what its key's class declares: each bucket names its
classes where it is opened. A write past either is refused before anything
is sent, as too large
(`coord.ErrValueTooLarge`): a definite answer no retry changes, never the
store being unavailable. The leader read's reply carries the value
base64-encoded in JSON, a third larger, and a node without `data` reads the
store across its leaf link, whose server closes the whole link to the fleet
(every lease and mailbox the node holds going with it) on any message past the
transport's 8 MiB. So a value is held to the largest whose read crosses that
link, less the most header a write of a key carries: 342 bytes, a run's
standing among them. The in-memory twin
refuses exactly the same values, so a test passing on it passes on the store.

Two kinds of value come near it, and both are held to it where they are made:
a sandbox run's record and its tool log, budgeted field by field
([What a run's record and its log keep](code-sandbox.md#what-a-runs-record-and-its-log-keep)),
and the activation's body, the company document sealed: a config write whose
sealed document is past it is refused `413` before the revision is stored
([PATCH /config](../reference/api-endpoints.md#patch-config--the-narrower-write)).
The activation pointer that names the body is held to 8 KiB
(`coord.MaxPointerBytes`), its summary to 4 KiB as the pointer encodes it,
because every probe on every node reads it: at its bound its read crosses the
slowest link allowed in a third of a second. The body is read only by a node
that lacks the revision, given the time its recorded size takes to cross.
Every bucket declares the classes of its records, each held to the bound its
writer keeps it within and read in the time that bound takes to cross:

| Records | Bound | A read waits |
|---|---|---|
| MCP listings | 896 KiB | its arrival: 36 s at the floor |
| MCP tool definitions | 128.5 KiB | its arrival: 5 s |
| MCP checks | 64 KiB, its sentences cut to fit | its crossing: 2.5 s |
| access reviews | 40 KiB | its crossing: 1.6 s |
| seat access records | 256 KiB, a lane past it taking no step | its crossing: 10 s |
| Home boards | the board's 512 KiB and 256 bytes | its crossing: 20 s |
| Ask Crewlet instructions | the instructions' 8 KiB and 256 bytes | its crossing: 0.3 s |
| atlas wakes, device sign-ins | 16 KiB, a sign-in's detail cut to fit | the read term |
| model checks | 68 KiB, an answer's lines cut to fit | its crossing: 2.7 s |
| OAuth grants | 132 KiB, a scope at most 256 bytes and an address 2,048 | its crossing: 5.2 s |
| OAuth sign-ins | 56 KiB, one whose authorization server outgrows it refused as it starts | its crossing: 2.2 s |
| the nodes away | 64 KiB: 16 on their way down or back and 48 stopped | its crossing: 2.5 s |
| every other record of the positions register: a node's positions, a trim hold, floor and backup point, a node's removal, a server's join, a node's capture stamp version, the fields a node reads on a log, a feed mark, a seat's pause, a box reading, a seat's box use, a conversation hold, a grant request, a model retry, an MCP tool's acceptance and restart, a seat's repository config trust, an SSH test, an issue report, an insight record, a Google identity, a platform mail (its sealed body at most 8 KiB), a company export (at most 64 parts, its sealed recipient at most 1 KiB), where the company's files are (at most three object stores of 5 KiB each), a device a person is told on (its sealed address at most 8 KiB), the last restore onto the cluster that is over (where at most 128 streams ended) | 16 KiB, every field bounded | the read term |
| the upload reservation ledger | 72 KiB | its crossing: 2.9 s |
| upload records | 2.5 MiB, a publish's warnings cut to fit | its crossing: 100 s |
| seats' save ledgers | 64 KiB | its crossing: 2.5 s |
| waiting harness memory | 5 MiB, its head at most 48 KiB of that | its crossing: 205 s |
| chat read records | 144 KiB, every id the UUID Chatlet minted | its crossing: 5.7 s |
| sealed credentials | 96 KiB, a name at most 255 bytes | its crossing: 3.8 s |
| atlas source standings | 64 KiB, a vendor's text cut to fit | its crossing: 2.5 s |
| what an atlas source stopped seeing | 768 KiB, 8,192 entries | its arrival: 31 s |
| atlas refresh asks, code scan standings | 16 KiB | the read term |
| an integration's status | 16 KiB, its fault and sentence cut to fit | the read term |
| an integration's findings | 64 KiB, cut and counted to fit | its arrival: 2.6 s |
| a node's status rows, each its own key | 16 KiB, every text held to its bound as stored | the read term |
| a lease's record, a resource's fencing epoch | 16 KiB, its resource, owner and preferred node each at most 256 bytes beside a 12 KiB Meta | the read term |
| a minted session's claim, beside the runs | 16 KiB, each part at most 128 bytes | the read term |
| every record of the other buckets: a completion and a seen-through mark, an apply status, a token counter and a rate window, a delivery, fire or custody claim, a rebase, a meet, a follow, a mailbox record, the object collector's and the trash reaper's reports | 16 KiB, every field bounded where it is written, a report's lists and errors cut to fit | the read term |

A read deciding a write somebody waits on is given its reply's crossing; one
deciding none, its arrival too. An upload's record is that large only at its
widest (every path of 1,024 bytes); one of a few dozen files crosses the
floor in under a second. A source's standing lists without what the source
stopped seeing, so the collect duty's tick and every report of the sources
wait a standing's crossing, never that record's, which only the duty's read
of the one source reads by its key. An integration's status names its
findings by size and SHA-256, so the readers that keep a beat's, a turn's or
a boot's window (the duty's tick, the atlas, the credential judgement) read
statuses alone
([Integration reconcile](integration-reconcile.md#what-a-surfaces-records-keep)).
A pass over a class waits the raw crossing of its bound. Each
record of the positions register is held to its class by its own fields, each
bounded where its record is validated: an engine-written sentence is cut to
what it takes as stored, and a value a person or the configuration gives is
refused naming its field.
Every other record is held to its class the same way: an identifier, a word
the engine chose or a record of those (a completion's detail, a follow's
reason, an apply status's revisions, a lease's names) is refused past its
bound before anything is sent; the object store's endpoint, bucket and prefix
are refused past 2,048, 255 and 1,024 characters, naming the field, and past
5 KiB as they are recorded together; and the object
collector's report keeps as many of its unreadable files as fit, every count
whole. Every key the store writes is of a class its bucket declares: a bucket
of several classes writes none outside them, which the contract suites check
of every write as the broker carries it. A
class declared to be read within the read term alone, as the pointer is, is at
most 16 KiB (`coord.SmallValueBytes`): its read crosses the slowest link in two
thirds of a second.

### A compare-and-set waits for the leader to decide

A conditional write (a create, an update at a revision, a removal at a
version) has **three** answers on a replicated bucket. It lands. Or the leader
compares the revision named with the key's and refuses it, naming the latter:
somebody else wrote first. Or the leader answers that **another write to that
key is still in process**, which decides nothing: the leader marks a key in
process when it proposes a conditional write and clears the mark only after
applying *and acknowledging* it, so that write may be this caller's own,
already confirmed. The client reports the last two as the same revision
mismatch.

Read as a lost race, the third answer did damage under load: a removal at the
version its caller had just read back was refused, so a create race had no
winner, and a budget charge spent all sixteen of its compare-and-set rounds on
refusals no other writer caused and reported the store unavailable. So every
conditional write waits it out (a millisecond, doubling to 64 ms) within the
write's own deadline or, where it has none, the budget below, fixed when the
write starts and moved by no attempt, until the leader answers with something
it decided. A write still undecided then is **unknown**, never a race somebody
else won. A single node has no proposal in flight and never gives the third
answer.

A write **across a link waits as long as its bytes take to cross it.** A node
without the `data` role reaches the coordination store across its leaf link,
and every node on an external broker across the network; the engine allows
such a link to be as slow as thirty seconds a mebibyte, the
[object store's floor](object-store.md). Held to the client's five seconds, a
write whose value took longer to cross failed as the store being unavailable
while its bytes were still on the link. An MCP listing of up to 896 KiB, which
every node with seats writes and which takes about 26 seconds at the floor,
failed the same way under the beat's fifteen seconds, on any link below about
60 KiB a second.

- **No caller deadline:** the write waits five seconds on a member's own
  connection. Across a link it waits the time its key, value and headers take
  at the floor for every send the client may make of it (the client sends a
  write nobody heard again, twice at most, inside the one wait). An attempt
  after an in-flight answer waits within that same bound, so a write the
  leader keeps answering in flight ends unknown at it.
- **A caller's own deadline** is kept, but on an external broker the client
  does not check it while a write waits for the connection (which a large
  write holds for its whole length) or while the write is in the socket. A
  write is held behind every large write ahead of it on its connection, each
  for up to the client's write deadline of about eight minutes, and then for
  its own ([Delivery Semantics](event-system.md#delivery-semantics)). A node's
  holds ride a connection of their own ([below](#backends)).
- Each node states how its connection reaches the store when it opens it, from
  its broker's kind, since the store cannot see how the connection was made.
- A node's MCP listings are written on a pass of their own beside its
  fifteen-second beat, each waiting as long as its bytes take, so a slow
  listing holds up no beat. The definitions a moved catalogue names are read
  off the beat's fifteen seconds too, each in its own read's time.
- A caller that bounds a change of a value of megabytes for its own reason (a
  sandbox run's record and the parts beside it) adds the crossing itself: the
  store says how long a change of a value at what one key holds takes to cross
  the node's connection (its read's reply, below, and every send of its write;
  `coord.MaxValueCrossing`, thirteen minutes across a link at the floor, none
  in the store's own process), and the caller's bound is its reason plus that
  ([What a run's record and its log keep](code-sandbox.md#what-a-runs-record-and-its-log-keep)).
  A caller that bounds a read alone adds the reply's crossing alone
  (`coord.MaxValueReadCrossing`, four minutes across a link at the floor): a
  read sends no write.
- Not covered, and the event system's to say: a link slower than the floor,
  and a link busy with traffic ahead of the write
  ([Delivery Semantics](event-system.md#delivery-semantics)).

A read of a **large value waits as long as its reply takes to cross.** The
leader's reply carries the value base64-encoded in JSON, a third larger, heard
only once its last byte is in. A read is otherwise re-asked every two seconds
and never waits longer than thirty seconds, the longest silence the broker
keeps. Each class of key is read by the time its bound takes. A sandbox run's record
and the parts beside it are budgeted to what one key holds, so a reply at the
bound is eight mebibytes: four minutes across a link at the floor. Held to thirty seconds, a record past
about 768 KiB could not be read across a slow link, nor changed by the
read-decide-write every change is; and each two-second re-ask put another
whole reply on the link the first was still crossing. So across a link a read
of a run's key is given the crossing of a reply at its bound at the floor,
beyond the read term and the thirty seconds, and is asked once. An activation
body is given its arrival as well, the time to build and decode it, since no
writer waits on its read. On a member's
own connection, which crosses nothing, it keeps the read term: a caller waits
within a reason of its own (five seconds at the shortest), and a request a
member dropped across an election is asked again two seconds later, where the
new leader answers it. Building and decoding an eight-mebibyte reply takes
tens of milliseconds. A class of small values keeps the read term and the
thirty seconds wherever the node is.

---
## What the fleet shares

```mermaid
flowchart LR
    subgraph COORD["coordination store — shared by the fleet"]
        L[("leases<br/>seats · presence")]
        D[("duties<br/>fleet singletons")]
        E[("epochs<br/>the fencing counter")]
        C[("config<br/>activation pointer")]
        S[("status<br/>one key per node")]
        NS[("node status<br/>each node's own, MCP, model<br/>and growth rows")]
        LG[("ledger<br/>turn completions")]
        CL[("claims<br/>delivery dedupe")]
        SP[("spends<br/>spent setup states")]
        NT[("notices<br/>what the identity issuer ended")]
        IK[("issuer checks<br/>what the issuer is asked again with")]
        R[("rate<br/>notification valve")]
        CW[("counter windows<br/>day-wide counts")]
        B[("budgets<br/>org · per-seat spend per window")]
        MT[("meets<br/>who meets whom, live")]
        F[("fires<br/>scheduled dispatch claims")]
        RB[("rebases<br/>where old work's writes are minted")]
        SR[("sandbox runs<br/>each executor's record")]
        HP[("harness pending<br/>memory no node could apply yet")]
        SEC[("secrets<br/>the company's sealed credentials")]
        INT[("integrations<br/>reconcile status per surface")]
        AS[("atlas sources<br/>each source's standing")]
        AR[("atlas source refreshes<br/>a person's read-now asks")]
        AC[("atlas code scans<br/>each repository's and forge's standing")]
        MB[("mailboxes<br/>seat mailboxes that may exist")]
        POS[("positions<br/>what the state log may delete · seat pauses")]
        OBJ[("objects<br/>the file store · collector report")]
        FO[("follows<br/>chat threads a seat follows")]
        CR[("chat reads<br/>each seat's cursors · mutes")]
        CU[("custody<br/>which data node keeps a batch")]
        UP[("uploads<br/>bytes an upload has reserved · seat save ledgers")]
        DL[("deliveries<br/>webhook deliveries taken · edge serving record")]
    end
    subgraph NODE["node — its own database"]
        DB[("events<br/>conversations<br/>company payload")]
    end
    N1["node-0"] --> COORD
    N2["node-1"] --> COORD
    N1 --> DB
```

| Slot | Answers | Documented in |
|---|---|---|
| `leases` | Which node runs which seat, and which nodes are alive at all; and short leases a caller holds for one job, such as the renewal of a company OAuth grant (`mcp_oauth_renewal` per MCP server, `integration_grant_renewal` per sign-in of an installed module's connection, `module_renewal` per token that [an installed module's connection](../getting-started/configuration.md#connecting-an-installed-module) renews: one node at a time, so two nodes never spend one refresh token) | [Seat Ownership](seat-ownership.md#the-lease), [Tools and MCP § Signing in with OAuth](../guides/tools-and-mcp.md#signing-in-with-oauth) |
| `duties` | Which node holds which [singleton duty](seat-ownership.md#singleton-duties), and every other lease that is not a seat or a node's presence, [Worklet's](../guides/worklet.md) claims on a running move or merge among them, each engine process's taker lease: that it still keeps the executor sessions it began taking ([Code Sandbox](code-sandbox.md#each-launchs-session-kept)), a person's control of one executor launch's browser, `browser_control:` ([below](#a-persons-control-of-an-agents-browser)), and an artifact upload's two: a keyed publish's run on its upload, `upload_finalize:`, and the upload's transfer window, `upload_window:` ([Artifacts](artifacts.md#uploads-and-quotas)). Each key goes with the bucket's age three hours after its last write, leaving no marker, so the upload leases never outnumber twice the upload records the `uploads` bucket keeps for thirty hours. Its own bucket because those and a seat want opposite TTLs: see [The lease TTL bounds seats and presence only](#the-lease-ttl-bounds-seats-and-presence-only) | [Seat Ownership § Singleton duties](seat-ownership.md#singleton-duties) |
| `epochs` | The monotonic fencing counter each seat's, duty's and node's tokens are minted from, and the one counter every taker lease's are: a taker names one process, so a counter of its own would leave a record per process start, and nothing removes a counter. And the one counter every browser control's are, for the taker's reason: a launch is a resource nobody leases again once its job ends. And one counter for each of an upload's two lease classes, for the same reason. Its own bucket because it is the one thing here that must never expire (see the retention table below) | [Seat Ownership](seat-ownership.md#the-lease) |
| `config` | Which revision **is** the company: every config read, on every node, answers it, and every config write is built on it. The key's own revision is the fencing epoch | [Control Plane](control-plane.md) |
| `status` | What each node last tried to apply and how that went (`error` or `degraded` is a refusal), the epoch it last applied, the revision it serves, the revision it would come back on if it restarted now, and when it last said so, on its own clock (a peer's freshness is judged on the bucket's stamp). A refused re-activation of the revision a node already runs names one revision in both of the first two, so a refusal is read from the status, never from the two differing; the epoch it applied trails the one it tried exactly while the status is a refusal; what a node boots on is a third revision, which parts from what it serves while a write to its boot row is being retried, and is absent on a node whose own database is discarded at every start | [Control Plane](control-plane.md) |
| `node status` | What each node says of its MCP servers, its models, its runners, what it runs on, the runs of its seats waiting for an operator, its backup schedule and what it logged at error: rows of its own per node, beside its presence rather than on it, counted only while the node holds its presence at the epoch they name | [Its status record](#its-status-record) |
| `ledger` | Has this trigger already been worked — read before a turn, written after one. And which of a seat's runs that are over came with an outsider's words, and when they ran | [The completion ledger](seat-ownership.md#the-completion-ledger), [Whose words came with the work](email.md#whose-words-came-with-the-work) |
| `claims` | Has this inbound delivery been seen (the dedupe that used to be a per-process map, so a third-party app's retry to a *different* ingress node woke the same seat twice). Each claim carries its own TTL and lapses that long after the store took it, on this bucket's clock ([ADR-0210](../../adr/0210-every-instant-a-store-stamps-is-judged-on-its-own-buckets-clock.md)); see the retention table below. A delivery taken is remembered past its claim in `deliveries`. Which copy of a module's event woke an agent first is claimed here too | [Event System](event-system.md#a-modules-event-wakes-agents) |
| `spends` | Has this one-time setup state already been spent: the state of a person's [trip to an app](../reference/api-endpoints.md#get-tripsconnection). A claim here must outlive every instant any node still honours the state, so it gets a bucket whose age is that long rather than the delivery claims' | [Accounts a person makes](../getting-started/configuration.md#connecting-an-installed-module) |
| `notices` | When the identity issuer last said that one of its sessions, or an account of its, is over: what a sign-in still under way on any node is judged by, keyed by a blind and naming nobody. Read from the bucket's leader, and a sign-in that can't read it opens nothing | [Signing in through an issuer](identity-and-access.md#signing-in-through-an-issuer) |
| `issuer checks` | What the identity issuer is asked with whether a sign-in still stands there: its refresh token, sealed under the fleet keyring, and when the issuer last said yes. One per sign-in, rewritten about every hour at the version read, so no token the issuer has replaced comes back. The bytes are ciphertext. Beside them, one record of when the last pass over all of them finished, by which every node knows that somebody still asks | [Signing in through an issuer](identity-and-access.md#signing-in-through-an-issuer) |
| `rate` | The notification valve. Four nodes ran four of them, so a seat capped at five a second emitted twenty | [Event System](event-system.md) |
| `counter windows` | Counts over a window wider than the valve's, up to a day: the requests a [delegate](../guides/delegated-decisions.md) may allow in an hour, of each kind and, for SSH commands, on each server, and the records an agent may make in the atlas in a UTC day. One node's count of either would let each node grant the whole allowance again | [Atlas § What agents record](atlas.md#what-agents-record) |
| `budgets` | Org and per-seat token spend **per calendar window** — one record per scope with a slot for the day, the ISO week and the month on the company's clock, each carrying the window's label, its spend and when the gate last turned a call away in it (cleared by the next charge the scope admits, and by the window turning over). Caps stay config-derived in memory; only *usage* is shared, because a counter per node makes an org cap of 500 000 into N × 500 000. The refusal is kept beside the counter because it is the gate's own decision and every node reports it: a refusal one node remembered would flicker on a dashboard as different nodes reported. See [Token budgets are windows](#token-budgets-are-windows) | [Deployment § Token budgets](../guides/deployment.md#token-budgets) |
| `meets` | Who is in each meet between agent seats and in which run, who declined or left and why, which people spoke in it, how many of its messages have counted against its budget, how it closed, and which of the engine's own words are still owed to whom. The node holding each seat reads it to decide whether a message reaches that seat's run, and a seat waiting in a meet watches it. It is an authorization and accounting record and holds no words but the meet's title | [`internal/meet`](https://github.com/crewlet/crewlet/tree/main/internal/meet) |
| `fires` | Has this scheduled dispatch already been claimed, is that claim's fire settled or [left for another node to finish](scheduling.md#a-claim-nobody-finished), who holds a claim on this minute (asked before a fire is recorded as missed), and how far the schedules are settled: one mark, moved by the scheduler's duty holder, which the next one starts from. The scheduler is a singleton *duty*, so it moves, and a successor reading its own database found an empty ledger and gave every company two standups | [Scheduling § At-most-once](scheduling.md#at-most-once) |
| `rebases` | Which instant a unit of work's tracker, knowledge-base and chat writes are minted at, for the work that began longer ago than the [operation ledger](../guides/replication.md#what-a-retry-is-judged-by-the-instant-its-operation-was-minted) remembers — a trigger dispatched a month late, a turn resumed a month after it parked. The attempt that finds its work's start past that horizon mints at its own instant and records it here, and every later attempt at the same work — a crash re-run, a retried resume, the next half of the turn — inherits it. Company-wide because the next attempt runs wherever the seat's delivery is taken next: a successor reading its own database found nothing and wrote every write of the attempt before it a second time | [Turn Engine § A turn's two identities](turn-engine.md#a-turns-two-identities) |
| `sandbox runs` | Every agent seat's executor, one record per turn: its box and the node it runs on (`launch_node`), its turn's parked state, its owner and fencing epoch, its grants on Gitlet and the floor its box reads at, a person's answer sealed under the fleet keyring, a stop's decision, and whether its tokens are already charged — and, beside each record under a key of its own, the run's bridged tool log, which no listing reads, which is written only beside a record, and which the record's delete removes with it; and beside it too the secrets the run's box was handed, sealed — by its launch, and every token the completion poll renewed in the box since, each recorded there before the poll wrote it, or the set marked as holding less than the box where it cannot be — which only a capture of its session (to scrub them out), the next launch's opening (to carry them forward into a box it continues in) and the poll's record of a renewed token (a read of the record, then one compare-and-swap of the set) read, and which the record's delete removes as well; and beside it too the turn's leads, what carried each session of the run on (a person's answer, a review that sent a round back, the turn's task), each sealed under the fleet keyring, which only a resume reads and only the attach that names a job's command writes, ahead of its write of the record, and which the record's delete removes as well; and beside it too [what its job came to](code-sandbox.md#durability-completion-and-observability), which the collection that read the box writes, only a later collection and the verdict that a job is lost read, and the record's delete removes as well. A run outlives its turn, its process and sometimes its node, and is recovered by whichever node owns the seat *next*. After the launch creates it, every change is one read-decide-write the store runs: a write another writer beat is decided again on the record as it then stands, within the bound every fleet key shares ([above](#the-three-valued-answer)), because one run's record takes every tool call its box makes — from as many as twenty subagents at once — beside its seat's own writes. Every flip of the run, every listing of the fleet's runs and every git request of its box reads the record whole, and never the tool log beside it; the boot's epoch floor, the executor sessions' retention and one seat's listings read the standing its writer states in the same message instead, and only that seat's records whole ([Code Sandbox § The run's record](code-sandbox.md#the-runs-record-and-what-it-costs-to-read)). A node can watch the tool log beside a run's record by its own key and hear only the log's writes, never the record's. A node can watch one run's record by its turn id and hear only that run's changes — which the node serving the run's tool bridge does, for the turn's notes: from the run's launch to its turn's end the record carries every note a person sent the turn, each sealed under the fleet keyring and filed by any node with one of those writes ([ADR-0067](https://github.com/crewlet/crewlet/blob/main/adr/0067-a-note-to-an-executor-waits-sealed-on-its-record.md)) | [Code Sandbox](code-sandbox.md) |
| `secrets` | The company's credentials, one sealed envelope per `${VAR}` name, and the engine's own sealed rows under names no `${VAR}` reaches (the identity estate's key under `iam/`, the one push notifications are signed under in `push/`, each MCP server's OAuth grant under `mcp/<server>/refresh`, and what an installed module's connection renews under `module/`, which no operator surface lists, reveals or deletes). Coordination holds bytes it has no key for; the node opens them at the edge. It was the last kind of company-wide state living in a node's own database, so `crewlet secrets set` reached one node and a rotation half-landed | [Secret Store](secret-store.md) |
| `integrations` | Where each external surface's reconcile pass got to, in two records per surface: its **status** (`status.<kind>`: its phase, the address it was set up against, whether a disconnect has been asked for, and its findings named by size and SHA-256 with what a person owes and what the record left out) and its **findings** (`findings.<kind>`), written first, so the readers that keep a window read the status alone. It is company-wide because the loop is a fleet singleton and moves: a status in a node's own database would be a screen that changed answer depending on which node served the page | [Integration Reconcile](integration-reconcile.md) |
| `atlas sources` | Each [atlas](atlas.md) source's standing: when it was last read whole, what that read cost in calls and withheld values, its last fault, the listings it was refused, and, as a record of its own read only by the duty, which entries it has stopped seeing since when. Company-wide because the collect duty that rewrites it is a fleet singleton and moves | [Atlas § What integrations read](atlas.md#what-integrations-read) |
| `atlas source refreshes` | A person's ask that a source be read now, who asked and when, kept apart from the standing the duty rewrites whole, so the node a person asks on need not hold the duty | [Atlas § What integrations read](atlas.md#what-integrations-read) |
| `atlas code scans` | Each scanned repository's standing (the commit last read whole, the files listed and read, the calls, what was refused) and each forge's standing for its repositories' files, filed under the host each is read from, so a reader lists one host's alone | [Atlas § What a repository's files declare](atlas.md#what-a-repositorys-files-declare) |
| `mailboxes` | Which seat mailboxes may exist, and since when a seat has been missing from the active revision. Every node records the seat's id — the one its inbox and control subjects are named by — before it creates the seat's durable subscriptions, because a removed seat is gone from the org every node derives names from and the retirement's absence stamp and mark have nowhere else to live. A mailbox that escaped the record is found by listing the broker's subscriptions. The absence and the retirement are marks the store stamps, judged against this bucket's own clock, never a sweeping node's. Every change is a compare-and-set, since a returning seat's registration and the sweep that retires a mailbox write the same record | [Seat Ownership § Singleton duties](seat-ownership.md#singleton-duties) |
| `follows` | Which chat threads each seat is following, one record per (backend, seat, channel, thread) — the seat named by its handle. It is company-wide because an inbound chat message is claimed and parsed by ONE node — `notify-inbound` is a competing consumer group — and the next reply in the same thread by whichever node wins that time: a follow only one node could see made a non-mention reply reach its seat by chance, less often the more nodes ran. Every follow is written here and nowhere else; no node's own database holds one. A write is conditioned on the record it read and keeps the STRONGER reason — the reason decides whether a reply obliges an answer, so a seat named in a thread is never left following it for a broadcast, whether the broadcast came later or raced the mention on another node | [A chat from a module](../getting-started/configuration.md#a-chat-from-a-module) |
| `harness pending` | What a run changed in its harness's own memory while no node could apply it to the executor log: one record per capture, under its seat, harness, the instant it was taken and its operation id, its body sealed. Beside the body, in the same write, the record's **head** states whose run it was, how many files changed, the keyring keys it is sealed under, each database's change and every object the record names in the [object store](object-store.md), so what waits is listed, and those objects kept from the [collector](object-store.md), without a body being read. A head that is missing, or does not say which objects it names, is an error, never "nothing waits". One capture is at most 5 MiB, and changes only by compare-and-set. The queue holds 256 MiB, which the broker reserves whole when a data node makes the bucket, and past which it refuses every node's capture. It is made at a data node's start, once the logs and files have their reservations, and only where the other buckets then keep 768 MiB; a company [without that room](../guides/deployment.md#the-minimum-room-for-a-fresh-node) has no bucket, so nothing waits and a capture is refused, which is an answer and never an outage. When each is applied, and the bounds on what waits: [Harness memory that waits](code-sandbox.md#harness-memory-that-waits-for-a-node) | [ADR-0206](../../adr/0206-a-short-lived-jobs-objects-are-named-by-its-coordination-record.md) |
| `chat reads` | How far a person has read in each room of the engine's own chat, which rooms they have muted, and whether they are in do-not-disturb: one record per **seat**, kept under the human seat the person acts as, the name every personal record is kept under. **Deliberately not on the chat log**: a cursor is a fact about one reader's attention, nobody replays it and no row is derived from it, while a log record would be applied by every data node, kept for the log's whole replay window and written far more often than messages are, because a person reading a busy room flushes a cursor per screen. A record is forgotten by the [maintenance duty](seat-ownership.md#the-removed-seat) 24 hours after a sweep first marks its seat gone from the company, the 24 hours counted from the store's stamp on the mark against this bucket's own clock, and kept if the seat is back before then. A flush is a **merge** under a compare-and-set, so two tabs never lose each other's progress and a cursor never moves backwards. A mute is per room, and past 256 rooms the cursor furthest back in the log is the one dropped, while a 257th mute is refused. Every room, message and thread id a flush names is the UUID Chatlet minted for it, and a flush naming any other is refused, so a record is at most 144 KiB. **The seat's next holder inherits it**, as it does the seat's inbox, pins and personal views: the person once reinstated, or whoever is given the seat after they are moved or removed. **Every node serving sockets watches it** and pushes a changed record to that seat's own tabs, so a flush taken by any node reaches every tab without one node telling another. Its own bucket although its retention is the `positions` register's, because it is the busiest record the fleet writes and every chat screen reads it: in the register its flushes would share the one replicated group, and its reads the one leader, that the trim's inputs are written and read through | [Chatlet § People](chatlet.md#people) |
| `custody` | Which data node keeps each batch of a stateless node's events. A node without the `data` role keeps no event log, so it publishes its events in batches and a data node writes each batch it takes — and since the group can deliver one batch to two data nodes, the writer then claims the batch here, create-only, **after** writing it: the winner keeps the batch and any other writer deletes its copy. Company-wide because the two writers are different nodes, and claimed after the write because a claimant that died before writing would hold a batch nobody wrote. A record no claim wrote — one that does not decode or names no node — is answered as *undecidable* rather than as a keeper or an outage, and every data node holding that batch leaves its copy as it is while settling the rest | [Deployment § Custody](../guides/deployment.md#custody-the-rows-of-a-node-without-data) |
| `uploads` | The bytes each upload intent has **reserved** that no record names yet: one ledger of every hold the company has outstanding, written by compare-and-set so two intents racing for the last of a budget cannot both win, and one record per upload naming the keys the engine minted for it and how far each transfer got. Beside them, each seat's ledger of the sessions its runs saved as they worked, counting the saves the object collector has yet to delete against the seat's session budget. Company-wide because the quota is the company's, the intent and its transfers can land on different nodes, and a seat's job can move to another node between two saves | [Artifacts § Uploads and quotas](artifacts.md#uploads-and-quotas) |
| `deliveries` | Has the fleet already taken this webhook delivery, for as long as its vendor can send it again: the apps of some installed modules keep a delivery's id on a redelivery and redeliver for days, past a claim's five minutes. And when the webhook edge last served, so the first node to serve after an hour or more in which none did records the absence, the hour judged on this bucket's clock against its own stamp, and when the memory began, so a catch-up never asks for a failure older than the memory can vouch for, and the last delivery taken at each address whose app gives up on one that fails. Company-wide because a redelivery reaches whichever node serves, and the absence is the fleet's, not one node's | [Webhook Catch-up](webhook-catch-up.md) |
| `objects` | What the `object-collector` duty last found, because the duty moves and every node's `/fleet` reports the latest pass whoever ran it; the `trash-reaper` duty's last pass, which the node that takes the duty next resumes its schedule from; and the `storage-count` duty's last count, which every node holds a put to under the [storage limit](object-store.md#the-companys-storage-limit) | [Object Store § Collection and audit](object-store.md#collection-and-audit) |
| `positions` | **What the state log may delete**, in four key classes: where every data node stands per domain and the furthest it ever read (`stood`, which outlives a database that is replaced, and names an earlier log until the node stands in a generation of the one built in its place), the live pins a backup or a joining node holds, what each node's newest backup and each log's newest operator acknowledgement cover, and the floor the trim itself published with the term that is holding it. Four classes in one bucket because all four answer one question and all four need the same retention, which is none. The **seat pauses** (`seat_pause`) share it for that retention alone: which seats a person has paused (keyed by the seat's agent id, derived from its handle, and lifted once a published company no longer has the seat, so a seat later created under the same handle does not start paused), by whom and through which credential, why, and whether they also stopped the running turn, because an expiring pause is a resume nobody chose. And **the capture stamp version each node asks again whole** (`capture_stamp`, one record per node id, seats-only nodes included, written as the node starts and before it claims presence): what a session take reads for a node offline before it keeps media apart, so it needs no age, is never removed and is bounded by the node ids ever run; a retirement standing against it takes the node out of that count ([Code Sandbox](code-sandbox.md)). And **which record fields each data node reads on each log** (`record_reads`, one record per log and node), written before the node applies a record and again by any heartbeat that finds it gone or saying anything else. A writer of a newer field asks each node the log counts, by key, before it publishes, and waits for one that has not said, so it needs no age, is never removed and is bounded by the logs and the node ids ever run ([Replication](../guides/replication.md#which-records-an-upgrade-holds-back)). And **each node without `data`'s clock row** (`clock`, one record per node id), the instant the node stamped on it beside the instant the store took it, written every heartbeat so the one stream leader that stamps the data nodes' rows measures that node's clock too: a row stored outside the measure's window counts for nothing in it. The later of a node's two rows is also when it was [last heard](code-sandbox.md#how-long-a-silent-node-is-waited-for), which only a row that stays can say, so it needs no age, is never removed and is bounded by the node ids ever run ([Every machine's clock](../guides/deployment.md#every-machines-clock)). And it holds **what each node's MCP servers list** (`mcp_listing`, one record per server and node, carrying the presence epoch it was written under) and **each tool definition whole** (`mcp_definition`: its schemas and its words, which a listing cuts, stored once under the definition's digest, a definition waiting for a review kept first), for that retention too: an age would forget the listing of a server that has not changed in a week. A node writes its listing when it changes and removes it when it shuts down; a reader counts it only while its node holds its presence at that epoch; and the maintenance sweep removes what a dead node left, and a definition no listing has named for two sweeps ([ADR-0074](../../adr/0074-every-node-publishes-what-its-mcp-servers-list-and-the-fleet-reads-the-union.md)). And **a person's request to restart an MCP server** (`mcp_restart`, one record per server and one per seat a person restarted one instance of): an ask, the latest write kept, which every node applies once, restarting what began before the ask as the record's age on the register's clock dates it, so it needs no age and goes when the configuration stops declaring the server or the seat ([Tools and MCP § Restarting a server now](../guides/tools-and-mcp.md#restarting-a-server-now)). And **each MCP server's latest test** (`mcp_check`, one record per server, the current value only, at most 32 nodes with every sentence bounded): an age would take it off the server's page while it is still the latest, so the last test to finish is shown, in the order the register took it and never by a node's clock, and it goes when the configuration stops declaring the server ([Tools and MCP § Testing a server](../guides/tools-and-mcp.md#testing-a-server)). And **each SSH server's latest Test connection with each authority** (`ssh_test`, one record per server and authority, at most eight steps), which a rotation's promote reads: the last test written stands, so the promote takes the last test to finish, never the later stamp on a node's clock, a test of a server since changed counts for nothing, and every authority's test of a server goes when the configuration stops declaring the server ([SSH](../integrations/ssh.md)). And **the definition each MCP tool's level was decided on** (`mcp_accepted`, one record per server and the server's own name for the tool: the digest accepted, who accepted it and when, and the definition's bounded words), written by compare-and-set by the node that lists a server first and by people deciding its changes: an age would put every tool of a quiet server back in front of a person, so a removal accepted keeps its record and the maintenance sweep removes those of a server nothing declares or lists, and the definition a record names is kept with it, so a change is shown whole ([ADR-0078](../../adr/0078-a-tools-level-holds-only-for-the-definition-it-was-decided-on.md)). And **the repository config each seat trusts** (`repo_config_trust`, one record per seat, repository, harness and digest, the repository keyed by its Gitlet id or its remote and hashed into the key: the repository's name, the commit, branch and config roots it was read at, why, who and when), written by compare-and-set by the seat's run (`trust_repository_config`), deleted at the version read by the seat or by a person ([`DELETE /setup/access/repo-config-trusts/{id}`](../reference/api-endpoints.md#a-seats-trusted-repository-configs)), and read per seat, so a seat on several branches holds a trust for each, at most 16 per repository and harness, the trust past them dropping the oldest by the store's version: an age would load nothing the seat had decided to trust, so a trust holds until it is withdrawn or dropped, it goes with a removed seat, and the maintenance sweep removes those of a Gitlet repository whose purge has begun or ended (a deleted one keeps its trusts, since a restore brings back the same id), deciding from Gitlet's linearizable answer and dropping nothing when Gitlet cannot be read. And **each MCP server's OAuth grant**, its public half (`mcp_oauth`, one record per server: who signed in, the issuer and client, the scopes, when it runs out and why its last renewal was refused, never a token), good until somebody signs out or removes the server, and **a sign-in in progress** (`mcp_sign_in`, one per server, its PKCE verifier and client sealed in it), lapsed by its own expiry as a device sign-in is ([ADR-0075](../../adr/0075-an-mcp-servers-oauth-grant-is-the-companys-sealed-in-the-estate-and-renewed-by-one-holder.md)). The sign-in of [an installed module's connection](../getting-started/configuration.md#connecting-an-installed-module) keeps the same two in classes of its own (`integration_grant` and `integration_sign_in`), so the two families never share a record ([ADR-0178](../../adr/0178-an-integrations-consent-grant-is-a-named-grant-of-the-same-machinery.md)). And a model entry's own three, one record each per entry: **a person's retry** of a model sitting out (`llm_retry`), naming its ask, the latest write kept, which every node applies once, clearing what it opened before the ask as the record's age on the register's clock dates it, and which goes with the model; **a device sign-in in progress** (`llm_device_sign_in`), lapsed ten minutes after its code expires and removed by every node's sweep once it has; and **the model's latest test** (`llm_check`), written by the node running it and read by whichever node a poll reaches, lapsed ten minutes after it ended, or after its deadline for a test whose node stopped before it could end it, and gone with the model ([Model backends](llm-backends.md)). And **the conversations the engine holds** (`conversation_hold`, one record per seat and conversation, the conversation hashed into the key): a conversation whose context did not fit twice in a row, lifted when a person writes on it or the seat's models change, never by an age ([ADR-0117](../../adr/0117-a-failure-a-retry-cannot-cure-pauses-its-seat.md)). It holds **what a run found in a seat's box** (`box_reading`, one record per seat and cell, with the fingerprint of what made the box): the memory it is held to and whether it has a browser and a container runtime, replaced by the next fresh box's reading and dropped with a removed seat ([ADR-0104](../../adr/0104-a-seat-is-told-its-access-every-turn-and-what-changed-once.md)). And **what a seat's last boxes used** (`box_use`, one record per seat, its last ten boxes' most CPU and memory with when each was read, in whichever cell they ran), which sizes the seat's next kubernetes box: a use older than seven days no longer counts and is dropped at the seat's next write, so the record needs no age of its own, and it goes with a removed seat ([ADR-0194](../../adr/0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md)). And **what the kubernetes boxes and their homes used** (`box_meter` and `box_home_meter`, 32 fixed shards each, keyed by shard number), which the usage totals sum: figures that only grow, so they need no age and are never removed ([ADR-0197](../../adr/0197-the-fleet-counts-every-kubernetes-box-once.md)). And **why each kept kubernetes home went** (`kept_home`, one record per turn that left one: the reason, written by compare-and-set before its claim is deleted), which the conversation's next turn reads on whichever node launches it; the maintenance sweep removes a record seven days after its last write, on the register's own clock ([ADR-0204](../../adr/0204-a-conversations-box-outlives-its-turn.md)). Every listing filters by class. And it holds **the defects the engine found in itself** (`issue_report`, one record per fingerprint, with its report, whether it was sent and what the relay answered), so that of the nodes that detect one defect one sends, at most once in seven days, counted on the bucket's clock from the outcome's write ([Engine Issue Reports](../guides/engine-issue-reports.md#how-often)): a record replaced rather than aged, one per class at one engine function. And **the operating insights the company shares** (`insight_record`, one per catalogue class and ISO week, with the sealed record), so that one node sends each ([Operating Insights](../guides/operating-insights.md)). A send under way in either is aged on the instant the store took its claim, against the same bucket's clock read now, never on a node's own ([ADR-0210](../../adr/0210-every-instant-a-store-stamps-is-judged-on-its-own-buckets-clock.md)). And it holds **each person's Home board** (`home_board`, one record per human seat, the widgets they placed on the dashboard's Home as the dashboard saved them, written by compare-and-set at the revision the person read): an age would hand a person who stayed away a while a Home they never chose, so it goes only when the maintenance sweep forgets the board of a seat absent for 24 hours, counted from the store's stamp on its absence mark on the register's own clock, as it forgets the seat's chat read state ([The removed seat](seat-ownership.md#the-removed-seat)). And it holds **each person's Ask Crewlet instructions** (`assistant_instructions`, one record per human seat, how they want its answers written, written by compare-and-set at the revision the person read), forgotten with the seat's Home board, at the same grace. And it holds **the mail waiting for the operator's mail hook** (`platform_mail`, one record per mail under its idempotency key, the mail sealed under the keyring with its attempts and when the next is due), so that of the nodes that find one mail due one claims its attempt by compare-and-set and a mail outlives the node that queued it: it goes when the hook takes or refuses it, when its invitation is cancelled, or at its link's expiry, and the maintenance sweep drops one an hour past that which no node's outbox dropped ([Platform Mail](../guides/platform-mail.md#queueing-and-retries)). And it holds **the company's exports** (`company_export`, one record per export under its sequence number: where it stands, who asked, the recipient and the link's secret sealed under the keyring, the node building it and the object store parts its archive is cut into), so that one export builds at a time, a start creating the record one past the newest by compare-and-set, and the object collector keeps the parts while a record names them ([ADR-0206](../../adr/0206-a-short-lived-jobs-objects-are-named-by-its-coordination-record.md)). And **the browsers people are told on** (`push_device`, one record per browser under a digest of its address at its push service: whose it is, what the session it was last confirmed from states and which key signed that, what it is told, and its address and keys sealed under the keyring): any node may send one a notification, and an age would end one its person still uses, so the maintenance sweep removes those whose session was ended and those unseen for 90 days ([Identity and Access § A device outlives the session it was added from](identity-and-access.md#a-device-outlives-the-session-it-was-added-from)). And **what each person was told on them** (`push_told`, one record per person with a device: a short digest of each thing that waits on them and when it came to, never its words), so that whichever node tells them next says nothing twice: it goes with their last device. And **the stop of agents' email** (`email_stop`, one record for the company: who stopped it, why and when), which every node watches: the first stop stands until somebody lifts the very one they read, by a delete at its version, and an age would let email go on by itself. Beside it stands which losses of the email log are answered (one record in the same class: between which instants the broker had stored what was lost), so that no node puts back a stop that somebody lifted ([Agents' Email](email.md#stopping-it-at-once)). And **where the company's files are** (`object_backends`, one record), written by the first node to boot and gone by from then on, so that the files are never split between two stores nor go back into one that is being emptied, with how far they have come on the way to another (`files_move`) and the entry that every upload writes to ask whether that record still stands (`object_backends_stand`): an age would let the next node record another store with nothing failing ([Object Store](object-store.md#one-store-per-fleet)). So is **what the whole fleet has one value of** (`fleet_settings`, and in `fleet_settings_state` how far the streams have come to it): an age would drop what somebody decided, and nothing would say so ([Settings of the whole fleet](../guides/node-settings.md#settings-of-the-whole-fleet)). And **which marks its collector left** in an S3 store (`collector_marks`, one record for each), so that it knows [another company's](object-store.md#another-company-in-the-same-place) from its own. And **the fleet's own keys** (`fleet_keys`: one record for each, whose material is sealed under each key that a node's file held for it, and one for each time that a key came into use, kept under the number of that use, so that nodes that start together go by the same one), which nothing removes, since whatever is sealed under one could never be opened again. And **the servers that may join** (`joining`, one record per join code: the code under the fleet's keys, and once a server asked with it, which one and how far that has come), written only at the version read, so that a code is one server's even where two ask through two nodes: each record says when it is over, and the maintenance sweep removes it then. | [Retention](../guides/retention.md), [Changing a log's ceiling](../guides/retention.md#changing-a-logs-ceiling), [Agent Runtime § Pausing a seat](agent-runtime.md#pausing-a-seat), [Tools and MCP § What every server lists](../guides/tools-and-mcp.md#what-every-server-lists) |

A fleet is not configured — it is **discovered** from these, which is why adding a node is starting a process and removing one is stopping it.

---

## Retention is a bucket's age

Every slot above except `epochs`, `config`, `meets`, `sandbox runs`, `harness pending`, `secrets`, `integrations`, `atlas sources`, `atlas source refreshes`, `atlas code scans`, `mailboxes`, `chat reads`, `objects` and `positions` forgets on a horizon, and the horizon is a property of the **bucket**, not of the write. `leases` is in that group and is the load-bearing case: a lease does not expire because something deletes it, it expires because the bucket's age *is* the lease TTL, which is exactly what makes a dead node's seat reclaimable with nobody around to release it. `duties` is in it too, with one difference that matters: its age only reaps a record, and a duty — or a tracker claim — ends at the deadline its own record carries, judged by every reader against the broker's clock (see [The lease TTL bounds seats and presence only](#the-lease-ttl-bounds-seats-and-presence-only)). `claims` has the same difference: a delivery claim lapses at the deadline its record carries, judged against the clock of the node claiming next, so a five-minute webhook claim and a thirty-minute socket claim share one bucket. That deadline is data in the record rather than a per-key TTL, so the create-only rule below does not reach it.

That is a constraint rather than a preference. On the default embedded backend a per-key TTL is *create-only*: an update clears it, leaving the key immortal. A rate window that is incremented four times would therefore never expire — the one key in the system guaranteed to be written more than once. So each retention is fixed when its bucket is created, which is why they are **separate buckets** rather than prefixes in one:

**Fixed when the bucket is created means fixed by whoever created it.** Every node opens every bucket at boot, and a node that finds one already there *adopts* it rather than rewriting its configuration — including the `leases` bucket, whose age is the lease TTL. So on a fleet the retentions in force are the ones the first node to boot asked for, and a peer configured differently logs `coord_kv_lease_ttl_differs` naming the value actually in force and then runs at it — its acquires, its heartbeat, the budget it spends giving seats back on a drain and the lag at which its [event-loop watchdog](seat-ownership.md#the-wedged-node-and-why-it-leaves) ends the process all derive from the live TTL rather than from its own file, because the bucket's age is what expires a lease and a node claiming longer than the bucket allows would have every acquire refused and hold no seats at all. The alternative — every node asserting its own Tier A on every boot — is N writes against a metadata group that is still electing, resolved by boot order, so the node that came up *last* would silently redefine how long every other node's leases lived. Changing a retention is therefore an operator gesture, not a restart: align the config across the fleet and delete the bucket while the fleet is down, so the next boot re-creates it. That takes an external NATS server, which runs on while the fleet is down; an embedded broker doesn't.

**Every adopted bucket is read back, and a difference is named.** A retention that is not the one this node asked for is invisible in every other way — nothing about the write, the read or the caller says which horizon is actually in force — so the boot reads each bucket's live age back as it opens it and logs `bucket_retention_mismatch` naming both numbers and the remedy. That line is the only moment the two are ever in one place. `leases` reports its own instead, as `coord_kv_lease_ttl_differs`, because there the age is also the arithmetic every claim and heartbeat on the node is held to.

**Two buckets' ages are still written after they exist, and only ever raised.** That of `duties` is a *ceiling* on the TTLs it can honour rather than a preference — a bucket made by a build with a shorter one reaps a live duty lease early, and the fleet then runs that duty on two nodes at once — so a booting node raises it to the longest duty's TTL. That of `leases` is raised by a node whose broker is its own and whose file asks for a longer lease ([the lease TTL](#the-lease-ttl-bounds-seats-and-presence-only)). A booting node adopts every other bucket and every other field as it finds them. An age *above* the ceiling of `duties` is the healthy adopted state (a peer on a build with a longer one made it), so that bucket reports no mismatch.

**How many copies a bucket is kept in is the whole fleet's to say**, as for every other stream, and a [duty](seat-ownership.md#singleton-duties) brings it to that while the company works ([Settings of the whole fleet](../guides/node-settings.md#settings-of-the-whole-fleet)). A booting node adopts the count it finds, whatever its own file says. It refuses to start for one reason: its `stream.sync` is a time, so its disk may lack what was acknowledged, and it holds a stream that is kept in fewer than the three copies that make up for that.

| Bucket | Age | Sized from |
|---|---|---|
| `leases` | the lease TTL (45 s by default), or the longest it has been on a node whose broker is its own | The expiry **is** the mechanism: a renew rewrites the key and restarts the clock, so a node that stops renewing stops holding, and its seats become claimable without anything having to notice it died |
| `duties` | 3 hours, the longest duty's TTL, and never lowered | Each record carries the TTL its duty or claim asked for and is judged by that deadline against the broker's clock, so the scheduler's 30-second duty moves within 30 seconds and an abandoned move's claim frees a minute after its last heartbeat. The age only has to outlive the longest duty, and it is only ever raised, because a lowered age would have the broker reap a long duty a peer still holds. It is also what removes a record nobody writes any more: a process's taker lease, one per process start, and a run's browser control, one per launch a person took, each go three hours after its last write — a release, an end or the last renewal — so they never accumulate |
| `epochs` | none | The fencing counter: it holds the last number given out, which the next has to be above. It is a separate bucket from `leases` and `duties` for exactly this: they want opposite retentions |
| `rate` | a few multiples of the window | A closed window must age out, and must never outlive its successor |
| `counter windows` | 3 days, the longest window a count may span (a day) times the same factor | A window up to a day wide is counted here rather than in `rate`, whose seconds-long age would reap a day's count between two of its charges and hand the day back its whole allowance. `rate`'s windows stay out of it, because a seat's notifications leave a record a second, which three days of age would keep by the hundred thousand |
| `claims` | 30 minutes, the longest claim's TTL | Each record carries the TTL its claim asked for and lapses that long after its own stamp, on the bucket's clock: a webhook delivery is claimed for **5 minutes** — a third-party app's redelivery and an operator's replay, not its full retry schedule. The age only has to outlive the longest claim; a claim asking for more than the age in force is refused rather than clamped |
| `spends` | 2 hours 15 minutes 40 seconds, `coord.MaxSpendClaimTTL` | A setup flow's state lives at most **15 minutes** (`coord.SetupOnceRetention`), a trip's 10: the span of a browser round trip to the vendor and two clicks. It is claimed the moment it is presented for its life, both sides' clock error twice (each capped at ten seconds) and twice the hour any machine's clock may stand off ([Every machine's clock](../guides/deployment.md#every-machines-clock)), so a second presentation is refused for as long as any node still opens the state, even across a change of the bucket's leader. A spent marker kept two hours longer costs an unread record: a record is a ttl under a key of at most 83 bytes, about 256 bytes stored, two for each trip, so even a thousand setup links an hour keep under 1.2 MB, inside the share of the broker every coordination bucket grows in, which reserves nothing ([How the byte ceilings are sized](../guides/replication.md#how-the-byte-ceilings-are-sized)) |
| `notices` | 3 hours 22 minutes, `coord.NoticeMarkRetention` | A mark must be read by every sign-in the notice ends: a logout is finished for up to an **hour** on a node that was behind (`coord.NoticeFollowUp`), a sign-in through the issuer takes up to **22 minutes** from its start to its session (`coord.SignInUnderWay`: two flights of ten minutes and the clocks they are aged on), and the bucket's own clock may jump by twice the hour any machine's clock may stand off when its leader changes. Each notice about the same thing starts the time again. A mark that stands longer than it is needed costs an unread record: a sign-in begun since the notice goes through beside it |
| `issuer checks` | 27 hours, `coord.IssuerCheckRetention` | A check must outlive the longest a session goes on with nothing said by its issuer: the **hour** between two answers (`coord.IssuerCheckEvery`), the longest grace a company may set, a **day** (`coord.MaxIssuerGrace`), and twice the hour any machine's clock may stand off, by which the bucket's own clock may jump when its leader changes. Each answer starts the time again, so what no session needs goes by itself |
| `ledger` | 7 days | Must outlast the queue's redelivery horizon **and** the scheduler's catchup ceiling — expiring a completion a tick could still evaluate lets that fire run twice. A seat's runs that are over only have to outlast what another app tells late |
| `status` | 4 reconcile intervals (~60 s) | A node that stops reporting must **vanish** from the fleet view rather than linger as a healthy row nobody is writing |
| `node status` | 4 reconcile intervals (~60 s), the same | Each row of a node's [status record](#its-status-record) is rewritten at least every reconcile interval, four times inside the age, so a live node's never ages out and a dead node's goes with no sweep; readers stopped counting it before then, when its presence lapsed |
| `config` | none | The pointer is the fencing sequence, and a fence that restarts is not a fence |
| `budgets` | 32 days | The longest calendar window a counter has a slot for is a month — 31 days, and at most an hour of clock change — and every charge rewrites the record, so a record older than that counts nothing a current window can be refused against. The age is **not** the reset: a window's allowance comes back when the window turns over, rolled inside the charge that crosses the boundary (see [Token budgets are windows](#token-budgets-are-windows)) |
| `fires` | 7 days | Must outlast the scheduler's catchup ceiling, for a sharper reason than the ledger's: a completion that expired early makes a turn re-run, while a claim that expired early makes catchup dispatch a fire the fleet already ran. The mark is moved at least once a day, so it goes only with a fleet that ran no schedules for a week, whose claims are gone too |
| `rebases` | 30 days | The operation ledger's own retention, a day past the horizon a recorded instant is inherited within: an attempt inherits one only while it lies within that horizon of the attempt's own clock, and the age counts from the write, which is no earlier than the instant recorded — so the bucket forgets a record exactly when no attempt could still inherit it. Forgotten sooner, the next attempt would mint anew and write again what the attempt before it wrote |
| `meets` | none | A bucket's age cannot tell an **open** meet from a closed one, and its seats act on an open one however long it runs. Closing an idle meet and deleting a closed one are decisions on its record instead |
| `sandbox runs` | none | The sharpest version of the meets' case: an executor parked on a person's answer waits **days**, and its record is the only record of its parked turn, its answer and its stop. Its own pause reaper and its terminal delete are what end it: a run's record is deleted the moment the run settles, done or failed, once its box is reclaimed, and a removed seat's runs are ended when its mailbox is retired. No settled run is left for the completion poll and every seat recovery to read again. |
| `harness pending` | none | Memory a run wrote is lost with its record, and nothing says when a node able to apply it will serve. A capture leaves when it is applied: its record is **purged** at the revision that was read, so one changed since stays |
| `secrets` | none | A credential is not short-horizon state, and **an expiring secret is an outage on a timer** — one that arrives at the moment a vendor rejects a token every node believes it still has. A secret leaves when an operator unsets it |
| `integrations` | none | A status is standing state, not a recent event: it says what the last pass found, and it is true until the next one. One that expired would make a converged surface read as never-reconciled and send the loop to re-provision what is already there, and expired findings would leave a status naming a record that is gone. It is bounded by the number of surfaces a company has rather than by a horizon, two records each, and both leave when its block leaves the company document |
| `atlas sources` | none | For the integrations' reason: a source's standing is what its last complete read established, and one that expired would read as a source never read, so the collect duty would retire nothing and read everything at once |
| `atlas source refreshes` | none | The collect duty drops an ask once it is honoured or its source is gone, and an age would drop one the duty had not reached yet without telling whoever made it |
| `atlas code scans` | none | For the atlas sources' reason: a standing that expired would read as a repository never scanned, and its files would be read again for a branch that has not moved |
| `follows` | 90 days | The one aged slot whose horizon is a **last-activity** stamp rather than a window: every re-assert — a mention, a collective address, the seat posting into the thread — rewrites the record, so the bucket's age tracks the conversation, and it is the only thing that ends a follow: nothing offers a way to make a seat stop following a thread. Ninety days is where a chat thread stops being live on every backend that ships one, and the asymmetry makes it safe: a dropped follow costs at most one missed non-mention reply, which the next mention re-establishes, while keeping every follow for ever grows a record read on the hot path of every inbound message |
| `custody` | 32 days | A day past the event log's own retention: a data node that wrote a batch and crashed before learning whether it kept it asks at its next boot, so the record has to outlive every row it can be asked about — and nothing longer, since a batch older than the log's retention has no row left to settle |
| `uploads` | 30 hours | The longest hold an upload's reservation keeps: it holds bytes no record names yet until the [object collector](object-store.md) could have deleted them, a day and two collector passes past the upload's last transfer, so a record the bucket ages out is one whose hold has lapsed, and an abandoned upload's record goes with no sweep and no index of what to sweep. A seat's save ledger counts each save for as long, plus the life of the save's take and twice the clock skew (about 28 h 50 min), so a ledger the bucket ages out holds only lapsed entries and a removed seat's goes on its own |
| `deliveries` | 8 days, `coord.DeliveryRetention` | The longest window a vendor redelivers in, the week a module may say, and a day's margin: a record the bucket ages out names a delivery no vendor can send again. A redelivery the edge answers as a duplicate rewrites its record, since the vendor logs it as a fresh entry with its own window. The edge's serving record is rewritten every minute by a serving node, so it ages out only after eight days in which none served |
| `mailboxes` | none | A record's age cannot tell a seat that is still in the company from one that left, so an age would forget a mailbox that still exists and leave it retaining mail for a seat nobody runs. It is bounded by the seats a company has ever had, and a record leaves when the [maintenance duty](seat-ownership.md#singleton-duties) retires its mailbox |
| `chat reads` | none | A read cursor has no expiry that means anything: a person who has not opened a room in months has still read it as far as they did, and an expired cursor would mark a room they had finished as unread. It is bounded by the human seats a company has, and a record leaves when the [maintenance duty](seat-ownership.md#the-removed-seat) forgets one whose seat has been gone from the company for 24 hours |
| `objects` | none | The collector's and the trash reaper's reports are replaced by every pass, so they need no age, and a report that expired would send the next holder of the duty into a pass at once rather than when its last holder said |
| `positions` | none | The sharpest case in the table. A node's position is what the trim reads to decide what every other node may delete, so a key that expired would read as a node that has applied **nothing** — which either pins the trim for ever or, read the other way round, lets it delete records that node still needs. A node stops being counted by an operator's audited eviction, never by a clock — and its row stays even then, for the life of the deployment, because a readmission is judged by the position it holds. What bounds it is the node ids the deployment has ever configured: one row per id, replaced by that node's own heartbeat, so a machine rebuilt under its old id writes over its old row. The MCP listings beside them are removed by a decision too: the node's own when it shuts down, or the maintenance sweep's once the node's presence has gone or moved to a new epoch |

Putting two of those in one bucket gives one of them the other's retention, and **every such mistake is silent** — a delivery claim that expired in a second, a fleet view showing a node that died last week.

This is also why the retention sweep in the [maintenance duty](seat-ownership.md#singleton-duties) has no jobs for the aged buckets: the broker expires those records, so there is nothing left for a sweep to delete, and a job that swept an empty table every tick would only report that it had. Every **ageless** bucket is the exception, for the reason its row gives — nothing expires them, so removal is a decision somebody takes, and each names a different somebody. `meets` are closed and deleted on their own record's decision ([Ending a meet](meets.md#ending-a-meet)); `mailboxes` and `chat reads` are the maintenance duty's own decision — retiring a removed seat's inbox, and forgetting the read state of a human seat the company no longer has; `integrations` is the reconcile loop's, which forgets a surface whose block has left the company document on the tick that notices; `secrets` wait for an operator's unset; a `harness pending` capture is purged by the node that applies it; the `objects` backend record is removed only by an operator moving the company to another store — in place, or by leaving it out of a [restore into a new bucket](../guides/backup.md#restoring-into-a-new-bucket) — and the collector's report beside it is replaced by each pass; a node's own `positions` row is never removed at all — an audited eviction stops the trim counting it, and the row is kept because a readmission is judged by it, so those rows are bounded by the node ids ever configured; a log's published trim floor is never removed either, one row per registered domain that each trim tick replaces; and `sandbox runs` end at their own pause reaper or a terminal delete.

### Removal markers are swept

Removing a record does not remove it from the bucket's stream: a delete or a purge appends a **marker** that says the key was removed, and on these buckets — one revision per key — the marker replaces the value. An aged bucket takes its markers with everything else. An ageless one keeps each for the life of the deployment, and every [listing](#the-three-valued-answer) is named each one and delivered it, so without a sweep a listing's cost would grow with every record the company had ever removed.

So the [maintenance duty](seat-ownership.md#singleton-duties) sweeps them, as the job `coordination_markers`: on one node for the whole fleet, every 15-minute maintenance tick, from **every shared-state bucket with no age** — `config`, `meets`, `sandbox runs`, `harness pending`, `secrets`, `integrations`, `atlas sources`, `atlas source refreshes`, `atlas code scans`, `mailboxes`, `chat reads`, `objects` and `positions`. That set is derived from the retention each bucket is opened with rather than listed, so a new ageless bucket is covered without anybody remembering to add it, and one that never removes a record costs a pass that finds nothing. `epochs` is the one ageless bucket outside it, and needs nothing: a fencing counter is never removed, so it holds no marker. The sweep removes the markers written more than **three hours** (`coord.MarkerRetention`) before the tick, and a bucket it could not sweep is retried on the next tick without stopping the others.

Three hours is not what keeps an answer right. A listing answers the same for a key whose marker is there and for one with nothing at all, and a create over a removed key asks the leader what the key holds before it writes — a live value is the key existing, a marker is the revision to write over, and nothing at all is a key never written. The contract suite sweeps every marker, however new, and holds each record family to the answers it gave before. The horizon decides how long a removal stays visible in the bucket against what that costs: a listing is delivered each marker, so it pays for the removals of the last three hours and a quarter — the horizon plus one tick — where without the sweep it paid for every removal the deployment had ever made; and three hours is the longest claim any operation on these records can hold (`coord.MaxDutyTTL`), so nothing that read a record before it was removed can still be acting on that read when its marker goes. A watch rests on it too: its consumer begins where its listing did, and still finds the marker of whatever was removed meanwhile.

The sweep removes only what it saw. It purges each key **through the marker's own revision**, and the broker applies that bound, so a record created again after the sweep's pass saw the marker has a later revision and is untouched. The client library's own sweep (`PurgeDeletes`) purges a key outright, and would take that new record with the marker.


The same sweep removes a part kept beside an executor's record — its bridged tool log, [what its job came to](code-sandbox.md#durability-completion-and-observability), or the sealed secrets its box was handed — whose run has no record, written before the cutoff: the one value a removal can leave behind, when the node removing a run stops between the record's removal and its parts'. It is found in the same pass of the runs' bucket the marker sweep makes, which already names every record and every part, so a sweep walks the bucket once: a part whose record that pass holds no value for is a candidate, its record is then read from the leader, and the part is removed only as the pass found it, so a run written again under its turn keeps its parts. The removal that ends a run leaves a part alone where a record stands beside it again by then: that is the turn's next run, whose launch opens the log to its own job and writes its own job's handed secrets.

The pass's consumer delivers each key's headers only, never its value, so a sweep moves no run log.

### Superseded bodies are swept

The job `activation_bodies`, on the same duty and tick, removes from `config` an activation's body (`body.<sha256>`) that the pointer no longer names and that was written more than **an hour** (`coord.BodyRetention`) before the tick. It walks `config` itself, each key's metadata and never its value, so it moves no body. The pointer is read after the walk, and a flip lands within half an hour of its body's write beginning or not at all: twice the longest a body at its bound takes to write across a link at the slowest pace, the other half left for clock skew. So a body a flip in flight will name is either younger than the cutoff or written again after the walk, and the purge through the revision the walk saw leaves it. Each activation leaves its predecessor's body for up to an hour and a quarter, so a company at its bound activating N times an hour keeps up to about 1.25 × N × 6.29 MB more in `config`, on each replica.

## The lease TTL bounds seats and presence only

A seat lease and a duty lease want opposite TTLs. A seat is renewed on a heartbeat, so its TTL is a few heartbeats and a dead node's seats move within a minute; a node's presence is renewed on the same heartbeat. A [duty](seat-ownership.md#singleton-duties) is claimed once per **tick** of the work it guards, and a tick runs from ten seconds (the scheduler) to an hour (the chat prune), so a duty's TTL has to outlive several of its own ticks: the scheduler's is 30 seconds, the integration reconcile's four and a half minutes, the retention sweep's 45 minutes and the chat prune's three hours. [Worklet's](../guides/worklet.md) claims are the same kind of lease: a cross-project move or a merge holds a claim for as long as its walk runs, renewed every 15 seconds and lapsing a minute after its last renewal.

A bucket's age is the longest TTL it can keep, so one bucket cannot serve both: in `leases`, every duty longer than the seat lease TTL would be refused, and at the shipped 45 seconds every cross-project move and every merge too.

So `leases` holds seats and presence and nothing else, `duties` holds every other lease (every `worker:` lease and every class a caller claims under, the tracker's `move:` and `merge:` included, each engine process's `taker:` and `assistant_runner:` leases, each run's `browser_control:` lease and each upload's `upload_finalize:` and `upload_window:` leases), and the rules are these:

- **Any lease other than a seat's or a presence lease may ask for any TTL up to three hours** (`coord.MaxDutyTTL`), on every backend, whatever the seat lease TTL is. One that asks for more is refused with an error naming the ceiling, on the in-memory backend as well, so a duty or a claim too long for a fleet fails in a single-node test rather than only in production.
- **The ceiling is the longest duty's TTL**, and an engine test holds the two equal, so neither can move without the other. Every other lease it bounds is far shorter.
- **Changing `coordination.lease_ttl_seconds` changes seats, presence, each engine process's taker and Ask Crewlet runner leases and a keyed publish's `upload_finalize:` lease, and nothing else.** A duty's TTL comes from its own cadence and a tracker claim's from its own work, so shortening the lease TTL for faster failover refuses neither, and lengthening it permits neither anything longer. A process's taker lease asks for the seat lease TTL in force as its own, renewed four times a TTL, so a stopped process's executor sessions are settled as fast as its seats move ([Code Sandbox](code-sandbox.md#each-launchs-session-kept)), and its runner lease likewise, so a turn of a stopped process reads gone as fast. That is the engine's choice, which the store holds as any caller's class: to the duty bucket's three hours, which the engine asks for instead of a longer seat lease TTL. Beyond the leases it moves one thing: an executor box's tool call waits up to two of its lifetimes for a node that can answer it, which also counts toward how long the box's harness waits for the call ([Code Sandbox](code-sandbox.md#the-tool-bridge--a-seats-own-tools-from-inside-a-box)).
- **And it cannot be shortened below 15 seconds.** The seat lease TTL is also the threshold at which a node's [watchdog](seat-ownership.md#the-wedged-node-and-why-it-leaves) ends it, so a value of a few seconds let a busy but healthy node end itself — the longest a started engine went without a beat under heavy load was measured at 5.1 s, during a boot step the heartbeat no longer sits out, and 2.0 s between beats. At 15 seconds the heartbeat is 5 seconds, a renew has its full second to land in, a lease rides out a 7-second coordination outage in its worst phase (a coordination bucket's leader election takes 4 to 9), and a dead node's seats move in about 20 seconds. Tier A refuses a value set above 0 and below that, naming the field; 0 still takes the shipped 45.
- **Neither holds a newer build back.** The [mixed-version gate](seat-ownership.md#mixed-version-fleets) counts presence and seat leases only, so it never reads this bucket. A duty is claimed ungated and can outlive a crashed holder by up to three hours. Counted, it would keep a fleet from placing seats for that long after the last older node died mid-upgrade.
- **On a fleet the lease TTL is settled at the first start**, when the bucket is made. To change it on an external NATS server, stop every node, delete the bucket (`nats kv del crewlet_leases`), give every node's file the same value, and start them. An embedded broker is down with its nodes, so there this can't be done: set it before the first start.
- **A node whose broker is its own takes the value in its file at each start**, and a node that joins it as a leaf takes that one at its own. Its broker is its own where it is embedded and `stream.cluster.name` is empty. A longer TTL raises the bucket's age. A shorter one leaves the age, on which a lease taken before may still count, and is written on the bucket (`crewlet.lease_ttl`): from then on each lease ends at the deadline its own record carries.

---

## Token budgets are windows

A token budget is a set of ceilings per **calendar window** — the day, the ISO week from Monday and the calendar month, cut on the [company's clock](../getting-started/configuration.md#the-companys-clock) — and the `budgets` slot counts spend per window ([ADR-0019](https://github.com/crewlet/crewlet/blob/main/adr/0019-a-token-budget-is-a-periodic-window.md)). Each scope (the company, each agent seat, each person the company caps, and the [checks of agents' email](email.md#who-goes-first) with the part of them that outsiders may use, and the one for new writers) has **one record** with a slot per period: the label of the window counted (`2026-09-23`, `2026-W39`, `2026-09`), what has been spent in it, and when the gate last turned a call away in it.

- **A charge is admitted only while every capped window of both scopes has room**, in one compare-and-swap per scope, company first, then seat. Every window is counted, capped or not, so a month ceiling added later finds the month's spend already there.
- **A refused charge is counted too.** A round is charged once its reply arrives (that is when its size is known), so the vendor has already billed it: a refusal stops the round's tool calls and later rounds, not the spend. The round goes on the seat's counter and the company's, whichever refused, and the refusing window reads **past its ceiling**. Dropping it would understate spend (at 98 of 100, a refused 3-token round then an admitted 1-token round). Every later charge is refused until the window turns over or its ceiling is raised.
- **A refusal made without a charge is recorded too.** Once an answer shows a window with no room for a single token, every later charge in it is certain to be refused, so the engine turns work away before its first call: a turn's meter stops the turn's next call (a round, a worker, an executor launch), the [budget park](agent-runtime.md#the-budget-park) defers a seat's delivery, and the Advisor declines its pass. Each records the refusal itself (`coord.Budgets.Refuse`): one compare-and-swap on the scope a charge would be refused by (company before seat), stamping every capped window with no room left for a single token, judged against the counter as it stands, never the caller's memory, so a turned-over window, or one the caller's ceilings leave room in, is not stamped. It counts and writes nothing where it would stamp nothing. A park, a refused question and a declined pass are one refusal each; a turn's meter records once per window for each part of the turn, and a turn resumed from its executor records again in a window still full.
- **Nothing a charge counted is taken back.** A seat write that *fails* after the company's landed leaves the round on the company, and the charge answers an error naming the seat's missing share (`coord_kv_budget_spend_uncounted` in the node's log), so the round stops as an outage. A caller that merely hangs up between the writes leaves no partial: once the company's write lands, the seat's is finished on a context that outlives the caller's. The partial's cost is the seat's own counter being short that one round until the window turns over, so its ceiling can trip a round late; the company, which every seat is judged against, stays exact. A **post-charge** (spend recorded after the fact with no verdict: a collected launch, an auxiliary call) leaves the same partial the same way, and the one caller that offers such spend again (a collected launch whose resume failed) records the seat's share alone the second time, so the company is not counted twice. A post-charge names the windows it was spent in and counts in those alone: one recorded after its day turned over lands in the week and month it shares with today, and in no day at all on the counter, so yesterday's spend never costs today's admission (the [usage history](../guides/budgets-and-spend.md) still counts it in its day). A judged round on a node whose clock trails across a boundary still counts on the next window, failing closed.
- **The roll is the reset.** A slot labelled with an earlier window is moved onto the current one, spend and refusal cleared, inside the write that counts the charge. Nothing is scheduled; the allowance returns on whichever node charges the scope next, and nodes racing to roll one slot write the same label. There is no reset command or route; room before a window turns over comes from raising its ceiling.
- **A slot never rolls back.** A node that cuts the earlier window after a peer has rolled the slot finds it already on the next window and counts there. A **read** behind such a slot answers the same way (the later window, its spend and refusal), so every read (a turn's headroom, the learning gate, `GET /budgets`, the live meter) sees what the next charge is judged against. That lasts up to two measuring errors of the [fleet's time](../guides/deployment.md#signed-on-one-node-judged-on-another), and up to a day after the company's `timezone` moves west.
- **The calendar is the caller's, on the fleet's time.** Every charge and read carries the windows it is about; the store holds labels and never reads a clock. The caller cuts them at the latest edge of its reading of the fleet's time, held to 10 s of measuring error (`coord.CutAt`), so a window rolls at most 20 s early and never late, whatever the node's own clock reads. A hold on a window waits for its end at the earliest edge (`coord.WindowEnd`), never early and at most 20 s late, so every node has rolled before a hold lifts. A turn charges each round in the windows current at charge time; an executor's launch is counted in the windows it is collected in.
- **A node's writes to one counter are one write.** The company's record is the busiest key in the fleet, and a compare-and-swap per charge made every in-flight round a contender, exhausting the attempts and failing closed as an outage on a healthy store (32 concurrent charges through a node without `data` lost all sixteen attempts). Each node **coalesces** the charges, refusals and post-charges in flight on one scope: one write is decided at a time, and everything queued behind it is the next, read once and decided **in arrival order**, each against what the ones before left, exactly as if alone in a serial order, so a ceiling admits what it holds and nothing more. A charge whose caller hangs up while waiting is withdrawn, counted nowhere; one whose batch has formed lands with it, and its caller is told what it did. So a counter's contenders are the **nodes** charging it, and every compare-and-swap loop on the fleet's records (counters, cooldowns, channels, claims, custody and object-store records, follows) is bounded by that head count: 256 attempts, twice the 128 nodes a key is bounded for (the rate valve by its own limit and one more where larger). The wait between attempts doubles up to 256 round trips of the bucket as this node measures it, smoothed over every attempt so no single slow one sets it, so a leaf or external cluster spreads its writers by its own latency; a caller that hangs up during the wait is withdrawn. Exhausting the attempts is an outage (`coord.ErrUnavailable`), never a refusal. Measured with every node a leaf and 64 charges in a closed loop on each, no batch took more than ten attempts up to 128 nodes; the slowest charges' p99 was about 2 s at sixteen nodes and 7 to 11 s at 128.

## What a node says about itself

Every node's presence lease is renewed on its heartbeat, and each renewal carries the node's **status** beside its roles and labels: turns in flight, whether it is draining, its config posture (absent for a beat on which it could not read the control plane, rather than the `serve` its readiness probe assumes then), when it started, the build it runs, how far its replicated state has come up, whether it serves admin, and which alarms are firing on it. Each is a few bytes, and the alarm marks are bounded by the alarm table, because the presence is rewritten every beat and is what placement and liveness read. What grows with configuration (MCP servers, models, runners, what the node runs on) is on its [status record](#its-status-record) instead:

- **`admin`** — the node's own [`api.auth.admin`](identity-and-access.md#access-admin-and-one-permission-per-app): `serve` or `refuse`. It is applied per node and per request and nothing is written when it changes, so a fleet mid-rollout legally disagrees; this row says which node does what. `GET /query/fleet` shows it per node. Absent on a node that serves no API (not saying, not refusing).

- **`alarms`**: every [alarm](../reference/alarms.md) the node's own table has firing as of the beat, but for those about one model, tool server or other node, which its [status record](#its-status-record) names: one mark per kind, however many logs a kind stands on, carrying the kind, when the node raised it (its own clock, to the second; for a kind on several logs, the oldest; for an alarm raised again within 30 minutes of clearing, its first raise) and whether it has settled (stood for ten minutes, or halts work, as the node itself judges), longest-standing first. Beside them, `alarms_lapsed` names each kind that has cleared and may still account for something: for 30 minutes whether it had settled, since one raised again in that time is the same run, and for 65 minutes that it stood at all, since [an error it explains](../guides/advisor.md#what-it-lists) counts for an hour. Only this rides the heartbeat, never the measurement, which is the node's own `alarm_raised` line. An alarm is evaluated by the node it describes, and its gauge, log line and health envelope tell only somebody already looking at that node; this is where every node's current set is read at once, so a clear nobody heard about is read off it. `GET /query/fleet` shows it per node, the one that answers off its own table, so a heartbeat that no longer lands hides none of that node's alarms. A node that evaluated its table and found nothing publishes an empty list; a node before its first evaluation publishes no `alarms`, meaning not saying, never nothing firing. A node without `data` evaluates the alarms it measures of itself ([the reference](../reference/alarms.md#how-an-alarm-reaches-you) lists them) and publishes them here like any node.

Freshness is the heartbeat interval, like every other fleet-view column. A node whose status hook does not answer within its share of the beat publishes no status for that beat, and a reader treats it as "did not say", never zero; the hook itself reports whether it answered. A key in the status this build does not know is ignored, so a successor can publish additions and this build still reads the rest.

**Beside the status, never in it**, a node with the `gitlet` role carries `git_background_bytes` on every renewal: the memory its [git cache](gitlet.md#the-cache-on-a-gitlet-node) gives its background work (its maintenance budget: the node's memory less what its serving keeps, which every whole-repository step of the cache is admitted against, re-read each maintenance pass, so a container resized in place says its new figure within a pass and a beat). Gitlet nodes weigh each other by it to choose a repository's **maintainer**, the one Gitlet node that does its background work for the whole fleet: the first node of the repository's git order (the order its [home](gitlet.md#the-home-gitlet-node) heads) whose budget holds the work, else the home. On a fleet of alike nodes the maintainer is the home; with one large Gitlet node, the repositories only it can hold are maintained there. Each such question reads one listing of the presence leases (Gitlet nodes and every figure together), so no node is ordered by one listing and weighed by the next, and a node absent from that listing is no candidate, the asking node included: one that has given its presence back to drain is nobody's maintainer from the first listing that omits it. The figure rides outside the status because a status whose hook overran is dropped for that beat, and a placement input dropped with it would leave the node saying nothing about what it can hold. Read from memory, it cannot overrun, so it is written every beat, zero included (a node with nothing to give: Gitlet not built on it yet, or transfers that keep all its memory). A Gitlet node whose row carries no figure (a build that writes none) is not saying, never nothing to give: where it ranks behind the home it is passed over (a runner-up usually holds no copy, so work placed there would start with a cold sync of the whole history only to be refused at its admission), and it keeps the repositories it is home to. A node without the `gitlet` role writes no figure. Not on `GET /query/fleet`.

**So is what [placement](seat-ownership.md#placement) reads of a node**, for the same reason: how many seat leases it holds (`seats_held`), the processors and memory it has for its agents' runs (`seats_room`), that it takes no seat now (`seats_closed`), is starting some (`seats_starting`), has started none since it failed one (`seats_failing`) or has stepped out of placement (`seats_withdrawn`), the seats it failed to start with how often in a row (`seats_failed`, at most eight; 0 once that no longer counts), and what its machine is without of what the company's agents [need of a node](../guides/fleet.md#what-an-agent-needs-of-its-node) (`seats_lack`, at most 2 KiB as stored, what keeps an agent away first). The count is on every row; the others only where there is something to say.

### The presence's bound

A renewal waits on the presence crossing the node's link, so the coordination store refuses a claim whose meta is past **12 KiB**, on every backend and before anything is sent. The figure is derived: the presence at its worst under the declared limits (every role, [16 labels](configuration.md#nodelabels) of a 63-byte key and 64-byte value, counts at the largest integer, the most [failed seats](seat-ownership.md#placement) a row lists, the most it says of what the machine is without, the build cut to 64 bytes, one mark for each [alarm](../reference/alarms.md) kind about the node, each settled) is about 12,140 bytes, rounded up to the next kibibyte. The record envelope (resource, owner, epoch, TTL, hint) adds about 420 bytes, so a presence record is at most about 12.5 KB, about a third of a second at the slowest pace the engine allows a link. A test builds that worst case through the node's own assembler, so a new alarm kind or status field moves the bound on purpose.

No legal configuration reaches it; `node.labels` is held to its limits when the file is read. If a node's status would push its presence past the bound, the node publishes its presence **without the status** for that beat, as when its status hook does not answer (it stays counted and keeps its seats), and logs `node_presence_status_dropped` at `ERROR` with the size and the bound. A presence past the bound even without status, which only labels outside the Tier A limits could cause, is refused by the store, and the node logs `node_presence_refused_too_large` at `ERROR` on every renewal until fixed.

### Its status record

What a node says of its MCP servers, models, runners, what it runs on, its seats' runs waiting for an operator and those it can't close, the waiting harness memory it can open, which of the fleet's keys it has, its clock where an app refuses it, its backup schedule, what its machine is doing, what the boxes on Kubernetes it counts use, what it logged at error, which models, tool servers and other nodes it finds something wrong with, its part in agents' email and how far it is with where the company's files are is a record of its own in the `node status` bucket, filed as rows, each a key naming the node so a node can describe only itself: its own row, `node_status.<node>` (its epoch, instant, `runners`, `infra`, `resumes_blocked`, `harness_reads` and `backups`), one `mcp_status.<node>.<server>` per MCP server, one `model_status.<node>.<entry>` per model entry, `growth_status.<node>`, `machine_status.<node>`, `box_pods_status.<node>`, `error_status.<node>`, `alarm_status.<node>`, `mail_status.<node>`, `files_status.<node>`, while an app refuses its clock `clock_status.<node>`, and while it can't close a run `ending_status.<node>`. Each row is at most 16 KiB, read in the read term ([What one key holds](#what-one-key-holds)), every text held to its bound as stored; a reader lists the own rows and only the classes it needs:

- **`mcp`** — one row per configured [MCP server](../guides/tools-and-mcp.md) (not per child; a per-role template has a child per seat): whether it is shared, how many instances are serving and how many not, how many tools one serves, one failure's reason (clipped to 512 bytes, with the seat it belonged to), and the server's `tool_annotations` keys no instance lists a tool for, each whole, as many as the row holds and counted past it. No rows means the node started none. Counts are the servers' state **as of the record**, not what their starts concluded: a child that died after starting counts as failed, with what took it down, until the engine has [brought it back](../guides/tools-and-mcp.md#a-server-that-dies-or-will-not-start), and a shared server whose start failed counts as started once a retry succeeds. What each server's instances *list* is a separate record (tens of kilobytes), written when it changes ([What every server lists](../guides/tools-and-mcp.md#what-every-server-lists)).
- **`models`** — one row per model entry of the node's active revision: how it signs in and whether that resolves here, the window it [sits out](llm-backends.md) on this node with how long it had left, its last answer and last failure, the limit windows its own calls and plan reads last reported (never one it heard from a peer, which would come back to that peer restated), the seats this node holds parked on it (the eight longest-waiting, and how many, and how long the first had waited), its harness login on this node's disk, and the [fleet](llm-backends.md) work in flight on it and the homes it holds, each list as many as the row holds beside the rest and counted past it. Each node's own: its process meets a vendor's limit and its memory keeps the window, so a peer about to retry reads it here. Every instant the row reports travels with a span the writer measured as it built the row: what a window had left, how long a seat had waited, and how long ago the last answer, the last failure, each limit reading, each home and each piece of work in flight were, with what that reading's window had left. A reader judges those spans from the row's stamp on the bucket's clock, so an age reads short and a time left long by at most the write, never the other way, and the writer's instants are shown only ([ADR-0210](../../adr/0210-every-instant-a-store-stamps-is-judged-on-its-own-buckets-clock.md)).
- **`runners`** — whether each [executor cell](code-sandbox.md#whether-a-cell-is-ready) can start a box on this node, as its probe last found it.
- **`infra`** — what the node runs on, read from its file: the host its peers reach it at, an external broker's servers and the embedded cluster's name; and where it puts the company's files. Hosts and names only; the [atlas](atlas.md) draws the fleet from it.
- **`machine`** — what [the machine under the node](../guides/fleet.md#what-each-machine-is-doing) has, what of it is in use and what of that is Crewlet's own, as the node measured it in the last 15 seconds: at most 16 volumes, and of the boxes in use the 16 that hold the most memory, beside the count and the use of them all. A row of its own, since it moves with every reading and the node's own row hardly ever does. Absent until the node has measured once.
- **`box_pods`** — what the company's [boxes on Kubernetes](code-sandbox.md#counting-what-the-boxes-use) use together and how much of their namespace's quota is taken, said by the one node that counts them, as its last pass read it. Absent from every other node, and from that one once a pass reads none. While the duty moves two may say it, and a reader takes the later by the API server's clock, which stamps both. A row of its own, since the counting node's machine row is near the bound.
- **`errors`** — what the node logged at error in the last hour, by the error's fixed name: how often, since when, whether it keeps coming back, and the newest line's own words (clipped to 512 bytes). At most 16 names, those that keep coming back first. A name an alarm, an integration's finding or a failed turn already speaks for is left out. The [Advisor](../guides/advisor.md) reads what keeps coming back, over every live node. A row of its own, since it moves with every line. Absent where the node logged none.
- **`alarms`** — the [alarms](../reference/alarms.md) about the company's models, tool servers and nodes, as the node's own table judges them: each by kind and by the name of what it is about, with its run's first raise, whether it stands and whether it has settled. One that had settled stays for the 30 minutes after it clears in which it could come back. At most 64, those that stand first, with how many more stand. Every data node judges them all, a moment apart, so a reader merges what the live nodes say: one alarm, up where any of them says so, since the earliest, and the same whichever node is asked. A row of its own, since the node's own row has no room for it at its widest. Empty where nothing is wrong, and absent from a node that has judged none: one without `data`, or before its first evaluation.
- **`mail`** — the node's part in [agents' email](email.md#whether-there-is-email): what its Crewlet can do with the work an email starts (`carries`, 0 being nothing), how its door stands and since when, whether it works on what was taken and whether what agents write leaves from it, its public address, and what each of its tests found and when, at most 16 of them, each with its words (clipped to 600 bytes). Every node writes it, also in a company without email, so a record without one is a Crewlet that knows nothing of email, which keeps every mail server's door shut. A row of its own, since the node's own row has no room for the tests.
- **`files`** — how far the node is with [the record of where the company's files are](object-store.md#one-store-per-fleet): the version it goes by, each store that this names and the node can't use, with the reason (clipped to 512 bytes), how many files are on their way from it into a store that new ones no longer go into, and until when a client may still put one there by itself. A store that files are to go into next is one the node can't use, however well it opens, where the node's memory has no room for that store's buffers beside those it holds, or where its own backups go to the same place. Every node writes it, also while nothing is moved, so a record without one is a Crewlet that knows nothing of it.
- **`keys`** — which of [the fleet's own keys](secret-store.md#the-files-keys-and-the-fleets-own) the node has, by their names (never the key): the newest, those that nothing in its file opens, of the one in use and the next one, and by which it goes, as the number of that use and the store it was made in. [The next one comes into use](secret-store.md#renewing-the-fleets-own-keys) once every node that runs has said that it has it, and everybody is signed out once each says that it goes by it, so a node writes this as soon as it has read a change of them. Every node writes it, so one whose record has none is waited for.
- **`resumes_blocked`** — the runs of seats this node holds whose executor's job finished and whose last resume here failed on a condition only an operator clears: how many, and the longest waiting, by its seat, the condition's kind and since when (never how long, which moves every pass). Absent where none waits. Only the holding node knows, and it may be a satellite, which evaluates only the alarms it measures of itself, so every data node raises [`executor_resume_blocked`](../reference/alarms.md) from the live records, a live node whose record is not counted keeping its last word while its presence stands at the same epoch.
- **`endings`** — the runs of seats this node holds that are over and that it has failed to close at every try for ten minutes: how many, which (by their turns, at most 384, one of every seat first, the ones a seat's inbox waits for apart from the others), and the one failing longest, by its seat, since when, and why its last try failed (clipped to 512 bytes). 384 covers the seats of a node at some 330 agents, since a store that doesn't answer keeps the endings of them all. Absent where there is none. A try that ends in a wait, as for a silent host or for a box that another node keeps, is no failed one; one whose question a store or a log doesn't answer is. What a try takes beyond a minute, as for a session being saved or a call, isn't counted. Every data node raises [`executor_ending_waits`](../reference/alarms.md) from it, as it does `executor_resume_blocked`, and every node [says it on the seat](agent-runtime.md#agent-states), on the record as it is now. A node that takes the seat starts a count of its own. A row of its own, since the node's own row has no room for it.
- **`clock`** — the node's clock where the app of an [installed module's](../guides/tools-and-mcp.md) connection refuses what the node signs with its time while the two stand more than a minute apart: the connection that began to refuse first, how far ahead of the app's the node's clock is, to the minute and below zero where it is behind, and since when. Absent where none refuses, where nothing has been refused for a day, and where another app's clock agreed with the node's within the hour: it is then the refusing app's that is wrong. Each node signs by its own clock, so only it can say; the Advisor's [notices](../guides/advisor.md#platform-notices) read it. A row of its own, since the node's own row is near its bound.
- **`harness_reads`** — which [harness memory that waits](code-sandbox.md#harness-memory-that-waits-for-a-node) the node can open: the id of each of [the fleet's own keys](secret-store.md#the-files-keys-and-the-fleets-own) that it opens (never the key) and the newest record version its build reads. A ring whose ids take more than 4 KiB is not said at all, since a key left out would read as one the node lacks, and a node that says nothing counts as one that may open anything.
- **`backups`** — where the node's [own backups](../guides/backup.md#every-data-node-backs-itself-up) stand: where they go, how often, how many are kept and their size, when the newest was taken and the next is due, why one that was due was not taken, never the error's words, and how its test restores stand: when one last passed, which the last found no restore would take, how many in a row, and whether the node calls its backups unproven, which it judges itself since the instants are its own clock's. And, where it copies them to a bucket, how those stand: where, how many are there, the newest, the one on its way, since when one has waited, the bucket's words for why, and whether the node calls it overdue. Absent where the node takes none by itself.

**Why it is not on the presence.** These rows grow with the company (a row per server and per model, a probe's finding, an infra summary of up to twenty-two texts) and nothing that keeps a node counted or its seats held reads them. So the record is written on a loop of its own, never on the beat: a node with a slow data path writes its record late and renews its presence on time.

**Written when it moves.** As its presence is claimed at a new epoch, and every renew period after, the node builds the record from memory and writes each row that differs from what it last wrote there, leaving out each model's last answer (it moves every call), its window's time left and wait (they move every pass, and a row stands with the spans and stamp of one write) and when a mail server asked each of its tests (every minute), its own row last; a sit-out, failure or server going down reaches every reader within a renew period. Written at once are the work in flight on a model entry, the node's first reading of its machine, what the boxes on Kubernetes use as the node begins or ends counting them, and how its door for [email](email.md#a-servers-tests) stands as that moves. Whatever moved, each row is rewritten at least every reconcile interval (15 s), which carries the last answer at that freshness and keeps every row four writes inside its bucket's age. The row of a server or entry no longer configured, or of growth signals gone, is removed on the next pass, a row whose write's answer was lost included. A row's write never lands over a row a later process under the same node id wrote at a later epoch, so an earlier process's last writes cannot hide a restarted node's rows.

**Joined to the presence by its epoch.** Every row carries the presence epoch the node held when it wrote it. A reader counts a node's other rows only at the epoch of its own row, so a row an earlier incarnation left, or one whose own row is gone, is never read. A listing reads the own rows and the classes it needs in one pass, and counts a node whole or not at all: one whose own row is gone (it stopped), or any of whose rows is already at a later epoch than its own (it was claimed anew), is not counted on that read. A reader counts the record only while that node holds its presence **at that epoch** (as [MCP listings](../guides/tools-and-mcp.md#what-every-server-lists) do). A node that died stops counting when its presence lapses, before its record ages out; a node that restarted, or lapsed and re-claimed, is "not saying" until it writes, which it does as the presence is claimed. A node that stops cleanly removes every row of its record, its own first, once it has given its seats back, on what is left of the stop's [one allowance](agent-runtime.md#graceful-shutdown), and only up to the epoch it wrote at, so a later process under the same node id, started before this one finished stopping, keeps its record. A live node with no record counted is "did not say", never zero: the Models page and the Servers tab draw it as a column of its own, and the alarms judged from the records (a model's sit-out or refusal, an MCP server's outage, a run waiting for the operator) keep the record they last counted while its presence stands at that epoch, so a condition only that node holds neither clears nor re-raises when its record ages out; the node judging them reads its own rows from memory wherever no record of its own counts. A key this build does not know is ignored, as in the status.

## Who is in the fleet, asked per request

A question asked on every request — which data nodes a tool call may go to, which node commits a repository's pushes, which nodes divide a search — is answered from each node's **view** of the presence leases rather than from a listing per call. The view lists the presence leases once a heartbeat (15 s at the default 45 s lease) and trusts a listing for one lease TTL, past which it answers *unknown* rather than an old roster.

Between listings it **watches** them. Every claim, renewal and release reaches it as it lands, and one that disagrees with its last listing — a node it does not name, a node back under a new tenure, a release of a node it names — lists the presence leases again at once, at most once a second. So a node that joins, or leaves cleanly, is in or out of every node's routing within about a second, and a fleet started all at once agrees on its members within about a second of the last node's claim. A renewal agrees with the listing and lists nothing, so the watch costs each node one small message per node per heartbeat.

The listing stays the answer. A node that stops without releasing its presence leaves no write behind, so it leaves every roster at the first listing past its lease's TTL, as it always did. A watch that ends is begun again — after a second, doubling to the heartbeat — and lists as it resumes, for whatever it did not hear; while it is down the roster is the listed one. The node logs `coord_view_watch_failed` when its watch stops hearing and `coord_view_watch_resumed` when it hears again.

## A person's control of an agent's browser

A person's control of the browser an agent's executor runs is a lease in `duties`, one per launch of the executor (`browser_control:<launch>`), so it is everything a lease is: one owner at a time, a fencing epoch, and a compare-and-set at every write. Its owner is the person, the browser session they act through and the take, an id their client mints for each take, so two tabs of one session are two owners; its holder is how everybody watching sees them: the handle of the human seat they act as, the name the audit and a browser's [watchers](code-sandbox.md#watching-a-seats-browser) list them by. The record keeps no display name, which would go stale when a person renames themselves. Both ride the lease's record beside the launch, its turn and its seat.

It lasts 30 seconds from each take or renewal, judged on the store's clock and on no node's, as every lease is ([The three-valued answer](#the-three-valued-answer)): the node that takes it and the node holding the seat, which follows it, may stand hours apart. An end writes why it ended — released, handed back, idle, the job ended, revoked — while a lapse writes nothing and is read from the store's clock, ended at its deadline. Every later take carries the four newest ends of the launch forward on the record, and apart from them the twelve newest spent takes (below), within the [10 KiB a lease's meta may carry](#the-presences-bound) with a quarter spare, so how a tenure ended stays readable through four later ones and goes as [Retention is a bucket's age](#retention-is-a-buckets-age) says. Its tokens come from one counter for the class ([What the fleet shares](#what-the-fleet-shares)).

A take's tenure is marked answered, in a write that holds it 30 seconds as a renewal does, before the person is answered `202`, and every later write of it keeps the mark. An ask of the take that failed once the store may hold it lets the tenure go by a withdrawal, which ends only an unmarked tenure: the mark and the withdrawal are each a compare-and-set on the record, so whichever lands first refuses the other, and no ask's cleanup, through whichever node, ends a marked hold, the only kind a person is answered `202` for.

A take is one gesture, answered for one hold. Once a marked tenure has ended, however it ended, the store answers its take asked again that it is over, whoever holds the browser by then, and writes nothing: it decides on the record its claim would write over, so a take racing that end keeps the tenure or finds it over, and never begins a second one. The mark spends the take, not a `202` arriving, since no store can tell a `202` that reached the person from one lost, or from an ask that failed once its mark landed. The record carries each spent take apart from the ends, so it holds through twelve later marked tenures, which no withdrawn one counts toward, and for the bucket's age after the record's last write, past which the take is answered as a new one. An unmarked tenure answered nobody, so its take asked again is taken afresh.

A person takes one beside the browser's picture on the dashboard ([A person takes a seat's browser](../reference/dashboard-design.md#a-person-takes-a-seats-browser)), through [`PUT /executors/{turn_id}/browser/control`](../reference/api-endpoints.md#put-executorsturn_idbrowsercontrol) ([Taking control of a seat's browser](code-sandbox.md#taking-control-of-a-seats-browser)).

---

## What stays node-local

The node's own database holds what only this node reads. The test is "would a peer reading this change any answer?", not "is it durable".

- **The event log.** It records what *this node* saw; a peer's copy would claim this node had seen it too.
- **The company payload, and what this node knows about it.** Bulk each node holds its own copy of, plus three facts only this node knows: the revision it boots on, the fleet's revision as last seen, and an unpublished offline change. Only *which revision is the company* is shared, and every config read answers that ([Control Plane § The company, and what each node keeps of it](control-plane.md#the-company-and-what-each-node-keeps-of-it)).
- **Not the secret store.** Credentials live only in the shared `secrets` slot, engine running or not: with it stopped, `crewlet secrets set` and every command that resolves a `${VAR}` still read and write that bucket, reaching it themselves where the node can and through a running node named with `-api` where it cannot. What stays on the node is the keyring that opens them: Tier A on disk, never a shared record ([Secret Store § Propagation](secret-store.md#propagation)).
- **`scheduled_runs`**: this node's record of what it *dispatched*, from which its usage day is derived and which the retention sweep purges. The claim is the `fires` slot above.

Two things stay **per-process**:

- **`max_concurrent`.** Tier A's `node.max_concurrent` (default 32) gates every agent turn per node, so an org's ceiling is N × the value. Size it per node. It is the one knob a fleet changes the meaning of.
- **A seat's MCP subprocesses.** They are children of the claiming node and die with the release. Only their *status* is shared, on the node's status record ([above](#its-status-record)).

---

## Backends

| Topology | Coordination store | When |
|---|---|---|
| Embedded (default) | The engine's in-process NATS JetStream KV | One node, or a fleet whose embedded servers cluster |
| External NATS | The same KV, on a cluster this node dials | A fleet whose stream and everything on it should outlive any engine |
| Memory | An in-process twin | Tests |

**The coordination store lives on the stream's own broker.** The engine starts or dials exactly one broker and opens the leases and shared records on it: over the queue's own connection on an external broker, and over a second connection to the same in-process server on the embedded one (shared by the seat-memory replay and the backup's stream copies, so neither sits on the read loop every mailbox consumes through).

**A node's holds ride a connection of their own.** Its claims, renewals, releases, presence and fencing epochs go over a **lease connection** nothing else rides: on a leaf a second leaf link to the members, isolated from other leaves' interest; on an external broker a second dial, named `crewlet-leases`, that gives a dead socket up within a heartbeat of the shortest lease; on a member a third in-process connection. Every read of the fleet's leases (a lease's lookup, the listings, the watches, the placement hints and the protocol gate's view) stays on the coordination connection, so the lease link carries what this node holds and nothing that grows with the fleet, and no write the node sends, however large, queues a renewal where the path to the fleet shares fairly between connections ([ADR-0174](https://github.com/crewlet/crewlet/blob/main/adr/0174-a-nodes-holds-ride-a-connection-nothing-else-rides.md)).

Connections can fail independently, leaving a node renewing leases on one while the one carrying its inbox is gone: alive to peers, deaf to its work, holding every seat. So **every connection the node cannot run without is watched**: the NATS client closing one for good stops the engine, to be started again ([Seat Ownership](seat-ownership.md#the-node-whose-broker-is-gone-and-why-it-leaves-too)). A split lasts no longer than a reconnect. ([ADR-0001](https://github.com/crewlet/crewlet/blob/main/adr/0001-one-broker-carries-the-stream-and-the-coordination-store.md) records the decision.) And two links can reach the broker apart, so **a node takes or keeps a hold only while its data path answers**: the queue probes the fleet's JetStream over its own connection every five seconds, and a claim or renewal is refused as unknown, before anything is sent, while that probe is unproven (a release never is). The lease link is probed the same way and moved off a member that stops answering ([ADR-0173](https://github.com/crewlet/crewlet/blob/main/adr/0173-a-node-takes-or-keeps-a-hold-only-while-its-data-path-answers.md); the numbers are in [Seat Ownership](seat-ownership.md#the-node-whose-broker-is-gone-and-why-it-leaves-too)).

The twin is held to the **same certified suite** as the real backends (`internal/coord/coordtest`), because a twin that agrees only with itself proves nothing.

### One node has the same store

A single node opens every bucket a fleet does, its leases' among them, on the broker inside its own process. So a node that joins it finds its leases there, and nothing about them is set for a fleet.

**The fencing counter is not a lease.** Its tokens are written into records that outlive the process (above all an executor record's owner and epoch) and compared later, so the counter must outlive it too, and has a bucket without an age.

**A token is the time in milliseconds, or one above the last where that is not later.** So a lost record does not reset a lease's number. Where the record is lost and the clock reads earlier than the last number (the clocks had run ahead, or one is behind now), the next number can be below the last until that time has come. For a seat's runs the start raises it above them: at every boot, before claiming a seat, a node raises each seat's counter to the highest epoch any of its executor records carries.

The time is the fleet's once the node has measured it, from its third heartbeat on. Until then it is the earlier of the node's own clock and the coordination store's, because the token of a clock that is years ahead would stay in the records it was written into. A renewal keeps the token; only a new hold gets a new one.

Everything but the leases is a **record** and must outlive the *process*, on one node as on four, and whether it does is the event log's choice: `stream.store_dir`. Without it an embedded stream keeps everything in memory: the last token given out is forgotten on restart, a turn completion stops suppressing the redelivery it exists to suppress, an executor's launch (a **held box**) is forgotten by the engine that launched it, and so are the state logs (the org chart and identity estate every node keeps on the stream from boot). Configuration therefore refuses such a stream by name.

> **On the embedded backend the coordination store is served by a broker inside the engine's own process.** Its files are on `stream.store_dir`, and an operator's command is given no address to dial: while the engine runs the way in is the engine, and while it is stopped nothing serves those files until something starts a broker on them. That suits a single node (nothing else to install) but has two consequences.
>
> An *offline* `crewlet config import` (run while the engine is stopped) starts no broker and does not move the activation pointer. It makes the revision what this node boots on, as an **offer** built on the company this node last knew, and says so. The next start publishes it by compare-and-set, like every config write, only while the fleet still runs that revision, or, with no pointer, where the fleet's revision this node last saw is that one or none. A change made on a node that was behind is **withheld** rather than published over what the fleet moved on to, and said at warn on every boot (`offline_revision_not_published`) while it stands ([Control Plane § What a booting node publishes](control-plane.md#what-a-booting-node-publishes)). Against a **running** node the command detects the held store and goes through that node's `PUT /config`, which builds on the fleet's revision and moves the pointer immediately.
>
> Commands that read or act on this state talk to a **running node**, not its files: `crewlet budgets show`, `crewlet backup` and `crewlet retention` reach it only through its API, and `crewlet secrets` (like every command resolving a `${VAR}`) does too while this node's engine runs. A second broker on a running engine's files is no way in: nats-server would *accept* one, and two brokers writing one directory corrupt it. So every embedded member, the engine's or a command's, holds `crewlet-broker.lock` inside `stream.store_dir` from before its broker is built until it has stopped, and a broker that meets the lock is refused, naming its holder. The `secrets` slot is the one a command reaches **itself**, only with this node's engine stopped. It first asks the node database's lock whether the engine is running (only asks: it keeps no claim on the database). Then on a solo node it starts the node's own broker on `stream.store_dir` with no listener and stops it when done; on an external broker it dials it. Where no engine has booted yet it creates the coordination buckets through the engine's own constructor, so the first boot adopts them. A member of a cluster is refused (alone it never reaches the bucket's quorum, and beside running peers it would rejoin the cluster as this node), so the command names a running member with `-api` instead. While a command's broker holds the store directory the engine cannot start there: it is refused, naming the command's pid. On an external broker the command holds nothing, and an engine starting beside it is one more client of a store built for many. See [Secret Store § Which store the CLI writes](secret-store.md#which-store-the-cli-writes).

---

## See also

- [Seat Ownership](seat-ownership.md) — leases, the fencing epoch, singleton duties and the watchdog
- [Control Plane](control-plane.md) — the activation pointer and per-node apply status
- [Scaling Out](scaling.md) — the five kinds of coupling a fleet had to resolve, and which one a lock actually fixes
- [Deployment](../guides/deployment.md) — running more than one node
- [Event System](event-system.md) — the queue this sits beside, and what it is not
