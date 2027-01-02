package statelog

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StopCause is why an applier stopped, told apart by what ends the stop: the
// `log_stopped` alarm's advice follows it ([Halt.said]).
type StopCause string

const (
	// StopNewerBuild is a gate a newer build wrote, needing a field this
	// build does not read.
	StopNewerBuild StopCause = "newer_build"

	// StopUnknownKey is a gate signed under a key this node does not hold.
	StopUnknownKey StopCause = "unknown_key"

	// StopForged is a record whose signature fails under a key this node holds.
	StopForged StopCause = "forged"

	// StopUnreadable is a record whose envelope says too little to retain it by.
	StopUnreadable StopCause = "unreadable"

	// StopHole is a sequence the log never delivered, under more records than the
	// reorder buffer holds.
	StopHole StopCause = "hole"

	// StopRecreated is a log deleted and built again under the rows
	// ([ErrStreamRecreated]).
	StopRecreated StopCause = "recreated"

	// StopDiverged is a log holding another history than the rows
	// ([ErrLogDiverged]).
	StopDiverged StopCause = "diverged"

	// StopReadBefore is a log of which this node had read more than its rows and the log
	// now hold ([ErrReadBefore]). NO STOP OF THE LOOP, which reads what the log has: the
	// copy answers nothing until somebody decides.
	StopReadBefore StopCause = "read_before"

	// StopPassed is a log re-anchored past the rows into a generation no live peer
	// holds ([ErrGenerationPassed]): an evicted node's, or this node's own
	// unfinished reanchor's.
	StopPassed StopCause = "passed"

	// StopNoDonor is a log a peer re-anchored past the rows, while no node has the
	// snapshot this one would adopt or is about to ([Runner.SnapshotAsked],
	// [Runner.RecheckPassed]).
	StopNoDonor StopCause = "no_donor"

	// StopNoDonorRebuilt is [StopNoDonor] on a log that was rebuilt under the
	// rows too. ITS OWN CAUSE because the other's advice fails there: this node
	// cannot write the eviction ([Publisher.checkIdentity]).
	StopNoDonorRebuilt StopCause = "no_donor_rebuilt"

	// StopNotInstalled is a log a live peer re-anchored past the rows, whose
	// snapshot this node was offered and could not install.
	StopNotInstalled StopCause = "not_installed"

	// StopNotAsked is a log a live peer re-anchored past the rows, while this node
	// keeps failing to find out whether a snapshot is coming
	// ([Runner.SnapshotUnasked], [Runner.PassedUnread]).
	StopNotAsked StopCause = "not_asked"

	// StopNotOffered is a log a live peer re-anchored past the rows, which has said for
	// longer than [SnapshotAwaited] that its snapshot is coming ([Runner.SnapshotComing]).
	// ITS OWN CAUSE beside [StopNoDonor], whose advice for a peer that is gone would give
	// up a copy still being made.
	StopNotOffered StopCause = "not_offered"

	// StopUndecided is a log a peer re-anchored past the rows, while the rows hold
	// what another log lost and nobody has given that up: the snapshot this node
	// would adopt replaces both ([Runner.SnapshotKeptOut]).
	StopUndecided StopCause = "undecided"

	// StopUndecidedRebuilt is [StopUndecided] on a log that was rebuilt under the
	// rows too, for [StopNoDonorRebuilt]'s reason: here this node can't choose its
	// own rows.
	StopUndecidedRebuilt StopCause = "undecided_rebuilt"

	// StopNotOpen is a node whose replicated database a join closed and could not
	// open again, so every log's copy is out of service ([Runner.EstateLost]).
	StopNotOpen StopCause = "not_open"

	// StopUnplaced is a log of which the replicated database can't say what the rows
	// have, while it can of others ([TakePlaces]).
	StopUnplaced StopCause = "unplaced"

	// StopRetrying is no stop of the loop: it has failed for longer than
	// [ApplyRetryBudget], when its copy leaves service ([Runner.Retrying]).
	StopRetrying StopCause = "retrying"

	// StopRowMissing is [StopRetrying] at a record that builds on a row these rows don't hold
	// ([RowMissingError]). ITS OWN CAUSE because no try succeeds there, which is what the other's advice waits for.
	StopRowMissing StopCause = "row_missing"
)

