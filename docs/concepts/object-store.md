# Object Store

Where a company's **files** live, and why they are kept apart from everything
else a fleet holds.

Everything else the engine keeps durably (a task, a page, their history) is held **whole** on every data node: each applies the same ordered log into its own identical copy (see [Scaling Out](scaling.md)). That suits rows a seat reads every turn. It is wrong for an uploaded spreadsheet: files grow without bound and are read rarely, so a copy in every node's database is a cost nothing reads back.

So a file is split in two:

- **What the company has to agree on** (that the file exists, its path, type, version, writer, size, SHA-256, and the key of the object holding its bytes) is a row in the replicated estate, written through the tracker's log like any other change.
- **The bytes** are **one object** in **one store the whole fleet shares**: by default a bucket on the fleet's own broker, replicated across its members like every stream, or an S3-compatible bucket.

```mermaid
flowchart LR
    W[upload] -->|1. one object| S[(object store)]
    W -->|2. file row| L[[tracker log]]
    L --> A[node-a estate]
    L --> B[node-b estate]
    L --> C[node-c estate]
    R[download on any node] -->|row| C
    R -->|the object| S
```

Today the store holds [a project's files](../guides/worklet.md#a-projects-files),
the pack bytes of the company's [git repositories](gitlet.md) (one object per push, named by its `code_packs` row, a required reference like a file's), every file of every [artifact](artifacts.md) version and asset, every file of the company's adopted brand, the package of every [module](../getting-started/configuration.md#modules) the company installed, the files an
[Ask Crewlet](../guides/assistant.md#retention-and-erasure) conversation keeps (attached images, each sealed under the fleet keyring before storing, so the bucket holds none in the clear), and each seat's executor sessions: the harness's own transcript of a turn, sealed the same way and named by the turn's row of the `executor` log, so a later turn on the same conversation, in any box on any node, continues it, and a seat's harness files too large for their row ([Where a seat's harness files are kept](code-sandbox.md#where-a-seats-harness-files-are-kept))
([ADR-0073](https://github.com/crewlet/crewlet/blob/main/adr/0073-a-seats-executor-session-is-a-sealed-object-its-turns-row-names.md)), and what each of the agents' [emails](email.md#what-is-kept) says, one object for each, sealed under a key of the company's own.
Every consumer follows one rule: the estate names the object, and the store keeps its bytes.

---

## One object per upload

Every upload is **one object under a key minted for that upload**, never reused. The key is a UUIDv7 written by the node that receives the bytes, just before it streams them into the store. It is never derived from the content, request or person, so two uploads of the same bytes are two objects, and a retry is a second object.

What the rest of this page leans on:

- **A row names the object it was written with, and nothing else ever names it.** No later write can reuse an object, so the collector deleting an unnamed object has no writer to race (see [Why a deletion needs no lock](#why-a-deletion-needs-no-lock)).
- **The row checks the bytes, not the name.** The file's row carries the SHA-256 and size of its whole content, computed while the upload streamed. A read of the whole object (a download, a backup, a copy into an artifact) is held to both. A page of one, such as a seat's `read_project_file`, is held to the length the size implies, since part of an object cannot be held to the whole's hash (see [Writing and reading](#writing-and-reading)).
- **There is no dedupe.** The same bytes written twice are stored twice, and so is a moved file (a write at the new path plus a removal of the old). A seat writing a file whose content already equals what it holds is told so and writes nothing. The collector's next hourly pass deletes an older copy once nothing names it and it was uploaded more than a day ago, so such a copy goes within the hour of being replaced or removed. The day is the grace an upload gets before its row lands, not a window to recover a replaced version.

---

## Where the objects live

`store.objects` names the backend: in a node's own [bootstrap config](../getting-started/configuration.md) for a company's first start, and [for the whole fleet at once](#moving-the-files-to-a-bucket) at any time after it. **Every node reaches the store itself**, one without `data` included: an upload or download on a stateless node goes there directly, as on a data node.

Every object is named `files/<key>` (under the prefix, on S3), so a store shared with anything else keeps the engine's objects in a corner of their own.

### The fleet's own bucket — `nats`, the default

```yaml
store:
  objects:
    backend: nats   # or leave the block out
```

Objects go into a JetStream **object store** bucket, `crewlet_files`, on the broker every log already runs on, in NATS's own object store format, so `nats object ls crewlet_files` and `nats object get` read it (on an embedded fleet through a member's loopback client listener, with the
[operator key](../guides/deployment.md#reaching-an-embedded-fleets-broker-with-the-nats-tool)). It is backed by an ordinary stream (`OBJ_crewlet_files`), created at boot at **`stream.replicas`** copies, so files survive exactly what the logs survive, on the same members:

- **The data nodes are the broker's members** and keep the copies. A three-node fleet at `stream.replicas: 3` holds every object three times; a failed member is caught up by the broker as for every other stream, with no repair, map or membership for the engine to run.
- **An object is a run of 128 KiB messages**, closed by one message naming them; an upload holds one message's worth of memory at a time, or the file's size where that is less. The node's uploads take that memory from one budget of sixteen messages, the window's count, in the order they arrive, so a node holds about 4 MiB for its uploads, their messages awaiting the broker's acknowledgement included, which its memory limit counts ([The engine's memory limit](../guides/deployment.md#the-engines-memory-limit)).
- **Across a link, a node's transfers share one window, both ways.** A node across a leaf's link, or dialling an external cluster, sends its uploads, downloads, listings and replays over one link, beside every lease renewal. Each request is held to a five-second term, so all transfers on the link share **one window**, both directions together: what the floor of thirty seconds a mebibyte carries in four seconds, 139,810 bytes, one 128 KiB piece of a file either way. An upload's piece holds its place until the broker acknowledges it, a download's until the piece arrives, a listing's batch of names and a replay's batch of rows until they are in, first come first served; a transfer waiting its turn is never failed for waiting. A download across a link asks for its pieces one at a time. A request sent behind all of them still has the second its own round trip needs, at every lease TTL ([ADR-0161](../../adr/0161-a-link-carries-one-window-both-ways-sized-to-a-requests-term.md)). The window is not sized by the link's measured rate: after a drop to the floor every request would wait past its term while a larger window drained. The cost is throughput on a fast link, one piece a round trip between the node's transfers (a lone download through a leaf across 100 ms at 100 Mbit/s ran at 1.04 MB/s, against 2.3 with four pieces in hand; a download and an upload at once ran at 0.55 each); uploads alone are unchanged. Every node across a link pays it: one without `data`, an operator's seat pod among them, and every node on an external broker. On a data node's own client, with no link between upload and stream, uploads share a window of sixteen pieces and a download holds four in hand.
- **A put is paced by the broker's acknowledgements.** An upload ends only once the broker has acknowledged nothing for a minute while some of its messages are out; across a link, a minute in which the link itself carried nothing at the floor, since an acknowledgement queued behind an event of megabytes is held, not lost. A put waiting its turn in the window, or on the person's own slow upload, is not waiting on the broker. No message waits behind more than the window, so at the floor each one's bytes cross within four seconds of being sent (a leaf's compressed link, which delivers what it flushed as one block, included) and its acknowledgement follows a round trip later. An upload crossing a slow link is never failed for being slow, the floor of thirty seconds a mebibyte included. A put that fails takes back what it stored, so no listing finds it; pieces a very slow link delivers after that are an [unfinished upload](#unfinished-uploads). One whose link stopped as its closing message was sent cannot learn whether it landed, and leaves what it stored: a whole file under a name nothing uses, which a later try replaces, or an unfinished upload. The collector takes either. Whatever a failed put's link still delivers, a later upload under the same name keeps what it stored.
- **A node without `data` reaches the bucket across its leaf link**, with the rest of the fleet's JetStream API; it holds nothing.
- **The bucket is created once, and no start changes it.** A node looks it up at boot, creates it only when absent, and binds it as it is, whichever node made it. In how many copies it is kept, and how large it may get, is [the whole fleet's to say](../guides/node-settings.md#settings-of-the-whole-fleet). A lookup and create still running after ten seconds says so, once, as `natsobj_bucket_slow`; see [Deployment](../guides/deployment.md#a-clustered-node-is-given-longer-to-create-them).
- **A read the broker loses its reader under carries on.** A download, a listing and a page's walk each read through a consumer the broker keeps; one lost part way (reaped under a slow reader, or gone in a leader change) is replaced by a new one made from the last message read, so every byte and name still arrives exactly once. It is made about **thirty seconds** after the loss, once two of the broker's fifteen-second heartbeats are missing, and no sooner: a read on a slow link hears nothing while its next half mebibyte crosses (a leaf's compressed link delivers what the member sent as one block, fifteen seconds at the slowest accepted rate), and a shorter heartbeat would replace the consumer again and again until the read failed having delivered nothing. Across a link a read asks for one piece at a time, so the heartbeat is one piece's crossing at the floor, 3.75 seconds, and the consumer is made again once two go missing **while the link carries nothing**. On a moving link the heartbeats are behind other traffic, not lost, and the read waits: it remakes the consumer only once the link has brought the node one 8 MiB message and a window since the read last heard a word, and fails once a minute passes with no piece and the link still.
- **On a clustered fleet a read can lose its first request.** The broker can answer a consumer's creation before the read's own member has learned where to send requests, and a request in that gap is dropped (one download in 1,500 to one in 25, rising with load). A read that has heard nothing a second after it began asks its consumer whether the request arrived, and remakes it if not, costing about a second rather than thirty. A read waiting on any later message also looks again after a quiet second, because the NATS client now and then decides not to send its next request (one download in ten to twenty thousand on one member); that costs a second too.
- **A read on a member still catching up reads what the leader holds.** The broker may place a consumer on any member holding a copy, one just back from a restart included, and that member says a file ends where its copy ends. So a download that ends short of the file's size, a page's walk that ends short of its offset and a read that finds nothing ask the stream's leader whether more follows, and go on from a remade consumer (at once the first time, a second apart after that, failing once the read has been behind for a minute), rather than hand back part of a file, which reads as damaged. A listing reads the leader's newest entry first, and one that ends short of it reads the rest from the leader rather than omit files the member had not caught up on: the collector would otherwise take a finished upload's pieces for an unfinished upload and abandon them a day later. A healthy read asks the leader nothing extra; a listing asks for that entry, the bucket's size and how many names it holds.
- **A listing is checked against the leader's own index of names.** A NATS server hands a listing fewer names than it holds, and says nothing of it, when it cannot open or read one of its own files, for a moment (no file descriptors left) or for good (a failing disk), and when a request for names runs out while it reads from a slow disk. So a listing first asks the leader how many names the bucket holds, which the server answers from an index in memory. One handed fewer, or one that would have the collector take pieces for an unfinished upload, reads the names from that index and asks the leader for each it was not handed. A name the leader answers joins the listing, and `object_names_left_out` in the log says how many did. The listing **fails**, so the collector abandons nothing on the word of a short one and tries again ten minutes later, when the leader holds a name it cannot read, when more than five hundred were left out, or when another member became the leader meanwhile (the look for unfinished uploads first starts over, once). The first goes on failing until the server can read the file again; the server's log names the file (`loadBlock error`). A file stored or deleted meanwhile does not fail it. When the broker leaves out the newest name the listing first waits a minute for it, or up to five across a busy link. The check is only as good as the index: a leader that restarted with a file missing or damaged counts short too, and a finished file whose closing message it lost looks like an unfinished upload. The collector keeps such a file while its row names it ([Unfinished uploads](#unfinished-uploads)). It can still delete one whose messages were stored without the file's name ([#3267](https://github.com/crewlet/crewlet/issues/3267)).
- **A read waits out an election.** A broker member that knows the bucket's stream, or the broker's metadata, has no leader refuses a read at once (`503`, error code 10008), or answers what the stream holds from its own copy, which may hold less than the others'. A read that meets either (a file's details, a download's start, a listing, the collector's sweep) asks again a second later, until a leader is elected, inside its own deadline rather than failing on the first answer or taking the copy's; one whose deadline ends first fails saying the stream had no leader. A member that is leaving, or that does not lead the broker's metadata, may instead drop a download's request for its reader without a word, so one unanswered for a second (five across a link) is asked for again a second later. An election takes at most ten seconds at the broker's raft settings: nine before a follower campaigns, one more for the new leader to be heard.
- **A listing is given the time its start takes.** Before the broker hands over the first entry it reads each block of the bucket holding a file's newest entry, about the whole bucket, from disk (it lets go of what it read two minutes later). So a listing gets five seconds plus a tenth of a second per MiB the bucket holds to start, about a minute for 580 MB, rather than the NATS client's five seconds, which a 580 MB bucket outgrew at 13.6 seconds on a nearly full disk, failing the hourly collection. A listing never started fails once that time has passed, saying how long it waited, and the collection is retried ten minutes later. On a single data node the broker holds the bucket's uploads and downloads while it reads, so they wait too.
- **A delete marker another client left is no object.** The engine deletes by purging, but `nats object rm` or any other client of the format leaves a marker under the name. The engine reads the name as holding nothing, and the collector lists and clears it like any other object no row names.
- **Quorum is the broker's.** Every message of an object is a replicated stream append needing a majority of the stream's replicas, as a tracker write does: a three-member fleet keeps writing files with one member down; a two-member fleet at two replicas cannot write with either down. Objects are read from the stream's **leader**, so a file uploaded on one node is readable on the next the moment its upload answered. Files change nothing about what a fleet of a given size survives (see [Scaling Out](scaling.md)).
- **A backup carries it as a stream.** The backup's stream snapshot includes `OBJ_crewlet_files`, snapshotted after every other stream so it holds every object a record of those snapshots names; no object is copied on its own, and a restore brings the bucket back with every other stream.

The cost: **every member holding a copy holds every object**, since the bucket is one stream on one replica set. For the three or five data nodes a fleet runs that is what any placement would do. A company whose files outgrow one member's disk, or that would rather keep them in storage it already runs, takes the S3 backend.

**S3 is the production store for a company that hosts code.** Every push to a
[repository the engine hosts](gitlet.md) is one object, and a repository's bytes grow with what its refs reach: a compaction merges packs and keeps every object, and only an [expunge](gitlet.md#expunge) drops anything: what neither a ref, nor a ref's old tip force-pushed away or
deleted within `gitlet.PruneGrace` (two weeks), nor a row of work in flight reaches, 
weekly, once more than a quarter of the repository's live bytes and at least 64 MiB is unreachable, or at once on a person's purge, which keeps no grace; a deleted repository's own purge removes the rest. So repositories grow as long as the company works in them: on `nats`, on every member's disk beside the logs and against the bucket's reservation (below), so a bucket at its reservation refuses a push as any other upload. And a Gitlet node bringing its
[cache](gitlet.md#the-cache-on-a-gitlet-node) of a repository up from nothing reads every one of those objects, one a push and sixteen at once.

#### Its byte reservation

The bucket is created with a **byte reservation**, granted in full when the broker creates the stream, beside the state logs' own. It keeps files out of the rest of the broker: the state logs reserve their ceilings, and every seat's mailbox and every coordination bucket (leases, ledgers, budget counters) share the remainder. A bucket allowed to grow into that remainder would, once full, refuse a lease heartbeat, which stops the fleet; a bucket at its reservation refuses **uploads, and only uploads**. A person uploading is told there is no room and an administrator must make some, as a `503` with no `Retry-After` (no wait clears it), and an agent's file and artifact tools are told not to retry. An upload the store simply did not take (a request out of time, a broker or provider that didn't answer) is a `503` under an election's wait instead, and tools are told to retry shortly. The object store classes every unfinished put once, so a project file's upload, an artifact's, an image attached to a question for [Ask Crewlet](../guides/assistant.md) and both kinds of tool answer alike. The collector does not bound the bucket: it deletes what no row names, never the files a company keeps.

```yaml
store:
  objects:
    backend: nats
    nats_max_bytes: 107374182400   # 100 GiB; unset derives a share of the broker
```

- **Unset, it is derived** from the broker's limit (`stream.store_max_bytes`, or the share of its volume the embedded broker takes): the smaller of a quarter of the limit, and what the limit leaves after the state logs' five eighths (or the log ceilings you set, where larger) and a 1 GiB floor for the coordination remainder. It is never below 1 GiB, the smallest value the field accepts. Where the broker states no limit (or its budget cannot be read), three quarters of the stream volume's free space stands in: the cap a NATS server running its defaults gives itself, which this node cannot read, so bucket and logs are never sized past what such a server can grant. The bucket is created before the state logs are sized, so the logs size themselves from what the broker has left, or from that stand-in less the bucket's reservation.
- **A broker needs room for it.** On a host whose broker can reserve only a few gibibytes, the bucket's gibibyte is on top of the state logs' floors; give it more disk, or set `stream.store_max_bytes` and `store.objects.nats_max_bytes` together.
- **A node's file says what the bucket is made with.** Another size for one that is there is [a setting of the whole fleet](../guides/node-settings.md#settings-of-the-whole-fleet), and restarts nothing: `crewlet fleet set store.objects.nats_max_bytes=200GiB -wait`. A larger one takes the difference from what the broker has left to reserve, and `-check` warns where it would leave the coordination records less than 1 GiB. A smaller one waits until the bucket holds less than four fifths of it. Where a node's file gives another size than the bucket has, the node raises [`fleet_setting_not_set`](../reference/alarms.md#every-alarm).
- **Without files it keeps 1 MiB.** Once they are [in another store](#moving-the-files-to-a-bucket) and what they left is deleted, the bucket gives the rest back to the broker: a server that may store less than its streams may take does so once it restarts. Before files go there again it gets the size that [the whole fleet is told](../guides/node-settings.md#settings-of-the-whole-fleet) (`store.objects.nats_max_bytes`), or else a new bucket's.
- **A bucket with no ceiling is bounded by the figure you write, or refused.** Buckets made before the reservation existed, by hand or by another tool, hold none. A node configured with `store.objects.nats_max_bytes` gives such a bucket that reservation at boot and logs `natsobj_bucket_bounded`; it is the one way to bound the bucket on an embedded broker that opens no client listener (a solo member's, or one serving only leaves), which nothing outside the engine reaches (a clustered member admits the operator key on its loopback client listener). A node whose figure is derived does not start, and names both that setting and the `nats stream update` that bounds the bucket from outside.
- **A full bucket refuses the upload**, as a refusal of its own naming the room an operator makes (give the bucket more, move the files to a bucket of its own, or let the collector remove what nothing names), never a failure to retry, since every upload is refused the same until room is made: a push is refused `store_full` ([what git
  prints](gitlet.md#what-git-prints-and-what-it-means)), and so is a project file's write, through a tool (the [act
  transport](../reference/api-endpoints.md#operatoract--the-dashboards-write-surface) answers `507`) and through [its upload route](../reference/api-endpoints.md#project-files) (`507` too), and an artifact's file, on its transfer or its publish (`507`, [Artifacts](artifacts.md)), which gives back what the publish staged. The
  [`objects_bucket_near_ceiling`](#alarms) alarm fires once less than a fifth of the reservation is left, and the `crewlet.objects.bucket.bytes` and `crewlet.objects.bucket.max_bytes` gauges (from the node holding the collector's duty) draw it over time. Raise the reservation, or [move the
  files to a bucket](#moving-the-files-to-a-bucket).
- **Size the members' disks for the files as well as the logs.** Every member keeps a copy of the whole reservation's worth of objects. Past about 100 GiB of files at three copies, replacing a member re-replicates the whole bucket over the logs' routes for long enough to matter; take `s3` before then.

### An S3 bucket — `s3`

```yaml
store:
  objects:
    backend: s3
    s3:
      endpoint: https://s3.eu-west-1.amazonaws.com   # empty: Amazon's own for the region
      region: eu-west-1                              # required; R2: auto, MinIO: us-east-1
      bucket: acme-files
      prefix: crewlet/                               # optional; see "One bucket, several companies"
      path_style: false                              # true for MinIO and most self-hosted gateways
      access_key_id: ${S3_ACCESS_KEY_ID}             # both, or neither for the SDK's own chain
      secret_access_key: ${S3_SECRET_ACCESS_KEY}
```

Each object is one S3 object, `<prefix>files/<key>`. Any S3-compatible store works: Amazon S3, Cloudflare R2, MinIO, Ceph's gateway, GCS through its interoperability endpoint. The `endpoint` is an `http` or `https` URL: a host name, an IPv4 address or an IPv6 one in brackets, whose zone is an interface's name or number (`https://[fe80::1%25eth0]:9000`), and at most one port, 1 to 65535. `crewlet validate` and every node's start refuse any other (no host, a query, a port of 0 or past 65535, a zone holding a `]`, a `%` or a space), naming what is wrong, because no request could reach a bucket there. They refuse one with a user name or password in it too: no request uses them, and the address is shown wherever the store is. The bucket keeps whatever copies its provider promises, and its size is the provider's problem rather than any node's disk, until the provider has no room left and a write is refused as full (below).

- **An upload of up to 8 MiB is one `PutObject`; a larger one is a multipart upload** of equal 8 MiB parts, up to four in flight at once while the next is read, so a distant bucket costs a round trip per four parts rather than per part. An upload holds at most four parts (32 MiB) in memory whatever the file's size. Its first part, or the file's size where that is less, comes from one budget of eight parts the node's uploads take in the order they arrive, so a large upload waiting is never passed by small ones; every part past its first draws on one allowance the node's uploads and reads share (96 MiB), so a fifth large upload at once goes a part at a time rather than waiting for memory. An upload that fails part way stops at once (a part the bucket refuses ends the read of the file and the other parts) and is aborted once every part it sent has answered; one a process was killed in the middle of is aborted by the [collector](#unfinished-uploads) a day later. With parts sharing the node's link, each part is given the time its share of the link takes at the slowest rate the store accepts, so a large upload is held to that rate as a whole.
- **A read of more than 8 MiB is read in 8 MiB ranges too, handed out in order, as many at once as its reader keeps up with, up to four**, so a provider limiting one connection (about 80–90 MB/s from S3) does not limit a backup's copy of a large file or a Gitlet node's sync of a large push. A download served to a client is the exception: one stream at its client's pace (below). Each range is asked for a little before it is needed, so a bucket's first byte is paid once a read rather than once a range. Against a bucket sending each connection at most 80 MB/s, a 128 MiB file read at 335–353 MB/s (219–246 with the bucket 50 ms away), against 78–80 for one stream. A file of 8 MiB or less is still one request.
- **A read takes memory only as fast as its reader uses it.** Its ranges are read into buffers from the same allowance the uploads' extra parts draw on: one to begin with, another only while the reader is waiting on the bucket, and one given back once a range sits landed with the reader still behind it. A download to somebody on a slow link therefore holds one 8 MiB buffer however long it runs, instead of four that other transfers could use. A download served to a client (a project file, an artifact's file) is one request, its answer streamed to the client as the bucket sends it, holding no buffer, over connections of its own: at most 32 downloads stream from the bucket per node, and more wait their turn in order, so clients reading slowly never hold the connections or the buffers the engine's own work needs. A wait for a connection, a download's or the engine's, counts against neither the request's time limit nor its stall limit: each starts once the request has its connection, so a queue is never cut short by a limit that ran out in it. The engine's own work holds at most 52 connections, a request for every part its buffers allow and the widest fan-out of reads it makes itself; past them its requests wait their turn too. The allowance, the uploads' budget of first parts and the engine's connections, each with what its request holds, bound the engine's own transfers however they mix, and the downloads the node serves are bounded beside them: the [object store's buffers](../reference/memory.md#every-line), which its memory limit counts ([The engine's memory limit](../guides/deployment.md#the-engines-memory-limit)). A read that finds no buffer free reads its ranges one after another rather than waiting, each request already on its way. Every range after the first must carry the first one's `ETag`, so a file whose object is overwritten while read fails the read rather than hand out pieces of two objects; this needs a provider that answers an `ETag`, as S3 and every compatible store do. A range that fails ends the ranges after it at once.
- **Credentials** are `${VAR}` references resolved at boot, or neither, which takes the SDK's default chain: the environment (`AWS_ACCESS_KEY_ID`…), a shared profile, a web identity token or the instance's role.
- **The identity needs six permissions**, each confined to the prefix: `s3:PutObject` (a single upload, and every step of one in parts), `s3:GetObject`, `s3:DeleteObject` (a deletion, and the collector's batches), `s3:ListBucket` limited to the prefix (the collector's listing and the audit's listings of ranges), and `s3:ListBucketMultipartUploads` and `s3:AbortMultipartUpload` (finding and aborting unfinished uploads). None needs a right over the bucket itself. Without the last two, uploads still work and the collector reports what it could not sweep as `sweep_error`.
- **A private CA** is read from `AWS_CA_BUNDLE`, added to the system roots for the bucket's requests only.
- **Reach the bucket over `https`.** Over plain `http` the S3 signature covers the request body, so the node hashes every uploaded byte a second time: uploads ran a third slower on a CPU without SHA instructions, up to a fifth slower with them.
- **The bucket is checked at boot, under the prefix.** A node stores, deletes and re-puts one object under `<prefix>probe/` (see [The boot
  probe](#the-boot-probe-and-direct-uploads)). A node that cannot store and delete it does not start: one that started anyway would accept an upload it could not store.
- **Every request goes out from the node that serves the upload or the download**, a stateless node included, so every node needs to reach the endpoint.
- **Every request carries a deadline of its own**, so a bucket that stops answering fails the request rather than holding it: thirty seconds for one that moves no body, the same plus thirty seconds a mebibyte for one carrying bytes up, and five minutes for completing a multipart upload. **A write the bucket stops taking ends a minute after it last moved**, whatever its deadline: a minute after the bucket last took a byte of it, acknowledged one, or sent one of its answer, counted at the node's own socket, so a write crossing a slow link (the floor of thirty seconds a mebibyte included) is never ended for being slow. A request ended that way is not asked again: a person's upload is answered `503`, and a push's commands `unavailable`, a minute after the bucket last moved it, give or take the five seconds between two looks at the socket (a minute and a half for an upload in parts whose unfinished upload the bucket will not let it abandon either). A read is bounded by the reader's own deadline (see [Writing and reading](#writing-and-reading)). The node speaks HTTP/1.1 to the bucket, the protocol S3's API is defined over, so each request has a connection of its own to watch.
- **A bucket its provider has no room in refuses the upload as full**, as the fleet's own bucket at its [reservation](#its-byte-reservation) does. Amazon S3 holds whatever it is sent, but a self-hosted gateway refuses a write for want of room: MinIO at its drives' free-space floor (`507
  XMinioStorageFull`) or past a bucket quota (`400
  XMinioAdminBucketQuotaExceeded`), Ceph's gateway out of space (`507
  InsufficientCapacity`) or past a quota (`403 QuotaExceeded`), any gateway's `507`, on a `PutObject`, a part or an upload's completion, and refuses the same write the same way until room is made. So it is sent once, never asked again, the unfinished upload is abandoned, and it is answered with the refusal the full NATS bucket gets (a push `store_full`, a project file's write and an artifact's file `507`) naming the provider's room: free space on the storage under the bucket, the quota it holds the bucket to, or letting the collector remove what nothing names. Never a failure to retry, which would send a client, or a script honouring a `Retry-After`, to upload the same bytes into a bucket that refused them.
- **A throttle slows the node down rather than failing its requests.** Every upload, download, git sync, collection and backup copy on a node passes one gate, the downloads it serves included. When the bucket answers one with a throttle (S3's `503 SlowDown`, MinIO's `SlowDownRead` or `SlowDownWrite`, or any `429`), that gate lets the bucket hold only seven tenths of the most requests the node has had out at once since it was last slowed, the rest waiting their turn in order, and one more each round the bucket answers; it stops holding back once the bucket has gone a minute without a throttle. It is the node's width that is cut, not what happens to be out when the throttle returns, so a throttle answered to one lone request between two git syncs holds the next sync back no more than one answered at its start; only a node throttled at the check it makes when it starts, before sending anything else, starts from one request at a time. S3 Express's session request (what a directory bucket's requests are signed with) is never held back, so a node whose requests wait never waits for credentials behind itself. A 503 naming a fault of the gateway's own (MinIO answering an object it cannot rebuild from its drives) is no throttle and slows nothing else; a 503 to a `HEAD` is read as one whatever the gateway meant, since its answer has no body to say. A throttled request is asked again, after a random wait of up to twenty seconds, until its deadline above, never for a number of attempts, which `AWS_MAX_ATTEMPTS` does not change. A request the bucket answers with nothing but failures (a server error that is no throttle, or no answer) is asked again the same way until a bound of its own, drawn as the failures begin, between forty seconds and a minute after the first; its last attempt is sent at that bound, then it is given up, and its caller is told how long the bucket failed every attempt and what it last answered. Each request draws its own bound so that the writes an outage catches open, on every node, do not all ask again in the same instant onto a bucket that may just be recovering; the price is that a failure ending in the minute's last twenty seconds is ridden through only by requests whose bound lies past it. A person's upload or download the bucket keeps failing is answered `503` within that minute (an upload in parts up to thirty seconds later, once its unfinished upload is abandoned). A throttle between two failures starts the span again, since a bucket asking the node to slow down is up. A request its deadline ends says so and names the bucket's last answer. A refusal asking again cannot change (a key the bucket refuses, a bucket that is not there, a certificate the node does not trust, an address no connection can be made to: a port of 0 or past 65535, or one the dialer cannot parse, the proxy's included) fails at once, the check at boot included; a bucket that does not answer at all holds that check for its thirty seconds. A connection refused on any other port, an unreachable network and a name the resolver could not answer yet are asked again, since the bucket's server or the network may come back.

  Against an S3 fake 100 ms away answering every request `500 InternalError`, an 8 MiB upload was given up at 43.3 to 58.1 s after 8 to 12 attempts (deadline 4 min 30 s), a part of an upload in parts at 41.4 to 53.5 s after 9 to 12 attempts (deadline 16 min 30 s), a failing completion at 77.8 to 87.3 s (otherwise 5 min 30 s), and a 20 MiB download at 46.9 to 59.6 s (stall limit 60 s). A failure of thirty seconds was ridden through, as is any shorter than forty; one of fifty-five seconds by one upload in eight. With the bucket stopping at once, an 8 MiB upload answered at 65.0 s (deadline 4 min 30 s), a 16 MiB upload in parts at 65.2 s (95.1 s when it would not let it abandon the upload either), a completion never answered at 60.4 s and one never finished at 65.4 s (otherwise 5 min); a 3 MiB upload across a link at the floor landed, at 91.6 s. A bucket that read the first 4 MiB of each 8 MiB part at once and the rest at the floor ended a 16 MiB upload at 80.3 s (each part with a floor of its own) or 85.3 s (the two sharing one): past its fast start its software read slower than its kernel took the bytes, which no sender can tell from a stopped bucket, and a proxy that buffers an upload hides a slow bucket the same way. One that read only the first 2 MiB of an 8 MiB upload at once kept less than a minute of it unread and was not ended: it landed at 185.8 s. These figures are the fake's.
- **What the client counts.** Every attempt to the bucket is counted by S3 operation and outcome (`crewlet.objects.s3.attempts`), and every request by attempts taken and how it ended (`crewlet.objects.s3.request.attempts`); the gate's limit and queue are gauges (`crewlet.objects.s3.gate.limit`, zero when nothing holds the node back, and `.gate.waiting`). An operation's retries are its attempts less its requests that made one; a request ended before its first attempt is counted `unsent`. Throttles rising is the fleet over the bucket's rate for its prefix (more Gitlet nodes syncing at once than it takes, or a bucket shared with other traffic); failures rising is the bucket's own fault; requests given up are a bucket that failed every attempt of a request for most of a minute. See the
  [metrics reference](../reference/metrics.md).
- **The prefix is optional**, and with or without one the engine touches only names under its own `files/`, `collector/` and `probe/`: another application's objects in the same bucket are never listed as the engine's, judged or deleted.
#### One bucket, several companies

A prefix only keeps companies' keys from colliding. A credential reaching the whole bucket reads, overwrites and deletes every company's files. Share a bucket only where each company's credential is **scoped to its own prefix**: an IAM policy whose object actions name `arn:aws:s3:::<bucket>/<prefix>*` and whose `s3:ListBucket` carries an `s3:prefix` condition of `<prefix>*` (the engine lists below the prefix, never the prefix itself), or the same in a MinIO or SeaweedFS policy. Such a credential has no right over the bucket itself, so the boot check is a probe under the prefix, not a `HeadBucket`. One bucket per company is simpler and preferred. Two companies with the same bucket **and** the same prefix are [another matter](#another-company-in-the-same-place).

#### The boot probe and direct uploads

A node that opens the bucket, at boot or because [the files move there](#moving-the-files-to-a-bucket), runs one probe under `<prefix>probe/<key>`, beside `files/` so the collector never mistakes it for a file:

1. It **stores and deletes** the probe object through the requests every upload makes. A credential that cannot do both fails the boot.
2. It makes a **presigned put whose `x-amz-checksum-sha256` does not match its body**, and expects the provider to refuse it `BadDigest`.
3. It makes the **matching put**, under `If-None-Match: *`, and expects it stored.
4. It makes **the same put again**, and expects `412 Precondition Failed`.
5. It deletes the probe object, however the probe ended.

A provider that did all of it offers **direct uploads**: the client gets a presigned PUT bound to its exact length, media type, SHA-256 and `If-None-Match: *`, so it sends bytes to the bucket itself and cannot store other bytes or a second copy. The engine still mints every key and reads back what was stored, verified against the declared SHA-256, before any row names it. A provider that skipped a step, or ignores the headers, offers none, and uploads stream through the engine: nothing fails. [`/health`](../reference/api-endpoints.md#the-health-envelope) shows it as `objects.direct_upload`, `available` or `unavailable (<reason>)`; the default `nats` backend is always `unavailable`, because only the fleet reaches the broker.

Where step 2 passed, the engine's own single-part puts also carry `x-amz-checksum-sha256` (a header, never the SDK's trailing checksum, which non-Amazon providers refuse), so the provider checks each upload and keeps its SHA-256, which the audit compares.

### One store per fleet

All nodes keep the files in one store, and **the fleet's record says which**: a small value in the coordination store. The first node to boot writes it from its own `store.objects`, without the credentials (which is why the endpoint, the bucket and the prefix are held to 2048, 255 and 1024 characters, and the block to 5 KiB as recorded). Two blocks name the same store where these three agree: `nats`, or `s3:<endpoint>/<bucket>/<prefix>`.

**Every node goes by the record, not by its own file:**

- **The fleet's own bucket** needs nothing but the broker, so every node reaches it.
- **An S3 bucket** needs credentials. [Told for the whole fleet](#moving-the-files-to-a-bucket), it comes with the names of the two, never their values, and each node looks them up in the company's [secret store](secret-store.md), or in its environment where that has none by such a name. Taken from the first node's file, it comes without: each node uses its own file's, which may differ from node to node, and **one whose file names another store refuses to boot**, naming both.

To renew credentials that the whole fleet was told, [store the new ones](../reference/cli.md#crewlet-secrets-set) under the same names. Each node looks once a minute, and goes on with the old ones until the bucket has opened with the new.

**A running node follows the record.** While it can't open a store that files go into, its uploads fail, it serves what the others have, and its log holds `object_store_unopened`, saying why.

**After each file that it puts, it asks whether the record still stands**, by one small write to the coordination store (`object_backends_stand`). So an upload into a store that the fleet has let go of meanwhile is refused (`503`), to be sent again, and never kept where nobody looks. Measured on three broker members in one process: 0.2 to 0.4 ms at the median, and up to 0.67 s with 32 at once.

### Moving the files to a bucket

One request moves them while the company works. No node restarts, and no node's file changes. In the dashboard, change the store on **Settings › File storage**. By command:

```sh
crewlet secrets set FILES_KEY_ID
crewlet secrets set FILES_SECRET_KEY
crewlet fleet set store.objects.backend=s3 \
  store.objects.s3.region=eu-west-1 \
  store.objects.s3.bucket=acme-files \
  store.objects.s3.access_key_id='${FILES_KEY_ID}' \
  store.objects.s3.secret_access_key='${FILES_SECRET_KEY}' -wait
```

`-check` says what that would do and what would hold it up, and does nothing. The same request takes the files to another bucket, endpoint or prefix, but for a prefix inside the old one's `files/` or around it, and `store.objects.backend=nats` takes them back to the fleet's own. It takes [a person who is there](../guides/node-settings.md#changing-a-setting), since it says where the company's data goes.

1. **Every node that runs opens the new store.** One that can't, or whose memory [can't keep its floors](../guides/deployment.md#the-engines-memory-limit) with the [object store's buffers](../reference/memory.md#every-line) of both at once, holds up the move and nothing else, a drained node like any other.
2. **New files go there**, once it is sure to hold no files but the company's: the [collector](#collection-and-audit) would delete another company's as left over. Each read asks the new store first, then the old one.
3. **The older files are copied**, four at a time. Each is checked against the size and SHA-256 of the row that names it.
4. **The old store is let go**, once no node can put anything there any more, everything it lists is copied, and the new one has every file that the company's records name.
5. **What they leave in the fleet's own bucket is deleted a day later**, once every node that runs can use the new store, nothing is on its way into the old one, and the new one has been asked again for every file that the records name. A provider's bucket stays as they left it.

One node with [`data` and `workers`](../guides/fleet.md#node-roles) that can use all of these stores does this, and another goes on where it stops. `crewlet fleet settings` says how far it is, what it waits for, and from when on what they left is deleted. After half an hour without coming nearer it raises [`fleet_setting_waits`](../reference/alarms.md#every-alarm), and [`files_left_behind`](#alarms) where what they left is still there a day past its time.

- **A file that no store gives back whole, or that can't be copied, keeps the old store from being let go.** `crewlet fleet settings` names the first of them: restore it from a [backup](../guides/backup.md), upload it again, or delete it. One that no store had any more was lost before. It is listed, and holds up nothing.
- **[Give up](../reference/cli.md#crewlet-objects-give-up) an old store that is gone for good**, or the files wait for it. It is asked for them three times all the same, ten minutes apart, so one that was only down loses nothing. What it hasn't given back by then is lost, and listed. If a provider's comes back after all, have the files go there again. The fleet's own is looked through a day after it is back, and what the company still lacks is copied from it.
- **You can take it back at any time**: name the store before, and what has gone into the new one is copied back.
- **On the way to the fleet's own bucket**, that has to have room for all of the files, with a fifth of it still free. The same request may give it more, with `store.objects.nats_max_bytes`. A bucket that was emptied is given its size again first, once every server of the broker has the room for it. A server that runs and doesn't write its copy of the bucket holds up the way there, and is named with what to do about it, unless files are still on their way out of it.
- **What is left in the fleet's own bucket stays while something keeps it there**: a node that can't use the new store, an upload that began within a day, or an object that isn't the company's, which you take out (`nats object rm crewlet_files …`). `crewlet fleet settings` names it, and the bucket is looked at again every hour.
- **`null` for each setting** has nobody say any more where the files are to be. They stay where they are, and what is still elsewhere is copied there.
- **Leave each node's own `store.objects` as it is until the files are all there.** Where that is how the nodes reach the old bucket, one that starts without it can't read what is still there. Afterwards the block says nothing any more, and may stay.
- **Nodes [seal boxes to move](code-sandbox.md#a-box-sealed-to-move) once the files are in a bucket**, and restore one at a time until their next start. On the way back to the fleet's own bucket the sealed ones stay behind.
- **Delete a provider's bucket yourself**, after the first [backup](../guides/backup.md#moving-the-files-to-a-bucket) on the new store, and not where the two are one bucket by two addresses. `-check` says so once a [collection](#another-company-in-the-same-place) has left its mark there, within an hour.

#### Maintenance mode

A node started with `-mode maintenance` serves what it holds and publishes nothing, as the last pass of [`crewlet objects migrate`](../reference/cli.md#crewlet-objects-migrate) needs of all of them. The mode is for one start: the next [restart](../guides/fleet.md#restarting-or-draining-a-node) brings the node back into service. In it the node keeps its presence lease, claims no seat and hands no writer to any surface, whether it holds data or not:

- **Served:** reads, a file's download among them, at every level but `linearizable`, which [adds a record](../guides/consistency.md#the-refusals); knowledge search and answers; what the coordination store alone keeps, such as pausing a seat, steering a running turn, answering a parked run, or how far a person has read in Chatlet; and a backup somebody asks for, while the node's [own schedule](../guides/backup.md#every-data-node-backs-itself-up) takes none.
- **Not served:** whatever writes to the tracker, the knowledge base, chat or the agents' emails: the purges, an erase of emails and a project file's upload among it. A data node answers "not here" to a write that another node routes to it.
- **Refused:** an [eviction and a readmission](../guides/retention.md#eviction) (`409 not_publishing`) and a [reanchor](../guides/retention.md#re-anchoring-a-recreated-or-restored-log) (`409 reanchor_refused`), since each adds a record to a log.
- **Left for its next start in service:** the chart's projects and containers, and the repositories that `code.repos` declares. A company revision activated meanwhile is applied, and its webhooks and schedules start then too.
- **Not run:** this store's [collection and audit](#collection-and-audit), and the purge of a [deleted repository](gitlet.md#deletion-and-purge). Whatever came due runs once the node is back.

---

## Writing and reading

**An upload stores its object before it writes the row** naming it, so a listed file always has its bytes in the store, and an upload cut off halfway leaves only an unnamed object, which the collector removes a day later. Before the body is read, an upload whose declared length is over 1 GiB, or whose project does not exist or is archived, is refused. While it streams, the node counts and hashes every byte, and the 1 GiB limit ends the upload the moment the body passes it, leaving nothing in the store. **A body ends only where the client ended it**: one cut short (a closed connection included) is refused, never recorded as the part that arrived.

**A row must be written within twelve hours of its key being minted.** Otherwise the write is refused (`409 upload_expired` over REST); the slowest upload the API accepts takes eight and a half hours (1 GiB at thirty seconds a mebibyte). That bound lets the collector delete without a lock. **A refused write deletes nothing**: the same write may already have landed through another node, so its object is left for the collector, which removes it a day later if nothing names it.

**A download streams**, never holding the file in memory. Every byte is counted and hashed on its way out, and **the last bytes are held back until the whole file has checked out** against its row's size and SHA-256, so a corrupt object is never handed over whole. Over HTTP that is a download ending short of its `Content-Length`; corruption found before the response began is a `500 content_corrupt`.

**A node streams at most 32 downloads at once**, on either backend, and its memory lines count what they hold. One past them waits its turn, in arrival order, for as long as its client waits, and its deadline and stall limit start at its turn. At most two of them are compressed as they stream (the artifact origin's large text files); a download past those two is sent uncompressed.

A read is bounded by a deadline that grows with the file's size (a minute, plus thirty seconds a mebibyte on each of two legs: store to node, node to reader), and by a **stall** limit that ends a read whose store has handed over nothing for a minute, before the first byte as well as between two. A write has the same minute: one the store has taken no more of and not answered for a minute is ended, on either backend. So a store that stops answering mid-transfer, or keeps failing the request a download begins with, cuts it within a minute, not hours.

**A seat reads a file a page at a time** (`read_project_file`). A page is checked for its length only, since a part cannot be held to the whole file's hash. On S3 a page is one ranged request. On `nats` there is no ranged read, so a page deep into a large file first walks the headers of every 128 KiB message before it: a few dozen bytes each, but work that grows with the offset (seats mostly read near the start). Measured, a 64 KiB page at a random offset of a 128 MiB file took 32-36 ms on `nats`; on `s3` the node's side took about half a millisecond, before the provider's first-byte latency.

### Artifact uploads are reserved before they move

An artifact's files reach the store in three steps, and the first moves no bytes:

1. **The intent.** The client declares every file (path, size, SHA-256). The engine decides what it can without the bytes: whether the caller may publish, paths and types, per-file and per-publish limits, which files the artifact **already holds** (carried, below, never sent), and whether the bytes the company's artifacts name, plus outstanding reservations, plus these, fit `artifacts.limits.company_bytes`. It mints one key per new file and records a **reservation** in the coordination store, lasting until the collector could have deleted those objects. One principal may hold `artifacts.limits.pending_bytes` reserved, a company four times that; past it the intent is refused `429 uploads_outstanding`, naming when the oldest reservation expires.
2. **The transfer.** On `nats` every file streams through the engine. On `s3`, when the boot probe proved the bucket honours them, the intent hands a browser or the harness a presigned `PUT` per file, bound to its exact length, served type, SHA-256 as a signed checksum and `if-none-match: *`, so bytes go straight to the bucket and a second put to the key is refused. An agent's sandbox is never handed one: the engine reads the box and streams the files itself. The engine always mints the key.
3. **Finalize.** Before the version is recorded, the engine reads **every new object back** through the verifying reader. A file whose bytes are not what was declared is refused `422 upload_mismatch`, one that never arrived `409 upload_missing`, and a key older than twelve hours is refused as for every write. The reservation is released for every object the recorded version names.

So unnamed bytes never exceed the reservation budget, and a row's SHA-256 is always the digest of the stored bytes, established by the engine however they travelled. The decision is [ADR-0036](https://github.com/crewlet/crewlet/blob/main/adr/0036-bytes-are-reserved-before-they-move.md).

### The company's storage limit

Whatever runs the engine may hold the company's files to one byte limit, `max_storage_bytes` on the [operate limits record](../guides/operate.md#limits). It covers every object a required reference names, each counted once: project files, artifacts and their assets, the brand, Ask Crewlet's files, Gitlet's packs and check logs, the sealed executor sessions, the seats' harness files and the agents' [emails](email.md), which may take [a fifth of it](email.md#how-much-room-the-files-have). With `storage_counts_backups` it also covers each node's newest backup, as the node that took it measured it. **It is held at write time, in the engine**, because a store need not hold a quota of its own (an S3-compatible bucket may have none).

- **What is used is counted from the engine's own records, never by listing the store.** One data node at a time (the `storage-count` fleet duty) counts the bytes the rows name every minute and records the count in the coordination store. Every node adds the bytes it has stored since that count read the rows, the bytes its puts are storing now, and the bytes [upload reservations](#artifact-uploads-are-reserved-before-they-move) hold.
- **A put takes its room as its bytes move.** A put once the limit is reached is refused before a byte moves, and one that would pass it at the byte past it, the way a full store is refused (`objstore.ErrFull`, over REST `503` with no `Retry-After`, in a person's words "There's no room left for the company's files"). Nothing is stored, and the refusal names who makes the room. Puts running at once on one node share what is left, so together they never pass it.
- **An upload is held once, from its intent.** An artifact intent takes room for its whole upload before any key is minted, since a presigned put never passes through the engine, and its reservation then holds those bytes until a version names them. The engine's own put of reserved bytes is not held again.
- **Maintenance is not held.** Gitlet's compactions, the rewrites that expunge deleted code, and its published layers store what the rows already name, or what no count names, so a company over its limit can still free what it deletes.
- **A lowered limit deletes nothing.** A company already past it keeps every file and is refused every new one until files are deleted or the limit is raised. A deletion frees its bytes at the next count after its row is gone.
- **The limit can be passed only by what other nodes store or reserve before this node sees it**: their puts since the last count, and reservations made since this node last read them. A node that cannot read the limit, the count or the reservations refuses the put as unanswered and stores nothing. A backup is never refused by the limit, since it is the copy a restore needs; its bytes count only where the record says so.

The decision is [ADR-0199](https://github.com/crewlet/crewlet/blob/main/adr/0199-a-companys-files-are-held-to-one-byte-limit-at-write-time.md).

### An unchanged file is carried, never copied

A publish names every file by SHA-256; a file **the same artifact already holds** is carried: the new version's row names the existing object and no bytes move. A carry is the one way a key is named by a record other than its uploading write, and three rules keep the collector's lock-free deletion sound:

- the applier performs a carry only by finding the artifact's own live reference to that object **in its own apply transaction**; finding none, it skips the record identically on every data node, and the publisher is told `409 carried_object_gone`, naming the files to send again;
- every record that adds or removes an artifact's object reference is ordered on that artifact's own subject, so no carry can race a removal;
- **no carry crosses an artifact**, so a publish cannot learn whether another artifact holds a digest. A library two artifacts both use is stored twice.

---

## Collection and audit

Deleting a file deletes only its row; the object is garbage from then on. One data node at a time (the `object-collector` fleet duty) runs two passes against the store, judged against the replicated estate it holds:

- **Collection, hourly.** It pins the estate (a barrier on the log of every domain declaring a table that names objects: the tracker's, the artifacts log, Ask Crewlet's, the executor log, the code log, the email log), lists the store, and deletes every object **stored more than a day ago by the store's own clock, whose key was minted more than a day ago, that no row ([live, retired, derived or expendable](#live-retired-derived-and-expendable-references)) or [job's record](#named-by-a-jobs-record) names**. It reads every such domain whichever of the engine's own backends the company runs, since every data node applies every domain's log. It deletes while listing: on S3, batches of up to 500 judged objects in one `DeleteObjects` request, one batch at a time; on `nats`, or a gateway refusing that request, each object on its own, up to sixteen at a time ([How far it scales](#how-far-it-scales)). The day is the grace an in-flight upload gets between storing its object and writing its row. Only a name under the engine's `files/` corner is the collector's; anything else in the bucket or under the prefix is never counted, judged or deleted. A collection that cannot read the whole estate (this node holds a record it could not apply) **stops deleting**, since an unread row may name any object; the report says what it deleted and why it stopped.
- **Audit, daily.** It asks the store about every object a **live** row names, up to thirty-two questions at a time, reading rows a page at a time in key order.
  - On S3 a question is a **listing of a range**: the next rows in key order span a range of keys, and one listing answers what a HEAD of each would. A listing answers a thousand keys but the range also holds objects no live row names (a replaced file's, a retired or derived row's, an upload not yet named), so the audit measures how many each listed range holds and cuts the next to fill nine hundred keys (fewer rows the more it keeps between them; its first range is listed before it cuts a second). The hundred keys left over give room for a fuller range, so a range fits one request and an audit costs a request per nine hundred keys among the live rows'. Only an object a listing passes over is asked about by name.
  - On `nats`, whose listing keeps no order, and on an S3 Express directory bucket, which lists in none, it reads the **whole listing a window at a time**: each listing keeps the hundred thousand smallest keys after the last window's (about thirteen MiB on the duty's node), and rows in that window are judged from it, so N objects are listed once per hundred thousand. A name the listing hands on holding nothing (on `nats`, metadata that does not decode, or a name only a delete marker holds) is asked about by name, and so is everything after a listing that **fails**.
  - **Missing**: the store answers it does not hold the object. **Damaged**: it holds it at another size, or under another SHA-256 where the store answers one (`nats` keeps one; S3 answers one only for an object asked about by name, uploaded in one request to a provider the boot probe proved checks checksums), or as no object it can read (on `nats`, undecodable metadata, answered definitely, not as a failure). **Unanswered**: the store **fails** to answer, its client asking again until the question's deadline. Anything but "holds it whole" or "holds it wrong" is asked once more before being called anything: at the end of the pass, or at once when a hundred thousand others are waiting. Each is a file that cannot be counted on to download, and raises [`objects_missing`](#alarms) naming the first hundred, as `PROJECT/path`, with what was found.

  **One object is never the audit's failure.** An object the store fails on both looks (a gateway erroring on one object every time, say) is reported **unanswered** and the audit runs to its end, once the store answers a question after it. What fails an audit is the store failing: thirty-two questions in a row with none answered between, or, when the last questions are failures, one more question about an object it had answered failing too. A store that went away mid-audit is retried ten minutes later, and none of the questions it failed is taken for a finding. On S3 a **listing that fails** (deadline passing while the bucket throttles or fails) is set aside with its range and listed **once more** at the end of the pass instead of asked about object by object: only what that listing passes over is asked by name, and a range whose second listing fails too is unanswered, file by file.

A node whose copy of the tracker, the code log or the artifacts log is out of service does not hold the duty (its passes would read the file-naming rows through a read that copy refuses) and gives it back if held; a node whose copies serve takes it at its next minute's turn ([singleton duties](seat-ownership.md#singleton-duties)).

A failed pass is retried ten minutes later. A collection that does not complete, because the store failed it or it stopped judging, logs a `WARN` line, `objects_collected`, with why; a failed audit logs `objects_audited` at `WARN`. The duty records each pass in the coordination store, so every node's [`/fleet`](../reference/api-endpoints.md#get-fleet) and `crewlet objects status` show the same report, naming the node that ran it, and a node taking over keeps the schedule and the last audit's findings. It runs no pass until it has read that report: one the coordination store does not give up is asked for again at the duty's next turn, a minute later, rather than taken as nothing recorded, which would write the last findings out. An audit that fails or stops part way never hides what the last completed one found. A report names the store its passes ran on; one of **another store**, left behind when the fleet [moved its files](#moving-the-files-to-a-bucket), is no report of this one: the node taking the duty collects then audits the new store as its first two passes, and `/fleet` and `crewlet objects status` show `not_yet` until the first records one.

**A pass keeps the duty while it runs.** The lease is renewed four times a lease, every 45 seconds, so a multi-million-object audit stays on its node however long it takes. A pass stops the moment a renewal answers that another node holds the duty, and once no renewal has confirmed it for two and a quarter minutes (the three-minute lease less one renewal, the longest no other node can have taken it). A single renewal the coordination store refuses or holds on to costs nothing: none waits longer than 45 seconds, so the next is always asked in time. A stopped pass records nothing; the holder records its own.

### Another company in the same place

Two companies keep their files in one place where their settings name the same bucket and prefix, or where one was started from a copy of the other's disks. Each one's collector would take the other's files for garbage. So it finds out whether it is alone before it deletes:

- **Each collection leaves a mark**, a small object under `<prefix>collector/`, and records it in the coordination store. Three are there at a time, reaching back a few hours. A mark that isn't recorded is another company's.
- **While another's last mark is younger than thirty days, nothing is deleted and no upload is abandoned.** Both companies stop, since nothing says which of the two is in the right. Collections still list and judge, and report for whose sake they kept how many objects. A company that is stopped leaves no marks: it finds its files again for thirty days.
- **While both are at work, [`object_store_shared`](#alarms) fires on both.** [Move one of them](#moving-the-files-to-a-bucket) to a prefix of its own, and leave the old place as it is: thirty days after that company's last mark the other one's collector removes what it left.
- **A company restored from a backup into the bucket it had** finds the marks that it left after that backup and doesn't know them. So it deletes nothing for thirty days either, and what was stored after the backup is still there should a newer one be restored. If the alarm fires then, it is gone within a few hours.

To end the wait early where nobody else keeps files there any more, delete the objects under `<prefix>collector/`: the next collection goes on.

This is no way to run two companies in one place, and it can't help one that isn't running: a copy started after the company was stopped may find only marks that it knows, and removes what was stored since the copy was made. The fleet's own bucket is reached by nobody else, and takes no marks.

### Live, retired, derived and expendable references

Every table whose rows name objects declares one of four kinds:

- **Live**: the object is part of something the company holds, such as a file's bytes. The collector keeps it, the audit checks it, a backup carries it (and every object a record its restore replays names, since those records write live rows too), and [a move](#moving-the-files-to-a-bucket) of the files copies it.
- **Retired**: the object has been replaced and nothing new reads it, but a reader that has not caught up may still be fetching it. A retired row keeps the object from the collector until the part of the engine that wrote it deletes the row once its grace has passed; the collector then deletes the object at its next pass. The audit never asks after it, and a backup never copies, counts or asks after it: on `s3` it stays out of the backup's `objects/`; on `nats` its bytes ride the bucket's stream snapshot, uncounted and unchecked. A move copies it, for the reader that has not caught up.
- **Derived**: the engine can build the object again from what live rows name, so losing it costs a rebuild, no data. A derived row keeps the object from the collector while the row stands and owes it no grace: readers go on without it when it is gone, so the writer may delete it the moment it replaces what the object holds, and the collector deletes it at its next pass. The audit never asks after it (a lost derived object raises no [`objects_missing`](#alarms)), and a backup treats it as a retired one's. A restore brings the rows back without their objects, and the engine rebuilds them. A move **does** copy it, as it copies a live one: backups are taken often and restored rarely, so carrying it would cost its bytes at every backup to spare a rebuild after a restore, while a move is made once, and an object it left behind would be rebuilt on every node, at a cost growing with everything it was built from. One the old store cannot give back is counted and left behind, never holds the move up, and never raises an alarm.
- **Expendable**: nothing is owed the object and nothing builds it again, but its reader goes on without it. The only expendable rows are `executor_box_archives`, each naming a [box sealed](code-sandbox.md#a-box-sealed-to-move) for its conversation's next turn, which starts in a new box if the box is gone. An expendable row keeps the object from the collector while the row stands and owes it no grace. The audit never asks after it and a backup never copies, counts or asks after it. A move copies it from one S3 bucket to another, but never into the fleet's own: a box takes up to 1,280 MiB, and none is restored from there.

| Kind | Kept from the collector | Audited | Carried by a backup | Copied by a move |
|---|---|---|---|---|
| Live | yes | yes | yes | yes |
| Retired | until its row's grace has passed | no | no | yes |
| Derived | for as long as its row stands | no | no | yes |
| Expendable | for as long as its row stands | no | no | between S3 buckets |

A project's files are live rows, and a file never retires one: a replaced file's bytes go at the first hourly pass once nothing names them and they were uploaded more than a day ago (see [One object per upload](#one-object-per-upload)). So is the log a failed [check](gitlet.md#checks) kept (at most its last 64 MiB, named by its `code_check_logs` row), since nothing rebuilds it once its run is gone: its row goes with its check's, 30 days after the check ended (up to a day more in a repository whose checks stopped ending, [How long a check is kept](gitlet.md#how-long-a-check-is-kept)) or with its repository's purge, and the collector's next pass takes its bytes.

A seat's executor session is live too. Its `executor_sessions` row names it, and nothing rebuilds the harness's transcript once the run that wrote it is gone, so the object is kept, audited and carried by a backup until a release, a retention delete or the seat's removal takes the name off the row ([ADR-0073](https://github.com/crewlet/crewlet/blob/main/adr/0073-a-seats-executor-session-is-a-sealed-object-its-turns-row-names.md)). So is each large payload a session keeps apart (an image, a whole PDF it read), one object however many of the seat's sessions hold it: an `executor_session_media` row of each turn whose session holds it names it, and the rows go with their turn's session, so the object goes once no session that holds it is kept. A lost session raises [`objects_missing`](#alarms) like any live object; that the conversation's next turn starts fresh is the launch's tolerance of the loss, not a reason to stop accounting for it. A seat's harness file kept as an object is live the same way: its `executor_harness_files` row names it until a later change rewrites or removes the file, or the seat's removal takes it.

The first retired rows are [Gitlet's](gitlet.md): when a compaction merges a repository's small packs into a larger one, each replaced pack moves to `code_packs_retired` and keeps its object for **a day**: 2 hours 39 minutes more than the longest read a clone of the largest pack a row can name is allowed (21 hours 21 minutes), and more than the two hours the clocks of the sweeping node and the broker that stamped the retirement may disagree by while no node raises [`clock_skew`](../reference/alarms.md). So a Gitlet node still serving the old pack list, or a clone that began on it, finishes its read. The `code-retention` duty then removes the rows past their day (by a record on the code log per repository holding some, which every data node applies), and the collector's next pass deletes their objects. A deleted repository's purge takes its retired rows too.

An [expunge](gitlet.md#expunge) retires packs the same way; these are the packs whose bytes somebody may want gone: those holding what no ref reached, a secret force-pushed away among them. Its begin leaves them **dropping**: still `code_packs` rows, so still live (kept, audited, carried by a backup taken then). Its commit moves them to `code_packs_retired`, where they keep their objects for the same day, for a clone already reading one, before the duty's sweep removes the rows and the next collector pass deletes the bytes. So a purged object leaves the store a day and at most about an hour and a quarter after its purge commits, and the purge's answer says so. Two copies outlive that: every backup taken before the commit (on `nats`, before the collector deleted the bytes, since the stream snapshot carries every object the bucket holds, retired included; [A purge and the backups before it](../guides/backup.md#a-purge-and-the-backups-before-it)) and, on a [versioned bucket](#choosing-a-backend), the noncurrent version the deletion leaves, for as long as the bucket's lifecycle rule keeps one. Decisions: [ADR-0081](https://github.com/crewlet/crewlet/blob/main/adr/0081-a-retired-reference-keeps-its-object-for-a-grace.md); the compaction's rules (what a merge keeps, why a retired pack outlives its longest read) [ADR-0090](https://github.com/crewlet/crewlet/blob/main/adr/0090-a-compaction-merges-packs-without-judging-reachability.md); the expunge's (what it keeps, why it drops in two records) [ADR-0099](https://github.com/crewlet/crewlet/blob/main/adr/0099-an-expunge-drops-only-what-no-ref-or-in-flight-row-reached-within-its-grace-in-two-records.md).

The first derived rows are Gitlet's too: `code_layer_parts`, the stored bytes of each repository's **published layers** (a multi-pack-index layer, its bitmap and the commit-graph layer over the same packs), written once for the fleet rather than by every Gitlet node over the whole history. Any Gitlet node can rebuild a layer from the repository's packs (live rows), so a lost part costs a rebuild only: no `objects_missing`, and a backup leaves the parts out. A layer's bytes are cut into parts of at most **1 GiB**, all uploaded at once so each is named on the log well inside the twelve hours a write may take; a repository's chain holds at most **32** layers of at most **16** parts each, and a publication that replaces a layer removes its rows at once.

### Named by a job's record

A short-lived job's output is named by the job's record in the [coordination store](coordination.md), not by a row: a company export's archive is cut into parts, and its `company_export` record names them. So is a database in a harness memory that waits for a node able to apply it, by its `harness_pending` record. The collector reads those records once a pass, before the tables: an object is kept while a record names it and goes at the first pass after neither a record nor a row does. It is never audited, carried by a backup or counted against the [storage limit](#the-companys-storage-limit). A [move](#moving-the-files-to-a-bucket) brings both, and asks these records too before it lets the old store go. Records that cannot be read fail the pass, which deletes nothing; a `harness_pending` record that cannot be read is removed a day after it was taken, so it holds up collection no longer ([ADR-0206](../../adr/0206-a-short-lived-jobs-objects-are-named-by-its-coordination-record.md)).

### Unfinished uploads

An upload that died part way (a node killed mid-upload, or a delete interrupted between its two halves) leaves bytes **no name reaches**: on S3 a multipart upload nobody completed or aborted, which the provider bills for; on `nats` the messages of an object no closing message names. No name listing shows them, and each can be a gibibyte. So every collection also asks the store for them and abandons each begun more than a day ago by the store's own clock (in-flight uploads are unfinished too, and none takes that long), unless it was being stored under somebody else's name. The report's `abandoned` is the count; a store that refuses the question (an S3 identity without `s3:ListBucketMultipartUploads` or `s3:AbortMultipartUpload`) is reported as `sweep_error` and does not fail the collection.

On `nats` a finished file looks the same to a broker member that lost its closing message, and abandoning it would delete it on every member. So every message of an upload carries the object's name, in the header `Crewlet-Object`, and the collector abandons a named upload only when one of these holds:

- **the bucket holds the object made of a later upload's messages**: the first one failed and was tried again;
- **nothing names the object**, judged exactly as a deletion judges it: the logs caught up, every record applied, nothing [this build cannot see](#what-a-build-cannot-see), and the [jobs' records](#named-by-a-jobs-record) read.

One that cannot be judged stays, and so does one that is still named, or whose header this build cannot read, as a newer build may write it. `sweep_error` counts each kind and names the first five of the last two by upload (the last part of its messages' subject, `$O.crewlet_files.C.<upload>`), a named one by its object too. An upload whose messages have no such header is judged by the day's grace alone.

A named one is either a file's own messages or what a failed try left beside a whole file, delivered after the try that finished; the audit tells which. If it doesn't report the file, and the file opens, there is nothing to do: the messages go once nothing names it. If it reports the file missing or damaged, the member leading `OBJ_crewlet_files` has probably lost part of its copy. Another member may still hold those files whole, and they read again once a whole member leads: move the lead with `nats stream cluster step-down OBJ_crewlet_files` (on an embedded fleet with the [operator key](../guides/deployment.md#reaching-an-embedded-fleets-broker-with-the-nats-tool)), again if the next leader is short too.

### Why a deletion needs no lock

The danger is deleting an object as a write comes to name it. With one object per upload, only the uploading write can name an object, so the question is whether it can land **after** the collector judged the object unnamed. Two rules close it:

- **A write may name a key minted at most twelve hours before it is decided**, by the deciding node's clock, and is refused otherwise.
- **The collector deletes only an object whose key was minted more than a day ago**, by its own clock, **and which was stored more than a day ago**, by the store's: the `Date` an S3-compatible bucket answers, floored to the second, or the time the `nats` bucket's stream leader answers, read as the pass begins. It deletes only what a complete, pinned estate does not name.

A store that answers no time of its own has the pass delete and abandon nothing, and the collection's report says why: no node's clock stands in for it, since one running ahead would delete early. A deleted object is past the twelve hours by twelve more, so no write that could still land can name it. This holds while the deciding node's and the collector's clocks disagree by less than that margin, and the engine watches: every node reads the fleet's clock (the median of the data nodes' clocks) off the coordination store's position register, and raises [`clock_skew`](../reference/alarms.md) once its own clock, or on a data node that of the broker member leading the register, stands more than an hour from it, so while none does, two disagree by two hours at most (see [Every machine's clock](../guides/deployment.md#every-machines-clock)). There is no lock, second look or coordination round trip, and two collectors at once are safe: deleting an already-gone object is not an error. An artifact's [carried files](#an-unchanged-file-is-carried-never-copied) keep the rule: a carry names only an object the same artifact still names, checked where it is applied. The decision is [ADR-0027](https://github.com/crewlet/crewlet/blob/main/adr/0027-a-deletion-from-the-shared-store-needs-no-lock.md).

### What a build cannot see

A collection reads the tables **its own build** declares, and another build can run a domain whose rows name objects. So before judging anything it asks whether an unreadable row may name a file, and **deletes nothing while one may**, reporting why on the pass:

- **A data node the fleet counts runs a state log this build does not**: another build, part way through a rolling upgrade, and the log is one it added or one retired since. Counted as the log trim counts a log's readers: a merely offline node holds collection back, an operator-evicted one does not. Collection resumes once every data node runs the same build, so a rollout finishing within the day's grace costs nothing.
- **The register's row of a data node the fleet counts can't be read** (it is damaged, or a newer build wrote it in another shape): which logs that node runs can't be told. Collection resumes once this node is upgraded to that build, or that node has started once, which writes its row again. One that is gone for good is evicted (`crewlet retention evict`).
- **This node's own copy of the estate was migrated by a newer build**: the node was rolled back. The migration runner steps over a version this build does not carry, so the node boots but cannot read the tables that version made, and its own row names only the logs it runs now; on a one-data-node fleet its copy is the only witness. Collection resumes when a build carrying those versions runs on it again, or after you restore a [backup](../guides/backup.md) this build took.

An answer the node cannot get (coordination store unreachable, its copy of the estate not open) is a failed pass, retried, never one that went ahead. A final pass of [`crewlet objects migrate`](#moving-the-files-to-a-bucket) asks the same question and refuses on the same answer.

---

## Alarms

| Alarm | Fires when |
|---|---|
| `objects_bucket_near_ceiling` | the fleet's NATS bucket holds more than four fifths of its byte reservation, as the collector-duty node last read it: once full every upload is refused. Give the bucket more (`crewlet fleet set store.objects.nats_max_bytes=…`), or move the files to a bucket of its own |
| `email_space_near_limit` | the files of the agents' [emails](email.md#how-much-room-the-files-have) take four fifths of the room they have in the store, or those of outsiders whom no agent has answered yet four fifths of their half: once it is full, a new email has to come again later. Raised on the collector-duty node, and only while the company has email |
| `objects_missing` | the collector's last completed audit found files whose object the store does not hold, holds at the wrong size, under the wrong digest or as nothing it can read, or would not answer for twice while it answered for the rest; raised on the collector-duty node, since one node's audit of a shared store is the fleet's |
| `object_store_shared` | the collector of another company, or of a copy of this one, works in the same bucket and prefix, so that neither deletes anything there ([Another company in the same place](#another-company-in-the-same-place)); raised on the collector-duty node until the other one has been away for a few hours |
| `files_left_behind` | what the files left in the fleet's own bucket is still there more than a day past the time it was to be deleted ([Moving the files to a bucket](#moving-the-files-to-a-bucket)); raised on the node that moves them, naming what keeps it, such as an object that isn't the company's, or an upload that only a newer build can read |
| `clock_skew` | a clock stands more than an hour from the fleet's (the median of the data nodes' clocks, read off the position register by each node's position heartbeat, or a node without `data` by its clock row's beat): on the node whose own clock moved, naming it, and on every data node when the clock of the broker member leading the register did. The collector's grace and a retired pack's both rest on every clock keeping within that hour ([Why a deletion needs no lock](#why-a-deletion-needs-no-lock)) |

Once the bucket is full every upload is refused, a seat's session and the company's files alike. A company of twenty seats or more can fill the default bucket with sessions and saves alone: move it to an S3 bucket ([Moving the files to a bucket](#moving-the-files-to-a-bucket)) rather than raise the reservation again.

A missing or damaged object is a store that lost or changed bytes it acknowledged, an unanswered one a store that will not serve them: check the store's health (the `OBJ_crewlet_files` stream on the data nodes, or the bucket's) and restore the files the report names from a [backup](../guides/backup.md), or upload them again.

---

## Running it

### Choosing a backend

Keep **`nats`** unless a reason below applies. It needs nothing the engine does
not already run, survives what the logs survive, and is backed up with them.

Take **`s3`** when:

- the files will outgrow a data node's disk: every member keeps every object;
- the company already keeps its data in a bucket it backs up, versions or
  replicates on its own terms;
- the fleet's broker is an external NATS cluster whose operators would rather
  not hold files;
- nodes without `data` will move large files: such a node reaches the
  broker's bucket across its leaf link, where whole reads ran at about half
  a member's rate;
- seats will read pages deep into large files: on `nats` a page costs a walk
  to its offset, on `s3` one ranged request;
- the fleet is clustered and reads many small files: on `nats` every read
  makes a consumer, which a cluster decides on together, and one read in a
  few hundred waits a second for a request the cluster dropped; on `s3` a
  read is one request;
- the company has twenty seats or more: a seat's executor sessions plus the
  saves of its running ones it replaced reach up to twice its
  [`max_bytes_per_seat`](conversation-sessions.md#configuration), so at the
  64 MiB default five seats take a quarter of the 2.6 GiB bucket the smallest
  data volume crewlet-operator admits gives, and twenty fill it;
- the company will keep well past a million files: on `nats` the daily
  audit lists the whole bucket once per hundred thousand of them, so its
  cost grows with the square of the count ([How far it
  scales](#how-far-it-scales)); on `s3` it lists each key once.

**To try `s3` on one machine**, the repository's `docker-compose.yml` carries
a SeaweedFS service behind the `s3` profile: `docker compose --profile s3 up
-d --wait`, create a bucket on it (`aws --endpoint-url http://127.0.0.1:8333
s3 mb s3://crewlet-files`), and name it in `store.objects` with
`endpoint: http://127.0.0.1:8333`, `region: us-east-1` and `path_style: true`.
It runs with no identities, so it accepts any key pair and listens on loopback
only; a store other people reach needs identities, and one key per company
scoped to that company's prefix.

**A versioned bucket keeps every object the collector deletes**, as a
noncurrent version, for as long as the bucket's rules say, and every upload is
an object of its own, so a file rewritten daily leaves a noncurrent copy daily.
Give it a lifecycle rule that expires noncurrent versions (S3's
`NoncurrentVersionExpiration`, or your provider's equivalent) after however
long you want deleted files recoverable, or it grows for the life of the
company.

**An S3-compatible gateway must date what it lists.** The collector judges an
object's age by the `LastModified` its listing carries and an unfinished
upload's by its `Initiated`; where a gateway omits either, the engine leaves
that entry alone rather than read it as older than every grace, which would
abandon an upload still in flight. Such a pass reports what it left alone in
its `error` (an object) or `sweep_error` (an upload) on
`crewlet objects status`. Uploads left that way are billed until the bucket
aborts them, so give such a bucket a lifecycle rule for incomplete multipart
uploads (S3's `AbortIncompleteMultipartUpload`).

### Taking a data node away

There is nothing to move by hand. On `nats` [removing the
node](../guides/fleet.md#removing-a-node) gives its copy of the files to another
member first, like that of every stream; on `s3` no node holds an object.

### Watching it

`crewlet objects status` prints the store, the node that ran the last passes,
and what each found; `--json` prints the fleet answer's `objects` block. The
dashboard draws the same under **Settings › File storage**.

---

## How far it scales

- **`nats`: the copies follow the broker.** The bucket lives on the stream's
  replica set, so capacity is the smallest member's disk and write throughput
  is the stream's: a 1 GiB upload at three copies is three gibibytes across
  the broker's routes. Adding data nodes adds broker members, not space for
  files.
- **`s3`: the bucket's.** Capacity and throughput are the provider's; each node
  pays only the requests its own uploads and downloads make.
- **A verified byte costs a hash on the node.** The serving node SHA-256s every
  upload and download, so one stream runs no faster than it hashes (1.3 GB/s
  with SHA instructions, 324–353 MB/s without), whichever backend holds the
  bytes.
- **The collector lists the whole store**, once an hour, on one node. A
  listing streams, and is judged 500 keys to a query against an index on the
  file row's object column. The audit reads live rows a page at a time in one
  merged key order and asks the store outside every read, so it never holds an
  estate read open across round trips; a retired or derived row costs it
  nothing, and a backup on `s3` no request.
- **On `nats` every listing starts by reading the bucket from disk**: the
  collection and its sweep each list once an hour, an audit once per hundred
  thousand objects. A listing is given a tenth of a second a MiB ([the fleet's
  own bucket](#the-fleets-own-bucket--nats-the-default)); on a single data node
  uploads and downloads wait while it reads.
- **On `nats` every listing also has the leader count the bucket's names**, a
  sort of them all: 0.2 seconds of a 2.4-second listing at a hundred thousand
  names, 2.6 of 26 at a million, on two cores. A listing that was not handed
  them all, as when one was deleted meanwhile, and a collection that finds an
  unfinished upload read the names besides, a hundred thousand a page and a
  sort a page: 0.5 and 30 seconds. A page is given up to thirty seconds, about
  twenty million names.
- **On `nats` an audit lists the whole store once per hundred thousand
  objects**, the window it holds in memory at 127 bytes a key, so it names N ×
  ⌈N / 100,000⌉ objects. At the broker's 63,000–94,000 names a second, a
  million objects are ten listings and two to three minutes, two million twenty
  listings and seven to eleven minutes, the counts not included; asking each by
  name (15,000–19,000 a second with 32 out on a member's own client) would take
  one and two. The listing saves requests: five hundred names a pull from
  whichever replica holds it, so two million objects are eighty thousand pulls,
  not two million leader reads. A larger window lists less for 127 bytes a key
  more; the cost squares past a window, so a company far past a million files
  on `nats` is better served by `s3`, whose listing keeps an order. An S3
  Express directory bucket lists in no order either: two million objects are
  forty thousand listing requests in about twenty minutes, against two million
  HEADs in 23–24 (in-process fake 20 ms away).
- **An audit on S3 costs a listing request per nine hundred keys.** Its ranges
  tile the bucket's `files/` keys, so it lists that corner once and HEADs only
  an object a listing passed over: two million live-row objects are about
  2,200 `ListObjectsV2` requests a day where the bucket holds little else,
  against two million HEADs. Any other object among their keys (a replaced
  file's, a retired or derived row's) costs the same as a live one, because the
  audit measures each range's density and cuts the next to fill nine hundred
  keys; an index over a repository's packs, one object per one to eight packs,
  adds as many requests again as the packs. Cutting by live rows alone
  overflowed into a second request (0.00222 requests a row against 0.00135 by
  density, with an object beside every fifth live row). Among the last day's
  keys (uploads not yet named, versions of files rewritten that day) ranges
  may take two requests, but those are a day of uploads. The S3 backend's
  benchmark listed 31,400–33,000 names a second from a bucket 20 ms away and
  15,600–16,900 from 50 ms, one listing at a time: one to two minutes.
- **The collector asks the store in parallel, and no harder.** The audit keeps
  up to 32 questions out at once (a range listing on S3; a stat of an object a
  listing did not show, or of every object once a listing of an unordered store
  has failed), so it asks 32 divided by mean latency a second over warm
  connections, inside AWS's documented 5,500 reads a second per prefix unless a
  question averages under 6 ms. By HEAD, a bucket 20 ms away answered
  1,380–1,450 a second with 32 out and one 50 ms away about 610, against 47 and
  19 one at a time: two million objects take 23–24 minutes and 55, not twelve
  hours and twenty-nine.
  - **S3 deletes** each batch of up to 500 judged objects in **one
    `DeleteObjects` request**, one batch at a time: a million unnamed objects
    are two thousand requests. AWS's 3,500 writes a second per prefix does not
    say how a batch's keys count, so a batch is taken to spend one write a key;
    one batch out reaches a quarter of them only if answered in under 0.57 s,
    leaving the rest to uploads. A gateway that refuses the verb (Google Cloud
    Storage has none) gets one deletion per object, up to 16 out, a quarter of
    the prefix's writes only if a deletion averages under 18 ms.
  - **`nats`**: a question by name is a read from the bucket stream's leader,
    a deletion three requests to it, two of them replicated writes. The
    benchmark answered 15,000–19,000 questions a second with 32 out on a
    member's own client against 4,800–8,600 one at a time, and 5,600–23,400
    against 2,100–2,800 from a follower at three replicas: about two minutes
    for two million objects on a member, against four to seven.
  - The S3 figures are against an in-process fake held that far away; no real
    bucket has been measured.
  - Every bound is on requests in flight, not a tuned rate: a slowing store is
    asked more slowly, and a failing one stops the pass with at most that many
    out: a collection at its first failed deletion, an audit at the
    thirty-second failed question in a row.
- **The estate is still whole on every data node.** Only file bytes leave it;
  every row, a file's included, is on every data node.

## What it does not do

- **It does not place the estate.** Tasks, pages and every other row are still
  whole on every data node; only what a row names by key is in the store.
- **It does not version bytes on its own.** A new version of a file is a new
  upload, a new object and a new row naming it; the previous version's object
  is collected at the first hourly pass after no row names it, once it is more
  than a day old.
- **It does not dedupe.** Identical bytes uploaded twice are two objects; see
  [One object per upload](#one-object-per-upload).
- **It is not for artefacts larger than 1 GiB.** Those belong in a store built
  for them, with a link in the project.

The decision is
[ADR-0026](https://github.com/crewlet/crewlet/blob/main/adr/0026-the-estate-names-an-object-and-a-store-keeps-its-bytes.md):
the estate names an object, and a store the fleet shares keeps its bytes.
