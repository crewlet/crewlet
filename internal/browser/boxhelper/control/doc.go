// Package control is the box helper's side of a person's control of a seat's
// browser: the hold that keeps the model off the browser while a person has
// it, under the lease the seat's holder follows and states to the box
// (internal/browser/control; ADR-0191). Its modules, js/*.mjs ([Modules]), are
// written into the helper's folder after the live view's and before the
// helper's entry, under the helper's one Version, and helper.mjs composes them
// into the live view (internal/browser/boxhelper/live) as it attaches to the
// supervisor, which imports nothing of either. The live view reads the browser
// and acts on no page; the control answers the model's calls in the server's
// place, so what answers the model is kept apart from what reads the browser.
//
// # What attaches
//
// The control is no attachment of its own. The live view builds it beside
// itself, on the supervisor's clock and log, hands it relay.sock's hold
// records and each relay's hello, tells it the model connection's job, and
// puts its hold in each state. The supervisor asks it of each call of an
// allowed tool, tells it how many run, and cuts them off at its word
// (internal/browser/boxhelper's "Serving the browser"). A live view built
// without it ends a relay's connection on a hold record, as on any record it
// does not read after the hello.
//
// # The hold
//
// A relay places the hold on relay.sock as each poll's answer states it
// (internal/browser's Hold): of the relay's own job, at an epoch of at least
// 1, for a time to live of at most control.ttl_max_ms (coord's
// BrowserControlTTL, the lease's own, as no holder states a longer one), with
// the engine's three sentences, the refusal, the cut, and the words for an end
// the box never heard, each 1 to control.words_bytes (internal/browser's
// MaxHoldWordsBytes). A record off that shape, or setting a key the box does
// not declare, ends the relay's connection: it would be carried out short.
// While the hold lives, every call of an allowed tool on its job's model
// connection is answered with the refusal, as an error, never fenced and never
// forwarded. The hold arms while a call of the job runs, as the supervisor
// counts them, and holds once none does, so a take completes only once the
// model has the answer to the call it made first. One still arming
// control.arm_limit_ms after it was placed (internal/browser's ArmLimit: a
// script awaiting its page's own promise has no bound of the server's) cuts
// the job's running calls off with the cut, each cancelled toward the server,
// and holds: the words say the call may have partly run.
//
// Each poll's answer restates the hold, which renews it: its time to live
// starts again, and its sentences are the restated ones. It ends at a hold of
// epoch 0, which a relay hands on for an answer stating none; at a later
// epoch, which is then placed; at the hello of another job's relay or model
// connection, since a box runs one job at a time and a hold outliving its job
// would refuse the next; at the supervisor's stop; and once its time to live
// passes unrestated, which is how a dead relay, an ended job or a silent seat
// holder leaves it. A relay's bye or its connection's close ends nothing:
// after its next hello the relay restates what is left of it
// (internal/browser/boxhelper/live). An earlier epoch of the job is ignored,
// so a stale hub cannot place an older lease's hold, and the same epoch is
// placed again once its hold has gone, as a hub restates a lease it reads
// live again. The state reports the hold, its job, epoch and phase, so the
// seat's holder hears it arm and hold. Every timer is the supervisor's
// clock's: a box paused under a hold lapses it as it resumes. The log names
// each hold by its epoch and phase, and each end by why, never by words.
//
// # The box's claim, not a boundary
//
// The model holds a shell in its box and can reach the browser around the
// helper, so the hold coordinates a cooperating model and is no boundary: the
// state's hold is the box's word, which the seat's holder takes as a claim.
//
// # The suite
//
// Real-browser cases run on the newest pair alone (boxhelpertest.Newest): the
// hold is the supervisor's, which no Node or Chromium moves. They speak
// relay.sock as a relay would (boxhelpertest.Box.DialRelay) and drive the model
// through the shim, holding a call open (boxhelpertest.MCP.Begin) on a page
// whose request the case lets go (boxhelpertest.HeldPage). The arming bound,
// the lapse and the ends run on the probe's clock over the hold alone, and
// internal/browser/screen carries a hold across the real bridge from a lease.
package control
