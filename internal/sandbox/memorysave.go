package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A SEAT'S HARNESS MEMORY IS SAVED WHILE ITS JOB WORKS (ADR-0211): the box sends
// the files its harness changed since the last save, the node driving the box
// scrubs them as a take does and applies them, and the answer carries each text
// that stands in their place, for the job's agent to merge. The final take is the
// last save: what a save could not keep is still in the box for it.

// MemorySaver is a runner whose harness's memory is saved while its job works.
type MemorySaver interface {
	MemoryTaker

	// SavedMemoryDir is the directory whose files are saved, as the seat's set
	// names it, and false for a harness whose memory is taken at the end alone.
	SavedMemoryDir() (string, bool)

	// SaveMemory is save's files as a take of box reads the same files: scrubbed of scrub,
	// each against what the launch restored, what is no note of the seat's left out.
	SaveMemory(ctx context.Context, box Sandbox, scrub []string, save MemorySave) (MemoryTake, error)

	// TakeSavedMemory is [MemoryTaker.TakeMemory] of a job that saved: saved is each
	// file's base as the job saved it last, by path, nil for one it no longer held,
	// and takes the place of what the launch restored.
	TakeSavedMemory(ctx context.Context, box Sandbox, scrub []string, room MemoryRoom,
		ended bool, saved map[string]*executorkeep.FileBase) (MemoryTake, error)
}

// MemorySent is one file of a save as its box sent it, its path the seat's set's.
type MemorySent struct {
	Path       string
	Content    string
	Executable bool
	Removed    bool
}

// MemoryText names one text of a file the seat's set holds or keeps beside it.
type MemoryText struct {
	Path   string
	Digest string
}

// MemoryHanded is a text the job's agent was handed to merge into a file, and
// whether it said it did.
type MemoryHanded struct {
	Digest string `json:"digest"`
	Merged bool   `json:"merged,omitempty"`
}

// MemoryOpenText is a text an earlier run of the seat's left that nobody merged, which
// a launch hands its agent.
type MemoryOpenText struct {
	MemoryText
	Content string `untrusted:"fence"`

	// Lines is that Content is the lines an index's text has and the index lacks.
	Lines bool
}

// MemorySave is what one save of a job's memory asks.
type MemorySave struct {
	Files []MemorySent

	// Handed is each stored text the agent was handed, by path, and Past each text
	// kept beside the set that Files hold now.
	Handed map[string]MemoryHanded
	Past   []MemoryText

	// Deleted is each person's delete the agent was told of and has written the file
	// again since, by path ([MemoryStanding]'s).
	Deleted map[string]int64

	// There is each note the memory holds, changed or not, beside an index, each link
	// there, behind which notes may lie, and each whose removal waits.
	There []string

	// Waits is that a note's change is not among Files, or was kept nowhere before.
	Waits bool
}

// MemoryJob is what a capture says of its job, for one that saves
// ([MemorySave]).
type MemoryJob struct {
	// Running is a save, under an operation of its own that ID names; its final
	// take is not.
	Running bool
	ID      string

	// Cut is a final take of a job whose run did not end by itself: a line its index
	// lost of a note that stands is no removal.
	Cut bool

	// Waits is [MemorySave]'s.
	Waits bool

	Handed map[string]MemoryHanded
	Past   []MemoryText

	// Deleted is [MemorySave]'s.
	Deleted map[string]int64

	// Shown is each text an earlier run left that the job was shown and did not
	// merge: a final take's.
	Shown []MemoryText
}

// MemoryStanding is a file a save changed that stands as stored: Wrote the digest of
// what the job wrote, Stored that of what is stored ("" for a file removed
// meanwhile) and Content its text, empty where the answer has no room for it. Deleted,
// NoRoom and Lines are internal/executordomain's HarnessStanding's.
type MemoryStanding struct {
	Path    string
	Wrote   string
	Stored  string
	Content string `untrusted:"fence"`

	Deleted int64
	Unkept  bool // what the run wrote there is kept nowhere
	NoRoom  bool
	Lines   bool
}

