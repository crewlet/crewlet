package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A HARNESS'S OWN MEMORY TRAVELS WITH ITS SEAT (ADR-0211): a launch hands the box
// the seat's stored set for its harness ([RunRequest.Memory]), the runner
// restores it and records what it restored, and a take's final points take
// what the run changed and apply it onto the executor log through the
// engine ([MemoryWrites]). The box's record of its launch is the model's to
// rewrite, so its digest rides the run's record ([LaunchRecord.MemoryLaunch]),
// and a take whose box no longer holds that record applies nothing.

// HarnessMemory is a seat's stored memory for one harness, as a launch hands
// it to the box: every file whole, at its path under the runner's root.
type HarnessMemory struct {
	Files []HarnessMemoryFile

	// At is the log position the set was read as of, packed.
	At int64

	// Open is each text beside the set that the run's agent is handed to merge, for a
	// harness that saves as it works ([MemorySaver]).
	Open []MemoryOpenText

	// Note is what the run's brief says of this memory, "" for nothing: the
	// project it is laid for, which the seat's prompt, the same for every run,
	// cannot say. Added as the brief is handed over, so the prompt a run's
	// record carries, published before the memory is read, does not show it.
	Note string
}

// noted is brief, one a launch hands its run, with what it says of memory; an
// empty one, which the launch does not hand, stays empty.
func (m *HarnessMemory) noted(brief string) string {
	if m == nil || m.Note == "" || brief == "" {
		return brief
	}
	return brief + "\n\n" + m.Note
}

// HarnessMemoryFile is one stored file of a [HarnessMemory].
type HarnessMemoryFile struct {
	Path    string `untrusted:"name"`
	Content string `untrusted:"fence"`

	// Executable is whether the box is given it with its executable bit.
	Executable bool

	// WrittenAt is when the seat last wrote it, the time its file in the box is
	// given: Claude Code and Qwen Code tell their model a note's age by that, and
	// warn of an old one (measured). Zero is not known: the file is then as new
	// as the launch.
	WrittenAt time.Time

	// Stored is the digest of the copy the set holds, where Content is that
	// copy laid in another order for the run; "" where Content is the copy.
	Stored string

	// Store is set for a store the harness's row declares, a SQLite file:
	// Content is then empty, and its bytes are streamed into the box, never
	// held whole.
	Store *HarnessStore
}

// HarnessStore is a store's content outside its box: Size bytes whose SHA-256
// is Digest, which each Open streams from the start. A reading that is not
// them fails by its end, so its reader keeps nothing of it.
type HarnessStore struct {
	Size   int64
	Digest string
	Open   func(ctx context.Context) (io.ReadCloser, error)
}

// MemoryTake is what a runner took of its harness's memory at a take's final
// point ([MemoryTaker]): each file the run changed against what its launch
// restored, scrubbed of the values the job was handed, and each it could not
// take, named. Launch is the digest of the box's record of its launch, empty
// where the box holds none (a launch that carried nothing).
type MemoryTake struct {
	Harness string
	Launch  string
	Changes []executorkeep.FileChange
	LeftOut executorkeep.LeftOuts

	// Beside is what else the launch restored of each skill Changes changes, by
	// path and digest ([executorkeep.SkillFilesBeside]): a skill is judged whole
	// where the take is applied (internal/executordomain's HarnessTurn).
	Beside map[string]string

	// Stores holds the content of each change that keeps a store
	// ([executorkeep.FileChange]'s Binary), by its path: on this node's disk,
	// in the room the take was handed ([MemoryRoom]), so readable until the
	// take is applied.
	Stores map[string]*HarnessStore

	// Together is each store other files of the take mean nothing without: where
	// the seat's set would not hold it as the run left it, no change of those is
	// kept (internal/executordomain's HarnessTurn).
	Together []executorkeep.Together

	// Unheard is what of the memory the harness did not read and may have
	// dropped, or why nothing kept with a store is ([MemoryTake.Asked]), in
	// words for the log, though the take keeps the rest: empty for nothing.
	Unheard string

	// Check asks what the harness itself left whether the take's stores may be
	// kept, with what is kept with them (Together), nil for one with nothing to
	// ask: words for the log (Unheard), or why none of that is, unless nothing
	// answered ([ErrMemoryUnanswered]). CALLED BY THE
	// TAKE'S READER ([MemoryTake.Asked]), once the box's record is known for the
	// launch's own (Launch), which the asking goes by.
	Check func(ctx context.Context) (string, error)

	// Saved says the job saved while it ran, or that nobody could say whether it did
	// ([Coordinator.takeJobMemory]): its take is then applied though it changes
	// nothing, which ends what the log keeps of its saves.
	Saved bool

	// SetAt is the log position the job's launch read the set as of, packed, 0 where it
	// is not known: a person's delete past it is one the run does not know of.
	SetAt int64

	// Open is the path of each text kept beside the set that the job's launch handed it.
	Open []string

	// Handed, Deleted, Past and Shown are what a job that saves says of the texts its
	// agent was handed, and of the deletes it was told of ([MemoryJob]).
	Handed      map[string]MemoryHanded
	Deleted     map[string]int64
	Past, Shown []MemoryText

	// Web says the run's stream shows the harness's own web tool, which reads
	// words nobody in the company wrote and no fence names.
	Web bool
}

