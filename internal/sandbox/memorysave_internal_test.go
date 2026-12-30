package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// savingRunner is a runner whose harness saves its memory as it works: save answers
// each save, and its takes are told what the job saved.
type savingRunner struct {
	*FakeRunner
	save  func(ctx context.Context, save MemorySave) (MemoryTake, error)
	taken func(saved map[string]*executorkeep.FileBase) MemoryTake
	ended *bool // what the take is told of its run's end, where set
}

func (savingRunner) SavedMemoryDir() (string, bool) { return "notes", true }

func (r savingRunner) SaveMemory(ctx context.Context, _ Sandbox, _ []string, save MemorySave) (MemoryTake, error) {
	return r.save(ctx, save)
}

func (r savingRunner) TakeSavedMemory(_ context.Context, _ Sandbox, _ []string, _ MemoryRoom,
	ended bool, saved map[string]*executorkeep.FileBase) (MemoryTake, error) {
	if r.ended != nil {
		*r.ended = ended
	}
	return r.taken(saved), nil
}

// saveRig is [memoryRig] whose t1 runs in a harness that saves as it works.
//
//fixedwait:bubble
func saveRig(t *testing.T) (*coordRig, *memoryApplies, *savingRunner) {
	t.Helper()
	rig, writes, _ := memoryRig(t)
	runner := &savingRunner{FakeRunner: rig.runner, save: func(_ context.Context, save MemorySave) (MemoryTake, error) {
		take := MemoryTake{Harness: "claude-code", Launch: "launch-digest", SetAt: 5, Open: []string{"notes/b.md"}}
		for _, f := range save.Files {
			take.Changes = append(take.Changes, memoryChange(f.Path, f.Content))
		}
		return take, nil
	}, taken: func(map[string]*executorkeep.FileBase) MemoryTake {
		return MemoryTake{Harness: "claude-code", Launch: "launch-digest"}
	}}
	manager, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{Direct: rig.provider},
		Runners: map[string]Runner{"claude-code": runner}})
	if err != nil {
		t.Fatal(err)
	}
	rig.coordinator.SetManager(manager)
	rig.handOver(t, "t1", HandedSecrets{})
	return rig, writes, runner
}

// A RUNNING JOB'S SAVE IS APPLIED AS ITS OWN, under no operation another save or its
// take has, and answers what stands in its place; one of a job this node may not save
// is declined, never failed: its end keeps the notes.
//
// Mutations, each red: save a job whose launch is another; save one whose box holds
// another record of its launch; save beside the node that drives the box; save once the
// memory was taken.
func TestARunningJobsNotesAreSaved(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		ctx := t.Context()
		rig, writes, runner := saveRig(t)
		writes.standing = MemorySaved{Standing: []MemoryStanding{{Path: "notes/a.md", Stored: "theirs"}}}
		job := rig.get("t1").LaunchID
		save := MemorySave{Files: []MemorySent{{Path: "notes/a.md", Content: "a"}},
			Handed: map[string]MemoryHanded{"notes/a.md": {Digest: "d", Merged: true}}, Past: []MemoryText{{Path: "notes/a.md"}},
			Deleted: map[string]int64{"notes/a.md": 7}, Waits: true}
		var ids []string
		for range 2 {
			got, err := rig.coordinator.SaveMemory(ctx, "t1", job, save)
			if err != nil || len(got.Standing) != 1 {
				t.Fatalf("SaveMemory = %+v, %v", got, err)
			}
		}
		for _, c := range writes.saves {
			if c.Job == nil || !c.Job.Running || c.Launch != job || !c.Job.Handed["notes/a.md"].Merged || len(c.Job.Past) != 1 ||
				c.Job.Deleted["notes/a.md"] != 7 || c.SetAt != 5 ||
				!slices.Equal(c.Open, []string{"notes/b.md"}) || !c.Job.Waits {
				t.Fatalf("the save was handed over as %+v of %+v", c, c.Job)
			}
			ids = append(ids, c.Job.ID)
		}
		if len(ids) != 2 || ids[0] == ids[1] || ids[0] == "" {
			t.Errorf("two saves are named %q", ids)
		}
		if got := writes.applied(); len(got) != 0 {
			t.Errorf("a save was applied as a take: %+v", got)
		}
		declined := func(name, launch string) {
			t.Helper()
			if _, err := rig.coordinator.SaveMemory(ctx, "t1", launch, save); !errors.Is(err, ErrMemoryNotSaved) {
				t.Errorf("%s: SaveMemory = %v, want it declined", name, err)
			}
		}
		declined("another job's", "another")
		whole := runner.save
		runner.save = func(ctx context.Context, save MemorySave) (MemoryTake, error) {
			take, err := whole(ctx, save)
			take.Launch = "rewritten"
			return take, err
		}
		declined("a box whose record of its launch is another", job)
		runner.save = whole
		here := rig.coordinator.node
		rig.coordinator.node = "another node"
		declined("one whose box another node drives", job)
		rig.coordinator.node = here
		due, err := rig.coordinator.dueMemory(ctx, rig.get("t1"), nil, runner, nil)
		if err != nil || due == nil {
			t.Fatalf("the job's take is due as %+v, %v", due, err)
		}
		rig.coordinator.takeMemory(ctx, due, nil, true)
		declined("one whose memory is taken", job)
		if n := len(writes.saves); n != 2 {
			t.Fatalf("%d saves were handed over, want the two", n)
		}
	})
}