// MemorySaved is what came of a save: what stands in its place, and each file that
// waits for the next, one record holding no more.
type MemorySaved struct {
	Standing []MemoryStanding
	Later    []string
}

// ErrMemoryNotSaved is a save this node does not make, for good or for now: the job
// is over or another's, its harness saves none, or another node drives its box. The
// job's final take keeps what it asked.
var ErrMemoryNotSaved = errors.New("sandbox: the run's memory is not saved here now; its end keeps it")

// ErrMemorySaveTooSoon is a save asked before its job's pause was over: its next asks
// for all this one did.
var ErrMemorySaveTooSoon = errors.New("sandbox: the run saved its memory a moment ago; its next save holds this one")

// The PAUSE BETWEEN A JOB'S SAVES, which grows with those made, as its box's helper
// keeps it (internal/notehelper's memoryPause): some 330 records in a day.
// memorySaveBurst is how many may come with no pause: a finish saves at once, however
// new the last save, and its agent is asked at most three times to merge one note, each
// answer a save more. What is still too soon loses nothing: the box holds every file,
// and the job's end takes them.
const (
	memorySavePause     = 15 * time.Second
	memorySavePauseEach = 1500 * time.Millisecond
	memorySaveBurst     = 4

	// memoryPaceKept is how long a job that saves no more is remembered: one whose take
	// another node made leaves its pace here.
	memoryPaceKept = 24 * time.Hour
)

// memorySaveWait bounds one save, past the few seconds its box waits for the answer:
// the box's login and record read, the scrub and one apply through the router. A
// save that needs more is worth less than the next, which holds all it did.
const memorySaveWait = 30 * time.Second

// memorySaves keeps a job's saves and its take apart, by launch: one at a time, and
// a take ends the save under way, whose files its box still holds.
type memorySaves struct {
	mu    sync.Mutex
	jobs  map[string]*memoryHold
	paces map[string]memoryPace
}

// memoryPace is how a job paces its saves: how many it made, and the instant its pauses
// for them are over.
type memoryPace struct {
	saves int
	over  time.Time
}

// paced counts one save of launch at now, or answers false where it is too soon.
func (s *memorySaves) paced(launch string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	pace := s.paces[launch]
	pause := memorySavePause + time.Duration(pace.saves)*memorySavePauseEach
	if pace.over.Sub(now) > (memorySaveBurst-1)*pause {
		return false
	}
	if pace.over.Before(now) {
		pace.over = now
	}
	maps.DeleteFunc(s.paces, func(_ string, p memoryPace) bool { return now.Sub(p.over) > memoryPaceKept })
	if s.paces == nil {
		s.paces = map[string]memoryPace{}
	}
	s.paces[launch] = memoryPace{saves: pace.saves + 1, over: pace.over.Add(pause)}
	return true
}

// memoryHold is one job's: turn holds a token while nobody does, users how many hold
// it or wait for it, and end ends the save that holds it.
type memoryHold struct {
	turn  chan struct{}
	users int
	end   context.CancelFunc
}

// hold waits for launch's turn until ctx ends. taking is a take's, which ends the
// save that has it. The context it answers is ctx, for a save ended by such a take.
func (s *memorySaves) hold(ctx context.Context, launch string, taking bool) (context.Context, func(), error) {
	s.mu.Lock()
	if s.jobs == nil {
		s.jobs = map[string]*memoryHold{}
	}
	job := s.jobs[launch]
	if job == nil {
		job = &memoryHold{turn: make(chan struct{}, 1)}
		job.turn <- struct{}{}
		s.jobs[launch] = job
	}
	job.users++
	if taking {
		delete(s.paces, launch)
	}
	if taking && job.end != nil {
		job.end()
	}
	s.mu.Unlock()
	leave := func() {
		if job.users--; job.users == 0 {
			delete(s.jobs, launch)
		}
	}
	select {
	case <-job.turn:
	case <-ctx.Done():
		s.mu.Lock()
		defer s.mu.Unlock()
		leave()
		return nil, nil, ctx.Err()
	}
	held, end := context.WithCancel(ctx)
	s.mu.Lock()
	if !taking {
		job.end = end
	}
	s.mu.Unlock()
	return held, func() {
		end()
		s.mu.Lock()
		defer s.mu.Unlock()
		job.end = nil
		job.turn <- struct{}{}
		leave()
	}, nil
}