// Empty reports whether the take carries nothing to apply or name.
func (t MemoryTake) Empty() bool { return len(t.Changes) == 0 && t.LeftOut.Empty() }

// ErrMemoryUnanswered is a [MemoryTake]'s Check that nothing answered: its box or
// this node did not, so what the harness left is neither good nor refused.
var ErrMemoryUnanswered = errors.New("sandbox: nothing answered what the harness left of its memory")

// Asked is t once its harness was asked (Check): where that refuses it, less what
// is kept with a store ([MemoryTake.withoutStores]), named
// [executorkeep.LeftUntaken]. An error is no answer, ctx's end or
// [ErrMemoryUnanswered], and says nothing of the take.
func (t MemoryTake) Asked(ctx context.Context) (MemoryTake, error) {
	if t.Check == nil {
		return t, nil
	}
	said, err := t.Check(ctx)
	switch {
	case err == nil:
		t.Unheard = said
		return t, nil
	case ctx.Err() != nil, errors.Is(err, ErrMemoryUnanswered):
		return MemoryTake{}, err
	}
	return t.withoutStores(executorkeep.LeftUntaken, err), nil
}

// withoutStores is t less each change of a store other files are kept with and of
// those, for cause, each named for what became of the store, else why. THE REST
// STAYS: a note a person asked for is in no store, and the run's copy is the only
// one, where the stored copy of a store stands.
func (t MemoryTake) withoutStores(why executorkeep.LeftOutReason, cause error) MemoryTake {
	t.Unheard = cause.Error()
	left := executorkeep.LeftOuts{}
	left.Join(t.LeftOut)
	kept, stores := make([]executorkeep.FileChange, 0, len(t.Changes)), maps.Clone(t.Stores)
	for _, f := range t.Changes {
		of := slices.IndexFunc(t.Together, func(at executorkeep.Together) bool {
			return f.Path == at.Path || at.Holds(f.Path)
		})
		if of < 0 {
			kept = append(kept, f)
			continue
		}
		named := why
		for _, l := range t.LeftOut.Files {
			if l.Path == t.Together[of].Path {
				named = l.Why.ForWith()
			}
		}
		LeaveOut(&left, f, named, nil)
		delete(stores, f.Path)
	}
	t.Changes, t.LeftOut, t.Stores = kept, left, stores
	return t
}

// MemoryOutcome is what came of a take, as the run's record keeps it
// ([PendingStore.RecordMemoryTake]).
type MemoryOutcome struct {
	// LeftOut is what was not kept, and Taken that the job's memory is, or had
	// nothing to keep: no later read takes it.
	LeftOut executorkeep.LeftOuts
	Taken   bool

	// OpID is the operation whose word LeftOut is ([MemoryWrites.OpID]), kept
	// beside it so a take that waited settles its own.
	OpID string

	// Waits is that LeftOut is said of a take still to be applied: where the row
	// is taken it comes late, whatever it names ([PendingStore.RecordMemoryTake]).
	Waits bool

	// Web is that the job read the web ([MemoryTake.Web]), kept for the turn's
	// later jobs: the seat's set holds nothing of a job that changed no file.
	Web bool
}

