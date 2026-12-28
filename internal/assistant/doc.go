// Package assistant is the Dashboard Assistant's orchestrator: a person's
// question, answered by a model through the engine's own tool loop, with every
// read made as that person and every change prepared for them to approve.
//
// # It acts as the person and is nobody of its own (ADR-0050)
//
// The assistant has no identity in product data. It is not a seat: it holds
// no lease, has no roster entry and is charged to no work item, so none of the agent runtime's turn machinery is used (internal/agent's
// turn, runner, ledgers, prefetch and turn context). It is a new caller of
// internal/agent/toolloop with a Surface of its own, over the curated
// catalogue (internal/assistant/catalog), whose every call is an ordinary
// request through the API's one handler chain (internal/assistant/exec),
// carrying a grant derived from the person's live session that the guard
// re-composes into that person, from their identity rows, on every request.
//
// So no component on this path holds a credential that opens product data.
// What this package holds is an exec.Grant for at most one turn, which it can
// name and time but never present: internal/api/auth mints it, keeps its
// token and is the only sender. A parked turn holds none; the approval that
// resumes it derives a new one from the approving request.
//
// # What it never imports, and the walk that holds it
//
// No package under internal/assistant imports the store, the state-log
// framework, the fleet's secrets, any domain's writer or reader other than its
// own (internal/assistantdomain), the operator surface, the question registry,
// the tool registry, the builtins, the MCP bridge (which acts as a seat), the
// agent turn context (whose principal falls back to a seat's), the credential
// owner (internal/api/auth) or the engine. The import walk in this package's
// tests fails the build on any of them, directly or through any package
// between.
//
// # Starting a turn
//
// [Service] starts a turn only once the person may use the assistant
// (iam.SignedInPerson, the predicate the guard derives grants by), their load
// allows another (two running, twenty a minute), the company's windows have
// room (toolloop.Refusal on the turn's meter, before any round) and the model
// chain resolves. The same key is the same turn ([TurnID], derived from the
// request's scoped Idempotency-Key), and a grant no runner takes is revoked on
// the way out. A failure of its records, counter or authority table is that
// store's own error, which the HTTP surface tells as a condition or a fault; a
// write of unknown outcome is returned as one. [Unavailable] is kept for its
// own reasons (no chain it can build, a node shutting down, a runner it cannot
// reach) and carries no wait.
//
// # The prompt and the surface
//
// The prompt is built in cache order (prompt.go): rules stamped
// [PromptVersion], provenance.StandingInstruction, the company clock, the
// person and the apps they hold, the company's and the person's
// instructions on how to write, fenced below every rule as their writers'
// (they shape tone, length and layout, never what a turn may do), the history
// window with cards as one-line summaries, then the ledger and the question
// after the page context, fenced as page_context. The surface refuses an identity argument or one its schema does
// not declare before anything is sent, holds every request to a route its tool
// declares, sends only through the dispatcher on the turn's read grant,
// redacts an answer before it is carded, and fences and cuts what the model
// reads to 16 KiB. A write offers itself only where a Proposer is wired, and a
// 401 on the turn's own grant ends the turn grant_ended.
//
// # Segments, resume and stop
//
// A segment ends parked, completed, stopped, failed or out of budget, recorded
// through the consumer-defined Records (the engine adapts the domain's writer,
// deriving every operation from the gesture's key), streamed through live and
// audited as assistant_turn_completed. The package is the approval path's
// approval.Turns: Resume takes a parked loop back up on the deciding request's
// own grant, answering the suspended call with what became of the proposal
// (the engine's words, the route's answer fenced as an API answer, a page's
// report fenced as the page's). Each taints the resumed segment as a step's
// read does, beside the taint the park kept, and the proposal card is updated
// in place by its first card id. A screen read (catalog.ReadScreenTool) parks
// too: its action is sent only once the park lands, and the page's report,
// carrying the screen as it is now, resumes the turn with no card. Emit
// streams a page action to a turn that stays parked. A Stop of a parked turn declines what it waits on through
// approval.DeclineTurn, bound with BindDecliner because the approver is built
// over the service, under the Stop's own key; Stop decides from the turn's
// record before a local runner, since a runner that just parked is still
// tearing down. Render is the compliance read's rendering, the owner's own
// rule.
//
// The answer streams: every round is asked to stream, settled lines are drawn
// as written, and each change is one llm.Reconcile of the drawn text against
// what the drawer should hold.
//
// # Across a fleet
//
// fleet.go is the running node's half of live's channels (ReplayHere,
// StopHere, each refusing a person the turn is not for); FleetRemote hands it
// the fleet half, answering another person's turn as not found. A stream of a
// turn whose runner is gone closes it interrupted under an operation every node
// derives alike, so of two nodes noticing one records it. A person's turn
// starts are counted on the fleet's counter (TurnRate) beside the node's own
// rate, which holds them while the counter cannot be read. A segment is
// numbered after the newest seq the fleet holds and never below the parked
// record's, and a stream is answered by the node holding the frames its client
// has not drawn. Frames a log no longer holds are answered by a snapshot read
// from that one turn's records, one frame cut to wire.FrameMaxBytes
// (snapshot.go) like every other, so a peer's replay page always fits the
// broker.
//
// # A turn's end is settled
//
// settle.go retries the runner's close under the same operation until it lands,
// the turn is found already ended or its conversation is gone, within the frame
// log's retention. An interrupted close that did not land is the stream's
// error, never an interrupted the record does not say. Everything a resume can
// fail on is read before its resume record lands.
//
// # One model, and the API as its read surface (ADR-0163)
//
// Ask Crewlet runs on the one entry `assistant.model` names, under bounds that
// are constants, as a helper's run: the harness's own web and local tools are
// turned off when the engine builds it, whatever the entry says. It reads
// through the generic read of the API's own routes, and the web only through
// the engine, at addresses the conversation was given, never from a list of hosts
// (ADR-0151). The images a question carries are handed to the model beside its
// prompt, where its harness takes them.
//
// # The turn's box (ADR-3944, ADR-3957)
//
// Where the node makes one, each run of the turn's model goes into a container or a
// pod of its own with the harness's shell and files, closed to everything but that
// model and the turn's tools. The engine makes it, or runs the harness on the host as
// ever, and tells the model which through [Box]. A box is only a place to work:
// the grant, the fence, the taint and the approval are what they are without one,
// since nothing in it reaches Crewlet but the same tools. It is the turn's own run,
// where the deep work of ADR-0054 was a second one beside it.
//
// box.go is what goes in and out: an answer too long for the model, as a file it can
// search, and the harness's own calls, as steps (own_box). boxfiles.go is what
// waits from one answer to the next, in this process's memory for an hour. It
// taints the turn that begins with it as it tainted the one that left it, is not
// given back once an app it was read through is lost, and is not kept at all from
// a turn that read a web page, whose rule ([turn.onSubject]) would else hold the
// next question for a file its model may never open.
//
// # Whose work a request is (ADR-3868)
//
// One question decides, and stands in every prompt but a plan step's run
// ([scopeBlock]): who knows enough to do it well. Crewlet itself, what the
// records say and a change the person described in full are the turn's own; the
// rest is the agent's or the colleague's whose work it is. No list of cases
// stands beside the question, which would be wrong about the first request
// nobody thought of.
//
// The chat goes on with them: a direct message from the person
// (`hand_over_chat`), whose receipt opens that conversation in the tab it was
// approved in ([wire.Receipt.Open]). A turn not offered that proposes a task
// that is theirs to answer ([handOverTool]), the order the dashboard's own
// Message on a seat takes.
//
// # A write is a proposal
//
// A write tool's call is never sent by the turn. It becomes a proposal
// rendered from a server-side preview and bound to its digest and the object's
// revision (internal/assistant/proposal), the loop suspends with the call
// unanswered, and only the person's approval, made from their own browser,
// sends it, once (ADR-0051).
//
// # A place opens by itself only when the person asked
//
// An open in app card is marked asked ([askedToOpen]) only when the turn's own
// question, the person's words, both asks to go somewhere ("open", "go to",
// and for a setup page "connect") and names the place the link opens; the
// page context, a read's answer and the model's call never count. One card
// per answer at most, and the drawer opens it only in the tab that asked.
//
// # A plan step in the person's desktop browser (ADR-0186)
//
// A turn the plan's own request bound to one outside plan step works it in
// the desktop app's browser through the browser tools, offered on that turn
// alone (browser.go), and only on a plan the person started with Let Ask
// Crewlet do it (a mode move, [plan.Choose]). The person's own typed question
// asking it done makes that move as the plan is drawn (planrun.go: run on
// start_plan or start_setup_plan), once per question ([turn.claimStart]),
// from the desktop app on a turn no outside text reached, never on a plan's
// own question, a question a card offered ([suggested]), a bound run, a brief
// or a resumed segment (the turn's typed). A goal plan's outside step is a
// vendor's page or one site the person's own words name, held to
// browser_open's site rule (siteOf) and, after outside text, to the site
// alone (binder.Site). The engine binds the step, its sites and its
// first page from the plan as the person reads it; each call is
// a browser-scope proposal the turn approves itself and sends to the tab
// holding the scope once parked, claimed once within
// [proposal.BrowserClaimWindow], and resumed by the tab's report, the page
// fenced as a browser page at external trust. A file the
// step downloads reaches the model by name only. The turn's record names its
// plan step, so the drawer draws the run inside it; browser_end's outcome
// (done, not done or already so, on the step's own goal) is recorded on the
// plan's state once validated (settleRun: a step that brings a file is decided
// by whether one came), and an answer that leaves the step open is sent back
// once (reviewBrowser). A goal plan's run may adjust the rest of its plan
// (adjust_plan, [plan.Adjust]), recorded as a revision is. A plan stopped or
// switched to Walk me through it ends its run in progress (endRuns), and a
// segment that resumes on it anyway is offered no browser (runOver). The model
// is told what a running plan is doing or waiting for ([plan.Next]), never a
// press the card does not show, and a key a step downloaded is saved by the
// dashboard alone: no tool, field or route here reaches it.
//
// A done step is made current again by the plan's reopen move ([plan.Reopen]),
// the person's "Do it again" or the model's plan_reopen on a question whose
// turn has read no outside text and is told no plan that outside text shaped
// (reopenPlanStep), through one path (movePlan). The person's other presses
// are made from the chat with plan_move under the same gate ([reachOf],
// movedByPerson), plus the press's own refusals there (chatRefusal). Once
// outside text reached the conversation or shaped the plan, the person's
// typed words make only the same plan's moves: go on with, check or stop the
// plan they started, never a step that waits for their press
// ([samePlanRefusal]). A
// question the plan asked (a run, or a plan_step question) is recorded with
// its step on the turn and told to later turns as the plan's (plansOwn), so it
// never moves the plan. Each press that asks for a step again is counted on
// the plan, and a run ends stamped with the count ([plan.PressedSinceRun]),
// which is how a press from the chat reaches the tab's runner.
//
// # A site the person allows, outside a plan step (ADR-0187)
//
// A question from the desktop app whose browser takes a site is offered
// browser_open, never on a turn a plan step bound and never again in a turn
// after the person said no or left the question to close: the address's form
// is held to a site's public name ([catalog.OpenURL], never the engine's own
// host however written, [catalog.HostKey], an artifact's host included), the
// call parks the turn on the app's browser.request,
// and the person's answer in the app is the gate. A tainted turn asks only
// for a site the person's own words name ([catalog.NamedSite]), and its
// request is marked untrusted ([catalog.Untrusted]), so the app asks even for
// a site the person always allows. An allowed scope on the very site asked for binds the
// rest of the turn (openedScope) under a plan step's rules, with no plan to
// record on.
//
// A desktop question's browser context (admitBrowser) names the site in front
// as a HostKey, never a local, numeric or own host; the page the person's
// chip adds is bare of query and fragment, fenced at external trust, and
// taints the turn from its first round. browser_use_tab asks for the tab in
// front with no address and binds the turn as browser_open does (usedTab
// binds only a public, non-own site); the app asks once per tab and site for
// a tab the person opened (not again there, untrusted or not), which "Always
// allow" never covers. Where the app names its tabs, a run names each by the
// engine's handle (runTabs, t1 to t8), a value read in another tab carries
// the engine's record of that read (catalog.InTab), each tab keeps its newest
// read across parks (spentReads), and an act the browser never confirmed
// holds later acts until a read of its tab, or a list of the tabs without it
// (runTabs.gone).
//
// # The active plan
//
// A conversation's active plan is the plan of its newest plan card
// ([plan.Active]). Each question reads it as it stands now (planNow): the
// model is told the current step and its button in the card's own words, a
// link that step already carries is answered without a card, and only that
// plan's steps are worked in the browser.
//
// # What a turn knows of its conversation
//
// A turn is handed the history window ([historyWindow]): the last
// [HistoryMessages] of the person's and Ask Crewlet's messages, a plan step's
// run counting against none of them and only its newest [HistoryRunMessages]
// riding along. The summary folds the older exchanges, never a run's words,
// which were written after a page's text. Each answer records the outside
// source its turn had read, and an answer so marked, or a run's words, in the
// window or folded into the summary labels the turn at its start
// ([historyTaint]), so every gate that holds a move to the person's own words
// reads it as it reads the turn's own reads. Beside the question, the ledger
// ([ledgerOf]) tells the engine's own record of the conversation, newest first
// within [LedgerEvents] and [LedgerBytes], counting what it leaves out and
// what the reader may no longer read: each change proposed and how it ended,
// each plan drawn and revised by step, each run's start and end with the
// outcome the plan recorded, and each check, never the model's prose. A plan
// or a change written after outside text is named by its id or its tool
// alone, and any other title is held to an allowlist that cannot close its
// quotes. What
// came before the window is read back with read_conversation (recall.go):
// this conversation alone, as its owner may be shown it, each message fenced
// by its writer, and Ask Crewlet's earlier answers as outside text from what
// their turn read, so reading them taints the turn as that read would. A plan
// step's run is offered no recall.
//
// # The web, only through the engine (ADR-0163)
//
// A turn reads the web only through the engine's own reads, at addresses the
// turn saw from somebody other than the model; the harness's own web tools
// stay denied. Once a turn has read a page (a web page, or one in the
// person's browser), every change it proposes for the rest of the turn, its
// resumed segments included, stays on the person's subject and names the
// page, whatever outside answer it reads after. So the page read is a fact of
// the turn kept apart from the newest outside source ([turn.pageRead]), which
// a later read replaces.
package assistant
