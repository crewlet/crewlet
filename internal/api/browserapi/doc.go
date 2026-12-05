// Package browserapi is a person's REST surface onto a seat's browser: the
// frames stream, `GET /executors/{turn_id}/browser/frames?launch_id=`, which
// shows one job's browser, as its box reports it, to a person who leads the
// seat or administers the company.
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
// # The drain
//
// api.port's listener ends every stream `draining` as its shutdown begins
// ([Service.End]), and one begun after it too: a stream is a request held
// open, and the shutdown would otherwise wait out its grace for it.
package browserapi