// MemoryTaker is a runner that carries its harness's own memory.
type MemoryTaker interface {
	// TakeMemory takes box's memory as [MemoryTake] says, scrubbing each
	// captured file of scrub, and each store it keeps in room. Ended is that the
	// job's harness ended its run by itself: one stopped, killed or lost may
	// have been writing a file, so what an index of its lacks may be what it had
	// not written yet, and is no removal while the file a line names stands.
	TakeMemory(ctx context.Context, box Sandbox, scrub []string, room MemoryRoom, ended bool) (MemoryTake, error)

	// MemoryPlaces is each directory the harness keeps the seat's memory in,
	// by its path in the seat's set: what a read that took nothing names left
	// out ([executorkeep.LeftUntaken]). Nil where the harness carries none, and
	// a read of its box then takes none.
	MemoryPlaces() []string
}

// MemoryRoom is where a take rebuilds and holds its harness's stores: a
// directory of the take's own on this node's disk, and the room of a session's
// take ([takeRoomBytes]), waited for at the first call and answered again by
// every later one. Asked only for a box that holds a store, so a harness that
// keeps text alone never waits for it. NIL IS A JOB THAT STILL RUNS: the take
// measures each store changed and names it [executorkeep.LeftStillRunning].
type MemoryRoom func(ctx context.Context) (SessionSpool, error)

// MemoryCapture is a turn's take of its seat's harness memory, as the
// engine applies it ([MemoryWrites]).
type MemoryCapture struct {
	Handle     string
	Harness    string
	Provenance executorkeep.TurnProvenance
	Changes    []executorkeep.FileChange
	LeftOut    executorkeep.LeftOuts

	// Beside is [MemoryTake]'s, and Stores, read before the apply returns.
	Beside map[string]string
	Stores map[string]*HarnessStore

	// Together is [MemoryTake]'s.
	Together []executorkeep.Together

	// SetAt and Open are [MemoryTake]'s.
	SetAt int64
	Open  []string

	// Launch is the job's launch, State what the take found the job in and
	// MintedAt the instant [MemoryWrites.MintedAt] answered: with the seat, the
	// harness and the turn, all the apply's operation id is derived from. NEVER
	// THE CONTENT: two reads of one box can scrub it differently, and are one
	// take all the same.
	Launch   string
	State    executorkeep.TakeState
	MintedAt time.Time

	// Job is the job's word on its saves, nil for one that saved nothing.
	Job *MemoryJob
}

// MemoryWrites applies a turn's take of its harness memory onto the
// executor log: the engine's, which seals what the request has no room for
// inline and routes the apply.
type MemoryWrites interface {
	// MintedAt is the instant the apply of turn's launch is minted at: started,
	// or past the operation ledger's horizon the instant the first read of the
	// box recorded, so every read of one box derives one id. An error is the
	// coordination store's silence, and nothing may be applied without it.
	MintedAt(ctx context.Context, turn, launch string, started time.Time) (time.Time, error)

	// OpID is the operation c is applied under, a function of what names the
	// take and of nothing it holds ([MemoryCapture]).
	OpID(c MemoryCapture) string

	// ApplyMemory answers what c's apply left out, what the job is taken as, and
	// whether c waits. It is taken as c's State where its apply is on the log, by
	// this call or an earlier one of the same operation; where c waits for a node,
	// its files named [executorkeep.LeftPending]; and where every change was a
	// store left out, so nothing goes on it. [executorkeep.TakeFinal] where c is
	// none and the job's final take is on the log, which nothing of c then
	// replaces. "" where c is applied nowhere and does not wait, each file named
	// [executorkeep.LeftUnapplied].
	ApplyMemory(ctx context.Context, c MemoryCapture) (left executorkeep.LeftOuts, as executorkeep.TakeState,
		waits bool)

	// SaveMemory applies c, a running job's save ([MemoryJob]), once: it never waits,
	// and yields to the job's final take. An error is nothing known to be kept.
	SaveMemory(ctx context.Context, c MemoryCapture) (MemorySaved, error)

	// SavedMemory is each file's base as the job of launch saved it last, by path, nil
	// for one its box no longer held, and none for a job that saved nothing.
	SavedMemory(ctx context.Context, handle, harness, launch string) (map[string]*executorkeep.FileBase, error)
}

