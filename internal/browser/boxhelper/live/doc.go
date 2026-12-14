// Package live is the box helper's live view of a seat's browser: what its
// supervisor serves a job's relay over relay.sock, beside the model's
// browser on browser.sock (internal/browser/boxhelper), and the relay, one
// per job, that carries it to the run's bridge. It reads the browser and
// acts on no page: every page of every context, each a tab of the box's
// boot; the page in view; that page's screen while somebody watches; the
// state of the tabs; and whether the relay's own job's shim holds the
// browser, the check-in. Its modules, js/*.mjs ([Modules]), are written into
// the helper's folder after the helper's own and before its entry, under the
// helper's one Version, and helper.mjs attaches them to the supervisor, which
// imports nothing of them. internal/browser holds the wire, and the bounds
// config.json carries for the box beside this package's own knobs
// ([OversizeQuality] and its fellows). The split is boxhelper's: what
// sits behind relay.sock is here, the browser's server (ensure, the tree,
// the supervisor, serving, the fence, the shim) there. A person's control,
// composed beside the live view (internal/browser/boxhelper/control), answers
// the model's calls in the server's place, as this package answers none.
//
// # What attaches
//
// The live view is one of the supervisor's attachments: attached once
// browser.sock listens and before the supervisor says ready, it awaits only
// its own socket's listen, never the browser, and one that fails costs the
// model nothing (boxhelper's doc). It is told each browser launched, each
// state, the model connection's job, and each browser_tabs call that moved the
// server's current tab, and is closed first on a stop. Every listener it hands
// Playwright, a timer or a socket logs what it throws, and every promise it
// leaves unawaited what it rejects with: Playwright MCP puts a rejection
// nobody handled into the model's next answer, and an exception would end the
// supervisor and the model's browser with it.
//
// # The pages
//
// Every page of every context of the browser served: the persistent
// context's, and those the model's server opens in isolated contexts, which a
// person would otherwise never see the model browse. Each takes a tab id of
// the boot, t1, t2 and on, never used twice; past nine digits a new boot is
// drawn and the live pages are numbered again from t1, no Chromium restarted.
// The boot is the supervisor's, drawn once, so a crash's relaunch keeps the
// numbering and a new supervisor starts it again. Each page has a DevTools
// session of the helper's own, never Playwright's or the server's: on it the
// main frame says when it loads, and its target once, by which one session on
// the browser reads every page's title in one call every state.title_ms and
// as a page loads, since no DevTools event tells a title a script sets
// (measured 2026-11-25: target discovery tells the title a page loads with
// and no later one) and Playwright has none. A user name or password in an
// address never leaves the box. The control beside the live view observes the
// pages: each opening, each closing, every page closing as a browser is
// forgotten, and each main frame's commit, a page's first told as it is
// added, since a popup is added once its first navigation has committed.
//
// # The page in view
//
// No page's own state says which is shown. Under the supervisor's launch every
// page reads visible and focused, a tab behind another included, since
// Playwright turns focus emulation on for every page: measured on 2026-11-25
// on both pins and Playwright's expected build, which, started without
// Playwright, read a background tab hidden. So the page in view is the
// model's: the tab its last browser_tabs new opened or its last select chose;
// a page another page opens, a popup or a link's new tab, as it opens, as a
// person at the screen would see it; when the page in view closes, the tab
// the server makes current then; and, as a model connection begins or the
// browser is launched again under one, its first tab, as Playwright MCP's own
// does. Whichever came last wins; no tab is no page in view. The view keeps
// each connection's tab order as the server keeps its own, every page of the
// contexts it opened in the order Playwright reports them, and reads a tab
// call's answer, its Result section alone, for the current tab: a count or an
// address that disagrees leaves the view where it was, logged. So a Playwright
// MCP bump that changes its order or its answer fails the suite on its bump.
// While a person's hold holds, the control pins the view: the model's moves
// keep the order and its server's current tab but leave the page in view the
// person's (internal/browser/boxhelper/control's "The tab the model acts
// on"), and each move of the view is told the control.
//
// # The screen
//
// The page in view's screen, on its own session, only while the relay's
// newest watch says on; never Playwright's screencast, whose frames carry no
// device size and whose frames in flight it fixes. It stops on a watch of
// off, on the relay's bye and on its connection's close, and what it runs
// stops with it; the next relay's watch starts it again. Each start, each
// change of page and each new document the page's main frame commits opens
// with one capture of the page as it is, sent whatever it shows: Chromium
// may never answer a capture in flight on the document left, and a frame
// held of it shows a page gone.
//
// While the page changes the screen takes one capture a slot and runs no
// screencast: Chromium's screencast copies every frame the compositor draws,
// sixty a second on a page that moves, whatever its parameters ask, since
// they act only on the copies; under a person's hold, captures sent a moving
// page at 6.8 to 7.2 a second (ADR-0191). A capture that shows what the one
// before it did, its bytes and the page's size and scale alike, is not sent,
// and a screencast stands watch instead: on a still page the compositor draws
// nothing, so it costs nothing there. It is started with every frame and
// nothing else, at the quality of the capture that found the page still and
// bounded by that capture's size, into which it fits the page as the capture
// was fitted; its first frame, the page as it is, is sent, and every frame
// is acknowledged to Chromium as it comes. Any later frame unlike the first
// (its bytes, or the page's size, offset or scale), or a resize, is a
// change; an alike one is not, since a scaled capture's device emulation,
// undone as it answers, can draw the still page again once the screencast
// runs, late where the page's main thread is busy. On a change the
// screencast is stopped at once and the captures take over,
// the first sent whatever it shows, until two agree again, so the last
// picture always arrives. A capture never runs beside its page's
// screencast, since it makes its page's compositor draw, which that
// screencast reads as a change, so a capture waits for the answer to its
// page's last stop. It waits for no other page's: a capture makes no other
// page draw, and the floor pin answers the stop of a page whose main thread
// is busy only once it is free, and a crashed page's never (measured
// 2026-11-28 on both pins). This rests on two things the suite holds each
// pin to (ADR-0182, Measured): a start over a still page sends one frame,
// and captures of an unchanged page encode to the same bytes; a build that
// broke either would keep a still page in the captures, one a slot.
//
// One frame is in flight at every rate, frames.watch_fps or, while a person
// holds the browser and the box plays their input, frames.control_fps: the
// container is the browser's one cell, where a post's round trip is
// milliseconds against a slot. A slot opens once 1000/fps ms have passed since
// the last frame sent and none awaits its frame_ack, or at once for the first
// frame showing a batch of theirs (below). A capture that sends nothing and
// starts no screencast, one that failed or that never fits, takes its slot as a
// frame sent does, so a page whose captures fail is captured no faster; a
// failed capture is logged once until one succeeds. A capture is an ordinary
// frame, of the visual viewport, its metadata from the same layout metrics,
// read afresh for each; it resizes no page, and is scaled, by a clip, only
// where it must be, for a page past the frame bound or a frame past the byte
// bound, since a scaled capture runs through device emulation.
//
// A frame's header is what the panel maps clicks with: its JPEG's own size,
// read as the hub reads it (jpeg.mjs mirrors image/jpeg's DecodeConfig within
// internal/browser's JPEGHeaderBytes), and the page's device size, offset and
// scale. A frame the hub would refuse is dropped, logged. A capture past
// frames.max_bytes is taken again at frames.oversize_scale and
// oversize_quality, sent only if it fits; a screencast's first frame past it
// is dropped, since the capture that would replace it would run beside the
// screencast. The screen decodes no pixel and evaluates nothing in a page,
// and every call it makes is in cdp.mjs's table, which refuses one off it and
// which the suite holds to each pin.
//
// The screen keeps the last frames.kept frames it sent, each one's tab and
// viewport by its boot and seq: a person's point is read on the frame it was
// mapped on, and an older one, or another boot's, maps nothing they still see.
//
// A batch of a person's input an applied event of which draws is told to the
// screen with the relay's handover instant (dispatched_ms) and the instant
// its last event finished. The first frame asked at or after that, a capture
// by when it was asked and a screencast's first frame by when it was drawn,
// goes once none is in flight, not waiting for its slot, and carries
// the batch's tag (internal/browser's BatchTag), box_ms its at_ms less the
// handover, within frames.box_ms_max, else sent untagged, logged. A frame
// asked before waits its slot untagged: stamped as it is answered, it may
// still show the page before the batch. Batches applied before one frame tag
// it with the newest, the older dropped; one untagged frames.tag_drop_ms
// after it applied is dropped, as is the oldest past control.records. A
// capture taken for a batch that fails is taken again no sooner. A batch that
// ends with a dialog open on the page in view, which it opened or played under,
// is not told, and one opening there drops the batches told: what they led to
// is the dialog, which the state names, and a frame would show them only once
// it is answered, counting its time. The batch answering it ends with it
// closed, Playwright telling it closed before the answer settles.
//
// # The state and the check-in
//
// The state is the boot, a rev rising with each document the boot makes, what
// the browser is doing (running, restarting or crashed_out, by the
// supervisor's state), and its tabs: at most state.max_tabs, the page in view
// among them and alone in front, none in front when no page is in view. A
// title loses its control characters and is cut to state.title_chars; an
// address past state.url_bytes is its origin. Beside them it carries the
// control's fields: while a person's hold lives, the control's word on it, its
// job, epoch and phase (internal/browser's StateHold); and what the browser's
// pages ask (internal/browser/boxhelper/control's "Dialogs, selects and the
// file chooser"), each dialog, the select offered and the file chooser only
// on a tab the state lists, an option's label as a title is read. The whole
// is fitted to state.max_bytes as the relay will post it: the select's
// options from the last, marking it cut, then dialogs' messages from the last
// dialog, then addresses to origins and then titles, each from the last tab.
// The newest replaces one not yet written.
// The check-in tells the relay whether its own job's shim holds the browser,
// and since when by the box's clock: after its hello, and as that changes;
// and what of a person's control the box plays (internal/browser's Play), the
// control's word, none without one beside the live view.
//
// # relay.sock
//
// A filesystem socket in the helper's folder at 0600, a stale one removed
// first, listening before the supervisor says ready. A record is a big-endian
// u32 header length, the header's JSON, at most relay.header_bytes, and a
// frame's JPEG after it. A relay says its hello within hello_ms, naming its
// helper and job, and is answered the boot and the browser, or refused:
// helper_mismatch, or not_ready before the first launch is served. The newest
// accepted relay closes the one before, and is sent the newest state and its
// check-in. A record past its bounds or off its end's types, a watch at a
// rate the settings do not name, or any other malformed record ends the
// connection, logged, and the supervisor serves on. A relay's hold, ended,
// told and batch records go to the control, which ends the connection on one
// off its shape, or a hold of another job than the relay's, as a live view
// composed without one ends it on any; the control's hold reports and a
// batch's outcomes go to the relay of their job alone, which the live view
// lets it send to.
//
// # The relay
//
// One per job, `helper.mjs relay --wiring <file>`, started by the job's script
// beside its harness and ended with it (boxhelper.RelayScript: node exec'd
// under the supervisor's environment alone, none of the job's own variables,
// NODE_OPTIONS and NODE_DEBUG among them, so the script's $! is the relay's
// own). The wiring file, internal/browser's RelayWiring, names the job and the
// route the run's bridge serves its browser on, which holds the run's token. A
// wiring of another version, a job that is no launch id, or a route that is no
// absolute http or https address ending /browser exits 64, with one line naming
// the file and never its content. The route stays in memory: no command line
// carries it, and the log names a request by its verb and an error by its code,
// or by its name where it has no string code, never by a message that could
// hold it. The log is stderr, which the script appends to browser-relay.log, at
// most relay.log_bytes, past which one line says it stops.
//
// It says its job's hello on relay.sock. Refused as another helper's, it exits
// 69, which no retry in its job changes; on any other refusal, or a socket
// absent or closed, it connects again at the retry's pace, and meanwhile posts
// a check-in of its own saying no supervisor answers. From each poll's answer
// it hands its supervisor, in this order, its watch where it changed; the hold
// it states, which renews it; the commands its hub queued past the relay's
// cursor (internal/browser's Command), each ended as an ended record, each told
// as a told record of its epoch and each batch as a batch record, its events as
// the hub wrote them, one at or below the cursor a repeat, and a kind this
// build does not read logged once a hub and handed to nothing; and a hold of
// epoch 0 where it states none, as a hub of an older build states none: so an
// end reaches the box in the engine's words before the hold that carried none
// is let go. An answer whose hold names another job, or whose commands are off
// their shape, is unread. The cursor becomes the answer's only once every
// command is written to a link that answered its hello: with none, the commands
// wait for the next hello, and the hub, which answers at once while commands
// wait past the cursor, is asked again once one is answered, or at the
// backoff's pace. After each hello it restates its watch, then the newest hold
// and the commands no link took, in that same order, the hold for what is left
// of its time to live since its answer came and not at all once none is: a box
// whose relay reconnects holds no longer than its hub said, and still gets an
// end's words before the release that follows them.
//
// It posts each outcome its supervisor sends, a batch's answer or a hold's
// report, to the bridge's outcome verb as it came, adding to a report how
// many hubs' answers stated that hold, which it counts for the newest
// control.untold epochs since the supervisor never sees a hub: one post out
// an outcome, a batch's by its epoch and seq and a report by its id, retried
// at the verb's backoff until taken or refused for good, a 404 of a node
// whose build serves no outcome among the retries, and given up at
// relay.outcome_give_up_ms; one past relay.outcome_bytes is dropped, logged.
// Its own check-in, no supervisor answering, names no play.
//
// It reaches the bridge directly, through HTTP agents of its own that no proxy
// variable reaches, as the harness does. A request ends at the first of its
// whole answer, a refusal or reset of its connection, its bound, and an answer
// past relay.body_bytes, even one under way; one that fails is retried as a
// 503 is, but a poll given up at its bound is asked again at once. One poll is
// held at a time: the next names each 200's hub and level, so it is held
// rather than answered at once, and after, the cursor, only where the hub it
// names gave one, since a hub of an older build refuses a parameter it does
// not declare; a poll naming after refused so, 400 invalid_query, as a seat
// moved to such a hub meets, drops the cursor and asks again without it at the
// backoff's pace. The answer's watch is told the supervisor where its rate is
// one the settings name, as every check-in the relay posts names them, so a
// hub asks no other; and a hub it has not heard from, the first included,
// has the newest state and check-in posted again, each unless that hub
// answered its post, taking it or refusing it for good. A serving hub's answer
// names it (internal/browser's HubHeader); one naming none, as every answer of
// an older bridge does, is no hub's, so against such a bridge each hub the
// relay hears, the first included, is posted the newest again. A hub of
// another build is still offered what one before it refused. A frame is posted
// with its header less its type and acknowledged once answered, or given up at
// relay.frame_give_up_ms; one refused as too fast is acknowledged once its
// Retry-After has passed, and never posted again. States and check-ins are
// posted newest only, one at a time, relay.post_gap_ms apart under the hub's
// rate, again until taken or superseded, and one the supervisor sends again,
// as it does after each hello, is posted again whatever a hub answered it
// before; the backoff is each verb's, so one refused holds back the next of
// its kind, newer or not, and only one taken or dropped resets it. Of each
// answer, a 2xx is done; a 401, or a 404 the hub says not_found, ends the
// relay; a 400, 405, 413 or 415 is dropped, logged by verb, a poll so refused
// asked again at the retry's pace; and anything else, a 404 of a route another
// build lacks among it, is retried, doubling from relay.retry_base_ms to
// relay.retry_ceiling_ms, spread by relay.retry_jitter, never under a
// Retry-After.
//
// It leaves, bye to the supervisor and exit 0, on TERM, INT or HUP, on the
// ends above, and once its parent's pid, read every relay.parent_ms, differs
// from its start's: its script is gone, by its end, a trap of its own or a
// kill. It abandons its requests in flight and exits once they settle, or at
// relay.term_ms, under the job's stop grace. An unhandled rejection is
// logged, and an uncaught exception exits 70.
//
// # The suite
//
// Real-browser cases run at each end of what a box may bring
// (boxhelpertest.Each), speak relay.sock as a relay would
// (boxhelpertest.Box.DialRelay) and drive the model through the shim; the
// relay's run as its job's script starts it against a stand-in bridge and
// supervisor (boxhelpertest.FakeBridge, Box.Relay, Box.StandIn). The screen's
// pacing, the table, the state's fitting, the ids and the relay's retries,
// gaps, TERM, parent check and restated holds run on the probe's clock, as
// does the screen once a relay's connection closes, through the live view's
// own relay.sock: with the relay gone, nothing reaches relay.sock for a real
// browser's case to read. No Go text names a DevTools method
// (internal/browser).
package live