// SavedMemoryDir is the directory harness's memory is saved in while a job works, as
// a seat's set names it, and false where this node saves none.
func (c *Coordinator) SavedMemoryDir(harness string) (string, bool) {
	manager := c.mgr()
	if c.memory == nil || c.keep == nil || manager == nil {
		return "", false
	}
	runner, err := manager.RunnerFor(harness)
	saver, ok := runner.(MemorySaver)
	if err != nil || !ok {
		return "", false
	}
	return saver.SavedMemoryDir()
}

// SaveMemory saves what the job of launch, run turnID's, changed of its seat's
// harness memory, or answers [ErrMemoryNotSaved] or [ErrMemorySaveTooSoon]. IT OUTLASTS
// ctx, the box's request, which waits only seconds: a save the box gave up on still
// counts, and its next asks for the same answer.
func (c *Coordinator) SaveMemory(ctx context.Context, turnID, launch string, save MemorySave) (MemorySaved, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return MemorySaved{}, fmt.Errorf("%w: this node is stopping", ErrMemoryNotSaved)
	}
	c.inflight.Add(1)
	c.mu.Unlock()
	defer c.inflight.Done()
	saving, cancel := context.WithTimeout(context.WithoutCancel(ctx), memorySaveWait)
	defer cancel()
	stop := context.AfterFunc(c.life, cancel) //nolint:contextcheck // the coordinator's own lifetime (c.life), never a caller's
	defer stop()
	saving, release, err := c.memorySaves.hold(saving, launch, false)
	if err != nil {
		return MemorySaved{}, fmt.Errorf("%w: an earlier save of the job goes on: %w", ErrMemoryNotSaved, err)
	}
	defer release()
	if !c.memorySaves.paced(launch, c.now()) {
		return MemorySaved{}, ErrMemorySaveTooSoon
	}
	return c.saveMemory(saving, turnID, launch, save)
}

// saveMemory is [Coordinator.SaveMemory] once the job's turn is its own.
func (c *Coordinator) saveMemory(ctx context.Context, turnID, launch string, save MemorySave) (MemorySaved, error) {
	row, saver, box, err := c.memorySaveOf(ctx, turnID, launch)
	if err != nil {
		return MemorySaved{}, err
	}
	scrub, err := c.scrubValues(ctx, row, box)
	if errors.Is(err, ErrHandedUnknown) {
		return MemorySaved{}, fmt.Errorf("%w: %w", ErrMemoryNotSaved, err) // nor at any later save
	}
	if err != nil {
		return MemorySaved{}, fmt.Errorf("sandbox: saving run %s's memory: %w", turnID, err)
	}
	due := memoryDue{row: row}
	due.mintedAt, err = c.memory.MintedAt(ctx, row.TurnID, row.LaunchID, row.Launch.StartedAt)
	if err != nil {
		return MemorySaved{}, fmt.Errorf("sandbox: saving run %s's memory: %w", turnID, err)
	}
	take, err := saver.SaveMemory(ctx, box, scrub, save)
	switch {
	case err != nil:
		return MemorySaved{}, fmt.Errorf("sandbox: saving run %s's memory: %w", turnID, err)
	case take.Launch == "" || take.Launch != row.Launch.MemoryLaunch:
		// AS A TAKE JUDGES IT ([Coordinator.readMemory]): no merge can trust a base
		// the run may have rewritten.
		return MemorySaved{}, fmt.Errorf("%w: its box holds another record of its launch than the launch wrote",
			ErrMemoryNotSaved)
	case take.Empty() && len(save.Past) == 0:
		return MemorySaved{}, nil
	}
	capture := due.capture(take, "")
	capture.Job = &MemoryJob{Running: true, ID: uuid.NewString(), Handed: save.Handed, Deleted: save.Deleted,
		Past: save.Past, Waits: save.Waits}
	saved, err := c.memory.SaveMemory(ctx, capture)
	if err != nil {
		return MemorySaved{}, fmt.Errorf("sandbox: saving run %s's memory: %w", turnID, err)
	}
	for i, at := range saved.Standing {
		saved.Standing[i].Content = executorkeep.WithHome(at.Content, BoxHome(box))
	}
	return saved, nil
}