// memoryDue is a take of a run's harness memory that is due, with what the
// stores had to say before it ([Coordinator.dueMemory]).
type memoryDue struct {
	taker MemoryTaker

	// row is the run's row once the job is over: its ledger has grown with
	// every call since the read's copy was claimed.
	row PendingRun

	scrub    []string
	mintedAt time.Time

	// ended is that the job's harness ended its run by itself
	// ([memoryDue.of]); false where no read said so.
	ended bool

	// sessionBy is the instant the job's session's take must begin by
	// ([Coordinator.sessionTakeBegins]), which nothing of the memory runs past;
	// zero where the read has no deadline, or no box and so no session.
	sessionBy time.Time

	// untaken is why nothing may be taken, whatever the box holds: its scrub is
	// refused, or the box was not read. Nil where a take may be made.
	untaken error
}

// of is due as a take of the job result was collected from: ENDED BY ITSELF
// where its script recorded a clean exit nobody asked for. A loss's read, which
// collects no result, says it did not, and so does a request that ended a job's
// passes alone, which may write the memory too.
func (d *memoryDue) of(result Result) *memoryDue {
	if d != nil {
		d.ended = result.ScriptFinished && !result.HarnessCutOff && result.JobEnd == ""
	}
	return d
}

// dueMemory reads what a take of run's harness memory needs of the stores, so
// that a store that does not answer hands the read back ([ErrStoreSilent])
// before anything is taken, and the read made again finds the job as it was.
// Nil where nothing is due: no memory is carried, the row is another job's, or
// the job never started or its memory is taken ([LaunchRecord.MemoryTaken]).
// UNREAD is why no box was read, whose take then names its places alone; box is
// nil beside it.
func (c *Coordinator) dueMemory(ctx context.Context, run PendingRun, box Sandbox, runner Runner,
	unread error) (*memoryDue, error) {

	taker, ok := runner.(MemoryTaker)
	if !ok || c.memory == nil || len(taker.MemoryPlaces()) == 0 {
		return nil, nil
	}
	row, found, err := c.placingRow(ctx, time.Time{}, run.TurnID)
	switch {
	case err != nil:
		return nil, storeSilent(ctx, fmt.Errorf("sandbox: reading run %s to take its harness's memory: %w",
			run.TurnID, err))
	case !found || row.LaunchID != run.LaunchID:
		log.InfoContext(ctx, "harness_memory_not_kept", "seat", run.AgentHandle, "run", run.TurnID,
			"launch_id", run.LaunchID, "detail", "the run's record is gone or another job's")
		return nil, nil
	case row.Launch.MemoryTaken:
		return nil, nil
	case !row.Launch.Started:
		// A JOB THAT NEVER STARTED CHANGED NOTHING, and the box the row names is
		// the turn's earlier job's, taken at its own end. One whose node died
		// before its start was recorded reads the same, so it is only logged.
		log.InfoContext(ctx, "harness_memory_not_kept", "seat", run.AgentHandle, "run", run.TurnID,
			"launch_id", run.LaunchID,
			"detail", "the run's record holds no start of its job, so nothing of its harness's memory is due; "+
				"what a job whose start was not recorded changed of it is not kept")
		return nil, nil
	}
	due := &memoryDue{taker: taker, row: row, untaken: unread}
	if unread == nil {
		due.sessionBy = c.sessionTakeBegins(ctx)
		err = c.askedForMemory(ctx, func(ctx context.Context) (err error) {
			due.scrub, err = c.scrubValues(ctx, row, box)
			return err
		})
		if silent := memorySilence(ctx, run, err); silent != nil {
			return nil, silent
		}
		due.untaken = err
	}
	err = c.askedForMemory(ctx, func(ctx context.Context) (err error) {
		due.mintedAt, err = c.memory.MintedAt(ctx, row.TurnID, row.LaunchID, row.Launch.StartedAt)
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrStoreSilent, err)
		}
		return err
	})
	if silent := memorySilence(ctx, run, err); silent != nil {
		return nil, silent
	}
	return due, nil
}

// takesMemory reports whether a read of a box of harness takes its memory,
// whatever the company keeps of sessions: its launch then seals what it handed
// the box, which the take scrubs out ([Coordinator.sealHanded]).
func (c *Coordinator) takesMemory(harness string) bool {
	manager := c.mgr()
	if c.memory == nil || c.keep == nil || manager == nil {
		return false
	}
	runner, err := manager.RunnerFor(harness)
	taker, ok := runner.(MemoryTaker)
	return err == nil && ok && len(taker.MemoryPlaces()) > 0
}

