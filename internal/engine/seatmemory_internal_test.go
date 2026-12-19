package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// memoryLog is the executor log's deletes and set read as a delete makes
// them: each write's call recorded, answered err or else applied at position
// 7; the set read answers files, or readErr.
type memoryLog struct {
	err     error
	outcome statelog.Outcome
	calls   []executordomain.Call
	keys    []string
	files   []string
	readErr error
	kept    []string
}

func (l *memoryLog) RemoveHarnessFile(_ context.Context, c executordomain.Call,
	_, _, _ string) (executordomain.HarnessResult, error) {
	return l.answer(c, "")
}

func (l *memoryLog) RemoveHarnessEntry(_ context.Context, c executordomain.Call,
	_, _, _, key string) (executordomain.HarnessResult, error) {
	return l.answer(c, key)
}

func (l *memoryLog) RemoveHarnessPlace(_ context.Context, c executordomain.Call,
	_, _, dir string) (executordomain.HarnessResult, error) {
	return l.answer(c, "place:"+dir)
}

func (l *memoryLog) answer(c executordomain.Call, key string) (executordomain.HarnessResult, error) {
	l.calls, l.keys = append(l.calls, c), append(l.keys, key)
	if l.err != nil {
		return executordomain.HarnessResult{}, l.err
	}
	outcome := l.outcome
	if outcome == "" {
		outcome = statelog.OutcomeApplied
	}
	return executordomain.HarnessResult{Result: statelog.Result{Outcome: outcome, OpID: c.OpID,
		Position: statelog.Position{Seq: 7}}, Recorded: true, RecordsKept: l.kept}, nil
}

func (l *memoryLog) HarnessSet(_ context.Context, handle, harness string,
	_ statelog.Freshness) (executordomain.HarnessRead, error) {
	set := executordomain.HarnessSet{Handle: handle, Harness: harness}
	for _, path := range l.files {
		set.Files = append(set.Files, executordomain.HarnessFile{Handle: handle, Harness: harness, Path: path})
	}
	return executordomain.HarnessRead{Set: set, Complete: true}, l.readErr
}

// memoryDelete is a delete over log, every reader past the harness record, its
// announcements kept in announced.
func memoryDelete(log *memoryLog, announced *[]types.SeatMemoryDeleted) seatMemoryDelete {
	return seatMemoryDelete{writes: log, reads: log,
		now:     func() time.Time { return time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC) },
		readers: func(context.Context, bool) string { return "" },
		announce: func(_ context.Context, ev types.SeatMemoryDeleted) {
			*announced = append(*announced, ev)
		}}
}

// memoryAsker is the person every delete here is asked by.
var memoryAsker = iam.Actor{Name: "jane", Kind: iam.ActorHuman, OperatorID: "session:jane-1"}

// notesDelete is a delete of ana's Claude Code notes, under the request asked.
func notesDelete(ask string) builtin.SeatMemoryTarget {
	return builtin.SeatMemoryTarget{Handle: "ana", Harness: "claude-code", Path: "memory/notes.md",
		Ask: ask, AskedAt: time.Date(2031, 4, 7, 8, 0, 0, 0, time.UTC)}
}

// A RETRIED DELETE WRITES ONCE: the same request sent again is published under
// the same operation, which the log takes once, while another request, or a
// call naming none, is another. An entry's delete is the entry's, under an
// operation of its own.
//
// Mutation: derive the operation from the call's instant or a fresh id, or
// leave the entry out of it, and a case goes red.
func TestARetriedDeleteWritesOnce(t *testing.T) {
	t.Parallel()
	var announced []types.SeatMemoryDeleted
	log := &memoryLog{}
	d := memoryDelete(log, &announced)
	for _, t2 := range []builtin.SeatMemoryTarget{notesDelete("key-1"), notesDelete("key-1"), notesDelete("key-2"),
		notesDelete(""), notesDelete("")} {
		if _, err := d.remove(t.Context(), memoryAsker, t2); err != nil {
			t.Fatal(err)
		}
	}
	entry := notesDelete("key-1")
	entry.Entry = "intro"
	if _, err := d.remove(t.Context(), memoryAsker, entry); err != nil {
		t.Fatal(err)
	}
	ops := make([]string, len(log.calls))
	for i, c := range log.calls {
		ops[i] = c.OpID
	}
	if ops[0] != ops[1] {
		t.Errorf("the same request sent again was published as %s and %s, want one operation", ops[0], ops[1])
	}
	for i, j := range [][2]int{{0, 2}, {3, 4}, {0, 3}, {0, 5}} {
		if ops[j[0]] == ops[j[1]] {
			t.Errorf("case %d: two different deletes share operation %s", i, ops[j[0]])
		}
	}
	if log.keys[5] != "intro" || log.keys[0] != "" {
		t.Errorf("the deletes were asked for entries %q, want the file's then the entry's", log.keys)
	}
}

