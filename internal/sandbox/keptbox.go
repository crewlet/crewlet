package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

// A CONVERSATION'S BOX OUTLIVES ITS TURN (ADR-0204; docs/concepts/code-sandbox.md,
// "A conversation's next turn continues in the box its last turn left"). This
// file is the coordinator's half: which box is kept at its turn's settled end,
// which next turn takes it, the node's watch and budget; local_kept.go is the
// local cells'.

// keptFreeFloor is the free space below which a node evicts kept boxes, longest
// idle first, so a kept box never stops a new one from starting: what one new
// box takes at most, the largest turn-end box measured (4.08 GB, a cold Go
// build on a 2-core build VM), rounded up.
const keptFreeFloor int64 = 5 << 30

// KeptWatchEvery is how often a node's watch looks at its kept boxes' rows, beside
// a pass at each launch: a session released by the log costs its box's disk until
// the next pass. The looks cost the log nothing ([Coordinator.sessionReleased]), so
// neither the boxes a node keeps nor the passes it makes fill it.
const KeptWatchEvery = 5 * time.Minute

// MaxKeptRemoved is how many paths a kept box's record names of what its scan
// removed, and its lead tells: the rest are counted. A box holding a credential
// in more files than that holds it in its own code, which a list does not fix.
const MaxKeptRemoved = executorkeep.BoxLeftOutMax

// KeptBox is the record of a box kept after its turn for the turn's
// conversation's next turn: in a file beside the boxes where only this host
// reaches the box ([KeptFiles]), or in its cell's own records where every node
// does ([SelfRecording]). Both encode it as it stands, under its fields' names.
type KeptBox struct {
	// Box is the box's id; Seat its seat's id, Handle the seat's handle; Turn the
	// turn whose box it is: the one a next turn continuing that turn's session
	// takes it for.
	//
	// Engine is the one that keeps it on its host ([EngineID]), zero in a cell's
	// own records, which every node of the company reads.
	Engine uuid.UUID `json:",omitzero"`
	Box    string
	Seat   string
	Handle string
	Turn   string

	// Harness, Placement, ImageID and SetupKey are what a next turn's launch must
	// match to take it ([Local.SetupKey]); ImageID is "" in the direct cell.
	Harness   string
	Placement Placement
	ImageID   string
	SetupKey  string

	// Bytes is what it holds on the node: its home, and a container's writable
	// layer. KeptAt is when it was kept, which eviction orders by; BoxSince
	// the box's date ([PendingRun.BoxSince]), which [KeptBoxMaxAge] holds it
	// to and the turn taking it keeps ([BoxRef.Since]).
	Bytes int64
	//fleettime:local stamped and judged by this host, in its own record. It
	// orders which idle box this node evicts first for room, and ages a gone
	// box's tombstone before it is forgotten. A volume moved to another host
	// only shifts that timing; the box's own bound, [KeptBoxMaxAge], is
	// BoxSince's. A cell's own record holds its cell's clock instead, which
	// every node reads alike ([kubeClaims.Keep]), and keeps no tombstone.
	KeptAt   time.Time
	BoxSince coord.Stored[coord.InRuns]

	// Removed are the paths the credential scan removed from it, as its lead
	// tells them (at most [MaxKeptRemoved]), and RemovedMore how many more.
	// Paths the box's own code named.
	Removed     []string `untrusted:"name"`
	RemovedMore int

	// TakenBy is the turn that took it, "" while it waits for one. Gone is why
	// its box was deleted while its session lives ([executorkeep.BoxLoss]),
	// kept until the session is released so the next turn is told why.
	TakenBy string
	Gone    executorkeep.BoxLoss

	// Naming is the name its seal asked the executor log for and was not answered yet
	// (boxnaming.go), nil for none. Its box stands, closed to every turn until then.
	Naming *SealName `json:",omitempty"`

	// GoneAt is when Gone was written, which bounds how long the box, its kill
	// refused, counts as leaving the disk ([refusedOwedFor]).
	//fleettime:local stamped and judged by this host, in its own record.
	GoneAt time.Time `json:",omitzero"`

	// MemoryLaunch is the digest of the record of what its last job's
	// launch restored of its harness's memory ([LaunchRecord.MemoryLaunch]),
	// whose setup a take brings the box back to before its steps run again
	// ([SetupReverter]); sealed, the box's row names it too.
	MemoryLaunch string

	// Handed is the sealed set of what the launches that took the box handed it
	// ([HandedSecrets], [SessionKeep.SealBoxHanded]) since its home was last scrubbed
	// whole, each written here before it was in the box ([launchHanded]); "" for a home
	// that holds none. A box with one is scrubbed before anything else is done with it,
	// and is never sealed.
	Handed string `json:",omitempty"`

	// Cut is how many launches took the box since a job last started in it: one more in
	// each take's own write, since an engine that dies in the launch writes nothing after
	// it, one less where the launch failed for no fault of the box
	// ([Coordinator.returnTaken]), and none once a job starts. At
	// [maxKeptCuts] a new box is made beside it ([Coordinator.besideKept]).
	Cut int `json:",omitempty"`

	// TriedAt is when a launch last gave a home on a claim back, or went on beside it, on
	// the API server's clock ([kubeClaims.Return]): once it is tried as often as a box is,
	// a full claim quota evicts by it ([evictedHome]). Zero in a host's own record.
	//fleettime:local stamped and judged on the one clock every node reads alike.
	TriedAt time.Time `json:",omitzero"`

	// MemoryNext is the digest of the memory record a launch in the taken box is about to
	// put in place of MemoryLaunch's, written here before the box's: a launch that failed
	// left the one or the other, and the box's give-back settles which
	// ([Coordinator.clearTaken]).
	MemoryNext string `json:",omitempty"`

	// Version is [keptRecordVersion] of the build that wrote the record. A box whose
	// record a later one wrote is neither taken nor sealed: what its home may hold is
	// in fields this build does not know.
	Version int `json:",omitempty"`

	// Past are the turns that left this box before Turn, oldest first, at most
	// [maxKeptPast]: a sibling of the turn that took it since continues one of
	// them, and is told its box was taken. A cell's own record holds none: its
	// cell says why a home went ([SelfRecording.KeptLoss]).
	Past []string `json:",omitempty"`

	// claim is the claim holding a kubernetes home's record, as listed
	// ([KubeHomes]), and activated the activation stamp of the revision its
	// setup key was made under ([SelfRecording.Activated]); a host's own
	// record holds neither. A stamp, not the pointer's epoch: a node knows
	// only its ActivatedAt, and the pointer's CAS orders it. pod is the claim's
	// owner, the box a taken home is mounted in, "" for none.
	claim     string
	pod       string
	activated int64

	// runsAs is the box as its holder has it, a home's new pod, "" for Box itself
	// ([KeptBox.runningAs]).
	runsAs string

	// noted is whether the box's end already wrote why the kubernetes home it
	// took went ([takenEnder]), or spent its time trying: its drop writes it no
	// second time, which would hold the launch dropping it as long again.
	noted bool
}

// keepScanTimeout bounds a scan of a home, on a node's own disk as in a pod: the largest
// turn-end home measured (4.08 GB, a cold Go build) at 25 MB/s is under three minutes, so
// five leaves a slower or busy disk room (3 min 41 s is the longest seen on a node at
// work). A home it runs out for is not kept, nor continued in where a take scans it, whose
// turn starts in a new box told so.
//
// THE POD'S SCAN MEASURED on two cores with 40 values: 200 MiB takes GNU's tools a second
// and busybox's five, 10,000 small files under one. Longer where a value's longest run of
// letters and digits ([redact.Core]) is met: 20 to 30 s for 10,000 names with one in each
// batch, 29 for 20 MiB holding an ordinary word; and 58 for 200 MiB of UTF-16.
const keepScanTimeout = 5 * time.Minute

// keepTimeout bounds a cell's whole keep of a box: its scan, and what it does before and
// after, a teardown's time each.
const keepTimeout = keepScanTimeout + 2*discardGrace

// keepReadyTimeout bounds the steps before a cell's keep: a teardown's time, and one exec's
// opening, so that an exec nobody opened is told as that ([errKubeUnopened]), not cut.
const keepReadyTimeout = discardGrace + kubeCallBudget

// keepUnlookedFor is how long an ending goes on trying a keep that gets no answer, over tries in a
// row that got none of whom they asked ([keepSilences]), as long as a take asks an API
// server that is away: past it the keep is decided without, its run's slot and conversation
// held no longer.
const keepUnlookedFor = kubeClaimTakeWait

// errKeepUnlooked is a keep whose cell did not answer ([WhyProviderUnavailable]): a cluster
// that opened no exec ([errKubeUnopened]), a runtime that is away. NOTHING IS KNOWN AGAINST
// THE BOX, as a scan that ran out its time is: it stays, and the ending is tried again
// ([Coordinator.endRun]).
var errKeepUnlooked = errors.New("sandbox: the box could not be looked at, so it is not decided yet whether it is kept")

// errKeepUndecided is a keep the coordination store or the executor log did not answer, which
// says nothing of the box either. Past [keepUnlookedFor] the box goes ONCE THE RUN'S ROW TAKES
// THAT IT DID ([Coordinator.notKept]): a store that is silent altogether finishes no ending, so a
// box given up meanwhile would free nothing.
var errKeepUndecided = errors.New("sandbox: what decides whether the box is kept could not be read")

// errHeadUnread is one the executor log left undecided. Past [keepUnlookedFor] the box is KEPT:
// the head only spares the node a box that nobody continues, which its age or the budget ends.
var errHeadUnread = fmt.Errorf("%w: its conversation's head", errKeepUndecided)

// keepSilences is since when each of those a run's keep asks has given it no answer, zero for one
// that met none at its last try: the box's cell and its records, the runs store, and the executor
// log for the conversation's head. EACH ITS OWN COUNT: on one, a moment's silence of the store would
// cost the box what the cell had been silent for before. OVER TRIES IN A ROW: one that doesn't meet a
// silence ends its count, or two moments of it, far apart, would cost the box.
//
// FROM THIS PROCESS'S OWN TRIES, never from the decision: a node that was off, or up before its
// container runtime, would have spent the time it asks in before it asked once.
type keepSilences struct{ cell, runs, head time.Time }

// headless is what a try that went on without the conversation's head then failed at: it met two
// silences, where that is one too.
type headless struct{ error }

func (h headless) Unwrap() error { return h.error }

// of is the count that err, a keep's without an answer, is one of, nil for any other.
func (s *keepSilences) of(err error) *time.Time {
	switch {
	case errors.Is(err, errHeadUnread):
		return &s.head
	case errors.Is(err, errKeepUndecided):
		return &s.runs
	case errors.Is(err, errKeepUnlooked):
		return &s.cell
	}
	return nil
}

// tried counts the silences err, what a try came to at now, says it met, and ends the others'. One
// that asked nobody (nil, or [errKeepWaits]) met none: the time it waited was no silence.
func (s *keepSilences) tried(err error, now time.Time) {
	var met keepSilences
	count := func(err error) {
		if since, at := s.of(err), met.of(err); since != nil {
			if *at = *since; at.IsZero() {
				*at = now
			}
		}
	}
	count(err)
	var without headless
	if errors.As(err, &without) {
		count(errHeadUnread)
	}
	*s = met
}

// errKeepWaits is a keep that found a read of the job at work in the box: it has not begun, and is
// made once that has ended.
var errKeepWaits = errors.New("sandbox: a read of the run's job is still at work in its box, which is kept after it")

// refusedOwedFor is how long a box whose kill was refused counts as leaving the disk
// ([owedBytes]). TEN MINUTES: the host's sweep tries the kill again every
// [DefaultPollInterval], some forty times by then, so one that still stands may never go,
// and counted for good it would stop every eviction on a full disk. Past it the next box may
// go, so a runtime that is away costs the room of one round of evictions in that time.
const refusedOwedFor = 10 * time.Minute

// maxKeptCuts is how many launches in a row may fail in a kept box before the next one makes
// a new box beside it ([Coordinator.besideKept]).
// THREE: one or two are what a passing fault takes, while a fault in the box itself (a
// full home, a file no launch can write) would fail every turn of its conversation until
// the box ages out ([KeptBoxMaxAge]).
const maxKeptCuts = 3

// keptRecordVersion is what this build writes a record as ([KeptBox.Version]): raised
// where a record says something a build must know before it takes or seals its box.
const keptRecordVersion = 1

// newer reports whether a later build wrote k's record, as more than this one can read.
func (k KeptBox) newer() bool { return k.Version > keptRecordVersion }

// launchKey is the setup key a seat's newest launch here would make a box
// with, and the activation stamp of the revision it was made under
// ([configplane.ActivationStamp]), where its cell keeps its own records.
type launchKey struct {
	key       string
	activated int64
}

// supersedes reports whether k was made under a later revision than the one
// r's key was.
func (k launchKey) supersedes(r KeptBox) bool { return r.activated < k.activated }

// waiting reports whether k's box is on the node and no turn has taken it.
func (k KeptBox) waiting() bool { return k.TakenBy == "" && k.Gone == "" }

// runningAs is k with its box running as box. BOX STAYS THE RECORD'S: what the record holds
// is sealed under it ([Coordinator.openBoxHanded]), which no new pod's name opens.
func (k KeptBox) runningAs(box string) KeptBox {
	k.runsAs = box
	return k
}

// runs is the name k's box runs under.
func (k KeptBox) runs() string { return cmp.Or(k.runsAs, k.Box) }

// WaitsFor reports whether k's box is there for turn to take: waiting, or taken
// by turn itself, whose launch was cut before it ran in the box and is made
// again.
func (k KeptBox) WaitsFor(turn string) bool {
	return k.waiting() || k.Gone == "" && k.TakenBy == turn
}

// asRead reports whether k is still the record read was, taken by the same launch or waiting
// as it did ([KeptBoxes.Return]), and of a build this one may write over.
func (k KeptBox) asRead(read KeptBox) bool { return !k.newer() && k.Gone == "" && k.stands(read) }

// stands is asRead of a record of any build, its box there or closed.
func (k KeptBox) stands(read KeptBox) bool {
	return k.Turn == read.Turn && k.TakenBy == read.TakenBy && k.Handed == read.Handed &&
		k.Cut == read.Cut
}