// StopCauses is every cause, in the order declared.
var StopCauses = []StopCause{StopNewerBuild, StopUnknownKey, StopForged, StopUnreadable,
	StopHole, StopRecreated, StopDiverged, StopReadBefore, StopPassed, StopNoDonor, StopNoDonorRebuilt,
	StopNotInstalled, StopNotAsked, StopNotOffered, StopUndecided, StopUndecidedRebuilt,
	StopNotOpen, StopUnplaced, StopRetrying, StopRowMissing}

// Valid reports whether this build defines the cause.
func (c StopCause) Valid() bool { _, ok := stopWords[c]; return ok }

// anotherHistory is whether the cause is a verdict on which history the log
// continues, so its reads refuse [RefuseWrongStream]; every other cause is a
// record the loop cannot go past, and refuses [RefuseStalled] ([Health.Refusal]).
func (c StopCause) anotherHistory() bool {
	switch c {
	case StopRecreated, StopDiverged, StopReadBefore, StopPassed, StopNoDonor, StopNoDonorRebuilt, StopNotInstalled,
		StopNotAsked, StopNotOffered, StopUndecided, StopUndecidedRebuilt:
		return true
	}
	return false
}

// unrepaired ends the advice of the three stops that stay after what it says to check: a forged, an unreadable or a
// missing record is met again by every restart, and by every peer, since each reads the same log.
const unrepaired = ". " + KeepAtBadRecord

// reanchorOnOne opens the advice of a stop that whatever happened to the broker
// can have left on every log at once. A snapshot is adopted whole, so two nodes
// that each re-anchored a log can adopt from neither, and a node that is down is
// not in the count of whose rows reach furthest. The same restore can leave other
// logs under `log_truncated`, whose advice is the same one node.
const reanchorOnOne = "Start every data node first, since what only a stopped one holds would be lost, and " +
	"evict one that is gone for good. Then choose ONE and re-anchor every such log on it, and every log " +
	"`log_truncated` names over the same restore too: every other data node then replaces its whole database " +
	"with that one's, and two that each re-anchor one can adopt from neither. Run there "

// reanchorOwn stands for it on a log that claims no identity
// ([Domain.ClaimsIdentity]), whose copy every data node keeps and re-anchors.
const reanchorOwn = "Each data node re-anchors its own copy of this log. Run here "

// ownMayLack follows it where such a log was restored: a trim may have removed records since that these rows lack, and
// once its row is lost nobody can tell. A lone node has no peer to wait for.
const ownMayLack = ". If it says that records are gone, or that nobody can tell, another data node's snapshot brings them, " +
	"and this node asks for one by itself. If no node has one, run it with `-force`: those records' usage figures are then missing for good"

// rebuiltRemedy is how this node's rows go on where a log was rebuilt under them AND
// re-anchored by a peer. The reanchor waits for the peer's eviction ([PermitReanchor]),
// which this node writes itself ([Publisher.gateRebuilt]).
const rebuiltRemedy = "To go on with this node's rows instead, which gives up what only the peer's hold, stop " +
	"every node that stands at the new generation and evict it here (`crewlet retention evict <peer> -confirm " +
	"<peer>`). Then re-anchor here every log this node refuses"

// asksReanchor is what a node that a peer's reanchor left behind does where no snapshot comes. THE VERB, NEVER AN EVICTION BEFORE IT:
// who has to go, and whether anybody does, is judged by every node's rows ([PermitReanchor]). A text that is the same for every node
// would give up the peer that holds the most, or send a node that is evicted itself to evict.
func asksReanchor(stream string) string {
	return "If none comes, ask `crewlet retention reanchor -stream " + stream + "` here before you evict any node. It changes nothing until you confirm " +
		"it, and says what comes first, also where that is an eviction"
}

