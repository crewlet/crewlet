// Package executorkeep is what keeping an executor's work is said in, apart
// from the log that records it (ADR-0073): how a turn ENDED ([Ending]), the
// bounds a kept SESSION is held to ([SessionMaxBytes], [SealedMaxBytes],
// [SessionKeptMaxBytes], [ArchiveMaxBytes]), the bounds of what a box names
// of its session — the harness, its release, its session id and the paths it
// was worked in ([HarnessMaxBytes], [HarnessVersionMaxBytes],
// [SessionIDMaxBytes], [PathMaxBytes]) — and of the turn it was taken in
// ([TurnIDMaxBytes]), the shapes it is sealed and uploaded as ([SealedSpool],
// [SealedObject], [MediaSpool], [MediaObject]), and the frames that keep its
// media apart ([FrameText], [FrameMedia]); a session's newest summary,
// kept apart, as an end names it ([Summary], [SummaryMaxBytes]); and a seat's
// harness files, their bounds and the one merge they are kept by ([Merge]).
//
// # Why it is not internal/executordomain's
//
// The executor log's domain (internal/executordomain) is the authority on its
// records: it validates them, publishes them and applies them, and so links the
// state log's whole graph. Its WRITER is the sandbox (internal/sandbox), which
// takes a session out of a box and decides how a lost or stopped run's turn
// ended — and the sandbox links no state log (its dependency gate), because
// everything that drives a box would then carry the log's graph and decide
// nothing more. The vocabulary the two must agree on byte for byte — the
// ending a run's record owes until the log takes it, the bound a take stops
// at, the sealed spool the engine's store hands back — is therefore here, in a
// leaf that links no state log, no configuration and nothing of Gitlet, and BOTH
// import it: one declaration, never a copy per side, because a bound written
// twice is one the two sides disagree about, and the side that lost would be a
// record the log refuses `record_too_large` after the turn already ended.
//
// What the sandbox asks of the log itself — a capture's record, an end's, and
// how each was answered — is said in the sandbox's own words
// (sandbox.SessionWrites), and the engine translates them to the log's.
//
// # The views a launch continues a session by
//
// [TurnRow] (a kept turn's row) and [ConversationHead] (the head a turn's
// first launch freezes) live here for the same reason: the sandbox restores
// from them and links no state log. Each has ONE maker, executordomain's
// Session.Kept and Head.Kept, which the engine's restore and the read surface
// both call, so the fields a relaunch decides on are copied in one place and a
// reader is told what the launch would decide. [Excerpt] redacts before it cuts
// (a credential cut in half leaves a head no later redaction recognises), so
// every reader sees the same words. The log refuses a row past
// [HarnessVersionMaxBytes] or [SessionIDMaxBytes], and the sandbox holds a
// launch's record to them (sandbox.ValidRelease, sandbox.ValidSessionID).
//
// # A session not continued
//
// [Loss] is the one vocabulary for why a run did not continue the newest
// session its turn or conversation left, and [NotContinued] the whole verdict:
// the loss, what the run did instead, the turns either side and the engine's
// detail. HERE, NOT IN EITHER SIDE, because the sandbox stamps a capture's
// refusal with its loss, keeps a session a job spent with how ([SpentSession])
// and decides a launch's verdict, the executor log keeps all three on a turn's
// end ([Unkept.Loss], [Ending.SpentSessions], [Ending.NotContinued]) and a
// retired session's loss on every row it is retired from, and the engine's
// meter, its probe and every surface say them; a word spelled twice
// is one the screens and the objective disagree about. [Loss.Fault] splits
// what burns the session_carry objective (internal/objectives) from the
// losses the engine chose, and [NotContinued.Sentence] is the one wording,
// which the dashboard copies under a gate (internal/api/queries).
//
// A NEWER BUILD'S LOSS IS A VALUE: held to its bound alike by the log's writer
// and its reader ([Loss.Within]), said as unnamed, counted a fault. A rolling
// upgrade mixes builds, and this one relays a loss a newer node stamped on a
// run's row, so refusing what it does not name would lose that turn's end. Only
// where this build originates a loss is it held to [Losses], by
// internal/sandbox's gate that every loss it says is a constant named here.
//
// # An end is never lost for its detail
//
// A turn's end is what frees its conversation for the next turn, so one part of
// it a record cannot hold costs that part alone ([Ending.Held]), said on a log
// line, never the end. The run's row, the log's writer ([Ending.Fitted]) and its
// applier hold it to one table. A bound the applier reads IS PART OF THE RECORD:
// two nodes that hold different ones write different rows from one record, so
// moving one, or what a word's form is, takes a record version of its own, as a
// new field does. An outcome of a newer build is therefore kept as written and
// read as lost ([ReadOutcome]).
//
// # A session no run starts in
//
// A harness's refusal in words nobody knows is counted per session, on the turn's
// end ([Unstarted]), the one record a restart and another node both read. Two
// ends say no count, and both are right to. The turn the retention duty ends as
// lost was read by nobody, so the next turn starts from none, which costs one
// more failed turn and never a session. And a full disk counts, though no fault
// of the session: the fresh run fails on it the same way, which clears the count.
//
// # A seat's harness files
//
// A harness keeps what a seat learns in its own files — Claude Code's memory
// directory and index, skills, instruction files ([FileKind]) — and a box is
// gone when its run is. So the files a turn changed are kept on the executor
// log (internal/executordomain), the whole fleet's, identically, and the next
// launch on any node restores them: rows per (seat, harness, path), each
// file's content on its row up to the record's room and one sealed object
// past it, which the object store's collector keeps (ADR-0026).
//
// ONE MERGE, [Merge], by entry where the file's [Format] has entries (an
// index's lines) and whole otherwise ([WholeFile]): the turn's diff from what
// its box was given to what it left is applied onto what is kept NOW. An
// entry the turn added or changed is written, one it removed goes, one it did
// not touch stays as kept — so a person's delete during the turn sticks unless
// the turn rewrote that entry, and two runs of one seat each land their own
// change onto the other's. A copy its format cannot key ([ErrUnsplit]) merges
// whole rather than lose an entry. A file's executable bit merges by the same
// rule ([MergeExecutable]), so a skill's script still runs where it is
// restored; no other part of a mode is kept. An index loses every entry naming a file
// the change removed or left out ([Index]'s Refers, [Unlink]), so no line
// names a file the seat does not keep.
//
// A TEXT IS KEPT NAMING ITS BOX'S HOME [BoxHome], never by the path, which a direct
// box's has for itself: a take and a save write it so ([WithoutHome]), and whatever
// gives a box a kept text names that box's there ([WithHome]). Why: ADR-0211.
//
// CLAUDE CODE'S INDEX IS LAID FOR ITS RUN AND STORED IN ITS OWN ORDER: the
// harness loads the index's first lines alone, so a launch orders them by the
// project each note's header names ([OrderClaudeIndex], [NoteProjects]) and
// puts what `MEMORY.md` has no room for in a second file ([CutClaudeIndex]). A
// take makes one index of the two ([JoinClaudeIndex]), a file of it that is gone
// or empty saying nothing of its lines ([KeepClaudeIndex]); the merge goes by the
// file a line names, so no run's order reaches the store.
//
// ONE SUBJECT PER (SEAT, HARNESS), NOT PER FILE: a turn's diff spans files,
// the index rule edits a second file in the same change, and the set's bounds
// count every file, so all are decided from one snapshot; a seat runs at most
// a few runs at once, so serializing its harness writes costs nothing. The
// WRITER decides — merge, index rule, bounds, which contents go to objects —
// because it reads stored contents out of objects, which an applier, a pure
// function of the log, may not; its decide holds the snapshot to every file's
// version and the seat's removal and plans again where either moved. The scope
// is the seat, the term every build reads, so an older build defers one seat.
//
// PAST A BOUND AN APPLY KEEPS WHAT FITS AND NAMES THE REST ([LeftOuts]): a
// file past [HarnessFileMaxBytes], not text (a reader hands it to a model), at
// no valid path, or, in path order, past the set's bytes, files or entries
// ([HarnessSetMaxBytes] and its siblings, each with its reason); the newest
// apply's naming is kept beside the set.
//
// A FILE KEPT WHOLE IS HELD TO THE COPY ITS LAUNCH RESTORED ([ChangedMeanwhile]):
// changed or deleted by another since, what was applied first stands and the
// turn's change is named [LeftChangedMeanwhile], where a merge by entry holds
// both. The turn applied first is over, so its loss would be named on no run.
// A LATE capture's entries are held so too, each on its own, to what was done
// since its filing ([MergeStanding]).
//
// FILES OF A TURN THAT HANG TOGETHER ARE JUDGED TOGETHER, so nothing goes with
// the part left out (ADR-0211): where a file the turn changed was not kept,
// what it removed stands as stored ([LeftOutReason.HoldsRemovals]), for the
// text may be in that file alone, unless it is one its harness's row declares
// state ([LeftStateFile]) or its harness writes again from the store it is kept
// with ([LeftRebuilt]); an index's line stands with the file it names
// ([MergeStanding]); and a skill met by another change stands whole.
//
// A STORE IS A BINARY FILE KEPT WHOLE ([FileChange.Binary]): a harness's own
// SQLite database, which the take rebuilds clean of every scrubbed value before
// it leaves the box, then seals once into its object. It is kept or not on
// digests alone, never read nor handed to a model, and its row carries no
// bytes. A set's stores are bounded together, apart from its text
// ([HarnessStoresMaxBytes], for the collector's grace), and none is evicted.
// One the rebuild refuses is named [LeftStoreRefused]; one a restore could not
// write as stored is [LeftNotRestored], and its stored copy stands.
//
// Each entry names the turn that wrote
// it ("" for a person's edit) and each turn what it read ([TurnProvenance]),
// so a reader tells a memory written from an outsider's words apart. Nothing
// ages the files out: a person deletes them, or they go with the seat.
//
// THE HARNESS READS THEM UNFENCED, as it loaded them, so the memory is an
// exception to ADR-0040 that this provenance, the executor prompt's rule and
// a person's delete stand in for (ADR-0211).
//
// # Qwen Code's memory metadata
//
// [QwenMemoryMeta]'s files say when each dream and extraction last ran, which
// gates the next, and a seat runs two boxes at once, so the turn and the kept
// copy both rewriting one file is the rule, and the turn's write winning whole
// would put back an older lastDreamAt and let a dream run early. Each member
// is decided against the turn's base ([Resolver]). One only one side changed
// is that side's. Where both changed, a group Qwen writes together goes as a
// unit to the side whose own time is later: the dream's by lastDreamAt, the
// extraction's by lastExtractionAt, 0.30.9's capacity dream by
// lastCapacityDream.completedAt, else its pending batch's startedAt, else (a
// fingerprint alone, which its dream writes) that side's lastDreamAt, its
// upper bound and not its time: a later dream may move lastDreamAt and leave
// the fingerprint, which nothing in the file tells, so a stale one may stand
// over a capacity dream completed between the two, at the cost of at most one
// capacity dream run again, never a note. updatedAt is the later of the two,
// and so is any other member: the side whose updatedAt is later, the turn's on
// a tie, as for a group whose times tie. The user file's dirtyMutations counts
// the notes no dream has reviewed: each note adds one, and a dream takes off
// what it reviewed (0.28.4: all there were as it started; 0.30.9: at most its
// batch's topics). So the merged count is both sides' less the base's, one
// side's dream or none, the base keeping that member whole beside its digest
// ([BaseValuer]): both hold the base's notes, or one does and the other's
// dream reviewed them. A base that kept no text of it, an older build having
// launched the box, counts as 0, so the merged count is over by the base's
// once, the safe way. The two counts add as they stand where both dreamt since
// the base (lastDreamAt moved), each having taken those notes off, and where a
// side's file was started afresh (a createdAt not the base's: Qwen makes a
// missing or broken file anew, counting from 0) and never held them. That sum
// may be over, which only a dream sooner than due costs: by the base's notes
// not reviewed by both dreams (of a base of 10, two dreams of 8, 6 of them the
// same, leave 2 and 2, a sum of 4 where no note is unreviewed), or by those a
// fresh file's dream reviewed. It loses no note either side counts. It never
// goes below 0, which Qwen reads as a broken file. The user file's status and
// pendingReason follow updatedAt: Qwen derives them from the count again at
// the next note written (read: 0.28.4's recordUserAutoMemoryMutation). A copy
// not in Qwen's layout merges whole ([ErrUnsplit]): where both sides changed
// it, what was applied first stands ([ChangedMeanwhile]).
//
// # A harness searches the seat's other sessions
//
// A harness that searches its own store (Hermes Agent's `session_search`, Qwen
// Code's dream) finds there whatever the box holds. So a launch puts there, beside the
// session the run continues, the heads of the seat's other conversations of
// that harness, newest end first, within [SearchedMaxSessions] and
// [SearchedPlainMaxBytes], each read twice as a continued session is. They are
// the seat's own sessions whoever each turn worked for, the ones the seat's
// list_sessions and read_session read (ADR-0073's amendment): the seat's
// prompt tells it it judges what of one person's material it passes to
// another. One that holds emails is among them only where the run's turn may
// see them ([EmailSight]), as for the two tools, and the run's row then holds
// them before its harness starts. A company that keeps no session hands none. A
// searched session is read, never resumed, so it binds to no entry.
//
// QWEN CODE'S DREAM is handed only what no dream of the seat's was yet, none
// that holds emails, since what it writes down every later turn reads, and
// nothing where it cannot start; its files leave the box with the run
// (internal/sandbox/executor's qwendream.go). What follows on a store is
// Hermes's.
//
// EACH IS BEST EFFORT: one past a bound, the launch's wait on their reads, or
// what the box can take in is left out and named with why ([SearchedWhy]), on
// the launch's record ([SessionsSearched]) or, for the box's own skips, on
// its collection's; the run starts without it. The box takes them in under the
// pinned release's schema alone and only their own rows, keeps them in its
// store between runs, and reconciles them in place at the next launch: one
// handed again unchanged is kept unread, one no longer handed or changed is
// deleted, and only the rest are taken in; an earlier run's own session is
// deleted with every row naming it, and a session carried in from another box
// is restored into the same store, so a run in a box that ran before pays
// only for what changed, whichever conversation it continues. A delete leaves
// no byte of what it deleted in the store's file. Its pack dumps the run's
// lineage alone.
//
// EITHER HARNESS READS THEM UNFENCED, as its search hands them, where
// read_session fences every word: an exception to ADR-0040 that ADR-0073's
// amendment decides, naming what stands in for the fence.
//
// # A session store's rebuild: its data
//
// A harness's SQLite store is rebuilt in a process of its own
// (internal/sandbox/executor's storerebuildchild.go), held by RLIMIT_DATA to
// [StoreRebuildDataBytes] of data: the private writable memory the kernel
// counts as VmData, checked on every mmap, brk, mremap and mprotect that makes
// memory writable (Linux 4.7 on). Every private page a process can make
// resident is in such a mapping but its main thread's stack, which the kernel
// counts apart (VmStk) and RLIMIT_STACK holds to [StoreRebuildStackBytes], a
// limit the child is started under; so its resident anonymous memory is within
// the limit and that stack, bounds the kernel enforces, and its room reserves
// both ([StoreRebuildMemoryBytes]). What it reserves
// without writing (Go's page summary and scavenge index, about 1.1 GiB of
// PROT_NONE; the C allocator's arenas, 64 MiB each) is not counted until it is
// made writable, and then is. Its file-backed pages are not data: the binary's
// and the driver's text, at most 147 MiB resident in every case below, the
// page cache of the engine's own binary, reclaimable. It maps nothing shared
// (RssShmem 0 throughout; no shared mapping in its smaps), so nothing it holds
// escapes the limit that way. Measured by bisection to 8 MiB on a release
// build of the engine's binary, run as the engine runs it (GOMAXPROCS 2), the
// limit absolute, the 239 and 250 MiB stores each one row:
//
//	store                          fails at    rebuilt at   its limit
//	96 KiB, a few rows             156 MiB     160 MiB      225 MiB
//	1 MiB, one row                 171 MiB     175 MiB      235 MiB
//	16 MiB, one row                311 MiB     318 MiB      401 MiB
//	64 MiB, one row                792 MiB     799 MiB      934 MiB
//	239 MiB, text, 512-byte pages  2,572 MiB   2,578 MiB    2,863 MiB
//	239 MiB, blob, 512-byte pages  2,578 MiB   2,583 MiB    2,863 MiB
//	250 MiB, text, 4096-byte pages 2,697 MiB   2,703 MiB    2,977 MiB
//	243 MiB of 4 KiB rows          440 MiB     446 MiB      2,898 MiB
//
// Past what it holds when it sets its limit (122 to 130 MiB, within
// [StoreRebuildBaseBytes]), a large row takes about 10.3 MiB of data for each
// of its own (the driver's insert, the row as read, scrubbed and written), so
// eleven and one Go heap arena keep 10 to 17% over the least for a row of
// 64 MiB or more: margin for what one machine's bisection cannot show, a
// later driver's or runtime's allocations. A child past its limit ends on its
// own allocation's failure (the driver's, the C allocator's or Go's) and its
// store is refused. A race build holds the detector's shadow as data too
// (437 MiB at its limit), so it is held to what it holds then, twice the
// rest and one heap arena's shadow; a release is never race-built. A row is never larger than its store.
// The node's rebuilds share one store at the bound's, its data and its main
// stack ([StoreRoomMemoryBytes], 3,048 MiB), the line internal/nodebudget
// keeps.
package executorkeep
