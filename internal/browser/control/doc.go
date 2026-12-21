// Package control follows a person's control of a seat's browser on the node
// holding the seat, and tells each job's hub what its box is to hold and be
// told: the node's one watch of coord's control class ([Controls]) and each
// job's control ([Job]), which internal/browser/screen's hub asks what each
// poll's answer carries of the hold and its commands, and hands what the box
// says of it. The hub keeps the relay's verbs, the poll and the view, and
// decides nothing about a person's control; a job reads nothing of the hub but
// what it is handed, and calls it back only through the wake it is given. A
// person's hand-back reaches a job's control from the node serving them on a
// signed channel of the package's own ([ServeInputs], [Inputs]), and a run
// waits for one through it ([Job.Wait]). The lease class is coord's and the
// wire internal/browser's. ADR-0191 records the decision.
//
// # One class watch a node
//
// A node watches the class once for every job it holds, and each write's
// launch wakes that launch's jobs to read their lease again: the watch is a
// hint, never an answer, and routes nothing. It hears only what is written
// after it begins, so every watch and rewatch that begins is followed by a
// read of every job's lease, and a job registers before its first read, which
// no write can then slip past. A watch that ends is begun again 100 ms later,
// doubling to 5 s, jittered a fifth, while each ends within 5 s of beginning:
// one that lasted that long had not failed, and starts the pace over. A read
// that fails is asked again at that pace, the store that failed it being the
// one the watch waits on.
//
// # The store's word, for one TTL
//
// Whether a lease is live is the store's word alone. A read is dated when it
// was asked, never when it answered, and is that word for one TTL
// ([coord.BrowserControlTTL]): a lease read live lapses no later unless
// renewed, and a renewal is a write the watch hears. So a job reads a live
// lease again one TTL after the read that found it, a lapse being no write,
// and once a TTL has passed with no read landed, the reads since failed,
// still in flight or only just asked, the lease is unread: the job states no
// hold and ends nothing until a read lands. Restating the last good read
// through an outage would hold the agent off a browser the store let go, and
// stating an end would tell it what nobody knows. A read that found nothing
// live holds until the next lands, a lease coming alive being a write the
// watch hears.
//
// A lease turning unread is no failure: the read it asks is merely due. A job
// none of whose reads has landed for a TTL from when it came to want one, its
// first among them, logs once at warning that the store is unreadable, and at
// info once one lands.
//
// Before its first read a job states nothing ([browser.ErrHoldUnread]), so its
// hub holds every poll and the bridge answers 503: a null hold would release
// one the box may carry from the seat's last holder. A job whose node opens it
// while the store cannot be read serves no screen until it can. A node whose
// store offers no control class builds no Controls, and its hubs serve their
// screens and no control.
//
// # The hold and its ends
//
// A live lease is restated on every poll's answer, and a job wakes its hub,
// raising the level, whenever the answer moves: a read landing, the lease
// turning unread, an end. A renewal moves nothing. The box's word on its hold
// is its claim, counted only for the job's launch and the epoch the job read
// live: [browser.IdleLimit] after the box first says it holds, or after the
// newest batch the job queued since, by this node's clock, the job ends the
// lease idle, a compare-and-set at the epoch for the owner it read, so a seat
// move or a recovery counts afresh. A hub's close tells its job whether the run
// is over: a run's end hands the tenure the job last read live to the node,
// which outlives the job and asks the store to end it job_ended for up to a
// TTL, past which the lease is left to lapse; a seat leaving leaves the lease
// to the next holder.
//
// # The commands
//
// A job queues an ended for every end it reads of a tenure it read live, the
// end's words below (internal/browser's Command), once an epoch, since no
// later read finds it live again. An end read while the last live read's word
// holds, as a write the watch hears is, is queued in the move that drops its
// hold, so the answer releasing the hold carries its words. A lease whose word
// runs out first, at every lapse, which no write announces, and through an
// outage, is released unread with none, and its ended follows once a read
// finds how it ended: by then the box has let the hold go, keeping the end in
// the hold's own words until the engine's come, and a model told those
// already is told the engine's too. A tenure that began and ended between two
// reads held no box, and is told nothing; a run's end has no words.
//
// Commands are numbered from 1 a job and wait until a poll's after, the cursor
// the relay last handed on, passes them; the hub reads a poll naming another
// hub from the first still waiting. At most [coord.MaxBrowserControlEnds] ended
// wait, the newest, none refused: the box keeps no more untold; and as many
// told, which a wait queues (below). An answer carries every waiting command in
// order that fits the room its hub leaves within [browser.MaxPollAnswerBytes],
// what the hold and the cursor add counted, and the first always; no count of
// its own, since one under the queue's only splits a drain over more round
// trips. Its cursor is the last carried, or the newest numbered where none
// waits.
//
// # What a view shows
//
// A job's view of a person's control ([View]) is what its hub's view carries
// between nodes: nothing until a check-in names the hold among what the box
// plays, kept for the job's life, since a launch's helper never changes and
// the relay's own check-in, its supervisor absent, names none, so a take can
// tell a box not yet heard from one that cannot hold; free with no live
// tenure, or none the store's word covers, never held on a spent read; held
// only where the newest state says the box holds the live epoch of this job
// and its relay is heard; taking otherwise. Its owner crosses between nodes
// alone, so the node asking marks its reader.
//
// # The hold's report and trace
//
// Every tenure a job reads live goes on its run's record as the job first
// reads it live, and is completed there as the job reads its end, a run's end
// included, through the node's [HoldBook], each write asked again at the pace
// for up to a TTL: a collection reads the record before the job's opening
// closes, so a hold live at the job's end is on it, open. So is every end the
// lease's record carries that the job never read live, as one that came
// between a seat's move and the next job's first read, or under a node of an
// older build: left open, the review would read it as lasting until the job
// ended. The record keeps one entry an epoch, so a write again changes nothing.
//
// Every tenure a job read live and then read ended is traced once, in the
// node's [HoldBook], from this node: who held it, from when to when and how it
// ended, the store's word; when the box first told this node it held it, by
// its clock; whether the job's model connection was checked in throughout,
// from the newest check-in as the job first read the tenure live, or the
// first after where none had come, as after a seat move or a recovery, no
// check-in yet being no word on it; and the box's report (internal/browser's
// HoldReport), its claim, which the hub hands the job, each once by its id.
// The trace waits for that report up to [HoldReportWait], one poll's hold,
// within which the box hears of the end, and goes without it past that; a
// report that came before the end was read goes with it at once, unless the
// box keeps the hold again, placed after its own lapsed, whose report the
// trace then waits for, the two merged; and one of no tenure traced is
// dropped. A run's end traces the tenure it ends at once, as the store
// answered the end; a seat leaving leaves it to the next job, and an end
// before that job's first read, like any no read could tell, is untraced, as
// it is untold.
//
// # The words
//
// A hold carries the engine's sentences to the model: for a call refused while
// held, for one stopped at [browser.ArmLimit], and for an end the box never
// heard, true of a lapse and of a run's end alike. Each names the holder by
// their seat's handle, neutralised under the job's session fence so no name
// can open or close a fence the session's tools answer in, and the instant
// they took the browser in hours and minutes, UTC: the store's instant, which
// every reader shows alike. The box renders none of them, so a sentence is
// written once, and refuses one past [browser.MaxHoldWordsBytes], which the
// engine's longest stays well inside.
//
// The words of an end say who had the browser, from when to when, both the
// store's instants, and how it ended: each end of coord's closed list in words
// of its own, a hand-back as handed back and a lapse as Crewlet no longer
// hearing from them, and an end a later build writes without them. A run's
// end has no words, its job's model being gone. A hand-back the job's own
// write ended says too what the person said they did, as their word, and
// gives their note after it in one fence under the session's token, labelled
// by the hosted rule: a person's words on a surface the engine hosts, read at
// colleague trust and naming them.
//
// # A hand-back is asked of the seat's holder
//
// A person hands a seat's browser back through the node serving them, which
// asks the node holding the seat on the input channel ([InputChannel]): signed
// with the fleet's keys and read whole, a member this build does not declare
// answered undeclared, and leaving out every member its kind does not use, so
// an older holder reads a newer node's request of a kind it knows. Only the
// incarnation the seat's lease names answers, another answering moved, which
// the asker follows to each incarnation the lease names next, all within
// [browser.InputBudget]; that one carries it out only through the control of
// the job its bridge's opening holds, giving the store its share of the
// asker's wait. Each id is taken once, and a replay is a compare-and-set at
// its epoch for its owner, ending at most the tenure that owner asked to hand
// back.
//
// A job hands back only the tenure its last read found live as the request's
// owner's: never on a read past its word, nor while another hand-back of it is
// being written, and an epoch newer than its reads is answered unavailable and
// read. It writes the end handed_back before anything is queued, and only
// where that write answered true keeps what the person said: their result and
// note told with the end in the move that drops the hold, the result on the
// run's record and both on the trace, the note on no other record. A read
// landing while the write is out is left to the one asked once it answers, so
// the end is told once; a write that answered false or failed keeps neither,
// the end told as a read finds it, one that failed answered unsettled, since
// it may have landed; and a read finding live an epoch the job handed back is
// older than that write, and not believed. The asking node answers its person
// by what the holder said, and where no holder is heard carrying it out, an
// unsettled one among them, ends the tenure itself, the note reaching nobody.
//
// # A run waits for a hand-back
//
// A run's wait_for_browser waits through [Job.Wait] (internal/agent/builtin),
// for a bound inside the tightest clock a call runs under. Every end a job
// queues words for stays untold until a wait answers it, the newest
// [coord.MaxBrowserControlEnds] as the box keeps its own, a hand-back's note
// with it: a wait answers them all at once, oldest first, each once its trace
// is published, with the box's report or at [HoldReportWait] without it, so
// the tabs a person opened and closed are told where the box reported them in
// time. Otherwise it waits for the live hold's end, or for the next hold to
// begin and end, and at its bound answers still_held where a hold lives,
// not_taken where none does, and unavailable while the lease is unread, since
// unknown is no end. Past its bound it answers the ends ready before the first
// that is not, leaving the rest to the next wait, so holds that keep ending
// under it keep it no more than HoldReportWait past the bound. A job closed
// under a wait answers its untold ends, or unavailable. A nil job, its node
// following no control, answers at once that nobody can take the browser, and
// so does a job whose box cannot hold, once no end is untold: its newest
// check-in says the box's supervisor answers, and none named the hold among
// what it plays, which a take refuses as the box's, a launch's helper never
// changing; a wait in hand is answered as such a check-in comes. The engine
// answers so without asking the job where its hub never serves, its browser
// withheld or below the live view's floor: the launch tells the hub before the
// job starts, so one not serving as its run waits never will. So a wait says
// nobody can take the browser only where no read offers anybody a take of it
// (internal/browser/screen's Status.Takable): its hub tells no control, or its
// record decides the outcome. Where a read may yet offer one, as before the
// box's first check-in, it waits.
//
// The untold ends are the job's own: an end an earlier launch's job queued, as
// before a park or a relaunch, or an earlier opening's, as before a seat move
// or a recovery, no wait of this job answers; the box tells it at the model's
// next browser call, where the box kept it.
//
// A wait queues told for each end it answers before it answers, so the box
// drops that end rather than tell it at the model's next browser call; a call
// that reaches the box before the told is refused once all the same, and a box
// of an older build skips the kind and tells it again. A job cannot see the
// box tell an end at a call, so a wait after that answers it once more, its
// times saying when it was.
//
// # A person's input on the seat's holder
//
// A person who holds a seat's browser acts in it through the hand-back's
// channel, a batch at a time ([Job.Batch]), the latency samples their panel
// hands on beside it kept for the hold's trace (below), and the job plays it
// in one order. Owner: the tenure its last read found live is the request's
// owner's at its epoch, else control_not_held, and unavailable while that read
// is unread or spent. Bucket: browser.BatchRate a second of the job, the node's
// 200 beside, else too_fast with the wait; a retry pays as a batch, so the
// bucket bounds what a panel sends, answered or not. Record: a batch of an
// epoch and seq already queued is answered from its record, or joins its wait
// while its command waits, before the phase is read, since a retry may cross
// the box arming again; one whose command a poll passed and whose outcome never
// came is queued again through the steps below, one copy waiting at most; so a
// person's retry is applied once. Phase: queued only once the box says it holds
// the epoch, else control_arming. Plays: a box whose helper's check-in names no
// batch is control_unavailable, its helper the launch's; before the helper's
// first, as after a seat move whose state lands first, unavailable, the relay's
// own naming nothing. Fresh: queued only on a read of the lease asked within
// coord.BrowserControlRenewEvery, the read each renewal's write wakes keeping
// it that fresh while renewals come, so a tenure ended by a write the job never
// heard stops its input within one renewal period; else after the read it asks,
// one in flight a job, the batches meanwhile joining it; a read that fails is
// unavailable, nothing queued. Queue: at most browser.MaxOutcomeRecords of an
// epoch's batches wait for the box, the answers it keeps an epoch, so none
// waits on one it forgot; the oldest answered is let go, else busy; each new
// one restarts idle. Wait: the holder's share of the asker's wait, past which a
// queued batch is pending, its outcome unknown. The box's first outcome of a
// batch answers every wait on it, a later one or one of no record dropped, and
// nothing here counts them: the trace's counts are the box's. A copy of its
// command still waiting is withdrawn: the box would only answer it again from
// its record, a handing and a post the job drops. An out_of_order answers that
// batch's retries as any outcome does, the box's gap outlasting the person's
// wait so that only a retry tells it: the box gave that seq up with every one
// before it, naming the next seq it takes, so no seq is sent again for another
// batch, and a copy the box is handed is out_of_order too. An epoch's records
// go as its end is traced, or as a read finds the lease no longer carrying it,
// and a close lets go of every epoch's, each wait answered pending, never
// moved, since the box may yet apply them. A batch queued before an end reaches
// the box before that end, the relay handing the box its commands in order, and
// its events apply only while their hold holds: what of it the box has yet to
// apply as it hears the end, waiting behind another batch or a letting go or
// under way, is refused not_held. Where the answer handing them on places a
// later hold, the relay hands that hold first and the batch is not_held, since
// one hold's input never applies under the next. Nothing a batch carries is
// logged: a line names its seq and result.
//
// # How fast a person's input showed
//
// While a job states a person's hold, its box plays batch and its relay takes
// browser.ControlFPS, a poll's answer paces the box's frames at that rate
// ([Poll]), five times the watch rate, so the page they drive shows their
// input as it lands. The rate rides on the stated hold, so the first answer
// stating none, however the hold ended or lapsed, its lease unread or the job
// closed, asks the watch rate again. A box that plays no batch is never asked
// it, since a hold with no input shows nothing faster; nor is one whose
// check-ins never named it among the rates its relay takes, since a relay
// keeps its last watch at a rate it does not know, so a screen not yet on
// would stay dark. Both are the check-ins' words, so a check-in can move the
// poll's answer, which [Job.Checkin] returns to its hub rather than waking it.
//
// A tenure keeps two measures of its newest [MaxHoldSamples] batches, on two
// clocks never compared: key_to_paint, the panel's, from the first thing the
// person did of a batch but move the pointer, or their word where it waited on
// one, to the first paint showing it, which the panel hands on beside a later
// batch and the job takes once the owner step passes; and box, the box's, from
// its relay handing over the newest batch a tag lists to the frame it tags,
// handed on by the hub from a frame it took as the newest ([Job.Frame]). Each
// is taken once a batch and only for one the tenure queued, so a repeat, or a
// figure of no batch of its own, is dropped: a retry answered from the record,
// or a copy withdrawn, adds none, and the box tags only the first frame showing
// a batch it applied, so one it gave up at its gap has neither. The trace
// carries each as its count, p50 and p95 by nearest rank, each a sample, never
// an average a clock's jump would drag, and none for a tenure with no sample; a
// seat moved mid-hold traces what the job ending it took. A figure is a seq and
// milliseconds, nothing a batch carried.
package control