// noDonor is what ends the two stops where nobody offers a snapshot, the log rebuilt or not.
var noDonor = "This node goes on asking and adopts one by itself. `statelog_no_snapshot_offered` in its log says why it could not " +
	"use what it was offered, `statelog_rejoin_deferred` why a later ask failed, and `crewlet retention status` on the peer why that " +
	"takes none. " + asksReanchor("%s")

// undecidedWhat and keepPeers open the two undecided stops: what happened, and how
// to choose the peer's rows, which is the same over a rebuilt log.
const undecidedWhat = "a peer re-anchored the log past this node's rows, and this node does not adopt that " +
	"peer's snapshot by itself: it would replace the whole database, with the {kept}, which no other node is known to hold and nobody has given up{besides}"
const keepPeers = "Decide whose rows go on. To keep the peer's, re-anchor there every other log this node " +
	"names. Where the peer has nothing to re-anchor or has done it already, stop this node. Then " +
	EvictOrMoveAside + ". An eviction that only this node's rows hold has to be made again then. " + AsksOnce + ". "

// KeepsNoRows stands for the way to keep a node's own rows where its database can't say what they have of one of its logs
// ([RowsPlace.Unread]): a generation opens where the rows stand, so no log can be re-anchored there. THE PEER IS STOPPED
// FIRST, or the node started over the backup adopts its snapshot after all.
const KeepsNoRows = "This node's rows can't go on as they are: its database can't say what they have of one of its logs, so " +
	"no log can be re-anchored on them. Those of a backup can: stop the peer, whose snapshot this node would take otherwise, and this node, " + MoveAside + " and keep both, put " +
	"`store-replicated.db` of this node's newest backup at `store.replicated_path`, and start this node. Then evict the peer " +
	"(`crewlet retention evict <peer> -confirm <peer>`), re-anchor here each log that this node or that answer then names (one that would give records up names them first, and goes on with `-discard`), and run the eviction again " +
	"where a log refused it until then. That gives up what came after the backup and neither a log nor another node holds. " +
	"Without a backup, only the peer's rows can go on"

// ReplacesFile is what somebody does about a replicated database that is damaged itself ([ErrFileBroken]).
const ReplacesFile = "Stop this node, " + MoveAside + ", keep both, and start it, which gives up the usage days that only its " +
	"rows hold: it takes another data node's snapshot, or reads the logs again where they still begin at their first record. " +
	"On a node alone with trimmed logs, put `store-replicated.db` of its newest backup at `store.replicated_path` first. " + AsksOnce

// UnplacedWays is what somebody does about a database that can't say what its rows have of a log.
const UnplacedWays = "With another data node, this one asks for that one's snapshot by itself. Where its line " +
	"`statelog_adoption_undecided` says that it takes none, decide what that asks first. Where `statelog_join_unable` " +
	"says that it can't, fix what that names, such as a full disk. Without another data node, " +
	"where the logs still begin at their first record: stop this node, put the database (`store.replicated_path`, " +
	"with its `-wal`) aside and start it, and it reads the logs again. On a node alone with trimmed " +
	"logs, copy `store-replicated.db` of its newest backup there first, and the logs bring what came after: " +
	"`crewlet restore` would replace them too. Keep the database that was put aside until the node serves again"

// EvictOrMoveAside is how a stopped node comes to adopt over rows it keeps. ONLY AN
// ADOPTION saves the usage days that no other node holds; a file moved aside takes them along.
const EvictOrMoveAside = "evict it, start it, wait until it has taken the snapshot, and readmit it, which keeps " +
	"the usage days that only its rows hold; or " + MoveAside + " and start it, which gives those days up"

// MoveAside is how every message says to give a stopped node's rows up. THE `-wal` GOES
// WITH THE FILE: one left beside the new database is another database's and corrupts it.
const MoveAside = "move its replicated database and the `-wal` file beside it aside"

