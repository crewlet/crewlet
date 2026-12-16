// Package control is the box helper's side of a person's control of a seat's
// browser: the hold that keeps the model off the browser while a person has
// it, under the lease the seat's holder follows and states to the box
// (internal/browser/control; ADR-0191), that person's input, and what the
// browser's pages ask them. Its modules, js/*.mjs ([Modules]), are written
// into the helper's folder after the live view's and before the helper's
// entry, under the helper's one Version, and helper.mjs composes them into the
// live view (internal/browser/boxhelper/live) as it attaches to the
// supervisor, which imports nothing of either. The live view only reads the
// browser; the control, kept apart from it, acts, answering the model's calls
// in the server's place, applying the person's input and closing a dialog
// nobody would answer.
//
// # What attaches
//
// The live view builds the control beside itself, on the supervisor's clock and
// log, hands it relay.sock's hold, ended, told and batch records, each relay's
// hello, each browser the supervisor serves, its registry of pages, the frames
// its screen sent and the model connection's job, lets it observe its pages,
// send its job's relay a record and tell its screen of a batch that drew or a
// dialog opened, puts its hold and what pages ask in each state, and names in
// each check-in what it plays, hold and batch (internal/browser's Play). It
// builds on the supervisor's hooks for the model's calls
// (internal/browser/boxhelper's "Serving the browser").
//
// # The hold
//
// A relay places the hold on relay.sock as each poll's answer states it
// (internal/browser's Hold): of the relay's own job, at an epoch of at least
// 1, for a time to live of at most control.ttl_max_ms (coord's
// BrowserControlTTL, the lease's own, as no holder states a longer one), with
// the engine's three sentences, the refusal, the cut, and the words for an end
// the box never heard, each 1 to control.words_bytes (internal/browser's
// MaxHoldWordsBytes). A hold, ended or told off its shape, or setting a key the
// box does not declare, ends the relay's connection: it would be carried out
// short. While the hold lives, every call of an allowed tool on its job's model
// connection is answered with the refusal, an error never fenced or forwarded.
// The hold arms while a call of the job runs, as the supervisor counts them,
// and holds once none does, so a take completes only once the model has the
// answer to the call it made first. One still arming control.arm_limit_ms
// after it was placed (internal/browser's ArmLimit: a script awaiting its
// page's own promise has no bound of the server's) cuts the job's running
// calls off with the cut, each cancelled toward the server, and holds: the
// words say the call may have partly run.
//
// Each poll's answer restates the hold, which renews it: its time to live
// starts again, its sentences the restated ones. It ends at an ended of its
// epoch; at a hold of epoch 0, which a relay hands on for an answer stating
// none; at a later epoch, which is then placed; at the hello of another job's
// relay or model connection, since a box runs one job at a time and a hold
// outliving its job would refuse the next; at the supervisor's stop; and once
// its time to live passes unrestated, which is how a dead relay, an ended job
// or a silent seat holder leaves it. A relay's bye or its connection's close
// ends nothing: after its next hello the relay restates what is left of it
// (internal/browser/boxhelper/live). An earlier epoch of the job is ignored,
// so a stale hub cannot place an older lease's hold, and the same epoch is
// placed again once its hold has gone, as a hub restates a lease it reads live
// again, but never once its ended came. The state reports the hold, its job,
// epoch and phase, so the seat's holder hears it arm and hold. Every timer is
// the supervisor's clock's: a box paused under a hold lapses it as it resumes.
// The log names each hold by its epoch and phase, and each end by why, never
// by words.
//
// # What the model is told
//
// Every end of a hold, and every ended record of an epoch the box never
// placed, leaves the model an untold end of its epoch in the engine's words:
// an ended record's of its epoch off relay.sock (internal/browser's Command),
// else the hold's own words for an end the box never heard, true of a lapse, a
// run's end and any end it missed. The first call of an allowed tool on any
// model connection, with no hold of its job live, is answered with every
// untold end's words, the oldest first, a blank line between, then the tabs
// their holds' reports name, and words.closing once after them
// (internal/browser's ClosingWords), as an error never forwarded, and every
// untold end is cleared: deny-once. The engine's words are never fenced; the
// tabs are told in its words too (words.tabs, opened, closed and more), each
// tab's title and origin, a page's words, inside the call's own connection's
// fence, the first control.report_tabs each way across the ends, the rest
// counted; an epoch's hold placed again after it lapsed adds its tabs to that
// epoch's untold end, as the seat's holder merges the two reports. A call
// refused while held tells nothing, so its end is told after it. Untold ends
// are the supervisor's, not a job's, since the next job's model works in the
// browser a person left; at most control.untold are kept (coord's
// MaxBrowserControlEnds, read where it is declared), one an epoch of a job,
// the newest. An ended applies once an epoch: one for an end the model was
// told of in the hold's own words is kept anew, so the engine's account still
// reaches it, and a repeat changes nothing. The log counts what it tells,
// never its words.
//
// A told record says a run's wait told the model of an epoch's end: its untold
// end is dropped, so deny-once does not tell it again. One that comes first,
// its ended overtaken or its hold still live here, is kept, the newest
// control.untold of them, and that end records nothing. A told needs no hold
// and applies once an epoch. A call that comes before the told is refused once
// all the same.
//
// # The hold report
//
// While a hold lives the control gathers its report (internal/browser's
// HoldReport) from the live view's pages: the origin of every main frame's
// commit, distinct, the first control.report_origins in order, one with none
// or past control.origin_bytes said by its scheme; each tab opened, as it is
// when the hold ends or as it closed, and each tab that closed, as it closed,
// its title as a state reads one, the first control.report_tabs each way kept
// and the rest counted as they come, so a page opening windows in a loop costs
// no more than the report names; how many calls of the model it refused, and
// whether it cut one off. As the hold ends the report goes once to its job's
// relay, which posts it to the hub, under an id drawn as the hold was placed,
// so a hold placed again after it lapsed reports apart and a post repeated is
// one report; fitted to control.report_bytes, tabs leaving from the end into
// the count, which leaves the relay room for what it adds. A report whose
// job's relay is not linked waits for that relay's hello, at most
// control.untold of them, the newest, and another job's relay's hello drops
// it: no hub but its job's takes it.
//
// # Input
//
// A relay hands on each batch its hub queued (internal/browser's Batch), read
// whole against this build's lists, the engine's, and config.json's bounds, or
// refused whole, undeclared, so no event it cannot read leaves half a batch
// applied; one made against another boot's frames and ids is refused
// boot_changed. Batches are answered once each, in their epoch's order from seq
// 1, an out_of_order naming the next seq the box takes. One past the next waits
// up to control.gap_ms (internal/browser's InputBudget) for the one missing
// before it, which takes its turn and frees it; else it is given up with every
// seq before it not yet in its turn, so a seq names one batch for good. One
// below the next is answered again from its epoch's last control.records
// answers, and out_of_order past them; one being applied or waiting joins it,
// logged. The newest two epochs are kept, a hub perhaps retrying the last as
// the next begins; an older one's batch is not_held, a newer hold having
// replaced its own.
//
// Each event, and each call to the browser it makes, applies only while the
// hold of the batch's epoch holds, so one under way as the hold ends stops at
// its next call, not_held; the first refused is answered by its index, none
// after it applied. A pointer event's point is read on the frame it names, one
// of the last frames.kept the screen sent of this boot, and refused where that
// frame's tab left view, past its viewport or under an open dialog; it is
// rounded once to the whole pixel the mouse is sent to, the modifiers it names
// held through it, as a key event's are. A call is done as it returns, as a
// dialog opens on its page or at once while one is open there, since the
// browser holds a press or a choice whose page opens a dialog, and a wheel
// while one is open (the wheel's own move may open it), until it is answered
// (both pins), or at control.event_ms, page_unresponsive, left to run and its
// late failure logged; a navigation is done as it commits, nav_failed past that
// bound. Everything pressed is let go, the last first, before the next batch,
// at a release event, a tab event, every end of the hold, and a gap timed out
// in its turn under its own hold alone, so nothing stays down under the model's
// next click; a relaunch forgets it, its browser holding none. Each answer goes
// to the batch's relay as an outcome to post; a batch not applied whole is
// logged by its epoch, seq, kind counts and outcome, with a refused field's id,
// never by a word, a key, a value, a point or what a copy read.
//
// # The guard
//
// The control finds the field a person's typing would reach through the
// helper's own DevTools sessions, never in the page's world, whose script could
// answer for it: in an isolated world of its own per frame and document, it
// follows the focus through open shadow roots, closed ones DevTools shows and
// frames, one of another process on a session of its own kept while it lives.
// Past [GuardFrames] frames or [GuardRoots] closed roots, in a frame it cannot
// enter, with no session of the page, or where a check fails twice, logged
// without a word of the page, the field is unknown.
//
// What the element says of itself in that world classes it. Sensitive: an input
// of type password, a computed -webkit-text-security but none, an autocomplete
// token of a credential or a card (guard.mjs's SENSITIVE_TOKENS), or a text
// field, editable element or scripted textbox named by one, or holding a word
// of a closed list (SENSITIVE_WORDS) as whole words, a card's or a code's
// phrase also as one, in its name, id or autocomplete, split at digits and
// punctuation, and again at case changes, or its aria-label, placeholder or
// labels. Unknown: an editable element but a native field, a canvas, a plugin's
// embed or object, a fenced frame, an element a script draws with any role of a
// textbox, searchbox or combobox, a custom element with no native field inside.
// Safe: the rest. An unknown field is named f and a number of the boot, the
// same while among the last thousand named and its document lives, or, where
// its typing may reach one unread, until its page is told a frame navigated or
// went.
//
// Each key, text and copy event but a held key's up, which types nothing, waits
// for the guard's finding on the page in view, never asked under a dialog open
// there (dialog_open), read within control.event_ms (page_unresponsive), the
// hold checked after (not_held): at a batch's first of them and at each copy,
// with its selection, and kept while that page stays in view until an event
// that may move the focus: a mouse event but a move (a release clicks, and
// sends a press held back), a release event, a Tab, Enter or Escape, a key
// under Alt, Control or Meta (a shortcut may focus a field), a tab, a
// navigation, a dialog's answer or a choice; text takes none read before an
// event the page heard, whose listeners may move it. Read at each key, 64 keys
// two out-of-process frames deep outlast an answer's 1.5 s; kept, 0.36 s (both
// pins). A sensitive field takes none (sensitive_field); an unknown one takes
// no key or text (unknown_field, naming its id) until a confirm_field names it
// for that hold, as a prompt's answer, words in a field the guard cannot see,
// waits for one naming its dialog. Text is inserted whole, as an input method
// commits it, whatever the layout, only into a text field, an editable element,
// or a fenced frame or field the guard could not read once named: elsewhere the
// browser would commit it at a selection the focus left, perhaps in another
// field. A date or time input's segments take no inserted text (both pins): its
// printable ASCII alone, which Playwright presses, goes a key a call while the
// hold holds and no dialog is open, the guard read before each, the rest going
// by the new focus's rules. A copy reads the focused field's selection, else
// its document's, followed through shadow roots, closed ones too, to the field
// holding it, unshown once the focus left; a sensitive one refuses it. The
// outcome hands back its first control.text_chars code points
// (internal/browser's MaxTextChars), controls but LF and TAB stripped, cut
// where more followed; none selected is no_selection.
//
// # The tab the model acts on
//
// While a hold holds, the page in view is the person's: the model's tab calls
// move only the live view's mirror of its server's tabs, a tab event puts the
// tab it names in view, and a page opening or the page in view closing still
// moves it. As the hold comes to hold, and at each move of the view while it
// holds, the control has the job's model's server act on the page in view by
// tab calls of its own on the model's connection, a list and then a select of
// the page's index once the list agrees with the mirror; with no model
// connection of the job, a tab event brings its page to the front. As a held
// hold ends, its job's calls are refused in the hold's words until those
// calls, the person's event under way and the end's letting go of what they
// pressed are done, or control.event_ms passes, so the model's next call reads
// the tab the person left; then the view follows the model's moves again,
// which supervisor.log records as hold_settled, late where the bound came
// first.
//
// # Dialogs, selects and the file chooser
//
// The control listens on every context of each browser the supervisor serves,
// from its start, for each dialog a page opens and closes, so a person taking
// the browser to unstick a page sees one the model's last call raised before
// the take, which a listener added at the take never hears of. Any listener
// stops Playwright's own default, a beforeunload accepted and any other
// dismissed, so the control applies it itself to a dialog nobody would answer:
// one that opens while no hold lives with no listener but its own on its page
// or context (Playwright MCP listens on each page its model connection uses),
// and, once no hold lives, each still open with none. A later epoch placed over
// a hold is one change of it, never a moment with no hold, so its person would
// answer what the last was shown. The state lists the open dialogs
// (internal/browser's Dialog), the page in view's first and then the newest, at
// most control.dialogs, each on a tab it lists: a message's first
// control.dialog_chars characters, its lines kept and its other controls
// stripped, marked cut where more followed, and a prompt's default's first
// control.default_chars, its controls stripped, as no Chromium bounds one. Ids
// run in the registry's boot, which draws a new one past nine digits, as for
// tabs. A dialog event accepts or dismisses one by its id, a prompt accepted
// with the person's text (above), else its default, as one accepted untouched
// is.
//
// While a hold lives the control listens on each page for its file chooser,
// which a listener makes Playwright hold back from the browser, as Playwright
// MCP's own does while the model is connected, so listening only then changes
// nothing outside a hold. The state names the chooser, its tab and whether it
// takes several files, until that tab's next navigation, the person's next
// event on it, or the hold's end. Nothing is ever set on it, so nothing
// reaches the box from a person watching.
//
// A person's left press on an enabled select that draws its options as a popup,
// which the screencast never draws (both pins), is offered instead of
// dispatched: the control finds what the press lands on as the browser's mouse
// does, through frames and shadow roots, and reads the select in its own
// isolated world, as the guard reads a field. The state offers it under an id
// of the boot: at most control.options options (internal/browser's
// MaxSelectOptions), an option whose value runs past control.value_bytes or
// repeats an earlier one's left out, either marking it cut, each label's first
// control.label_chars. A select event chooses one value offered enabled, as a
// call of a press is made, set in that world with the events a person's choice
// fires, input bubbling and composed and change bubbling alone; any other value
// is option_unknown, the offer kept. Its choice, a press, a wheel, a key, text,
// a navigation, a dialog's answer, another select offered, its page leaving
// view or closing, a relaunch and each change of the hold withdraw it; a move
// does not, the pointer crossing to the menu, nor a copy. A listbox takes the
// press as any element does.
//
// A date or time input's picker and a colour input's show in one capture about
// 0.5 s after opening, then hide from the screencast while open, taking every
// key, as a select's popup does throughout; a press where one showed closes it,
// the value unchanged. So what would open one is refused, picker_hidden,
// unsent: a left press on a writable date or time input's indicator, on an
// enabled colour input or its label, slotted content too (not a closed shadow
// root's, hidden from script); and, on such an input or a popup select the
// guard finds focused, a key or typed space that opens its picker (input.mjs's
// OPENING), never a key let go. A left press on interactive content in such a
// label waits for its release, refused where the browser's click on the nearest
// element holding both falls in the label, never sent where its point holds
// another node by then (input.mjs's pressBack). A press on the segments is
// dispatched: a person types a date or time there, picks a select's option as
// offered, and cannot set a colour, which the model can (browser_fill_form).
// All measured on both pins.
//
// # The box's claim, not a boundary
//
// The model holds a shell in its box and can reach the browser around the
// helper, so the hold coordinates a cooperating model: the state's hold is the
// box's word, which the seat's holder takes as a claim. So is the guard's class
// of a field: a page's script may outrun it, moving the focus or navigating
// between a check and the keys it lets through, opening a picker itself
// (showPicker), or writing over a document the guard did not read, the box
// hearing nothing, so a person's word outlasts it.
//
// # The suite
//
// Real-browser cases (boxhelpertest) run on the newest pair alone (Newest)
// where the supervisor decides, the hold and the tab the model acts on, and on
// each pin (Each) where the browser does: dialogs, the file chooser and a
// person's input. They speak relay.sock as a relay would (Box.DialRelay), or
// run the job's relay against a stand-in bridge (FakeBridge), and drive the
// model through the shim, holding a call open (MCP.Begin) on a page whose
// request the case lets go (HeldPage). The probe runs the control over its
// clock and stand-ins, the guard on its own supervisor too
// (boxhelper_probe.mjs); internal/browser/screen carries a hold across the real
// bridge from a lease.
package control