// WHAT A SAVE ANSWERS WITH NAMES THE HOME OF THE JOB'S BOX: the job's helper gives the text to its agent as it
// stands there.
//
// Mutation: answer with the text as the seat keeps it.
func TestASavesAnswerNamesTheHomeOfItsBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, _ := saveRig(t)
		writes.standing = MemorySaved{Standing: []MemoryStanding{{Path: "notes/a.md", Stored: "theirs",
			Content: "at ${BOX_HOME}/a, by ${BOX_HOME!}"}}}
		got, err := rig.coordinator.SaveMemory(t.Context(), "t1", rig.get("t1").LaunchID,
			MemorySave{Files: []MemorySent{{Path: "notes/a.md", Content: "a"}}})
		if err != nil || len(got.Standing) != 1 {
			t.Fatalf("SaveMemory = %+v, %v", got, err)
		}
		if s := got.Standing[0]; s.Content != "at "+DefaultHome+"/a, by ${BOX_HOME}" || s.Stored != "theirs" {
			t.Errorf("the save answers with %+v, want the text by the box's home, under the digest it is kept by", s)
		}
	})
}

// A JOB'S TAKE ENDS THE SAVE UNDER WAY AND IS THE LAST: the save it met lands nothing
// after it, and a later one is declined.
//
// Mutation: let a save go on beside its take, and the take waits for one that never
// ends.
func TestATakeEndsTheSaveUnderWay(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, runner := saveRig(t)
		job := rig.get("t1").LaunchID
		began := make(chan struct{})
		runner.save = func(ctx context.Context, _ MemorySave) (MemoryTake, error) {
			close(began)
			<-ctx.Done()
			return MemoryTake{}, ctx.Err()
		}
		ended := make(chan error, 1)
		go func() {
			_, err := rig.coordinator.SaveMemory(t.Context(), "t1", job, MemorySave{Files: []MemorySent{{Path: "notes/a.md"}}})
			ended <- err
		}()
		select {
		case <-began:
		case err := <-ended:
			t.Fatalf("the save never reached its box: %v", err)
		}
		_, release, err := rig.coordinator.memorySaves.hold(t.Context(), job, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the save under way ended with %v", err)
		}
		release()
		if n := len(rig.coordinator.memorySaves.jobs); n != 0 {
			t.Errorf("%d jobs are still held", n)
		}
	})
}

// A SAVE THAT WAITS FOR ANOTHER GIVES UP WITH ITS TIME, and holds nothing.
func TestASaveBehindASlowOneGivesUp(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var saves memorySaves
		_, release, err := saves.hold(t.Context(), "job", false)
		if err != nil {
			t.Fatal(err)
		}
		waiting, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, _, err := saves.hold(waiting, "job", false); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the second save = %v", err)
		}
		release()
		if len(saves.jobs) != 0 {
			t.Error("a job nobody saves is still held")
		}
	})
}