// copyOfRows is what a node's operator keeps before its rows are replaced. BOTH FILES: what was written last can be in the second alone.
const copyOfRows = "a copy of its database and of the `-wal` file beside it"

// AsksOnce is what comes after such a start: the node's own database remembers what those rows had read, and where the
// log lacks some of it, nobody is told but by this ([LostRead]). EVERY TEXT THAT MOVES A DATABASE SAYS IT, or the
// question reads as a new fault.
const AsksOnce = "If the log lacks records that those rows held, the node asks about them once after that start: " +
	"`crewlet retention reanchor` there says what is gone, and with `-discard` it goes on without them"

// stopWords is what each cause says happened, then what somebody does about it.
// `%s` in the second is the log's stream.
var stopWords = map[StopCause][2]string{
	StopNewerBuild: {"a newer build wrote the next record, which decides what later records may do and " +
		"which this build cannot read", "Upgrade this node"},
	StopUnknownKey: {"the next record decides what later records may do and is signed under a key this node " +
		"does not hold", "This node's warning `fleet_key_shut` names the key that its `secrets.keys` needs. " +
		"Add it there and restart the node"},
	StopForged: {"a record on it fails its signature under the key it names, so something outside this " +
		"fleet wrote the record",
		"Find what wrote the record and cut its access to the broker" + unrepaired},
	StopUnreadable: {"a record on it is not one any build of this engine writes",
		"Check first what else writes the broker's stream %s, since only the engine should, and cut its " +
			"access" + unrepaired},
	StopHole: {"a record the log should hold never arrived, while later ones did",
		"Where a peer applied that record, this node takes the peer's snapshot by itself, and this alarm " +
			"ends with it: `statelog_records_lost` in its log names the peer, or says that none did. Where " +
			"none did, check whether the broker's stream %s still holds the record: if it does, restart " +
			"this node, which reads on" + unrepaired},
	StopRecreated: {"the log was deleted and built again under this node's rows",
		reanchorOnOne + "`crewlet retention reanchor -stream %s`"},
	StopDiverged: {"the broker was restored from a copy older than this node's rows and written to since",
		reanchorOnOne + "`crewlet retention reanchor -stream %s`. Or replace this node's rows with a peer's"},
	StopReadBefore: {"{why}", waysOn + ". Otherwise, or if you emptied the broker on purpose, " +
		"run `crewlet retention reanchor -stream %s` here: it says " +
		"whether this node's own snapshot holds more, and what it gives up for good"},
	StopPassed: {"the log was re-anchored past this node's rows, by a node since evicted or by a reanchor " +
		"of this node's own that did not finish, so there is no snapshot to adopt",
		"Re-anchor it: `crewlet retention reanchor -stream %s`, which also finishes one that stopped part-way"},
	StopNoDonor: {"a peer re-anchored the log past this node's rows, and no node offers a snapshot of what it " +
		"continues from that this one can use", noDonor},
	StopNoDonorRebuilt: {"the log was deleted and built again, a peer re-anchored it past this node's rows, " +
		"and no node offers a snapshot of what it continues from that this one can use", noDonor},
	StopNotInstalled: {"a peer re-anchored the log past this node's rows, and this node could not install " +
		"the snapshot it was offered", "Fix what this node's log names on `statelog_join_unable`, " +
		"`statelog_adoption_refused` or `statelog_estate_lost`, or on `statelog_rejoin_deferred` if a " +
		"later ask failed: it asks again and adopts the snapshot by itself"},
	StopNotAsked: {"a peer re-anchored the log past this node's rows, and this node keeps failing to find out " +
		"whether a snapshot of what it continues from is coming", "Fix what this node's log names on " +
		"`statelog_rejoin_deferred` (it could not ask the fleet), or on `statelog_generations_unread` or " +
		"`statelog_generation_holder_unread` (it could not read who holds one): it goes on trying and adopts " +
		"the snapshot by itself"},
	StopNotOffered: {"a peer re-anchored the log past this node's rows, and for an hour the peers have answered " +
		"that a snapshot of what it continues from is coming, or that they are busy sending one, without " +
		"offering this node any", "Look at that peer first: `crewlet retention status` there, its log " +
		"(`statelog_no_snapshot_yet`, `statelog_snapshot_failed`) and its disk. A very large database can " +
		"take this long to copy, and nothing is lost by waiting: this node goes on asking, and the alarm " +
		"ends by itself with the first snapshot it can use"},
	StopUndecided: {undecidedWhat, keepPeers + "To keep this node's, stop the peer and evict it here " +
		"(`crewlet retention evict <node> -confirm <node>`), which gives up what only its rows hold. Then re-anchor here this log and every other one " +
		"this node names: `crewlet retention reanchor -stream %s`"},
	StopUndecidedRebuilt: {undecidedWhat + ". The log was also deleted and built again", keepPeers + rebuiltRemedy},
	StopNotOpen: {"its replicated database is not open, so it answers nothing from any log's copy ({why})",
		"This node tries to open the file again every few seconds, and the alarm ends once it does. Until " +
			"then fix what the error names: the disk, the file's permissions, or a file the store refuses to open. " +
			"Only one that the error calls damaged itself, or that stays unreadable with each start, is replaced. " + ReplacesFile},
	StopUnplaced: {"its replicated database can't say what this node's rows have of the log ({why})",
		"The logs it can place go on, and the alarm ends once this node can read it, which it goes on trying, or has another " +
			"database. Until then this node trims no log, so a verdict of the trim may be old, and takes no backup. " +
			"A restart doesn't repair it. " + UnplacedWays},
	StopRetrying: {"its applier keeps failing: {why}", "It goes on trying, and the alarm ends with the first " +
		"try that succeeds. Until then look at what the error names: the message broker, or this node's disk " +
		"and database"},
	StopRowMissing: {"its applier can't apply a record that builds on a row this node doesn't hold: {why}", rowMissingWays},
}