// owesMemory reports whether run's job started, its harness's memory is one a
// read takes and none has. NOT whether its launch restored any: one that
// restored nothing is named untaken ([Coordinator.readMemory]).
func (c *Coordinator) owesMemory(run PendingRun) bool {
	return run.Launch.Started && !run.Launch.MemoryTaken && c.takesMemory(run.Harness)
}

// askedForMemory is one step [Coordinator.dueMemory] asks of the store, asked
// again while the store is silent within a read's room ([captureReadBudget],
// which [BoxReadBudget] counts for each).
func (c *Coordinator) askedForMemory(ctx context.Context, ask func(context.Context) error) error {
	room, cancel := c.rowReadContext(ctx, c.recordBudget)
	defer cancel()
	for attempt := 1; ; attempt++ {
		err := ask(room)
		if !errors.Is(err, ErrStoreSilent) {
			return err
		}
		wait := time.NewTimer(backoff.Doubling(attempt, c.sessionRetry, sessionRetryCeiling))
		select {
		case <-room.Done():
			wait.Stop()
			return err
		case <-wait.C:
		}
	}
}

// memorySilence is the store's silence err holds, as the read hands it back:
// ctx's own end where the read is over, as [storeSilent] has it, and nil for
// any other err.
func memorySilence(ctx context.Context, run PendingRun, err error) error {
	switch {
	case !errors.Is(err, ErrStoreSilent):
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("sandbox: taking run %s's harness memory: %w", run.TurnID, ctx.Err())
	}
	return fmt.Errorf("sandbox: taking run %s's harness memory: %w", run.TurnID, err)
}

// takeMemory takes due's harness memory from box at a read that is the job's
// last and applies it, naming on the run whatever was not kept. A box whose
// record of its launch is not the one the launch wrote has every change named
// [executorkeep.LeftUnbased], and a job still running (over false: its stop or
// cap did not end it) [executorkeep.LeftStillRunning]: no merge can trust a
// base the run may have rewritten, or a file a harness is mid-way through. A
// take that read nothing names each place [executorkeep.LeftUntaken]. A failure
// costs this turn's memory, never the take of its session, made after it.
func (c *Coordinator) takeMemory(ctx context.Context, due *memoryDue, box Sandbox, over bool) {
	if due == nil {
		return
	}
	taking, cancel := c.memoryContext(ctx, due.sessionBy)
	defer cancel()
	// NO SAVE BESIDE IT, where it cannot be waited out neither: the apply judges by
	// what the log holds then, and a save yields to it.
	if _, release, err := c.memorySaves.hold(taking, due.row.LaunchID, true); err == nil {
		defer release()
	}
	room := memorySpool{c: c}
	defer room.release()
	take, state, err := c.readMemory(taking, due, box, over, &room)
	if take.Unheard != "" && state == executorkeep.TakeFinal {
		log.WarnContext(ctx, "harness_memory_partly_kept", "seat", due.row.AgentHandle, "run", due.row.TurnID,
			"harness", take.Harness, "detail", take.Unheard)
	}
	switch {
	case err != nil:
		if errors.Is(taking.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("it was not taken within the time a box's read gives it: %w", err)
		}
		log.WarnContext(ctx, "harness_memory_not_kept", "seat", due.row.AgentHandle, "run", due.row.TurnID,
			"detail", err.Error())
		take = MemoryTake{Harness: due.row.Harness}
		for _, p := range due.taker.MemoryPlaces() {
			take.LeftOut.Add(p, executorkeep.LeftUntaken)
		}
		// THE ROW FIRST, which refuses it where another read of the job took the
		// memory, though it had nothing to put on the log. AND THE LOG'S WORD OVER
		// IT, where the final take landed and its mark did not: a node that died
		// between the two, or a host slower than its asker. One landing after
		// this marks the row itself, and replaces these names in the set.
		untaken := due.capture(take, executorkeep.TakeUntaken)
		_, wrote := c.recordMemoryTake(ctx, due, MemoryOutcome{LeftOut: take.LeftOut, OpID: c.memory.OpID(untaken)})
		if wrote && taking.Err() == nil {
			left, as, _ := c.memory.ApplyMemory(taking, untaken)
			if as == executorkeep.TakeFinal {
				c.recordMemoryTake(ctx, due, MemoryOutcome{LeftOut: left, Taken: true, OpID: c.appliedAs(untaken, as)})
			}
		}
	case take.Empty() && (!take.Saved || state != executorkeep.TakeFinal):
		// NOTHING GOES ON THE LOG for a job no read spoke of before. One whose
		// earlier read named files there, kept as that take's row, is applied
		// naming none: the row is the job's word until its next, and this is it.
		whole := due.capture(take, state)
		replaced, _ := c.recordMemoryTake(ctx, due, MemoryOutcome{Taken: state == executorkeep.TakeFinal, Web: take.Web})
		if state == executorkeep.TakeFinal && c.saidShort(whole, replaced) {
			c.memory.ApplyMemory(taking, whole)
		}
	default:
		taken := due.capture(take, state)
		left, as, waits := c.memory.ApplyMemory(taking, taken)
		c.recordMemoryTake(ctx, due, MemoryOutcome{LeftOut: left, Taken: as == executorkeep.TakeFinal, Web: take.Web,
			Waits: waits, OpID: c.appliedAs(taken, as)})
	}
}