// changedFrom is k, a record as it stands, as change leaves read, or why it may not be
// ([KeptBoxes.Change]). landed is that change on record already, its answer lost.
func (k KeptBox) changedFrom(read KeptBox, change func(*KeptBox)) (now KeptBox, landed bool, err error) {
	after := read
	change(&after)
	switch {
	case k.newer():
		return k, false, fmt.Errorf("%w: box %s", errLaterBuild, read.Box)
	case read.TakenBy == "": // NOBODY'S LAUNCH, so nothing is handed to a box that waits
	case k.Box == read.Box && k.asRead(read):
		change(&k)
		return k, false, nil
	case k.Box == read.Box && k.asRead(after):
		return k, true, nil
	}
	return k, false, fmt.Errorf("%w: box %s", errNotTaken, read.Box)
}

// recordFor is the record among records of the box turn left, false for none:
// its own, else that of a later turn that took the box and kept it since, as
// the box turn left and that turn took: why the later turn's box went is that
// turn's next turn's to be told, never turn's.
func recordFor(records []KeptBox, turn string) (KeptBox, bool) {
	if i := slices.IndexFunc(records, func(r KeptBox) bool { return r.Turn == turn }); i >= 0 {
		return records[i], true
	}
	i := slices.IndexFunc(records, func(r KeptBox) bool { return slices.Contains(r.Past, turn) })
	if i < 0 {
		return KeptBox{}, false
	}
	r := records[i]
	r.Turn, r.TakenBy, r.Gone = turn, r.Turn, ""
	return r, true
}

// maxKeptPast bounds [KeptBox.Past]. Siblings of one base are launched while
// its conversation's queue drains, so the turn one continues is among the last
// few that left the box; 32 ids are a kilobyte.
const maxKeptPast = 32

// KeptBoxes is a record of kept boxes ([KeptBox]): the host's own
// ([KeptFiles]), or a cell's ([SelfRecording]).
type KeptBoxes interface {
	// Keep writes box's record whole, over any record of the same box.
	Keep(ctx context.Context, box KeptBox) error
	// Take records by as the turn that took kept, as listed, and handed as what its
	// launch hands the box ([KeptBox.Handed]), and counts the launch ([KeptBox.Cut]), in
	// one write, only where its record names kept's turn, no other taker, and the set and
	// the count kept names: "" where this call took it,
	// else why it did not (another turn took it, or it went since it was listed).
	Take(ctx context.Context, kept KeptBox, by, handed string) (executorkeep.BoxLoss, error)
	// Change rewrites the taken record read as change leaves it, in one write, only where
	// it is still as read ([KeptBox.asRead]); change may run more than once. Else
	// [errNotTaken]: ANOTHER LAUNCH OF THE SAME TURN, on a node its seat moved to, may have
	// taken the box since, and what that one wrote stands.
	Change(ctx context.Context, read KeptBox, change func(*KeptBox)) error
	// Return writes back over the record read of a box its taker gives back, or of one that
	// waits, in one write, only where it is still as read: its turn, taker, set and count.
	// Else [errNotTaken], another take having won. A cell's own record is dated by it
	// ([KeptBox.TriedAt]).
	Return(ctx context.Context, read, back KeptBox) error
	// List is every record. With an error it is those that were read: enough for who asks
	// for one of them ([recordOf]), never for a sweep, whose box the missing one may name.
	List(ctx context.Context) ([]KeptBox, error)
	// Forget removes box's record; one already gone is no error. A store
	// every node writes removes it only as box gives it: a record a take wrote
	// since stays ([kubeClaims.Forget]).
	Forget(ctx context.Context, box KeptBox) error
}

// errNotTaken is a box whose record no longer names the turn that took it.
var errNotTaken = errors.New("sandbox: the kept box is no longer the turn's that took it")

// errLaterBuild is a box whose record a later build wrote: one this build writes would lose
// what it does not know of the box ([KeptBox.newer]).
var errLaterBuild = errors.New("sandbox: a later build wrote the kept box's record")

// NodeKeptBoxes is the host's own record of the boxes it keeps. Tidy removes
// what lies among its records and is none, which names no kept box; the node's
// watch calls it each pass. Began reports whether a box was ever recorded where
// it lies, and when the first was, zero where that is not known: a turn that
// ended before then, whose end says its box was kept, left it on a volume since
// replaced.
type NodeKeptBoxes interface {
	KeptBoxes
	Tidy(ctx context.Context) error
	Began(ctx context.Context) (at time.Time, ever bool, err error)
}

// ConversationHeads answers whether an ended turn of a conversation that still
// names a session read the conversation after a turn that read it at
// readThrough (a packed log position, 0 for none): such a turn is a sibling, and
// its box is continued by nobody. The engine's, through the executor log at the
// level a turn's head read is made.
type ConversationHeads interface {
	ReadAfter(ctx context.Context, handle, conversation string, readThrough int64) (bool, error)
}

// KeptMeter records a node's kept boxes: each next turn's box by its outcome
// and why it is not the last turn's box, the bytes the node keeps, and each box
// it sealed (its sealed bytes) or restored (how long the restore took), by
// what its home is held against.
type KeptMeter interface {
	NextTurnBox(outcome executorkeep.BoxOutcome, reason executorkeep.BoxLoss)
	KeptBytes(bytes int64)
	BoxSealed(base executorkeep.BoxBase, bytes int64)
	BoxRestored(base executorkeep.BoxBase, took time.Duration)
}

// boxKeeper is a cell that keeps a box for its conversation's next turn:
// where it ran ([Local], a [diskKeeper]), or on a claim every node reaches
// ([KubeHomes]).
type boxKeeper interface {
	// KeepBox keeps box id, each file of its home holding one of secrets removed. handing is
	// told what a login held as it is taken out ([Spec.Handing]): nil where no job ran in the
	// box since its login was recorded, which alone renews one.
	KeepBox(ctx context.Context, id string, secrets []string, handing Handing) (KeptFacts, error)
	TakeBox(ctx context.Context, kept KeptBox, spec Spec) (Sandbox, executorkeep.BoxOutcome, error)
	SetupKey(ctx context.Context, spec Spec, steps []SetupStep) (string, int, error)
}

// boxReopener is a [boxKeeper] whose keep ends what a box runs before it reads the home, so
// that a keep begun again after its engine stopped has to run the box again first: what
// comes before the scan runs commands in it.
type boxReopener interface {
	ReopenBox(ctx context.Context, id string) error
}

// homeKeeper is a [boxKeeper] whose take keeps only the box's home: the box is
// made again over it, so what its last turn wrote outside `$HOME` is gone (a
// kubernetes home's new pod, [KubeHomes]). Its next turn is told so, and the
// take is counted in place all the same: the home is the box it kept.
type homeKeeper interface {
	boxKeeper
	KeepsHomeOnly()

	// ScrubHome removes from box, taken just now with nothing of its launch in its
	// home yet, every file of the home holding one of secrets, what an earlier launch
	// handed it, and answers their paths.
	ScrubHome(ctx context.Context, box Sandbox, secrets []string) ([]string, error)
}

// diskKeeper is a [boxKeeper] keeping its boxes on the node's box disk, which
// the node's kept-box budget and free-space floor hold ([Coordinator.roomFor]).
type diskKeeper interface {
	boxKeeper
	HoldsBox(id string) bool
	FreeBytes() (int64, error)
	BoxBytes(ctx context.Context, id string) (int64, error)
}

// boxLoser is a take's error naming why the kept box is gone for its next
// turn, beside [ErrBoxGone].
type boxLoser interface {
	error
	Loss() executorkeep.BoxLoss
}

// SelfRecording is a [boxKeeper] whose kept boxes every node reaches, so it
// records them itself, not in the host's own record. A box's own steps use its
// records ([keeperAndRecordsIn]); the node's passes over its host's (its budget,
// meter, watch and seals) never read them. TakeRecords is KeptRecords for a
// take: asked again while the cell's API does not answer, within its bound.
// GiveBack has a box a turn took wait again ([KubeHomes.GiveBack]). KeptLoss is
// why the box turn left is not there for its next turn, "" where it left none:
// it outlives the record, which goes with its box. Activated is the activation
// instant of the revision the cell serves ([coord.ActivationAt]), which a
// record's setup key is compared under; zero for a company no activation named.
type SelfRecording interface {
	boxKeeper
	KeptRecords() KeptBoxes
	TakeRecords() KeptBoxes
	GiveBack(ctx context.Context, read, back KeptBox, box string) error
	KeptLoss(ctx context.Context, turn string) (executorkeep.BoxLoss, error)
	Activated() time.Time
}

// takenEnder is a cell whose end of a box writes why the kept home it took went
// itself, for whoever ends it ([KubeBoxes.noteTook]). endTaken is its Kill:
// loss is written where the home is the one turn left, and noted says it was.
type takenEnder interface {
	endTaken(ctx context.Context, box, turn string, loss executorkeep.BoxLoss) (noted bool, err error)
}

// hostRecords is the host's own record of its kept boxes, of the current
// configuration's box root; nil where the node keeps none.
func (c *Coordinator) hostRecords() NodeKeptBoxes { return hostRecordsIn(c.mgr()) }

// hostRecordsIn is [Coordinator.hostRecords] of m, nil for no sandbox.
func hostRecordsIn(m *Manager) NodeKeptBoxes {
	if m == nil {
		return nil
	}
	return m.KeptBoxes()
}

// keeperAndRecordsIn is m's cell for placement as one that keeps boxes, nil for
// none, and where a box it keeps is recorded: its own records where it keeps
// them itself ([SelfRecording]), else the host's, nil where the node keeps
// none. A nil keeper (a cell that keeps no box now) is the host's, where its
// boxes' records stay until the watch forgets them. OF ONE MANAGER, which every
// step over a box is handed: an apply that moves the box root between two reads
// would record a box under one root and look for it under the other.
func keeperAndRecordsIn(m *Manager, placement Placement) (boxKeeper, KeptBoxes) {
	if m == nil {
		return nil, nil
	}
	keeper := keeperIn(m, placement)
	if own, ok := keeper.(SelfRecording); ok {
		return keeper, own.KeptRecords()
	}
	if m.KeptBoxes() == nil {
		return keeper, nil
	}
	return keeper, m.KeptBoxes()
}

// SessionForgetter is a [Runner] that removes, from a box about to be kept, the
// records of the sessions it holds and every archive of them: a kept box's
// next turn continues the session kept on the log, never the box's copy
// ([CarriedSession.Replace]), and an archive is compressed, so the credential
// scan reads none of what it holds.
type SessionForgetter interface {
	ForgetSessions(ctx context.Context, box Sandbox) error
}

// keptState is the coordinator's part of its node's kept boxes.
type keptState struct {
	heads ConversationHeads
	meter KeptMeter

	mu sync.Mutex
	// keys is the setup key each seat's newest launch here would make a box
	// with, which the watch holds its other kept boxes to.
	keys map[string]launchKey
	// keeping are the boxes a turn's ending is keeping now, before their
	// record is written, which no sweep reclaims ([Coordinator.KeepsBox]).
	keeping map[string]bool
	// returning is the box each turn left that is being given back now, by that turn
	// ([Coordinator.returnLater]).
	returning map[string]string
	// kick asks the watch for a pass now; one waiting pass covers every kick.
	kick chan struct{}
	// parked is the bytes of each box a run's row holds at rest on this node,
	// parked on a question or waiting for its ending to keep it, measured once
	// while its row says so ([Coordinator.parkedBytes]): boxes inside the kept
	// boxes' budget, never evicted. Derived from the rows, so a restart measures
	// them again rather than forgetting them.
	parked map[restingBox]int64
	// unread is the bytes of each kept box whose record does not read, measured once while it
	// does not ([Coordinator.unreadBytes]).
	unread map[string]int64

	// archives is the fleet's sealed boxes ([CoordinatorOptions.BoxArchives]),
	// nil where this node seals none; sealing the evicted boxes being sealed
	// ([Coordinator.evictKept]), and sealWake wakes their sealer.
	archives BoxArchives
	sealing  map[string]*sealJob
	sealWake chan struct{}
	// sealFailed is when a seal last met an outage, zero once one did not, and
	// sealFailing since when they have ([Coordinator.sealMet]), on this process's clock.
	sealFailed, sealFailing time.Time
	// putOff is the evicted boxes an outage keeps from being sealed ([Coordinator.SealsPutOff]).
	putOff SealsPutOff
	// unsealed is when a seal of each kept box last met an outage, on the same clock: such a
	// box goes behind the others ([Coordinator.sealOrder]).
	unsealed map[string]time.Time
	// seals and restores hold the node's seals and restores at once to what
	// its memory lines count (boxslots.go): [SealsAtOnce], and
	// [CoordinatorOptions.Restores] made once, at the first restore.
	seals    chan struct{}
	restores func() chan struct{}
}

// restingBox is a box a run's row holds at rest: parked on a question, or
// settled, which is measured anew, as the run worked in it since it parked.
type restingBox struct {
	box     string
	settled bool
}

// keeperOf is the cell placement names as one that keeps boxes, nil for none.
func (c *Coordinator) keeperOf(placement Placement) boxKeeper {
	if m := c.mgr(); m != nil {
		return keeperIn(m, placement)
	}
	return nil
}

// keeperIn is m's cell for placement as one that keeps boxes, nil for none.
func keeperIn(m *Manager, placement Placement) boxKeeper {
	provider, err := m.Provider(placement)
	if err != nil {
		return nil
	}
	keeper, _ := provider.(boxKeeper)
	return keeper
}

// diskKeeperOf is the cell placement names as one keeping boxes on the node's
// disk, nil for none ([onDisk]).
func (c *Coordinator) diskKeeperOf(placement Placement) diskKeeper {
	return diskKeeperIn(c.mgr(), placement)
}

// diskKeeperIn is [Coordinator.diskKeeperOf] of m, nil for no sandbox.
func diskKeeperIn(m *Manager, placement Placement) diskKeeper {
	if m == nil {
		return nil
	}
	return onDisk(keeperIn(m, placement))
}