// overRebuilt is the cause a passed log's becomes where the log was rebuilt too.
var overRebuilt = map[StopCause]StopCause{StopNoDonor: StopNoDonorRebuilt, StopUndecided: StopUndecidedRebuilt}

// stopError is a stop that says its cause. Its text is the error's own.
type stopError struct {
	cause StopCause
	at    Position // the record it stopped at, zero where it is at none
	err   error
}

func (e *stopError) Error() string { return e.err.Error() }
func (e *stopError) Unwrap() error { return e.err }

// stopFor marks err, which wraps [ErrStopped], with why the applier stopped.
func stopFor(cause StopCause, err error) error { return &stopError{cause: cause, err: err} }

// stopAt is [stopFor] at one record.
func stopAt(cause StopCause, at Position, err error) error {
	return &stopError{cause: cause, at: at, err: err}
}

// stoppedAt is the record err stopped an applier at, zero for one at none.
func stoppedAt(err error) Position {
	var marked *stopError
	if errors.As(err, &marked) {
		return marked.at
	}
	return Position{}
}

// stopCauseOf is why err stopped an applier, and empty for a stop nothing marked.
func stopCauseOf(err error) StopCause {
	var marked *stopError
	switch {
	case errors.As(err, &marked):
		return marked.cause
	case errors.Is(err, ErrStreamRecreated):
		return StopRecreated
	case errors.Is(err, ErrGenerationPassed):
		return StopPassed
	case errors.Is(err, ErrLogDiverged):
		return StopDiverged
	case errors.Is(err, ErrReadBefore):
		return StopReadBefore
	}
	return ""
}