// THE DELETE IS WRITTEN AS THE PERSON, never `system`: the engine's write
// (ADR-0073's amendment), carrying who asked as the record's actor, which the
// row keeps as its writer. Mutation: write it as the engine.
func TestTheDeleteIsWrittenAsThePerson(t *testing.T) {
	t.Parallel()
	var announced []types.SeatMemoryDeleted
	log := &memoryLog{}
	if _, err := memoryDelete(log, &announced).remove(t.Context(), memoryAsker, notesDelete("key-1")); err != nil {
		t.Fatal(err)
	}
	if len(log.calls) != 1 || log.calls[0].By != memoryAsker {
		t.Errorf("the delete was written as %+v, want once, as %+v", log.calls, memoryAsker)
	}
}

// EVERY DELETE IS AN AUDIT EVENT, once its record lands, naming the seat, the
// harness, the file, the entry, the person, the record's position and the files still
// holding a deleted skill's record the delete could not read; a delete
// refused, or not yet applied, announces nothing.
//
// Mutation: skip the announce, announce a refused one, or drop a field.
func TestEveryDeleteIsAnAuditEvent(t *testing.T) {
	t.Parallel()
	var announced []types.SeatMemoryDeleted
	entry := notesDelete("key-1")
	entry.Entry = "intro"
	kept := []string{"skills/.usage.json"}
	removed, err := memoryDelete(&memoryLog{kept: kept}, &announced).remove(t.Context(), memoryAsker, entry)
	if err != nil {
		t.Fatal(err)
	}
	want := types.SeatMemoryDeleted{AgentHandle: "ana", Harness: "claude-code", Path: "memory/notes.md",
		Entry: "intro", By: "jane", ByKind: string(iam.ActorHuman), OperatorID: "session:jane-1",
		Position: statelog.Position{Seq: 7}.String(), RecordsKept: kept}
	if !slices.Equal(removed.RecordsKept, kept) {
		t.Errorf("the delete answered records kept %q, want %q", removed.RecordsKept, kept)
	}
	if len(announced) != 1 || !reflect.DeepEqual(announced[0], want) {
		t.Fatalf("an applied delete announced %+v, want once, %+v", announced, want)
	}
	for name, log := range map[string]*memoryLog{
		"refused": {err: fmt.Errorf("%w: gone", executordomain.ErrNotFound), files: []string{"a.md"}},
		"pending": {outcome: statelog.OutcomePending},
	} {
		announced = nil
		_, _ = memoryDelete(log, &announced).remove(t.Context(), memoryAsker, notesDelete("key-1"))
		if len(announced) != 0 {
			t.Errorf("a %s delete announced %+v, want nothing", name, announced)
		}
	}
}

// DELETING WHAT IS GONE SAYS SO, naming the part missed: a harness keeping no
// file, a path it does not hold, an entry its file lacks; a read that fails
// names what the write implied. A definitive "not held", never a fault to
// retry. And a fleet a node of which reads no harness record yet is refused
// before anything is written.
//
// Mutation: answer the write's error as it came, or name the wrong part.
func TestDeletingWhatIsGoneSaysSo(t *testing.T) {
	t.Parallel()
	gone := fmt.Errorf("%w: ana's claude-code file", executordomain.ErrNotFound)
	for name, tc := range map[string]struct {
		log   *memoryLog
		entry string
		want  builtin.SeatMemoryPart
	}{
		"a harness keeping nothing":   {log: &memoryLog{err: gone}, want: builtin.SeatMemoryHarness},
		"a path it does not hold":     {log: &memoryLog{err: gone, files: []string{"a.md"}}, want: builtin.SeatMemoryFile},
		"an entry its file lacks":     {log: &memoryLog{err: gone, files: []string{"memory/notes.md"}}, entry: "x", want: builtin.SeatMemoryEntry},
		"an entry of a file gone":     {log: &memoryLog{err: gone, files: []string{"a.md"}}, entry: "x", want: builtin.SeatMemoryFile},
		"a read that fails, an entry": {log: &memoryLog{err: gone, readErr: errors.New("down")}, entry: "x", want: builtin.SeatMemoryEntry},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var announced []types.SeatMemoryDeleted
			target := notesDelete("key-1")
			target.Entry = tc.entry
			_, err := memoryDelete(tc.log, &announced).remove(t.Context(), memoryAsker, target)
			var notHeld *builtin.SeatMemoryNotHeld
			if !errors.As(err, &notHeld) || notHeld.Part != tc.want || !errors.Is(err, executordomain.ErrNotFound) {
				t.Errorf("the delete answered %v, want the %s not held", err, tc.want)
			}
		})
	}

	var announced []types.SeatMemoryDeleted
	log := &memoryLog{}
	d := memoryDelete(log, &announced)
	d.readers = func(context.Context, bool) string { return "node data-b reads the executor log to record version 15" }
	_, err := d.remove(t.Context(), memoryAsker, notesDelete("key-1"))
	var notYet *builtin.SeatMemoryNotYet
	if !errors.As(err, &notYet) || len(log.calls) != 0 {
		t.Errorf("a delete with a reader below the harness record answered %v after %d writes, want "+
			"refused before any", err, len(log.calls))
	}
}

