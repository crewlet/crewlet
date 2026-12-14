// Package browserapi is a person's REST surface onto a seat's browser: the
// frames stream, `GET /executors/{turn_id}/browser/frames?launch_id=`, which
// shows one job's browser, as its box reports it, to a person who leads the
// seat or administers the company; and its control, `PUT` and `DELETE
// /executors/{turn_id}/browser/control`, which puts it in their hands,
// `POST …/control/hand-back`, which hands it back to the agent, and `POST
// …/browser/input`, which plays their input in it while they hold it.
//
// # A REST read, not the socket
//
// The screen is binary (a JPEG a frame) and is read by one panel for as long
// as it is open, so it is one held response per person and job rather than a
// room of the live socket, whose frames are JSON pushed to every subscriber.
// It is a read under ADR-0024: it changes nothing in the company.
//
// # Who may open one
//
// The route is mounted on `executors.browser.watch`, the caller admitted on
// their own record: the router refuses an agent seat and the assistant before
// the handler runs, and the handler decides the verb on the run's seat, from
// the run's record, the decision `executor_browser` is answered by
// (queries.Sources.MayWatchBrowser). A STREAM IS OPENED ONLY BY A REQUEST THAT
// NAMES ITS READER, as the dashboard's do: one carrying the session cookie and
// naming no reader is refused `403 csrf_origin` first, before anything is
// read, decided or recorded (auth.CSRF.RefuseUnnamedReader). A bearer names
// none and is not asked to.
//
// The record the decision read is the one the watch is judged by: a run its
// record says is not running, or whose job has no browser to show, is refused
// before any stream, `409 not_running` with the record's status
// (screen.StatusEnded once the run's ending is decided) or `409 no_browser`
// with the browser's account and the floor. A launch still starting, a running
// one and a box its record keeps (screen.OutcomeBoxPaused: a run its
// collection claimed, or one parked on a question) start the stream, unless
// the run's ending is decided.
//
// # One watch, two records
//
// Every stream is one watch session, audited as `executor_browser_watched`:
// a start record published BEFORE THE SEAT'S HOLDER IS ASKED, so before
// anything is captured or shown for the watch, and an end record naming how it
// ended and how long it lasted. The watch is judged with nothing recorded
// (screen.Followers.Admit, the 409s), its start recorded, and only then
// started (screen.Followers.Watch), which takes only what Admit made, so the
// type holds that order. A start that cannot be published refuses the stream
// `503 unavailable` with nothing started, so nobody watches unrecorded;
// followers closed as the node drains end the recorded watch `draining` and
// refuse the stream 503; an end that cannot be published is logged, the watch
// having happened. The run is `run_turn_id`, never `turn_id`, which would make
// a watch a row of the turn.
//
// # Held to its credential
//
// A stream is held as a socket is (stream.Service.Hold): its credential is
// decided again on what ends a socket's, and the verb again on the run's seat
// after each decision that keeps it, never on a timer. A refusal ends the
// stream `refused`, and a move this node cannot decide ends it `failed`. AN
// END IS DECIDED BEFORE EVERY RECORD, the drain's included, so however fast
// the page changes, the record in flight is the last one written after it.
//
// # Served inert
//
// The bytes are somebody's (a page can show anything), on the session's
// origin, so they are served as a repository's are (ADR-0153): under a fixed
// type no browser renders ([StreamType]), with pagepolicy.Download's headers,
// never cached and never buffered by a proxy.
//
// # The records
//
// Each record is a four-byte big-endian head length, the head (JSON, written
// by plainjson, so a title or an address keeps its `<` and `&`, at most
// [MaxStreamHeadBytes]), and the head's `bytes` of payload. `hello` opens the
// stream; `frame` carries a JPEG and its metadata, nested under `frame`; `view`
// the browser's state as the watcher is shown it, nested under `view`, the
// newest view always before the newest frame; `keepalive` after [Keepalive] of
// quiet; `end` closes it, with its reason ([StreamEnds]) and, where a request
// before the stream would have been refused for the same cause, that refusal
// and its status, so a refusal during the stream reads as one before it. A
// reader that left, or one cut for its pace (internal/api/paced), is told
// nothing more. The dashboard's reader is held to these records by a golden
// this codec writes (testdata/stream.json, `make browser-stream`).
//
// # Taking a seat's browser
//
// A `PUT` of `{launch_id, take}`, the take a UUID the caller mints per
// gesture, takes the job's browser; with the tenure's `epoch` it renews it,
// every coord.BrowserControlRenewEvery; a `DELETE` naming `launch_id`, `epoch`
// and `take` lets it go. Both are mounted on `executors.browser.control`, whose
// row asks a person (authz.PresencePerson): the router refuses a machine
// token, a credential acting as itself, an agent seat and the assistant, and
// the `PUT`'s handler anybody but a person signed in through their own
// dashboard session (iam.SignedInPerson), `403 forbidden` naming why, since
// no permission lifts it. The `DELETE` asks no more than the route: letting go
// takes no authority, and it ends only a tenure the caller owns, which only a
// take made.
//
// DECIDED AGAIN AT EVERY TAKE AND RENEWAL, ON THE RUN'S SEALED ANCHOR: a take
// first on the run as named (authz.UnresolvedOwner), refusing a caller who
// leads nobody before the record is read, where a renewal, which holds only
// the caller's own live tenure, starts at the seat; then on the seat the
// record's sealed anchor names (Controls.RunSeat, a steer's anchor), never its
// plain handle, which a write in the clear could move. An anchor nobody vouches
// for decides nothing, 503 with no Retry-After, since no wait opens it. The
// anchor is kept by turn ([seatCacheTurns]), since it never changes, so a
// renewal reads no record; the decision never is, and a renewal refused ends
// the tenure `revoked`. A renewal that must read the record and finds it gone
// is `409 not_running`, its tenure left to end with the job.
//
// A take reads the holder's view and takes only a `ready` browser whose box
// plays a hold: a holder serving no control, or a box that plays no hold, is
// `409 control_unavailable` naming which, since waiting changes neither; a box
// whose helper has not checked in (none yet, or its relay's own alone), or a
// holder that did not answer, `503`; any other outcome is refused as a watch
// is. The same take again keeps its tenure, 202 at the same epoch, so a
// retried take is one; any other take of a held browser is `409
// browser_held`. A renewal holds only the caller's own live tenure of the
// path's run, `409 control_not_held` naming how it ended otherwise, so a
// renewal through another run's path renews nothing.
//
// A TAKE IS ONE GESTURE, ANSWERED FOR ONE HOLD: once the hold marked answered
// for it has ended, however it ended, the take asked again (a request its
// client gave up on that a proxy still delivers or sends again) is `409
// control_not_held` naming how, as a renewal of that hold is, whoever holds the
// browser by then, the end recorded where a gesture of theirs made it, and
// nothing stored or told; its admission and the browser's state answer first,
// so after `revoked` a person the verb still refuses is 403, and after
// `job_ended` it is mostly `409 not_running` or `no_browser`. Taking afresh
// would hold the agent off for a hold nobody holds. The mark spends the take,
// not a 202 arriving: an ask marks its hold just before its 202, and no store
// can tell a 202 delivered from one lost, or from an ask that failed once its
// mark landed. The store decides it (coord.ControlEnded), on the record its
// claim would write over, so an ask racing that hold's end is kept or over,
// never taken afresh; and it holds while the record carries the spent take
// (coord.MaxBrowserControlSpent later marked holds, which no failed ask's
// withdrawn hold counts toward, and the store's retention), past which the take
// asked again is answered as a new one. A hold no ask marked is no answer to
// its take, which asked again is answered afresh.
//
// A TAKE IS ANSWERED 202 ONLY ONCE THE STORE HOLDS IT ANSWERED: recorded, then
// marked (coord.BrowserControls' AnswerBrowserControl), a mark every later
// write of the tenure keeps. The same take asked again keeps its tenure, so an
// ask that fails once the store may hold it (its store answer lost, its record
// refused, its mark unanswered) cannot tell its tenure from one another ask, on
// any node, marked; only the mark can. The ask withdraws it, which the store
// refuses for a marked tenure, the mark and the withdrawal each one
// compare-and-set, and answers as it then finds it: the same 202 wherever it is
// held and marked, by another ask's mark or by its own whose answer was lost,
// `409 control_not_held` where that hold has ended since, else 503. A tenure no
// ask marked is so let go at once, or lapses unrenewed where the store does not
// answer. An ask whose tenure ended before its mark finds it so and records its
// end: `409 control_not_held` where another ask of the take marked it, else 503
// naming [retakeRetry], let go by another ask of the take or ended otherwise,
// and asked again, the take is answered afresh.
//
// OFFERED EXACTLY WHERE A TAKE WOULD BE ADMITTED AND FIND A BROWSER IT CAN
// HOLD: `may_control`, on the browser's state and on a stream of it, says so
// of a take by the reader, so it is offered nowhere the take's admission or
// the holder's view would refuse it, a park's `box_paused` among them. Who
// holds the browser now is the store's to answer (`409 browser_held`), and
// whether a node draining for a shutdown takes it the node's ("The drain").
// This surface decides the admission, a take's own
// (iam.SignedInPerson, then [Service.admit]: the verb as named, then on the
// sealed anchor's seat), on the record the read's decision read, never a copy
// that could drift, and hands it to screen with the question
// ([Service.Offering], wrapping the question's reader) or the stream
// (screen.WatchSpec.TakeAdmitted); screen tells the offer beside `ready` with
// a control told (screen.Status.Takable, the test a take puts its view to),
// through the one teller the read and a stream share. A stream's admission is
// decided at its start and again wherever its hold keeps it
// (stream.HoldOptions.Kept): a published company moves it, while a move of
// the reader's sign-in that would (their login, seat or permissions) ends the
// stream instead. Turning false ends nothing: its reader may still watch. An
// anchor that does not open answers false in silence; only a gesture it
// refuses reports why.
//
// EVERY TENURE IS AUDITED, `executor_browser_controlled`, each record under
// an id and an instant its tenure fixes, so a gesture asked again after its
// answer was lost records what the first did, once: `taken` before the mark
// and the 202; for a take let go as above, the box having perhaps begun to
// hold the agent off, which the hold's trace and the run's record keep,
// `taken`, published again where its own publish failed, since that may have
// landed with its answer lost, and then, where `taken` is published, how it
// ended at their hand; `released` and `revoked` wherever the store holds the
// caller's tenure so ended, a `DELETE` answering 204 whatever it found, or 503
// where the store did not answer. What the person did in the browser is the
// hold's trace and the run's record's (internal/browser/control).
//
// # Handing it back
//
// A `POST …/control/hand-back` of `{launch_id, take, epoch, result, note}`
// ends the caller's tenure saying whether they did what they took the browser
// for (browser.HandBackResult), with a note to the agent of at most
// browser.MaxNoteChars characters once every control character but the line
// feed is stripped, as it then is. Declared destroying, it is held as a
// renewal is ([Service.ownTenure]): the caller's own live tenure of the path's
// run, the verb decided again on the run's sealed seat, a refusal ending it
// `revoked`. THE NODE HOLDING THE SEAT ENDS IT, asked on a signed channel
// ([Inputs], control.Inputs), so the note reaches the agent only where the
// job's own compare-and-set ended the tenure: 200 `delivered`. Where nobody
// holding the seat is heard carrying it out (none answered, as an older
// build's holder does not, none holds it, it moved again, it holds no open
// job, or its store did not answer its write, which keeps nothing), this node
// ends the tenure `handed_back` itself and the note is `undelivered`, or
// `unknown` where that write finds it handed back already, an answer perhaps
// lost; a write of its own the store does not answer is read back, and is 503
// only where the tenure is not found ended. A hand-back with no note is
// `none` on every 200 ([NoteDeliveries]). A holder that cannot carry it out
// yet, or whose build cannot read the request, is 503 at the holder's pace,
// ending nothing. FROM THE ASK ON, A HAND-BACK IS SEEN THROUGH APART FROM ITS
// REQUEST, so a caller leaving changes nothing it does: once the holder
// answers, or this node's own end does, this node records `handed_back`
// where the store holds the caller's tenure so ended, saying what they said
// they did and whether they left a note, never the note: its words are the
// hold's trace's alone.
//
// # A read after a gesture
//
// A node's reads of a launch share one ask of its holder for ten seconds
// (screen.Reader), a take's own read of the holder's view among them, so a read
// just after a take or a release would show the browser as it was before. So a
// gesture that stored a change, a take the store answered taken or an end it
// answered ended (a release, a renewal's, a hand-back's or a batch's
// revocation, a take let go, a hand-back), tells the node's views last before
// it is answered, after every record it publishes (Views.Forget): the node's
// next read of the launch asks afresh, and an ask out from before answers only
// the reads that joined it. Told any sooner, a read made meanwhile, another
// person's or another tab's, could ask before the holder's hub heard of the
// write and answer the reads after the gesture with the control from before.
// The hub hears of it once its watch of the store hears the write and its read
// of the lease lands (internal/browser/control), within milliseconds while both
// work; a take's 202, a release's 204, a hand-back's 200 and a revocation's
// refusal come only after the gesture's record, and the person's next read a
// round trip after its answer, so it shows the change. Where the hub has not
// read the lease when a read's ask reaches it, its watch begun again, its read
// failing or slower than the gesture, that read is answered the control from
// before, shared for ten seconds, the stream showing the change once the hub
// reads it. Everything else keeps the sharing: a change a gesture on another
// node stored, one the holder made on its own (`idle`, `job_ended`) or one
// whose answer was lost, a take's among them whatever it is answered, and the
// box's hold, reach a read within ten seconds and a stream at once. A read
// names no change it must show: the holder answers from memory, never waiting
// on the store, and a free browser names no epoch to judge one by. A change
// costs the holder at most one ask more, as it costs the store a write.
//
// A hand-back stores its end through the seat's holder, whose compare-and-set
// answered true (`delivered`, or `none` with no note), or, nobody heard
// carrying it out, through this node's own end answered ended (`undelivered`,
// or `none`): either tells the views after its `handed_back` record, whether or
// not its caller still waits for the answer, so the person's next read shows
// the browser free, offered to them again (`may_control`) wherever their take
// would be admitted. One that finds the tenure handed back already (`unknown`,
// or `none` with no note: the holder's answer, or that of this node's own end,
// lost), ended otherwise (409) or not ended (503, 500) was answered no change
// of its own, and tells nothing.
//
// # Acting in it
//
// A `POST …/input` of `{launch_id, take, epoch, seq, boot, events, latency}`
// is a batch of the caller's input to the browser they hold (browser.Batch),
// with how fast the tenure's earlier batches showed on their panel
// (browser.LatencySample), handed on for the hold's trace; read within
// browser.MaxBatchBytes and refused `400 invalid_body` naming the event at
// fault and why (browser.BatchFault), never what it carried, since a decoder's
// own message can quote a value. Declared rewriting, it is held as a hand-back
// is but for the store ([Service.seatDecided]): a person signed in through
// their own session, and THE VERB DECIDED AGAIN AT EVERY BATCH, first on the
// run as named, as a take is, a caller who leads nobody refused before the
// record is read and nothing ended, since a tenure they took before their lead
// went ends at their next renewal; then on the run's seat from its sealed
// anchor, kept by turn, a refusal there ending the tenure `revoked` with
// nothing asked of the holder. Whose tenure is live is the holder's to decide,
// on its own reads of the lease ([Inputs]), so a batch reads the store only
// once refused `control_not_held`, to say how the tenure ended, recorded where
// a gesture of theirs ended it, as a renewal's read is. A batch writes nothing
// to the store, its record and the hold's idle clock kept in the holder's
// memory, which no read shows, so it tells the views nothing; its revocation
// does, as a renewal's ("A read after a gesture").
//
// A batch is named by its tenure and its seq, numbered from 1, and the box
// keeps its answer by them, so a retry keeps its seq and is answered once: an
// Idempotency-Key would be a second identity beside the batch's. The answer is
// the holder's: 200 with what the box played; 409 for a tenure, a box or a run
// it cannot be played under; 429 past the job's or the node's bucket, which
// the holder keeps, since only it sees every node's batches; and 503 at the
// holder's pace, `outcome: unknown` with the batch's epoch and seq where the
// holder took it and the box did not answer within the wait. A batch is a
// write, so one sent from another site is refused by its `Origin`, as every
// write is. No batch is audited.
//
// # The drain
//
// A NODE DRAINING FOR A SHUTDOWN KEEPS SERVING A HOLD TAKEN BEFORE THE DRAIN,
// AND TAKES NO NEW ONE. Its drain gate serves the control's requests where
// this surface mounts them ([Service.ControlRequest]), as it serves an
// executor's bridge: they start no turn, and refused, the hold would lapse. A
// take is told from a renewal only by its body, which the gate never reads,
// and from the same take asked again only by the store's record, so it asks
// the drain first ([Drain]) and, draining, reads that record before anything
// else. Where the record holds neither a live hold of the caller's own take of
// the path's run nor that hold's answered end, the take would begin one: the
// drain's refusal answers it, nothing else read or written. The same take
// asked again is served as on any node, in a take's order: `409
// control_not_held` once its answered hold has ended, where a 503 would only
// send its client elsewhere to learn so, and its live hold, marked or not,
// kept, by a renewal at its epoch, since the store's take of a hold that ends
// unanswered meanwhile begins another. A renewal that finds it ended is
// answered as that take would be: kept where another ask of the take holds the
// browser again, that hold renewed in turn; over where it was answered; else
// as a new take, refused.
//
// api.port's listener ends every stream `draining` as its shutdown begins
// ([Service.End]), and one begun after it too: a stream is a request held
// open, and the shutdown would otherwise wait out its grace for it.
package browserapi
