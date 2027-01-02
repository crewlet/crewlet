// Package screen keeps a job's browser screen on the node holding its seat:
// the per-job hub ([Hub]) that takes what the job's relay in its box posts
// about the box's browser, on internal/browser's wire, keeps the newest of
// each, answers the relay's one held poll with whether anybody watches, and
// while somebody does, broadcasts it to the fleet ([Publisher]).
// internal/api/mcpbridge serves the routes the relay posts to and hands each
// post to the hub of the opening its token reaches; the hub decides what it
// takes. The path a box's screen takes to its seat's holder is recorded as
// ADR-0182.
//
// # One hub a bridge opening, memory only
//
// A hub lives as long as the bridge opening of a job whose launch asked for a
// browser: the opening's end closes it, whichever end it is, and a job opened
// again (a relaunch, a recovery, its seat moved to another node) gets a hub of
// its own. Nothing survives a hub. A new one starts empty under an id of its
// own, which every answer it gives its relay while it serves names, and a
// relay that sees the id change sends again what it holds that the hub has
// not answered, so nothing a hub keeps is written anywhere or needs anybody
// else to agree on it.
//
// A hub built for a launch WAITS until the job's ensure answers ready at or
// above internal/browser's floor ([Hub.Serve]), and the bridge answers every
// verb of a waiting hub as one of a job with no browser: what serves the box
// exists before the box can call, and a browser the launch withholds, or one
// below the floor, never serves. A job opened again from its record serves at
// once, the record saying its browser was ready ([HubOptions.Serving]).
//
// # The box can be anything
//
// The model holds a shell in its box, so any process there can post as the
// relay. So a hub charges every post to its limits before it reads a byte of
// it, reads it into internal/browser's closed values, refuses it whole past
// any bound, never decodes a frame past its header, and decides nothing from
// what the box says: a frame, a state or a check-in changes only what the hub
// would show or report, or hands its job's control, as a hold's report and a
// batch's outcome do alone. What it keeps is bounded by the wire's own bounds,
// one of each, and a refusal it logs names the verb and why, never the box's
// words.
//
// # The newest only
//
// A hub keeps the newest frame, the newest state and the newest check-in, and
// nothing older: a person is shown the browser as it is, and a relay that
// meets a new hub restates its newest unless that hub answered it, taking it
// or refusing it for good. A frame is kept only while somebody watches
// ([Hub.Watch]), since nothing else would read it.
//
// The box numbers its frames (seq) and its states (rev) under its
// supervisor's boot, 16 random hex digits, so two boots have no order: read
// as numbers or strings, every frame after a supervisor restart was either
// dropped as not newer or an earlier boot's replay taken as new. So a post of
// a boot the hub has not seen replaces the current boot, whose frame and
// state go with it, the supervisor having started again and numbered from
// one; a post of a boot it replaced is dropped, as is one of the current boot
// no newer than the newest it took. It remembers the last eight boots it
// replaced, more supervisor restarts than one job sees. A post dropped as
// stale is answered as a taken one: a reordered or retried post is no fault.
//
// # The limits
//
// A hub charges each post to [Limits], built once a node ([NewLimits]) and
// handed to every hub on it: internal/costlimit's limiters, the engine's one
// (ADR-0008), one a verb, each charge paid by the job's bucket, keyed by its
// launch so a job opened again keeps its own, and by the node's, which every
// job's hub on the node pays into. A refusal is internal/browser's TooFast,
// carrying the wait the refusing bucket gave, which the bridge answers as its
// Retry-After.
//
// A job's frames are held to twenty a second with a burst of four: twice the
// pace of a box a person drives (ten a second), the first frame showing each
// batch of theirs that draws sent at once, as a bucket rather than a least gap
// between frames, since frames bunch in transit and a gap would drop the newer
// of two. Its states and check-ins are held to
// internal/browser's ReportRate, ten a second, each with a burst of four, so
// a relay that meets a hub lacking both restates them and retries each; its
// outcomes to twice its batches (internal/browser's BatchRate and
// BatchBurst), so each batch is answered once and a refused post retried. A
// node's are two hundred a second with a burst of forty, each verb: ten times
// a job's frames, which the browser jobs one node's memory holds (a box's
// browser alone peaks near 600 MiB) never reach watched at two frames a
// second, while every box on the node together posts at most 100 MiB of frames
// a second into its hubs. How many browser jobs a node holds at once is
// production's to say; past this bound a relay waits out its 429.
//
// # The held poll and the watch
//
// A relay holds one poll at a time, naming the hub it last heard and the level
// of its last answer ([browser.PollQuery]). A poll naming another hub, a level
// below the hub's, or an after commands wait past, is answered at once; any
// other is held until the level moves. One poll is held a job: a newer one
// answers the held one, which is the answer a box that opened polls without
// limit gets, so it holds no more than one goroutine and relay stream on two
// nodes. The level rises with every change of whether anybody watches, so an
// answer lost on its way to the box is made good by the next poll, which names
// the level it last read. A person's hold on the browser is its job's
// control's (internal/browser/control), which the hub asks what each answer
// carries of it: a hub given one answers no poll until it has read the lease,
// and its level rises too whenever the control says that answer moved. Its
// close tells the control whether the run is over.
//
// Whether anybody watches is a lease a viewer's node renews ([Hub.Watch]),
// naming the people watching from it: each lives [WatchLapse] past its
// renewal, and the box's screen runs only while one lives. The hub lapses them
// on its own clock, one timer for the earliest. Past [MaxWatchNodes] nodes, a
// new one's lease replaces the lease nearest its lapse rather than being
// refused, since the screen is broadcast to every node following the job, so
// the node replaced loses only its people from the view until it renews. The
// view names each person once, whichever nodes watch for them, at most
// [MaxViewWatchers] of them and a count of the rest.
//
// A node's watches and unwatches cross the broker independently, so each
// carries the number its viewer drew as it decided it, and the hub applies one
// only where it is no older than the node's live lease, or than the node's
// unwatch, which it remembers for [WatchLapse] whether or not it dropped a
// lease: an ending viewer's unwatch never drops the lease a newer watch of
// its node took, and a watch its viewer gave up on, its first among them,
// takes no lease after the unwatch that followed it. A watch held back in
// transit past that memory keeps the screen on, listing the people it named,
// for at most [WatchLapse].
//
// # A watch is asked of the seat's holder
//
// A person's watch of a seat's browser, and a read of its state, are asked of
// the node holding the seat on a signed channel ([ViewChannel],
// internal/signedask), since that node carries a watch out: it has the box's
// browser show its screen to the fleet and lists the people watching. Each
// node answers on a subject of its own (internal/queue/topics'
// BrowserViewPrefix and the node's id), so only the holder verifies a request
// and remembers its id for the channel's allowance for two clocks
// ([ClockAllowance]), never every node of the fleet; of that node's processes
// only the incarnation the seat's lease names answers, and another answers
// moved ([ServeViews]). So a copy of a watch, an unwatch or a read changes
// nothing at any holder: the guard takes an id once, until the request's
// deadline and the allowance have passed, and a process started since the
// request was sent, its guard empty, is another incarnation, which answers
// moved before any hub is asked. A viewer's node asks through
// internal/browser/holderask, within the fleet's read budget.
//
// The server finds the job's hub through the bridge's own verdict on the job's
// opening ([Openings]), the rule every box call is routed by, never a registry
// of hubs beside it: a node that has not finished taking the seat, or has
// released it, answers moved; one holding the seat and no opening of the job,
// not_running; an opening serving no browser, no_screen. A request is read
// whole or not at all: one carrying a member this build does not declare is
// answered undeclared, naming it, one past a bound invalid, and neither
// changes anything. A request whose asker's wait was spent before it could be
// answered (signedask.Due) is answered busy and changes nothing either. A
// watch takes the asking node's lease, naming its people, an unwatch drops it,
// each under the number its viewer drew, and one older than its node's live
// lease, or than its unwatch while the hub remembers it, is answered overtaken
// ([Hub.Watch]); a read takes nothing. The reply carries the hub's id and its
// count of what it broadcast, with the view and the frame as of that count
// where the asker lacks them, the frame to a watch alone; a read's view has no
// tabs, dialogs, select, file chooser, boot or rev, so the page's words cross
// the fleet only for a watch. A reply is signed and not encrypted, so whatever
// the broker admits can read the page a watch's reply carries, as it can the
// broadcast. A reply carrying a frame, or a watch's view, holds its
// weight of the node's answer budget (internal/queue) until it is written,
// and a watch whose reply the budget does not admit within its share of the
// asker's wait, counted from the request's arrival (sandbox.ShareLeft), is
// answered busy, its lease renewed. The server answers from memory and never
// waits on the box.
//
// # What leaves the holder
//
// While a lease lives, the hub broadcasts its job's screen on the job's own
// live subject (internal/queue/topics' BrowserLive), every node following the
// job listening, the holder's own included: the newest frame and the view
// ([View]), each in a message sealed one way under [FrameChannel], so a forged
// one cannot show a person a page the box never showed, and not encrypted, so
// whatever the broker admits can read the pages a watched browser shows, as it
// can the state logs' records. Nothing is broadcast while nobody watches. The view
// names who controls the browser, as the job's control shows it, and whether
// the hub serves control at all; the query and a stream mark the person asking
// among its holder, as among its watchers.
//
// A watched hub's sender, one goroutine its node's publisher counts, takes the
// newest view and frame as it sends them, so a broker that lags costs older
// frames, never the box's post, answered as the hub keeps the frame. A frame
// that replaces one nobody was handed lists its batches too
// (browser.BatchTag.After). Each message is numbered as it is sent, from one,
// so a gap a follower hears is a message lost, never one the hub replaced. A
// view is sent where it differs from the last one sent, when the relay was
// last heard aside, which moves on every post and poll; past [RelaySilent]
// with nothing heard the view says so, counted from the hub's start for a
// relay never heard.
//
// A hub closed while watched, its opening ended by its job's collection, its
// run's ending, a recovery, a relaunch or its seat's release, broadcasts
// `closed` once, so each follower asks again as soon as its pace allows rather
// than at its next renewal. The hub hands it to its sender and never waits on
// the broker. A node's teardown releases its seats, closing their hubs, before
// it closes the publisher ([Publisher.Close]), which sends every `closed` a
// sender still holds before it cancels any.
//
// # A viewer's node follows each job once
//
// Every stream of one job a viewer's node serves is fed by one follower
// ([Followers]): one subscription to the job's live subject, made before it
// first asks, and one renewal at a time, the first at once, then every ten
// seconds while the holder's replies take a lease, and from a second after the
// last began, doubling to ten, after a reply that took none or a busy one, or
// a launch still starting. A hub's `closed`, another hub's message or a gap in
// the numbers brings the next renewal forward to a second after the last began
// and starts the doubling again, so sustained wakes hold a follower at one ask
// a second. Whichever of its followers asks, across successive followers of a
// launch as within one, a node asks a launch's holder at most once a second
// ([renewFloor]), an unwatch waiting its turn, never dropped: the holder keeps
// at most 7,200 of a viewer node's watch and unwatch ids a launch for the two
// hours it keeps each ([ClockAllowance]), 720 at the renewals' pace, and with
// the reads' 720 at their pace ([readReuse]) 7,920. A renewal reads the run's
// record, again where the holder answers that it serves no screen for the job,
// and names the node's people, at most [MaxNodeWatchers] and a count of the
// rest. A watch names at least one, since one naming nobody would have the
// hub take a lease and the box capture for nobody: a watch whose people all
// left while it waited its turn is not asked, and its turn goes back to the
// pace, which bounds asks, not turns, so the unwatch the follower then owes,
// where a watch went out since its last unwatch, takes it at once, and a
// follower owing none asks nothing. Each watch and unwatch carries the number
// its node drew, one above the last, counted from the wall clock's nanoseconds
// as the node's followers started, which the hub orders them by: an unwatch's
// as it was decided and a watch's as it goes out, so a watch overtakes any
// unwatch of the launch decided while it waited its turn. The follower takes
// only the hub its newest reply named and only what is newer than what it took
// of each kind: a reply states what its hub held as of its number, so nothing
// numbered at or below it is newer, carried or not. It keeps, until a reply
// names it, the newest of each kind of a hub none has named, so nothing sent
// between a reply's making and its arrival is lost. A copy of a message
// replayed shows nothing, nor does one of a version this build does not read.
//
// Only the run's record ends a stream ([Ended]): not_running, or no_browser
// where the launch's browser turned out none, withheld or below the floor,
// each end carrying the refusal a watch of that record meets before any
// stream. A run whose ending is decided ends it not_running, naming
// [StatusEnded], at the first renewal after the decision, which its hub's
// `closed` brings forward: a stop or a loss closes the job's opening, and its
// hub, before the job is over, and its record says running until it is, beside
// which the holder's not_running would read as a relay not yet heard. A box
// the record keeps ends nothing: a collection claims the run before it reads
// the box, and pauses the box before it stamps the pause, so its claim shows
// box_paused, as the stamp and a park do, until the record names the next
// launch or releases the box, the run's ending is decided, or no record is
// left. A job lost with a box nothing reads again
// ([sandbox.LossCause.LeavesBox]) keeps none, its round going on in a box of
// its own, so its claim ends the stream not_running, resumed: box_paused would
// say it keeps a box that is gone, or that nothing reads. So a holder serving
// no screen for the job is believed only where the record, read again, still
// leaves the outcome to it: a stop's or a loss's ending is decided, and a
// collection's claim made, before the opening closes, so a renewal that read
// the record before and asked after shows what the record says by then,
// helper_silent only for a claim already handed back, which runs the job
// again. A claim handed back shows nothing the holder said before it: the
// streams keep what they were shown until the holder is heard again. A
// holder's silence, a seat moving and a relay gone quiet each show an outcome
// and end nothing. A watch is judged first ([Followers.Admit]), reading and
// starting nothing, and one the record gives nothing to stream is refused
// there by the same judge ([Unwatchable]); only the [Admission] it makes
// starts the stream ([Followers.Watch]), so a watch can be recorded before the
// holder is asked or anybody is named to it. A person's fifth stream of a job
// on a node supersedes their oldest ([MaxStreamsPerPerson]). The job's last
// stream to close has its follower unwatch, its turn allowing, where a watch
// went out since its last unwatch, answered or not, and the follower stays the
// job's until it has, so a stream opened meanwhile rejoins it rather than
// starting another: one that joins before the unwatch's ask began, while a
// renewal is out or the unwatch waits its turn, asks nothing until the next
// renewal, and one that joins once it began has the follower renew at once,
// its turn allowing, since the unwatch may have landed; a stream opened once
// the follower went starts another. A drain ends every stream draining and
// unwatches; a follower that cannot listen ends its streams failed. A stream
// holds its newest view and frame, a newer replacing one unsent, so a reader
// that lags is handed the newest, never a backlog, the view first. The
// follower hands a stream what it takes at once, a reply's view and frame and
// what it heard of the reply's hub before it, in one hand, as it hands a
// joining stream the view and frame the job's streams show, so a reader never
// takes a frame before the view that came with it. Its view tells its person
// what the query would ([tell]), naming nobody by id, with the page as the box
// last reported it ([StreamView]): the hub's account of the box, who controls
// the browser and the file chooser and select a hold lists among it, comes
// only beside the hub's own ready or helper_silent, never beside an outcome
// the record decides, a park's included, which ends a person's hold, nor a
// holder silent or serving no screen.
//
// # The query carries no page words
//
// What a person reading a run is told of its browser ([Status], [Reader]) is
// judged first from the run's record, the one the API's decision read, by the
// judge the followers share: no record, one naming another launch, or one
// whose ending is decided is not_running; a launch still starting, launching;
// a browser none, withheld or ready below the floor
// ([browser.MinChromiumMajor]) says so; a box the record keeps is box_paused
// whatever the run's status, so a run its collection claimed, or one parked on
// a question, reads box_paused, not gone; any other status than running is
// not_running. Only a running record whose browser relays its screen is asked
// of the seat's holder, in read mode, which takes no lease and carries no
// frame and no word of the page. A holder that does not answer within the
// fleet's read budget, a busy one or one of another build included, is
// owner_silent, naming its node; one holding the seat and serving no screen
// for a job the record says runs is helper_silent, its relay not yet heard.
//
// A node's reads of one launch share one ask, and what it heard for
// [readReuse], or until a gesture there changes its control ([Reader.Forget]).
// The ask runs apart from every reader, within the fleet's read budget, so a
// reader that leaves stops waiting and the ask goes on for the others, and a
// reader whose context has ended starts none: however many people read a
// launch from one node, and whatever they do, the node asks its holder at most
// once every ten seconds, 720 ids over [ClockAllowance], and once more a
// change a gesture there stored.
package screen