// onDisk is keeper as one keeping boxes on the node's disk, nil where it keeps
// none there: a cell recording its boxes itself keeps them where every node
// reaches them, off this node's disk and budget.
func onDisk(keeper boxKeeper) diskKeeper {
	if _, own := keeper.(SelfRecording); own {
		return nil
	}
	disk, _ := keeper.(diskKeeper)
	return disk
}

// keepable is why run's box is not kept at its settled end, "" where it may be:
// the node keeps boxes (its budget is not 0, where its cell keeps them on the
// node's disk) and the company sessions; the run
// serves a conversation and its newest capture is not refused; its box is on
// this node's host, in a cell that keeps boxes, younger than [KeptBoxMaxAge].
// Read off the row and this node's configuration alone, before any work on
// the box; the head read is [Coordinator.keepBox]'s.
func (c *Coordinator) keepable(run PendingRun, now coord.StoreNow[coord.InRuns]) string {
	switch why := c.unkeepable(run); {
	case why != "":
		return why
	case now.IsZero():
		return "the runs bucket's clock was not read, so the box's age holds to no bound"
	case run.BoxSince.StoodFor(now, KeptBoxMaxAge):
		return "the box is past the age a box is continued in"
	}
	return ""
}

// whySessionUnkept is why a box goes whose turn's session was not kept.
const whySessionUnkept = "the turn's newest session capture was not kept, so no next turn continues it"

// unkeepable is [Coordinator.keepable] but for the box's age: what no clock changes.
func (c *Coordinator) unkeepable(run PendingRun) string {
	switch {
	case c.hostRecords() == nil || c.kept.heads == nil:
		return "this node keeps no box after its turn"
	case c.diskKeeperOf(Placement(run.Placement)) != nil && c.keptBudget() == 0:
		return "this node keeps no box after its turn: providers.sandbox.local.kept_boxes_max_bytes is 0"
	case c.continuesNoKept() != "":
		return c.continuesNoKept()
	case run.SandboxID == "":
		return "the run has no box"
	case run.Ending == nil || run.Ending.Reason != "" || run.Stop != nil:
		return "the run did not settle: a lost or stopped run's box is reclaimed"
	case run.ConversationKey == "":
		return "the turn serves no conversation, so no next turn continues its session"
	case run.Capture == nil || run.Capture.State == CaptureRefused:
		return whySessionUnkept
	case !c.hosts(run):
		return "the box is on another node's host"
	case c.keeperOf(Placement(run.Placement)) == nil:
		return "the box's cell keeps no box after its turn"
	case run.BoxSince.IsZero():
		return "the box's age is not known, so it holds to no bound"
	}
	return ""
}

// mayBeKept reports whether an ending of run could have kept its box here, read
// off what its row never changes: such a box is judged by its record first
// ([Coordinator.keepBox]). A box no ending keeps is reclaimed with no read.
func (c *Coordinator) mayBeKept(run PendingRun) bool {
	return run.SandboxID != "" && run.ConversationKey != "" && run.Ending != nil && run.Ending.Reason == "" &&
		run.Ending.Reclaim && c.hosts(run)
}

// KeepingBox reports whether the run's turn is over and its ending has yet to decide on its
// box, which it keeps for the conversation's next turn where it can: minutes for a large
// home, which the conversation's next message waits for. Not while the job's harness still
// runs its passes in the box ([PendingRun.passesRunning]).
func (r PendingRun) KeepingBox() bool {
	return r.Ending != nil && r.Ending.Reason == "" && r.Ending.Reclaim && r.Stop == nil && !r.BoxDone &&
		r.SandboxID != "" && r.ConversationKey != "" && !r.passesRunning()
}

// mayHaveKept reports whether run's box is one its ending may keep here, with
// nothing on run, which may be a copy read before, saying an attempt decided on it.
func (c *Coordinator) mayHaveKept(run PendingRun) bool {
	_, store := keeperAndRecordsIn(c.mgr(), Placement(run.Placement))
	return store != nil && !run.BoxDone && c.mayBeKept(run)
}

// keepAhead reports whether run's ending has a keep of its box to make here, or to wait for.
func (c *Coordinator) keepAhead(run PendingRun) bool {
	return c.mayHaveKept(run) || c.waitsForHost(run)
}

// keepBox keeps run's box where it ran for its conversation's next turn, in place of the
// reclaim its settled ending decided, and reports whether it did ([Local.KeepBox]). A box
// already kept for this turn stays as it is, WHATEVER KEEPS ONE NOW: an attempt cut before
// the row said so ([PendingRun.BoxDone]) left its record. False reclaims it.
//
// THE SCAN HAS ITS OWN TIME ([keepScanTimeout]), and the steps before and after it a
// teardown's each, all within the stop's one grace, on a turn's own frame too. The error is
// a box left as it is: the stop cut its keep, or its cell, its records or a store did not
// answer. A box scanned by then is not scanned again ([keptScan]).
//
// NEVER BESIDE A READ OF ITS JOB, which may work on after its asker's link was cut: the keep, which
// stops the box, is made after it, and a read that comes meanwhile waits ([Coordinator.readAlone]).
func (c *Coordinator) keepBox(ctx context.Context, run PendingRun) (bool, error) {
	if c.mayHaveKept(run) {
		end, begun := c.readUnlessRead(run)
		if !begun {
			log.InfoContext(ctx, "sandbox_box_keep_waits", "turn_id", run.TurnID, "launch_id", run.LaunchID,
				"sandbox_id", run.SandboxID, "detail", "a read of the run's job is still at work in its box; "+
					"the box is kept once that has ended")
			return false, errKeepWaits
		}
		defer end()
	}
	kept, err := c.decideBox(ctx, run)
	if err == nil {
		c.mu.Lock()
		delete(c.scanned, run.TurnID)
		c.mu.Unlock()
	}
	return kept, err
}

// keptScan is what a run's keep made of its box, held until its record is written: made again,
// the scan would take its minutes once more and find nothing left to say it removed, and a
// cluster's box is gone by then, its home alone left.
type keptScan struct {
	handle, box string
	facts       KeptFacts
}

// decideBox is [Coordinator.keepBox]'s one attempt.
func (c *Coordinator) decideBox(ctx context.Context, run PendingRun) (kept bool, err error) {
	began := c.now()
	whole, end := detach(context.WithValue(ctx, stopBoundKey{}, c.lastCalls))
	defer end()
	ctx, readied := context.WithTimeout(whole, keepReadyTimeout)
	defer readied()
	// THE SESSION FIRST, as a reclaim's: nothing in the box acts as the seat.
	if c.ended != nil {
		c.ended(run.TurnID)
	}
	m := c.mgr()
	keeper, store := keeperAndRecordsIn(m, Placement(run.Placement))
	var records []KeptBox
	if store != nil && c.mayBeKept(run) {
		// ANOTHER BOX'S RECORD THAT DOES NOT READ says nothing of this one.
		if records, err = store.List(ctx); unreadOf(err, run.SandboxID) != nil {
			return false, c.recordless(whole, m, run, fmt.Errorf("the kept boxes could not be read: %w", err))
		}
		if r, kept := recordFor(records, run.TurnID); kept && r.Box == run.SandboxID {
			return true, nil
		}
	}
	// THE AGE ON THE RUNS BUCKET'S CLOCK, read after the row ([PendingStore.RunsNow]).
	// Asked only for a box nothing else refuses: one no ending keeps waits for no clock.
	why := c.unkeepable(run)
	if why == "" {
		now, unread := c.pending.RunsNow(ctx)
		if unread != nil {
			return false, c.notKept(whole, run, fmt.Errorf("%w: the runs bucket's clock: %w", errKeepUndecided, unread))
		}
		why = c.keepable(run, now)
	}
	if why != "" {
		level := slog.LevelDebug
		if why == whySessionUnkept && run.Capture != nil {
			level = slog.LevelInfo // A LOSS, where the others are how the node or the turn is set up
		}
		log.Log(ctx, level, "sandbox_box_not_kept", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
			"detail", why)
		return false, nil
	}
	c.kept.mu.Lock()
	c.kept.keeping[run.SandboxID] = true
	c.kept.mu.Unlock()
	defer func() {
		c.kept.mu.Lock()
		delete(c.kept.keeping, run.SandboxID)
		c.kept.mu.Unlock()
	}()
	if store == nil {
		return false, nil // PUT INTO THE CONFIGURATION since its records were looked for
	}
	var readThrough int64
	if run.Base != nil {
		readThrough = run.Base.ReadThrough
	}
	later, err := c.kept.heads.ReadAfter(ctx, run.AgentHandle, run.ConversationKey, readThrough)
	if err != nil {
		if err = fmt.Errorf("%w: %w", errHeadUnread, err); whole.Err() != nil || !c.silentTooLong(run, err) {
			return false, c.notKept(whole, run, err)
		}
		log.WarnContext(ctx, "sandbox_box_head_unread", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
			"error", err.Error(), "detail", fmt.Sprintf("the executor log has not said for %s whether a later turn "+
				"heads the conversation, so the box is kept as if none did", keepUnlookedFor))
		defer func() {
			if err != nil {
				err = headless{err}
			}
		}()
		// THEIR TIME WHOLE for the steps in the box: the read may have hung through it.
		again, steps := context.WithTimeout(whole, keepReadyTimeout)
		defer steps()
		ctx = again
	}
	if later {
		log.InfoContext(ctx, "sandbox_box_not_kept", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
			"detail", "a turn that read the conversation later has already ended with a session, so this "+
				"turn's box would be continued by nobody")
		return false, nil
	}
	facts, err := c.scanToKeep(ctx, whole, m, keeper, run, records)
	if err != nil {
		return false, c.notKept(whole, run, err)
	}
	ctx, recorded := context.WithTimeout(whole, discardGrace) // ITS OWN, past a scan of minutes
	defer recorded()
	if disk := onDisk(keeper); disk != nil {
		fits, err := c.roomFor(ctx, m, disk, facts.Bytes)
		if err == nil && !fits {
			err = fmt.Errorf("its %d bytes do not fit the node's kept-box budget of %d bytes", facts.Bytes,
				m.KeptBoxesMaxBytes())
		}
		if err != nil {
			return false, c.notKept(whole, run, err)
		}
	}
	untold, _ := tookBox(records, run.TurnID, run.SandboxID) // [launchHanded.started]
	removed, more := joinRemoved(untold, facts.Removed)
	record := KeptBox{Box: run.SandboxID, Seat: run.AgentID, Handle: run.AgentHandle, Turn: run.TurnID,
		Harness: run.Harness, Placement: Placement(run.Placement), ImageID: facts.ImageID,
		SetupKey: facts.SetupKey, Bytes: facts.Bytes, KeptAt: c.now().UTC(), BoxSince: run.BoxSince,
		Removed: removed, RemovedMore: more, MemoryLaunch: run.Launch.MemoryLaunch}
	if onDisk(keeper) != nil {
		record.Past = pastOf(records, run.SandboxID)
	}
	if err := recordKept(ctx, store, record); err != nil {
		return false, c.recordless(whole, m, run, fmt.Errorf("its record could not be written: %w", err))
	}
	// A STOPPED BOX HOLDS NOTHING of the node: its room is given back.
	c.boxBudget.Release(run.SandboxID)
	log.InfoContext(ctx, "sandbox_box_kept", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
		"placement", run.Placement, "bytes", facts.Bytes, "removed", len(facts.Removed),
		"took_seconds", c.now().Sub(began).Seconds(),
		"detail", "the box is kept where it ran for its conversation's next turn")
	c.meterKept(ctx)
	return true, nil
}

// scanToKeep readies run's box and has keeper keep it, once: what an attempt made of it, whose
// record is still to write, is answered again ([keptScan]).
func (c *Coordinator) scanToKeep(ctx, whole context.Context, m *Manager, keeper boxKeeper, run PendingRun,
	records []KeptBox) (KeptFacts, error) {

	c.mu.Lock()
	made, scanned := c.scanned[run.TurnID]
	c.mu.Unlock()
	if scanned && made.box == run.SandboxID {
		return made.facts, nil
	}
	values, err := c.readyKept(ctx, m, run, records)
	if err != nil {
		return KeptFacts{}, err
	}
	keeping, kept := context.WithTimeout(whole, keepTimeout)
	defer kept()
	facts, err := keeper.KeepBox(keeping, run.SandboxID, values, func(ctx context.Context, held []string, _ error) error {
		return c.joinScrubbed(ctx, run, held) // as they are now; one not read ends the keep itself
	})
	if err != nil {
		return KeptFacts{}, err
	}
	c.mu.Lock()
	c.scanned[run.TurnID] = keptScan{handle: run.AgentHandle, box: run.SandboxID, facts: facts}
	c.mu.Unlock()
	return facts, nil
}

// pastOf is the turns that left box so far, as [KeptBox.Past] keeps them, off
// the record its newest keep writes over.
func pastOf(records []KeptBox, box string) []string {
	i := slices.IndexFunc(records, func(r KeptBox) bool { return r.Box == box })
	if i < 0 {
		return nil
	}
	past := append(slices.Clone(records[i].Past), records[i].Turn)
	return past[max(0, len(past)-maxKeptPast):]
}

// keptTries is how often an ending tries to write its box's record. Giving up
// reclaims the turn's work, where a take that gives up costs its launch a new
// box, so a keep waits out a stuck lock longer than a take's one
// [keptLockWait]: three of them, 15 s, are half the [discardGrace] its steps
// after the scan have.
const keptTries = 3