// Halt is an applier at a stop that waits for somebody, or at a failure nobody
// may count on to pass: why, and the position its rows stay at until then.
type Halt struct {
	Cause StopCause
	At    Position

	// Kept is what [StopUndecided] and [StopUndecidedRebuilt] wait over, and Besides
	// what is said of the logs that could not be asked, and of a node evicted already ([BesidesSaid]).
	Kept, Besides string

	// KeepsNoRows is whether those rows can't be chosen as they are ([KeepsNoRows]).
	KeepsNoRows bool

	// Why is the error [StopNotOpen], [StopUnplaced], [StopRetrying] and [StopRowMissing] stand on, and what [StopReadBefore] is over.
	Why string

	// Way is what ends [StopReadBefore] where that isn't the cause's own remedy ([LostRead.way]), "" where it is.
	Way string

	// EachOwn is a log every data node keeps its own copy of, so each
	// re-anchors it ([Domain.ClaimsIdentity] false).
	EachOwn bool

	// Gates is a log that a node needs before it takes on a seat ([Domain.GatesSeatAdmission]).
	Gates bool
}

// noMoreAgents is what a log without a place costs beside its own answers, where it gates seats: those
// the node holds stay, so it is said of new ones alone.
const noMoreAgents = "This node takes on no more agents until this log is back. "

// said is the halt as the alarm says it on its log's line: where the rows stay,
// what stopped them and what ends it.
func (h Halt) said() string {
	words, known := stopWords[h.Cause]
	if !known {
		words = [2]string{"its applier stopped", "Read why in this node's `statelog_applier_stopped` line"}
	}
	remedy := cmp.Or(h.Way, words[1])
	if h.EachOwn {
		remedy = strings.Replace(remedy, reanchorOnOne, reanchorOwn, 1)
		if h.Cause == StopDiverged {
			remedy += ownMayLack
		}
	}
	where := fmt.Sprintf("this node applies nothing past %s", h.At)
	if h.Cause == StopReadBefore || h.Cause == StopUnplaced {
		where = "this node answers nothing from " + h.At.Stream
	}
	if h.KeepsNoRows {
		remedy = keepPeers + KeepsNoRows
	}
	if h.Cause == StopUnplaced && h.Gates {
		remedy = noMoreAgents + remedy
	}
	return fmt.Sprintf("%s: %s. %s", where,
		strings.NewReplacer("{kept}", h.Kept, "{besides}", h.Besides, "{why}", h.Why).Replace(words[0]),
		strings.ReplaceAll(remedy, "%s", h.At.Stream))
}

// Halted is the stop this applier stays at, at now, until somebody acts, and false for
// one that is running or that needs nobody: a loop its context ended stopped at
// nothing ([Runner.Run]), a log a live peer re-anchored is followed by adopting
// that peer's snapshot while one can come ([Runner.SnapshotAsked]), and a
// recreation no live reading has confirmed may be this runner's own stale
// instant ([Runner.RecreationStale]). Nor is one read of a place that failed: it is
// a stop once the loop's own load failed at it too.
//
// A database that is not open first, since there are no rows to judge. Then the
// verdicts, in the refusals' own order ([findingOf]), since each refuses the rows
// before the loop meets it.
func (r *Runner) Halted(now time.Time) (Halt, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.cursor
	at.Stream = r.spec.Name // a verdict can come before the checkpoint is read
	halt := func(cause StopCause) Halt {
		return Halt{Cause: cause, At: at, EachOwn: !r.domain.ClaimsIdentity(), Gates: r.domain.GatesSeatAdmission()}
	}
	if r.lost != nil {
		closed := halt(StopNotOpen)
		closed.Why = r.lost.Error()
		return closed, true
	}
	if r.unplaced != nil {
		silent := halt(StopUnplaced)
		silent.Why = r.unplaced.Error()
		return silent, r.unplacedAgain
	}
	switch findingOf(r.foreign, r.passed, r.diverged, r.lostRead, r.ahead) {
	case foundRecreated:
		return halt(StopRecreated), r.foreign.confirmed
	case foundPassed:
		if r.passed.holder != passedByPeer {
			return halt(StopPassed), true
		}
		cause := r.passed.waitsOver(now)
		if rebuilt, differs := overRebuilt[cause]; differs && r.foreign != nil {
			cause = rebuilt
		}
		waiting := halt(cause)
		waiting.Kept, waiting.Besides, waiting.KeepsNoRows = r.passed.kept, r.passed.besides, r.passed.noRows
		return waiting, cause != ""
	case foundDiverged:
		return halt(StopDiverged), true
	case foundLostRead:
		open := halt(StopReadBefore)
		open.Why, open.Way = r.lostRead.said(r.spec.Name), r.lostRead.way(r.spec.Name)
		return open, true
	}
	if r.stopped != nil {
		return halt(stopCauseOf(r.stopped)), true
	}
	return Halt{}, false
}