// appliedAs is the operation the log holds capture's job taken under, as
// [MemoryWrites.ApplyMemory] answered it: the final take's where capture
// yielded to it, and otherwise capture's own, on the log or not.
func (c *Coordinator) appliedAs(capture MemoryCapture, as executorkeep.TakeState) string {
	capture.State = cmp.Or(as, capture.State)
	return c.memory.OpID(capture)
}

// saidShort reports whether opID is a take of capture's job that was not its
// final one: a read that kept nothing, whose word on the log a final take that
// found nothing changed must still replace.
func (c *Coordinator) saidShort(capture MemoryCapture, opID string) bool {
	return opID != "" && slices.ContainsFunc(executorkeep.TakeStates, func(state executorkeep.TakeState) bool {
		capture.State = state
		return state != executorkeep.TakeFinal && c.memory.OpID(capture) == opID
	})
}

// readMemory is due's take out of box and what it found the job in; an error is
// a take that read nothing.
func (c *Coordinator) readMemory(ctx context.Context, due *memoryDue, box Sandbox, over bool,
	room *memorySpool) (MemoryTake, executorkeep.TakeState, error) {

	if due.untaken != nil {
		return MemoryTake{}, "", due.untaken
	}
	rebuildIn := room.spool
	if !over {
		rebuildIn = nil // nothing of it is kept, so its stores are measured alone
	}
	take, err := c.takeJobMemory(ctx, due, box, rebuildIn)
	switch {
	case err != nil:
		return MemoryTake{}, "", err
	case take.Launch == "":
		return MemoryTake{}, "", errors.New("the job's launch restored nothing, or its box holds no record of it")
	case take.Launch != due.row.Launch.MemoryLaunch:
		return take.leftAll(executorkeep.LeftUnbased), executorkeep.TakeUnbased, nil
	case !over:
		return take.leftAll(executorkeep.LeftStillRunning), executorkeep.TakeStillRunning, nil
	}
	if take, err = c.askedOfMemory(ctx, take); err != nil {
		return MemoryTake{}, "", err
	}
	return take, executorkeep.TakeFinal, nil
}

// memoryAsks is how often a take's harness is asked at most where nothing answers:
// three times, three seconds of waits at [sessionRetryBase], which a box's short
// silence ends within.
const memoryAsks = 3

// askedOfMemory is take once its harness was asked ([MemoryTake.Asked]), asked again
// where nothing answered. THE LAST SILENCE IS TAKEN AS FINAL: a read that got this
// far is made again only where its own answer is lost, which it cannot know, so what
// it left for a next read, a note among it, would be lost. Only what is kept with a
// store is given up, named [executorkeep.LeftUnanswered].
//
// ALL ITS ASKS HAVE HALF OF WHAT THE TAKE HAS LEFT, and its end is the last silence
// too: a box that hangs holds one for [ControlTimeout], and three of them would spend
// the time the rest is applied in. Only the take's own end is an error.
func (c *Coordinator) askedOfMemory(ctx context.Context, take MemoryTake) (MemoryTake, error) {
	asking, cancel := halfLeft(ctx)
	defer cancel()
	for attempt := 1; ; attempt++ {
		asked, err := take.Asked(asking)
		switch {
		case err == nil:
			return asked, nil
		case ctx.Err() != nil:
			return MemoryTake{}, err
		case attempt == memoryAsks, asking.Err() != nil:
			return take.withoutStores(executorkeep.LeftUnanswered, err), nil
		}
		wait := time.NewTimer(backoff.Doubling(attempt, c.sessionRetry, sessionRetryCeiling))
		select {
		case <-asking.Done():
			wait.Stop()
		case <-wait.C:
		}
	}
}

