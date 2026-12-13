// Package artifactupload is how bytes become a version: upload intents and their
// reservations, the two transfer legs, the verified finalize, and THE publish
// pipeline every surface calls (the dashboard, the CLI, the agent tools and a
// page saving itself).
//
// # Bytes are reserved before they move
//
// An intent ([Service.Intend]) decides everything a publish can decide without
// the bytes: paths, media types, per-file and per-publish limits, which files
// the artifact already holds (those are carried and move nothing), and whether
// the bytes still to move fit the principal's pending budget, the company's
// (four times that), and the company's quota counted over what its artifacts
// name and every other hold outstanding. Only then does it mint one key per new
// file on the engine's own clock and record the hold in the fleet's
// reservation ledger, one coordination record written by compare-and-set, so
// two intents racing for the last of a budget cannot both win. The same write
// holds the bytes to the company's storage limit (ADR-0199): room is taken on
// the node against the ledger the write is built on, so intents on two nodes
// cannot both win its last either, and given back once the room counts the
// hold, so the engine's put of reserved bytes is not held again, and a record
// naming them counts them as stored before its hold lets them go. A hold lasts
// until the object collector could have deleted the bytes it answers for, a
// fleettime.Deadline no node reads as passed early (ADR-0203), so the bytes
// the store holds that nothing names never exceed the holds, where
// they used to be bounded only by the collector's day. The objects the pipeline
// writes itself (a linted page, an edit's result, a copied CDN file, a tool's
// inline content, a copy of the adopted brand's logo or face) are reserved the
// same way before they are stored.
//
// # Adopting a brand kit
//
// A kit's logos are stored sanitised (brandformat.Sanitize), so the bytes a
// page serves are never the bytes a stranger uploaded. An adoption copies every
// file the kit serves, sanitised again, beside the stylesheet generated once,
// all under one reservation, and refuses an unreadable text colour before any
// byte moves, so a refusal costs nothing to undo.
//
// # Two transports, one key
//
// On an S3 bucket whose boot probe proved it, a client other than an agent's
// tool is handed a presigned put bound to the file's exact length, type, digest
// and if-none-match; every other file is put through the engine
// ([Service.Transfer]), claimed on its upload's record first so no second put of
// its key ever runs, and checked against its declaration as it completes. An
// agent's sandbox is never handed a URL: a presigned put is a credential an
// injected agent could aim at any bytes.
//
// # Finalize reads back before it decides
//
// Whether a file arrived through the engine or straight to the bucket, a
// finalize ([Service.Create], [Service.Publish], [Service.AddAsset]) reads every
// new object back through the object store's verifying reader before the record
// is decided, and holds it to its type: UTF-8 for text, a format's leading bytes
// for a binary file, so a polyglot cannot pass for a benign one. The row's
// digest is therefore the digest of the stored bytes, established by the
// engine, on every transport. The engine mints every key; a client never names
// one.
//
// # One pipeline
//
// So a rule about what may be published is enforced on every path: edits
// against the base version's source, the policy linter (lint), copies of
// allowlisted CDN files into the version (vendor), credential shapes refused in
// what an agent publishes, search text, runtime contract resolution, and the
// domain's writer last. An agent's turn is held to its guardrails (twenty
// publishes, ten of them on one artifact, 128 MiB written) before any byte
// moves.
//
// # No node's clock decides a claim
//
// A keyed finalize holds its record's lease (coord.ClassUploadFinalize), once
// the record is the caller's own, until it ends, renewed on its own goroutine
// at the deployment's seat lease TTL, so a retry of the operation is refused
// while the store holds it and takes the record up once the store says it
// lapsed or was given back, however far the retrying node's clock stands from
// the first one's; a record its operation closed is answered from its outcome
// before any lease is asked, a closed record never written again. The lease's
// epoch orders the claims (# Who writes a claimed record). The run writes its
// version only inside the window its last confirmed renewal certified
// (coord.ExclusiveThrough), on its own monotonic clock; past it the run ends as
// an outcome nobody established and keeps everything for the retry, which then
// counts it among a record's offers. Its undo of a refusal and its close are
// record writes, made only while the record is still its claim (# Who writes a
// claimed record). The window is a check, not a token: a write asked inside it
// may land past it, after the retry's. It is named by what its request asked,
// as the retry's is (# A keyed write is named by what it asked), so the state
// log answers it with the retry's version and nothing lands twice. A run under
// no key has no retry to exclude: the record's state claims its upload.
//
// An upload's window is a lease the store ends too (coord.ClassUploadWindow),
// opened by its intent for the window's term and never renewed: each asking
// owns its own, so an identical intent asking while it is open is refused it
// and keeps its end. A transfer, a finalize's claim, an asset's add and the
// early release each ask the store whether it is open, and a client and a put
// are given what the store says it has left. The record's Expires, the
// intent's clock, only says when the ledger next asks. A store that does not
// answer refuses the step as unknown, never as held, expired or free.
//
// A build reads only records of its own format (recordVersion), so in a
// rolling upgrade that changes it an upload begun on one build is answered
// unavailable on the other (OtherBuildRecord) rather than finished by two runs
// at once.
//
// # Who writes a claimed record
//
// A claim names its operation (record.FinalizeKey) and the one run holding it
// (record.Claim), so two attempts of one operation are told apart. A run claims
// a record fresh (an open upload, or a stage nobody made) or takes the claim up
// from an earlier attempt of its operation, once that attempt's lease is gone.
// Each claim records the tenure of the lease it was made under
// (coord.Lease.Epoch, which only grows), and a run claims only under a later
// tenure than the record's, while it can still count on its lease: a run that
// stalled past its lease never takes the record from its successor. A stage
// nobody made counts as tenure 0, so a run past its lease never creates one,
// and two attempts that both found it missing are ordered the same way: the one
// whose creation lost takes it up from the other. A run under no key holds no
// tenure and claims under the record's, so a give-back's epoch stays the floor.
// Every write the run makes to the record after that (the files it stores, its
// close, the undo of a refusal and the close a landed read answers) asks,
// inside the record's compare-and-set, whether the record is still finalizing
// for this run (an undo of an outcome nobody established writes nothing at
// all). The lease alone cannot answer it: it says who may start writing, and a
// run whose lease lapsed may still be past its last check. A run whose claim
// was taken writes nothing, and answers as an outcome it cannot establish
// (ErrFinalizeLapsed): its version, if it lands, is the retry's answer, and
// what it stored stays held for that retry's version to name. Two rounds go
// unasked, accounting after the run's own guarded one: the undo's lowering of
// Kept by the bytes it just deleted, which only frees what that round dropped,
// and the close's marking of the files it deleted, on a record its close
// settled, which no claim writes again.
//
// A run gives the record back after a refusal only where no other attempt of
// its operation can still land on it: it claimed the record fresh, or the
// refusal binds every attempt (the log refused the operation, or a version not
// the operation's moved the head past its base). A run that took the claim up
// and met any other refusal undoes what it staged itself and keeps the claim,
// since the earlier attempt, of unknown outcome, may still land; a later retry
// of the operation takes it up again. So a refusal never reopens an upload
// another attempt's version may yet name. A stage a refusal closed is taken
// up by the operation's next retry like one left finalizing.
//
// # A refused publish leaves nothing behind
//
// An object is deleted only by the attempt that owns it, and only where no
// write of unknown outcome was offered it. An attempt owns the generated
// objects it stored itself and, once its version lands, the files its upload
// streamed through the engine. The record counts, on each stored file, the
// writes of unknown outcome it was offered to, since a version or asset one
// landed may name it: a retry taking up a claim counts the run before it, and
// an asset add, having no claim, counts itself before its write and takes its
// own count back once a refusal shows nothing landed. Whatever a run does
// not own stays reserved until its hold lapses, deleted by nothing here; only
// the collector judges it, and it deletes only what no version names. The
// record answers this rather than the domain, which tells whether an operation
// landed only to the write that makes it, and an attempt that ended
// unanswered, or a node that died, made none since.
//
// So a refused publish deletes the generated objects it owns and releases
// their hold, and, where it claimed the record fresh (# Who writes a claimed
// record), drops any other generated file from the record while keeping its
// bytes reserved there (record.Kept) and opens the caller's upload again, its
// own bytes held for another try until its window closes. A publish that
// lands deletes what it owns and the version does not name. An upload
// abandoned in its window is released early once the window closes, its
// streamed bytes deleted, unless it holds bytes a write of unknown outcome may
// name; a direct upload never is. An outcome nobody could establish leaves
// everything as it is: a retry under the same operation key continues the
// same reservation and reuses the objects its first attempt stored.
//
// # A keyed write is named by what it asked
//
// A keyed create, publish or brand adoption hands the domain the digest of
// its request (asked), and the domain names the write's operation by it, never
// by the input the run composed: a retry composes again around objects it
// stores afresh and against rows the first attempt moved (a file now carried,
// a head a forced publish lands over), so named by its input it was another
// operation, a second artifact, version or adoption. Named by what it asked,
// the state log answers it with what the first landed.
//
// The run's own records are named the same way ([operationOf]): its stage,
// the claim it holds on an upload (record.FinalizeKey) and its charge against
// the turn, by the key and the digest. A retry of the request takes up its
// own reservation and claim, charged nothing again; another request under the
// key is another operation down to its records, charged as one, never
// answered with the first's outcome. A keyed intent is answered from the
// record it wrote before anything is planned, past its transfer window too
// once a publish claimed it, so a retry's files are the ones the first
// planned to upload, never carried because the first's publish landed them:
// the request its caller builds from the intent is the one it sent first.
//
// A KEY NAMES ONE PUBLISH. An intent under it over the same files is answered
// with the first's upload, so another publish naming that upload is refused
// it ([ErrKeyReused], 409 upload_consumed with reason key_reused), told to go
// under a new key.
//
// The digest is sent only under a key, so an unkeyed write carries no
// argument a data node of the older build of a rolling upgrade refuses. A
// keyed write that reaches only such nodes, which refuse it unread, is 503
// unavailable (the fleet's builds differ) and succeeds sent again once the
// upgrade reaches them. One an ingress of the older build sends, without the
// digest, a data node of this build refuses as the state log's
// unavailability (artifactsdomain.ErrUnasked), 503 at that ingress, and it
// succeeds sent again once every node taking requests runs this build. The
// two builds name one keyed write differently, so a write begun on one and
// retried on the other is another operation: it can land a second artifact,
// version or adoption, and one naming an upload the first attempt claimed is
// refused upload_consumed while the upload's record lives. Its caller reads
// what landed before sending it again.
//
// # A retry whose first attempt landed
//
// A publish not forced is refused as moved before it composes when the head
// is past its base, and a keyed one's own first attempt may be what moved it:
// landed, its answer lost before its run closed its record. So every keyed
// publish not forced whose head is past its base first asks whether its
// operation landed ([artifactsdomain.PublishOpID], estate's artifacts.landed)
// at the log's end: one barrier on the conflict path, which is the rare one.
// No claim proves a first attempt: a refusal reopens an upload, and an upload
// whose record aged out is made again open under the same id.
//
// Landed, it is answered with that version, writing nothing, its file counts
// read from the version's manifest and no warnings, and its record is closed
// with that answer, so every later retry is answered the same (a run whose
// claim another retry took closes nothing, and answers the version all the
// same: it is the operation's). A version
// retention retired since is answered with its number and version id, no
// manifest and no counts. An operation the log refused is answered with that
// refusal, as its first attempt would have been. Not landed, the 412 is true
// and stays true: heads only move forward, the read saw every record appended
// before it, and an attempt of the operation appended later is decided at the
// log's end, where the head is past the base, and refused as moved (the
// applier's head_moved). A read that fails (no reachable data node serves it,
// or its barrier is refused) answers 503, never "not landed", as a keyed
// write already is in a fleet whose data nodes predate it. A run that took
// its upload open wrote nothing on it and gives it back, as every run does on
// the log's refusal or on a 412 the read confirmed, so a rebase under a new
// key can claim it; one that re-took its operation's claim and whose read
// failed keeps it, an earlier attempt's outcome unknown.
//
// A full object store is a refusal like any other ([StoreFull], reason
// store_full, 507 on the surfaces that map it), never a failure held for a
// retry: the same publish meets the same full bucket until an operator makes
// room. It still counts as a bad publish_success event, because the refusal is
// the deployment's rather than the client's, so a full bucket burns the
// objective.
//
// Bytes are reserved before they move, and a carried object is named again
// only by a record that finds it named: ADR-0036, whose authority this package
// is.
package artifactupload