// memorySaveOf is the row, the runner and the box a save of launch reads, where this
// node may make one: the job runs, nothing has taken its memory, and its box is this
// node's to drive, whose sign-in the scrub reads.
func (c *Coordinator) memorySaveOf(ctx context.Context, turnID, launch string) (PendingRun, MemorySaver, Sandbox,
	error) {

	refused := func(why string) (PendingRun, MemorySaver, Sandbox, error) {
		return PendingRun{}, nil, nil, fmt.Errorf("%w: %s", ErrMemoryNotSaved, why)
	}
	manager := c.mgr()
	if c.memory == nil || c.keep == nil || manager == nil {
		return refused("this node keeps no harness memory")
	}
	read, cancel := c.rowReadContext(ctx, c.recordBudget)
	row, found, err := c.pending.Get(read, turnID)
	cancel()
	switch {
	case err != nil:
		return PendingRun{}, nil, nil, fmt.Errorf("sandbox: reading run %s to save its memory: %w", turnID, err)
	case !found || row.LaunchID != launch:
		return refused("the run's record is gone or another job's")
	case row.Status != StatusRunning || row.Ending != nil || !row.Launch.Started || row.Launch.MemoryTaken:
		return refused("the job is over, or its start is not recorded")
	case row.LaunchNode != c.node:
		return refused("node " + row.LaunchNode + " drives its box")
	}
	box, runner, err := manager.Attach(ctx, Placement(row.Placement), row.SandboxID, row.Harness)
	if err != nil {
		return PendingRun{}, nil, nil, fmt.Errorf("sandbox: attaching run %s's box to save its memory: %w", turnID, err)
	}
	saver, ok := runner.(MemorySaver)
	if ok {
		_, ok = saver.SavedMemoryDir()
	}
	if !ok {
		return refused("its harness's memory is kept at its end alone")
	}
	return row, saver, box, nil
}

// takeJobMemory is due's take of box, a job's that may have saved: against what it
// saved last, and with what its take says of the job. Where that cannot be read the
// take goes by what the launch restored, and the apply, which judges by the same
// copies, by them ([MemoryWrites.ApplyMemory]).
func (c *Coordinator) takeJobMemory(ctx context.Context, due *memoryDue, box Sandbox,
	room MemoryRoom) (MemoryTake, error) {

	saver, ok := due.taker.(MemorySaver)
	if ok {
		_, ok = saver.SavedMemoryDir()
	}
	if !ok {
		return due.taker.TakeMemory(ctx, box, due.scrub, room, due.ended)
	}
	saved, err := c.memory.SavedMemory(ctx, due.row.AgentHandle, due.row.Harness, due.row.LaunchID)
	if err != nil {
		log.WarnContext(ctx, "harness_memory_saves_unread", "seat", due.row.AgentHandle, "run", due.row.TurnID,
			"harness", due.row.Harness, "detail", err.Error())
	}
	take, takeErr := saver.TakeSavedMemory(ctx, box, due.scrub, room, due.ended, saved)
	take.Saved = err != nil || len(saved)+len(take.Handed)+len(take.Past)+len(take.Shown) > 0
	return take, takeErr
}
