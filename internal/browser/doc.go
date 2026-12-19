// Package browser holds what the engine decides about Chromium that more than
// one package reads: the oldest major the engine accepts and the suite
// certifies ([MinChromiumMajor]), the Playwright release a seat's box installs
// and the Chromium build it expects ([PlaywrightMCPRelease],
// [ExpectedChromiumVersion]) and whether a box's is older ([Outdated]), the
// closed values of a box's ensure answer ([EnsureReason] and its fellows), the
// name of a seat's browser server ([ServerName]) and where a seat's browser
// may run, the wire a box's relay speaks: its browser's screen ([FrameMeta]
// and its fellows) and a person's hold on it ([Hold]); and that no Go but the
// artifact render's client speaks DevTools (ADR-0165).
//
// # The floor
//
// [MinChromiumMajor] is the oldest Chromium major the engine accepts — the
// artifact render's DevTools client refuses an older browser, naming both
// versions — and the oldest the suite certifies: scripts/chromium-pin.env pins
// its newest patch beside Chrome for Testing's Stable, and every case that
// drives Chromium runs on both (chromiumtest.Each), unless its doc says why
// the floor adds nothing to its claim. The box helper's cases pair each pin
// with a Node instead (boxhelpertest.Each): this floor's with the floor Node.
//
// It is Chrome for Testing's first major published for all four platforms the
// engine is released for: 153, its first build for linux-arm64 (Chrome for
// Testing's per-milestone listing, read 2026-11-08 and again 2026-11-10). A
// floor a supported development platform cannot fetch is a gate that platform
// skips, so no older major can be the floor, however little a consumer needs.
// The render's client needs no newer protocol: every command, event and field
// it declares was described by major 142 (its package doc says how that was
// read), so the platform bound sets the floor.
//
// Raising it is argued here with what was measured, and moves the floor pin
// to the newest patch of the new major in the same change:
// TestThePinsMeetTheFloor fails while the two disagree.
//
// # The Playwright release
//
// A seat's box installs Playwright MCP with npm, from the lock
// internal/browser/boxhelper keeps in tree/. Its two releases
// ([PlaywrightMCPRelease], [PlaywrightCoreRelease]) and the Chromium build that
// playwright-core expects ([ExpectedChromiumRevision],
// [ExpectedChromiumVersion]) are decisions about the seat's browser, so they sit
// here beside the floor, each the release somebody read: boxhelper's package
// doc says how its tests hold them to the lock, and keep a bump of the lock
// alone red until a person has read it and moved these.
//
// # A box's ensure
//
// The box helper's ensure (internal/browser/boxhelper) answers in closed
// values, each a named type with Valid(), so a value off the wire is a value
// rather than a panic: its verdict ([EnsureVerdict]); why a browser is
// withheld and the cause ensure could tell ([EnsureReason], [EnsureCause]),
// every reason with the causes it takes, the box's in the order ensure checks
// them and then the engine's own ([EnsureReason.Printed]), each pair held to
// one rule ([EnsureReason.Takes]); the build it chose
// ([ChromiumBuild]); the cell's sandbox ([ChromiumSandbox], whose zero value
// is neither setting); and how its supervisor was come by
// ([SupervisorStart]). They live here, never in the helper that prints them,
// so a package that reads them, a configuration or an event's record, links
// none of the helper's embedded modules and depends on no helper.
//
// # A seat's browser
//
// A seat whose role.sandbox sets browser gets a headless Chromium in its
// executor's box, driven by its harness through the box's own MCP server,
// [ServerName], a name config reserves so that no company server takes it.
// Where it may run is recorded as ADR-0181 and ADR-0196.
//
// The rule names the cells it admits: every run of the seat lands in a
// container box off its host's network, or in a kubernetes box. A direct box
// is the engine host itself, where a page would reach an agent running as the
// engine's user beside the fleet's keys, and a container on the host's network
// reaches every service listening on the host's loopback, where a page could
// lead the agent. A cell the rule does not name is refused by the same
// comparison, with no branch of its own, so a cell added later is refused
// until a decision admits it. A seat whose entry denies its harness the web
// (web_tools: denied) is refused too: a browser would open the web that
// denial closes.
//
// Config refuses a seat any of whose runs can land elsewhere, by its boxes
// placed as the engine places them. It is an admission rule, since nothing
// that runs depends on it, so a revision another build admitted still
// applies, with a warning.
//
// So the launch holds the rule again: a revision another build admitted, or a
// default a reload moved, can still land a run outside both cells
// (cell_not_container, a kubernetes box being a container too) or on an entry
// that denies the web (web_denied), each withheld before anything runs in the
// box. Whether a container box is off its host's network the launch asks the
// box itself, before it writes the helper (host_network,
// internal/browser/hostreach): a kept box keeps the network it was made on
// whatever a later revision says, and a runtime's own configuration or a
// virtual machine's design leads a box to the host's loopback by no setting
// config reads. A browser the box already runs, a kept box's from a launch
// whose check passed, is stopped there, so its pages run on in no box that
// may reach the host's loopback.
//
// A kubernetes box is a pod in a network namespace of its own, which no route
// to the engine's loopback or its node's crosses, so the launch runs no such
// check there: the engine runs in another pod, and a sandboxed runtime gives
// the pod a kernel of its own, which the check's first test would refuse. It
// reads the pod as the API server held it when the node reached the box, and
// withholds a pod that shares its node's network namespace (host_network
// loopback), which the engine never writes and an admission webhook could,
// and a box whose handle cannot say (unchecked).
//
// Nor does a browser go where it would hide the run's own tools. A harness
// that hides every MCP server's tools behind its own search once a run's
// servers list some number of them (Muse Code, whose runner states the number
// it was measured to hide them at) would hide submit_work and ask_and_wait
// with the browser's, which a run needs on every request and a browser cannot
// make up for. So the launch withholds the browser where the run's servers,
// the bridge's and the box's own, list fewer tools than that number and with
// the browser's would reach it (bridge_deferred), counting the browser's from
// the list a box serves (boxhelper.Tools), never a figure of its own, and the
// box's own servers' from the seat's tools, each whole, as a box reaches a
// server. Servers at the number on their own are hidden either way, so their
// run keeps its browser; servers the harness loads of its own, its box home's
// and a repository's, are not counted, since the launch does not know them.
// It reads only the launch's own counts, so it is decided after web_denied
// and before host_network, whose check reads the engine's host and runs in
// the box: no verdict of that check could hand such a run its browser, so it
// pays for none. And, as for the cell and the web, it stops no browser a kept
// box already runs: the run is handed no server, and only host_network finds
// that the box may lead a page to its host's loopback.
//
// Chromium keeps its own sandbox in the box unless the catalogue waives it for
// the box's cell (local.chromium_sandbox for a container box,
// kubernetes.chromium_sandbox for a kubernetes box), each block read for its
// own cell alone, since the two waive different boundaries. A value this
// build does not know reads as required, the stricter, so this build runs a
// later build's revision rather than refusing it and splitting the fleet's
// epoch.
//
// Every launch writes the helper and runs ensure, a kept box's too, since the
// engine's build decides the helper and a kept box's supervisor may be another
// build's. Ensure runs in the box's home with the run's environment, the one
// its setup ran with, so the box's npm reaches the mirror, token, proxy and CA
// the run's own npm would; a kept container box holds no environment of its
// own, so the launch hands it. The supervisor keeps its allowlist. A
// kubernetes box is written to and runs ensure over its pod's exec, as it
// runs everything, and its relay reaches the bridge at the fleet's published
// address, so its browser needs no port of its own.
//
// The run is handed the box's browser server only where ensure answered
// ready: a box that cannot run the browser would hand the model a server that
// fails its first call. The server is the shim's plain command line for the
// job, rooted at the box's workspace, with no environment and no secret, the
// same in a fresh session's wiring, and it replaces a server of its name.
// What the box prints is read into this package's closed values and never
// reaches a prompt: the run is told its browser, or why it has none, in the
// engine's words. An engine reason takes a cause only where one can be told.
//
// [Outdated] warns and never withholds: a browser older than the build the
// pin expects is recorded so, since a floor at the patch level would withhold
// every image's browser each time the pin moves.
//
// # The box's screen on the wire
//
// A job's relay in the box, started on one file ([RelayWiring]), posts its
// browser to the run's bridge: frames, each a JPEG with its metadata
// ([FrameMeta]), the box's state of its tabs ([State]) and a check-in
// ([Checkin]); and it holds one poll, whose answer says whether anybody watches
// ([PollAnswer]). The model holds a shell in the box, so anything there can
// post. Every post is bounded, refused whole rather than trimmed (an [Invalid]
// says why), read into closed values and never decoded past a JPEG's frame
// header ([CheckJPEG]); a key this build does not declare is ignored, since
// each is a report, and a later version refused. The per-job hub that takes
// them on the seat's holder, internal/browser/screen, decides nothing from what
// the box says, and every answer it gives while it serves names it
// ([HubHeader]): the relay posts what it holds again only to a hub that has not
// answered it, so a hub of another build that would take what this one refused
// is still offered it. A watched box's frames are paced to the rate its hub
// asks, [WatchFPS] a second, or [ControlFPS] while a person holds its browser,
// it plays their input and its check-in names that rate; the first frame it
// takes after applying batches of theirs that draw goes without waiting its
// pace and carries a tag listing them ([BatchTag]), timed by the box's clock,
// which the engine never compares with its own; a batch a still page draws
// nothing for in time (internal/browser/boxhelper/live's TagDropMS), one that
// opens a page dialog, or one waiting for its frame as a dialog opens, is on
// none. Its bounds ([MaxFrameBytes] and its fellows) decide both sides: the
// box's config.json is rendered from them. A ready browser below
// [MinChromiumMajor] has no live view: the suite proves the box's screen on
// the two pins, and no further down.
//
// The state names too what the box's pages ask a person: each dialog open on a
// tab it lists ([Dialog]), at most [MaxDialogs], its message within
// [MaxDialogMessageChars] characters, cut by the box to fit and marked so, and
// a prompt's default within [MaxTitleChars]; and, while a person holds the
// browser, the file chooser a page opened ([FileChooser]), on which the box
// sets nothing, and the popup select it offers ([Select]), its options' values
// and labels bounded as a choice and a title are. Their words are the page's,
// as a title is.
//
// # A person's hold on the wire
//
// A person may take a seat's browser from its agent, under a lease the seat's
// holder follows (internal/browser/control). Each poll's answer carries the
// hold the box is to keep the model off under ([Hold]), null while nobody
// holds it, and restated on every answer: the job, the lease's epoch, how long
// past the answer the box keeps it unless restated, and the engine's words to
// the model. It names no person and no instant of its own: the words do, as
// the seat's holder renders them, so the box formats nothing a person reads. A
// poll the holder cannot answer yet, not having read who controls the browser,
// is [ErrHoldUnread], since a null hold would release one the box keeps. The
// box's state reports its own word on its hold ([StateHold]): the job and
// epoch it holds under, and whether it waits for the model's running call, at
// most [ArmLimit], or holds ([HoldPhase]), a claim like the rest of the state.
// [ArmLimit], [MaxHoldWordsBytes], each sentence's bound, and [ClosingWords]
// decide both sides, as the screen's bounds do: config.json is rendered from
// them. A person hands the browser back with their word on what they did
// ([HandBackResult]) and a note of at most [MaxNoteChars] characters
// ([NoteOf]), which only the engine's words for the end carry to the box,
// fenced as theirs: the box reads no hand-back of its own.
//
// Each answer carries too the commands the hub queued for the box ([Command]),
// numbered from 1 a hub, and a cursor, which the relay's next poll names as
// its after ([PollQuery]) to pass every command up to it. A hub reads a
// missing after as 0, and a relay is to name one only to the hub whose answer
// gave it a cursor, since an older hub refuses a parameter it does not
// declare. The kinds are ended ([CommandKind]), how a person's control
// ended, in the engine's words for the model, which [ClosingWords] close once
// after every end the model is told of; told, that a run's wait for the
// hand-back told the model of the end at its epoch, so the box tells it no
// more; and batch, a person's input ([Batch], [Event]), which the box reads
// whole against this build's lists and bounds, or refuses as undeclared, and
// answers, never naming its words. A box of an older build skips a kind it
// does not read, and tells the model that end once more itself.
//
// A box's check-in names what its helper plays of a person's control
// ([Play]): hold, where its supervisor keeps the model off the browser while
// a person holds it, and batch, where it applies their input under that hold;
// a part a later build plays is dropped, the rest kept. It may name too the
// frame rates its relay takes a watch at, read as this build asks them,
// [WatchFPS] and [ControlFPS], each once, any other dropped. As
// a hold ends, the box reports it once through the bridge's outcome verb
// ([HoldReport]), under an id of its own, so a repeated post is one report:
// the origins its tabs committed to and the tabs opened and closed, how many
// calls of the model it refused and whether it cut one off, and how many hubs
// stated it, which the relay adds. It is the box's word, refused whole past
// any bound ([MaxOutcomeBytes] and its fellows) and never trimmed, so the box
// leaves tabs out to fit it, counting them; and the model is told those tabs
// with the ends, in [TabsWords] and its fellows.
//
// # A person's input
//
// A person who holds a seat's browser acts in it in batches ([Batch]): what
// their panel gathered in one window, numbered from 1 in each epoch of their
// control, each event one struct of every kind's members ([Event]), so a
// strict read refuses a member no kind declares. [CheckBatch] holds a batch to
// the lists and bounds the box reads it against, and both ends of the seat's
// holder's channel run it, the node serving the person before it asks and the
// holder before it queues. A refusal names the first fault's event by its
// index and the fault by a closed word ([BatchFault]), never what the event
// carried: a person's keys, text and choices are never quoted, logged or
// answered back. A select is answered with one value, as the popup select a
// box offers takes one. The holder takes [BatchRate] batches a second of a
// job, [BatchBurst] beside them, a retry paying as a batch. A batch carries
// how fast the person's earlier batches showed, as their panel measured them
// ([LatencySample]), at most [MaxLatencySamples], each within [MaxLatencyMS],
// which the holder keeps beside the box's tags for the hold's trace.
//
// The box answers each batch once through the bridge's outcome verb
// ([Outcome]): applied, refused at one event, those before it applied and a
// text refused part way saying how many of its characters it typed first, or
// out of order, none of it applied and the seq it expected named; with the text
// a copy read, at most [MaxTextChars] code points, the person's to see, which
// only a batch that applied something carries. It is a report, the box's word:
// a key this build does not declare is ignored, and one past any bound is
// refused whole ([ParseOutcome]). A box that does not play batch is sent none.
//
// # DevTools only through the artifact render's client
//
// DevTools is full control of a browser — its pages' script, storage and
// network — and a seat's executor holds a shell in its box (ADR-0066), so a
// browser there is the model's to drive. The engine therefore speaks DevTools
// through one client, the artifact render's
// (internal/artifactrender/internal/cdp), which drives a Chromium the operator
// runs, and Go's internal-package rule refuses every importer of it outside
// internal/artifactrender at compile time. So that no second client grows
// beside it, no Go file of the module names a DevTools method but those in
// that client's own directory, none beneath it (ADR-0165).
//
// TestNoGoFileButTheRendersClientNamesADevToolsMethod holds that. It reads
// every comment and every string and rune literal of the module's Go files,
// tests and generated files included and testdata aside; each run of string
// literals one expression joins by + read together, from the syntax tree, so
// that a parenthesised operand continues a run and a call's arguments never
// join the one around the call; and every value again with JSON's \u escapes
// decoded, since a name reaches a browser as JSON; and the string literals,
// not the comments, of every package of another module the module's builds
// and tests link (go list -deps -test), since a third-party DevTools client
// names its methods in strings. It fails on any command or event either
// pinned Chromium's own protocol describes (chromiumtest.Protocol): the names
// come from each pin, so the test spells none, and the floor's arm finds the
// names the newest has dropped. It is a tripwire on Go text, not a proof: a
// name built at run time — by Sprintf, Join, a constant joined to a literal,
// or a byte or rune slice — passes it, and so does every file that is not Go.
package browser