// recordKept writes record through store. A failed write may have landed (its answer
// lost), which the records say.
func recordKept(ctx context.Context, store KeptBoxes, record KeptBox) error {
	var err error
	for range keptTries {
		if err = store.Keep(ctx, record); err == nil {
			return nil
		}
		records, unread := store.List(ctx)
		if unreadOf(unread, record.Box) == nil && slices.ContainsFunc(records, func(r KeptBox) bool {
			return r.Box == record.Box && r.Turn == record.Turn && r.waiting()
		}) {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return err
}

// recordless is [Coordinator.notKept] where the box's record was not read, or not written.
// A NODE'S OWN RECORDS SAY NO MORE than that they did not answer. Given up, the box leaves
// no record there naming it kept, which one cut short or unanswered may be: its next turn
// would be told the box is gone. A CELL'S OWN IS LEFT: it lies on the home itself, which
// forgetting it deletes and the reclaim does not, so one that landed still gives the next
// turn its home ([kubeClaims.Forget]).
func (c *Coordinator) recordless(whole context.Context, m *Manager, run PendingRun, err error) error {
	onNode := diskKeeperIn(m, Placement(run.Placement)) != nil
	if onNode {
		err = unanswered(whole, err)
	}
	if err = c.notKept(whole, run, err); err == nil && onNode {
		c.forgetKept(whole, m, KeptBox{Box: run.SandboxID, Placement: Placement(run.Placement)})
	}
	return err
}

// readyKept readies run's box for its cell to keep: a box an earlier keep stopped run again
// ([boxReopener]), and the session records its runner keeps removed ([SessionForgetter]). It
// answers what the box's launches handed it ([Coordinator.scrubValues], and the record of the
// box it took).
func (c *Coordinator) readyKept(ctx context.Context, m *Manager, run PendingRun, records []KeptBox) ([]string, error) {
	keeper, _ := keeperAndRecordsIn(m, Placement(run.Placement))
	if again, ok := keeper.(boxReopener); ok {
		if err := again.ReopenBox(ctx, run.SandboxID); err != nil {
			return nil, fmt.Errorf("the box could not be run again: %w", err)
		}
	}
	box, runner, err := m.Reconnect(ctx, Placement(run.Placement), run.SandboxID, run.Harness)
	if err != nil {
		return nil, fmt.Errorf("the box could not be reattached: %w", err)
	}
	values, err := c.scrubValues(ctx, run, box)
	if err == nil {
		// ON RECORD BEFORE THE KEEP takes the login out: a keep begun again after an engine's
		// end finds its values only there.
		err = c.joinScrubbed(ctx, run, values)
	}
	if err == nil {
		var recorded []string
		recorded, err = c.recordedHanded(records, run.TurnID, run.SandboxID)
		values = slices.Concat(values, recorded)
	}
	if errors.Is(err, ErrStoreSilent) {
		err = fmt.Errorf("%w: %w", errKeepUndecided, err)
	}
	if err != nil {
		return nil, fmt.Errorf("what the box was handed could not be read, so it cannot be scrubbed "+
			"of it: %w", err)
	}
	if f, ok := runner.(SessionForgetter); ok {
		if err := f.ForgetSessions(ctx, box); err != nil {
			return nil, fmt.Errorf("the box's session records could not be removed: %w", err)
		}
	}
	return values, nil
}

// joinScrubbed adds values, what run's box holds as its turn ends, to the set of its last
// job. Past the set's bound it stays as it is, this keep holding the values itself.
func (c *Coordinator) joinScrubbed(ctx context.Context, run PendingRun, values []string) error {
	var more HandedSecrets
	for _, v := range values {
		more.record(v, time.Time{})
	}
	err := c.pending.JoinHanded(ctx, run.TurnID, run.LaunchID, HandedFiles{}, func(sealed string) (string, string) {
		next, why, cause := c.addHanded(run.TurnID, sealed, func(held *HandedSecrets) bool {
			grown := held.union(more)
			changed := len(grown.Values) > len(held.Values)
			*held = grown
			return changed
		})
		if why != "" {
			log.WarnContext(ctx, "sandbox_kept_values_unrecorded", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
				"reason", why, "error", cause.Error(), "detail", "a keep the engine's end interrupts may not finish")
			return sealed, ""
		}
		return next, ""
	})
	if err != nil {
		return fmt.Errorf("%w: the values its box holds, to record: %w", errKeepUndecided, err)
	}
	return nil
}

// keepSaidBytes is the most of a failed scan's words its error carries: the
// first lines, which name what failed.
const keepSaidBytes = 1 << 10

// withoutValues is text, what a keep's failed scan said, as the engine logs it:
// each of values the box was handed replaced, a value of several lines by each
// ([valueLines]), since a file's name may hold one and the log's own redaction
// knows a credential by its shape alone. REPLACED FIRST, THEN CUT: a cut
// through a value would leave its opening.
func withoutValues(text string, values []string) string {
	return textcut.Within(redact.Withhold(text, redact.Marker+"handed value]", valueLines(values)...), keepSaidBytes)
}

// valueLines is what a pod's kept home is searched for, since its grep reads a
// line at a time: the lines of values ([redact.Lines]), one ending at a NUL too,
// as the scan reads a file's ([kubeScanHeld]).
func valueLines(values []string) []string {
	apart := make([]string, len(values))
	for i, v := range values {
		apart[i] = strings.ReplaceAll(v, "\x00", "\n")
	}
	return redact.Lines(apart)
}

// silentTooLong reports whether the one that err, a keep's without an answer, came from has given
// this node none for [keepUnlookedFor].
func (c *Coordinator) silentTooLong(run PendingRun, err error) bool {
	silences := c.keepSilencesOf(run)
	since := silences.of(err)
	return since != nil && !since.IsZero() && c.now().Sub(*since) >= keepUnlookedFor
}

// notKept says why a box that could be kept is reclaimed instead. The error is a box NOT to
// reclaim: the stop cut whole, the keep's context, or for a while a store did not say what
// decides on it ([errKeepUndecided]), or nothing could look at it ([errKeepUnlooked]).
//
// A STORE'S SILENCE ENDS A KEEP ONLY WHERE THE ROW TAKES IT, asked last: until then the store
// would take no end of the run either, and the box would be deleted for nothing.
func (c *Coordinator) notKept(whole context.Context, run PendingRun, err error) error {
	if whole.Err() != nil {
		return fmt.Errorf("the engine stopped before run %s's box was kept, which its next process does: %w",
			run.TurnID, context.Cause(whole))
	}
	ctx := whole
	undecided := errors.Is(err, errKeepUndecided)
	silent := undecided || unasked(ctx, err)
	if silent && !undecided {
		err = fmt.Errorf("%w: %w", errKeepUnlooked, err)
	}
	// A HEAD UNREAD NEVER COSTS THE BOX: past its time the keep goes on without it.
	waits := silent && (errors.Is(err, errHeadUnread) || !c.silentTooLong(run, err))
	if undecided && !waits {
		if _, unsaid := c.sayBoxDone(ctx, run, false); unsaid != nil {
			waits, err = true, fmt.Errorf("%w (nor did the run's record take that its box is let go: %w)", err, unsaid)
		}
	}
	if waits {
		log.WarnContext(ctx, "sandbox_box_unlooked", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
			"error", err.Error(), "detail", "the box stays as it is and its keep is tried again; its "+
				"conversation's next message waits")
		return err
	}
	if silent {
		err = fmt.Errorf("the box could not be looked at, or decided on, for %s: %w", keepUnlookedFor, err)
	}
	log.WarnContext(ctx, "sandbox_box_not_kept", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
		"error", err.Error(), "detail", "the box is reclaimed, and its conversation's next turn starts in a new one")
	return nil
}

// keptBudget is the node's kept-box budget, from its current configuration;
// zero keeps none.
func (c *Coordinator) keptBudget() int64 {
	if m := c.mgr(); m != nil {
		return m.KeptBoxesMaxBytes()
	}
	return 0
}

// roomFor makes room for need more bytes of kept boxes, evicting the waiting
// ones longest idle first, those whose seal failed behind the others
// ([Coordinator.sealOrder]), while the node's kept and parked boxes would pass
// its budget or its box disk has less than [keptFreeFloor] free, and reports
// whether need fits; the error is boxes that could not be counted, never a full
// budget. need zero is a new box's launch or a park: no keep is asked for, and
// the budget and the disk are held as they stand. A parked box is never evicted:
// past the budget alone, every kept box goes and none is kept. keeper, the
// budgets and the records are m's.
func (c *Coordinator) roomFor(ctx context.Context, m *Manager, keeper diskKeeper, need int64) (bool, error) {
	budget := m.KeptBoxesMaxBytes()
	if need > budget {
		return false, nil
	}
	store := m.KeptBoxes()
	if store == nil {
		return need == 0, nil
	}
	// SHORT OF ONE BOX'S RECORD the rest are held to the budget all the same: that box, there
	// until its record reads, would else cost every later turn its own. It is counted as it
	// lies on the disk, and never evicted.
	records, short := store.List(ctx)
	if short != nil {
		log.WarnContext(ctx, "sandbox_kept_unread", "error", short.Error(),
			"detail", "a box whose record does not read is counted and not evicted; where none reads, none is evicted")
	}
	err := unreadOf(short, "")
	if err != nil {
		if need == 0 {
			return true, nil
		}
		return false, unanswered(ctx, fmt.Errorf("the kept boxes could not be read for the room they leave: %w", err))
	}
	var total, parked int64
	if budget > 0 {
		if parked, err = c.parkedBytes(ctx, records); err != nil {
			parked = c.lastParked()
			log.WarnContext(ctx, "sandbox_parked_unread", "error", err.Error(), "last_bytes", parked,
				"detail", "the boxes of runs parked or ending could not be counted, so the budget is held by "+
					"their last count and no box more is kept this time")
			// THE LAST COUNT IS STILL ABOUT RIGHT: no run parks or ends while its row's store is silent.
			if need > 0 {
				return false, fmt.Errorf("%w: the boxes of runs parked or ending, for the room they leave: %w",
					errKeepUndecided, err)
			}
		}
	}
	// ONE EVICTED BEFORE HAS LEFT THE BUDGET, its bytes owed to the disk whether it is
	// sealed or not ([Coordinator.mustGo]): not counted, each pass would evict one more
	// while the first is still being sealed, and an outage would delete them all. One only
	// asked for has left neither: its seal may leave it here.
	evicted, leaving := c.leavingKept()
	owed := owedBytes(ctx, keeper, records, c.now())
	total = parked
	if budget > 0 {
		total += c.unreadBytes(ctx, keeper, short, evicted)
	}
	naming := false
	for _, r := range records {
		naming = naming || r.naming()
		if r.onNode() && !evicted[r.Box] {
			total += r.Bytes
		}
	}
	if parked > budget {
		log.InfoContext(ctx, "sandbox_kept_budget_parked", "parked_bytes", parked, "budget", budget,
			"detail", "the boxes of runs parked on a question, or whose ending has yet to keep them, hold more "+
				"than the kept-box budget alone, so every kept box is evicted and none is kept until they leave")
	}
	// WHILE SEALS MEET AN OUTAGE, A BUDGET NOBODY SET IS PASSED rather than a conversation's
	// work deleted, by the boxes kept and by one more; what is evicted then goes
	// ([sealJob.pressed]).
	resting, most := c.sealRests(), budget
	if resting {
		most = m.KeptBoxesOutageMaxBytes()
	}
	idle := slices.DeleteFunc(slices.Clone(records), func(r KeptBox) bool {
		return !r.waiting() && !r.naming() || evicted[r.Box]
	})
	asked := map[string]bool{} // FIRST with no outage, their seals under way
	if !resting {
		asked = c.sealing()
	}
	order := c.sealOrder(records)
	slices.SortFunc(idle, func(a, b KeptBox) int {
		if asked[a.Box] != asked[b.Box] {
			if asked[a.Box] {
				return -1
			}
			return 1
		}
		return order(a, b)
	})
	for _, r := range idle {
		free, ferr := keeper.FreeBytes()
		short := ferr == nil && free+leaving+owed < keptFreeFloor
		if total <= most-need && !short {
			break
		}
		// ONE KILL REFUSED TAKES NO OTHER BOX WITH IT: a runtime that is away
		// would else cost every conversation of the node its box, one pass after
		// another where the disk is what is short ([owedBytes]).
		left, gone := c.evictKept(ctx, m, keeper, r, resting)
		if left && !gone {
			owed += r.Bytes
		}
		if left {
			total -= r.Bytes
			if c.kept.archives != nil {
				_, leaving = c.leavingKept()
			}
		}
	}
	if total <= budget && leaving == 0 && !naming {
		c.noSealWaits()
	}
	return total <= most-need, nil
}

// owedBytes is what the boxes of records marked gone still hold on keeper's disk
// and the host's sweep has yet to delete, a kill of theirs refused within the last
// [refusedOwedFor]. LISTED BY THE RUN THEY WERE MADE FOR, as the sweep lists them: a
// box that only left files ([ErrBoxFilesLeft]) lost that record, and its bytes may
// never leave. One with no kept record left is not counted: dropped with no reason to
// tell, or for want of space ([closeKept]), or as the box's archive was named
// ([Coordinator.sealKept]).
func owedBytes(ctx context.Context, keeper diskKeeper, records []KeptBox, now time.Time) int64 {
	marked := map[string]int64{}
	for _, r := range records {
		since := now.Sub(r.GoneAt) // NEGATIVE after the host's clock was set back: counted no more
		if !r.onNode() && r.Bytes > 0 && since >= 0 && since < refusedOwedFor {
			marked[r.Box] = r.Bytes
		}
	}
	lister, ok := keeper.(runBoxLister)
	if len(marked) == 0 || !ok {
		return 0
	}
	boxes, err := lister.RunBoxes(ctx)
	if err != nil {
		log.WarnContext(ctx, "sandbox_host_boxes_unlisted", "error", err.Error(),
			"detail", "a box still to be deleted may not be counted as leaving the disk, so another may be evicted")
	}
	var owed int64
	for _, box := range boxes {
		owed += marked[box.SandboxID]
	}
	return owed
}

// parkedBytes is what the boxes of this node's runs at rest hold on its box disk
// ([keptState.parked]): each measured once while its row is parked (or answered,
// its resume waiting) or finishing (its harness's passes running in it) here with
// its box, or settled with a box its ending has yet to keep
// ([Coordinator.heldToKeep]), and let go once the row no longer says so. A box
// that cannot be measured counts nothing this time and is measured again next
// time. records are the kept boxes, counted by their own figures.
func (c *Coordinator) parkedBytes(ctx context.Context, records []KeptBox) (int64, error) {
	runs, err := c.pending.ListActive(ctx)
	if err != nil {
		return 0, err
	}
	held := map[restingBox]int64{}
	// ONE READING OF THE RUNS BUCKET'S CLOCK A COUNT, where a settled box needs
	// its age judged. Not read, the settled boxes count nothing this time: failing
	// the count would refuse a keep that fits, and delete its turn's work.
	clock := sync.OnceValues(func() (coord.StoreNow[coord.InRuns], error) {
		now, unread := c.pending.RunsNow(ctx)
		if unread != nil {
			log.WarnContext(ctx, "sandbox_runs_clock_unread", "error", unread.Error(), "detail",
				"the boxes of settled runs not kept yet count nothing in the kept-box budget this time")
		}
		return now, unread
	})
	for _, run := range runs {
		keeper := c.diskKeeperOf(Placement(run.Placement))
		if keeper == nil || run.LaunchNode != c.node || !run.HasBox() {
			continue
		}
		if run.BoxDone {
			continue // COUNTED BY ITS RECORD where it is kept, however long the run's end takes
		}
		if run.Status != StatusAwaiting && run.Status != StatusAnswered && run.Status != StatusFinishing {
			if !c.heldToKeep(run, records) {
				continue
			}
			if now, unread := clock(); unread != nil || c.keepable(run, now) != "" {
				continue
			}
		}
		resting := restingBox{box: run.SandboxID, settled: run.Ending != nil}
		c.kept.mu.Lock()
		bytes, known := c.kept.parked[resting]
		c.kept.mu.Unlock()
		if !known {
			if bytes, err = keeper.BoxBytes(ctx, run.SandboxID); err != nil {
				log.WarnContext(ctx, "sandbox_parked_unmeasured", "sandbox_id", run.SandboxID,
					"turn_id", run.TurnID, "error", err.Error(), "detail", "it counts nothing until it is measured")
				continue
			}
		}
		held[resting] = bytes
	}
	c.kept.mu.Lock()
	c.kept.parked = held
	c.kept.mu.Unlock()
	var total int64
	for _, b := range held {
		total += b
	}
	return total, nil
}

// unreadBytes is what the boxes hold whose records short, a list's error, says did not read:
// each measured once while its record does not, but for one evicted, or counted with the
// parked by its run ([Coordinator.parkedBytes]). One that cannot be measured counts nothing.
func (c *Coordinator) unreadBytes(ctx context.Context, keeper diskKeeper, short error, evicted map[string]bool) int64 {
	var boxes []string
	if u, ok := errors.AsType[*unreadRecords](short); ok {
		boxes = u.boxes
	}
	c.kept.mu.Lock()
	known, parked := c.kept.unread, c.kept.parked // each written whole, never changed
	c.kept.mu.Unlock()
	held := map[string]int64{}
	var total int64
	for _, box := range boxes {
		_, asked := parked[restingBox{box: box}]
		_, settled := parked[restingBox{box: box, settled: true}]
		if evicted[box] || asked || settled {
			continue
		}
		bytes, measured := known[box]
		if !measured {
			var err error
			if bytes, err = keeper.BoxBytes(ctx, box); err != nil {
				log.WarnContext(ctx, "sandbox_kept_unmeasured", "sandbox_id", box, "error", err.Error(),
					"detail", "its record does not read, and it counts nothing until it is measured")
				continue
			}
		}
		held[box] = bytes
		total += bytes
	}
	c.kept.mu.Lock()
	c.kept.unread = held
	c.kept.mu.Unlock()
	return total
}

// lastParked is what [Coordinator.parkedBytes] counted last, 0 before it ever did.
func (c *Coordinator) lastParked() (total int64) {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	for _, b := range c.kept.parked {
		total += b
	}
	return total
}

// heldToKeep reports whether run is settled and its box, where it may still be
// kept, held from the sweep for its ending to keep ([Coordinator.KeepsBox]), with
// no record of it yet: an ending that cannot finish holds it for as long as it is
// stuck. One being kept now is the room its own keep asks for.
func (c *Coordinator) heldToKeep(run PendingRun, records []KeptBox) bool {
	if run.Ending == nil || run.BoxDone ||
		slices.ContainsFunc(records, func(r KeptBox) bool { return r.Box == run.SandboxID }) {
		return false
	}
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	return !c.kept.keeping[run.SandboxID]
}

// parkRoom holds run's box, parked on its question, inside the node's kept-box
// budget: measured, and kept boxes evicted longest idle first until kept and
// parked boxes fit ([Coordinator.roomFor]). It never refuses or undoes the park,
// and a node that keeps no box does none of it.
func (c *Coordinator) parkRoom(ctx context.Context, run PendingRun) {
	m := c.mgr()
	keeper := diskKeeperIn(m, Placement(run.Placement))
	if keeper == nil || m.KeptBoxes() == nil || m.KeptBoxesMaxBytes() == 0 {
		return
	}
	_, _ = c.roomFor(ctx, m, keeper, 0) // no keep is asked for, and it logs what went unread
	c.meterKept(ctx)
}

// dropKept deletes a kept box's box and, where its session lives on, keeps its
// record as a tombstone saying why ([KeptBox.Gone]); reason "" forgets it.
// Through m, the manager whose records r was read from: another's root may hold
// no such box, and would say it deleted one.
//
// THE RECORD FIRST, on this host: from then on no launch takes the box, none is
// given it back and [Coordinator.KeepsBox] keeps it from no sweep, so one half
// deleted is offered to nobody, a restart between the two included. closed says
// so; not written, the box stays as it was for the next pass. gone says the box
// is deleted too: a kill refused is the host's sweep's to try again
// ([Waiter.sweep]). A cell's own record goes with its home, so after the box.
func (c *Coordinator) dropKept(ctx context.Context, m *Manager, r KeptBox, reason executorkeep.BoxLoss) (closed, gone bool) {
	killCtx, cancel := detached(ctx)
	defer cancel()
	keeper, store := keeperAndRecordsIn(m, r.Placement)
	_, own := keeper.(SelfRecording)
	r.GoneAt = c.now().UTC()
	if !own {
		if err := closeKept(killCtx, store, r, reason); err != nil {
			log.WarnContext(ctx, "sandbox_kept_unrecorded", "sandbox_id", r.runs(), "turn_id", r.Turn,
				"error", err.Error(), "detail", "the box is not deleted before its record says so; a later pass tries again")
			return false, false
		}
	}
	if provider, err := m.Provider(r.Placement); err == nil {
		if ender, ok := provider.(takenEnder); ok {
			r.noted, err = ender.endTaken(killCtx, r.runs(), r.Turn, cmp.Or(reason, executorkeep.BoxTaken))
		} else {
			err = EndBox(killCtx, provider, r.runs())
		}
		if err != nil {
			log.WarnContext(ctx, "sandbox_kept_reclaim_failed", "sandbox_id", r.runs(), "turn_id", r.Turn,
				"error", err.Error())
			return !own, false
		}
	}
	if own {
		if err := closeKept(killCtx, store, r, reason); err != nil {
			log.WarnContext(ctx, "sandbox_kept_unrecorded", "sandbox_id", r.runs(), "turn_id", r.Turn,
				"error", err.Error())
		}
	}
	log.InfoContext(ctx, "sandbox_kept_reclaimed", "sandbox_id", r.runs(), "turn_id", r.Turn,
		"reason", string(reason), "kept_at", r.KeptAt)
	return true, true
}

// dropAsRead is [Coordinator.dropKept] of a box nobody took since r was read: a look and the drop it
// decides are two steps, and a launch between them has the box, and its home, for its own turn. A box
// something of this node writes in, or whose record stands otherwise, is left as it is.
func (c *Coordinator) dropAsRead(ctx context.Context, m *Manager, r KeptBox, reason executorkeep.BoxLoss) (closed, gone bool) {
	release, free := c.boxClaims.try(r.Box, "")
	if !free {
		return false, false
	}
	defer release()
	_, store := keeperAndRecordsIn(m, r.Placement)
	if store == nil {
		return false, false
	}
	now, found, err := recordOf(ctx, store, r.Turn)
	if err != nil || !found || now.Box != r.Box || now.Gone != r.Gone || !now.stands(r) {
		log.InfoContext(ctx, "sandbox_kept_left", "sandbox_id", r.Box, "turn_id", r.Turn, "error", errText(err),
			"detail", "the box is not as it was read when it was to go, so it is left alone")
		return false, false
	}
	return c.dropKept(ctx, m, r, reason)
}

// closeKept closes r's record in store: a tombstone saying reason, none for "".
// A FULL DISK takes no tombstone and still lets a file go, and deleting kept
// boxes is what makes room on it: there the record goes, and the next turn is
// told its box was not kept. Cut off there, the box stands with no record, which
// the sweep finds by its run's.
func closeKept(ctx context.Context, store KeptBoxes, r KeptBox, reason executorkeep.BoxLoss) error {
	if reason == "" {
		return store.Forget(ctx, r)
	}
	r.Gone, r.Naming, r.Handed = reason, nil, "" // ITS BYTES STAY, for as long as its box does ([owedBytes])
	err := store.Keep(ctx, r)
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return store.Forget(ctx, r)
	}
	return err
}

// forgetKept forgets, in m's records, a box reclaimed by any other path, so no
// record names a box that is gone. Under a context of its own: it follows a
// teardown.
func (c *Coordinator) forgetKept(ctx context.Context, m *Manager, r KeptBox) {
	_, store := keeperAndRecordsIn(m, r.Placement)
	if store == nil || r.Box == "" {
		return
	}
	free, cancel := detached(ctx)
	defer cancel()
	if err := store.Forget(free, r); err != nil {
		log.WarnContext(ctx, "sandbox_kept_unrecorded", "sandbox_id", r.Box, "error", err.Error())
	}
}

// meterKept records the bytes of the node's kept boxes.
func (c *Coordinator) meterKept(ctx context.Context) {
	store := c.hostRecords()
	if c.kept.meter == nil || store == nil {
		return
	}
	records, err := store.List(ctx)
	if err != nil {
		return
	}
	var total int64
	for _, r := range records {
		if r.onNode() {
			total += r.Bytes
		}
	}
	c.kept.meter.KeptBytes(total)
}

// keptTake is what a next turn's launch made of the box its conversation's last
// turn left: the box, its runner and which box it is ([Local.TakeBox]) where it
// took it, else why not; sealed is the sealed box it was restored from, which
// the launch releases once the box is its row's ([Coordinator.Launch]).
type keptTake struct {
	// err ends the launch: its box was not let go in time, its seat moved while
	// it waited ([launchHolds.wait]), or a cell keeping its own records did not
	// say whether the box is there for it ([unasked]).
	err     error
	box     Sandbox
	runner  Runner
	outcome executorkeep.BoxOutcome
	reason  executorkeep.BoxLoss
	sealed  *executorkeep.BoxArchiveRow
	// taken is the record of the box this launch took, as it last read or wrote it
	// ([launchHanded]), nil for none.
	taken *KeptBox
	// beside is the kept box this launch makes a new one beside, nil for none
	// ([Coordinator.besideKept]).
	beside *KeptBox
	// besideSealed is beside for a box sealed to move ([Coordinator.besideSealed]).
	besideSealed *executorkeep.BoxArchiveRow
	// waits is what err says of the box, left waiting, nil where nothing is known of it.
	waits *keptWait
	// homeOnly says the take kept the box's home alone ([homeKeeper]).
	homeOnly bool
	// since is the taken box's date ([KeptBox.BoxSince]), which its new
	// row keeps ([BoxRef.Since]).
	since coord.Stored[coord.InRuns]
	// reverted is each shared memory scope the take's revert could not
	// bring back to the box's last setup ([SetupReverter]).
	reverted SetupReverted
}

// takeKept takes the box the turn's base turn left, for a launch that continues
// that turn's session ([SessionContinuation.Base]) with a brief for that box:
// the base's turn holds the record, no other turn took it, its harness, cell and setup
// key match the launch's, and it is younger than [KeptBoxMaxAge]. The take is
// one compare-and-swap of the record, so one next turn wins. The box is then
// started and seeded with the launch's logins, and every setup step a box made
// from the cached setup runs ([Local.SetupKey]) runs in it again: the
// credential files they write were removed when it was kept.
func (c *Coordinator) takeKept(ctx context.Context, m *Manager, req LaunchRequest, opened PendingRun) keptTake {
	want := req.Session
	if hostRecordsIn(m) == nil || want == nil || !want.Base {
		return keptTake{}
	}
	c.KickKeptWatch()
	took := c.takeKeptBox(ctx, m, req, opened, *want)
	if c.kept.meter != nil && took.err == nil {
		if took.box != nil {
			c.kept.meter.NextTurnBox(took.outcome, "")
		} else {
			c.kept.meter.NextTurnBox(executorkeep.BoxFresh, took.reason)
		}
	}
	return took
}

// takesLeft reports whether the launch of opened in keeper's cell takes the box its
// conversation's last turn left. Not in a cell that keeps none, nor where no kept
// session is continued, nor for a turn with a session or box of its own, which goes on
// instead ([Coordinator.continueBase]).
func (c *Coordinator) takesLeft(keeper boxKeeper, opened PendingRun) bool {
	return keeper != nil && c.continuesNoKept() == "" && opened.Kept == nil && opened.Prior.SandboxID == ""
}

// recordsHome is keeper where it records itself the box opened's base turn left; nil
// where none was left, or on a node's disk.
func recordsHome(keeper boxKeeper, opened PendingRun) SelfRecording {
	if opened.Base == nil || opened.Base.Session == nil || opened.Base.Session.KeptOn != "" {
		return nil
	}
	own, _ := keeper.(SelfRecording)
	return own
}

// takeKeptBox is [Coordinator.takeKept]'s take, for a launch continuing its
// conversation's last turn's session.
func (c *Coordinator) takeKeptBox(ctx context.Context, m *Manager, req LaunchRequest, opened PendingRun,
	want SessionContinuation) keptTake {

	keeper, store := keeperAndRecordsIn(m, req.Spec.Placement)
	if !c.takesLeft(keeper, opened) {
		return keptTake{reason: executorkeep.BoxUnkept}
	}
	steps, rest := splitCredentials(req.given.Setup)
	key, prefix, keyErr := keeper.SetupKey(ctx, req.Spec, rest)
	if keyErr == nil {
		made := launchKey{key: key}
		if own, ok := keeper.(SelfRecording); ok {
			made.activated = configplane.ActivationStamp(own.Activated())
		}
		c.kept.mu.Lock()
		c.kept.keys[req.Turn.AgentHandle] = made
		c.kept.mu.Unlock()
	}
	if opened.Base == nil || opened.Base.Session == nil {
		return keptTake{reason: executorkeep.BoxUnkept}
	}
	base := opened.Base.Session.Turn
	// THE BUDGET AS IT STANDS FIRST, as the watch holds it: a record a smaller
	// budget no longer allows (0 allows none) is evicted, never taken.
	if disk := onDisk(keeper); disk != nil {
		_, _ = c.roomFor(ctx, m, disk, 0) // no keep is asked for, and it logs what went unread
	}
	own := recordsHome(keeper, opened)
	if opened.Base.Session.KeptOn != "" {
		store = m.KeptBoxes() // KEPT ON A NODE'S DISK, so not in this cell
	}
	asking, end := ctx, func() {}
	if own != nil {
		store = own.TakeRecords()
		asking, end = c.whileWaiting(ctx, req)
	}
	defer end()
	records, err := store.List(asking)
	if _, found := recordFor(records, base); found {
		err = nil // ITS OWN IS READ: another conversation's that is not ends no launch of this one
	}
	if own != nil && unasked(asking, err) {
		// NOT KNOWN IS NOT NONE: a launch that went on would end its turn past the
		// home, which no later turn then continues in.
		return c.homeUnread(ctx, req, waitedUntil(asking, err))
	}
	// A HOME'S REFUSED LIST IS AN ANSWER, and would be the next launch's too.
	if on := opened.Base.Session.KeptOn; err != nil && own == nil && (on == c.node || on == "" && !c.keptOnRead(ctx)) {
		return c.boxUnread(ctx, req, "", fmt.Errorf("reading this node's kept boxes: %w", err))
	}
	if err != nil {
		log.WarnContext(ctx, "sandbox_kept_unread", "turn_id", req.Turn.TurnID, "error", err.Error(),
			"detail", "no box of the conversation is kept here, so the launch starts in a new box")
		return keptTake{reason: executorkeep.BoxFailed}
	}
	r, recorded := recordFor(records, base)
	if recorded && r.naming() {
		return c.untakenName(ctx, req, base)
	}
	waits := recorded && r.WaitsFor(req.Turn.TurnID)
	// NO LEAD FOR A BOX WAITING HERE: its caller read none (kept after that
	// read, or the read failed), so it takes none. One taken or gone is still
	// told, from the leads written for a box kept anywhere.
	unled := waits && want.Brief == ""
	// SEALED AND NAMED meanwhile, its archive is restored instead. A seal of
	// the box for a later turn that left it is never stopped.
	sealed := waits && !unled && !c.stopSealing(r.Box)
	if sealed {
		// ITS NAME MAY STILL BE OPEN, or the box its own again.
		now, found, unread := recordOf(asking, store, base)
		switch {
		case unread != nil || found && now.naming():
			return c.untakenName(ctx, req, base)
		case found && now.WaitsFor(req.Turn.TurnID):
			r, sealed = now, false
		}
	}
	if !recorded || unled || sealed {
		setup := sealedSetup{key: key, err: keyErr, credentials: steps, rest: rest, uncached: prefix}
		if took, tried := c.restoreAsked(ctx, m, req, keeper, base, setup); tried {
			return took
		}
		if unled && own != nil && want.HomeUnread != nil {
			// WAITING HERE AFTER ALL, for the next launch, which has a lead for it. A turn
			// that must start has none, and goes on beside it.
			if req.MustStart {
				return keptTake{reason: executorkeep.BoxUnanswered}
			}
			return c.homeUnread(ctx, req, want.HomeUnread)
		}
		if unled {
			return keptTake{reason: executorkeep.BoxFailed}
		}
		if own != nil && !recorded {
			// ITS RECORD WENT WITH IT: the cell says why, "" for none kept.
			loss, lossErr := own.KeptLoss(ctx, base)
			switch {
			case lossErr != nil:
				log.WarnContext(ctx, "sandbox_kept_loss_unread", "turn_id", req.Turn.TurnID, "error",
					lossErr.Error(), "detail", "the launch starts in a new box")
				return keptTake{reason: executorkeep.BoxFailed}
			case loss != "":
				return keptTake{reason: loss}
			}
		}
		if opened.Base.Session.KeptOn == "" && !recorded {
			// LEFT IN A CELL THE SEAT NO LONGER RUNS IN, or this launch does not.
			loss, lossErr := c.otherCellsLoss(ctx, m, req.Spec.Placement, base)
			switch {
			case lossErr != nil:
				log.WarnContext(ctx, "sandbox_kept_loss_unread", "turn_id", req.Turn.TurnID, "error",
					lossErr.Error(), "detail", "the launch starts in a new box")
				return keptTake{reason: executorkeep.BoxFailed}
			case loss != "":
				return keptTake{reason: loss}
			}
		}
		switch on := opened.Base.Session.KeptOn; {
		case want.Unmoved == executorkeep.BoxUnanswered:
			return keptTake{reason: executorkeep.BoxUnanswered}
		case on != "" && on != c.node && c.archiveOff(ctx):
			return keptTake{reason: executorkeep.BoxArchiveOff}
		case on != "" && on != c.node && req.Session != nil && req.Session.Unmoved != "":
			// ASKED OF ITS KEEPER, which did not move it: why, as the ask heard.
			return keptTake{reason: req.Session.Unmoved}
		case on != "" && on != c.node:
			return keptTake{reason: executorkeep.BoxElsewhere}
		case on != "" && !recorded:
			return keptTake{reason: c.unrecorded(ctx, m, opened.Base.Session.EndedAt)}
		case on == "" && !c.keptOnRead(ctx):
			// NO END NAMES A KEEPING NODE while a log reader reads none.
			return keptTake{reason: executorkeep.BoxUnknownHost}
		}
		return keptTake{reason: executorkeep.BoxUnkept}
	}
	// THE AGE ON THE RUNS BUCKET'S CLOCK, read after the record.
	runsNow, runsErr := c.pending.RunsNow(ctx)
	switch {
	case r.Gone != "":
		return keptTake{reason: r.Gone}
	case !waits:
		return keptTake{reason: executorkeep.BoxTaken}
	case r.newer():
		log.WarnContext(ctx, "sandbox_kept_untaken", "turn_id", req.Turn.TurnID, "sandbox_id", r.Box,
			"detail", "a later build wrote the kept box's record, so the launch starts in a new box")
		return keptTake{reason: executorkeep.BoxFailed}
	case runsErr != nil: // AS THE LIST UNREAD ABOVE: nothing is known of the box, which waits
		return c.boxUnread(ctx, req, r.Box, fmt.Errorf("reading its age: %w", runsErr))
	case r.BoxSince.IsZero() || r.BoxSince.StoodFor(runsNow, KeptBoxMaxAge):
		c.dropAsRead(ctx, m, r, executorkeep.BoxAged) // ANOTHER TURN OF THE SAME BASE may take it now
		return keptTake{reason: executorkeep.BoxAged}
	case keyErr != nil: // A NEW BOX WOULD NEED THE SAME IMAGE
		return c.boxUnread(ctx, req, r.Box, fmt.Errorf("reading what a box is set up with now: %w", keyErr))
	case c.unfitBox(r.Box): // An earlier launch of this turn took it.
		c.dropAsRead(ctx, m, r, executorkeep.BoxFailed)
		return keptTake{reason: executorkeep.BoxFailed}
	case r.Harness != req.Spec.Harness || r.Placement != req.Spec.Placement || r.SetupKey != key:
		c.dropAsRead(ctx, m, r, executorkeep.BoxMismatch)
		return keptTake{reason: executorkeep.BoxMismatch}
	case r.Cut >= maxKeptCuts && r.waiting(): // TRIED AS OFTEN AS IT IS: a new box says whose fault it is
		if own != nil {
			// DATED BEFORE THE NEW BOX ASKS FOR A HOME: tried last days ago, this one would
			// go for that room ([KubeBoxes.evictOldest]).
			if err = store.Return(asking, r, r); err != nil {
				return c.boxUnread(ctx, req, r.Box, fmt.Errorf("dating it for the new box beside it: %w", err))
			}
		}
		return keptTake{reason: executorkeep.BoxUnstartable, beside: &r}
	}
	// NOTHING ELSE OF THIS NODE STILL WRITES IN IT (boxhold.go), known before the
	// take: what held it may drop it, which the take then reads.
	if heldErr := req.holds.wait(ctx, r.Box); heldErr != nil {
		log.WarnContext(ctx, "sandbox_kept_untaken", "turn_id", req.Turn.TurnID, "sandbox_id", r.Box,
			"error", heldErr.Error())
		if errors.Is(heldErr, errStillHeld) { // STUCK: a new box answers, and the turn is told
			return keptTake{reason: executorkeep.BoxFailed}
		}
		return keptTake{err: heldErr}
	}
	// AS WHAT HELD IT LEFT IT: a launch of this turn that was cut gives the box back, and
	// the take goes by what it reads here. A record gone, or not read, is the take's to say.
	if left, found, readErr := recordOf(ctx, store, base); readErr == nil && found {
		r = left
	}
	if r.Cut >= maxKeptCuts && r.WaitsFor(req.Turn.TurnID) {
		return c.besideDead(ctx, m, req, store, base, r)
	}
	// GIVEN BACK ONLY UNTIL A SETUP BEGINS IN IT: from then on it may hold a
	// credential the setup wrote. An earlier launch of the turn, which took it
	// already, may have begun its own.
	returns := own != nil && r.TakenBy == ""
	// WHAT THIS LAUNCH HANDS THE BOX, IN THE TAKE'S OWN WRITE, so no value is in the box
	// before its record says so; behind what an earlier launch's is still to be scrubbed of.
	// SEALED ANEW EITHER WAY: no two takes write one text, which tells this launch's record
	// from that of any other of the turn ([KeptBox.asRead]).
	var handed string
	was, setErr := c.openBoxHanded(r)
	if setErr == nil {
		if r.Handed == "" {
			was = req.handed.set
		}
		handed, setErr = c.sealBoxHanded(r.Box, was)
	}
	if setErr != nil {
		log.WarnContext(ctx, "sandbox_kept_untaken", "turn_id", req.Turn.TurnID, "sandbox_id", r.Box,
			"error", setErr.Error(), "detail", "what the box was handed cannot be kept or read back, so the launch "+
				"starts in a new box")
		return keptTake{reason: executorkeep.BoxFailed}
	}
	lost, err := store.Take(ctx, r, req.Turn.TurnID, handed)
	found := r
	r.TakenBy, r.Handed, r.Cut = req.Turn.TurnID, handed, r.Cut+1
	switch {
	case returns && unasked(ctx, err):
		return giveBack(ctx, own, r, found, "", err) // ITS WRITE MAY HAVE LANDED
	case own != nil && unasked(ctx, err): // ITS TURN'S STILL, for the turn's next launch or the sweep
		return keptTake{err: fmt.Errorf("sandbox: taking the box the conversation's last turn left again: %w", err)}
	case err != nil && own == nil && (ctx.Err() != nil || !errors.Is(err, flock.ErrHeld)):
		// NOTHING WAS TAKEN, and a new box would need the same disk. Not where the records'
		// lock is stuck, which would end the conversation's launches for as long as it is.
		return c.boxUnread(ctx, req, r.Box, fmt.Errorf("recording that this turn takes it: %w", err))
	case err != nil:
		log.WarnContext(ctx, "sandbox_kept_untaken", "turn_id", req.Turn.TurnID, "sandbox_id", r.Box,
			"error", err.Error())
		return keptTake{reason: executorkeep.BoxFailed}
	case lost != "":
		return keptTake{reason: lost}
	}
	req.handed.store, req.handed.read, req.handed.by = store, r, req.Turn.TurnID
	if r.MemoryLaunch == "" && revertsSetup(m, req.Spec.Harness) {
		// NO RECORD TO BRING ITS MEMORY BACK BY, for good. Refused before
		// TakeBox, which would make a kubernetes home's new pod for nothing, and
		// after the take, so that only its taker writes why it went.
		log.WarnContext(ctx, "sandbox_kept_setup_unknown", "turn_id", req.Turn.TurnID, "sandbox_id", r.Box,
			"detail", "the kept box names no memory record, so the launch starts in a new box")
		c.dropKept(ctx, m, r, executorkeep.BoxSetupUnknown)
		return keptTake{reason: executorkeep.BoxSetupUnknown}
	}
	var box Sandbox
	var outcome executorkeep.BoxOutcome
	uncleared := c.scrubTaken(ctx, keeper, found, nil, req.handed)
	if err = uncleared; err == nil {
		box, outcome, err = keeper.TakeBox(ctx, r, req.Spec)
	}
	if err == nil {
		uncleared = c.scrubTaken(ctx, keeper, found, box, req.handed)
		err = uncleared
	}
	if own != nil && errors.Is(err, ErrBoxGone) && homeWaits(ctx, store, r) {
		return homeOutlived(ctx, r, err)
	}
	if errors.Is(err, ErrBoxGone) {
		log.WarnContext(ctx, "sandbox_kept_gone", "turn_id", req.Turn.TurnID, "sandbox_id", r.Box,
			"error", err.Error(), "detail", "the launch starts in a new box")
		loss := executorkeep.BoxGone
		if lost, ok := errors.AsType[boxLoser](err); ok {
			loss = lost.Loss()
		}
		if loss == executorkeep.BoxTaken {
			return keptTake{reason: loss} // ANOTHER LAUNCH'S NOW, its record with it
		}
		c.dropKept(ctx, m, r, loss)
		return keptTake{reason: loss}
	}
	if returns && err != nil {
		made := ""
		if box != nil {
			made = box.ID()
		}
		if uncleared != nil && !unasked(ctx, err) && !errors.Is(err, errUnrecorded) {
			found.Cut = r.Cut // THE HOME ANSWERED, and would the next launch as well: counted
		}
		back := giveBack(ctx, own, req.handed.read, found, made, err)
		if found.Cut == r.Cut {
			back.waits = &keptWait{failed: r.Cut}
		}
		if found.Cut >= maxKeptCuts {
			return c.besideKept(ctx, req, store, base, back.err)
		}
		return back
	}
	var runner Runner
	var reverted SetupReverted
	if err == nil {
		runner, req.handed.from, reverted, err = revertTaken(ctx, m, req.Spec.Harness, box, r.MemoryLaunch, r.MemoryNext)
	}
	if returns && err == nil {
		err = ctx.Err() // ENDED BEFORE THE FIRST STEP, so nothing of the setup is in the home
	}
	if returns && unasked(ctx, err) {
		return giveBack(ctx, own, req.handed.read, found, box.ID(), err)
	}
	if err == nil {
		if err = clearOwnFolder(ctx, box, req.given.OwnFolder); err == nil {
			err = setUpTakenAnew(ctx, box, req.Spec, steps, rest, prefix)
		}
	}
	if own != nil && errors.Is(err, ErrBoxGone) && homeWaits(ctx, store, r) {
		return homeOutlived(ctx, r, err)
	}
	if err != nil && box != nil {
		r = r.runningAs(box.ID()) // THE BOX TAKEN, a new pod where the cell moved the home
	}
	if errors.Is(err, ErrSetupUnknown) {
		log.WarnContext(ctx, "sandbox_kept_setup_unknown", "turn_id", req.Turn.TurnID, "sandbox_id", r.runs(),
			"error", err.Error(), "detail", "the launch starts in a new box")
		c.dropKept(ctx, m, r, executorkeep.BoxSetupUnknown)
		return keptTake{reason: executorkeep.BoxSetupUnknown}
	}
	if unasked(ctx, err) {
		// NOTHING SAID OF THE BOX: the launch was cut short, or its cell did not answer.
		log.WarnContext(ctx, "sandbox_kept_take_failed", "turn_id", req.Turn.TurnID, "sandbox_id", r.runs(),
			"error", err.Error(), "detail", "the launch ends, and the kept box waits for a later one")
		c.returnLater(ctx, m, req.handed.read, r.runs(), false, req.holds.handOver(found.Box))
		return keptTake{err: fmt.Errorf("sandbox: taking the box the conversation's last turn left: %w", err),
			waits: &keptWait{}}
	}
	if err != nil {
		// THE BOX MAY BE WHAT FAILED IT, so counted; not where the recipe says that the far
		// side is down, or what the box is handed could not be recorded.
		why, _ := WhyOf(err)
		counted := why != WhySetupUnavailable && !notHanded(err)
		log.WarnContext(ctx, "sandbox_kept_take_failed", "turn_id", req.Turn.TurnID, "sandbox_id", r.runs(),
			"error", err.Error(), "counted", counted, "detail", "the launch ends, and the kept box waits for a later one")
		c.returnLater(ctx, m, req.handed.read, r.runs(), counted, req.holds.handOver(found.Box))
		err = fmt.Errorf("sandbox: taking the box the conversation's last turn left: %w", err)
		if counted && r.Cut >= maxKeptCuts {
			return c.besideKept(ctx, req, store, base, err)
		}
		waits := &keptWait{}
		if counted {
			waits.failed = r.Cut
		}
		return keptTake{err: err, waits: waits}
	}
	log.InfoContext(ctx, "sandbox_kept_taken", "turn_id", req.Turn.TurnID, "sandbox_id", r.Box,
		"kept_turn", r.Turn, "kept_at", r.KeptAt, "outcome", string(outcome))
	_, homeOnly := keeper.(homeKeeper)
	return keptTake{box: box, runner: runner, outcome: outcome, since: r.BoxSince, reverted: reverted,
		homeOnly: homeOnly, taken: &req.handed.read}
}

// homeWaits reports whether the home r took waits again, its pod having ended in the take
// ([KubeBoxes.givingHome]). A record that does not read says no: the home is its sweep's.
func homeWaits(ctx context.Context, store KeptBoxes, r KeptBox) bool {
	left, found, err := recordOf(ctx, store, r.Turn)
	return err == nil && found && left.Turn == r.Turn && left.waiting()
}

// homeOutlived ends a launch whose pod ended in its take, the home waiting: a launch that
// went on in a new box would end its turn past the work in it.
func homeOutlived(ctx context.Context, r KeptBox, err error) keptTake {
	log.WarnContext(ctx, "sandbox_kept_take_failed", "turn_id", r.TakenBy, "sandbox_id", r.Box, "error", err.Error(),
		"detail", "the box ended in the take, and its home waits for a later launch")
	return keptTake{err: fmt.Errorf("sandbox: taking the box the conversation's last turn left: %w", err),
		waits: &keptWait{}}
}

// giveBack ends a launch whose take of taken, a box its cell records itself,
// failed for err, which says nothing of the box: the box is given back for a
// later turn's launch, never deleted, and the taker's own box, "" for none, is
// ended. found is the record as the take found it, which the box waits by again, nothing
// having been handed since. A new box would need what failed here too.
func giveBack(ctx context.Context, own SelfRecording, taken, found KeptBox, box string, err error) keptTake {
	log.WarnContext(ctx, "sandbox_kept_take_failed", "turn_id", taken.TakenBy, "sandbox_id", taken.Box,
		"error", err.Error(), "detail", "the launch ends, and the kept box waits for a later one")
	if backErr := own.GiveBack(ctx, taken, found, box); backErr != nil {
		log.ErrorContext(ctx, "sandbox_kept_not_given_back", "turn_id", taken.TakenBy, "sandbox_id", taken.Box,
			"kept_turn", taken.Turn, "error", backErr.Error(), "detail", "the kept box stays the turn's that took "+
				"it, until its pod ends or the cell's sweep finds it")
	}
	return keptTake{err: fmt.Errorf("sandbox: taking the box the conversation's last turn left: %w", err),
		waits: &keptWait{}}
}

// homeUnread ends a launch that could not learn whether its conversation's home
// waits: a later one looks for it again.
func (c *Coordinator) homeUnread(ctx context.Context, req LaunchRequest, err error) keptTake {
	log.WarnContext(ctx, "sandbox_kept_unread", "turn_id", req.Turn.TurnID, "error", err.Error(),
		"detail", "the launch ends, and a later one looks for the home again")
	return keptTake{err: fmt.Errorf("sandbox: looking for the home the conversation's last turn left: %w", err)}
}

// boxUnread ends a launch that could not learn what it has to know of the box its
// conversation's last turn left: NOT KNOWN IS NOT LOST, and a launch that went on in a new
// box would leave the work in this one behind for good. Nothing was taken.
func (c *Coordinator) boxUnread(ctx context.Context, req LaunchRequest, box string, err error) keptTake {
	log.WarnContext(ctx, "sandbox_kept_unread", "turn_id", req.Turn.TurnID, "sandbox_id", box,
		"error", err.Error(), "detail", "the launch ends, and a later one looks for the kept box again")
	return keptTake{err: fmt.Errorf("sandbox: looking for the box the conversation's last turn left: %w", err)}
}

// unasked reports whether err, of a step of a take or a keep, is no answer: its cell did
// not give one, or the caller's own context ended first. A refusal is one.
func unasked(ctx context.Context, err error) bool {
	why, _ := WhyOf(err)
	return err != nil && (ctx.Err() != nil || why == WhyProviderUnavailable)
}

// unrecorded is why this node holds no record of a box the end of a turn, at
// ended, says it kept: gone where its records began only after that, its box root
// replaced or wiped since; else not kept, for one whose box went without its
// record saying so (its taker's end, a tombstone past its age, a failed take).
// TWO CLOCKS, the node's and the log's, part only a volume's first keep by their
// skew: a turn ends on the log after its keep began the records.
func (c *Coordinator) unrecorded(ctx context.Context, m *Manager, ended time.Time) executorkeep.BoxLoss {
	began, ever, err := m.KeptBoxes().Began(ctx)
	switch {
	case err != nil:
		log.WarnContext(ctx, "sandbox_kept_unread", "error", err.Error(), "detail", "the launch starts in a new box")
		return executorkeep.BoxFailed
	case !ever || !began.IsZero() && !ended.IsZero() && ended.Before(began):
		return executorkeep.BoxGone
	}
	return executorkeep.BoxUnkept
}

// revertTaken brings the shared memory of harness in box, kept or restored from
// its seal, back to the setup of the last launch in it, whose record's digest
// from is ([SetupReverter]), or next where the box holds that one
// ([KeptBox.MemoryNext]), BEFORE [setUpTaken], so the steps run again over
// what a new box's would. It answers the launch's runner, the digest the box was
// held to and the scopes it could not bring back; [ErrSetupUnknown] is a box not to
// be taken, and says why by each record asked. Any other failure by next decides
// alone: the box may be brought back yet. It writes nothing of the launch's own.
func revertTaken(ctx context.Context, m *Manager, harness string, box Sandbox, from, next string) (
	Runner, string, SetupReverted, error) {

	runner, err := m.RunnerFor(harness)
	if err != nil {
		return nil, "", SetupReverted{}, err
	}
	reverter, ok := runner.(SetupReverter)
	if !ok {
		return runner, from, SetupReverted{}, nil
	}
	reverted, err := reverter.RevertSetup(ctx, box, from)
	if errors.Is(err, ErrSetupUnknown) && next != "" {
		byLast := err
		from = next
		reverted, err = reverter.RevertSetup(ctx, box, from)
		if errors.Is(err, ErrSetupUnknown) {
			err = fmt.Errorf("by the record of its last launch: %w; by that of the launch begun since: %w", byLast, err)
		}
	}
	if err != nil {
		return nil, "", SetupReverted{}, err
	}
	return runner, from, reverted, nil
}

// setUpTakenAnew is [setUpTaken] of a taken box's credentials and the rest of its
// steps past the first prefix, with what [Spec.Renewing] reads anew now that the
// box runs.
func setUpTakenAnew(ctx context.Context, box Sandbox, spec Spec, credentials, rest []SetupStep, prefix int) error {
	env := spec.Env
	if spec.Renewing != nil && len(credentials)+len(rest) > 0 {
		setup, renewed, err := spec.Renewing(ctx)
		if err != nil {
			return err
		}
		env = renewed
		credentials, rest = splitCredentials(setup)
	}
	return setUpTaken(ctx, box, slices.Concat(credentials, rest[prefix:]), spec.gitHosts.over(env, box.Home()))
}

// takenStepRest is how long a failed setup step of a taken box rests before its second
// try: past a dropped connection or a name server's own retry, small beside a step's limit.
const takenStepRest = 5 * time.Second

// setUpTaken runs a next turn's setup steps in box, the launch's credentials
// among them, once [revertTaken] has it back at its last setup. A STEP THAT FAILED RUNS
// ONCE MORE, from its first file ([triesAgain]): every take runs each of them again, so a
// step bears that already, and a failure that passes costs the box nothing.
func setUpTaken(ctx context.Context, box Sandbox, steps []SetupStep, env map[string]string) error {
	stop := keepProvisioning(ctx, box)
	defer stop()
	for i, step := range steps {
		one := steps[i : i+1]
		err := ApplySetup(ctx, box, one, env)
		if triesAgain(ctx, err) {
			log.WarnContext(ctx, "sandbox_kept_step_again", "sandbox_id", box.ID(), "step", step.Name,
				"error", err.Error(), "detail", "the setup step failed in the kept box and is run there once more")
			rest := time.NewTimer(takenStepRest)
			select {
			case <-ctx.Done():
				rest.Stop()
				return err
			case <-rest.C:
			}
			err = ApplySetup(ctx, box, one, env)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// triesAgain reports whether a setup step that ended in err is run a second time: not
// where no box answered or it is gone, not past the recipe's own tries ([exitTempFail]),
// and not once it used its whole time limit, which twice would double a turn's wait.
func triesAgain(ctx context.Context, err error) bool {
	if err == nil || unasked(ctx, err) || errors.Is(err, ErrBoxGone) {
		return false
	}
	failed, ok := errors.AsType[*SetupError](err)
	return ok && (!failed.Exited || failed.Exit != exitTempFail && failed.Exit != exitTimedOut)
}

// SetupReverter is a runner that brings a box a next turn takes, kept or
// restored from its seal, back to the box's last setup before its steps run
// again: each shared scope of its harness's memory to what the listing of the
// launch whose record digest from names holds, judged by content and put back
// from that launch's copy. A link a run made at any memory directory goes too, so none
// is taken for the setup's. It answers each scope it could not;
// [ErrSetupUnknown] is a box it can't vouch for, which is not taken: a last listing not
// had, of one shared scope in the home or of all, whose files a run left would load into
// the next; a record not the engine's; or a run's link it can't remove, which would pass
// for the setup's. RevertsSetup says whether the harness has a memory directory in the
// box, so a box naming no record is refused before it is taken.
type SetupReverter interface {
	RevertSetup(ctx context.Context, box Sandbox, from string) (SetupReverted, error)
	RevertsSetup() bool
}

// ErrSetupUnknown is a box of which what its setup left at its harness's memory
// directories, files or links, cannot be told from what a run did.
var ErrSetupUnknown = errors.New("sandbox: what the box's setup left at its memory directories is unknown")

// keptOf is the record of the box turn left on this node's disk, false for
// none: the host's record alone, never a cell's own ([SelfRecording]).
func (c *Coordinator) keptOf(ctx context.Context, turn string) (KeptBox, bool, error) {
	store := c.hostRecords()
	if store == nil {
		return KeptBox{}, false, nil
	}
	return recordOf(ctx, store, turn)
}

// recordOf is store's record of the box turn left, false for none. An error says that it
// may be one that was not read.
func recordOf(ctx context.Context, store KeptBoxes, turn string) (KeptBox, bool, error) {
	records, err := store.List(ctx)
	if r, found := recordFor(records, turn); found {
		return r, true, nil
	}
	return KeptBox{}, false, err
}

// KeepsBox reports whether box is kept for its turn's conversation's next turn,
// or may still be, so no sweep reclaims it ([KeptHost]): a record of it for the
// turn its run record still names, waiting or being taken, or run, that turn's
// row as read before this call and zero for none, settled and its box to keep.
// A box its harness's passes run in is the sweep's own to keep ([hostBoxFree]).
// SUCH A BOX IS ITS ENDING'S until the row says it is done with, or goes: the
// ending may be between its decision and the keep, or be finished by this
// process's successor. Asked of m, the manager that listed the box: after an
// apply that moved the box root the current one would answer from another root's
// records.
func (c *Coordinator) KeepsBox(ctx context.Context, m *Manager, box HostBox, run PendingRun) (bool, error) {
	_, store := keeperAndRecordsIn(m, box.Placement)
	if store == nil {
		return false, nil
	}
	c.kept.mu.Lock()
	keeping := c.kept.keeping[box.SandboxID]
	c.kept.mu.Unlock()
	if keeping {
		return true, nil
	}
	if run.SandboxID == box.SandboxID && run.Ending != nil && !run.BoxDone {
		now, err := c.pending.RunsNow(ctx)
		if err != nil {
			return false, err
		}
		if c.keepable(run, now) == "" {
			return true, nil
		}
	}
	records, err := store.List(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(records, func(r KeptBox) bool {
		// OR A LATER TURN'S LAUNCH MADE THE BOX ITS OWN and started no job there: given
		// back, or for the watch to give back ([Coordinator.returnTaken]).
		// One being named stands until the log has said whether its archive does.
		return r.Box == box.SandboxID && (r.naming() ||
			r.Gone == "" && (r.Turn == box.TurnID || r.waiting() || r.unstarted()))
	}), nil
}

// KeptBoxOf is the record of the box turn left, if any, as a next turn's lead
// is written from it before its launch decides: whether it may find the box
// waiting, and what its scan removed. keptOn is the node turn's end named as
// keeping it, "" for none: one kept on a node is on that node's disk, so no
// cell keeping its own records ([SelfRecording]) is asked for it, nor fails the
// read. A box such a cell let go is answered gone, by why; one whose cell did
// not answer by is a [*HomeUnread] (kept_unread.go). One a failed launch has yet
// to give back is given back first ([Coordinator.settleReturn], [Coordinator.settleDead]),
// within [heldBound] and while by's launch is not over ([HomeUnread.Over]); one whose
// seal's name is open is settled first ([Coordinator.nameSettled]).
func (c *Coordinator) KeptBoxOf(ctx context.Context, turn, keptOn string, by HomeReader) (KeptBox, bool, error) {
	waiting, end := c.whileWaiting(ctx, by.launch())
	defer end()
	if err := c.settleReturn(waiting, turn, by.Held); err != nil {
		return KeptBox{}, false, notLetGo(waiting, err)
	}
	r, found, err := c.leftBy(ctx, turn, keptOn, by)
	if err != nil || !found {
		return r, found, err
	}
	settled, err := c.settleDead(waiting, r, by.Held)
	switch {
	case err != nil:
		return KeptBox{}, false, notLetGo(waiting, err)
	case settled:
		if r, found, err = c.leftBy(ctx, turn, keptOn, by); err != nil || !found {
			return r, found, err
		}
	}
	if r.naming() {
		return c.nameSettled(waiting, r)
	}
	return r, true, nil
}

// notLetGo is err, a lead's wait for its box under waiting: the end of its launch, or, for
// a box that is stuck, an error by which the launch starts in a new one.
func notLetGo(waiting context.Context, err error) error {
	if errors.Is(err, errStillHeld) {
		return err
	}
	return &HomeUnread{Over: true, Err: waitedUntil(waiting, err)}
}

// leftBy is the record of the box turn left, as [Coordinator.KeptBoxOf] reads it.
func (c *Coordinator) leftBy(ctx context.Context, turn, keptOn string, by HomeReader) (KeptBox, bool, error) {
	r, found, err := c.keptOf(ctx, turn)
	m := c.mgr()
	if err != nil || found || m == nil || keptOn != "" {
		return r, found, err
	}
	return c.homeLeft(ctx, m, turn, by)
}

// KickKeptWatch asks the node's watch for a pass now ([Coordinator.WatchKept]),
// coalesced with one already asked.
func (c *Coordinator) KickKeptWatch() {
	select {
	case c.kept.kick <- struct{}{}:
	default:
	}
}

// RunKeptWatch runs the node's watch over its kept boxes until ctx ends: a pass
// every [KeptWatchEvery] and at each kick ([Coordinator.KickKeptWatch]).
func (c *Coordinator) RunKeptWatch(ctx context.Context) {
	ticker := time.NewTicker(KeptWatchEvery)
	defer ticker.Stop()
	for {
		c.WatchKept(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-c.kept.kick:
		}
	}
}

// WatchKept is one pass of the node's watch over its kept boxes: a box whose
// home is gone is recorded gone ([executorkeep.BoxGone]); one whose taker
// ended, or runs in another, is deleted ([Coordinator.takerLeft]), and so is a
// waiting one past [KeptBoxMaxAge], or whose setup no longer matches its seat's
// newest launch here; and a
// box whose turn's row on the executor log no longer names a session (released
// by the seat's budget, retention, absorption, retirement or the seat's
// removal, none of which the node hears of) is deleted with its record. Then
// room is made on the box disk ([Coordinator.roomFor]). The records a cell keeps
// itself ([SelfRecording]) are aged and released alike by every node's watch,
// each drop forgetting only the record as read. First, what lies among the
// host's records and is none is removed ([NodeKeptBoxes]).
func (c *Coordinator) WatchKept(ctx context.Context) {
	m := c.mgr()
	if m == nil || m.KeptBoxes() == nil {
		return
	}
	if err := m.KeptBoxes().Tidy(ctx); err != nil {
		log.WarnContext(ctx, "sandbox_kept_untidied", "error", err.Error(), "detail", "the next pass tries again")
	}
	records, err := m.KeptBoxes().List(ctx)
	if err != nil {
		log.WarnContext(ctx, "sandbox_kept_unread", "error", err.Error(),
			"detail", "the watch passes over a box whose record does not read, and where none reads, over all")
	}
	if unreadOf(err, "") != nil {
		return
	}
	// THE RUNS BUCKET'S CLOCK, read once a pass after the records: unread, the
	// pass ages no box.
	now, err := c.pending.RunsNow(ctx)
	if err != nil {
		log.WarnContext(ctx, "sandbox_runs_clock_unread", "error", err.Error(), "detail", "the watch ages no kept box")
	}
	for _, placement := range m.Placements() {
		own, ok := keeperIn(m, placement).(SelfRecording)
		if !ok {
			continue
		}
		held, err := own.KeptRecords().List(ctx)
		if err != nil {
			log.WarnContext(ctx, "sandbox_kept_unread", "placement", string(placement), "error", err.Error(),
				"detail", "the watch passes none of the cell's kept boxes")
			continue
		}
		records = append(records, held...)
	}
	for _, r := range records {
		if ctx.Err() != nil {
			return
		}
		c.watchKept(ctx, m, r, now)
	}
	for _, placement := range m.Placements() {
		if keeper := diskKeeperIn(m, placement); keeper != nil {
			_, _ = c.roomFor(ctx, m, keeper, 0) // no keep is asked for, and it logs what went unread
			break
		}
	}
	c.meterKept(ctx)
}

// takerLeft reports whether the turn that took r's box is done with it: its row
// is gone, or names another box with no launch under way. One that names none
// took r's for a launch given back, whose next takes it again. An engine that dies
// in a launch after its take leaves such a record.
func (c *Coordinator) takerLeft(ctx context.Context, store KeptBoxes, r KeptBox) bool {
	run, found, err := c.pending.Get(ctx, r.TakenBy)
	switch {
	case err != nil:
		log.DebugContext(ctx, "sandbox_kept_taker_unread", "turn_id", r.TakenBy, "error", err.Error())
		return false
	case found && (run.launching() || run.SandboxID == cmp.Or(r.pod, r.Box) || run.SandboxID == ""):
		return false
	}
	// THE RECORD AGAIN, after the row: the taker's own keep writes over the take
	// before its row goes, so r as read earlier may be a box kept since.
	records, _ := store.List(ctx) // NOT READ, it is not among them
	return slices.ContainsFunc(records, func(k KeptBox) bool {
		return k.Box == r.Box && k.Turn == r.Turn && k.TakenBy == r.TakenBy && k.Gone == ""
	})
}

// watchKept is [Coordinator.WatchKept]'s pass over one record of m's; a box
// being sealed is its seal's.
func (c *Coordinator) watchKept(ctx context.Context, m *Manager, r KeptBox, now coord.StoreNow[coord.InRuns]) {
	if c.sealing()[r.Box] {
		return
	}
	keeper := keeperIn(m, r.Placement)
	disk := onDisk(keeper)
	_, own := keeper.(SelfRecording)
	if r.TakenBy != "" {
		// THE TAKING TURN'S BOX now, which its own end keeps or reclaims; a
		// record left naming a box since gone is forgotten. A cell's own
		// record goes with its box ([KubeHomes.Meter]).
		switch {
		case own:
		case disk == nil || !disk.HoldsBox(r.Box):
			c.forgetKept(ctx, m, r)
		case !c.takerLeft(ctx, m.KeptBoxes(), r):
		case r.unstarted():
			if release, free := c.boxClaims.try(r.Box, ""); free {
				c.returnLater(ctx, m, r, r.Box, true, release)
			}
		default:
			c.dropAsRead(ctx, m, r, "")
		}
		return
	}
	if r.naming() {
		if !now.IsZero() && r.BoxSince.StoodFor(now, KeptBoxMaxAge) {
			c.stopSealing(r.Box) // ELSE its job could open the record again
			c.dropAsRead(ctx, m, r, executorkeep.BoxAged)
		} else {
			c.queueName(m, r)
		}
		return
	}
	if r.Gone == "" && keeper == nil || r.Gone != "" && c.now().Sub(r.KeptAt) >= KeptBoxMaxAge {
		// A CELL THAT KEEPS NO BOX NOW, or a tombstone no next turn read within
		// the age a box is continued in.
		c.forgetKept(ctx, m, r)
		return
	}
	if r.Gone == "" && disk != nil && !disk.HoldsBox(r.Box) {
		// ITS HOME GONE (a volume replaced or wiped, a removal by hand): its
		// next turn is told so.
		c.dropAsRead(ctx, m, r, executorkeep.BoxGone)
		return
	}
	if r.Gone == "" && !now.IsZero() && r.BoxSince.StoodFor(now, KeptBoxMaxAge) {
		c.dropAsRead(ctx, m, r, executorkeep.BoxAged)
		return
	}
	c.kept.mu.Lock()
	key, known := c.kept.keys[r.Handle]
	c.kept.mu.Unlock()
	if r.Gone == "" && known && key.key != r.SetupKey && (!own || key.supersedes(r)) {
		// A CELL'S OWN RECORD only to a key made under a LATER revision than
		// its own: the node watching may run an older one than its keeper.
		c.dropAsRead(ctx, m, r, executorkeep.BoxMismatch)
		return
	}
	switch {
	case c.restore == nil || !c.sessionReleased(ctx, r):
	case r.Gone != "":
		c.forgetKept(ctx, m, r)
	default:
		c.dropAsRead(ctx, m, r, "")
	}
}

// sessionReleased reports whether the executor log no longer names the session r's
// turn left, so no next turn continues in r's box. A COPY OF THE LOG ANSWERS FOR A
// SESSION STILL NAMED: asked of the log itself, every kept box would write it a
// record at every pass of its node's watch, for as long as it is kept, and fill it.
// A copy may lack what the log took last, a box's own capture included, so the log
// is asked before a box goes for it. One that cannot answer releases nothing.
func (c *Coordinator) sessionReleased(ctx context.Context, r KeptBox) bool {
	for _, read := range []func(context.Context, string, string) (executorkeep.TurnRow, error){
		c.restore.CopiedSession, c.restore.Session} {
		row, err := read(ctx, r.Handle, r.Turn)
		switch {
		case errors.Is(err, ErrTurnRowNotFound):
		case err != nil:
			log.DebugContext(ctx, "sandbox_kept_row_unread", "turn_id", r.Turn, "error", err.Error())
			return false
		case row.HasObject():
			return false
		}
	}
	return true
}

// archiveOff reports whether this node seals boxes and the company seals none
// ([BoxArchives.Sealing]): a box kept on another node cannot move. Not known is
// not off: the reason its ask was given is told instead.
func (c *Coordinator) archiveOff(ctx context.Context) bool {
	if c.kept.archives == nil {
		return false
	}
	_, off, _ := c.kept.archives.Sealing(ctx)
	return off != ""
}

// keptOn is this node where it keeps run's box for its conversation's next
// turn, "" where it keeps none or its record cannot be read: what run's end
// names ([executorkeep.Ending.KeptOn]), so a next turn launched on another node
// is told where the box is. An end written while a log reader reads no such end
// ([Coordinator.keptOnRead]) names none, and that next turn is told nothing of the box. Nor
// does one whose cell keeps it where every node reaches it ([SelfRecording]). One another
// node kept is named by what the row says ([PendingRun.BoxKeptOn]).
func (c *Coordinator) keptOn(ctx context.Context, run PendingRun) string {
	if on := run.BoxKeptOn; on != "" && on != c.node {
		if _, own := c.keeperOf(Placement(run.Placement)).(SelfRecording); own || !c.keptOnRead(ctx) {
			return ""
		}
		return on
	}
	r, found, err := c.keptOf(ctx, run.TurnID)
	if err != nil || !found || !r.waiting() || r.Box != run.SandboxID || !c.keptOnRead(ctx) {
		return ""
	}
	return c.node
}

// keptOnRead says every node applying the executor log reads an end naming the
// node that kept its box ([SessionPolicy.KeptOnRead]), read within
// [MediaReadersRoom]; an answer not read is no.
func (c *Coordinator) keptOnRead(ctx context.Context) bool {
	return c.logReads(ctx, func(p SessionPolicy) bool { return p.KeptOnRead })
}

// logReads is what field says of the policy the executor log's readers allow,
// read within [MediaReadersRoom]; an answer not read is no.
func (c *Coordinator) logReads(ctx context.Context, field func(SessionPolicy) bool) bool {
	if c.keep == nil {
		return false
	}
	read, cancel := context.WithTimeout(ctx, MediaReadersRoom)
	defer cancel()
	policy, err := c.keep.Policy(read)
	return err == nil && field(policy)
}