// halfLeft is ctx ended once half of what it has left is over, or as ctx itself
// where it has no deadline.
func halfLeft(ctx context.Context) (context.Context, context.CancelFunc) {
	if by, ok := ctx.Deadline(); ok {
		return context.WithTimeout(ctx, time.Until(by)/2)
	}
	return context.WithCancel(ctx)
}

// capture is take as the engine applies it. A take naming files left out is
// applied with them whether or not it changes any, so the executor log keeps
// them beside the seat's set once the run's record is gone.
func (d *memoryDue) capture(take MemoryTake, state executorkeep.TakeState) MemoryCapture {
	prov := d.row.MemoryAuthors.TurnProvenance
	prov.Turn, prov.Web = d.row.TurnID, prov.Web || take.Web
	out := MemoryCapture{Handle: d.row.AgentHandle, Harness: take.Harness, Provenance: prov, Changes: take.Changes,
		LeftOut: take.LeftOut, Beside: take.Beside, Stores: take.Stores, Together: take.Together,
		SetAt: take.SetAt, Open: take.Open, Launch: d.row.LaunchID, State: state, MintedAt: d.mintedAt}
	if state == executorkeep.TakeFinal && (take.Saved || len(take.Handed)+len(take.Past)+len(take.Shown) > 0) {
		out.Job = &MemoryJob{Cut: !d.ended, Handed: take.Handed, Deleted: take.Deleted, Past: take.Past,
			Shown: take.Shown}
	}
	return out
}

// memoryUnread names run's harness memory untaken where its box was read by
// nobody, for why. The store's silence is returned, as a read's is. EVERY END
// OF A JOB ITS ROW SAYS STARTED PASSES IT OR A READ: a stop
// ([Coordinator.collectStopped]), a loss carried on ([Coordinator.carryOnLost])
// and one that ends its run ([Coordinator.keepLostSession]); made again, it is
// the same operation. Not a removed seat's, whose files go with it.
func (c *Coordinator) memoryUnread(ctx context.Context, run PendingRun, why error) error {
	manager := c.mgr()
	if manager == nil {
		return nil
	}
	runner, err := manager.RunnerFor(run.Harness)
	if err != nil {
		return nil //nolint:nilerr // no runner of this node's carries the harness, so none names its places
	}
	due, err := c.dueMemory(ctx, run, nil, runner, why)
	if err != nil {
		return err
	}
	c.takeMemory(ctx, due, nil, true)
	return nil
}

// memorySpool is one memory take's [MemoryRoom], held until its stores are
// applied and given back before the session's take asks for the same room
// ([Coordinator.takeMemory]): one take of a run holds room at a time.
type memorySpool struct {
	c     *Coordinator
	asked bool
	hold  *spoolHold
	dir   string
	at    SessionSpool
	err   error
}

func (m *memorySpool) spool(ctx context.Context) (SessionSpool, error) {
	if !m.asked {
		m.asked = true
		m.at, m.err = m.open(ctx)
	}
	return m.at, m.err
}

func (m *memorySpool) open(ctx context.Context) (SessionSpool, error) {
	hold, refused := m.c.awaitSpoolRoom(ctx, takeRoomBytes)
	if refused != nil {
		if refused.ended != nil {
			return SessionSpool{}, fmt.Errorf("sandbox: the take's time ended while it waited for room to keep "+
				"the harness's stores: %w", refused.ended)
		}
		return SessionSpool{}, fmt.Errorf("sandbox: this node's spools held their whole room (%d bytes) for %s",
			spoolRoomBytes, spoolRoomWait)
	}
	m.hold = hold
	spools, err := m.c.spoolHere()
	if err != nil {
		return SessionSpool{}, err
	}
	if m.dir, err = os.MkdirTemp(spools, "memory-*"); err != nil {
		return SessionSpool{}, fmt.Errorf("sandbox: a directory for the harness's stores on this node's disk: %w", err)
	}
	return hold.scrubbing(m.dir), nil
}