// Retrying is the failure this applier has been retrying past its budget, at now
// ([Runner.Fault]), as `log_stopped` says it: its copy is out of service, and
// `apply_lag` says nothing of it while the log owes this node no record. Only for
// a log with no verdict of [Runner.Halted] or [Runner.Rewound] on its rows, of
// which a failing loop may be the sign.
func (r *Runner) Retrying(now time.Time) (Halt, bool) {
	why, failing := r.Fault(now)
	if !failing {
		return Halt{}, false
	}
	at := r.Committed()
	at.Stream = r.spec.Name
	cause := StopRetrying
	if bad, stands := r.StandsAt(); stands && bad.Kind == BadRowMissing {
		cause = StopRowMissing
	}
	return Halt{Cause: cause, At: at, Why: why}, true
}

// EstateLost tells the runner that this node has no replicated database open,
// with why, and nil once it is open again.
func (r *Runner) EstateLost(why error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lost = why
}

// Lost is why this node has no rows of this log to speak for: no replicated database
// open ([Runner.EstateLost]), or one that can't say where they stand ([TakePlaces]).
func (r *Runner) Lost() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cmp.Or(r.lost, r.unplaced)
}

// StaysUnplaced is whether the loop's own load failed too at a place that couldn't be read, so that only another file
// gives these rows one.
func (r *Runner) StaysUnplaced() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.unplaced != nil && r.unplacedAgain
}

// LostSaid is what `log_stopped` says of [Runner.Lost], and "" while nothing is lost. FROM ITS FIRST
// MOMENT, which that alarm gives a log without a place a second try to pass.
func (r *Runner) LostSaid(now time.Time) string {
	if halt, _ := r.Halted(now); halt.Cause == StopNotOpen || halt.Cause == StopUnplaced {
		return halt.said()
	}
	return ""
}

// NamedBy is the alarm that judges what this log refuses a read with code over,
// and false where none does; h is the health it was refused on. Asked as the read
// is refused, since what it judges may have ended by the time anybody counts the
// refusal.
//
// WHETHER THAT ALARM IS RAISED OR HOLDS OFF: a log a live peer re-anchored needs
// nobody, and the reads refused until its snapshot lands need nobody either.
//
// BY THE CODE EACH REFUSES WITH, never any refusal of a stopped log: another
// code is another fault, a stopped loop's `wrong_stream` too.
func (r *Runner) NamedBy(h Health, code ReadRefusal) (Kind, bool) {
	if code == RefuseStoreUnreadable {
		return KindLogStopped, r.Lost() != nil
	}
	if refuses, judged := r.Judged(); judged {
		if code != refuses {
			return "", false
		}
		return KindLogStopped, true
	}
	// BY THE READ'S OWN HEALTH, never the runner's finding, which a heartbeat
	// brings seconds after the first read is refused: those counted under no alarm
	// would raise `read_refusals` over the same thing.
	if code == RefuseWrongStream && h.AheadOfLog() {
		return KindLogTruncated, true
	}
	if _, failing := r.Fault(r.now()); failing && code == RefuseStalled {
		return KindLogStopped, true
	}
	return "", false
}

// Judged is what this log refuses reads with over a finding `log_stopped`
// judges, whether that raises the alarm or holds it off ([Runner.Halted]), and
// false where there is none. No other alarm speaks of that finding.
func (r *Runner) Judged() (ReadRefusal, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case findingOf(r.foreign, r.passed, r.diverged, r.lostRead, r.ahead) != foundNothing:
		return RefuseWrongStream, true
	case r.stopped != nil:
		return RefuseStalled, true
	}
	return "", false
}