// A SKILL IS DELETED BY ITS DIRECTORY, AND A FILE OF IT IS REFUSED AS ITSELF:
// the directory's delete is announced under the directory, and the writer's
// refusal of one file reaches the tool unchanged, naming the skill to delete
// instead, with nothing announced.
//
// Mutation: answer the refusal as "not held", or announce it.
func TestASkillIsDeletedByItsDirectory(t *testing.T) {
	t.Parallel()
	var announced []types.SeatMemoryDeleted
	target := builtin.SeatMemoryTarget{Handle: "ana", Harness: "claude-code", Path: "skills/deploy", Ask: "key-1",
		AskedAt: time.Date(2031, 4, 7, 8, 0, 0, 0, time.UTC)}
	if _, err := memoryDelete(&memoryLog{}, &announced).remove(t.Context(), memoryAsker, target); err != nil {
		t.Fatal(err)
	}
	if len(announced) != 1 || announced[0].Path != "skills/deploy" {
		t.Errorf("a skill's delete announced %+v, want once, under its directory", announced)
	}

	announced = nil
	part := &executordomain.PartOfSkillError{Path: "skills/deploy/go.sh", Skill: "skills/deploy"}
	log := &memoryLog{err: fmt.Errorf("remove: %w", part), files: []string{"skills/deploy/go.sh"}}
	target.Path = part.Path
	_, err := memoryDelete(log, &announced).remove(t.Context(), memoryAsker, target)
	var refused *executordomain.PartOfSkillError
	var notHeld *builtin.SeatMemoryNotHeld
	if !errors.As(err, &refused) || refused.Skill != "skills/deploy" || errors.As(err, &notHeld) ||
		len(announced) != 0 {
		t.Errorf("a file of a skill answered %v and announced %+v, want its skill named and nothing announced",
			err, announced)
	}
}

// A PLACE'S DELETE IS ITS OWN WRITE, GATED ON ITS OWN VERSION: it goes to the
// log's place delete under an operation no file's delete shares, is announced
// as a place, is refused while a reader is below the place's version though
// every reader reads the files' records, and a place the set does not hold is
// named as the place. Mutation: send it as a file's delete, derive it with the
// file's operation, gate it on the files' version, or name a missing place a
// file, and a check goes red.
func TestAPlacesDeleteIsItsOwnWriteGatedOnItsOwnVersion(t *testing.T) {
	t.Parallel()
	var announced []types.SeatMemoryDeleted
	log := &memoryLog{}
	d := memoryDelete(log, &announced)
	place := notesDelete("key-1")
	place.Path, place.Place = ".claude/projects/crewlet/memory", true
	file := notesDelete("key-1")
	file.Path = place.Path
	for _, target := range []builtin.SeatMemoryTarget{place, file} {
		if _, err := d.remove(t.Context(), memoryAsker, target); err != nil {
			t.Fatal(err)
		}
	}
	if log.keys[0] != "place:"+place.Path || log.calls[0].OpID == log.calls[1].OpID {
		t.Errorf("the place's delete was asked as %q under %s, the file's under %s; want the place's own "+
			"write under its own operation", log.keys[0], log.calls[0].OpID, log.calls[1].OpID)
	}
	if len(announced) != 2 || !announced[0].Place || announced[1].Place {
		t.Errorf("announced %+v, want the place's delete marked a place and the file's not", announced)
	}

	gated := memoryDelete(&memoryLog{}, &announced)
	gated.readers = func(_ context.Context, place bool) string {
		if place {
			return "node data-b reads the executor log to record version 23"
		}
		return ""
	}
	var notYet *builtin.SeatMemoryNotYet
	if _, err := gated.remove(t.Context(), memoryAsker, place); !errors.As(err, &notYet) {
		t.Errorf("a place's delete with a reader below its version answered %v, want refused", err)
	}
	if _, err := gated.remove(t.Context(), memoryAsker, file); err != nil {
		t.Errorf("a file's delete with every reader past the files' version answered %v", err)
	}

	missing := &memoryLog{err: fmt.Errorf("%w: no place", executordomain.ErrNotFound), files: []string{"a.md"}}
	_, err := memoryDelete(missing, &announced).remove(t.Context(), memoryAsker, place)
	var notHeld *builtin.SeatMemoryNotHeld
	if !errors.As(err, &notHeld) || notHeld.Part != builtin.SeatMemoryPlace {
		t.Errorf("a place the set does not hold answered %v, want the place not held", err)
	}
}