// release removes what the take kept on disk, then gives its room back.
func (m *memorySpool) release() {
	if m.dir != "" {
		if err := os.RemoveAll(m.dir); err != nil {
			log.Warn("harness_stores_not_removed", "dir", m.dir, "detail", err.Error())
		}
	}
	m.hold.release()
}

// memoryTakeWait bounds the take of a seat's harness memory out of its box: the
// scrub's wait at the text bound ([scrubWaitFor]), six minutes, since the take
// reads and scrubs files as a session's does and holds fewer bytes of them.
var memoryTakeWait = scrubWaitFor(atTextBound.limits().archive)

// memoryContext is the context a seat's harness memory is taken and applied
// under: [memoryTakeWait]. IT ENDS EARLIER WHERE THE READ'S OWN TIME IS SHORT,
// one write of the run's row before the session's take must begin
// ([memoryDue.sessionBy]): a box that answers slowly costs the turn its memory,
// never the session the next round continues, nor the row's word on what was
// lost.
func (c *Coordinator) memoryContext(ctx context.Context, sessionBy time.Time) (context.Context,
	context.CancelFunc) {

	deadline := time.Now().Add(memoryTakeWait)
	if !sessionBy.IsZero() {
		if last := sessionBy.Add(-RowBudget(c.pending, c.recordBudget)); last.Before(deadline) {
			deadline = last
		}
	}
	return context.WithDeadline(ctx, deadline)
}

// sessionTakeBegins is the instant a read under ctx must begin its session's
// take by for the take to have its whole time, its reads of the row and of who
// reads its media among it ([Coordinator.takeBy]); zero where the read has no
// deadline.
func (c *Coordinator) sessionTakeBegins(ctx context.Context) time.Time {
	last := c.takeBy(c.recordsBy(ctx))
	if last.IsZero() {
		return last
	}
	return last.Add(-(RowReadBudget(c.pending, c.recordBudget) + MediaReadersRoom + SessionTakeBudget +
		c.reserveRoom()))
}

// leftAll is take with every change named left out for why instead, ahead of
// what it already left out: applied, it changes no file and keeps the naming.
func (t MemoryTake) leftAll(why executorkeep.LeftOutReason) MemoryTake {
	var left executorkeep.LeftOuts
	for _, f := range t.Changes {
		LeaveOut(&left, f, why, t.Together)
	}
	left.Join(t.LeftOut)
	t.Changes, t.Beside, t.Stores, t.Together, t.LeftOut = nil, nil, nil, nil, left
	return t
}

// LeaveOut names change f, of a take kept with kept ([MemoryTake.Together]), left
// out for why in left, a store with its size.
func LeaveOut(left *executorkeep.LeftOuts, f executorkeep.FileChange, why executorkeep.LeftOutReason,
	kept []executorkeep.Together) {

	why = f.LeftFor(why, executorkeep.WrittenAgain(kept, f.Path))
	if f.Binary {
		left.AddStore(f.Path, why, f.Size)
		return
	}
	left.Name(f.Left(why, 0))
}

// recordMemoryTake puts came on due's run's record in one write
// ([PendingStore.RecordMemoryTake]), answering the operation whose word it
// replaced and whether the row took it. Each file named is logged too, so the
// operator sees what the turn's memory lost without opening the run. UNDER A
// CONTEXT OF ITS OWN within the read's: a take that spent its time leaves its
// own dead, and that is when there is most to say.
func (c *Coordinator) recordMemoryTake(ctx context.Context, due *memoryDue, came MemoryOutcome) (replaced string,
	wrote bool) {

	run, left := due.row, came.LeftOut
	row, cancel := c.rowContext(ctx, c.recordBudget)
	row, cancel = before(row, cancel, due.sessionBy)
	defer cancel()
	replaced, wrote, err := c.pending.RecordMemoryTake(row, run.TurnID, run.LaunchID, came)
	if err != nil {
		log.WarnContext(ctx, "harness_memory_left_out_unrecorded", "run", run.TurnID, "files", left.Files,
			"more", left.More, "detail", err.Error())
		return "", false
	}
	if wrote && !left.Empty() {
		log.InfoContext(ctx, "harness_memory_left_out", "run", run.TurnID, "files", left.Files,
			"more", left.More)
	}
	return replaced, wrote
}