// A JOB THAT SAVED IS TAKEN AGAINST WHAT IT SAVED LAST, and its take is applied though
// it changed nothing since: that ends what the log keeps of its saves. Where what it
// saved cannot be read, the take is made all the same. Whether its run ended by itself
// is told to the take and said to the log.
//
// Mutations, each red: take it as a job that never saved; pass over a take that
// changes nothing; take every run as ended, or say it was.
func TestAJobThatSavedIsTakenAgainstItsLastSave(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]error{"": nil, "what it saved does not read": errors.New("no log")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, writes, runner := saveRig(t)
				writes.saved, writes.unread = map[string]*executorkeep.FileBase{"notes/a.md": {Digest: "saved"}}, unread
				if unread != nil {
					writes.saved = nil
				}
				var told map[string]*executorkeep.FileBase
				runner.taken = func(saved map[string]*executorkeep.FileBase) MemoryTake {
					told = saved
					return MemoryTake{Harness: "claude-code", Launch: "launch-digest",
						Shown: []MemoryText{{Path: "notes/b.md", Digest: "d"}}}
				}
				run := rig.get("t1")
				due, err := rig.coordinator.dueMemory(t.Context(), run, nil, runner, nil)
				if err != nil || due == nil {
					t.Fatalf("the job's take is due as %+v, %v", due, err)
				}
				due.ended = unread == nil
				ended := !due.ended
				runner.ended = &ended
				rig.coordinator.takeMemory(t.Context(), due, nil, true)
				got := writes.applied()
				if len(got) == 1 && got[0].Job != nil && (ended != due.ended || got[0].Job.Cut == due.ended) {
					t.Errorf("of a run that ended: %t, the take was told %t and the log cut: %t", due.ended, ended,
						got[0].Job.Cut)
				}
				if len(got) != 1 || got[0].Job == nil || got[0].Job.Running || len(got[0].Job.Shown) != 1 {
					t.Fatalf("the take was applied as %+v", got)
				}
				if (told["notes/a.md"] == nil) != (unread != nil) {
					t.Errorf("the take was told the job saved %v", told)
				}
			})
		})
	}
}

// THE ENGINE KEEPS THE PAUSE BETWEEN A JOB'S SAVES AS ITS BOX DOES, four at once and no
// more: a day of them is some 330, the saves a finish asks for at once go through, and
// another job's pace is its own. Its take forgets it.
//
// Mutations, each red: let every save through; hold a finish to the pause; keep one pace
// for all; grow no pause; count a save that was too soon.
func TestTheSavesOfAJobArePaced(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, writes, _ := saveRig(t)
		job, saves := rig.get("t1").LaunchID, &rig.coordinator.memorySaves
		save := MemorySave{Files: []MemorySent{{Path: "notes/a.md", Content: "a"}}}
		for i := range memorySaveBurst + 1 {
			_, err := rig.coordinator.SaveMemory(t.Context(), "t1", job, save)
			if errors.Is(err, ErrMemorySaveTooSoon) != (i == memorySaveBurst) {
				t.Fatalf("save %d at once = %v", i+1, err)
			}
		}
		if len(writes.saves) != memorySaveBurst {
			t.Errorf("%d saves were handed over, want %d", len(writes.saves), memorySaveBurst)
		}
		now, made := time.Unix(1_800_000_000, 0), 0
		for i := range 24 * 60 * 60 {
			if saves.paced("busy", now.Add(time.Duration(i)*time.Second)) {
				made++
			}
		}
		if made < 300 || made > 360 {
			t.Errorf("a day of saves is %d, want about 330", made)
		}
		end := now.Add(24 * time.Hour)
		if !saves.paced("another", end) {
			t.Error("one job's saves hold another's back")
		}
		_, release, err := saves.hold(t.Context(), "busy", true)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if _, kept := saves.paces["busy"]; kept {
			t.Error("a job whose memory is taken keeps its pace")
		}
		if saves.paced("a week later", end.Add(7*24*time.Hour)); len(saves.paces) != 1 {
			t.Errorf("%d jobs' paces are kept a week after their last save", len(saves.paces))
		}
	})
}
