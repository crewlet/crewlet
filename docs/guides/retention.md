# Retention

A company's history has two shapes. The **durable tables** on every node are
the record of truth: every task, page, comment and turn, for ever. The **log**
in front of them is a replay window, how far back a node that has been away can
catch up from.

This page is about the log. It grows, it has a ceiling, and the trim deletes
from it; deleting the wrong record loses history no backup covers, so most of
this page is about why the trim sometimes will not run.

## The one number to watch

```
crewlet retention status
```

**Every `crewlet retention` command that talks to a node needs
`admin`** (all but `verify --restore`, which opens a snapshot directory on
disk), reads included: the `retention` question and every `/worklet/retention*`
route take it, because the map of which machine holds what and the value a
reanchor must echo describe the deployment, not the company. Commands
authenticate with `CREWLET_API_TOKEN`; a credential without the grant is
refused `403` naming it.

Five figures per domain, and no others:

| Figure | What it is |
|---|---|
| `bytes` | what the log holds now |
| `max_bytes` | the ceiling the **broker** is enforcing |
| `reserve_bytes` | on every log that claims identity, which is every log but the usage log, the top of that ceiling kept for gate records; see [the gate reserve](#the-gate-reserve) |
| `headroom_fraction` | the unused part of what **ordinary writes** are held to: `max_bytes` less `reserve_bytes` |
| `bytes_per_day` | what the log took in over the trailing day (`PER DAY` in the table) |

`max_bytes` is read from the stream's own configuration, never from the Tier A
field: Tier A is per node and only the value a stream is created with, so once
the stream exists an edit to the field names a ceiling nothing applies, restart
or not. This is the number you divide by.

### The one rate, and what it is held against

The trim never removes a record younger than `min_age`, so a log's ceiling must
hold `min_age` of its own intake. A smaller ceiling fills and refuses appends
**with every trim term satisfied**: nothing is blocked, `blocked_by` says
nothing, and unblocking a term could not help. That is the one path to a full
log the six terms cannot name; `log_ceiling_short` is its alarm. Each node
measures every log's intake at boot and on every trim tick, compares each log's
`max_bytes` against `min_age` × `bytes_per_day` on every alarm heartbeat (ten
seconds), and fires when the window no longer fits. Its detail says how long the
ceiling holds at that rate; the remedy is a bigger ceiling (see [Changing a log's
ceiling](#changing-a-logs-ceiling)) or a shorter `min_age`.

It matters most on the **identity log**, which grows with sign-ins and whose
ceiling is not derived from the disk.

The rate is **measured from the log itself**: the records at or after now − 24 h
at the log's average record size, where now is the log's own clock, the one that
stamped its records, never the measuring node's. Every node derives the same
number; a restarted node measures on its first tick.

The rate is absent, and the alarm silent, in three places; absent is not zero:

- **A compacted log** (the usage log, one message per subject). Its size follows
  its subject count, and a day counted again replaces rather than adds, so the
  alarm would page for a log not growing.
- **A log in its first two days** (a fresh deployment, or one re-anchored under
  a running fleet). The first day is the import day and overstates the settled
  rate, so the measured day must lie wholly after it. The log's creation instant
  was stamped by the node that created it, so it must read two days **and two
  hours** old on the log's clock, room for two clocks an hour off each.
- **A node whose trim has not ticked yet.**

A measured `0` is a log that took in nothing yesterday, which holds any window.

There is **no projected-full date**: the comparison is against the window the
operator set. One day busy enough that a window of such days would not fit (a
login storm on the identity log) raises the alarm while inside the trailing day,
since its first day is indistinguishable from a new steady state; if it was a
step, it clears the day after.

**`crewlet retention status` exits non-zero when any alarm is active** and
prints each one's measurement and remedy on stderr. That is the alarm hook: run
it from your own cron and page on the exit code; the engine owns no notification
channel. The full alarm list is in [Alarms](../reference/alarms.md). A `NOT READ`
line names something the node couldn't read and the alarms judged by it. Those stand
as they stood, so one that isn't printed isn't known to be over.

**An alarm is one per kind, however many logs it stands on.** A condition that
is a property of a log (`log_stopped`, `log_truncated`, `log_headroom`,
`log_ceiling_short`, `backup_age`, `trim_blocked`, `deferred_old`, `floor_unknown`,
`read_refusals`, `feed_dead_lettered`, `census_drift`) lists every log
it stands on in its `domains`, each with its own measurement; a measurement in
the same words on several logs no term holds is given once, naming them. So four
held logs are one `trim_blocked` on the health count, the gauge and the
dashboard. `crewlet retention status` prints them under the alarm, one
measurement in its headline and several as a line each. The `alarm_raised` and
`alarm_cleared` log lines are still written per log, carrying it as `domain`.

## The six terms

The trim may delete up to the **minimum** of six numbers. Each can only move the
point **down**: each is a floor, never a horizon.

| Term | Permits deleting up to |
|---|---|
| `applied` | the lowest committed position over the **counted set** of nodes |
| `min_hold` | the lowest live pin — a backup copying the log, a joining node fetching a snapshot and replaying its tail, or a node [going back to its own](#putting-a-nodes-own-snapshot-back) |
| `backup_floor` | what has left the host |
| `snapshot_floor` | the *k*-th highest verified snapshot position over the counted set; one from another generation or past the log's end isn't counted |
| `feed_ack_floor` | how far **that log's own** wake feed has acknowledged |
| `age_floor` | the newest sequence older than `min_age`, on the log's own clock |

A position, a backup or a hold past the log's end is from before the log was restored, and
says nothing of what was written since. It blocks the trim until the node is re-anchored, a
new backup is taken (and acknowledged, under `backup_floor: operator`) or the hold is gone.
A snapshot past it isn't counted.

The **counted set** of a log is every node the trim waits for there: each node
that has reported a position on the log, and each **live data node** even before
its report lands (it counts at position zero, because it applies the log all the
same). Live data nodes are listed afresh from the presence leases on every tick,
not from a watched view, which can be a heartbeat old and miss a node that just
came up. A node evicted from the log stops being counted a minute after that
record lands, on the log's own clock: whatever the trimming node's clock reads,
and never while the log's clock cannot be read.

Every age the trim judges on a log is on that log's clock, read once a tick
after its state: the records' stored instants and the tombstones are its
broker's. A log whose clock cannot be read is neither published nor purged that
tick, as when its state cannot be. The last record a trim removes and the first it
leaves are read beforehand and their instants published, so that a node which ends there can tell
whether the removed one was [its own](#re-anchoring-a-recreated-or-restored-log). One that can't be read
blocks that log's trim under `age_floor`. **The newest record always stays**, however old it is, on every
log but the usage log: without any record, nothing would show whether the log is still the one that a node's
rows are of. Where the log answers those but not how old its
records are, `age_floor` is unreadable and blocks the trim, with the broker's
answer in the term. So it is on a strict log whose stream leader lost records, a
file of its disk gone or damaged, where the window begins: a purge there would
remove them from the members that still hold them too. That lasts until a member
that holds them leads (`nats stream cluster step-down <stream> --preferred
<member>`, on an embedded fleet with the
[operator key](deployment.md#reaching-an-embedded-fleets-broker-with-the-nats-tool))
or they are all older than `min_age`. Where they are the log's last ones, a
record written after them has to be that old too, so an idle log waits for a new
one. A backup is no log's stamp: the node that takes it stamps the copy's start
on the fleet's time, and `backup_floor` judges it there, at the latest the
fleet's time can be, so no node whose beat has measured its clock trims on a
copy older than `backup_max_age`, whichever way that clock runs.

A position a node reported **on another history** than the log's (its row names a
stream that was deleted, or says the log diverged) is unknown rather than low, and
blocks the trim: the log can have grown past that number since, and the node has yet
to read what it holds. The trim goes on once that node re-anchors, adopts a snapshot
or is evicted.

A node **at boot** is counted by neither until its first position lands, which
it publishes as its logs start, before it takes a presence lease; until then the
position an earlier run left stands for it, or nothing if it never ran. A node
**joining at boot** is in that interval for its whole transfer. Its own
`min_hold` pin keeps the tail it will replay: renewed every fifteen seconds for
the whole transfer (the trim reads past a pin it has watched go a minute
unrenewed, at its second look at it), and kept after the install until its
published position counts that tail. A backup's pin is renewed the same way
while the copy runs. The trim lists the pins again once it has published its
floor, right before it removes anything, so one put while it decided still holds.

**The estate's logs are trimmed by one node**: the holder of the trim duty,
`worker:retention`. Only a data node may claim it, since the trim reads the
estate it holds, and not one whose copy of any log that claims identity or
writes anchors is out of service (every log but the usage log, since the
evictions and arbitration anchors it counts are in those rows). Such a node
declines the duty (`retention_duty_declined`) and gives its lease back if it
holds it (`retention_duty_given_back`); one whose copies serve takes it at its
next tick
([ADR-0079](https://github.com/crewlet/crewlet/blob/main/adr/0079-a-domains-fault-takes-only-its-own-copy-out-of-service.md)).
A lapsed 45-minute lease would leave every log untrimmed for up to an hour.
Every node still evaluates its own alarms on every tick, whatever duty it
holds.

`feed_ack_floor` is the acknowledgement floor of the durable consumer a log's
own change feed opens: the feed's **group** `crewlet-tracker-feed` on
`CREWLET_TRACKER_LOG`, `crewlet-pages-feed` on `CREWLET_PAGES_LOG`,
`crewlet-chat-feed` on `CREWLET_CHAT_LOG`, and `crewlet-code-feed` on
`CREWLET_CODE_LOG`, which wakes the seats a change's records tell
([How a seat is woken](../concepts/gitlet.md#how-a-seat-is-woken)). A record the
feed has not acknowledged is one nobody has been woken for, so a stopped feed
holds back its own log only, and `blocked_by: feed_ack_floor` on a domain names
that domain's feed. A record no node could read yet (written by a newer build
during a roll) is handed back, not acknowledged, so it holds its log's floor too,
until its first delivery after it is an hour old: the feed then keeps it whole
as a dead letter and acknowledges it
([Dead letters](../concepts/event-system.md#dead-letters)), and the log can trim
it.

A feed whose consumer fails (a missed broker heartbeat, a slept host, a consumer
the broker refuses) reopens its group on its own, waiting one second and
doubling up to thirty between attempts, and is handed every unacknowledged
record, so wakes are late, not lost. The broker's heartbeat to a feed's read
comes every five seconds, so a consumer it stops serving without a word (its
member restarted, or it was deleted while no read stood) is noticed within ten.
Each failure is a `changefeed_interrupted`
or `changefeed_open_failed` line, and the return a `changefeed_reopened` line
carrying how long it was down. A feed with no consumer for longer than the
one-minute stall grace raises [`feed_stopped`](../reference/alarms.md) on its
node until it holds one again.

A group name is not the broker's consumer name. The durable consumer is named
`<group>__<stream>__<digest>`, for example
`crewlet-pages-feed__CREWLET_PAGES_LOG__e5825de86642`, so `nats consumer ls <stream>` finds it (on an external cluster, or through an embedded fleet's member
with the
[operator key](deployment.md#reaching-an-embedded-fleets-broker-with-the-nats-tool));
a lookup by group name alone finds nothing.

A term that **could not be read** blocks, exactly as one that permits nothing
does; treating it as satisfied is how a trim passes a node that could not
report. A term this domain does not **have** is `n/a`, not zero: the identity
estate's, the artifacts log's, the artifact datastore's, Ask Crewlet's, the
executor log's and the usage log's have no wake feed. A term that
was read and **binds nothing** (no hold pins the log, or a solo fleet takes no
snapshots) reads `unbounded`: internally the largest value, the identity for the
minimum, chosen to lose a comparison and not a position, so the screen and API
say the word.

### A blocked trim is ordinary until it has kept something

Every fresh deployment's trim is blocked: on its first backup, on its first
snapshot donors, and for as long as an unwritten log stays empty (every node
sits at position zero). `crewlet retention status` shows the block and its term
from the first tick. The node holding the trim logs it once, both at `WARN`:
`retention_trim_blocked` when a block starts or its term changes, and
`retention_trim_unblocked` when the trim advances again, carrying how long it
was blocked. The **`trim_blocked` alarm** is quieter, and fires on a blocked trim
only when both hold:

- the trim has been blocked longer than `min_age` **plus one trim tick**
  (fifteen minutes). `min_age` is what the configuration already holds every
  sanctioned block under: a joining node inside its rejoin window (whose 24-hour
  ceiling is `min_age`'s floor), a young fleet waiting for donors (the
  [cross-field rule](#the-cross-field-rule) keeps the snapshot cadence below it),
  a first backup (which `backup_age` raises on its own once the log, or the
  newest backup covering it, is older than `backup_max_age`). The tick is the
  block's resolution: `blocked_since` moves only when the trim runs, so a block
  that ended is seen to end up to a tick later;
- **and** the log holds records older than `min_age`, which the age term would
  release and the blocked trim is keeping. This is read from the log (the age
  term's sequence against the log's first), so a young or empty log stays silent
  however long the block lasts. Where the `age_floor` term itself could not be
  read, every record the log holds counts once the first of them is older than
  `min_age`.

A trim that does **not run** raises the same alarm whatever its last row said,
after 75 minutes (five ticks). A node that dies while it holds the trim leaves a
45-minute lease, and another takes over up to a tick later, so an hour without a
run is an ordinary handover. The trim runs on a data node whose copies of every
log it decides from are in service, so one log's copy out of service on every
data node stops it on **all** logs. Each node counts from when it first saw the
log's published row as it is now, on its own clock: a fleet that was off for a
night raises nothing at its start, and a node that restarts more often than that
never raises it. While the row can't be read only `floor_unknown` speaks, and the
count starts again after such an outage.

The line says when the trim last ran and on which node, and why this node does
not run it: which log's copy is out of service here, which node holds the trim
instead (look there), or what failed. A trim that runs while the broker refuses
every purge is raised after the same time.

For a trim that a term holds, the detail names the log, the blocking term and up
to how many records it keeps: exactly that many on a strict log, at most that
many on a compacted one (the usage log), whose superseded records are already
gone. The term's row in `crewlet retention status` says what it has and wants.

### `min_age` is a floor on trimming, and therefore a *lower bound* on retention

Raising `min_age` can only move the trim point **down**. It cannot shorten how
long the log keeps a record, and says nothing about any node's own database
file.

Default 7 days, range 24 h to 90 d. The 24-hour floor has two reasons: a value
below a day cannot outlast a nightly backup cycle; and it keeps a quiet object
writable, because an object whose last record has been trimmed must be
recognised as *trimmed* rather than *absent*, and its arbitration anchor is then
removed, see
[Anchors below the log are removed by a record](#anchors-below-the-log-are-removed-by-a-record).

### A company that never backs up never trims

The log is the only copy of what no node has applied yet, and trimming past the
newest backup deletes the last thing that could rebuild it. So `backup_floor` refuses until a backup exists and is
younger than `backup_max_age` (default 24 h). Every data node takes one of its
own every 6 hours unless told not to
([the schedule](backup.md#every-data-node-backs-itself-up)).

`crewlet retention status` says so in prose, before any table:

```
Nothing is being trimmed on tracker: the newest backup is 72h0m0s old, past the 24h0m0s this deployment accepts.
```

Two policies decide which copies count:

- **`backup_floor: engine`** (default): the copies this fleet's own nodes wrote
  and verified, on their schedule or when asked. Each is announced to the fleet
  when its manifest is written.
- **`backup_floor: operator`**: an explicit acknowledgement, for a company whose
  policy is "trim only what is off-site". The engine cannot see that a copy left
  the host, so a person says so:

  ```
  crewlet retention ack -stream CREWLET_TRACKER_LOG -position 918100000 \
    -taken-at 2026-11-17T03:00:00Z
  ```

  `-taken-at` is when the copy was taken, by the node's clock: the backup's age
  is measured from it, so a late acknowledgement still ages the copy.

  An acknowledgement names ONE stream and is kept per stream; acknowledging the
  next log leaves the last one standing. Every log is trimmed only as far as an
  acknowledgement of that log says, so give one per log. A log never
  acknowledged is never trimmed: the ordered logs, `CREWLET_TRACKER_LOG`,
  `CREWLET_PAGES_LOG`, `CREWLET_IAM_LOG`, `CREWLET_ARTIFACTS_LOG`,
  `CREWLET_ARTIFACT_DATA_LOG`, `CREWLET_ASSISTANT_LOG`, `CREWLET_CHAT_LOG`,
  `CREWLET_EXECUTOR_LOG`, `CREWLET_CODE_LOG`, `CREWLET_ACCESS_LOG`,
  `CREWLET_ATLAS_LOG`, `CREWLET_ADVISOR_LOG` and `CREWLET_EMAIL_LOG`, each grow until their own
  ceiling refuses writes. A full identity log refuses every sign-in, a full Ask
  Crewlet log every question, a full chat log every message, a full executor log
  every session a turn would keep for its conversation's next, a full code log
  every push and every record of a change, a full access log every SSH command
  and every change of access a seat would be told, a full atlas log every edit to
  the atlas, a full advisor log every finding the Advisor would record,
  every decision a person makes on one and what every node's machine did each
  minute, and a full email log every step of an agent's email. The compacted log, `CREWLET_USAGE_LOG`, ages its records out on the
  broker whatever the trim decides; its trim and alarms wait on an
  acknowledgement just the same. `crewlet validate` warns about this policy on
  every node that holds data (the nodes that run the trim), as each of them does
  on every start in a `config_advisory` line. A node without `data` runs no trim
  and reads none of `stream.tracker_retention`, so it is not warned.

Each log's trim reads **the newest counted backup that covers that log**: under
`engine`, a node's copy that leaves a log out does not stand in for it, and an
older copy of another node's that covers it does. So does an older copy of the log
as it is now beside a newer one from before it was
[re-anchored](#re-anchoring-a-recreated-or-restored-log): a node the reanchor
passed goes on backing up its own rows. A copy of a generation that was abandoned
with its node counts for nothing. The **backup-age alarm**
(`backup_age`) ages the same point per log under the same policy: under
`operator` a node's own copies are fresh while each trim waits on its
acknowledgement, so the alarm fires on each log's own missing or stale
acknowledgement. A log younger than `backup_max_age` is owed no backup yet, so a
new company raises nothing before its first one. A log re-anchored since its last
backup is named at once, until the next one. It is one alarm naming every
such log, leading with the one whose backup is missing or oldest. A log it names whose trim the backup term has
held longer than that log's `min_age` replay window plus a trim tick, while the
log keeps records older than the window (exactly a log that would otherwise
raise `trim_blocked`, [above](#a-blocked-trim-is-ordinary-until-it-has-kept-something)),
raises no `trim_blocked` of its own: its entry under `backup_age` carries the
term, the instant the trim stopped and what the hold is keeping, because the
backup is the one thing to do. A younger hold, or one that keeps nothing past the
window, is listed under no alarm; `crewlet retention status` still shows its
block from the first tick. A log the backup term holds while its own backup is
inside the policy (one that counts records the log lost) stays under
`trim_blocked`. The retention report carries each log's point as that domain's
`backup_at`, and **Settings › Backups & retention** marks every point some log's
trim reads **counted · newest**.

An **unverified** copy satisfies neither: a file that exists and was never
opened is not a backup.

### `retention.backup_owner`

Set it where a person owes the backups: on a node whose own schedule is off
(`backup.enabled: false`), and under `backup_floor: operator`, where somebody
acknowledges each copy.

```yaml
retention:
  backup_owner: platform-oncall
```

Free text: a person, a team, a scheduler's name. In those two cases `crewlet
validate` warns while it is unset, and so does every start of the node in a
`config_advisory` line. Where it is set, `crewlet retention status` names it in
the backup term's remedy, and the retention answer carries it, which
**Settings › Backups & retention** shows.

## The trim floor

`crewlet retention status` prints a **trim floor** per domain. Everything below
it may already be deleted from the log, so a node that has applied every record
up to the one just before it holds everything that may be missing. A node
further behind replays what the log still holds, and adopts a snapshot only when
what it lacks is gone from the log. Three properties make the floor reliable:

- **It is published before the purge it licenses.** The trim writes its
  conclusion to the fleet first and deletes second. A tick whose floor could not
  be published deletes nothing. A tick that published and then failed to delete
  leaves the floor ahead of the log until a later tick licenses deleting at
  least that far (possibly a while, if blocked or the lowest counted node is
  lower). That is the safe direction: the records between the log's first and
  the floor are still there, so a node below the floor and above the log reports
  `behind` while it replays them and needs no snapshot.
- **It is read again right before the delete.** A tick deletes only while the row
  is still the one it wrote. Where the row was damaged, removed or written by
  another node in between, it deletes nothing, and a later tick publishes again.
- **It never moves down within a generation.** A tick that is blocked, or whose
  lowest counted node is lower than last time (a readmitted node, one restored
  from an old backup, one that came up on its own history because no peer could
  donate) leaves the floor where it was. Deleted records do not come back. The one
  floor that goes is one past the end of the usage days' log: it is from before
  that log came back shorter, and no node could reach it.

What the last tick itself concluded is `trim_to` on the retention answer: zero
while the trim is blocked, and below the floor whenever the lowest counted node
is. The dashboard's retention screen shows it beside the floor when they differ.

The published row also keeps how far the trim itself has removed records, and the
creation time of the stream it removed them from. The floor can't say that: it also
rises where a log keeps one record a subject and a newer one replaced its first. On the
usage log a node reads it to tell whether it lacks anything: one back on
[a rebuilt log](#a-node-a-peer-re-anchored-past), and one whose next record is no longer
there. Only records the trim removed, or that may have aged out, are missing. A replaced
one is not, since its newer one is still to be read. A row that says neither, can't be
read or isn't there leaves the node to take the log's start as what is gone.

**A floor belongs to one log and one generation of it.** One published for a log that
was deleted since counts for nothing on the new one, whatever its generation. Right after a
[reanchor](#re-anchoring-a-recreated-or-restored-log) the published floor, its
terms and its blocking term describe the stream that was left, so the status
shows that domain with **no conclusion yet** until the trim's first tick on the
adopted stream, as the write fence and readiness do. `crewlet retention
status` prints `-` for its `TRIM FLOOR` and says under its watermarks that the trim has
concluded nothing about that generation yet; the dashboard tags it *no
conclusion yet* rather than *advancing*; and the retention answer carries
`trim_floor_state: none_at_generation` with an empty `terms` list. A domain whose
floor nobody could read is shown as `unreadable`, never as an empty one, and
other domains' rows are unaffected; see
[An unreadable trim floor](#an-unreadable-trim-floor).

The usage days are the exception: each data node re-anchors its own copy of them,
so nodes stand at several generations of that log, whose sequences mean the same
on all of them. There a floor published at a higher generation counts
for a node on a lower one too, and the trim compares the nodes' positions across
generations. Only a position past the log's end stays unknown, since it counts
records the log lost.

The floor is load-bearing for **writes**, not only recovery. A write to an
object whose last record was deleted cannot compare against it, so it is retried
as "this object's history on the log is empty", which is only true on a node that
has applied everything that may be gone. So every such write first checks,
freshly, that the rows it decided from (as they stood when it decided) hold every
record up to the one just before the **higher of the floor and the log's own
first record**; a write that does not is refused `unavailable` rather than
allowed to overwrite a change it never saw. Freshly means after the write has
read its object on the log, never from a remembered floor, which can miss the
floor that licensed deleting the object's last record. The read is the write's
own domain's floor alone, by its key (one request to the coordination store's
leader), made at the same time as the read of the log's ends, so a write waits
for the slower of the two. The refusal names its reason, as reads do:

- `behind` when the log still holds every record the node lacks: it is replaying
  up to the floor, or has applied past the state the write decided from. It
  clears on its own; retry on the same node.
- `below_floor` when the node's next record is gone from the log (on the usage log:
  removed or aged out, not replaced by a newer one). No replay can supply it, so the node [adopts a snapshot](#the-join-runbook); another node can
  make the write meanwhile.
- `floor_unknown` when this domain's floor or the log could not be read. An
  unknown bound refuses rather than guessing, and only for the domain whose
  bound it is. A floor that a peer published after it re-anchored the log past
  this node refuses too, for everything but an eviction: it can't be compared
  with this node's rows. So does [a damaged row](#an-unreadable-trim-floor). A readmission is judged there by the generation that is
  open on the log, which this node can read.
- `evicted` for a node the fleet has removed.
- `wrong_stream` when the node's own checkpoint is past the log's end (judged on
  where the node's applier stands, not the state the write decided from, because
  what it appends lands relative to the former), or when the log holds, at that
  checkpoint, another record than the one the node consumed there. See
  [Re-anchoring a recreated or restored log](#re-anchoring-a-recreated-or-restored-log).
- `log_truncated` when a **peer's** rows hold records the log lost: a broker
  restored from an older copy, with a peer whose rows are newer. This node's own
  rows are the log's history, so only its writes refuse, until the operator
  decides which history the fleet keeps; an eviction is still written. A peer
  whose database can't say any more where its rows are counts by what it had
  read, so its damage doesn't end this. See the same section.

None is a conflict (which tells a caller somebody else is editing and to
re-read); each is about this node, not the object. Reads make the same
comparison: a node below the floor whose missing records the log still holds
refuses them as `behind` while it replays, and one whose missing records are
gone refuses them as `below_floor` and adopts a snapshot.

### An unreadable trim floor

Each domain's floor is a key of its own, `floor.<domain>` in the
`crewlet_statelog_positions` bucket, and every reader asks that key alone. A
floor that cannot be read stops **that domain** only: its reads refuse
`floor_unknown` once the floor has gone unread for four heartbeats (a minute),
its writes at an expectation of zero refuse at once, its trim neither publishes
nor purges while the store does not answer, and the retention answer shows its floor `unreadable`; every other
domain reads, writes and trims as before. The `floor_unknown` alarm names each
domain whose reads it refuses (floor unread past the four heartbeats) with how
long it has gone unread; a domain that began failing more recently is not named
yet, since its reads are still served. That age is this node's own observation,
taken on its ten-second alarm heartbeat by the **floor watch** through the read
path's own two steps (each domain's floor read by its key, then held to the
generation its applier is on), from the first failed beat to the latest,
whichever node holds the trim, and forgets the age the moment a read succeeds. A
floor published at a generation this node has not reached is as unusable as an
unreadable one, and the alarm says which it was; once the node knows a peer
re-anchored that log, `log_stopped` judges it and `floor_unknown` leaves it out.

There are two ways a floor cannot be read:

- **Coordination does not answer.** Every domain's floor is unreadable at once,
  because every key is in the one bucket. Nothing is wrong with the rows; the
  refusals clear when the store answers again. Check the node's connection to
  the broker, and that the bucket's stream has a leader.
- **The row is damaged.** Its bytes do not decode, or it is filed under one
  domain's key and names another. The engine writes neither, so something else
  did. **The trim's next run writes the row anew**, from the log's first record:
  everything a trim ever purged lies below that. It logs `retention_trim_row_replaced`
  with the key and what was wrong. The alarm's heartbeat wakes the trim for it, at
  most once a minute, so there is nothing to do.

A node starts beside a damaged row, and logs `statelog_trim_row_damaged`. It also takes
a peer's snapshot, goes back to its own and backs up. It takes everything below the log's
first record for gone, so on the usage log it may ask a peer for a snapshot it could have
done without.

Don't remove the key. A missing row is written anew the same way, only later, since nothing
wakes the trim for it. And a reanchor beside a damaged row warns you that it can't tell whether
its generation is free, but not where the row is gone.

**Without a row, or beside a damaged one, a usage log that starts past its first record is
ambiguous**: a trim may have removed what stood there, or newer records replaced it. A node
that never applied those records waits for a peer's snapshot. Where nobody has one, as on a
single node, its usage figures stand still for about a minute after the start, and
`statelog_records_given_up` says that something *may* be missing. Its seats don't wait.
A trim's first run writes the row, moments after a company's first node starts. Where no node
has the `workers` role, no trim runs, so there is never a row.

Three things keep the trim from writing the row, and then the alarm stays:

- **No node can run the trim.** It takes a data node with the `workers` role whose
  own copies are in service. That node's `retention_trim_failed` line says what else is wrong.
- **No node's rows are on the log any more**, as after it was deleted and built again. The trim
  waits for a [reanchor](#re-anchoring-a-recreated-or-restored-log) there, so don't wait for the
  trim: re-anchor the most caught-up node with `-force`, unless a node that re-anchored the log
  could still come back. The next trim then writes the row.
- **A node that re-anchored the log stands in a later generation.** The row may have
  been its trim's, so only a node in that generation writes it: that one, or another
  once it has adopted a snapshot of it, which it does by itself. If the node is gone
  for good before any other has its rows, evict it
  (`crewlet retention evict <node> -confirm <node>`), which works beside a damaged row.

### A node whose row can't be read

Each node keeps one row in the `crewlet_statelog_positions` bucket that says where it stands
on every log. A row can be damaged, or written by a newer build in a form this one doesn't
know. Every other node's row goes on counting as it is. The node whose row it is **counts on
every log that hasn't evicted it, at no known place**:

- **No log is trimmed.** The `applied` term is unknown and names the node. It doesn't go by
  what the row last said, since a node can go back to an older copy of its rows and need
  those records again.
- `crewlet retention status` shows the node with `row can't be read` in place of its
  figures, and the retention answer marks it `row_unreadable`.
- The node can't be readmitted while its row can't be read. Another node can.
- A [reanchor](#re-anchoring-a-recreated-or-restored-log) judges the node by what its row last
  said, if the node you ask still knows that, or by what its latest readmission recorded of it.
  It names the node and takes `-force`, evicted or not, since nobody can say how far it had
  read. Where the row last said that the node re-anchored the log itself, the reanchor is
  refused until that node is evicted, with `-force` or without. Only where the node you ask
  can evict nobody does `-force` go past it, as on
  [a restored log that ends before its rows](#a-restored-log-that-ends-before-the-last-nodes-rows).
  Once the node is removed it asks no more.

Whichever of these fits ends it:

- **The node is down**: start it once. It writes its row as it starts.
- **It runs a newer build than the node you ask**: upgrade that one.
- **It is gone for good**: [remove it](fleet.md#removing-a-node), which evicts it from every
  log as well, or only evict it: `crewlet retention evict <node> -confirm <node>`. Neither
  needs the row, and the trim stops counting the node a fence window after its eviction, as
  after any [eviction](#eviction).

### Anchors below the log are removed by a record

Every node keeps, per object, the position of the last record it consumed on
that object's subject: the **arbitration anchor** a new write's expectation is
formed from ([replication](replication.md)). Once the log no longer holds an
object's records, its anchor names a gone record, and can only send the object's
next write to the broker to be refused. Kept, anchors would grow by every object
the log ever carried, on every data node, for the life of the deployment.

So after each tick's purges, on each log that writes anchors (the tracker's, the
knowledge base's, the executor log and the code log) the trim holder counts the
anchors its own copy holds below the log's **first surviving record** and
appends one `trimmed` record per 250 of them, at most 128 a tick. Every node's
applier removes up to 250 anchors per record, lowest first, in the transaction
that applies it: the same rows on every node, because it is a record on the log
rather than a per-node sweep
([ADR-0080](https://github.com/crewlet/crewlet/blob/main/adr/0080-an-anchor-below-the-trim-floor-is-removed-by-a-record.md)).

- **A tick with nothing below appends nothing**, so an idle fleet's log gains no
  record. A tick whose purge was blocked still counts below the log's own first
  record, so a backlog left by the cap of 128 or the time budget, or a failed
  sweep, goes on the following ticks without waiting for another purge.
- **The holder counts only once its own copy has applied the whole log.** It
  reads the log's end and waits for its applier to commit it, up to five seconds
  and never past the interval the tick's sweeps share. A copy that is behind
  (catching up after a snapshot, or with a backlog) would count anchors the
  records already on the log remove, so it appends nothing that tick and says so.
- **One record at a time.** Each record is appended only once the holder's
  applier has committed the one before it (again up to five seconds), so a seat's
  write or a read's barrier behind the sweep on the holder waits for one record's
  apply, never the whole run.
- **Within a time budget.** The holder evaluates its alarms on the same loop that
  sweeps, so a tick's sweeps, counts included, share one alarm interval (ten
  seconds). Every log is counted first, then the interval is shared among the
  logs with anchors below their floor **that tick**, each handed an equal share
  of what is left (unspent time goes to the logs after it). A log with nothing
  below costs the others its count only: one log draining a backlog gets the
  whole ten seconds, three at once a third each. Each stops appending when its
  share is spent, leaving the rest to the next tick. So the holder's alarms are
  at most one interval late, and a data node k times slower than the holder is
  left at most about (k − 1) budgets behind, never more than 128 records.
- **The floor is the log's first surviving record, not the published floor**,
  which can run ahead of the log after a failed purge.
- **What it means for writes:** the next write to such an object finds nothing on
  the log and passes the same zero fence as before, one refused append cheaper.
- **What it costs:** a record is a few hundred bytes on the log and is trimmed
  like any other. Applying one holds each node's writer for 21 ms at the 99th
  percentile with 20,000 anchors on the log, 56 ms with 300,000 and 75 ms with a
  million (measured on a 4-vCPU container's virtio disk;
  `go test ./internal/statelog -run '^$' -bench BenchmarkATrimmedRecordsSweep -benchtime 200x`
  re-measures it on yours). A backlog drains at up to 128 records (32,000
  anchors) per log per tick where records apply quickly. On a large table the
  time budget can bind first: at a million anchors a record's apply and append
  take about 45 ms, so a log sweeping alone still reaches the 128 inside its ten
  seconds (three million anchors a day), while each of three logs sweeping at
  once appends about seventy into its third (1.7 million a day).
- **What to watch:** the duty logs `retention_anchors_swept` (`domain`,
  `generation`, `below`, `records`, and `more_remain` when the cap or time budget
  stopped it with anchors still below) when it appends, and
  `retention_anchor_sweep_failed` (`WARN`) when it could not, its own copy being
  behind the log included; the purge and floor have landed by then, and the next
  tick retries. Each node counts what its applier removed as
  `crewlet.statelog.anchors.swept`. An evicted node appends none.

## The cross-field rule

`snapshot_interval × (SnapshotsKept + 1)` must be **less than** `min_age`, or
every snapshot ages out of the replay window before its successor exists, and a
node adopting one would land below a floor the log can no longer bridge.
`crewlet validate` checks it. With the shipped defaults that is 24 h × 2 = 48 h
against 7 days.
## Snapshots

A node below the log (its next record is deleted) cannot replay. It fetches a peer's snapshot of the replicated estate, verifies it and adopts it wholesale. It closes its own file first, which waits out a snapshot or backup already copying it; from then until the adopted file opens, a peer answers for every replicated domain on the node. A node only below the published trim floor, while the log still holds what it lacks, replays instead and needs none of this.

**A snapshot is a copy of the replicated estate's file**, never of the node's own. It is taken on `snapshot_interval`, and judged for free space against the file's size and the write-ahead log the copy holds back while it runs.
Every data node takes and offers its own, whether or not it may write the estate: an evicted machine, back with its files, keeps applying its logs and may hold the only copy a joiner can fetch. That lasts until it takes another node's snapshot itself ([Eviction](#eviction)).

A declined take is retried, not left for an interval:

- A decline a boot settles by itself (`unhydrated`, `sole_node`, `lagging`), or the next heartbeat (`unjudged`): retried after a second, doubling to thirty seconds, and the moment each log first catches up.
- Any other decline, or a failed take: every thirty seconds.
- `recent`, once the artefact found has aged past `snapshot_interval`.

A node that stays in one of them (a single node is `sole_node` for good) settles on the thirty-second retry within a minute. The register row naming a new artefact is published as soon as it is taken, not on the position heartbeat's next beat.

The manifest names every log the artefact carries: a joiner refuses one naming a log it does not run, or missing one it does, before a byte moves. Artefacts live in `store.snapshot_dir` itself. The copy is taken with `VACUUM INTO`, as a backup's is, so it needs a writable temporary directory while it runs (see [Deployment](deployment.md#the-store)).

**Each snapshot is one moment** of the file: every record the node had applied when the take began, nothing applied while the copy ran. The positions its manifest names are read from that copy.

**A take needs room for more than the copy.** Holding the copy at one moment stops every checkpoint for the copy's whole run, so the live file's `-wal` grows by what the node writes meanwhile, on the volume the applier commits to: its write rate times the copy's run (file size over the rate the copy reads it). Each copy measures how far the log grew under it. A take is declined `insufficient_space` unless `store.snapshot_dir`'s volume has room for the copy, a tenth of it to spare, and the log the last copy measured scaled to the file as it stands. Where snapshots live on a volume of their own, the replicated estate's volume must also have room for that log. Until a copy has measured it since the node started, a tenth stands for the log, which covers a node writing its log at up to a tenth of the rate the copy reads the file.

```
crewlet retention snapshots
```

Its own verb rather than a block of `status`, because the repository is **per node**: "which of my machines can donate, and how old is what they hold" is a disk question, asked when a join has failed.

**`SnapshotsKept = 1`.** With N donors the fleet is the redundancy (one per data node across at least two), and a recipient that fails a verification asks the next donor. The trim's `snapshot_floor` asks two of a log's counted nodes to hold an artefact; a fleet of one data node is satisfied by construction, its recovery artefact being a backup.

**A donor streams at most four artefacts at once and refuses the rest at once.** Each transfer is a sequential read of one large file with a credit window of chunks in flight, and the fetch subject is a fan-in every joiner reaches, so a fleet restarting together would otherwise spawn one goroutine per joiner on the node holding the newest artefact. The excess is *terminated with a reason*, not queued: a joiner told no asks the next donor immediately, while one waiting on a queue it cannot see spends its whole collection window on a node that was never going to answer. For the same reason a joiner shuffles *equally* good offers before ranking: the best artefact still comes first, but which of several equal donors it asks is its own choice.

**A donor whose connection goes away dials again.** The donor serves over its own connection, which carries the largest messages a node sends, so it is the first a server can close for good (a chunk past a lowered `max_payload`, a credential the server stopped accepting). That stops the donor only: a node whose donor is down still serves its own company, so it does not [stop itself](deployment.md#an-external-nats-server) as it does over connections it cannot run without. The donor logs `statelog_donor_stopped` (`ERROR`, `component=engine`), naming why and when it dials again, and redials after a second, doubling to thirty seconds while refused (the snapshot loop's own retry). A refusal repeated on every redial is said once; a donor that was serving and lost its connection again is said again.

**The manifest names the position the file keeps.** The checkpoint commits with the rows, so the position inside the copy is the only one that describes it. The donor reads it back out of the copy after the scrub, not from its live applier, which has moved on. A recipient verifies the two agree and refuses an artefact where they do not. A domain nobody has written to is at position zero in both, and adoptable.

**On a single node the loop does not run.** It skips with the published reason `sole_node` (no other data node runs, and the fleet counts none), because a daily full copy buys an artefact no peer can fetch. A solo deployment's recovery artefact is its [backup](backup.md). A snapshot is taken for every live data node, evicted or not, and for every node the trim counts, by its row. So the lone data node already there takes the artefact a joining node needs before that one's first report, and the one an evicted node needs after a [reanchor](#a-node-a-peer-re-anchored-past).

Every skip is published on the node's own register row, so a failed join has an answer rather than a silence:

| Reason | What it means |
|---|---|
| `sole_node` | nobody to donate to: no other data node is live, evicted or not, and the trim counts none (a node whose row names one of the estate's logs, less one evicted longer ago than the fence window). This node need not be counted itself: one an eviction removed, back with its files, still donates to a joiner beside it. A view of the data nodes this node cannot confirm leaves the live ones out, and the rows alone decide |
| `lagging` | this node is more than 1 000 records behind |
| `unhydrated` | this node has not established a complete copy of some domain, or its replicated estate is closed: while it adopts a peer's snapshot, or after a reopen that failed. A take still copying as it closed is discarded |
| `deferred` | this node holds a record it cannot decode |
| `insufficient_space` | not enough disk in `store.snapshot_dir` for the copy and the write-ahead log it holds back, or on the replicated estate's own volume for that log |
| `ahead_of_log` | this node's checkpoint is past the log's end, so its rows are keyed to a sequence space the stream no longer has |
| `log_diverged` | the log holds, at this node's checkpoint, another record than the one it consumed there (a broker restored from an older copy and written past these rows), so they are a history the log does not continue |
| `read_before` | this node [had read more of a log](#a-log-that-ends-before-what-this-node-had-read) than its rows and the log hold now, and nobody has decided about it yet |
| `unjudged` | its rows came with a peer's snapshot, and it hasn't held yet against them [what it had read before](#a-log-that-ends-before-what-this-node-had-read). A heartbeat does that within seconds. If it stays, the log says why (`statelog_read_before_unjudged`) |
| `generation_passed` | a peer [re-anchored](#re-anchoring-a-recreated-or-restored-log) a log past this node's rows, so nobody could adopt a copy of them, and this node needs the room for that peer's snapshot |
| `recreated` | a log was deleted and built again under this node's rows |
| `recent` | the newest artefact is younger than `snapshot_interval`, **names every domain this node runs, at the generation this node is on, and every log still goes on from it**; any other is replaced at once (`statelog_snapshot_recent_but_short`), because no joiner can adopt it (see [Running a Fleet](fleet.md#draining-and-rolling-upgrades)), and so is one a peer just asked for more than. And see below |
| `failed` | the copy was attempted and errored; the engine log carries the error. A temporary directory the node can't write is one cause, and the error names the variable and the directory. Two nodes with one `store.snapshot_dir` are another: each needs its own |

`recent` is the one reason a healthy node reaches, so it is **not** published: a node whose newest artefact is inside the interval can donate, so its row carries the artefact and an empty reason. The column answers "why can this node not donate", and a skip answers that only when no current artefact stands behind it.

A node holding an older artefact it cannot refresh publishes **both**: the position it can still donate from and the reason it stopped refreshing. A skip never erases what is on disk.

**A reanchor or an adoption refreshes it at once.** A joiner asks for an artefact at the generation each domain is on and refuses any other, so an artefact from before a [reanchor](#re-anchoring-a-recreated-or-restored-log) is one nobody can adopt however young. It does not count as `recent`. A completed reanchor or adoption wakes the loop, as does reopening a database a failed adoption left closed (the file it reopens may be the artefact that adoption installed), so the node takes a new artefact as soon as its gate allows, not up to `snapshot_interval` later while every peer the reanchor left behind has nothing to adopt.

**So does a peer it is too old for.** A joiner names the position it needs each log from. A donor whose newest artefact stops short of one, and whose own rows cover them all, takes another at once (`asked_for` on the log line) instead of refusing that peer until the interval is up. The peer adopts it on a later ask.

**And a log restored from before it.** Where a log ends below the newest artefact's place, or holds another record there, no joiner can use that artefact, however young. The donor asks every log at each ask, declines with the logs that left it (`statelog_snapshot_left_by_its_log`, said once), and takes another as soon as its own rows can be copied. A log that doesn't answer within two seconds counts against nothing: the artefact is offered, and the joiner holds it against the log itself.

### Sizing the snapshot volume

**×4.2 of the replicated store**, on a separate volume. Three states: steady is live + WAL + its own snapshot + one backup copy = ×3.2; **rotation** is that plus the new partial file before the old one is deleted = ×4.2; adopting is ×3.2.

`rotates_out_at` on the report is three-valued: a time, "never" for a fleet that is not rotating, and unknown where the interval cannot be established (a fleet whose snapshot loop is skipping has no next rotation to name).

## The join runbook

A node that reports `below_floor` has lost its next record from the log. (One below the published floor whose missing records the log still holds reports `behind` instead, replays them and needs none of this.) A running node whose log lost records from [between two it still holds](replication.md#adopting-a-peers-copy) takes the same path, once a peer that applied them is found (`statelog_records_lost`). When a node reports `below_floor`:

1. **`crewlet retention snapshots`**: does any peer hold one, and how old?
2. If one does, the node fetches it on its own, at boot or the moment its heartbeat finds it below the log while running: its appliers go on until the copy is fetched and verified, then it pauses them, asks once more what its rows need, adopts, moves its consumers to the artefact's position and resumes, with no restart. So an ask that no node answers stops no log.
   - **Hold.** It first takes a **hold** on every domain's log, which pins the trim for the transfer and, once the snapshot is installed, until the node's own published position counts the tail it replays, so a join cannot race the trim that made it necessary. The hold is renewed every fifteen seconds; the trim reads past one it has watched go a minute unrenewed, at its second look at it.
   - **Offers.** It collects offers until every node that can donate has answered, or five seconds at most. That is every live data node (each runs a donor; one holding no artefact answers that it has none) and every node whose positions-register row the coordination store took within the last two hours and forty seconds, by the asking node's clock, and names an artefact. The second half is how a **draining** node is waited for: it gives up its presence as its drain begins, so peers stop counting it for seats, but it serves its donor until it stops, and in a rolling upgrade it is the likeliest holder of the newest artefact. The asking node counts itself only once its own donor is serving, which at boot it is not yet. A named node that never answers (one that stopped within those) costs the five seconds and no more. Liveness and the register are read while offers arrive, so a slow coordination store costs nothing past the five seconds, and one that cannot say leaves the five seconds to decide.
   - **No donor.** A running node that finds none stays as it is, refusing, and asks again on an interval doubling up to five minutes. While one of its logs gives no answer it asks nobody, since what to ask for turns on every log, and tries again at each heartbeat. **On the usage log it goes on without the records in the end**, since any later record would show nothing of them: after more than one ask in a row, over a minute, that found no peer with a snapshot, or after an hour of peers answering that one is coming. It logs `statelog_records_given_up` once, naming what is missing for good.
   - **Only a copy the logs go on from.** One that ends past a log, or stands on another record than the log holds there, is refused: the log was restored from an older copy since, and the node would hold records the log doesn't and apply none that is written up to there. The usage log's part is placed at that log's end instead.
   - **Only a copy that loses nothing.** Where another log has lost a record this node's rows applied, a snapshot that stops before it is refused ([Adopting a peer's copy](replication.md#adopting-a-peers-copy)). With no other on offer the node logs `statelog_adoption_undecided`, naming the records and how to choose whose rows go on.
   - **Stopped mid-join** (a signal during boot, or a shutdown while asking or fetching): the join is given up at once rather than waiting out the offer window, and never reported as a fleet with nothing to donate; the next start decides afresh.
   - **Losing the node's own database.** A join that loses it is not reported that way either: an install that failed and whose live file could not be reopened, or an artefact installed and then not opened. (A failed install deletes the artefact it fetched before reopening the live file, so the reopen never competes with it for room.) At boot the node stops, naming both failures. While running it logs `statelog_estate_lost` at error level, naming the file, and `log_stopped` stands on every log with the error until the file opens: the node answers no tracker, page, usage or search read from its own copy until the file opens; its seats stay, and read the estate from the other data nodes. It reopens the file on its next heartbeat, since reopening asks nobody, but asks the fleet again only on the doubling interval; a join that fetched an artefact before losing the file doubles it like any failed ask, so a failure the transfer itself causes, such as a full disk, never becomes a transfer every heartbeat. If the line repeats, its error names what to fix (the disk, the file's permissions) and the node reopens on the next heartbeat after that. The file it reopens may be the artefact the failed join installed, so the reopen re-keys every domain's applier to it and wakes the snapshot loop, as a completed adoption does. An applier whose log could not be read at that moment judges the file again when it resumes; if it still refuses rows keyed to the stream the broker serves, the next heartbeat notices and a join re-keys it (`statelog_runner_not_rekeyed` says it happened).
   - **A database that can't say what it has of one log** is opened for the others. A row is damaged: the one that says how far its rows have the log, or what goes with it, which is the log's [re-anchors](#re-anchoring-a-recreated-or-restored-log), the records they left out and the oldest record the node holds back. The error names which. From that moment that log's copy is out of service: it answers nothing and takes no write (`store_unreadable`). `statelog_place_unread` names it with the error, and the node goes on trying to read the row; `log_stopped` stands once that has failed again. Its row in the positions register says that it can't tell how far its rows have that log, which holds the trim until the node has other rows or is evicted. The other nodes go by where it last stood, and by the generations that it opened on the log. `crewlet retention status` shows dashes for its place, and no node readmits it until it has other rows, with `-force` either. By that log the node judges nothing: it trims no log, so the trim's verdicts in `crewlet retention status` may be old, takes no snapshot and no [backup](backup.md), and refuses to re-anchor another log or to readmit a node. While that log is the tracker's, the knowledge base's or the chat's, the node takes on no more agents; those it has stay. **A restart doesn't repair the row**: the node starts the same way, without that log. **With another data node it repairs itself**: at the start, or once a second try at the row has failed, the node asks for a peer's snapshot (`statelog_unplaced_needs_snapshot`), which replaces the whole database. Before that it weighs what its rows may hold alone, by the furthest record of that log that they name, or that its own database, its row in the register or its own snapshot does. Where the log lost that record, or nothing tells how far the rows go, it takes none and [says so](#a-node-a-peer-re-anchored-past) (`statelog_adoption_undecided`) until somebody decides. Where it can't take one for a fault of its own, such as a full disk, `statelog_join_unable` names what to fix. **Without another data node**, stop the node, put `store.replicated_path` aside with its `-wal` and start it: it reads the logs again where they still begin at their first record. A node alone with trimmed logs [gets the database of its newest backup first](backup.md#putting-back-the-database-alone), and the logs bring what came after. Not `crewlet restore`, which replaces the logs too, so that everything since the backup is lost. Keep the database that was put aside until the node serves again. A running node keeps a database closed that can say it of no log, as one that is lost; a start opens it, with every log out of service.
   - **A database that an opening finds damaged itself stays closed**, at a start too: a broken page, which the database can't read at all, where a damaged row reads and makes no sense. Each opening first reads the three tables that say how far the rows have each log, which every log writes to, and the oldest record each log holds back. Nothing is written to a file that fails there. The start ends and says so, and is [tried again](../reference/cli.md#when-the-engine-fails). Stop the node, put `store.replicated_path` aside with its `-wal`, keep both, and start it, which gives up the usage days that only its rows hold: it takes another data node's snapshot, or reads the logs again where they still begin at their first record. A node alone with trimmed logs [gets the database of its newest backup first](backup.md#putting-back-the-database-alone). Where the error says only that the database couldn't be read, the file may be whole: look at what it names, such as the disk, and replace the file only if it stays so at each start. **No opening looks for a broken page anywhere else**, such as in a log's own tables, and none looks at a database that is already open: the read or write that meets the page fails, or ends the process inside the database. A broken page of an index can end it as it is read, in the first check too. Nothing of Crewlet's own says what to do then, since the process is gone. If it ends so again after each start, put the file aside and start as above: a new file has none of the old one's pages.
   - **A fault of the node's own before the install** (its disk refusing the copy, or on a running node without room for 1.1 times its size beside the database that its logs go on writing, its store refusing a write, the coordination store refusing the hold) ends the join at that offer rather than fetching every other one to meet it again, and is never logged against a donor. The node logs `statelog_join_unable` at error naming the fault, comes up (or stays up) on the rows it has, and asks again on the doubling interval. Fix what the line names; the next ask then adopts.
   - **After the install** the join is an adoption whatever fails next: a node whose own `statelog_adoption` row could not be advanced logs `statelog_adoption_unrecorded` at error level beside `statelog_adopted`, and serves on the artefact like any adoption.
3. If none does, the skip reason says why. Fix that first: a fleet where every node is `lagging` has an applier problem, not a snapshot problem.
4. If the fleet genuinely holds none (a single node, or every peer skipping), the path is [the database of a backup, put back alone](backup.md#putting-back-the-database-alone), and the log has to still reach the artefact's position. `crewlet retention verify --restore` tells you in advance that it does.

**A donor on a newer schema is refused before anything moves.** An artefact whose file carries a migration this binary lacks holds rows shaped by code the node does not run. The manifest lists the file's migrations, so the offer is refused from that list rather than fetched whole (the file is still held to its own list when it arrives). During a rolling upgrade that adds a migration, a node still on the older build adopts from a peer still on it, or is upgraded first.

**So is a donor whose rows hold a record this build cannot read.** Each log's manifest entry names the record fields its rows were *applied* from (kept beside the checkpoint, added in the transaction that applied each record), and a node whose build does not read one of them refuses it, since it would arrive past a record it could never apply. A build that merely *reads* a newer field does not make its snapshots unadoptable: until something publishes a record carrying it the rows hold none, and a node on the older build adopts them. [Which records an upgrade holds back](replication.md#which-records-an-upgrade-holds-back) says how a record names its fields and how each node says which it reads.

**An adoption carries the operation ledger with it.** The ledger (the table of which operations have been applied) travels inside the snapshot, so the adopted node answers a retry of anything its donor applied, and files work queued before the join like any other. The point before which the ledger may have lost rows to its thirty-day sweep (for the identity estate's sessions, their hourly one) travels with it, so the joiner answers a retry exactly as its donor would. See [Replication](replication.md#what-a-retry-is-judged-by-the-instant-its-operation-was-minted).

### A node a peer re-anchored past

When one node [re-anchors](#re-anchoring-a-recreated-or-restored-log) a log that claims identity (every log but the usage log), it opens the next generation from its own rows, and every other node's rows are then a history the log no longer continues from. Nothing on the log can bring them level, so each of those nodes adopts a snapshot from a node in the new generation, **on its own**:

- It learns of the new generation from the re-anchoring node's position row, published the moment the reanchor completes (on its next heartbeat), or sooner from the reanchor's own record arriving on its log, which stops its applier before anything of the new generation is applied.
- Until the adoption lands it refuses that domain's reads and writes as `wrong_stream`, logs `statelog_generation_passed` naming both generations, and takes its copy of that domain out of service (its seats stay, and that domain's operations go to the other data nodes), whether or not its own readings of the log look wrong. On a broker restored from an older copy, a node whose checkpoint was below the restored end sees nothing wrong, which is why the fleet's generation decides it rather than the log.
- It adopts through the join above, asking for an artefact at the new generation (the join logs `statelog_behind_a_reanchor`). Its applier is then re-keyed to the adopted checkpoint and resumes with no restart.
- The re-anchoring node wakes its snapshot loop when the reanchor completes, so it can donate as soon as its gate allows. Until some node in the new generation holds an artefact, the others ask again on the doubling interval.
- An ordinary reanchor raises no [alarm](../reference/alarms.md) on them: a peer that answers with no artefact yet, or with the one it took before the reanchor, or that is streaming to as many nodes as it will at once, needs nobody. `log_stopped` is raised where somebody has to act: no node in the new generation answered, the one that did reports its own snapshots as `failed`, `insufficient_space` or `deferred`, or as `ahead_of_log`, `log_diverged`, `read_before` or `recreated` over another of its logs (after a broker restore, every log needs its reanchor before that node can copy its estate), the peer stopped running between its reanchor's record and its position row, or this node could not install what it was offered (`statelog_join_unable`, `statelog_adoption_refused`, `statelog_estate_lost`). A snapshot covers every log, so a node that did re-anchor this log but stands at another generation of a different one that claims identity can offer nothing this node may adopt, and that raises it too. The refused reads and the standing checkpoint are that alarm's to judge meanwhile, so an ordinary reanchor raises no `read_refusals`, no `apply_lag` and, over the floor the fleet now publishes at the new generation, no `floor_unknown` either. Where the peers have answered for an hour that a snapshot is coming and offered none, `log_stopped` is raised too, and says to look at that peer (its `crewlet retention status`, its log, its disk) rather than to evict it: a very large database can take that long to copy, nothing is lost by waiting, and the alarm ends by itself with the first snapshot this node can use. A node that keeps failing to find out whether a snapshot is coming raises `log_stopped` as well, once it has failed twice in a row over more than a minute: it could not ask the fleet (`statelog_rejoin_deferred`), or a heartbeat could not read which nodes hold the new generation (`statelog_generations_unread`, `statelog_generation_holder_unread`).

**It does not adopt over rows another log lost.** An adoption replaces the whole database. So while this node's rows hold records that another log lost (they are past its end, or it holds another record at their checkpoint), or nothing tells how far the rows of a log go, at the generation the fleet runs that log at, the node asks nobody, at its boot either. It logs `statelog_adoption_undecided`, and `log_stopped` names each such log and the records only these rows may hold, and any log it couldn't ask yet: wait until none is left before you decide. The Advisor's log is often one of them, since every node writes the alarms it raises and clears there by itself: deciding against these rows of it gives up the alarms this node raised and cleared alone, and nothing the company wrote. Somebody has to choose:

- **Keep the peer's rows.** Re-anchor those logs on the peer too: this node is then passed on them as well, and adopts. Where the peer's rows end within such a log, there is nothing to re-anchor there: stop this node, evict it from another, start it, wait until it has taken the snapshot, and readmit it: that keeps the usage days only its rows hold. Or stop it, move its replicated database and the `-wal` beside it aside, and start it, which gives those days up. An eviction that only this node's rows hold has to be made again then. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held.
- **Keep this node's rows.** Stop the peer and evict it, then re-anchor here the log it re-anchored and every such log. Where this node's database can't say what its rows have of a log other than the usage log (`statelog_place_unread` names it), no such log can be re-anchored on them, and the command says so. A backup's rows can: stop the peer, whose snapshot this node would take otherwise, and this node, [put the database of this node's newest backup in place](backup.md#putting-back-the-database-alone) of the present one and the `-wal` beside it, start this node, evict the peer, re-anchor each log that this node or the eviction's answer then names (one that would give records up names them first, and goes on with `-discard`), and run the eviction again where a log refused it until then. That gives up what came after the backup and neither a log nor another node holds. Without a backup, only the peer's rows can go on. A log that was deleted and built again has [a few rules of its own](#evicting-a-peer-from-a-log-that-was-built-again).

**A node that is evicted already waits too**, over what its eviction doesn't cover. An eviction covers what the node had reported by then, and all it holds if it was made more than 40 seconds after the newest record of that. Where the register didn't say how far the node had read, it covers all that the node holds, unless the newest record of that was written after it. So this node waits over what it read later, and, where it had reported less than it held, over the rest if the eviction came within those 40 seconds. One that only a reanchor brought to this log covers nothing, unless this node had read it before. To keep the peer's rows, evict it once more, which gives up the rest. Where its database can't say how far its rows go, the 40 seconds alone count, from the latest record that anything names as read there, unless the eviction is the last record its rows name (on the identity log only while the log still holds it). After a move to a broker whose clock is behind, that takes until the clock has passed that record, or moving the database aside.

**Nor over records nobody else holds.** A node that was down can come back with records its peers never had: it wrote on until just before it stopped, or it followed another copy of the broker for a while. Positions don't show that, since a restored log gives the same ones to other records. So each data node keeps the name of every record its rows hold (position and broker instant, back to what the trim removed, and an eviction's, a readmission's and a reanchor's for good), and before it adopts over a peer's reanchor it asks whether the snapshot holds its own newest one. If no node that answers does, it keeps its rows, goes on asking, and `log_stopped` names the records. An ordinary restore, with every node equally far, needs nobody.

A node restored from a backup older than what the trim removed waits too: no peer can name that backup's newest record any more, unless it is one whose name is kept for good. No command compares the two. Where the peer never lost history of its own, none has to: the trim removed only what every data node it counted held, so the backup adds nothing to that peer, and you can keep the peer's rows. A replicated database with a living peer needs no backup: started without one, the node [takes the peer's](backup.md#what-state-exists-and-where).

To keep the peer's rows then, stop this node first, so that it writes nothing more. Then evict it from another node, start it, wait until it has taken the snapshot, and readmit it, which keeps the usage days only its rows hold; or move its replicated database and the `-wal` beside it aside, and start it, which gives those days up. Re-anchoring that log on the peer once more changes nothing. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held.

What was decided at the reanchor counts as well, and then the node asks nobody:

- **The log still holds all this node's rows do**, below the record of a reanchor whose rows went through this node's generation. That reanchor held those records or, under `-discard`, gave them up. Which generations its rows went through is in its record: each whose own opening record on that log they consumed. After two recoveries two nodes can each have opened a generation of the same number, and a node that reanchor didn't come through keeps its rows. So does one whose generation's opening record the trim had removed by then.
- **`-force`** gives up the rows of each node that the verb names, as far as the register knew them. Of one with no row there it gives up all that log holds at that moment.

A node on another branch that was not further along is in neither, so nobody decided about it: it keeps its rows and waits.

**What it does not see.** On the usage days no node asks, since a node that adopts first keeps the days the snapshot lacks and [puts them back on the log](replication.md#the-compacted-domain-each-data-nodes-day). Two kinds of days it doesn't count as lost, so another node has to put them back: those the snapshot holds but the log lost, where the donor copied its rows after its own reanchor, and those a node's rows already held from an earlier generation when it first ran a build that keeps such days. If the donor is gone for good before it has put its own back, they stay in the rows that hold them and don't reach the log. After three restores, where the copy brought back was itself taken on another branch than the one a node followed, that node skips the older records of the copy's branch without a word, until the node that counted those days publishes them again.

The usage days are exempt, as a log that claims no identity is: each data node re-anchors its own copy, so a peer ahead there is a recovery in progress, not a history this node has lost. What this node's rows hold of them that the log lost keeps no adoption waiting either. A node whose rows are on a deleted usage log, while the trim has removed records of the rebuilt one, some may have aged out of it, or nobody can tell (the trim's row is missing, damaged or written anew), adopts a peer's snapshot: re-anchoring it would follow the log from its first record and leave out what was removed before. The same holds for rows from before a restore of that log, once a trim has removed records written to it since. A node that was away since before the restore notices it too where a trim has removed every record that would show it: the trim states when the newest record it removed was stored, and rows past it that never held one so new are from before the restore. One case it cannot see, and what to do about it, is under [after a restore](#a-node-that-was-away-since-before-a-restore). Where no peer has a snapshot to give, the node comes up on its own rows. Where `crewlet retention status` there says `wrong_stream` for the log, `crewlet retention reanchor -stream NAME -confirm <created_at> -force` goes on without those records. Otherwise there is nothing to re-anchor, and the node goes on without them by itself. Where nothing was removed it re-anchors and keeps its rows, which may be the only copy of a day. An adoption makes the node publish every usage day its event log holds again. Any other day that the snapshot lacks and this node's rows hold, as one of a node that is gone, is kept first and [put back on the log](replication.md#the-compacted-domain-each-data-nodes-day). And a snapshot is adopted whatever generation it holds of that log; one from before a restore is followed from the first record written since.

**If the node that re-anchored is gone for good** (decommissioned, or its disk lost, before any peer adopted from it), nothing can donate the new generation: its history was on that one machine. Every other node keeps refusing the domain and asking for a donor, raises the `log_stopped` [alarm](../reference/alarms.md) once nothing answers, and a reanchor on any of them refuses, naming the peer that "has already re-anchored"; force does not override that, because while the peer might come back its rows are the fleet's history. The three exceptions are logs that take no eviction from the node left behind: [one that was built again and lost its first records](#evicting-a-peer-from-a-log-that-was-built-again), one that begins past the next record that node's rows would read (an empty database's on any trimmed log), and [one that a restore left behind that node's rows](#a-restored-log-that-ends-before-the-last-nodes-rows). The remedy is to say it will not come back:

```
crewlet retention evict node-4 -confirm node-4
crewlet retention reanchor -stream CREWLET_TRACKER_LOG
```

1. **Ask what that gives up**, before you evict: the second command without `-confirm` changes nothing. The eviction is your consent, so nobody asks about it afterwards. The answer names two things:
   - the records that the log holds and that become void;
   - the records that the log lost and that peer's rows hold. It says "gives up" where by the positions register no node that stays holds them, and "may give up" where nobody can tell. That is so too where the positions register has no row of a node that the log shows, as after a restore: the register can lack others as well. It is so as well where a node that holds them was evicted in a later generation that nobody who stays goes on in, since skipping that one undoes the eviction. Where a node that stays is shown to hold them it names none, as they're kept there. A node without a row in that register can hold such records all the same, also one that wrote on the log before. A row goes only with a restore of the coordination store: after one, start once every data node that still runs or can be started, before you evict any. **A node whose last report is older than what it read** isn't seen to hold that either, as one that went down right after reading it. So start a node that is down, where you can, and wait until its `AT` in `crewlet retention status`, the time of its last report, is later than its start before you evict another one. It reports every ten seconds while the register can be written.

   The eviction counts on every log. So the answer also names each other log on which that peer went further or holds what the log lost: ask there too.

   **Evict nodes one after the other, and read each answer before the next**: of two evicted at the same moment, both answers can miss what only the two of them held.
2. **Evict the peer**, from any remaining node. The eviction is the one write a node the peer re-anchored past still makes, so it lands even though that node refuses everything else. The command reports the stranded logs as `pending`, because the node's applier is stopped and applies the record only after step 4. It is refused as `evicted` where that log already held an eviction of the node you run it on from before the peer's move, since no node would apply the record: run it on another remaining node. It is refused as `below_floor` where the trim has removed records this node never read, since an eviction of this node can be among them: run it on a node that is further along.
3. From then on an evicted node's position row, and any trim floor it published, counts toward neither the generation the fleet is on nor the reanchor guards. Every data node reads the peer's standing off the log itself (a stranded node's applier never reaches the eviction record), so the nodes stop asking for a donor at the peer's generation. **An eviction lets a node go past the peer only while the peer is as it was when you evicted it.** If it went on since (it consumed or wrote a record, re-anchored, or somebody readmitted it), it may have told somebody that a write is `applied`. So it counts again for the reanchor, which names it and says that its eviction doesn't let this node past. If its rows go on, readmit it and adopt them. The node it left behind can do that too: it judges the peer by the generation that is open on the log, not by its own rows. If it's to go for good, stop it and evict it again, without the earlier `-op-id`. A peer in this node's own generation or an earlier one counts again the same way where it read on after its eviction and the log lost that since, through a restore or because it was deleted and built again. A node whose rows reach past the end of the restored log can write neither record. Then readmit the peer on a node that isn't evicted and follows the log, or on a new data node with an empty database. Or stop the peer and re-anchor with `-force`, which gives it up.
4. **Re-anchor the most caught-up remaining node.** Where this node's rows had read just what the peer's had when it re-anchored, nothing is lost by going on there: `reanchor` names the `replaced` case, opens no generation, and keeps what was written in the peer's, [its evictions included](#going-on-in-an-evicted-peers-generation). Evicting a peer is your consent to lose what only that peer had, what it wrote before the eviction too. It is no consent to lose what this node had read itself. So where this node itself stood in the peer's generation and its database was [replaced since](#after-this-nodes-database-was-replaced), the case is `replaced` too: the verb asks for `-force`, and then opens the next generation **over** the peer's, which keeps what the log holds of it. This node's row in the positions register says where it stood. Where its database went only after the eviction, it had held the same rows as the peer, and [the verb asks about those too](#after-this-nodes-database-was-replaced). A node that has no row there isn't asked, and neither is one whose row an older version wrote. Otherwise the verb names the `abandoned` case: the log is the one these rows are keyed to and still holds everything they are missing, but it continues in a generation only the evicted peer held. The reanchor opens the generation **after** the peer's (its number was used, and its record holds that generation's subject) and follows the log from this node's own checkpoint. Every record written in the generation it skips is **void**: consumed, applied into no row, because it was decided from rows nobody holds. The answer says how many the evicted peer wrote (`void_of_evicted`), those from before its eviction too, and names the peer (`void_writers`) and the newest (`newest_void`). Records other nodes wrote in this node's own generation before learning of the peer's move are kept. While that peer's row in the positions register can't be read, nobody can say how far it had read, and the verb names it: start the peer once, which writes its row again, and re-run. If the peer runs already, it is a newer build: upgrade this node. `-force` goes past it by what this node last read of that row, but not where the log holds the record with which that peer opened the generation. Run it on the node whose refusal names the reanchor: one that never read that row serves the log, and answers that there is nothing to re-anchor.
5. Every other node then adopts from the re-anchored one, as above. Until then a node that needs a snapshot takes none: where the evicted peer published a trim floor at its generation, every copy from before the reanchor is refused before it is transferred.

#### Going on in an evicted peer's generation

What the peer decided in its generation stands for whoever goes on there, and so do the evictions it made. The answer names each node that they keep out (`evicted`: the `node`, `by` whom, and the `seq` of the record). To take one back, let it take this node's snapshot and [readmit it](#eviction) then: `crewlet retention readmit node-3 -confirm node-3`.

A node that was itself evicted after the others went on can be the one that re-anchors. Its new generation counts it again on that log, and the other logs go on refusing what it writes: the answer names them (`still_evicted`) and the readmission that ends it.

Such a node may have written on after it was evicted, and answered `applied` for that. So may one that hadn't read of the generation yet, on a log restored from an older copy. No node in that generation applies those records. The verb counts them before it goes on, says how many there are, who wrote them and which is the newest, and refuses. `-discard` gives them up for good. Going on writes nothing to the log, so this node's own log (`reanchored`, `statelog_reanchored`) is the only record of who gave them up: keep the answer. Do again afterwards what they had written, once that node is readmitted.

#### Evicting a peer from a log that was built again

On a log that was deleted and rebuilt, the rows of a node left behind are keyed to the deleted log. They can still be the ones worth keeping (it may have re-anchored the deleted log before), and going on with them gives up what only the peer's rows hold:

1. Stop every node that stands at the new generation, and evict it from the node left behind: `crewlet retention evict node-4 -confirm node-4`. Evictions and readmissions are the only writes that node still makes on the new log. The command reports that log as `pending`: the eviction is on it, a reanchor here goes by it [as long as the peer stays as it was](#a-node-a-peer-re-anchored-past), and this node applies it once step 2 is done.
2. Re-anchor here every log this node refuses.

**The first reanchor of the new log carries the evictions of the deleted one**, inside the record it writes. From then on the new log alone says who is evicted, to every node and in every status, whatever a node's own rows hold:

- **A node that was evicted on the deleted log stays evicted**, even if it was away and never read that. It is told that it "was evicted before" the log was deleted, evicts nobody and re-anchors nothing. The way back is a readmission on a node that isn't evicted there: `crewlet retention readmit node-4 -confirm node-4`.
- **A node that was readmitted on the deleted log counts**, unless the node that re-anchored had missed that. Then it is evicted and stops, and the same readmission brings it back. What it was told is `applied` or `pending` on the new log is kept.

A node on an older build can't read a record that holds a field it doesn't know, and would stop at it. A generation record says which rows it was opened over, and who is evicted. So a reanchor is refused while a node that counts runs a build that can't read one of the two, or hasn't said what its build reads: **during a rolling upgrade, a reanchor waits until the last node is upgraded.** Upgrade that node, or evict it if it's gone for good. `-force` goes on without it, and it stops there until it's upgraded. Where the node you run it on can evict nobody yet (the log lost its first records, or a restore left it behind that node's rows), a node that's gone for good is evicted after the reanchor: run that with `-force` first.

The eviction is refused as `evicted` where the new log holds an eviction of this node, by the peer, by another node left behind or carried from the deleted log, since no node on that log would apply what this one writes. The answer says who made it and where. Run it on a node that isn't evicted on that log, or, if there is none, on a data node started under another id with an empty database.

**A node left alone that an evicted node evicted.** The node that re-anchored may have evicted a third one, which hadn't read that yet and evicted yours. The nodes at the new generation don't count that eviction. A node left behind them does, since going past them makes void what evicted the third one. So its own evictions let it past nobody, and its reanchor says who evicted it and where, on this log or on one a restore shortened. If no node at the new generation is left:

1. Start a data node under another id with an empty database. It gets its state from the log, or takes your node's snapshot where the log lost its beginning.
2. If it comes to stand at the new generation, your node takes its snapshot. That gives up what only your node's rows hold.
3. If it stops where your node did, readmit your node on it (with `-force` where the refusal names that), evict on your node the ones that are gone, and re-anchor there. That gives up what only their rows hold.

Between two nodes, the first record on the new log decides, whether both are left behind or one has re-anchored it. The one it evicts is told that its own record applies nowhere, or that its reanchor stops there with nothing committed.

**The new log lost its first records too.** Once a trim removed them, nobody can tell whether the node that wrote an eviction was evicted itself before that. So the eviction releases nobody, the peer counts, and a new one from a node left behind is refused as `wrong_stream`. If a node at the new generation is left, start it, and this node takes its snapshot. If none is, stop the peer and re-anchor here with `-force`, and with `-discard` too where the refusal then names records the peer wrote there. `-force` is asked for where nobody re-anchored that log yet too: an eviction of this node can be among the records the trim took. **It is safe once no other node counts on the new log.** `crewlet retention status` shows that, in the `LAG` column of that log: a node that reads `left gen N` holds rows of the deleted log alone, and any other value, a dash too, is a node to start or ask about rather than to go past. A node that has no row isn't listed, so ask as well whether one ever ran on the new log and is only stopped. The flag gives up everything only the peer's rows hold, including what it told its clients is applied. It goes past every peer that has re-anchored the log by the time it runs, also one that did after the refusal you read, so stop them all first. The answer names each one it went past. The peer takes this node's snapshot when it comes back. Where the refusal says that this node then applies an old eviction of the peer, readmit it first.

The node you run it on counts afterwards, even if the new log or its own rows hold an eviction of it. The other evictions its rows brought from the deleted log go on, unless a generation record still on the new log says who is evicted. A node that was readmitted only in the records the trim took is evicted again: readmit it.

**The peer stands further on the deleted log.** Such a peer re-anchored that log before it was deleted, and nothing on the new one. Where a log was deleted more than once, the peer whose rows are of the one built later is further, whatever the generation numbers say, since they start again on each. The refusal and the status before it name that peer, and there is nothing to evict: re-anchor the logs on the peer first. The node left behind then adopts by itself or, where its rows hold what the peer's lack, keeps them and [waits for your decision](#a-node-a-peer-re-anchored-past) (`undecided_rebuilt`). Where its own number is no lower than the one the peer opens, it doesn't: stop it, move its database and the `-wal` beside it aside, and start it, as the refusal then says. That gives up what only its rows hold, its usage days too. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. Only if the peer is gone for good evict it, as above. A new log that lost its first records takes no eviction from this node: if no other node is left that can evict the peer there, stop it and re-anchor here with `-force`, as the refusal then says.

Two nodes that re-anchor one rebuilt log at the same moment can open different generations. If the lower one's record stood first, the higher one refuses, names the other, and commits nothing: evict one of the two as the refusal says or, on a log that lost its first records, stop the other node and run it again with `-force`, which goes past every node the refusal names. If the higher one's stood first, it goes on, and the lower one is passed and adopts from it.

A log built again counts its generations from 1 again. A position from the deleted log is therefore past nothing on the new one, whatever its number: it stops no node there, `crewlet retention status` shows it as `left`, a readmission is refused on it without `-force`, and a node with such rows neither trims the new log nor publishes a floor for it.

#### A restored log that ends before the last node's rows

A broker restored from an older copy can hold less than a node's rows do. If a peer re-anchored that log and is then gone for good, a node whose rows end past the log can neither adopt nor evict: it answers for records the log doesn't hold, so every write of its own is refused as `wrong_stream`. The refusal of its reanchor says what to do:

1. **If another node that counts is up**, evict the peer there and re-run here. If the peer or another node of its generation is up, keep its rows instead: this node takes its snapshot.
2. **If no other node is left, or those that are refuse the eviction too**, stop the peer and run the reanchor here with `-force`, and with `-discard` too where the refusal then names records the peer wrote there. It goes past each peer the refusal names, and any that went missing since, and opens the generation after theirs.

That gives up what only the peer's rows hold, and what was answered from them as `applied`. A peer that comes back later finds a newer generation than its own: it stops writing and takes this node's snapshot. It is never the other way round, and the two never both write. What this node's rows hold past the end of the restored log stays.

What the evicted peer applied that nobody else did (the tail it re-anchored from, anything written in its generation) is lost with its disk; the reanchor keeps everything else.

**The refusal says which remedy applies**, and again as that changes. While a live peer holds the new generation, or nothing yet shows none does, it names the adoption and, where no snapshot comes, the reanchor here. Without `-confirm` that only says what comes first, which can be the eviction above: ask it before you evict any node. Once the only nodes that held that generation are evicted (the record's writer is, or no un-evicted peer's row or trim floor stands at it) it names the reanchor alone, since no snapshot is left to adopt. Every heartbeat judges this again, so a peer evicted after the refusal began, or readmitted, moves it (a beat that could not read whether the writer is evicted or still running logs `statelog_generation_holder_unread` and leaves it as it was). A record opening the next generation that **this node's own** reanchor appended before it failed (the command gave up, or the node restarted part-way) is refused naming that: nothing is adopted, and running the same `reanchor` again completes it from that record.

**`rejoin_window`** (default 30 m) is your budget for a node to become a complete replica. `crewlet retention status` prints this node's store size, the projected join against a conservative profile, and the window, so a fleet whose store has outgrown its window says so before an incident does.

It is also a term of every data node's **startup probe** in a fleet of more than one. A join at boot runs inside the node's recovery, before `/health` turns `200`, so a probe that allows the store's recovery and not the window kills a joining node partway through its transfer, and the next boot restarts it from the first byte. Size the probe as [Sizing the startup probe](deployment.md#sizing-the-startup-probe) says, and raise it with the window. A lone data node never transfers, so its probe needs no such term. While a join runs, `statelog_join_progress` every ten seconds says how far it has got and at what rate, which checks a window against this fleet's own disks and network rather than the projection. A node whose starts take longer than the window together raises [`node_failing`](fleet.md#a-node-that-should-run-and-doesnt) on the others.

## Eviction

An absent node pins the `applied` term for ever: its position never advances, so nothing above it can be deleted. That is deliberate (a node coming back needs those records); an eviction ends it for a node that is not. [Removing a node](fleet.md#removing-a-node) makes it last of all, so make it by itself only where you are asked to, as in [re-anchoring a log](#re-anchoring-a-recreated-or-restored-log). The alarm `node_gone` names a node that has said nothing [for ten minutes](fleet.md#a-node-that-should-run-and-doesnt).

```
crewlet retention evict node-4 -confirm node-4
```

**It can give up rows only that node holds.** Back with its files, the node takes a peer's snapshot where a [peer re-anchored past it](#a-node-a-peer-re-anchored-past), and the snapshot replaces its whole database. That goes over records only it holds too, if it held them when it was evicted. For what it read since, or once it is readmitted, [it waits](#a-node-a-peer-re-anchored-past). Until a peer offers a snapshot it keeps every row. The usage days its own event log holds it publishes again afterwards.

**Ask what it gives up first**: the same command without `-confirm`, which writes nothing. It names, log by log, the records that go with the node, and says "No log is known to lose anything by it" only where it could read them all. Where the node you ask can re-anchor a log only once the other is evicted, it also names what that re-anchor gives up of what the log holds. The eviction itself doesn't take that, and another node may answer differently. The dashboard's dialog says the same before you confirm. **Ask again before each one** where you evict several: each answer counts on every node that isn't evicted yet, by its last report. So first start a node that is down, where you can, and wait until its `AT` in `crewlet retention status` is later than its start: what it read just before it went down isn't in the report from before. **Ask before you [remove a node](fleet.md#removing-a-node) too**: that evicts it, and doesn't name what a log lost and only this node's rows still hold.

It also stops an absent node's position counting anywhere else: an evicted node's row, and any trim floor it published, counts toward neither the generation the fleet is on nor a reanchor's guards, which releases a fleet stranded by a node that re-anchored and then vanished ([a node a peer re-anchored past](#a-node-a-peer-re-anchored-past)). The row itself stays for the life of the deployment: a readmission is judged by it, and a node id can be readmitted whenever it is evicted. The register therefore holds one row per node id ever configured (a machine rebuilt under its old id writes over its old row; only an id that nothing runs under again leaves one behind). The node's **backup** does not stay: once the eviction has taken effect on every log that counts nodes, the trim's next tick forgets the node's newest backup point, so under `backup_floor: engine` no log is trimmed against a copy on a host the fleet has let go, and [`GET /backups`](../reference/api-endpoints.md#get-backups) stops listing it. A log that copy alone covered blocks on the `backup_floor` term, and raises `backup_age`, until a live node backs up; a node readmitted later records its next backup afresh.

The trim counts nodes **per log**, so an eviction is a record on every log but one. The usage log, which claims no identity, carries none of its own: it counts a node until it is evicted on **every** other log, past the fence window on each. A node that one log still counts may come back, with usage days only it holds. A log a newer build adds holds no eviction from before it existed, so a node evicted earlier counts again on the usage log, and the trim can name it: evict it once more. Every node running the state log can make the gesture, whichever backends the company uses: every data node runs every one of those logs, even a company on an external tracker or a vendor's chat.

**The node you run the gesture on writes every log itself**: every data node holds the whole estate, so one gesture on any data node reaches every log. A readmission is **judged** on every log before any is written, against the bound a write fence holds a node to (the published floor and the log's first surviving sequence), at the generation that is open on the log. An input it cannot read (the positions register, a floor, a log's first sequence) refuses the readmission rather than passing it unjudged: `readmission_unjudged`, with nothing written. So does a log the fleet re-anchored where this node hasn't applied that yet and the log no longer shows it. The same gesture, once the read answers or through another node, finishes it. Where the input is this node's own database, which can't say what its rows have of a log, no wait helps: ask another data node, and mend this one as the alarm `log_stopped` says.

It is **judged once, before anything is written**: a node that still runs or comes back is refused, because an eviction would drop everything it writes and take its copies of the logs it is evicted from out of service. That is one that holds a live presence lease, and one that is [away](fleet.md#restarting-or-draining-a-node) and wasn't stopped: a drained node runs on without a lease, and one that restarts comes back, as does one that can't run its engine unless it was [removed](fleet.md#removing-a-node). [Stop it](fleet.md#stopping-a-node-and-starting-it-again) if it still runs, and wait for its `LIVE` column in `crewlet retention status` to read `stopped`, or `no` for one its machine stopped; `-force` overrides the refusal for a node that won't stop, or that isn't coming back. A refusal writes nothing to any log. If this node can't read which nodes are live or away (a coordination fault), the eviction is refused as one nobody could judge, and says so; `-force` takes it past that too, and the node's log records that the eviction was forced unjudged. A node id no node could run under (the [`node.id`](../concepts/configuration.md#nodeid) rule: alphanumeric first, then letters, digits, `.`, `_` or `-`, at most 64 characters) is refused before anything is judged.

Past the judgement the record goes to every log at once, and each answers on its own line with the [three-valued outcome](replication.md#a-write-has-three-outcomes) every write has (`applied`, `pending` or `unknown`) or `not written` with the reason that stopped that log. Where the node had read a record that a log doesn't hold, that log's line names it: it is given up with the eviction. The line also names what the log lost and no node that stays is shown to hold, whatever record the evicted node ends on, or says that this couldn't be read in time. Records missing from between two that the log holds aren't in it: where this node waits for them, that log [refuses the eviction until you name them](#evicting-from-a-node-that-stands-at-a-record). A log that refuses gives up nothing. What the node had read is known by the node's own report in the positions register, so the answer says when the node wrote it, that there is none, or that it couldn't be read. After a restore the register is the copy's too, and a node that hasn't started since has an old report or none. A log that answered holds its record whatever the others did, and the gesture runs to its end **whatever happens to the command**: once the first record is about to be written the node finishes under its own budget (thirty seconds for the logs), so a dropped connection or a client timeout does not leave the node evicted on one log and counted on another.

When **not every log holds it**, the command exits non-zero and under each unfinished log prints what to do. Where running the gesture again can finish that log (an `unknown` outcome, a node still catching up, a lost race) it prints the command: the same one with `-op-id <id>` (and `-force` if the first run had it). Each log's record is published under an id derived from the gesture's, its sign, the log and the node, and each log's snapshot reads that id's [ledger row](replication.md#what-a-retry-is-judged-by-the-instant-its-operation-was-minted) before anything is decided, judging it against the node's own row in the same transaction: a log whose record is already the gate in force answers at the position it already has, and only a missing log is written, even through a node whose applier had not reached the first record yet, and however long after the first run the retry comes. A fresh id would be a second gesture rather than this one finished. The command mints the id **before** it asks, in the engine's own grammar carrying its instant (the node refuses an id that carries none), so a gesture the node never answered (connection dropped, wait ran out, or what came back was not the node's own answer: a proxy's 504 page, any status with no engine error code, a 200 cut off part way) still prints the `-op-id` that finishes it.

Where running it again **cannot** finish a log straight away, it says what has to happen first, and in every case but two the gesture survives that remedy, so it prints the same `-op-id` to finish it with afterwards. A fresh id there would be a second gesture: every log already holding the first one's record would be written again, its eviction re-dated and its fence window restarted, and the first id would answer `superseded` to anyone finishing it.

- `log_full`: that log is full to its broker ceiling, past even the [reserve kept for gate records](#the-gate-reserve), so no retry makes room: [raise its ceiling](#changing-a-logs-ceiling), then run the gesture again with the same `-op-id`. A log full only for ordinary writes does not refuse an eviction at all.
- `evicted`: the node you ran it on is itself evicted and writes nothing: run the gesture, under the same `-op-id`, through a node the fleet still counts (`-api`). Where the hint says the **gesture's record** on that log landed and applies nowhere, the log holds the operation id for its duplicate window (two minutes) from when it landed: the same `-op-id` sent sooner, through any node, is collapsed onto that record and answered `evicted` again, so wait out the window first. A fresh id is not the way round it, for the reason above. Where the hint instead names **another operation's** record (the newest on that log's subject when the gesture's answer was lost, which may be a healthy peer's), the refusal is only about the node you ran it on: run the gesture through another node at once, and if this node's own record did land, that node answers with the copy case below.
- `abandoned`: the node you ran it on wrote that log's record in a generation a reanchor abandoned, so it landed and applies nowhere. The log holds the operation id for its duplicate window (two minutes) from when it landed: once that has passed, run the gesture, under the same `-op-id`, through a node on the log's current generation (`-api`).
- **Another node's copy**: `evicted` or `abandoned`, with a hint naming another node as the writer of the record at that position. The `-op-id` you sent had already been written under by that node (you ran the gesture through it first, and by the time its record landed it had been evicted, or it wrote in a generation a reanchor abandoned), and the node you ran it on this time had its append collapsed onto that node's record, which applies nowhere. The refusal is about that node, not this one, which was counted when it tried: once the duplicate window (two minutes from when the record landed) has passed, run the gesture again with the same `-op-id` through the same node.
- `unknown` that **this node cannot tell**: its operation ledger may have lost the row the operation needs, because the id was minted before the ledger's sweep reached it. The node published nothing and answers the same gesture the same way every time, so it is not offered as a retry: run it, under the same `-op-id`, through a node whose ledger reaches back that far (`-api`). The dashboard says the same and sends you to another node's dashboard.
- `wrong_stream`: this node's rows are not this log's history: [re-anchor it](#re-anchoring-a-recreated-or-restored-log) first, then run the gesture again with the same `-op-id`. A log that was deleted and built again takes the gesture before that ([what it answers](#evicting-a-peer-from-a-log-that-was-built-again)), and refuses it only where its first records are gone: the hint then sends it to another node.

- `name_record`: this node can't read a record that the decision needs, or stands at one it can't get past. Look at what the line says first, then run the gesture again with the same `-op-id` and `-past <record>` for each record it lists ([evicting from a node that stands at a record](#evicting-from-a-node-that-stands-at-a-record)).

The two where the operation itself is over, and a new gesture is the only way on:

- `superseded`: the operation's record landed and a later gate record on the same node has undone it since (an eviction retried after a readmission took the node back), or the evicted node, which stands past this one, has gone on since, so that the eviction no longer lets this one past it. Run a new gesture, without `-op-id`, if the node should change again.
- `op_reused`: the operation id already names a record on another object: run the gesture without `-op-id`.

What to do about each log comes from the node as an **action** (the same gesture again, a new one, force, another node, a reanchor, a larger ceiling, a wait, a restore or a record to name; [the full set](../reference/api-endpoints.md#the-three-retention-gestures-that-write)) beside a sentence that names no flag, and the command prints each action as the flags it has. The dashboard renders the same actions as its own controls.

### Evicting from a node that stands at a record

Some records stop every data node that reads the log in order, and `log_stopped` names them: one not signed by this fleet, one no build can read, an eviction signed under a key this node doesn't hold, one the log lost, or one that builds on a row nobody has. A node that stands at one never comes to what lies above it, so it decides an eviction or a readmission **by the log itself**: who is evicted by the log's own records, up to its end. The record lands only where nothing newer about that node is on the log.

Such a gesture ends `pending` on that log, and its line says which record this node stands at. Every node that reads that far applies it in its place, and this one does once it gets past. The trim and every later decision made here count the node as evicted from the moment the record is on the log. The trim leaves it out after the same fence window as anywhere, and goes on waiting for the node that stands at the record.

It refuses with `name_record`, writing nothing, where a person has to look first:

- **A record about who is evicted can't be read.** It may have taken its node back. Where its key is missing in `secrets.keys`, put the key back instead. While it stands, this node can't say whether the log evicts the node it is about: the trim goes on counting that one, and a reanchor or an adoption that has to know is refused. That ends once that node is evicted or readmitted past it, since the newer record says where it stands. Where the line says that it is about the node you run this on, go to another data node. A record that opened a generation leaves every node unknown, and nothing ends that: each later eviction asks for it again, the trim leaves nobody out, and this node neither re-anchors the log nor adopts another's copy over rows that only it may hold.
- **The node you evict had read past the record**, or how far it had read can't be told, as of one whose row in the positions register is missing or can't be read. Its database may be the only one that gets the log past it, and no node takes the copy of an evicted one. Start that node again if you can.
- **The log lost the record**, and no other node is known to have applied it. What a node says of how far it had read is some beats old, so the one you evict may be the only one that holds what was lost.
- **The record builds on a row this node doesn't hold.** Nothing on this node tells whether nobody ever had that row, or its own database lost it, so the evicted node's database may be the last that holds it. Where another data node is past that record, run the gesture there instead.
- **You evict the node you run it on.** Nothing it writes counts after that, so nobody can take that back from there.

To go on all the same, run the gesture again with the same `-op-id` and name each record the line lists, as it is written there. Every record about who is evicted that can't be read has to be named, whichever node it is about. Each answer lists the ones you named before too:

```
crewlet retention evict node-4 -confirm node-4 -op-id <id> -past CREWLET_CHAT_LOG@0:918
```

The eviction record keeps what was named, for whoever reads the log later. Keep the evicted node's database. A name is a place on the log, so after a restore, which can put another record there, start a new gesture and don't reuse an old command.

[Removing a node](fleet.md#removing-a-node) never names a record. At such a log it says which one waits and gives the whole eviction command. A node that stands at a record sees to no removal, so the removal ends once a data node that isn't stuck there takes it on.

A readmission is judged before it is written, by every record that opened a generation. Where one of those can't be read it stays `readmission_unjudged`, whatever you name.

**No command gets a log past such a record yet.** Until then keep what there is:

- Don't evict the node that stands at it: the trim waits for that node, which keeps the record and all after it on the log.
- Don't delete the log or restore another copy over it. That loses everything written after the record.
- Copy each data node's databases with their `-wal` files while that node is stopped.

### From the dashboard

**Settings › Backups & retention** offers **Readmit…** on a node row its logs
hold evicted and **Evict…** on every other, but for a node that somebody
[removed](fleet.md#removing-a-node): its row opens its page, where it is had back
whole. The dialog is the same gesture as
the command and answers the same way: one row per log with its outcome and
position (none for `unknown`), or the reason it was not written and what to do.

- The dialog **mints the operation id in the browser before its first
  request**, in the engine's grammar and on the browser's clock, and keeps it
  for the whole gesture. A request that timed out or dropped still holds the
  id: the dialog waits a minute, past the fifty seconds the node takes at most
  to answer (twenty to judge, thirty to write every log), then offers
  **Finish this gesture**, which resends the same request under the same id and
  reads every log's answer. It does the same for an answer the node did not
  write: a reverse proxy's 504 page, any status with no engine error code, or a
  200 cut off part way. Only a refusal carrying the engine's own code is read as
  one.
- Where the same gesture can finish a log (`unknown`, a lost race, a node
  catching up), **Finish** sends it again under the same id, with force carried
  over if the gesture used it.
- Where a log needs something done first, **Finish** stays for once it is done:
  a full log (`log_full`) needs a larger ceiling and one this node's rows are
  not of (`wrong_stream`) a re-anchor (no control here; each names its command). A node
  that is itself evicted (`evicted`) cannot write, so finish from the dashboard
  of a node the fleet still counts, under the same id: **Finish a gesture
  started elsewhere** takes it and stays on the form until something answers (a
  refused id can be corrected and is not taken up as the gesture's own). The
  same goes for an `unknown` this node cannot tell about. Always finish under
  the gesture's own id; a fresh one would rewrite every log that already holds
  the record and re-date each eviction.
- Only an operation no request can finish (`superseded`, `op_reused`) offers
  **Start a new gesture** instead of Finish.
- Closing the dialog does not lose the gesture: reopening it for the same node
  and sign offers **Finish**, and a node whose last eviction did not reach every
  log reads **Finish eviction…** on its row. A gesture that **did** reach every
  log is kept until the report shows it: the screen re-asks the report as soon
  as the answer arrives, and meanwhile the row reads **Eviction sent…** (or
  **Readmission sent…**) and reopens that answer, never a fresh gesture that
  would write a second record on every log. It is let go once the node serving
  the report has applied every record the gesture wrote and the report still
  disagrees (say, somebody readmitted the node from the command line); that is
  a later change, and the row offers the gesture the node's current state calls
  for. Not while that node could not read its evictions: such a log shows every
  node as not evicted (the report marks its row `evictions_unreadable`, and the
  screen says so above the node block), so the gesture stays until a report
  whose evictions were read.
- A refused **Finish** (it re-runs the judgement, so a coordination fault or a
  node still catching up can refuse it) wrote nothing. The
  gesture's earlier answer stays on screen beside the refusal, with its
  operation id, **Finish**, and **Force eviction** where the refusal offers it.
  A Finish nobody answered keeps that answer below its **No answer** notice.
- A node holding a live presence lease is marked **live** beside **Evict…**, one
  that is away with what it does (**drained**, **restarting**, **stopped**), and the
  eviction of either is refused unless it was stopped. That refusal, and the one where nobody could
  tell, offers **Force eviction** behind a second typed confirmation; it sends
  `force=true` and carries it into every Finish of that gesture.

It prints the watermark before and after, and the instant the eviction takes
effect. **The evicted node stays counted for about a minute** on each log after
that log's record lands, so a live node has read its own tombstone before the
trim passes it. `crewlet retention status` shows the node as evicted only once
every log holds its tombstone, and dates it from the latest.

The worst case for that window is **zero**: a node three heartbeats late reads
its tombstone exactly when the trim may pass it. So the window is a
convenience. The safety property is each log's applier's **eviction gate**: it
drops an evicted node's records on that log wherever they land, depends only on
the log's own order, and holds when coordination cannot be reached.

Readmission is the inverse commit on every one of those logs, not a delete, so
the whole history survives a replay:

```
crewlet retention readmit node-4 -confirm node-4
```

A node that was [removed](fleet.md#removing-a-node) is had back with `crewlet fleet
readmit`, which makes this gesture once the node has caught up. It is refused here.

**An evicted node can't readmit itself.** Where it is the only one left, add a new
node beside it, under an id of its own and with an empty database: it takes what
the evicted one holds, and goes on with the company. That needs a stream both can
reach: an external NATS server, or a cluster of embedded members that still has its
majority. The only one left of three has none, and its cluster takes no new member in.

It is **refused while the node is below a trim floor**, and the refusal prints
its position beside the floor. Readmitting a node the floor has passed
(typically a machine still switched off) makes the trim count it again, putting
back the pin the eviction lifted while the node is missing records the log has
lost or may lose. Nothing forces that one.

It is **refused as well while the node's rows are of an earlier generation** of a
log, or of a log that was deleted. There are two ways on, and the refusal names
both:

- **Let it take a snapshot, and readmit it then.** Start it: it takes the snapshot
  of a node that is at the log's current generation, though it is evicted. That
  gives up what only its own rows hold. If it had read on after its eviction, it
  [waits](#a-node-a-peer-re-anchored-past) instead, and `log_stopped` says so: evict it
  once more.
- **Keep what only its rows hold.** An evicted node re-anchors nothing, so where it
  was evicted before the others went on, it has to be readmitted first:

  ```
  crewlet retention readmit node-4 -confirm node-4 -force
  ```

  That changes no node's rows. Re-anchor the log on node-4 then: `crewlet retention
  reanchor` there names what its rows would put in place of the others', and gives
  that up only under its own flags.

A node stands on each log by itself, and the flag goes past all of them at once. So the
refusal names every log it would go past, with what that costs there, the dearest first.
The answer of a forced readmission says the same, and which log to re-anchor next.

**After a second restore the log may have lost the node's generation.** Say node-4
re-anchored after the first restore, and the second one took that record from the log
again. The nodes at the older generation run on, and node-4 can be readmitted there with
`-force` too, **as long as nobody who counts stands in a later generation**. The refusal names the
price first:

- The node you ask and every other that follows the log **stop on it and take no work**
  until node-4 has gone on. Re-anchor the log on node-4 right after the readmission. The
  others take its snapshot then. Every answer that prints the forced command for such a
  node says so beside it. Where node-4 is to take a snapshot first, the answer prints the
  command without the flag: forced before that, it would stop them for nothing.
- **What was written on the log since the restore is given up**, if there is any: node-4
  asks about it, names it, and goes on only with `-discard`.
- If node-4 doesn't come back, evict it again and re-anchor the log on the node you ask.

**Once another node has gone past its generation, the flag is refused for as long as that
one counts**, running or stopped, whichever node you ask. The log then stands in a
generation that was opened over rows which never stood in node-4's, and node-4 going on
from its own would void what the others wrote there. The refusal names two ways:

- **Without node-4's rows.** Stop it, move its replicated database and the `-wal` file
  beside it aside, and keep both: what only its rows held is in no node's rows after that,
  and the newest of it may be in the `-wal` alone. Start it again, let it take a snapshot,
  and readmit it then. That gives up the usage days that only its rows hold and its own
  event log no longer has.
- **With them, where every node that went past it is gone for good.** Evict those first, on
  a node that didn't go past it, or on a new data node with an empty database where there is
  none. Then readmit node-4 there with `-force`, and re-anchor the log on node-4, which names
  the flags it takes: `-discard` where a restore took the record of its generation. What was
  written in the generations after node-4's is given up for good.

**The same holds where a restore took that one's generation from the log as well.** Then the
log shows neither, and the nodes that follow it are at an older one. Re-anchor the log on
the node that is further on, or evict it if it's gone for good.

**The generation that node-4 itself opened counts, also where its row in the positions
register is from before that, or gone**, as in a register restored from a copy: the log
holds the record it opened that one with. A row that says node-4 had read that far counts
as it stands: its database was put back since. Where a restore took that record as well,
nothing shows that node-4 ever stood there, and it's judged by the older row, or as a node
that holds nothing.

**Two kinds of node further on aren't seen by whoever you ask**, and the flag goes through
beside them: one that went past node-4's generation, or took a snapshot from one that did,
within the last heartbeat, and one that is missing from a register restored from a copy,
where a trim also took its record from the log. So let every node report before you force a
readmission. The reanchor on node-4 still names what the log holds of theirs before it takes
`-discard`.

A node whose row in the positions register can't be read may stand further on too, so the
flag is refused beside that one until it reports again or is evicted. Where the rows of the
node you ask don't reach far enough back to tell whether the log went past node-4's
generation, the refusal says so and offers the flag.

A forced readmission goes past an earlier generation, one that the log lost and a
deleted log, and past nothing else. Until the node has done either, it counts again with
rows that can't follow the log, so the log isn't trimmed; a second eviction ends that.
The node logs `retention_readmission_forced`, naming the logs and who forced it.

The comparison is the one the node's own [write fence](#the-trim-floor) makes,
made once for every log before any is written: the node's last published
position in each log against the higher of that log's published floor and its
first surviving sequence. A node that never published a position is judged as
holding nothing. A refusal writes nothing, and the node needs only time: start
it if it is not running, and it [catches up on its own](#the-join-runbook),
replaying what the log holds and adopting a snapshot where it does not. Readmit
once it has applied every record up to the one just before that bound: in
`crewlet retention status`, its `SEQ` for each domain has reached one less than
the higher of the domain's `TRIM FLOOR` and `FIRST`. The refusal's `floor`,
`first_seq` and `generation` are the numbers it compared. Right after a
[re-anchor](#re-anchoring-a-recreated-or-restored-log) the domain shows `-` in
`TRIM FLOOR` until the trim's first tick on the adopted stream, and the bound is
`FIRST` alone. Rerunning a readmission is always safe. The node's `GEN` column
says whether its position is at the log's current generation: a position from a
generation the log has left prints `left gen N` in place of a lag, because its
sequence is in a number space that no longer exists, and a readmission without
`-force` is refused on it whatever it reads. A readmission that reaches some logs and not
others is finished like an eviction, with `-op-id`.

The refusal is not what keeps the data safe, and is not an emergency: a node
below the floor is refused every write that assumes a history it does not hold,
by its own fence, readmitted or not.

## A full log refuses; it does not shed

At its ceiling the log **refuses appends**, naming `log_full`, the ceiling, and
the verb that raises it. It never silently deletes old records to make room:
shedding a record no node has applied is the loss the gate exists to prevent.

A record larger than its log takes is a different refusal, `record_too_large`,
on a log with room to spare; no ceiling or trim changes it. Every log declares
the largest record it publishes, and a record past it is refused before it is
sent:

- 8 MiB less 4 KiB on the tracker's, the knowledge base's, Gitlet's and the usage
  log's, the largest the embedded broker's 8 MiB messages carry once a record is
  signed
- 128 KiB on the identity estate's
- 2 MiB on the artifacts log's
- 1 MiB plus 64 KiB on the artifact datastore's
- 2 MiB on Ask Crewlet's
- 512 KiB on chat's
- 128 KiB on the executor log's

The stream's own `max_msg_size` is that declaration plus 4 KiB for what a
stored record carries beside it, so the broker holds a peer on another build to
it too. Two more limits can refuse a record, and the detail says which: the file
store's per-record limit, and a NATS server's `max_payload`. The latter is never
that of the server a node started against (a node refuses to start against one
that holds it to less than 8 MiB) but that of one it reconnected to since: a
cluster member configured apart from the others, or a server restarted with a
smaller limit. A limit lowered by a live reload is not told to the client: the
server closes the connection over the record, and the node
[stops itself](deployment.md#an-external-nats-server), unless the client
reconnected without reading why, in which case it reads the lowered limit on
the reconnect and the refusals that follow are this one. See
[Read consistency](consistency.md#a-writes-refusals).

A full log costs `linearizable` reads, because those append a barrier, which
is every seat tool read. `stale` keeps answering, so the dashboard and the read
API are unaffected. See [Read consistency](consistency.md).

The **usage log** refuses the same way, but no read appends to it, so nothing a
seat does is refused; what stops is the replication of each data node's days.
Every data node keeps re-deriving its day and retrying each tick, nothing is
lost from any data node's own event log, and the `log_headroom` alarm names the
domain (`log_headroom on usage`) long before the ceiling. Its size is a count
of node-days, not a rate: one message per (node, day, and seat, schedule,
person, or `visibility: unit` repository somebody read that day) for 181 days.
A log that fills has outgrown its census: raise `stream.usage_log_max_bytes` as
below. A unit repository's day is one message per node that served its reads,
naming every reader in under two hundred bytes each
([Who read it](../concepts/gitlet.md#who-read-it)): ten unit repositories read
every day on three nodes by a dozen readers each are about 13 MB over the 181
days, some 1 % of the default gibibyte.

The **chat log** refuses the same way, a sixteenth short of its ceiling
([its gate reserve](#the-gate-reserve)), and what is refused is a message
somebody typed: every post, reply, DM, edit, delete, reaction and room change
is refused `log_full`, from a seat and a person alike. A seat's chat reads are
`linearizable` and go with them, so a seat woken in a room can neither read the
thread nor answer. A person's message is refused, not lost: the dashboard's
composer keeps it with the engine's sentence and a Retry, and the dashboard's
`stale` reads keep answering. The prune is refused too and would free nothing:
it deletes rows, not log records, so only the trim frees this log. The ceiling
does not follow `stream.tracker_log_max_bytes`, so a fleet sized for a long
blocked trim on the tracker's log reaches this one first: raise
`stream.chat_log_max_bytes` as below, or clear whatever `blocked_by` names.
`log_headroom` names the domain (`log_headroom on chat`) long before the
ceiling.

The refusal carries **no retry hint**: the only thing that frees a byte is a
fifteen-minute gated job, and the log is full because that gate is closed, so a
number would promise what the mechanism does not.

### The gate reserve

A log fills almost always because a trim cannot advance, most often a node that
is gone and still counted, pinning the applied term. The gesture that unpins it,
[`crewlet retention evict`](#eviction), is itself a record on that log, so a log
that refused it like any append could never be emptied.

So on the logs that carry gate records (every log but the usage log)
**ordinary writes are refused at a soft ceiling** below the broker's.
The top of the ceiling, the **gate reserve** (`reserve_bytes` in `crewlet
retention status`), takes only the records that install or lift a gate: an
eviction and the readmission that inverts it. A log full for ordinary writes
still takes an eviction, and once the evicted node's minute has passed the trim
moves again. It takes it whatever else refuses this node's ordinary writes (a
peer holding what the log lost, `log_truncated` below, or a generation the fleet
moved past), because the eviction is the way out of each. A purge is not a gate
record: it frees nothing until the trim runs, and nothing bounds how many are
run. The node holds that at the write: a record asking for the reserve that is
not a node's eviction or readmission, a purge included, is refused before
anything is sent and passes none of the fences an eviction is excused.

| | the logs that claim identity | usage log |
|---|---|---|
| ordinary writes and barriers refused at | the ceiling less the reserve | the ceiling |
| gate records refused at | the ceiling | — (it carries none) |
| `headroom_fraction` measured against | the ceiling less the reserve | the ceiling |

The reserve holds however the fleet's writes race. Each node reads the log's
usage **after** it starts an append and counts its own appends in flight, so
what can land past the soft ceiling is only what other nodes have in flight at
that instant: at most one of **that log's** largest records each, plus 4 KiB
for what a stored record carries beside it. The reserve is the larger of:

- the **fleet term**: seven other nodes' largest appends plus a mebibyte for
  the gate records, which holds at every ceiling a log may have, down to its
  floor;
- **a sixteenth of the ceiling**, which grows with the ceiling while the fleet
  term does not, so a larger log absorbs a larger fleet.
| log | largest record | floor | reserve at the floor | ordinary writes at the floor |
|---|---|---|---|---|
| tracker, knowledge base, Gitlet | 8 MiB less 4 KiB | 1 GiB | 64 MiB (a sixteenth) | 960 MiB |
| artifacts | 2 MiB | 1 GiB | 64 MiB (a sixteenth) | 960 MiB |
| artifact datastore | 1 MiB plus 64 KiB | 1 GiB | 64 MiB (a sixteenth) | 960 MiB |
| identity estate | 128 KiB | 64 MiB | 4 MiB (a sixteenth) | 60 MiB |
| Ask Crewlet | 2 MiB | 64 MiB | 15 MiB plus 28 KiB (the fleet term) | 49 MiB less 28 KiB |
| chat | 512 KiB | 1 GiB | 64 MiB (a sixteenth) | 960 MiB |
| executor | 128 KiB | 64 MiB | 4 MiB (a sixteenth) | 60 MiB |
| access | 256 KiB | 64 MiB | 4 MiB (a sixteenth) | 60 MiB |
| atlas | 256 KiB | 64 MiB | 4 MiB (a sixteenth) | 60 MiB |
| advisor | 256 KiB | 64 MiB | 4 MiB (a sixteenth) | 60 MiB |
| email | 384 KiB | 64 MiB | 4 MiB (a sixteenth) | 60 MiB |

During a rolling upgrade a node on an older build keeps no reserve, so the reserve holds once every node counts its own. If a gate record is refused even there, the refusal says to [raise the ceiling](#changing-a-logs-ceiling), not to retry. The [`log_headroom`](../reference/alarms.md) alarm, at a tenth of the soft ceiling left, exists so that never happens.

## Changing a log's ceiling

How large each log may get is [a setting of the whole fleet](node-settings.md#settings-of-the-whole-fleet), `stream.tracker_log_max_bytes` for the tracker's and one like it for every other. It changes while the company works, up or down, and either way the log keeps every record it has:

```
crewlet fleet set stream.tracker_log_max_bytes=16GiB -wait
```

- **A larger one** takes the difference from what each of the log's servers has left to reserve. Where one of them has too little the log stays as it is, and `crewlet fleet settings` names that server: give [its broker more room](deployment.md#the-room-the-streams-volume-needs) or another log less.
- **A smaller one** gives the difference back, and waits until the log holds less than nine tenths of what [ordinary records](#the-gate-reserve) may then fill, so that it goes on taking writes. The trim brings it down to that. Waiting for it raises no alarm.

A server that [may store less than its streams may take](node-settings.md#settings-of-the-whole-fleet) refuses any change, a smaller size too: that one needs more room first.

`-check` says beforehand what the log would wait for. A node with the `data` role that has seen how much a day the log takes in also says where it could then hold fewer days than the trim keeps (`stream.tracker_retention.min_age`).

A node's own file gives the size that a log is [made with](replication.md#how-the-byte-ceilings-are-sized), as at a company's first start. Where it names another than the log has, the node raises [`fleet_setting_not_set`](../reference/alarms.md#every-alarm).

## Re-anchoring a recreated or restored log

If a stream is genuinely recreated (deleted and remade, rebuilt by hand, or provisioned afresh on a broker that lost its store), its sequences restart at 1. Every position the fleet holds (stored version, consumer cursor, arbitration anchor) then names a number space that no longer exists, and nodes refuse to serve, which is correct.

The engine detects this from the stream's **creation instant**, which every applier compares at boot against the instant its checkpoint was committed under. It is the instant the node whose create made the stream stamped into the stream's configuration as the metadata key `crewlet.created_at` (`nats stream info` lists it under the stream's metadata; on an embedded fleet, through a member's client listener with the [operator key](deployment.md#reaching-an-embedded-fleets-broker-with-the-nats-tool)). It is not the broker's own creation time, which a snapshot restore resets; that is read only for a stream with no stamp (one an operator created by hand).

- A stream restored from a snapshot gets back its configuration, stamp included: the **same** stream, holding every record at its own sequence, judged as the restored broker below is.
- A stream the engine provisions again after it was lost is stamped anew: the recreation.
- A stream deleted and remade from a configuration that still carries `crewlet.created_at` (the configuration `nats stream info --json` printed, passed to `nats stream add --config`) is the **same** stream to every node: it is never refused as recreated, only judged by where it ends and what it holds at each node's checkpoint (below). Its re-anchor is the restored case, followed from its end, so records written into it since need `-discard`; as a recreation it would be followed from its first surviving record. To make a deliberate rebuild read as a recreation, remove that key from the configuration before creating the stream.

On a difference the applier **stops**. The log line names both instants and this verb; the node's reads and writes refuse `wrong_stream` with that reason; it takes its copy of that domain out of service (that domain's operations go to a peer, its seats stay); and `crewlet retention status` leads with `NOT READY <domain>: wrong_stream (recreated): …` carrying the same sentence, both instants included (the dashboard shows the same refusal above the domain's block). A checkpoint past the log's end is caught as `wrong_stream` too: a position the log has never reached is a position on another stream.

**A broker restored from an older copy is the case the instant cannot see.** Restoring the broker's store directory from a disk snapshot, restarting the embedded broker's engine on yesterday's volume, or restoring its streams from snapshots (a [`crewlet backup`](backup.md#restoring), or `nats stream restore` against an external cluster) keeps each stream's creation instant, so every identity check passes. What differs is where the log **ends**: below the checkpoint of a node whose own database is newer. Such a node refuses every read and write of that domain with `wrong_stream` from boot, logs `statelog_ahead_of_log` with both numbers, and `crewlet retention status` on that node leads with `NOT READY <domain>: wrong_stream (ahead_of_log): …` naming both. Writes refuse too: whatever it appended would land at a sequence its applier has already passed and will never apply.

That refusal lifts when the end reaches the checkpoint again (an end read from a stream member that has not caught up looks the same, and a refusal nothing could lift would take a healthy node out over one leader election), and the node logs `statelog_ahead_of_log_cleared`. **What decides whether it carries on is the record, not the end.** Every checkpoint names the record it stands on, by the broker's storage instant for it. One a reanchor placed names that reanchor's own record as well, which stands above it, and is judged by that until the rows have read it. Before applying anything past its checkpoint, the node reads the record the log now holds at that sequence:

- The same record: the stale member it looked like; the node carries on.
- Another record: the restored log has been written past this node's rows (by a node whose database was not ahead of the copy). The node logs `statelog_log_diverged`, applies nothing past its checkpoint, refuses every read and write of that domain as `wrong_stream`, donates no snapshot of it (`log_diverged`), and says so on its position row (`log_diverged`). A node that was running through the restore compares the record with every heartbeat, and before the first write to an object, one that its rows hold no earlier write of in this generation. Where the broker can't answer for that record, the write is refused as `floor_unknown` until it does, or until this node has applied a later one. Such a write lands on the other history only if the restore comes between the comparison and the write, or where a trim removed the record at the checkpoint and nobody can tell. A later write to the object goes by the number of the last one it read, so until the next heartbeat it lands where the other history's last write to that object has the same number, and that other node's change to the object is lost. A chat message goes by nothing and isn't compared: until the next heartbeat each one lands. The broker's answer shows the restore where it puts one at or below what these rows had read. The node then logs `statelog_ahead_of_log` and refuses the next write. On the usage log no write is compared: a node derives only its own days there, and before it puts back a day of another node's that the log lost, it joins that with the log's own last record of the day. Every other node's `crewlet retention status` marks it as `LOG
DIVERGED` on that node's line, and its own leads with `NOT READY <domain>: wrong_stream (log_diverged)`. This does **not** lift on its own: a member that has not caught up answers that it holds no record at a sequence, never another one.
- None, because a trim removed it: the log starts right after this node's checkpoint. Then the node asks the trim's floor row, which names the last record the trim removed, by its instant. The same instant: the node carries on. Another: it stops exactly as if the log still held that record, so the other nodes stop writing to that log as well until somebody decides, and `reanchor` says that these rows may lack the removed records too. Where the row doesn't say (the broker had lost that record, the row doesn't decode, somebody emptied the log by hand, or the log begins with another record than the trim left, because it was [restored again](#a-log-that-was-restored-twice)), the node logs `statelog_checkpoint_unverified` once and carries on. Nothing can tell afterwards whether its rows lack something. If another data node was up throughout, take its snapshot to be sure: stop this node, move its replicated database and the `-wal` beside it aside, and start it again, which gives up what only its rows hold. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. While the coordination store can't be reached, it waits and asks again. Only a node that ends exactly there asks. One whose rows end further below takes a peer's snapshot, or is [re-anchored](#re-anchoring-a-recreated-or-restored-log) as `passed`.

The node finds divergence the same way when it **boots** on a log already written past its rows (its checkpoint is then not past the end; the record is the only sign) and when a broker is restored under it while it runs. Then whatever it held past its checkpoint when it met the restore (a failed fetch, or the log's end read below what it held) is dropped unapplied first and read again from the checkpoint (`statelog_apply_unwound`): linearizable reads' barriers reached and not yet committed, records waiting above a hole or for the next transaction. So the record compared is the one its last commit left at the checkpoint, and nothing the old history delivered is applied after the restore. The comparison is for equality, so no clock is ever ordered against another.

A checkpoint a reanchor placed where the log held no record (below a rebuilt stream's first record, or at a skipped sequence) names nothing to compare: the node carries on, and its first committed batch names its own record. Past the log's end it is treated like any other checkpoint there. It cannot show a broker restored afterwards from a copy that put a record back at its sequence; that goes unnoticed until the next batch names a record, so after restoring a broker behind a node that has not committed since its reanchor, re-anchor or replace it rather than waiting.

**The rest of the fleet stops writing to it too.** A node whose rows were the copy's age sees a log that is its own history, yet its writes after the restore would be applied nowhere by a newer node's reanchor, though acknowledged. So every data node reads the positions register on its heartbeat. A peer on the same stream, in the same generation and not evicted, whose position is past the log's end (confirmed against the log, which must not hold that peer's record there), whose row says `log_diverged`, or for whose checkpoint the log holds another record, stops this node's **writes** of that domain: each refuses `log_truncated`, naming the peer, and the node logs `statelog_log_truncated`. Its **reads** go on, and their barriers can carry the log's end past the peer's position; the refusal stays, whether or not the peer is up to say that the log diverged, and across this node's restart, from its first heartbeat that reads both the register and the log. A record that was trimmed since is no sign either way: a peer that was only down for long stops nobody. The peer's eviction is still written, being one of the ways out, into the [gate reserve](#the-gate-reserve) if the log has filled meanwhile. The refusal lifts on its own (`statelog_log_truncated_cleared`) once the peer re-anchors, is rebuilt from a peer's snapshot, or is evicted. It cannot see a newer node that has not published since the restore (after a whole broker restore the register is the copy's too), so writes made before that node boots still land.

**After restoring a broker, start every data node, then re-anchor every rewound log on ONE of them, before anything else writes to those logs.** Restoring the broker deletes no node's rows, and after a minute in this state the node with the newer rows, and every peer refusing its writes over them, raises the `log_truncated` [alarm](../reference/alarms.md), with a line for each log naming the node furthest along on it and the command.

- **Every data node first.** Evict one that is gone for good. The register was restored with the broker, so a node that has not reported since is not counted, by the alarm or by the verb. If it holds records no other node does, it [keeps them](#a-node-a-peer-re-anchored-past) when it starts and waits until somebody decides.
- **One node for the whole restore.** A restore rewinds every log, and the lines can name different nodes. A snapshot is adopted whole, so every other data node ends with that one node's rows of every log. One whose rows hold what another log lost [waits](#a-node-a-peer-re-anchored-past) until the chosen node has re-anchored that log too. Two nodes that each re-anchor a log can adopt from neither, which ends only by evicting one of them with what only it holds. `crewlet retention status` lists, under `LOGS THAT LOST RECORDS`, how far each node's rows reach on each of them, and the verb prints the same list before you confirm: choose the one whose loss would cost most, and run every line's command there. A line that says `had read` is of a node that [had read more than its rows hold](#a-log-that-ends-before-what-this-node-had-read): look there first, since its own snapshot may hold it. If it is lost part-way, bring it back and finish there, or evict it before you re-anchor anything on another node.
- **The same node for `log_stopped`.** A log written past a node's rows since the restore is under that alarm on that node, not under `log_truncated`. It belongs to the same restore, so re-anchor it on the node you chose.
- **Where a line names another node**, it depends on the chosen node's own rows. If they end within that log, and `log_stopped` does not name that log there, there is nothing to re-anchor on it: the log goes on from its own history, and the other node waits until you stop it, move its replicated database and the `-wal` beside it aside, and start it again, which gives up what only its rows hold. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. Otherwise the verb refuses and names the other node, and `-force` accepts losing what only that one holds. Either way the other node's newer rows of that log are gone once it adopts.
- **The usage days** are the exception: each data node re-anchors its own copy of that log, from the first record written since the restore, and one whose rows end within it has nothing to re-anchor. One that was away since before the restore can need [a snapshot](#a-node-that-was-away-since-before-a-restore). It keeps no node from adopting another's snapshot. A node that adopts, whose replicated database you moved aside, or that finds at its start that the log lost its newest usage record, publishes again every usage day its event log holds. A log that starts above that record counts as trimmed, not as having lost it, so a loss goes unseen where every older record was replaced since the restore: finished days are not, so only in a fleet's first days.

The verb below treats it as the *restored* case and follows the log from its end (a node the log has diverged from is treated the same way); every other node then adopts from it on its own: see [a node a peer re-anchored past](#a-node-a-peer-re-anchored-past).

**A loss of the agents' email log stops their email first**, whichever way you go on: a reanchor, the eviction of the node whose rows hold more, or another node's rows in their place. The node that finds the loss logs `email_log_lost_records`. [Stopping it at once](../concepts/email.md#stopping-it-at-once) says what the stop is for, how long emails wait for it and what nobody notices, and [Before email goes on](backup.md#before-email-goes-on) what an administrator looks at before lifting it.

**The usage log is followed from the first record written since the restore**, not from the end: each data node keeps its own rows of it and adds what the others wrote. A snapshot taken before the restore is placed the same way when a node adopts it (`statelog_copy_placed`). The place is found by the broker's own timestamps, so set the broker host's clock right before you start the restored broker: a clock that runs behind the last record these rows applied stamps new records as older ones, and they are skipped until it passes that record's time. A clock that had once run ahead has the same effect for as long as it was ahead. A node still finds the usage days of its own that the log lost, which it does not look for by time.

Where the log also starts past the records it held before, what a trim removed since the restore decides whether this node lacks any. **Without the trim's row, beside a damaged one, or once a trim wrote it anew, nothing says that any more**, and the node counts as lacking some: it asks a peer for a snapshot, and a reanchor needs `-force`. No later trim answers it. A node with no peer goes on with everything but this log: its usage figures wait, as after any restore, until you re-anchor it with `-force`, and what the removed records held is then missing for good.

**A [token budget](../getting-started/configuration.md#token-budgets) doesn't go by the usage log**, so it keeps counting and refusing while that log waits, and figures missing from it free no room. Its counter is in the coordination store: restored from the same older copy, it lacks what was spent since that copy, and allows that much more until the window turns over.

**Only a data node that had read the records a restore took notices it.** Once the last one is gone, nothing shows that those records existed, unless one of them had re-anchored the log after the restore: its generation record says how far its rows had read.

**If something wrote the restored log first, the reanchor asks you what to keep.** A restored reanchor follows the log from its end, so any record written after the restore by a node whose rows were the copy's age sits below that end and would be applied on no node. Before it runs, the verb walks the log back from its end to the newest record that writes rows (it steps over a linearizable read's barrier, which writes none, and over evictions and readmissions, which stay taken) and asks whether this node applied that very record: same operation, sequence and broker instant. If so, nothing written after the restore wrote rows, and the reanchor runs. If not, the verb prints that record (kind, subject, writer, operation, sequence) before the command it would run, and **refuses unless you pass `-discard`**. Two ways out:

- **Keep this node's rows** (what they hold past the copy) by re-running with `-discard`. The records written after the restore are applied on no node; the generation record says so, naming the newest, and every other node adopts this node's snapshot, but for one that [holds more and wasn't named](#a-running-nodes-rows-are-kept-with-one-exception). Evictions and readmissions are the exception: the ones written since the restore still count, together with those this node's rows hold and the log lost.
- **Keep what was written after the restore** by not re-anchoring this node: while another data node still serves the log, stop it, move its replicated database and the `-wal` beside it aside, and start it again. It replays the log from the broker, or adopts a peer's snapshot where the log has been trimmed; what only its old rows held is given up. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. Where no other data node serves the log and the log was trimmed, there is nothing to start from: put the database back, or bring the rows and the broker back from one backup ([`crewlet restore`](backup.md#restoring)). Where the node that wrote those records was evicted since, start it first, wait a minute, and readmit it. Its old position row is replaced on its first heartbeat, which also lifts every other node's `log_truncated`.

The walk vouches for a record through the operation ledger, which travels inside every snapshot, so a record held because the adopted-from peer applied it counts. So does one applied before the log's last reanchor, as after a second restore from the same copy. It cannot vouch where the ledger has lost the record's row to its thirty-day sweep (this node's, or the donor's). The ledger records how far back it may have lost rows, and when the named record's operation is older than that, the refusal says so: the rows may hold the record after all. A record a gate dropped writes no row and reads as not held too. In each case the verb can refuse when nothing was written after the restore, and `-discard` then discards nothing. It never follows the log past a record it cannot vouch for without saying so.

**Nor past records that are gone.** Where the restored log was written past this node's checkpoint and trimmed before the reanchor, it starts above the next record these rows need, and nothing on it can name what stood in between. The verb then says which sequences are gone (`Its records from 31 to 35 are gone`) and refuses without `-discard` as well. If another data node's rows hold them, keep them by replacing this node's rows with that node's.

**Nor past a record the broker lost.** Where the walk finds none at a sequence between the log's ends, a trim has just removed it or the broker lost it, and nobody can say what it wrote. The verb names the sequence and refuses. A record the broker lost stops every re-run, `-discard` or not. What works is one of these:

- **Let a stream member that still holds the record lead**, then re-run: `nats stream cluster step-down <stream> --preferred <member>`, on an embedded fleet with the [operator key](deployment.md#reaching-an-embedded-fleets-broker-with-the-nats-tool).
- **Replace this node's rows** as above, with another data node's or, where no other serves the log, from one backup of the rows and the broker. If the verb had already opened its generation, it says so: then evict this node too, which abandons that generation.

**A second restore can undo a reanchor.** If the node stopped before its rows read the record of its own reanchor, and the broker came back again from a copy older than that, another node may have re-anchored the log meanwhile, under the same generation number. The node stops as it does over any other history (`log_stopped`), or reads as past the log's end while nobody wrote a record in that place. After a `restored` reanchor the verb names the `restored` case again. After a `recreated` or `abandoned` one it names `repeated`: the log is followed from this node's own checkpoint, so what a third node wrote there before it learned of the other reanchor is applied. That can include a write its caller was told is `overtaken` or `abandoned`. Sent again under its own operation id it still lands once; under a fresh one it lands twice, so look at the object before making the change again. Where the restore undid several reanchors this node's rows had not read, all of them are done again. What other nodes wrote past the checkpoint in any generation between the one the rows stood at before and the new one doesn't fit this node's rows, so the verb names the newest such record and refuses, with the same two ways out: `-discard` keeps this node's rows, and moving its database aside takes the other node's. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. What an evicted node wrote there is void without asking.

**The checkpoint goes one below the verb's own generation record**, not at the end it read: the verb appends that record first, so anything written between its reading and its append lands below it too. If a copy-age node writes the log in that moment, the verb walks the log again up to its own record, names what landed, and refuses with the generation already open. Re-run it with `-discard` to finish, or keep the record by replacing this node's rows with a peer's and evicting this node, which abandons the generation it opened.

**What the rest of the fleet writes after the reanchor is not applied here.** Other nodes learn of a restored reanchor when their appliers reach its generation record or their heartbeat reads the fleet's new generation, and a copy-age node can write once more in the old generation before either. Wherever the re-anchored checkpoint is followed from (this node and every peer that adopts its snapshot), a record positioned after the reanchor's own record and written in a lower generation is void: consumed, applied on no node, logged `statelog_record_gated` naming `overtaken`. An eviction or a readmission is the exception: no rows decide it, so one written there counts on every node.

**One that gives up records of the agents' email log stops their email first**, as a loss of them does. The verb's answer says so.

**A reanchor that stops part-way is re-run.** Once its generation record is on the log, the verb rebuilds this node's consumer and commits the checkpoint on the node's own time rather than the caller's, and the harness waits up to six minutes for it. If it stops anyway (broker blinked, node restarted), re-run the same command: it finds its own record, follows the log from one below it, and still names every record written after the restore beneath it.

**A rebuild under a node that never restarts is caught too**: the position heartbeat reads the stream's state every ten seconds, and a write that would publish at an expectation of zero reads it within the write; the creation instant arrives in both answers. Nothing else can see it: a rebuilt stream comes back at generation 0 counting from 1, so once it has published past the node's checkpoint every sequence term reads healthy while the node applies a different history into rows keyed by the old one. The node logs `statelog_stream_recreated` with both instants, takes its copy of that domain out of service (seats stay; operations go to the other data nodes), refuses every read and write of that domain with `wrong_stream` until that stream is re-anchored, and applies nothing from the rebuilt stream.

**Writes refuse, not only reads**, every kind but [an eviction or a readmission](#evicting-a-peer-from-a-log-that-was-built-again), rather than only the retry at zero: every expectation a node forms is a sequence from the stream its rows came from, and the rebuilt stream (same name, same generation) would arbitrate it as one about itself, so zero would land on a subject the old history wrote and an ordinary one would be accepted wherever the new history ended at the same number. A refused write is an `unavailable` answer naming `wrong_stream`, both creation instants and the `reanchor` command below.

`reanchor` is the response:

```
crewlet retention reanchor -stream CREWLET_TRACKER_LOG
# prints the live stream's created_at, which case it is and all that a flag would give up, and refuses

crewlet retention reanchor -stream CREWLET_TRACKER_LOG -confirm 2031-04-02T03:00:00.418226517Z
```

The confirmation is the **live** stream's own `created_at` (the instant the `wrong_stream` refusals name as the live stream's, its `crewlet.created_at`) exactly as the verb prints it, nanoseconds and all. The verb **prints it and refuses** rather than reading it and feeding it back, which would confirm against its own output. An instant that differs at the microsecond is another stream, and is refused.

A reanchor says: *these rows are what they are; follow the live stream from here.* The durable tables are the record of truth and the stream is a replay window, so the rows survive and the window is replaced. The generation makes an old position **comparable and safely stale**: an arbitration anchor below it forms `expect = 0` on its next write, and a client cursor below it is refused by name.

**Six cases, differing in where the log is followed from.** The verb decides which from the same reading of the stream it keys the checkpoint to, prints it before you confirm, and names it in its answer and in the `statelog_reanchored` line:

| Case | What the broker holds | Where the new checkpoint goes |
|---|---|---|
| `recreated` | Another stream: its creation instant is not the one this node's rows are keyed to. It holds nothing the rows came from. | One below its **first surviving record**, so the domain applies everything it still holds. |
| `restored` | The **same** stream brought back from an older copy, ending below this node's checkpoint, or written past it since, so it holds another record there. What it holds up to the copy is a prefix of the history the rows came from. | At the log's **end**, so none of those records is applied again. |
| `abandoned` | The **same** stream, holding everything the rows are missing, but continuing in a generation only an [evicted peer](#a-node-a-peer-re-anchored-past) held. | At this node's **own checkpoint**, in the generation after the evicted peer's, with every record of the generation it skips void. |
| `served` | The **same** stream, holding less than this node had read before its rows were lost or [moved aside](#after-a-nodes-rows-were-moved-aside), while another node serves it as it is. | Nowhere: this node goes on from its **own checkpoint** in the generation that is open, and what it had read past the log takes `-discard`. |
| `passed` | The **same** stream, trimmed past this node's rows, as after an older backup was put back: it begins after the next record they would read. | One below its **first surviving record**, over the rows this node has. What lay between is lost, so it takes `-force`. If the log was restored and written to before that trim, these rows may lack records from below their own end too, and nothing shows it any more. What an [earlier reanchor](#a-log-that-was-restored-twice) of theirs makes void stays void. |
| `repeated` | The **same** stream, restored from a copy older than this node's own last reanchor of it, before its rows had read that reanchor's record. That reanchor was `recreated` or `abandoned`, so the rows still lack records the log holds. | At this node's **own checkpoint**, as the lost reanchor had it. What was written in the generations it skips is void. |
| `replaced` | The **same** stream, in a generation that is open already and that no other node left holds. Either this node's rows had read [just what an evicted peer's had](#going-on-in-an-evicted-peers-generation) when that one opened it, or this node had stood there itself, or they are [from before it](#after-this-nodes-database-was-replaced): its database was replaced by an older copy, or by an empty one. | Where the log and these rows **still agree**, in the generation that is open. It opens no new one, unless something is lost for good and you pass the flag it names. |

**An evicted peer's generation only ever raises the number.** In every case but `served` and a `replaced` one that lost nothing, a reanchor opens the generation after every one this domain has used: this node's own, and any a peer the fleet has evicted opened (found from its position row, a floor it published, or its generation record on the log). Records of any generation it skips are void wherever its checkpoint is followed from. An `abandoned` or `repeated` reanchor leaves the checkpoint where it was, so what the reanchors before it made void stays void; a `restored` or `recreated` one starts past all of that.

**A generation is the evicted peer's only if nobody else opened it.** Where this node opened it, or a node that isn't evicted did, evicting a peer that took those rows abandons nothing.

The difference matters: a restored copy replayed from its first record would be applied in a generation that outranks every row, rolling each object back to its state when the copy was taken and overwriting what the rows gained since. A same-stream log that ends at or past the checkpoint, holding there the record the checkpoint names and every one the rows are missing, is neither case, and the verb refuses it as having nothing to re-anchor.

**It moves one log.** Each domain has its own stream and generation. A reanchor moves only the one you named: that domain's checkpoint goes to the next generation, where its case puts it, keyed to the live instant. Every other domain is untouched. If more than one log was rebuilt, re-anchor each. The new cursor, generation and reset are all computed from the one stream you named.

**It needs no restart.** The domain's apply loop is paused for the transition and resumed on the adopted stream; reads and writes are served again, its seats can come back, nothing else on the node pauses. A refused reanchor puts the loop back as it was.

In order, it: checks the confirmation against the live stream; refuses while the fleet guards below say so, and on a node evicted from that domain; appends the domain's own generation record to the adopted stream (every log but the usage log keeps one, applied into its `<domain>_log_generations` table; the usage days keep none, because they claim no identity a second opening could violate); reads the stream's instant again, refusing if it was rebuilt meanwhile; moves this node's consumer; and commits the checkpoint. Every step before the checkpoint can be repeated, so a part-way failure is finished by running it again: it derives the same generation and finds its own record there.

It rewrites no row: a version or anchor from before the reanchor sits below every position the adopted stream will produce, which is the order every comparison wants. After a restored reanchor an object whose last record the copy kept is written against that record (the rows already hold it), so nothing waits for an applier that will never re-read it. For a recreated log it does **not** recover records that were on the old stream and never applied here. For a restored one it keeps what the rows hold past the copy, which is on no log any more, so no other node can replay it; each adopts a snapshot from a node in the new generation on its own ([a node a peer re-anchored past](#a-node-a-peer-re-anchored-past)).

For every log that keeps a generation record (every log but the usage log), it refuses while any peer has already re-anchored the stream (a peer at a later generation of it, or on a rebuilt stream one at any generation past 0, since its numbers start again; one [further on the deleted stream](#evicting-a-peer-from-a-log-that-was-built-again) refuses it too), naming the peer: that peer's rows are the fleet's history in the new generation, and a second reanchor from other rows would open the same generation over a different prefix of what was lost, which nothing could reconcile. This node adopts that peer's snapshot instead, on its own ([a node a peer re-anchored past](#a-node-a-peer-re-anchored-past)). Only where its own number on a rebuilt log is no lower does it need you to stop it, move its database and the `-wal` beside it aside, and start it, which gives up what only its rows hold. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. A peer the fleet has **evicted** is not counted, in this rule or the next: its generation is abandoned rather than the fleet's.

It refuses as well while a peer has already re-anchored **another** such log: the other nodes adopt one node's database whole, so once each of two nodes has re-anchored a log, neither can adopt from the other. The refusal names that peer and says whether to re-anchor this log there instead, or to give up this node's rows. A log that this node never read a record of counts too. `-force` overrides it only where none of the logs that peer re-anchored takes an eviction of it from this node, and the refusal says so: each was [built again and has lost its first records since](#evicting-a-peer-from-a-log-that-was-built-again), or was left behind this node's rows by a restore, or begins past them, or its trim may take the next record they would read; evicting a peer that is gone for good does. Two nodes that re-anchor two logs in the same moment can still both succeed. Neither then adopts over what only it holds, and evicting one of them ends it, which gives up what only its rows hold: stop that one, evict it on the node you keep, and re-anchor there every log that node names.

Otherwise only the most caught-up node on the stream its rows came from may re-anchor, among the peers holding history the log does **not**: a peer whose checkpoint record the log still holds is on the log, so a reanchor that follows the log loses nothing of it that the log holds, and how far it stands isn't weighed (whether what it wrote after a restore is kept is the `-discard` question). Where its rows hold something that the log has lost, the refusal names it with that record, whatever generation it stands in. So a node the log diverged from can re-anchor although copy-age nodes that wrote the log past it stand further along the log. Every data node publishes, beside its position, the creation instant of the stream its rows are keyed to and the broker's instant for its checkpoint's record, so a peer still on the lost stream, or past a restored log's end, is compared with this node, and one that came up on the rebuilt stream with no rows is not. Where that stream has lost its first records since, a peer that had read of it is named as well: its rows may be the only ones that hold them. A refusal names the peer that is further along. A lower number doesn't make a peer behind: a restored log gives a sequence out again, so where this node's rows went through another record there than the peer did, or can no longer tell, the refusal names that peer and its record too, and says which of the two it is. If that peer is gone for good, evict it, or pass `-force` where no node is left whose eviction the log takes: either gives up what only its rows hold. `-force` overrides the most-caught-up rule for when the fleet cannot be asked, never the first two. The usage days are exempt from both, and every data node re-anchors its own copy of them: what its rows hold and the log lost, it puts back.

**A reanchor of the usage log is followed by every data node publishing every day again.** What a data node published into the records the log lost (a late turn of yesterday, a custody batch settled onto an older day) is in its own rows alone, and a day not moved since would stay at its pre-restore value on every other node for the 181 days the history keeps it. So each data node watches the usage log's generation in the positions register, and when its own rises past what it last answered, or the highest of any data node does, it publishes every day its own event log still holds again (30 days back), under operation ids no earlier copy carries, so the broker's two-minute duplicate window cannot collapse an unchanged day onto the copy the log lost. The re-anchoring node does so as soon as its usage applier resumes, every other data node within a heartbeat and a publish tick (`usage_republish_started`, then `usage_republish_settled` once every day has landed). The generations a node answered are kept in its own `usage_republished` row, so a node down while a peer re-anchored answers the rise when it starts; a data node's very first start logs the pair once too, its `detail` naming no loss, because its row records no pass yet, and so does a node that adopted a snapshot, whose row names the copy of the rows it answered for: the donor's rows can lack days this node published into the records the log lost. A day the tail held that is now more than the event log's 30 days old, or that belongs to a node that is gone, is derived by nobody; a node whose rows still hold it puts it back on the log instead (`usage_days_saved`, then `usage_days_put_back`), which after a log rebuilt empty is the whole 181 days once ([Replication](replication.md#the-compacted-domain-each-data-nodes-day)). One pass a node is enough: every data node reads the restored log from the first record written since, so it is there for each of them, whenever it re-anchors its own copy or adopts one.

**One generation is only ever opened once.** Two nodes that re-anchor the same log at the same moment (each before the other's position row says so, or both forced while the register could not be read —) derive the same next generation, and exactly one generation record lands. The other reanchor reads back whose record it is, refuses naming the node that opened it, and commits nothing: two openings of one generation would put two histories under one number, which no force makes safe. That node adopts from the one that got there first. A generation whose record the trim removed is known by the floor the trim published before that, so its number is used too. While that floor can't be read, a reanchor that would open a number is refused: re-run in a minute, or with `-force` if no other node is left whose rows could stand there. A part-way failure still finishes when run again, because the record it finds is its own. A number stays used after a restore took its record: the verb opens one above every number that the log, this node's rows, the trim's floor and the positions register show, since a copy of rows that stood there may still come back.

**It records who ran it.** On a log that keeps a generation record, the record every data node applies into its audit row names the operator and the credential they used; on the usage log, which keeps none, and where the `replaced` case goes on in the open generation and writes no record, the serving node's `reanchored` line names them.

**Every log can be re-anchored, by its own domain.** A log that claims identity appends its own generation record, which is the audit row above and the first-writer-wins between two operators; the usage log declares that it keeps none. A domain that cannot say is refused when the node boots, never when an operator first names its log.

#### A running node's rows are kept, with one exception

A reanchor gives up what only the rows of the nodes it names hold: each of them takes this one's rows afterwards. So while one of them runs or may come back, the verb refuses, whatever the flags. There is one exception: where each way loses something, and the answer without a flag says so and names everything that only that node's rows hold, `-force` goes past it. It says how many records that is where the log shows it ("at least" so many where more may go).

Otherwise this node takes that one's snapshot by itself, or the answer without a flag says how what both hold is kept. While a node serves the log and holds everything the question names, the answer says only to take its snapshot. If that node is to go for good, stop it first and re-run. Where this node's own rows end at records that the log lost and that node isn't known to hold, its snapshot gives those up. So this node takes none by itself, and the answer names those records and both ways: go on from this node, or take the snapshot. Nor does a node whose rows are of a log that was deleted: it takes the other's snapshot once you stop it, move its replicated database and the `-wal` beside it aside, and start it again. That database holds the rows of every log, so this gives up what only its rows hold of any of them, its usage days too: keep what you moved until the node serves every log again. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held.

A node counts as running where [an eviction](#eviction) would take it for that: it holds a live presence lease, is drained or is starting again. The verb asks that once, as it begins: a node you start while it's at work can still lose what the question named, so start none until it has answered.

**A node it doesn't name gives up nothing.** One whose rows are of another log than this node's, deleted since, can hold what no other node does, and the verb goes on without naming it, running or not. It [keeps its rows](#a-node-a-peer-re-anchored-past) and takes no snapshot, and once it runs it asks itself, as `statelog_adoption_undecided`: its operator decides then. The usage log names nobody at all: a node that adopts there puts the days that only it holds back on the log.

**Two running nodes can both have stopped on the log**, after both lost their databases for example. Then neither has a snapshot to give, and each answer says so and names the way on: the node that holds more goes on. Where each holds something that the other one lacks, it names both ways and what each gives up. That is always so where one still has the rows of a log that was deleted and the other stands on the new one, whose first records a trim took: how far each had read says nothing about the other. Run the verb on the node whose rows go on. It says where to evict the other one (with `-force`, since that one runs), and to readmit it afterwards. That one takes the snapshot once the verb is done, which gives up what only its own replaced rows held; readmit it then. Where no eviction counts on that log, it says to stop the other node for that time instead. If one of the two is stopped at a generation that the other opened, and no eviction counts from either, only the one that opened it can go on, even where the other holds more: both answers send you there.

**A node that stopped before an earlier reanchor counts as well**, where the log lost the last record it had read: only its rows hold that one, and what it read before it that the log lost too. Each reanchor names it until it is evicted or takes another node's rows. While it runs, the same goes where only a trim may have taken the record and nobody can tell whether this node's rows had it. Where it is away, nothing shows a loss then, and the question leaves it out.

If nobody can tell which nodes run, because coordination can't be read, the question says so, and `-force` goes on all the same. Then make sure yourself that the nodes it names are stopped.

Records written to a restored log since are another matter. Where this node's rows hold what the restore took and a running node's hold those, no way keeps both, and `-discard` gives up the records that the verb has named. It never gives up more: if that node writes another one before the reanchor's own record lands, the verb commits nothing and names the new one. So stop that node first, as the question says, or each record it writes stops the verb again.

#### What goes with a decided loss

Once you've given records up, later ones that build on them can still be on the log. If the creation of a chat room is lost, a message to that room has no place to go. So every node leaves such a record out, the same one on each, and goes on with the rest. Nobody has to do anything for the log to go on. This holds for chat rooms, Doclet's pages, Worklet's tasks and Gitlet's repositories.

What takes something away counts all the same: a purge or an erasure that the log still holds applies whether or not its object is there. One among the records you gave up is lost like the rest, so look whether something that was removed is back. On the identity log that can be the removal or the suspension of a person, a token's withdrawal, or a permission taken away. The command says so before you confirm, or before the eviction where it sends you to evict a node that re-anchored the log past this one, as it does of later records on the other logs. Go through who lost access lately, and take it away again.

An end of sessions can be among them too: everybody signed out, or one person. Run [`crewlet iam invalidate-all`](backup.md#the-last-step-is-crewlet-iam-invalidate-all) afterwards, which ends every session again.

`crewlet retention status` says how many records a node left out, by the generation that was opened after they were written, and names the newest. A database put back from a backup says the same once it has caught up. **Settings › Backups & retention** says it under the log's checks. Each one also raises [`records_gated`](../reference/alarms.md) and leaves a `statelog_record_gated` line with the `gate` `row_lost`. To repair what is missing, make the room, page, task or repository again. What was written to the lost one doesn't come back with it. A task that waits on a lost one goes on waiting until somebody takes the wait out.

A write that fails as `row_lost` was on its way while the loss was decided. Make its object again first, then send it under a fresh operation id.

#### After this node's database was replaced

If this node's replicated database was lost, or replaced by an older copy, its rows can be from before a reanchor of a log. While another data node still serves the log, there is nothing to do here: this node takes that one's rows. Nor is there where this node still has a [snapshot](#snapshots) of its own from the generation that is open, and the log still holds what it wrote since: it takes its rows from there, and the log brings the rest. What follows is for when neither is left.

Run the verb. It names the `replaced` case and, where nothing is lost, **goes on in the generation that is open already**, whoever opened it. That generation's record says which rows were re-anchored and how far they had read, so this node reads the log again from where the log and its own rows still agree, and drops exactly what every other node dropped. It writes nothing to the log.

**It asks you only where something is lost.** That is a record which the re-anchored rows had read, which a restore took from the log, and which these rows lack; or a part of the log that the [trim](#the-trim-floor) removed and these rows never read. The verb then refuses, says which records, and names every other log that asks the same. One database held all of those logs, so decide about them together:

1. **If you still have the database that was replaced**, stop the node, move its present database and the `-wal` beside it aside, put the replaced one back with its own `-wal`, and start the node again. Keep what you moved: one database holds the rows of every log, and the answer speaks of one. So the one you put back may lack records that only the moved one holds, of this log or another. If it does, put the moved one back the same way, and the verb asks again.
2. **If you don't, put this node's newest backup back** the same way. It can hold more than the rows the node has now. One from the open generation goes on with no command at all, as long as the log still holds what comes after it.
3. Otherwise re-run with `-force`, for each log it named. The rows then go on without those records, for good. They no longer match what the open generation was opened over, so the verb **opens the next one**, and its answer names both (`over`), and what it went on without (`lost`, and `gone` for what the trim took). That is what is lost when the verb runs: if a trim took more since it asked you, the answer names that too. If a backup brings back rows you gave up that way and the database is then lost again, the verb asks about them again. Where a trim took them since, the question and `gone` name them. It skips nothing the log holds of the open one. **That makes the loss final**: a node that comes back afterwards takes this node's rows, whatever only its own held. The question names, for each of those records, every node whose rows may still hold it, in whatever generation it stands, evicted or not, and it says where that can't be told. The answer names them again (`holders`). So if one of them can still come back, start it first, and readmit it where it is evicted, with `-force` where the refusal names that: on this node, or, where the answer says that this node's rows can't, on another one that isn't evicted and follows the log, or, while the log still holds its beginning, on a new data node with an empty database. With no such node left, one that still follows the log counts again a minute after it was started, and the verb then offers its snapshot. What none of those holds, only the replaced database keeps: put it back, and keep the present one. Then run the verb again a minute later: its answer says which node's rows to go on with. **Each way can lose something**: the other node runs and holds what the log lost, but its rows go on without records that the log holds. The answer then says what going on here gives up, and what going on there gives up. `-force` goes past that node only where the question names every record that its rows alone hold. Where they may hold more, such as what a trim took or records of its own that a restore lost, no flag does. You then choose: run the verb on that node, or stop it, re-run here and start it again afterwards, and it takes this node's snapshot. Where the verb sends you to evict nodes instead, it first says how many records of the log that gives up, until this node serves again. It says so where they can't be counted: where a node's rows part from the log, only that node can tell.

**It asks too where no node was ever seen in the open generation.** The reanchor that opened it may have stopped right after its record, and then nobody decided about what that drops. So the verb counts those records as well, names the newest and refuses unless you pass `-discard`, and it asks again about what that reanchor was to go on without. One that was done, but whose node wrote nothing afterwards and published no position there that still stands, looks the same and is asked about once more. It's the same in an evicted peer's generation.

**It asks about what the replaced database had read itself**, whichever case the verb names. A log that was built again, or restored from an older copy, may no longer hold the records this node had read before that. Its rows held them until its database was replaced. Its row in the positions register still says how far it had read, until it stands in a generation of the new log. So the verb names that record, and refuses unless you pass `-discard`. With that flag it opens a new generation, or the next one over the generation that is open, since the numbers past these rows were given out there already. Only where [another node serves the log as it is](#after-a-nodes-rows-were-moved-aside) it opens none. It asks the same where the log still holds that record, in a generation this reanchor goes past: a trim removed the record that opened it, and the node that wrote there is evicted. If you still have the replaced database, put it back instead, as in step 1 above. An evicted node that went on may hold the same rows: if its database still exists, start it first, wait a minute, and readmit it. This node then takes its rows. A readmission before this node has seen the other one's row can be refused as `wrong_stream`. The question also comes where you evicted that node after this one's database was replaced, which already gave those rows up: the register doesn't say which came first. The answer names what was given up (`read_before`). A node writes its row every 10 seconds, so a database lost before the first one that covers a record isn't asked about for that record.

**It asks about what a restore brought back from before these rows.** Rows that began on a log the trim had shortened lack its first records. When a restore brings those back, the log holds them and the rows still don't. Every generation record says which records its rows went on without, so the verb counts exactly those, names the newest, and refuses unless you pass `-discard`, which makes them void on every node for good. To keep them, stop the node, move its replicated database and the `-wal` beside it aside, and start it again. It then reads the log from the beginning, and you give up what only its own rows held. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. Where a trim has shortened that log since, it takes the snapshot of a node that holds them, or goes on from the log's first record, with the flags the verb names then.

**And where these rows reach past a restored log**, but the ones in the open generation read that log from an earlier point: what those read and these never did is counted the same way, and `-discard` gives it up. To keep it, stop this node, move its replicated database and the `-wal` beside it aside, and start it again. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held.

**It opens the next generation, unasked,** where nothing is lost but these rows hold more than the ones the open generation was opened over, records of a log that is gone for example. Nodes in one generation always hold the same rows. This node first reads every record of the open one, and the answer says why it opened another (`holds_more`). On a log the trim has shortened it asks for `-force` even so: an eviction of this node can be among the removed records. If the trim has removed one that these rows never read, it asks as above.

**A trim can have taken the record that opened that generation.** Where this node wrote there and the log still holds one of those records, it stood in that generation, so it goes on over it the same way: `-force` opens the next one, with every record of it that is left. The answer names the generation as `opener_gone`, and everything the trim took as `gone`. Nothing says any more which of that a backup's rows still hold, nor which rows that generation was opened with, so what they held is lost too, and so is any eviction among the removed records: look at `crewlet retention status` afterwards. A node that you retired long ago can count again for that reason. `-force` goes past it like past one that died before you evicted it, keeps what the log holds, and names it in `given_up`. The verb asks for `-discard` as well where it can't tell whether that generation still counted. It then says which of these it is:

- The trim's floor can't be read, or names a later generation in which this node left no record, or is from before a restore of the log: a later generation may have made this one's records void. With `-discard` the node goes on over this one all the same and applies them.
- The log holds records stamped with another generation, by a node that isn't evicted. The missing record said whether they count, and they are dropped.
- The log holds no record of this node in it. A node that was evicted may have opened it, or this node stood there too, only read, and lost that with its database. `-discard` gives up what the others wrote there. If one of them can still come back with its rows, start it instead. Where it's evicted, wait a minute and readmit it. This node then takes its snapshot, which keeps them.

**The answer can name a second step.** Where only an evicted node went on into a later generation, this node stops again at that one's record, and the answer says so. Run the verb once more then: it names the [`abandoned`](#a-node-a-peer-re-anchored-past) case.

**Rows that end before the log's first record** go on too. While a node that holds more runs, this one takes its rows by itself. Put this node's newest backup back first if you have one, and keep the present database. Otherwise `-force` goes on from the rows this node has and what the log still holds: the verb names the records between them, and gives them up for good.

What it can't follow, it refuses:

- **Another node that isn't evicted wrote in that generation, or in a later one.** Start that node if it can still come back, and this one takes its rows. If it is gone for good, evict it first. Rows that reach past the log's end, or that a trimmed log no longer goes back to, can evict nobody, not even a node the log has a word on: this node can't read up to that word. Rows that end below what a trim may take at any time can evict only a node of which the log still holds an earlier eviction or readmission, and the refusal names those: evict them first. Then stop every other node and re-run with `-force`: it goes past the rest, and gives up what only their rows hold. It gives up those of one that runs [in one case only](#a-running-nodes-rows-are-kept-with-one-exception).
- **The generation's record doesn't say which rows it re-anchored.** Put the replaced database back, or this node's newest backup, and keep the present one. Without either, on a log that still starts at its first record: stop the node, move its replicated database and the `-wal` beside it aside, start it empty and run the verb again there. That gives up what only the older copy held. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. On a log the trim has shortened the same way needs `-force`, and it also loses everything the trim took that no other node holds: the node goes on with what the log still holds of that generation. So **keep the files you moved**. The verb says which of the two it is.
- **A peer that isn't evicted holds more than these rows**, of history the log lost. Nothing has to be lost then: evict *this* node and re-anchor on that peer. This node takes that peer's rows; readmit it there then. Only if the peer is gone for good, evict it, or pass `-force` where no node is left whose eviction the log takes.

A reanchor that skips records another way, on rows that weren't replaced, asks too: where this node or one that isn't evicted wrote in a generation it skips, the verb refuses, says how many records there are and who wrote them, and names the newest. Where a trim removed the record that opened that generation, nothing on the log says which rows it was opened with, and the refusal says so: what those rows held and this node's don't can't be named, and is lost too. `-discard` gives all of that up for good. Where the record that opened it is still there, the verb asks about each record that those rows held and that neither the log nor this node's rows do, as long as another node may still hold it that isn't evicted, or whose eviction isn't known to be later than the loss, and names the nodes that may, by the register or because one opened a generation with those rows: whoever takes this node's rows loses it. One whose database [can't say how far its rows have the log](#the-join-runbook) is among them, unless the log shows that all it lost came after what that node had read. Where one of those runs and the log shows more of it than its row in the register, the answer says so: re-run in a minute, before you give a flag. This node's rows name what they read, so it knows that of itself. Only where they no longer do, for a record that a trim passed long ago for example, the answer says that nobody can tell. Keep a copy of both nodes' databases then. It asks that whoever wrote there. Where the positions register can't be read, nobody can say who may hold the record, so it asks about each and names no node. Evicting a node gives up what that node alone has, not what the log still held then. For one evicted before the loss the answer names both ways: readmit it and go on with its rows, or evict it once more. Where only nodes evicted since may hold it, it asks nothing, and the answer lists it as `lost`, without `asked`. What an **evicted** node wrote there is void without a question, since the eviction gave it up, and the answer says how many such records there were. Only where a trim took that generation's record does the verb ask about those too, since this node may have read them before its database was replaced.

A record can also land while the verb runs, from a node that hadn't read of the reanchor yet. The verb's own record lands only as the next one after what the verb has read. If a record that it would give up landed first, it commits nothing and names that one, with `-discard` too, and the node that wrote it goes on. Stop that node, then re-run the verb without the flag: it names all that it would give up. Or keep those records by giving this node a snapshot of that node's rows.

If one of those records can't be read, the verb refuses with `-discard` as well: it doesn't give up what it can't name. For a record signed under a key this node can't open, it names the record and the key, and the node's warning `fleet_key_shut` names the one that its `secrets.keys` needs: add that, restart the node and re-run.

### A log that ends before what this node had read

A node's replicated database can be lost while the broker comes back from an older copy, or empty. Then neither its rows nor the log hold the newest records that it had read, and nothing on either shows it. So each data node remembers beside them how far it had read every log. On its start it compares that with its rows and the log, by the record and not by the number. A linearizable read's barrier carries nothing, so it is never the record that counts. Three places say it, and the one that reaches furthest counts:

- its own database (`store.path`), written after each heartbeat and as the node stops, but not while rows that came with a snapshot wait to be held against it;
- its row in the positions register, which lies in the broker;
- the manifest of its newest own [snapshot](#snapshots).

Where neither the rows nor the log hold that record, the node logs `statelog_read_before` and answers nothing from that log: every read and write is refused as `wrong_stream`, `crewlet retention status` leads with `NOT READY <domain>: wrong_stream (read_before)`, and the `log_stopped` [alarm](../reference/alarms.md) names the ways on. It still reads what the log has. The question stays over a restart, and where a trim passes the record in the meantime. Three things end it, and each does in all three places, so that nothing older asks again: the log or the rows hold that record again; the node has taken the rows of one whose reanchor gave it up; or somebody [evicted the node](#eviction) after it had read that, also where it was readmitted since. A snapshot that it takes for any other reason leaves the question open.

If all that's left is a manifest or the node's own row in the register, and that can't be read, and both databases are empty, the node asks too, about each log that holds a record: nobody can say whether it had read more. A manifest that you repair, or a newer snapshot that reads, answers that by itself. The row doesn't: the node writes it anew as it runs, so that question stands until you re-anchor the log.

The ways on, the one that keeps most first:

1. **You still have the replaced database.** Stop the node, move its present database and the `-wal` beside it aside, put the replaced one back with its own `-wal`, and start the node again. Keep what you moved: one database holds the rows of every log, and this question is about one. So it can hold records that the replaced one lacks, of this log or another, as after the node had taken another's snapshot in between. If it does, put it back the same way.
2. **The node has a snapshot of its own that reads further.** `crewlet retention reanchor -stream <log>` says so, and which command [puts it back](#putting-a-nodes-own-snapshot-back).
3. **You have a [backup](backup.md) of this node that reads further.** Stop the node, move its replicated database and the `-wal` beside it aside, put the backup's copy of that database in its place, and start the node. Then its rows reach past the log's end, and you re-anchor the log.
4. **Another data node has read further**, with its rows past the log's end. Re-anchor the log there. This node then takes that node's next snapshot, and its own is replaced. So first compare how far each reaches, and where this node's own snapshot reads further than that node's rows, put it back, keep the present database, and re-anchor here instead.
5. **None of these, or you emptied the broker on purpose.** `crewlet retention reanchor -stream <log>` names what goes for good, and takes `-discard`. The node then goes on from what the log holds. Where [another node serves the log](#after-a-nodes-rows-were-moved-aside) this opens no new generation. On an emptied broker each log that this node had read a record of asks, so run it for each that `crewlet retention status` names.

**Ways 1 and 3 stop the node and start it again, and the others need no restart.** Where any node raises `stream_copy_short` or `stream_writes_stopped`, act on that alarm first: the copies it names [may be the last whole ones](deployment.md#where-the-stopped-copies-may-be-the-last-whole-ones), and a start can cut them down. A stop by hand isn't refused as `crewlet fleet restart` is, so copy this node's `stream.store_dir` before that start too.

**A reanchor on another node asks about this one first.** Where this node had read a record that neither the log nor the other node's rows are shown to hold, the verb there names this node, the record and how far this node's newest snapshot reads, and refuses. Look on this node, and put back what it can. To give it up, evict this node on a node the log takes an eviction from, or pass `-force`. Where the other node had lost the same record itself, its question names this node too, and `-discard` answers for both. A node that only just started, or that still reads the log from a snapshot, stops no reanchor. One whose database [can't say how far its rows have the log](#the-join-runbook) counts here where it last stood, as if its rows still read: nobody can show that they hold less.

**Where nothing that is left knows more, nobody is told**: a node with no peer that lost both its databases and has no snapshot, whose broker came back from an older copy too, or one that was put back as a whole to one point in time. `crewlet restore` does the latter on purpose, so it asks nothing. Nor is a node asked that was away for so long that a trim passed the record before it started again, or about what it read after its last heartbeat if it crashed.

##### After a node's rows were moved aside

Several ways out of a restore have you stop a node, move its replicated database and the `-wal` beside it aside, and start it again, so that it takes the log as the others have it. What only its rows held is given up by that, and **the node asks about it once**: its own database still says how far it had read. The refusals and the `log_stopped` alarm then name the nodes that serve the log as it is, and the command that answers:

- `crewlet retention reanchor -stream <log>` names the record, says whether a node may still hold it, and prints the command that gives it up.
- With `-discard` the node goes on beside the others. Case `served`: another node that runs, isn't evicted and asks nothing itself follows this log in the same generation, and the log holds the very record that its rows end at. So does one whose rows hold none of the log's records yet, while the log still begins at its first one. No generation is opened, so no other node stops or takes a snapshot. If the command fails, run it again. The node remembers what was given up, and an older snapshot of its own doesn't bring the question back.
- A node that may hold more than the log comes first all the same: the verb names it and refuses until that node is evicted, on a node that serves the log, or its rows are moved aside. Until then no node can write to the log (`log_truncated`), and `-force` doesn't change that: it opens nothing while another node serves the log, also where the command is repeated, and its answer names the eviction that is still to be run.
- **A node that counts and isn't running comes first too**, where no other serves the log: a generation opened now would keep it from its own log once it is back. Not one that asked itself when it stopped, since it would refuse the log as well. Start it and run the command again a minute later, evict it, or pass `-force`. If its rows are from before the restore, the verb says so, and they are moved aside before it starts. A node without rows on a trimmed log can't evict it, nor can one whose rows end below the trim's floor, as after a restore from before that trim. There the status and the verb name `-force` alone for one that is gone for good.
- **So does a node that runs and doesn't say whether it asks something itself**, as right after it took a snapshot: it may serve the log. Run the command again a minute later. If a node still doesn't say so by then, it is taking a long snapshot (wait for that), can't settle it (its log says why, `statelog_read_before_unjudged`), or runs an older version (upgrade it). Pass `-force` only where none of that ends it.
- **A node that asks can still evict another**, so the last one left goes on past those that are gone for good. The exception is a node without rows on a trimmed log, or with rows that end below the trim's floor: its eviction is refused, and it goes on with `-force`. The command reports that log as `pending`: the eviction is on it and counts for the reanchor, and this node applies the record once it is answered.

**A data node that was away since before the restore** refuses its rows when it comes back, and until that is settled the nodes that serve the log refuse to write to it (`log_truncated`). So move its rows aside before it starts, or evict it. After the first it asks once, as above, and after the second about [what its eviction doesn't cover](#a-node-a-peer-re-anchored-past).

**About what a replaced database had read by its eviction, an evicted node asks nothing**: the eviction gave that up, and the answer of `crewlet retention evict` names what it had read and the log doesn't hold, by the node's last report. It says when that was, or that there is none, and what isn't in it is given up too. What it read after the eviction, or within ten seconds before it, it still asks about. While another node serves the log, answer on it as on any node. While none does, a reanchor on it is refused: evict it once more (with `-force` while it runs), which gives that up too, or readmit it and answer on it. [Removing a node](fleet.md#removing-a-node) evicts it too, and says the same before anything is done: of a node that is down it is refused without `-without-copies`, and one that runs is answered first. Neither names what the node had read before the log was re-anchored, since that reanchor decided it. One that was forced while the positions register couldn't be read gave it up without naming it, and nothing names it later.

Run it for each log that `crewlet retention status` names. If you do need what only the moved database holds, don't answer: stop the node, move the present database aside and keep it, put the other one back, and re-anchor the log there, which gives up what was written to the log since.

### Putting a node's own snapshot back

```
crewlet retention adopt-snapshot -stream CREWLET_TRACKER_LOG
crewlet retention adopt-snapshot -stream CREWLET_TRACKER_LOG -confirm 2031-04-02T03:00:00.418226517Z
```

Run it on the node that asks. The first call says what the snapshot holds and what each log does then, and prints the second. **The snapshot is put back whole**, over the rows of every log:

- A log that still holds everything since is read again from there, and loses nothing. So is one that lost only the barriers of linearizable reads, from the last record that the snapshot holds of it.
- Where one doesn't, because a trim removed some of it (also where the log now begins right behind the snapshot and nothing says that the trim removed the very record it ends at), because its rows hold a record that neither the snapshot nor the log does, or because the log was re-anchored since the snapshot was taken, the command refuses, names that log and the way on, and changes nothing. A record that a log lost from its middle, and that only this node's rows still hold, is such a record too: the refusal names it, and what a reanchor gives up instead, and leaves the choice to you. While it runs, it holds the trim of every log, and looks at each once more under that hold.

**A node that nobody else can help goes back by itself**, to each snapshot once at most: where a log no longer holds what it has to read next, as for an empty database in any company older than `min_age`, no node offered a snapshot it could take, and no other data node is running. One that is stopped doesn't keep it from that, evicted or not. It goes by the check of the command, so nothing is lost by it either. `statelog_own_snapshot_put_back` says so, and `decide` in it lists the logs that need a reanchor then.

A node that comes back later and had read further than one of these logs reaches refuses its own writes to that log until the reanchor.

**Where its snapshot helps none of the logs that wait for one, the node leaves it where it is**, asks again less and less often, and goes on reading its other logs. So it is where another node re-anchored the log since the snapshot was taken, even if that node is stopped for good, or where the log lost records from its middle and the snapshot ends before them. `statelog_own_snapshot_not_put_back` gives the reason for each of these logs and the way on, and the log waits until you act. After a reanchor, `crewlet retention status` names what to do. Records lost from the middle come back with the node that applied them, which the same line names: start it again unless it runs, and this node takes its snapshot once it has one.

While another data node is running, or nobody can tell whether one is, the node changes nothing either. Where its snapshot would help a log, fits, and would replace no last copy of a lost record, the same line names the node that runs; otherwise it gives that reason. Either wait until another node has a snapshot that the logs go on from, which this node then takes by itself, or run the command. A snapshot of its own that every log still goes on from is taken like another node's, in a fleet too.

**This re-anchors nothing.** The node goes on refusing each log that the snapshot reads further than, and each other one it still asks about, also after a restart, and where others wrote to that log in the meantime. The answer lists the `reanchor` commands for those. Each says what it would give up, now over rows that hold more, before you pass `-discard`. The snapshot stays where it is.

### A log that was restored twice

A log that was restored first from a copy that is too old and re-anchored there, and then from a longer one, holds records again that the first reanchor made void or couldn't name. Re-anchor it once more after the second restore. That reanchor settles each of these, for every node:

- **What lay past the first reanchor's record** counts again: the log shows another record there, so that reanchor is over. A node that starts empty later reads what the others hold.
- **If a later restore brings that reanchor's own record back**, it counts again, with what it said of the ones before it: a write it refused stays out. Where a trim took that record since, the last point applies.
- **What the first reanchor had given up** (a generation that only an evicted node held, one that it went past, or records that you discarded there) stays given up. Where the log doesn't show that reanchor any more, the next one names these records and takes `-discard`, each time a restore brings them back. To keep them, stop this node, move its replicated database and the `-wal` beside it aside, and start it again. While the log is whole from its first record on, the node reads all of it there and needs no other node. Once a trim has passed, it takes the snapshot of another data node, one that isn't evicted, holds them and runs. Either gives up what only this node's rows hold. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held. Or put a backup from before the first reanchor back, and keep the present database. While the log holds the reanchor that gave them up, nobody is asked again, a node that took its rows included. A node started from a backup from before it can be.
- **What a node wrote that these rows hold evicted** is applied by nobody who goes on from them, though it may have been accepted: before that eviction, after a readmission that a trim took, or on a log that never held the eviction. The reanchor names it, with when the node was evicted, and takes `-discard`. It asks nothing only where the log still proves that the record was refused: it shows an eviction below the record, and that this one applied. So where a trim took that eviction, the question can include records that were refused. It is asked once: after `-discard`, a restore that takes that answer from the log doesn't bring it up again. Only a reanchor that has to be `repeated` asks once more, since the log can hold more of such records by then.
- **What a trim had taken, and these rows went on without,** is named and takes `-discard`, also where the shorter copy came between. What was written on the shorter copy in place of it is told by its generation. Only for a node that hadn't read of the earlier reanchor is it told by when it was written. So where such a node's record carries an earlier instant than that reanchor's (the broker's clock ran ahead then, or a later leader's is behind), the one that it had written over can be back without being named.
- **What the log holds below the place where these rows go on, and they lack,** is counted, named and takes `-discard` in a `repeated` reanchor. An earlier one can have put them at the end of a shorter or trimmed log although their history had gone another way before that, and a reanchor that goes on from there never reads what the longer copy holds below. It is kept in the same ways as what the first reanchor had given up.
- **Where a trim took the first reanchor's record too**, only a record behind it that this node's rows hold shows that it is gone: it is from before that reanchor, and from there on the log counts again. So does a log that starts at record 1 again without it. Otherwise what lies behind it stays void. The trim's floor row says which reanchor its node stood in. If it names that one, and the log still begins with the record that this trim left, the writes behind it were refused, and the answer names them (`refused_behind` in the API). If it doesn't, they may have been accepted, so the reanchor names them and takes `-discard`. Another data node's snapshot, or a backup from before that reanchor, keeps them if its rows hold them. The same question comes where the log holds another record at the reanchor's place, but a newer one that nobody can name any more had cut it off.

A node whose rows end right below a trim whose row doesn't say what it removed isn't asked to re-anchor. It carries on with `statelog_checkpoint_unverified`, and what an earlier reanchor of its rows makes void stays void there, without a further word.

### A node that was away since before a restore

A data node that was away since before the restore, for longer than the usage log keeps a record (181 days), can lack records of that log and not know it: where the aged ones end exactly at the next one it would read, nothing shows it. (Where a trim removed them, the node notices and asks for a snapshot by itself.) It has nothing to re-anchor, so give it a snapshot. A node that logged `statelog_adopted` since it came back has one already and needs none of this. Do it only once every log is re-anchored on the node you chose, and `log_truncated` and `log_stopped` are gone:

1. Check with `crewlet retention snapshots` that another data node, one that ran since the restore, has a snapshot from after it. You cannot choose the donor, and a snapshot holds only what its donor holds: one that went on with `-force` passes on what it lacks.
2. Stop the node that was away, and move its `crewlet-replicated.db` and the `-wal` beside it aside. This gives up its rows of **every** log, so never do it on the node you chose. The node [asks once](#after-a-nodes-rows-were-moved-aside) afterwards where the log lacks records that they held.
3. Start it. It adopts a snapshot. Delete the moved files once it is back in service.

If it finds no snapshot (`statelog_no_snapshot_offered`), stop it, put the files back and start it: it serves again, still without those records.

## Proving a restore

A node [reads its own newest backup back](backup.md#every-data-node-backs-itself-up) once a day, and checks every byte it copies [to a bucket](backup.md#off-the-node-to-a-bucket) on its way. A copy off its host is read by nobody until you do, once it is [fetched](backup.md#restoring-from-a-bucket):

```
crewlet retention verify --restore -dir /var/backups/crewlet
```

The one verb here that talks to **no node**: running it through a running engine would have the thing under test test itself. It verifies the newest artefact under `-dir` as [`crewlet restore`](backup.md#restoring) does (every file against the digest the backup recorded, and whether this build can restore it), then restores its store copies one at a time into a scratch directory under `-dir` (or `-scratch DIR`) and opens and integrity-checks them, to establish that the artefact alone is enough. The scratch directory needs room for the largest store copy (the manifest's `stores[].bytes`), is never the system's temporary directory, and is removed when the check ends or is interrupted. It writes nothing to the live store and takes no lock on it.

It prints what the artefact holds (when it was taken and by which node, each store copy, its estate as `crewlet backup` names it, with its size and migration count, and every domain's generation and sequence) and then **exits non-zero past its cadence**, default 30 days (`-cadence`). The default is derived: `min_age` is 7 days, so a restore path broken for longer than one replay window means the log can no longer bridge the gap between an artefact and the present; monthly gives four windows of margin.

Its refusals are the restore's:

- **A directory with no manifest is debris**, not a partial backup: the manifest is written last, so its absence means the run did not finish.
- **A file that is not the one the backup wrote**: a store copy, stream snapshot or object whose size or SHA-256 differs, or a store copy that does not open or fails its integrity check.
- **A backup a newer build took**: a schema version, state log or manifest field this build does not know.
- **An artefact naming no domain position**: a restore replays from that sequence, and there is none.

Put it in cron.

## Removal, deletion and what a purge does not reach

Three different things:

- **Removing** a task hides it. The rows stay; a restore brings it back. With its subtasks, whoever holds an unfinished one is told that it went, and gets a turn on it when it comes back.
- **Deleting** writes a marker. Every data node drops every record about that task, for ever, which stops a redelivery months later resurrecting it.
- **Purging** removes the rows, on every data node as each one reaches the record.

```
crewlet worklet purge <item> -reason "why" -confirm <item-key> [-op-id ID]
```

`<item>` is the task's key or its id. The purge removes every row the task's own records wrote: comments, body revisions, every inbox notice, turn record and dependency-mirror row about it, and the content of every history row (a history row carries its record's whole change). One account survives, the purge's own: its history row and the project lead's `purged` notice, which say that it happened, to which key, by whom and why. Beside it stays a **skeleton** of the task's history: the rows that moved a count (creation, a removal or restore, each change of status, assignee or project), each cut to its kind, its instant and those three changes, because the work flow answers the past by walking them backward and a purge takes the task out of that series only from the moment it happened.

The confirmation is the task's **key**, checked against the task `<item>` resolves to; nothing is destroyed on a mismatch. The id may be what is on the command line, so repeating it would confirm nothing, while the key has to be looked up. There is no project to name: the task's own row says which project the record is filed under. The **reason is required** because it is the only thing that survives: the deletion marker's reason is the entire account of what used to be at that key. A purge is an **operator gesture**: `admin`, held by a person or a token (a person's session asks for a recent proof first), never an agent and never the engine, because nothing else can be asked to confirm it.

It answers the same three-valued outcome every write here has:

- `pending`: the record is on the log and each data node's rows go as it reaches them; do not run it again.
- `unknown`: retry, passing the printed operation id back in `-op-id` so the retry cannot append a second purge. If the first had landed, the retry answers `applied`, at the first purge's position, rather than finding the task gone and refusing. Pass it back exactly as printed: the id carries the instant it was minted, which a node judges the retry by once its operation ledger may have lost the first purge's row to the thirty-day sweep, and there it answers `unknown` again rather than purging twice.
- An id of your own making is refused (`op_id_invalid`): it carries no instant, so no node could tell whether it already ran. So is a printed one altered on the way back (trimmed, spaced, or grown past 128 bytes), because the broker carries the id in a header that trims its ends and rewrites a line break, and would deduplicate it as another operation.

A purge names **one** task, so its **children are moved, not destroyed**: each direct child re-parents onto the purged task's own parent, or becomes a root when the purged task was one, and the subtree's depths and ancestry are rebuilt. Destroying the subtree would destroy work nobody confirmed; leaving it would leave children pointing at an id that resolves to nothing.

What it prints deliberately gives **no time guarantee**: an offline or evicted disk retains its copy until replay, adoption, replacement or destruction.

### A repository

A repository the company [hosts](../concepts/gitlet.md) is removed by the configuration, not a command, in three timed stages:

- **Deleting** is removing it from `code.repos`. At that activation it takes no push, and its refs and packs stay; declaring it again under its name restores it as it was.
- **Purging** follows `code.deleted_retention_days` after the deletion (unset, 7 days). The `code-retention` duty removes the repository's rows in bounded steps, each one record every data node applies, paced to a third of each node's write lane; the last leaves only its deletion marker, which drops every later record about the repository on every node, for ever. The last step also deletes the key the viewed marks of its changes were digested under: those marks are each person's own, which no purge reaches, and name no file once the key is gone and the code log is trimmed past its record ([Viewed files](../concepts/gitlet.md#viewed-files)). A purge once begun is finished whatever the retention says, since it has no undo, and the name is free again once it is. One begins only on a node serving the revision the fleet is on, so a node that failed to apply a longer retention never purges by the shorter one it replaced.
- **The bytes** go a day after that: once no row names a pack, the [object collector](../concepts/object-store.md#collection-and-audit) deletes it like any other object nothing names.

A repository a tool made is deleted by the tools rather than the configuration, and purged the same way. The `code-retention` duty also deletes:

- A seat's own **scratch** repository, once idle (no push, rename, settings change or restore) for `code.scratch.idle_days` (unset, 7 days), unless a live turn holds it; it is then restorable and purged like any deletion.
- A renamed repository's **old name**, which keeps redirecting for a month and is released by the duty after it, one small record a name ([Repositories made by tools](../concepts/gitlet.md#repositories-made-by-tools)).
- A branch a seat set in its own namespace (`refs/heads/seats/<handle>/`) that nobody has set for **14 days**, through a push of the engine's own whose row keeps the commit to restore it at, unless a live turn holds it, it is its repository's default branch, or a live change proposes from or into it ([The ref lifecycle](../concepts/gitlet.md#the-ref-lifecycle)).

Inside a repository that is not deleted, three horizons are kept by the records that apply to it, never by a sweep:

- A push row expires **181 days** after its push, the same half year as the [usage history](#old-data-is-not-cold-data).
- A deleted ref's tombstone expires after **48 hours**, or sooner, oldest first, once the repository holds 100 000 of them.
- The record of the object a forced push or a deletion left expires after **14 days**, by the repository's next push whose record has room for it (see [ref tombstones and ref drops](../concepts/gitlet.md#retention-and-history)).

A [change](../concepts/gitlet.md#changes) and its revisions have no horizon of their own: they are kept as long as their repository is, and its purge removes them. Each data node's index of their words drops them within one rotation after the purge's last step ([Searching changes by their words](../concepts/gitlet.md#searching-changes-by-their-words)). Published layers need no horizon: `code_layers` holds at most 32 rows a repository and `code_layer_parts` at most 16 a layer, each publication replacing what it supersedes in place (at most 544 rows a repository, removed by its purge). The code log is trimmed by the same six terms as every other log; a push record names its pack and never carries it, so trimming the log removes no repository's bytes.

## The configuration archive, and the one thing a purge cannot reach

Every node keeps its **own copy of every configuration revision it has ever met**, in `company_config`: one row per config write, per node, each holding the whole document.

**The revision sweep** bounds it. It is part of the ordinary maintenance tick and runs on **every node**, not under the fleet singleton: each node owns its own copy, so a singleton would tidy only the node holding the duty. It keeps everything created or activated inside **400 days** (a row is dated by the later of the two, activation being the fleet's latest one this node knows of, so a revision the fleet re-activated yesterday stays, even on a node that refused that re-activation) plus, **whatever their age**, the revision this node boots on, the fleet's revision as it last saw it, and the whole parent chain behind each. Those are two rows on a node that refused the fleet's revision and runs the one before (see [what a node's own store keeps](../concepts/control-plane.md#a-nodes-own-store-keeps-three-facts-apart)): what it starts on, and what it restores when the fleet's pointer is gone. Chains are kept by id rather than date because a revert re-activates an older revision and `crewlet config diff` walks it, so a swept ancestor turns both into an error naming a vanished row, and a company that has not changed its configuration for a year boots on a revision older than any horizon worth setting.

Four hundred days is an annual cycle plus five weeks: the gestures that reach furthest back into configuration history are annual (a repeated reorganisation, a compliance review, a renewal), and exactly 365 days makes finding last year's revision a coin flip. The floor is the **audit log's own horizon** (31 days): an audit row naming a revision must still be able to open it, so this can never be set below that.

**A revision is a copy of the org chart it ran.** A human seat's `email` and `contact` account ids are in every revision that carried them, on every node and in every backup, and removing the seat writes a *new* revision rather than reaching the old ones. They leave the store when the sweep takes their revision, and a backup when the backup is deleted.
## Old data is not cold data

There is no tiering, by decision. Every data node holds the whole corpus in one SQL database: a task filed three years ago is read at the same cost, searched by the same index and replicated as many times as one filed this morning. The log in front of it is trimmed; the tables are not, except the usage history, Ask Crewlet's conversations, the chat transcript and the seats' executor sessions (each with its own horizon) and the bookkeeping tables each node sweeps, all below.

So the storage forecast follows how much a company has ever done, not how much it is doing now. Read the numbers below before the fleet is large.

Four replicated table sets keep their own horizon.

- The **usage history** (each data node's company days: spend, turns, page reads, schedule fires) is kept **181 days**: a ninety-day window, the ninety days it is compared with, and the day a moved clock can touch. Nothing sweeps it: every record for a day deletes the rows older than that day minus 181 in the same transaction that writes it, on every data node, and the stream's own age bound forgets the same days. See [Replication](replication.md#the-compacted-domain-each-data-nodes-day).
- Ask Crewlet's conversations: one nobody has touched for 30 days is purged by the trash reaper through a record every data node applies (see [Running Ask Crewlet](assistant.md#retention-and-erasure)).
- The chat transcript's horizon is the company's to set: see [the chat transcript's horizon](#the-chat-transcripts-horizon) below.
- The seats' **executor sessions**: one row per turn, naming the sealed object its harness's session is kept in. Every way a row goes is a record every data node applies.
  - A turn's end deletes exactly the ended turns of its conversation that its first launch was handed (the session it continued, the endings it was told and the sessions it was offered beside it), since its own session and account now hold them. A turn its launch was not shown (one that ended beside it, or one past the sixteen endings a launch is told) stays, and the next turn is shown it.
  - Past a seat's `turn_engine.conversation_session.max_bytes_per_seat` (64 MiB by default) a capture releases the seat's oldest ended sessions, keeping how each turn ended and dropping only its object. The same figure is the allowance of the seat's saves of its running sessions, whose replaced objects the [object collector](../concepts/object-store.md#collection-and-audit) deletes a day and more later, so a seat's objects reach up to twice it ([saved as it works](../concepts/code-sandbox.md#a-running-jobs-session-saved-as-it-works)).
  - The trash reaper deletes a row untouched for the company's `turn_engine.conversation_session.retention_days` (30 days by default), ended or not, never while its turn's run is live, and takes the row's tombstone with it (no record decided before the delete can land that late).
  - It also ends a turn as `lost` when the turn never ended, a day has passed since its last record (its newest capture, or the `begin` that opened the row of a turn that captured nothing) and no run of it is live. Until ended, the session holds the seat's budget (which only releases ended turns' sessions) and its begin holds the session it was handed against every release but a [retirement](../concepts/conversation-sessions.md#a-session-that-ran-out-of-context-is-retired).
  - A seat that leaves the company takes its rows with it once its [mailbox is retired](../concepts/seat-ownership.md#the-removed-seat), by one record every node applies in order, which also refuses a capture or an end decided before it and landing after. That record goes with the same retention.
  - A person's removal does not reach the sessions: what they said to a seat stays in the sessions of the turns that read it until each row goes by one of the ways above, the retention at the latest.

The **access history** (what each seat was told about its own access, every SSH certificate the engine signed and command it ran or a person denied, every verdict on a [delegated request](delegated-decisions.md), and every step of a growth act: a call made, a held call's ask, answer and outcome, on `CREWLET_ACCESS_LOG`) is kept for the company's `access_history.retention_days`, **400 days** by default, settable from 90 to 3650. The trash reaper expires it an hour at a time, by one record each hour that every node applies by the broker instants its rows hold, so every copy deletes the same rows. Each seat's newest told record stays whatever its age: the seat's next turn is diffed against it. A removed seat's told records are forgotten at the reaper's next pass, by a record that also keeps a turn racing the removal from being told into it; its certificates, commands, verdicts and growth steps stay to their retention, as the audit trail.

The **atlas's history** (what people recorded about what the company runs on, on `CREWLET_ATLAS_LOG`) is kept for the company's `atlas.retention_days`, **400 days** by default, settable from 90 to 3650, the access history's horizon for its reason: a yearly review finds the whole year it reviews. Only history goes: a value a newer value from the same person replaced, once replaced for that long, and an entry a person retired that nothing has reported since. What the atlas holds now never expires. The trash reaper expires it an hour at a time, by one record each hour that every node applies by the broker instants its rows hold. An administrator's [purge](../concepts/atlas.md#the-atlass-own-log) is the other way something leaves it, at once and history included.

The **agents' emails** (on `CREWLET_EMAIL_LOG`) have fixed horizons: an email **365 days** from when it came or was written, and one that reached nobody (refused or not taken, an automatic reply, a notice of failure, or an answer that never went out) **37 days**, also while email is off. The trash reaper deletes each by one record that every node applies, and its [file](../concepts/object-store.md) goes with the collector's next pass. An agent that leaves the company takes its emails with it, 24 hours later ([Agents' email](../concepts/email.md#for-how-long)). None goes sooner to make room. An administrator can [erase](../concepts/email.md#erasing) them before that.

The **Advisor's history** (findings with their history, runs, weekly reports, alarm episodes and what each node's machine did, on `CREWLET_ADVISOR_LOG`) has fixed horizons: a closed finding and its history **90 days**, a run, a cleared alarm episode and what a machine did **30 days**, a weekly report **26 weeks**. An open finding never expires, and a finding's key outlives its episodes while a dismissal still holds it quiet or a fix that did not take is remembered against it. A day's expiry is one record every node applies identically: it cuts at that record's own log stamp less each horizon, against the stamp the log gave each row, never an instant a server's clock wrote into a record, so no server's clock removes anything early. A day is expired once.

What a node's machine did is kept as sums in rows of three widths, so a month of it stays small: half hours for the 30 days, five minutes for eight days and single minutes for two hours. A node's finer rows go as new ones of its own arrive, a half hour's at a time, so a node that is gone keeps its last two hours by the minute until the 30 days are over.

Two tables are swept **per node** rather than once across the fleet: each data node applies the log into its own copy, so a fleet singleton would tidy one node and let every other grow for ever.

Each domain's **operation ledger** (the table that answers "did the operation I published land here?") is swept at **30 days**. A machine retry lives inside a five-second wait, but a seat carries an operation id forward and re-asks on its next wake, hours or a weekend later. An operation id older than the horizon resolves `unknown` rather than `applied`, and is never applied a second time: each pass records the cutoff it deleted before, and a write whose operation was minted earlier than that, with no row left to say whether it landed, is answered `unknown` without being published (see [Replication](replication.md#what-a-retry-is-judged-by-the-instant-its-operation-was-minted)).

The horizon belongs to the **domain**, which may declare a **shorter** one for a subject kind whose writers never re-ask late. Every domain takes 30 days for its ledger as a whole; the identity domain keeps its **session** subjects' rows (one per sign-in and sign-out, whose operation ids nobody re-asks after the request that wrote them) for **one hour**: the publisher's five-second resolve budget with a wide margin. It is its own maintenance job, `iam_ops_session`, so what it deletes is counted apart.

A strict log's **arbitration anchors** (one row per subject any writer has contended on, holding the position of the last record consumed on it) are removed below the log's **first surviving record**, never on a clock: the trim holder appends a `trimmed` record and every node's applier removes the same rows in the transaction that applies it (see [Anchors below the log are removed by a record](#anchors-below-the-log-are-removed-by-a-record)). An anchor above it names a record the log still holds, and removing it would cost that object's next write a read of the log.

The **authentication trail** (`iam_history`, the identity domain's record of who did what to whom) is the one table in any domain with **two** horizons, split by a `class` column the engine derives from the operation. A **change** (somebody suspended, an access granted, a person removed) is an audit asked a year later, and in several jurisdictions must be answerable. A **session** (who signed in on Tuesday) answers an investigation that is days old, and is a record of a person's working hours; keeping it as long as a change would store more about people than there is reason to.

The trail's sweep is **a record on the log**, not a local delete: the rows are identity-claimed, so a node sweeping on its own clock would hold different bytes from its peers. The record names *positions* the publisher resolved once ("every change below this one, every session record below that one") and one instant, also read once, against which it collects the rows that are **over** rather than old:

- sessions that ended or passed their absolute deadline;
- invitations that expired unredeemed **or were redeemed** (one with no expiry counts as expired, since no reader treats it as open);
- credentials (passwords, second factors, machine tokens) that were **revoked or passed their own expiry**.

Each is kept a week (168 hours) after it stopped being presentable, so the sessions and credentials screens can say what ended and why; after that the trail row, kept for the change or session horizon, is the durable account. It runs **per bucket**: the estate is divided into 64 partitions by a hash of the person's id, so one horizon's deletions are 64 bounded transactions of at most 4 000 rows each.

A credential is collected from **two** places: the person's own row carries their credentials whole, and the rows the credentials screen reads are derived from it. Deleting only the derived rows would be undone by the next change to that person's credentials, which republishes the whole set, so the sweep rewrites the person's row without the collected credentials in the same transaction. How somebody joined outlives the redeemed invitation: the redemption is on the change trail, kept for its own horizon.

The identity domain's **operation ledger** keeps the 30-day horizon and one hour for its session subjects. It is swept per node by the maintenance sweep, since each node owns its copy. The hourly sweep of the session subjects records how far back it has lost **that kind** of operation, beside the watermark the month's sweep keeps for the whole ledger, so a session operation retried after the hour is answered `unknown` while every other identity operation is still vouched for over the month (see [Replication](replication.md#what-a-retry-is-judged-by-the-instant-its-operation-was-minted)).

### A removed person's values stay on the identity log until the trim

A removal erases every sealed value of the person's from every data node's rows in the transaction that removes them: name, address, password and any second factor's seed, from their own rows, from an invitation addressed to them and from the trail rows that outlive them (see [Identity and Access](../concepts/identity-and-access.md#removing-somebody-erases-what-is-theirs-from-every-data-nodes-rows)). It cannot rewrite the **log**: the records that wrote those values stay on `CREWLET_IAM_LOG`, sealed under the fleet keyring, until the trim passes them, never before `min_age` and later for as long as any of the six terms holds the identity log. Every backup taken meanwhile carries them in its stream snapshot.

So a blocked trim is an erasure that has not finished: the identity log named by an alarm holding its trim, under `trim_blocked`, or under `backup_age` with the `backup_floor` term on its entry (the backup term holds it while the identity log's own backup is missing or stale, and a hold folded there raises no `trim_blocked` of its own; [the backup term](#a-company-that-never-backs-up-never-trims)), also answers "is that person's name still on disk". The remedy is the term's own (a backup that never left the host, a pin nobody released), never a shorter `min_age` for its own sake, which only moves when a record *may* go.

### The identity duties

Two things keep the identity estate's retention; one is a fleet singleton on its own lease, run once as soon as a node claims it and then on its interval.

| Duty | Interval | What it does |
|---|---|---|
| `iam_sweep` | 1 hour | Resolves `api.auth.audit.changes` (400 days) and `api.auth.audit.sessions` (90 days) to positions and publishes one sweep record for each bucket that is **due**: one holding something at least a day past its horizon. A bucket is swept at most about once a day, so the sweep adds at most 64 records a day however often it runs. |

The other is the operation ledger's sweep, in the ordinary maintenance tick on every node.

A node arms the duty only if it runs the `workers` role: every data node applies the identity log, but a node without `workers` claims no singleton. `identity_duty_seconds` on [`GET /health`](../reference/api-endpoints.md#the-health-envelope) names the duty a node armed and its interval, the only way to tell a duty that is running and finding nothing from one never armed.

A person's **inbox** (one row per routed change per recipient) is swept at the company's `inbox.retention_days`, **365 days** by default, settable between 30 and 3650 (an administrator changes it in place on Company › Integrations › Worklet › Settings), and changed live: the sweep reads it off the running company at every tick, as the applier does at every batch. It deletes a *pointer*, not the thing pointed at: the history row behind every notice is never swept, so "what was I told about in 2024" is still a `work_activity` question at any age. A month is the floor because below it an inbox stops being one: somebody away four weeks would come back to nothing.

A change's **notices** (one row per recipient of every record about a [change](../concepts/gitlet.md#who-a-change-wakes): a review asked, a change merged or ready, a mention) keep two horizons. A person's is `inbox.retention_days`. A seat's is **30 days**, the horizon of a turn's own detail in the event log: a seat is woken through the code log, never from its row, so past the turn the row names a delivery nothing can show, and seats are most of a change's audience. Each node sweeps its own rows of each kind in the ordinary maintenance tick (`code_notifications`, `code_notifications_agents`); no two nodes need to agree, since the rows a record writes depend on when the node applied it and the horizon its company stated. The applier writes no notice older than its recipient's horizon, so a node replaying the code log from far back rebuilds none the sweep would delete. A repository's [purge](#a-repository) removes its changes' notices with its changes, within the same bounded parts as their rows: every change keeps a count of the notices its records could have written, the same on every node whatever each one's horizon kept, and a part charges a change's notices by that count, so no single write deletes more rows than its bound on any node.

### The chat transcript's horizon

The tables above are swept per node because each is that node's own bookkeeping. The transcript is replicated content, so it is not swept: it is **pruned by a record**, one more change on the chat log that every data node applies. A message is the only copy of what somebody said, so `chat.chatlet.message_retention_days` (**365 days** by default, settable between 30 and 3650, and **`0` to keep everything for ever**) is a policy decision. `0` reads opposite to `inbox.retention_days`, where it means "take the default": an inbox row is derived from history that answers for ever, a message is derived from nothing. The range is 0, or 30 to 3650: Chatlet's page under Company › Integrations shows the horizon in force beside its default, changes it in place, and says a value in the hole beside the field before anything is sent.

The prune is a record: a message's instant is the BROKER's, stamped when the record was stored, so one fleet-singleton duty (`chat-prune`) publishing one cutoff makes every data node delete exactly the same rows; nodes reading their own clocks would diverge permanently, with no read that repairs it. A room may carry a horizon of its own, which beats the company's, set by an administrator on the human write surface (the dashboard's Room details, About › Messages are kept, [`PUT /chatlet/channels/{channel_id}/retention`](../reference/api-endpoints.md#a-chat-erase-prune-or-horizon), or [`crewlet chatlet retention`](../reference/cli.md#crewlet-chatlet)). Each node's chat keyword index follows the same range afterwards, because a forward-only walk cannot see a row that vanished. See [Chatlet § Retention](../concepts/chatlet.md#retention).

The duty prunes by the `message_retention_days` of the revision the fleet's activation pointer names, read only on a node that runs that very revision. A node serving any other (it refused the fleet's revision, booted on an offline import the fleet has not taken, or has not yet applied a revision activated a moment ago) neither publishes a cutoff nor claims the duty, and logs `chat_prune_declined` naming the activation it serves and the fleet's epoch; a peer running the fleet's revision takes the duty once the lease lapses. A lagging node makes a horizon late, never early, the direction a prune can afford: an hour missed is pruned on the next tick, and a message pruned by a horizon the company has since raised cannot be brought back.

## The storage forecast

For the reference company (100 000 tasks a year, 300 000 comments, 1 000 edits a day, 3 000 turns a day, 50 projects):

| | Year 1 | Year 3 | Year 5 |
|---|---|---|---|
| replicated store, per node | 9.7 GB | 26.6 GB | 43.8 GB |
| snapshot volume at ×4.2 | 40.8 GB | 111.8 GB | 183.9 GB |
| plus, hosting code at 3 000 pushes a day: Gitlet's rows, per node | 0.4 GB | 0.4 GB | 0.4 GB |
| and their snapshot volume at ×4.2 | 1.7 GB | 1.7 GB | 1.7 GB |

Gitlet's line is for a company whose seats push 3 000 pushes a day (a hundred seats pushing thirty times a day). In this release pushes are people's, their CI's and their seats' (through the code tools and from coding boxes), and the line scales with them.

- A seat's push leaves a push row of about 680 bytes where its code tools built it (naming the seat and the turn, work item and model behind it) and about 755 from its coding box (which names the launch and the harness besides); a person's is about 623. Rows are kept the 181 days of the push-history horizon: 410 MB once the horizon is reached, in the first year, every push priced as a box's, the most a seat's push leaves, since which seats push from boxes and which through tools is no figure the reference company has (369 MB priced as a tool's).
- Its pack's row is about 588 bytes, kept while the pack is live. A repository's home Gitlet node looks at it every minute and merges its small packs once sixteen have gathered (a busy repository's at every look, the minute's pushes taking it past them; [Compaction](../concepts/gitlet.md#compaction)). So a repository holds at most fifty live pack rows plus a minute's pushes, and a row more for each 0.9 GB its history fills: one pushed now and then sits near the sixteen, and one pushed three hundred times a minute held 304 at the most, measured, some 29 KB at fifty and 179 KB at 304.
- A merged pack's row is kept one more day, as a retired row of about 608 bytes: at most sixteen for every fifteen pushes, about 2.0 MB at this rate.
- Beside the line, every record of its log but a read barrier leaves its [name](#a-node-a-peer-re-anchored-past) in the rows, about 77 bytes, until the trim removes the record. At the most a company working through changes writes, 101 400 a day, that is about 55 MB over the default seven days of `min_age`; a blocked trim keeps them as it keeps the records. An eviction's, a readmission's and a reanchor's name stays for good, one row for each.

So the line stops growing once the push history reaches its horizon (it grew by about 644 MB of pack rows a year while nothing merged a repository's packs), measured in `internal/gitlet`'s "What a push costs, measured" and set out with the code log's share, a seat's one counter row and a larger company's figures under [What every data node holds for Gitlet](../concepts/scaling.md#gitlet-nodes). The bytes of the packs are the [object store's](../concepts/object-store.md). A Gitlet node's cache is not here: its copies of the repositories, the index of which push introduced each commit and the memo of its seats' read answers (at most a sixteenth of the budget; [The memo](../concepts/gitlet.md#the-memo)) are disposable files inside `gitlet.cache_max_bytes`, derived again from the rows and the object store, which no retention keeps and no backup copies.

**Chat is forecast separately, and it is the reason the horizon exists.** At the declared census of 20 000 messages a day, a year is 7.3 M message rows: roughly **7 GB per data node, per year** at this schema's row-and-index width, comparable to everything else the reference company writes in its first year. Under the default 365-day horizon that is a STEADY STATE, not a slope: the prune removes about as much as the company writes, on every data node, in every snapshot and in every join transfer. With `message_retention_days: 0` it is a slope, and the snapshot volume should be sized for it. It is DERIVED over a declared census and changes proportionally with it.

**Chat's search index takes more than its rows.** Each data node builds its own, in its node file, so no snapshot or join copies it: about 1.7 KB for a message of a dozen words, measured, some **12 GB a year** at the same census, held to the same horizon.

The mutation log itself, on a healthily-trimming fleet, holds **about 84 MB** — the `min_age` window's worth of records, not a year's: seven days, `min_age`'s default, of the 12.0 MB a day the reference company writes to it. `min_age` binds on a fleet that trims, because the trim removes only what all six terms permit and every other one sits nearer the log's head: the backup floor at the newest verified backup, at most a day old (`backup_max_age`) or the trim would be blocked, the snapshot floor within a day, and the rest where the nodes and the wake feed already are. The day is 9.9 MB of records and 2.1 MB of read barriers:

| In a day | Each | Of the log |
|---|---|---|
| 274 tasks filed, at a 2 KiB description | 5 266 bytes, in two records | 1.44 MB |
| 822 comments, at 1 KiB | 3 037 bytes | 2.50 MB |
| 1 000 edits, each a status change | 1 146 bytes | 1.15 MB |
| 3 000 turns charged to a task, a summary at its 600-byte cap | 1 608 bytes | 4.82 MB |
| 12 525 read barriers: the seats' 12 500 and the object collector's 25 | 170 bytes | 2.13 MB |

The records are measured on a real broker, written as a seat's tools write them, each change with the notification the engine attaches (`internal/worklet`'s "What a day costs the log, measured"), each in the signed frame every state-log record is appended in ([ADR-0031](../../adr/0031-every-state-log-record-is-signed.md)): about forty bytes a record, the frame's head and a 32-byte MAC around the key's id, measured with an id of two bytes where the fleet's own have twelve, so ten bytes a record more. Project keys reach four digits in the reference company's first year and five by its fifth: three bytes more wherever a key is written (three times in a filed task, once in a comment or an edit) — about 8 kB of the day, under a tenth of one percent. A record carries a description or a comment whole and its notification's excerpt of it again, so the text a company writes is part of the figure: with half of it — a 1 KiB description, a 512-byte comment — the records come to 9.1 MB. The chat log holds about 230 MB at the census (a week at its 32 MB a day). `blocked_by` says whether this fleet trims; if set on a log, that log is growing without bound and the forecast does not apply to it.

The read barriers add about **780 MB a year** to the log's throughput — 12 500 a day at 170 bytes, 18 % of what the log takes. It comes from an assumed 125 linearizable reads a day per agent seat, which is 12 500 for the reference company's 100 seats, at 170 bytes a barrier — the code log's `gitlet.BarrierRecordBytes`, which a mutation-log barrier costs too from the log's second generation to its tenth (162 bytes at its first). On a fleet that trims they are about 15 MB of the 84. On one whose trim is blocked the log keeps the whole day, about 4.4 GB a year, so a log created at 16 GiB fills in nearly four years — nearly five on its records alone — and one created at 4 GiB in about a year.

**Each log's read rate is its domain's own declaration.** A barrier lands on the log of the domain the read is about, so the engine's register states, per domain, how many linearizable reads a day each agent seat puts on its log, and a domain that grants `linearizable` cannot be registered without stating it.

- The tracker's, the knowledge base's, the artifacts log's, the artifact datastore's and Gitlet's logs each declare **125**: a seat's tools read all five at `linearizable`, and the census says how many reads a company makes, not how they split, so each declares all of them.
- Chat's declares **120**: the four chat reads each of a seat's thirty turns a day is declared to make, at the seat's own level. Its ceiling, `stream.chat_log_max_bytes`, carries a barrier term of 120 × 100 × 365 × 170 B, about 745 MB a year at the reference company.
- The identity estate's declares **none**: no read of it takes a barrier, because every identity answer is a node's own rows with their lag beside them, and a session a node has not applied yet is waited for at the position its bearer states. Its ceiling, `stream.iam_log_max_bytes`, has no barrier term: its 512 MiB default is sized from sessions (0 × 100 × 365 × 170 B of barriers). The barriers by which a data node learns where the log ends are the engine's own reads, below.
- Ask Crewlet's declares **none**: no seat reads it, and a person reads their own conversation through the node their writes waited on, so its one barrier is the collector's pin below, counted as the engine's own.
- The executor log declares **150**, five reads a turn over the census's thirty turns a seat a day: a turn's dispatch reads it at the seat's level once, for the head of the conversation it continues; its first launch reads that session's row once more, to take it up only while it still names what the read froze; each relaunch (a send-back, an answered question, a lost job carried on) reads the turn's own row twice (as its runner asks which session it continues and as its launch takes it up), at a mean of one relaunch a turn; and the seat's executor reads its sessions through `list_sessions` and `read_session`, each call one read, at a mean of one call a turn. A node's watch over the [boxes it keeps](../concepts/code-sandbox.md#a-conversations-next-turn-continues-in-the-box-its-last-turn-left) looks at a copy of the log, which adds no barrier, and reads the log itself only before a box goes. Its ceiling, `stream.executor_log_max_bytes`, carries a barrier term of 150 × 100 × 365 × 140 B, about 767 MB a year at the reference company, beside the about 32 MB a day its begins, captures and endings write.
- The email log's declares **100**. An email costs a barrier where a call finds nothing to change: a second mail server ends the wake that the first one ended, or an agent closes an email that is closed. That is one for an email as a rule, and a company that sets no budget receives 200 a day. The alarm below speaks at twice the census, so a company whose one agent gets all of them stays under it.

The [`census_drift`](../reference/alarms.md) alarm holds every log to its own census: its domain's rate per agent seat (a company with none is counted as one), plus what the engine reads on its own: the object store's collector, one in the fleet, pins the log of every domain whose rows name a file 25 times a day (24 collections and one audit), and a data node that lags the identity log checks where it ends once a minute at most, counted for one node behind all day (1 440). That leaves room for what people do by hand: a change to somebody's account appends one there, and so does finishing what was begun in a session. The alarm names every log past twice its census, and a log nothing is counted for on its first barrier, each with the Tier A field that sets that log's ceiling: `stream.tracker_log_max_bytes` on the mutation log, `stream.chat_log_max_bytes` on chat's, `stream.executor_log_max_bytes` on the executor log's, `stream.iam_log_max_bytes` on the identity estate's. Every read past the census is a barrier record on that log, so it is that field's sizing the extra reads have outgrown, whatever else the field is sized from.

The code log's census also counts its git clients — people and their CI, who read no seat's tools — as the barriers that fill a tenth of the ceiling its stream holds over the whole of `min_age`, at 170 bytes a barrier in its signed frame (about 90 000 a day at the 1 GiB floor and the default seven days).

- A seat's own reads of the code log (a ref resolved for it, and a read of a repository's content by object id that looks once at the log's head for an object its home's copy lacks) are counted in its 125 a day, as every log's are, and are no part of that term; nor are its coding boxes', which read at their run's floor.
- The ones a seat's work can repeat at will (a box's read past its run's floor, a tool's look at the head, an engine write's second judgement there) are held to that 125 on each Gitlet node, together, 16 at once and one every 11.5 minutes after: one bucket of the seat on each Gitlet node, which its boxes and its turns' tools both pay. Past it they are answered at the seat's floor ([a box's re-syncs](../concepts/gitlet.md#a-boxs-re-syncs-and-requests-in-flight)).
- A check's box's re-syncs are bounded by its repository's checks rather than by a seat: 16 at once and 125 a day for each repository on each Gitlet node, its transfers and its reads together. They are in neither term; a looping checks file adds at most that to the log.

That term belongs to the log, not to the company's current configuration, so it is counted whether or not `code.backend: gitlet` is set: the log keeps its ceiling either way, and the rate it is held against is every node's over the last day, which still holds a day of git reads after Gitlet is turned off, and the peers' reads while a rolling restart turns it on. Where Gitlet is busier, [give the code log a larger ceiling](#changing-a-logs-ceiling); the census moves with the one it then has.

The rate is the log's, counted where every data node applies it, and each barrier is counted in the hour it was **committed**: a node back from days away, or adopting a snapshot a day old, replays days of barriers in minutes, and they count toward the day they happened in, not today.

One excursion is designed for, and never alarms: **a burst**. A cross-project move re-keys a subtree of up to 1 000 tasks, one record each, and every 2 000 rows its records write is about a second of applier occupancy on every data node; see [Replication](replication.md#the-burst-degradation-priced).

## The recovery-operations profile

What a production fleet should be set to:

| | Value | Why |
|---|---|---|
| replicas | **3 nodes**, `stream.replicas: 3`, `stream.sync: always`, distinct hosts in independent power domains | Two gives no quorum. Three is the minimum at which two donors can be satisfied while one node has lost its store. |
| disks | store dir and JetStream store dir on **local NVMe** | Anchored to a published p99 fsync budget under 10 ms, against 1–3 ms measured on NVMe and 15–40 ms on network volumes. |
| backups | **every 6 hours** (the default), retained **14 days** (`keep_last: 8`, `keep_daily: 14`), on a disk that is not the node's, and [in a bucket](backup.md#off-the-node-to-a-bucket) | 6 h is `backup_max_age ÷ 4`, so three consecutive failures pass before the trim blocks. 14 d is 2 × `min_age`, so a restore is always into a window the log can still cover. |
| restore test | **monthly**, `crewlet retention verify --restore`, on the copies off the host | Each node tests its own newest once a day, and nothing else reads the ones you moved. A restore path broken for longer than one replay window (`min_age = 7d`) means the log can no longer bridge the gap. Monthly gives four windows of margin. |
| snapshot volume | **×4.2** of the store, on its own volume | The rotation state above. |
| rejoin window | **30 m** | Against a conservative projection of 5.1 / 12.8 / 20.7 minutes at years 1 / 3 / 5. |
| broker storage | `stream.store_max_bytes` **unset** on a host running one engine; **divided** where several share a filesystem | Unset, the embedded broker takes three quarters of `stream.store_dir`'s free space, measured once at boot: right when it is the only tenant. Free space bounds the *sum* of the engines on a volume, so two that each size themselves from what they can see over-commit it, and the failure is `insufficient storage resources available` (on a fleet, `no suitable peers for placement, insufficient storage`) on whichever stream was provisioned last. The engine names the ceiling that did not fit and this field, and on the standalone one adds the limit in force and what is already reserved, where this node can read them. Five eighths of whatever is in force is what the state logs may reserve between them, a log that exists counting at the ceiling it holds and the derived ceilings of the ones being created sharing what that leaves; the other three eighths are for the streams that reserve nothing and grow: the mailboxes, the event log, the dead-letter stream, the memory changelog and every coordination bucket. |

**Full replay with no snapshot is 5.2 hours at year five**, 10 to 16 hours accounting for index depth: 15 to 46× the snapshot path, which makes the snapshot tier a requirement rather than an optimisation.

## Measured, derived, projected

The numbers here are of three kinds:

- **MEASURED**: the apply drain, the barrier's latency, the publish-to-deliverable time, the quantisation recall, the fsync rates. These came off a benchmark.
- **DERIVED**: the join projections, the storage forecast, the barrier's annual bytes, and the chat transcript's 7 GB a node a year. Arithmetic over measured inputs and a stated corpus; change the corpus and they change. The chat figure is linear in the declared census: a company that talks twice as much pays twice as much.
- **PROJECTED**: the supported search corpus at your concurrency, and the under-load search capacity. These need a benchmark on your hardware; until it runs they are estimates with a stated basis, not facts.
## See also

- **[Replication](replication.md)**: the two regimes, the write outcomes, what the design does not promise.
- **[Read consistency](consistency.md)**: what a full log costs, every read and write refusal.
- **[Backups & restore](backup.md)**: the artefact and the runbook.
- **[CLI reference](../reference/cli.md#crewlet-retention)**: every verb's flags and refusals.
- **[Alarms](../reference/alarms.md)**: every condition and its remedy.
- **[Metrics](../reference/metrics.md)**: the instruments for a dashboard.
