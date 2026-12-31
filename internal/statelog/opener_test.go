package statelog_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
)

// A REANCHORED CHECKPOINT NAMES ITS OWN GENERATION RECORD, which stands above it, with
// the broker's instant for it: in the row, to the runner, and nowhere on a log that
// keeps none. A row that has reached the record names none.
//
// Mutations: name no record; name one of a log that keeps none; read the row's past the
// checkpoint reaching it; say a recreated log's was a restored one's.
func TestAReanchoredCheckpointNamesItsGenerationRecord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		restored, keeps bool
		opened          uint64
	}{
		"a recreated log": {keeps: true, opened: 1},
		"a restored one":  {restored: true, keeps: true, opened: 7_001},
		"one with none":   {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			seedCursor(t, f.estate, probeStream,
				statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, reanchorCreated)
			in := reanchorInputs()
			if tc.restored {
				in.KeyedTo, in.FirstSeq, in.LastSeq = reanchorCreated, 1, 7_000
				f.log.seq = 6_999
				f.log.put("probe.object.last", "op-last", probeBody(t, 7_000, "op-last"))
				holdRecord(t, f.estate, 7_000, "op-last")
			}
			deps := f.deps(probeDomain{})
			deps.Record = probeGeneration{keeps: tc.keeps}
			if _, err := statelog.Reanchor(t.Context(), deps, in, confirmed()); err != nil {
				t.Fatalf("Reanchor: %v", err)
			}
			var want statelog.Opener
			if tc.opened > 0 {
				_, _, stored, _, _ := f.log.At(t.Context(), tc.opened)
				want = statelog.Opener{Generation: 2, Seq: tc.opened, StoredAt: statelog.AppliedInstant(stored), Restored: tc.restored}
				if tc.restored {
					want.From = 1
				}
			}
			cp, _, err := statelog.CheckpointOf(t.Context(), f.estate, probeStream)
			if err != nil || cp.Opener != want {
				t.Errorf("the checkpoint row names %+v (%v), want %+v", cp.Opener, err, want)
			}
			if len(f.runner.openers) != 1 || f.runner.openers[0] != want {
				t.Errorf("the runner was told of %+v, want %+v", f.runner.openers, want)
			}
			if judged := cp.Judged(); tc.opened > 0 && (judged.At.Seq != tc.opened || !judged.StoredAt.Equal(want.StoredAt)) ||
				tc.opened == 0 && judged != cp {
				t.Errorf("the checkpoint %+v is judged as %+v", cp, judged)
			}

			placeCursor(t, f.estate, `UPDATE statelog_cursor SET seq = ?`, max(tc.opened, cp.At.Seq))
			if cp, _, err = statelog.CheckpointOf(t.Context(), f.estate, probeStream); err != nil ||
				cp.Opener != (statelog.Opener{}) || cp.Judged() != cp {
				t.Errorf("a row that reached the record still names it: %+v (%v)", cp, err)
			}
		})
	}
}

// placeCursor changes the probe's checkpoint row as statement says.
func placeCursor(t *testing.T, db store.ReplicatedHandle, statement string, args ...any) {
	t.Helper()
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), statement, args...)
		return err
	}); err != nil {
		t.Fatalf("place the checkpoint: %v", err)
	}
}

// reanchoredBelow is a node restarted at 3, over a reanchor of its own whose record it
// was still to read at 5, stored when the probe stores that one. The log is empty.
func reanchoredBelow(t *testing.T) *applyHarness {
	t.Helper()
	h := appliedThrough(t, 3)
	placeCursor(t, h.estate, `UPDATE statelog_cursor SET generation = 2`)
	placeReanchor(t, h.estate, 2, 1, 0, statelog.Opener{Seq: 5, StoredAt: probeStoredAt(5)})
	h.rebuild(probeDomain{}, time.Time{})
	return h
}

// placeReanchor writes the row of a reanchor from one generation into another, by hand.
func placeReanchor(t *testing.T, db store.ReplicatedHandle, opened, from uint32, staleAfter uint64, opener statelog.Opener) {
	t.Helper()
	openerAt := int64(0)
	if !opener.StoredAt.IsZero() {
		openerAt = store.EncodeTime(opener.StoredAt)
	}
	placeCursor(t, db, `INSERT INTO statelog_reanchored
		(stream, generation, from_generation, stale_after, opener_seq, opener_stored_at) VALUES (?, ?, ?, ?, ?, ?)`,
		probeStream, int64(opened), int64(from), int64(staleAfter), int64(opener.Seq), openerAt)
}

// reanchorsOf is every reanchor the probe's rows stand after, the oldest first.
func reanchorsOf(t *testing.T, db statelog.ReadEstate) []string {
	t.Helper()
	var out []string
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(t.Context(), `SELECT generation, from_generation, stale_after
			FROM statelog_reanchored WHERE stream = ? ORDER BY generation`, probeStream)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var opened, from, staleAfter int64
			if err := rows.Scan(&opened, &from, &staleAfter); err != nil {
				return err
			}
			said := fmt.Sprintf("%d to %d", from, opened)
			if staleAfter > 0 {
				said += fmt.Sprintf(", stale after %d", staleAfter)
			}
			out = append(out, said)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read the reanchors: %v", err)
	}
	return out
}

// offerThrough queues the probe's own records from one sequence through another.
func (h *applyHarness) offerThrough(from, through uint64) {
	h.t.Helper()
	for seq := from; seq <= through; seq++ {
		id := string(rune('0' + seq))
		h.fetch.offer(seq, env(seq, "edit", id, "op-"+id, nil))
	}
}

// UNTIL THE ROWS HAVE READ THE RECORD OF THEIR REANCHOR, THE LOG IS JUDGED BY IT. Every
// copy of the log holds the record at the checkpoint, so that one is no evidence: another
// record in the opener's place is another history, and nothing past the checkpoint is
// applied, the ones below the opener included. The node's own record there lets it on.
//
// Mutations: judge by the checkpoint's record; keep judging by the opener once it is read;
// forget it at a restart; drop the recorded finding at one.
func TestTheLogIsJudgedByTheRecordTheReanchorAppended(t *testing.T) {
	t.Parallel()

	t.Run("its own", func(t *testing.T) {
		t.Parallel()
		h := reanchoredBelow(t)
		h.offerThrough(3, 6)
		if s := h.runner.Stance(); s.Opener.Seq != 5 {
			t.Fatalf("the restarted runner stands at %+v, want the record at 5 outstanding", s)
		}
		if err := h.run(6); err != nil {
			t.Fatalf("the loop over this node's own record: %v", err)
		}
		if s := h.runner.Stance(); s.Opener != (statelog.Opener{}) || !appliedAt(h, 4) {
			t.Fatalf("past the record the runner stands at %+v, applied at 4: %v", s, appliedAt(h, 4))
		}
		// READ, IT IS A RECORD LIKE ANY OTHER, which a later write of its subject replaces.
		h.fetch.rewrite(5, otherHistory)
		if diverged, err := h.runner.VerifyCheckpoint(t.Context()); err != nil || diverged != nil {
			t.Fatalf("once read, the record is still what the log is judged by: %v, %v", diverged, err)
		}
	})

	t.Run("another node's", func(t *testing.T) {
		t.Parallel()
		h := reanchoredBelow(t)
		h.offerThrough(3, 4)
		h.fetch.offerStored(5, otherHistory, env(5, "edit", "5", "op-other-5", nil))
		if err := h.run(5); !errors.Is(err, statelog.ErrLogDiverged) {
			t.Fatalf("the loop over another node's record in its place = %v, want the divergence stop", err)
		}
		if appliedAt(h, 4) || appliedAt(h, 5) || h.runner.Committed().Seq != 3 {
			t.Fatalf("the other history was applied: %v", h.applier.seen())
		}
		for _, want := range []string{"generation 2", "at sequence 5", "restored", "reanchor"} {
			if msg := h.runner.StreamIdentity().Error(); !strings.Contains(msg, want) {
				t.Errorf("the refusal %q does not name %q", msg, want)
			}
		}
		// RECALLED at a restart, over a log that no longer holds the record it was found by.
		h.rebuild(probeDomain{}, time.Time{})
		h.fetch.offerStored(9, otherHistory.Add(time.Second), env(9, "edit", "9", "op-other-9", nil))
		if recalled, err := h.runner.VerifyCheckpoint(t.Context()); err != nil ||
			!errors.Is(recalled, statelog.ErrLogDiverged) || !strings.Contains(recalled.Error(), "generation 2") {
			t.Fatalf("a restarted node's finding = %v (%v), want the same one", recalled, err)
		}
	})
}

// A LOG THAT ENDS BELOW THE REANCHOR'S RECORD LOST IT, whatever it holds at the
// checkpoint: neither a read nor a write is answered until the end reaches the record
// again. Seen through the health too, whose position the log still holds.
//
// Mutations: compare the end with the checkpoint alone; clear the verdict at the
// checkpoint; leave the health to its position.
func TestALogThatLostTheReanchorsRecordIsNotLevel(t *testing.T) {
	t.Parallel()
	h := reanchoredBelow(t)
	h.offerThrough(1, 4)
	stance := h.runner.Stance()
	if established, _ := h.runner.ObserveEnd(stance, 4); !established {
		t.Fatal("a log ending at 4 is not found to have lost the record at 5")
	}
	identity := h.runner.Identity()
	if !errors.Is(identity.Err, statelog.ErrAheadOfLog) || !identity.OpenerLost ||
		!strings.Contains(identity.Err.Error(), "recorded at sequence 5") {
		t.Fatalf("the identity is %+v, want the lost record named", identity)
	}
	last := uint64(4)
	health := statelog.Health{Position: stance.At, LastSeq: &last, OpenerLost: identity.OpenerLost}
	if !health.AheadOfLog() {
		t.Fatal("the health reads as level with a log that lost the reanchor's record")
	}
	if _, reached := h.runner.ObserveEnd(stance, 4); reached {
		t.Fatal("the same end cleared the verdict")
	}
	if _, reached := h.runner.ObserveEnd(h.runner.Stance(), 5); !reached || h.runner.Identity().OpenerLost {
		t.Fatal("the end reaching the record did not clear the verdict")
	}
}

// A TRIM PAST THE RECORD IS NOT ANOTHER HISTORY. The rows account for everything up to the
// record, whose instant is the newest of all of it: judged by what they consumed alone, a
// trim that removed it reads as one of a record they never saw.
//
// Mutation: leave the newest instant at the checkpoint's.
func TestATrimPastTheReanchorsRecordIsNoDivergence(t *testing.T) {
	t.Parallel()
	log := &timedLog{first: 7, last: 9, stored: map[uint64]time.Time{7: probeStoredAt(7), 9: probeStoredAt(9)}}
	cp := statelog.Checkpoint{At: statelog.Position{Stream: "S", Generation: 2, Seq: 3}, KeyedTo: reanchorCreated,
		StoredAt: probeStoredAt(3), NewestAt: probeStoredAt(3),
		Opener: statelog.Opener{Seq: 5, StoredAt: probeStoredAt(5), From: 1}}
	for removed, want := range map[uint64]bool{5: false, 6: true} {
		_, another, err := statelog.CheckpointDiverged(t.Context(), log, cp,
			statelog.TrimWord{Of: func(context.Context, time.Time, uint64) (statelog.Removed, error) {
				// WHAT THE TRIM REMOVED AT 5 OR BELOW, by the newest instant: the record's own,
				// or a later one in its place.
				return statelog.Removed{Below: 6, NewestAt: probeStoredAt(removed)}, nil
			}})
		if err != nil || another != want {
			t.Errorf("a trim that removed one stored at %s up to the record at 5 is another history: %v (%v), want %v",
				probeStoredAt(removed), another, err, want)
		}
	}
}

// WHETHER THE ROWS CAN GO ON FROM WHERE THEY STAND once the log lost their reanchor's
// record: only where it still holds the record they stand on and everything past it, and
// not after a restored reanchor, whose checkpoint stood at an end they held it all below.
//
// Mutations, one a row: each condition dropped; answer once the record was read; look at
// the newest lost reanchor alone.
func TestAReanchorIsRepeatedOnlyWhereTheRowsCanGoOn(t *testing.T) {
	t.Parallel()
	cp := func(edit func(*statelog.Checkpoint)) statelog.Checkpoint {
		c := statelog.Checkpoint{At: statelog.Position{Stream: "S", Generation: 2, Seq: 30},
			Opener: statelog.Opener{Generation: 2, Seq: 40, From: 1}}
		if edit != nil {
			edit(&c)
		}
		return c
	}
	for name, tc := range map[string]struct {
		cp      statelog.Checkpoint
		first   uint64
		last    uint64
		another bool
		repeats bool
	}{
		"the log holds all past them":  {cp(nil), 1, 35, false, true},
		"it ends at them":              {cp(nil), 1, 30, false, true},
		"it begins right past them":    {cp(nil), 31, 35, false, true},
		"it is trimmed past them":      {cp(nil), 32, 35, false, false},
		"it ends below them":           {cp(nil), 1, 29, false, false},
		"another record is under them": {cp(nil), 1, 35, true, false},
		"a restored one": {cp(func(c *statelog.Checkpoint) { c.Opener.Restored = true }),
			1, 35, false, false},
		"they read the record":  {cp(func(c *statelog.Checkpoint) { c.At.Seq = 40 }), 1, 45, false, false},
		"no reanchor placed it": {cp(func(c *statelog.Checkpoint) { c.Opener = statelog.Opener{} }), 1, 35, false, false},
	} {
		got := statelog.RepeatOf(tc.cp, nil, statelog.LogEnds{First: tc.first, Last: tc.last}, tc.another)
		if (got != nil) != tc.repeats || got != nil && got.From != 1 {
			t.Errorf("%s: RepeatOf = %+v, want one: %v", name, got, tc.repeats)
		}
	}
	// THE EARLIER ONES LOST ALONG WITH IT are done again too, from before the first.
	twice := cp(func(c *statelog.Checkpoint) { c.At.Generation, c.Opener.Generation, c.Opener.From = 6, 6, 4 })
	with := []statelog.Opener{{Generation: 4, Seq: 36, From: 1}}
	if got := statelog.RepeatOf(twice, with, statelog.LogEnds{First: 1, Last: 35}, false); got == nil || got.From != 1 {
		t.Errorf("over two lost reanchors RepeatOf = %+v, want it from before the first", got)
	}
	with[0].Restored = true
	if got := statelog.RepeatOf(twice, with, statelog.LogEnds{First: 1, Last: 35}, false); got != nil {
		t.Errorf("where the first was a restored log's RepeatOf = %+v, want none", got)
	}
}

// repeatedInputs is a node at 30 of generation 2, whose reanchor there from 1 a restore
// took from the log, which another node has written up to 45 since.
func repeatedInputs() statelog.ReanchorInputs {
	in := reanchorInputs()
	in.KeyedTo = reanchorCreated.Truncate(time.Microsecond)
	in.FirstSeq, in.LastSeq, in.Position, in.Highest = 1, 45, 30, 30
	in.Generation, in.Opener, in.Diverged = 2, 40, true
	in.Repeats = &statelog.Repeat{From: 1}
	return in
}

// A REPEATED REANCHOR FOLLOWS THE LOG FROM WHERE THE LOST ONE DID, with that one's number
// void as well as its own predecessors'. What another node wrote under the number is
// discarded only on the operator's word. Where the rows can't go on it is the restored case.
//
// Mutations: send it to the log's end; void from the lost generation on, not after the
// one before it; discard unasked; compare a peer's reach with the checkpoint alone.
func TestARepeatedReanchorGoesOnFromTheRowsOwnCheckpoint(t *testing.T) {
	t.Parallel()
	in := repeatedInputs()
	plan, err := statelog.PermitReanchor(in, confirmed())
	if err != nil || plan.Case != statelog.ReanchorRepeated || !plan.Case.Valid() || plan.Cursor != 30 ||
		plan.Generation != 3 || plan.From != 1 {
		t.Fatalf("PermitReanchor = %+v (%v), want it repeated from 30, into 3 and voiding after 1", plan, err)
	}

	in.Diverged, in.LastSeq = false, 39
	if which, at, err := in.Case(); which != statelog.ReanchorRepeated || at != 30 || err != nil {
		t.Errorf("over a log ending one below the lost record: %s at %d (%v), want it repeated at 30", which, at, err)
	}
	in.LastSeq = 40
	if _, _, err := in.Case(); !errors.Is(err, statelog.ErrReanchorRefused) {
		t.Errorf("over a log that reaches the record and is not another's: %v, want nothing to re-anchor", err)
	}

	in = repeatedInputs()
	in.Unheld = &statelog.TailRecord{Seq: 44, Kind: "edit", Subject: "object.x", Writer: "node-c", OpID: "op-lost"}
	if _, err := statelog.PermitReanchor(in, confirmed()); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(err.Error(), "op-lost") || !strings.Contains(err.Error(), "discard flag") ||
		!strings.Contains(err.Error(), statelog.MoveAside) {
		t.Errorf("unasked over another node's record = %v, want it named with both ways out", err)
	}
	guard := confirmed()
	guard.Discard = true
	if plan, err := statelog.PermitReanchor(in, guard); err != nil || plan.Discarded == nil || plan.Discarded.Seq != 44 {
		t.Errorf("on the operator's word = %+v (%v), want the record at 44 discarded", plan, err)
	}

	in.Repeats = nil
	if which, at, err := in.Case(); which != statelog.ReanchorRestored || at != 45 || err != nil {
		t.Errorf("where the rows can't go on: %s at %d (%v), want the restored case at the end", which, at, err)
	}

	// A PEER BETWEEN THE CHECKPOINT AND THE LOST RECORD holds nothing past what these rows
	// were to read.
	in = repeatedInputs()
	in.Highest, in.Ahead = 35, []statelog.AheadPeer{{Held: statelog.HeldThere,
		GivenUp: statelog.GivenUp{Node: "node-c", Generation: in.Generation, Seq: 35}}}
	if _, err := statelog.PermitReanchor(in, confirmed()); err != nil {
		t.Errorf("a peer at 35, below the lost record: %v", err)
	}
	in.Highest, in.Ahead[0].Seq = 41, 41
	if _, err := statelog.PermitReanchor(in, confirmed()); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(err.Error(), "this node is at 40") {
		t.Errorf("a peer past the lost record: %v, want the refusal to say this node reaches 40", err)
	}
}

// RECORDS A RESTORED LOG LOST TO THE TRIM ARE SAID, though nothing on it can name them any
// more. The rows stand at 30, the log came back shorter than their reanchor's record and
// was trimmed to 36 since: following it from its end would go on without 31 to 35.
//
// Mutations: go on without a word; say it where the log begins right past the rows, on a
// domain whose nodes each follow from their own rows, or of a log followed from its start.
func TestARestoredReanchorSaysWhichRecordsAreGone(t *testing.T) {
	t.Parallel()
	trimmed := func(first uint64) statelog.ReanchorInputs {
		in := repeatedInputs()
		in.FirstSeq, in.LastSeq, in.Repeats = first, 45, nil
		return in
	}
	in := trimmed(36)
	_, err := statelog.PermitReanchor(in, confirmed())
	said, told := statelog.Tell(err)
	if !errors.Is(err, statelog.ErrReanchorRefused) || !told || !strings.Contains(said, "from 31 to 35 are gone") ||
		!strings.Contains(said, "discard flag") || !strings.Contains(said, statelog.MoveAside) {
		t.Errorf("unasked over records that are gone = %v, want them said with both ways out", err)
	}
	guard := confirmed()
	guard.Discard = true
	if plan, err := statelog.PermitReanchor(in, guard); err != nil || plan.Discarded != nil ||
		plan.Gone == nil || *plan.Gone != (statelog.GoneRecords{From: 31, To: 35}) {
		t.Errorf("on the operator's word = %+v (%v), want it to go on without 31 to 35", plan, err)
	}
	in.Unheld = &statelog.TailRecord{Seq: 44, Kind: "edit", Subject: "object.x", Writer: "node-c", OpID: "op-lost"}
	_, err = statelog.PermitReanchor(in, confirmed())
	if said, _ := statelog.Tell(err); !strings.Contains(said, "op-lost") || !strings.Contains(said, "from 31 to 35") {
		t.Errorf("over a record it holds as well the refusal says %q, want both", said)
	}

	own, recreated := trimmed(36), trimmed(36)
	own.ClaimsIdentity, own.Start = false, 36
	recreated.StreamCreatedAt = recreated.StreamCreatedAt.Add(time.Hour)
	for name, in := range map[string]statelog.ReanchorInputs{
		"it begins right past the rows": trimmed(31), "a log each node keeps": own, "a log built again": recreated,
	} {
		if gone := in.Gone(); gone != nil {
			t.Errorf("%s: records from %d to %d are said to be gone, want none", name, gone.From, gone.To)
		}
	}
}

// swappedLog answers another node's record at the sequence a reanchor appended its own at.
type swappedLog struct{ *reanchorLog }

func (s swappedLog) At(ctx context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	subject, _, stored, ok, err := s.reanchorLog.At(ctx, seq)
	return subject, []byte(`{"gen":2,"writer":"node-b"}`), stored.Add(time.Hour), ok, err
}

// THE RECORD READ BACK IS THIS NODE'S, or nothing is committed: a restore between the append
// and the read lets another node's land on the sequence, and the rows would take it for the
// one that opened their generation.
//
// Mutation: name whatever stands there.
func TestAReanchorNamesNoOtherNodesRecordAsItsOwn(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, reanchorCreated)
	deps := f.deps(probeDomain{})
	deps.Stream = swappedLog{f.log}
	_, err := statelog.Reanchor(t.Context(), deps, reanchorInputs(), confirmed())
	if said, told := statelog.Tell(err); err == nil || !told || !strings.Contains(said, "re-run the reanchor") {
		t.Errorf("over another node's record at its sequence = %v, want it to stop and say to re-run", err)
	}
	if cp, _, err := statelog.CheckpointOf(t.Context(), f.estate, probeStream); err != nil || cp.At.Generation != 1 {
		t.Errorf("the checkpoint is %+v (%v), want it where it was", cp, err)
	}
}

// writtenIn lands an ordinary record writer wrote in generation gen.
func writtenIn(t *testing.T, f *reanchorFixture, gen uint32, writer string) uint64 {
	t.Helper()
	seq := f.log.seq + 1
	e := env(seq, "edit", "c", "op-"+string(rune('a'+seq)), nil)
	e.Gen, e.Writer = gen, writer
	body, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return f.log.put("probe.object.c", e.OpID, body)
}

// openedBy lands the record with which writer opened generation gen.
func openedBy(t *testing.T, f *reanchorFixture, gen uint32, writer string) uint64 {
	t.Helper()
	rec, _, err := probeGeneration{keeps: true}.GenerationRecord(statelog.GenerationFacts{Generation: gen, Writer: writer})
	if err != nil {
		t.Fatal(err)
	}
	return f.log.put(probePrefix+"."+rec.Subject.String(), rec.OpID, rec.Payload)
}

// WHAT WAS WRITTEN IN A GENERATION OF A LOG BUILT AGAIN IS VOID AT ANY NUMBER, though these
// rows stood at a higher one of the stream before: they went through none of its. What was
// written there in none is what everybody follows, and is kept.
//
// Mutation: void from these rows' own number on.
func TestARecreatedReanchorVoidsEveryGenerationOfTheNewLog(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		evicted []uint32
		next    uint32
	}{
		"none":            {nil, 4},
		"below its own":   {[]uint32{2}, 4},
		"on both sides":   {[]uint32{5, 2}, 6},
		"above its own":   {[]uint32{5}, 6},
		"the higher last": {[]uint32{5, 7}, 8},
	} {
		in := reanchorInputs()
		in.Generation = 3
		for _, gen := range tc.evicted {
			in.Abandon(gen)
		}
		plan, err := statelog.PermitReanchor(in, confirmed())
		if err != nil || plan.Case != statelog.ReanchorRecreated || plan.From != 0 || plan.Generation != tc.next {
			t.Errorf("%s: %+v (%v), want every generation void and %d opened", name, plan, err, tc.next)
		}
	}
}

// voidedLog is a log another node re-anchored at sequence 2 under generation 2: a record
// before its opener, then what each generation given after it wrote, from node-c.
func voidedLog(t *testing.T, f *reanchorFixture, after ...uint32) {
	t.Helper()
	writtenIn(t, f, 1, "node-c")
	openedBy(t, f, 2, "node-b")
	for _, gen := range after {
		writtenIn(t, f, gen, "node-c")
	}
}

// A REPEATED REANCHOR NAMES THE NEWEST RECORD ITS ROW MAKES VOID, by what each record says
// and not by where it stands: one a node wrote in the generation before, right past
// another's opener, is history these rows go on along. Another node's opener counts, since
// writing it is all that node may have done. A generation between the lost number and the
// one before it is asked about like the lost one, and so is one whose opener isn't on the
// log. An evicted node's records and this node's own openers are not.
//
// Mutations: name whatever stands past the opener; ask about the lost number alone; start
// at an opener; skip another's opener; walk past the checkpoint; name an evicted node's, or
// this node's opener; take this node's own ordinary record for one.
func TestARepeatedReanchorNamesTheNewestRecordItsRowMakesVoid(t *testing.T) {
	t.Parallel()
	evicted := func(_ context.Context, node string, _ uint32, _ uint64) (bool, error) { return node == "node-x", nil }
	for name, tc := range map[string]struct {
		write func(*testing.T, *reanchorFixture)
		opens uint32
		after uint64
		want  uint64
	}{
		"nothing past the opener":                 {func(t *testing.T, f *reanchorFixture) { voidedLog(t, f) }, 3, 0, 2},
		"the older generation's past it":          {func(t *testing.T, f *reanchorFixture) { voidedLog(t, f, 1) }, 3, 0, 2},
		"the lost number's below it":              {func(t *testing.T, f *reanchorFixture) { voidedLog(t, f, 2, 1) }, 3, 0, 3},
		"past every number it skips":              {func(t *testing.T, f *reanchorFixture) { voidedLog(t, f, 2, 3, 5) }, 3, 0, 3},
		"a number between, its opener on the log": {func(t *testing.T, f *reanchorFixture) { voidedLog(t, f, 2) }, 4, 0, 3},
		"no opener on the log": {func(t *testing.T, f *reanchorFixture) {
			writtenIn(t, f, 1, "node-c")
			writtenIn(t, f, 2, "node-d")
			writtenIn(t, f, 1, "node-c")
		}, 3, 0, 2},
		"at the rows' own checkpoint": {func(t *testing.T, f *reanchorFixture) { voidedLog(t, f, 2, 1) }, 3, 3, 0},
		"right past it":               {func(t *testing.T, f *reanchorFixture) { voidedLog(t, f, 2, 1) }, 3, 2, 3},
		"an evicted node's alone": {func(t *testing.T, f *reanchorFixture) {
			openedBy(t, f, 2, "node-x")
			writtenIn(t, f, 2, "node-x")
		}, 3, 0, 0},
		"below an evicted node's": {func(t *testing.T, f *reanchorFixture) {
			writtenIn(t, f, 2, "node-c")
			writtenIn(t, f, 2, "node-x")
		}, 3, 0, 1},
		"this node's own opener": {func(t *testing.T, f *reanchorFixture) { openedBy(t, f, 2, "node-a") }, 3, 0, 0},
		"this node's own record": {func(t *testing.T, f *reanchorFixture) { writtenIn(t, f, 2, "node-a") }, 3, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			tc.write(t, f)
			got, err := statelog.VoidedTail(t.Context(), probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true}, f.log,
				statelog.RepeatVoids{From: 1, Opens: tc.opens, After: tc.after, Last: f.log.seq, Node: "node-a", Gone: evicted})
			if err != nil || (got == nil) != (tc.want == 0) || got != nil && got.Seq != tc.want {
				t.Fatalf("VoidedTail = %+v (%v), want the record at %d (none for 0)", got, err, tc.want)
			}
		})
	}

	// WHO IS EVICTED UNREAD is no answer: neither named nor passed over.
	f := newReanchorFixture(t)
	writtenIn(t, f, 2, "node-c")
	unread := errors.New("no answer")
	if _, err := statelog.VoidedTail(t.Context(), probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true}, f.log,
		statelog.RepeatVoids{From: 1, Opens: 3, Last: 1, Node: "node-a",
			Gone: func(context.Context, string, uint32, uint64) (bool, error) { return false, unread }}); !errors.Is(err, unread) {
		t.Errorf("with the evictions unread = %v, want that said", err)
	}
}

// A SEQUENCE THAT HOLDS NONE IS NOT PASSED OVER: the log keeps every record between its
// ends, so the broker lost it, and it may be the very record the reanchor would make void.
// What the rows consumed already is not asked about, so none is missed there.
//
// Mutations: step over the one the broker lost; walk back to the record the rows stand on.
func TestARepeatedReanchorStopsAtARecordTheBrokerLost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lost  []uint64
		after uint64
		stops uint64
	}{
		"between two it holds":       {lost: []uint64{3}, after: 1, stops: 3},
		"right past the rows":        {lost: []uint64{3}, after: 2, stops: 3},
		"where the rows stand":       {lost: []uint64{3}, after: 3},
		"below them, as a trim does": {lost: []uint64{1, 2}, after: 3},
	} {
		f := newReanchorFixture(t)
		for range 4 {
			writtenIn(t, f, 1, "node-c")
		}
		f.log.forget(tc.lost...)
		got, err := statelog.VoidedTail(t.Context(), probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true}, f.log,
			statelog.RepeatVoids{From: 1, Opens: 3, After: tc.after, Last: 4, Node: "node-a"})
		var missing *statelog.MissingRecord
		if got != nil || errors.As(err, &missing) != (tc.stops > 0) || tc.stops == 0 && err != nil ||
			missing != nil && missing.Seq != tc.stops {
			t.Errorf("lost %s: VoidedTail = %+v (%v), want it stopped at %d (0 for not at all)", name, got, err, tc.stops)
		}
	}
}

// THE REPEATED TRANSITION, WHOLE: the consumer and the checkpoint stay at the rows'
// position, the row voids every generation after the one before the lost reanchor and
// names the new record, and what lands in the other generation between the reading and
// the append is asked about too.
//
// Mutations: put the checkpoint below its own record; void lower generations past it, as a
// restored one does; take what landed since for named; forget what the first walk named.
func TestARepeatedReanchorsTransitionKeepsTheCheckpoint(t *testing.T) {
	t.Parallel()
	stage := func(t *testing.T) (*reanchorFixture, statelog.ReanchorInputs) {
		t.Helper()
		f := newReanchorFixture(t)
		seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 2, Seq: 1}, reanchorCreated)
		voidedLog(t, f, 2, 1)
		in := repeatedInputs()
		in.LastSeq, in.Position, in.Highest, in.Opener = 2, 1, 1, 7
		return f, in
	}

	t.Run("unasked", func(t *testing.T) {
		t.Parallel()
		f, in := stage(t)
		if _, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed()); !errors.Is(err, statelog.ErrReanchorRefused) ||
			!strings.Contains(err.Error(), "discard flag") {
			t.Fatalf("over a record landed since the reading = %v, want a refusal naming the flag", err)
		}
		if at, _ := cursorOf(t, f.estate, probeStream); at.Generation != 2 || len(f.consumer.after) != 0 {
			t.Fatalf("a refused reanchor moved the checkpoint to %s and the consumer to %v", at, f.consumer.after)
		}
	})

	// THE BROKER LOST IT since, so nobody can name it.
	t.Run("over a record lost since", func(t *testing.T) {
		t.Parallel()
		f, in := stage(t)
		f.log.forget(3)
		guard := confirmed()
		guard.Discard = true
		_, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, guard)
		if said, _ := statelog.Tell(err); !strings.Contains(said, "holds no record at 3") || !strings.Contains(said, "Nothing was committed") {
			t.Fatalf("over a record lost since the reading = %v, want what works for it said", err)
		}
	})

	// THE LOG CAME BACK SHORTER between the reading and the append, so what stands on it
	// now is not what the reading asked about.
	t.Run("cut short since", func(t *testing.T) {
		t.Parallel()
		f, in := stage(t)
		in.LastSeq = 9
		in.Opener = 12
		if _, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed()); err == nil ||
			!strings.Contains(err.Error(), "ends at 4 now, and ended at 9") || f.log.seq != 4 {
			t.Fatalf("over a log cut short since the reading = %v with the log at %d, want that said and nothing landed", err, f.log.seq)
		}
	})

	// AN ATTEMPT THAT STOPPED AFTER ITS RECORD is finished by the next, whose reading
	// asked about all below that record already.
	t.Run("finished by a later run", func(t *testing.T) {
		t.Parallel()
		f, in := stage(t)
		in.Opened = openedBy(t, f, 3, "node-a")
		in.LastSeq, in.Opener = in.Opened, 12
		in.Unheld = &statelog.TailRecord{Seq: 3, Kind: "edit", Subject: "object.c", Writer: "node-c", OpID: "op-lost"}
		guard := confirmed()
		guard.Discard = true
		plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, guard)
		if err != nil || plan.Generation != 3 || plan.Discarded == nil || plan.Discarded.Seq != 3 {
			t.Fatalf("Reanchor = %+v (%v), want it finished into 3, discarding the record at 3", plan, err)
		}
	})

	t.Run("on the operator's word", func(t *testing.T) {
		t.Parallel()
		f, in := stage(t)
		in.LastSeq = 4
		in.Unheld = &statelog.TailRecord{Seq: 3, Kind: "edit", Subject: "object.c", Writer: "node-c", OpID: "op-lost"}
		const readmit = "node-c, which wrote that record, is evicted"
		if err := in.Discarding(); err == nil || strings.Contains(err.Error(), readmit) {
			t.Errorf("Discarding = %v, want it asked, and no word of an eviction", err)
		}
		in.GonePeers = []string{"node-c"}
		if err := in.Discarding(); err == nil || !strings.Contains(err.Error(), readmit) {
			t.Errorf("Discarding = %v, want its evicted writer readmitted first", err)
		}
		guard := confirmed()
		guard.Discard = true
		plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, guard)
		if err != nil || plan.Case != statelog.ReanchorRepeated || plan.Generation != 3 || plan.Discarded == nil ||
			plan.Discarded.Seq != 3 {
			t.Fatalf("Reanchor = %+v (%v), want it repeated into 3, discarding the record at 3", plan, err)
		}
		if len(f.consumer.after) != 1 || f.consumer.after[0] != 1 {
			t.Errorf("the consumer resumes after %v, want 1", f.consumer.after)
		}
		if got, want := reanchorsOf(t, f.estate), []string{"1 to 3"}; !slices.Equal(got, want) {
			t.Errorf("the rows stand after the reanchors %v, want %v", got, want)
		}
		cp, _, err := statelog.CheckpointOf(t.Context(), f.estate, probeStream)
		if err != nil || cp.At != (statelog.Position{Stream: probeStream, Generation: 3, Seq: 1}) ||
			cp.Opener.Seq != 5 || cp.Opener.From != 1 || cp.Opener.Restored {
			t.Errorf("the checkpoint is %+v (%v), want generation 3 at 1 following the log to 5", cp, err)
		}
	})
}

// A REANCHOR THAT LEAVES THE CHECKPOINT WHERE IT WAS KEEPS WHAT THE ONES BEFORE IT MADE
// VOID, for the rows still have those records to come: what a generation abandoned
// before it wrote, and what a restored one overtook. What was written in the generation
// between, which the rows stood in, is their history and is applied. One done again takes
// the place of the one it repeats, and of no other.
//
// Mutations: keep the last reanchor's rule alone; widen it back over all of them; keep the
// lost one's; go back past a reanchor the log still holds.
func TestAReanchorKeepsWhatTheOnesBeforeItMadeVoid(t *testing.T) {
	t.Parallel()
	abandons := func(t *testing.T, f *reanchorFixture, gen, evicted uint32, last uint64) {
		t.Helper()
		in := reanchorInputs()
		in.KeyedTo, in.Generation, in.Abandoned = reanchorCreated, gen, evicted
		in.Position, in.Highest, in.FirstSeq, in.LastSeq = 10, 10, 1, last
		in.Skipped.Through = last // counted, and none of it anybody's
		f.log.seq = last
		if plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed()); err != nil ||
			plan.Case != statelog.ReanchorAbandoned || plan.Generation != evicted+1 || plan.Cursor != 10 {
			t.Fatalf("the abandoned reanchor past %d = %+v (%v)", evicted, plan, err)
		}
	}
	repeats := func(t *testing.T, f *reanchorFixture, gen, from uint32, last uint64) {
		t.Helper()
		in := repeatedInputs()
		in.Generation, in.Repeats = gen, &statelog.Repeat{From: from}
		in.Position, in.Highest, in.LastSeq, in.Opener = 10, 10, last, last+5
		f.log.seq = last
		if plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed()); err != nil ||
			plan.Case != statelog.ReanchorRepeated || plan.Generation != gen+1 || plan.Cursor != 10 {
			t.Fatalf("the reanchor into %d done again = %+v (%v)", gen, plan, err)
		}
	}
	for name, tc := range map[string]struct {
		stage   func(*testing.T, *reanchorFixture)
		stands  []string
		written map[uint64]uint32 // the generation of each record past the checkpoint
		applied []uint64
	}{
		"an abandoned one": {
			func(t *testing.T, f *reanchorFixture) { abandons(t, f, 1, 2, 14); abandons(t, f, 3, 4, 18) },
			[]string{"1 to 3", "3 to 5"},
			map[uint64]uint32{11: 1, 12: 2, 13: 1, 14: 2, 15: 3, 16: 2, 17: 3, 18: 4, 19: 5}, []uint64{11, 13, 15, 17, 19},
		},
		"a restored one": {
			func(t *testing.T, f *reanchorFixture) {
				in := reanchorInputs()
				in.KeyedTo, in.Position, in.Highest, in.FirstSeq, in.LastSeq = reanchorCreated, 20, 20, 1, 10
				f.log.seq = 9
				f.log.put("probe.object.last", "op-last", probeBody(t, 10, "op-last"))
				holdRecord(t, f.estate, 10, "op-last")
				if plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed()); err != nil ||
					plan.Case != statelog.ReanchorRestored || plan.StaleAfter != 11 {
					t.Fatalf("the restored reanchor = %+v (%v)", plan, err)
				}
				abandons(t, f, 2, 3, 15)
			},
			[]string{"1 to 2, stale after 11", "2 to 4"},
			map[uint64]uint32{11: 2, 12: 1, 13: 2, 14: 3, 15: 1, 16: 4}, []uint64{11, 13, 16},
		},
		"an abandoned one, lost and done again": {
			func(t *testing.T, f *reanchorFixture) { abandons(t, f, 1, 2, 14); repeats(t, f, 3, 1, 12) },
			[]string{"1 to 4"},
			map[uint64]uint32{11: 1, 12: 2, 13: 4, 14: 3, 15: 1, 16: 4}, []uint64{11, 13, 15, 16},
		},
		"two abandoned ones, the later done again": {
			func(t *testing.T, f *reanchorFixture) {
				abandons(t, f, 1, 2, 11)
				abandons(t, f, 3, 4, 18)
				repeats(t, f, 5, 3, 15)
			},
			[]string{"1 to 3", "3 to 6"},
			map[uint64]uint32{11: 2, 12: 3, 13: 1, 14: 4, 15: 3, 16: 6, 17: 5, 18: 2}, []uint64{12, 13, 15, 16},
		},
		"one done again, then an abandoned one": {
			func(t *testing.T, f *reanchorFixture) {
				abandons(t, f, 1, 2, 14)
				repeats(t, f, 3, 1, 12)
				abandons(t, f, 4, 5, 16)
			},
			[]string{"1 to 4", "4 to 6"},
			map[uint64]uint32{11: 2, 12: 1, 13: 4, 14: 3, 15: 5, 16: 4, 17: 6}, []uint64{12, 13, 16, 17},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, f := newApplyHarness(t, probeDomain{}), newReanchorFixture(t)
			f.estate = h.estate
			seedCursor(t, h.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 10}, reanchorCreated)
			tc.stage(t, f)
			if got := reanchorsOf(t, h.estate); !slices.Equal(got, tc.stands) {
				t.Errorf("the rows stand after the reanchors %v, want %v", got, tc.stands)
			}
			h.rebuild(probeDomain{}, reanchorCreated)
			for _, seq := range slices.Sorted(maps.Keys(tc.written)) {
				e := env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil)
				e.Gen = tc.written[seq]
				_, _, stored, ok, _ := f.log.At(t.Context(), seq)
				if !ok {
					stored = reanchorCreated.Add(time.Duration(seq) * time.Second)
				}
				h.fetch.offerStored(seq, stored, e)
			}
			if err := h.run(slices.Max(slices.Collect(maps.Keys(tc.written)))); err != nil {
				t.Fatalf("run: %v", err)
			}
			var applied []uint64
			for seq := range tc.written {
				if appliedAt(h, seq) {
					applied = append(applied, seq)
				}
			}
			slices.Sort(applied)
			if !slices.Equal(applied, tc.applied) {
				t.Errorf("of the records written in %v the rows applied %v, want %v", tc.written, applied, tc.applied)
			}
		})
	}
}

// EVERY REANCHOR A RESTORE TOOK IS FOUND, not the newest alone: the rows had read the record
// of none of them. The log it left is another node's to write, so one in the place of an
// earlier record is as lost as an end below it, and a record still there ends the search.
//
// Mutations: look at the newest alone; at the end alone; answer one the rows have read;
// go on past one the log holds.
func TestARestoreThatTookSeveralReanchorsIsSeenWhole(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	placeCursor(t, h.estate, `UPDATE statelog_cursor SET generation = 9`)
	for i, opened := range []uint32{2, 5, 7, 9} {
		seq := []uint64{3, 5, 8, 12}[i]
		placeReanchor(t, h.estate, opened, opened-1, 0, statelog.Opener{Seq: seq, StoredAt: probeStoredAt(seq)})
	}
	cp, _, err := statelog.CheckpointOf(t.Context(), h.estate, probeStream)
	if err != nil || cp.Opener.Generation != 9 || cp.Opener.Seq != 12 {
		t.Fatalf("the checkpoint is %+v (%v), want it to name the record at 12 that opened 9", cp, err)
	}
	earlier, err := statelog.EarlierOpeners(t.Context(), h.estate, cp)
	if err != nil {
		t.Fatal(err)
	}
	generations := func(openers []statelog.Opener) []uint32 {
		out := []uint32{}
		for _, o := range openers {
			out = append(out, o.Generation)
		}
		return out
	}
	if got := generations(earlier); !slices.Equal(got, []uint32{7, 5}) {
		t.Fatalf("the earlier openers still to read are %v, want 7 and 5", got)
	}
	other := probeStoredAt(5).Add(time.Hour)
	for name, tc := range map[string]struct {
		last   uint64
		stored map[uint64]time.Time
		want   []uint32
	}{
		"the log holds both":                  {10, map[uint64]time.Time{5: probeStoredAt(5), 8: probeStoredAt(8)}, []uint32{}},
		"it ends below the later":             {7, map[uint64]time.Time{5: probeStoredAt(5)}, []uint32{7}},
		"another stands in the later's place": {10, map[uint64]time.Time{5: probeStoredAt(5), 8: other}, []uint32{7}},
		"it ends below both":                  {4, nil, []uint32{7, 5}},
		"others stand in both places":         {10, map[uint64]time.Time{5: other, 8: other}, []uint32{7, 5}},
	} {
		got, err := statelog.LostWith(t.Context(), &timedLog{first: 1, last: tc.last, stored: tc.stored}, cp, earlier, tc.last,
			statelog.TrimWord{})
		if err != nil || !slices.Equal(generations(got), tc.want) {
			t.Errorf("%s: lost with it are %v (%v), want %v", name, generations(got), err, tc.want)
		}
	}
	// AND WHERE A TRIM TOOK ONE, by what it says stood there. Mutation: ask it nothing.
	for stood, want := range map[time.Time][]uint32{probeStoredAt(5): {7}, other: {7, 5}} {
		got, err := statelog.LostWith(t.Context(), &timedLog{first: 6, last: 10, stored: map[uint64]time.Time{6: other, 8: other}}, cp, earlier, 10,
			statelog.TrimWord{Exact: true, Of: func(context.Context, time.Time, uint64) (statelog.Removed, error) {
				return statelog.Removed{Below: 6, LastAt: stood, LeftAt: other}, nil
			}})
		if err != nil || !slices.Equal(generations(got), want) {
			t.Errorf("a trim took the record at 5, stored at %s: lost with it are %v (%v), want %v", stood, generations(got), err, want)
		}
	}
}

// A VOID RECORD THIS BUILD CAN'T READ IS DROPPED, NOT KEPT. Kept, it would outlive the
// rows that made it void: the restored reanchor here removes them, and the upgraded build
// would then apply what an abandoned generation wrote.
//
// Mutations: ask the reanchors' rules after a record is retained; count it as retained.
func TestAVoidRecordThisBuildCannotReadIsNotKept(t *testing.T) {
	t.Parallel()
	for name, restoredSince := range map[string]bool{"upgraded at once": false, "restored in between": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, f := newApplyHarness(t, probeDomain{}), newReanchorFixture(t)
			f.estate = h.estate
			seedCursor(t, h.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 10}, reanchorCreated)
			in := reanchorInputs()
			in.KeyedTo, in.Generation, in.Abandoned = reanchorCreated, 1, 2
			in.Position, in.Highest, in.FirstSeq, in.LastSeq = 10, 10, 1, 12
			in.Skipped.Through = 12
			f.log.seq = 12
			if _, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed()); err != nil {
				t.Fatal(err)
			}
			h.rebuild(probeDomain{}, reanchorCreated)
			offerUnread(t, h, f, 11, 2)
			offerWritten(t, h, f, 12, 1)
			offerWritten(t, h, f, 13, 3)
			if err := h.run(13); err != nil {
				t.Fatal(err)
			}
			if kept := deferredCount(t, h.estate); kept != 0 {
				t.Errorf("%d records are kept, want none: the one unread is void", kept)
			}
			if restoredSince {
				restoredFrom(t, h, 3, 13, 12)
			}
			upgradedReads(t, h)
			if appliedAt(h, 11) {
				t.Error("the upgraded build applied a record the abandoned generation wrote")
			}
		})
	}
}

// A RECORD KEPT UNREAD IS THE ROWS' HISTORY, and no reanchor since makes it void: the rows
// consumed it before. A restored log ends below it and the reanchor's own record takes a
// lower sequence, which alone would read as having overtaken it.
//
// Mutations: ask the reanchors' rules again as the upgraded build applies it.
func TestARecordKeptUnreadOutlivesARestoredReanchor(t *testing.T) {
	t.Parallel()
	h, f := newApplyHarness(t, probeDomain{}), newReanchorFixture(t)
	seedCursor(t, h.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 10}, reanchorCreated)
	h.rebuild(probeDomain{}, reanchorCreated)
	offerUnread(t, h, f, 11, 1)
	offerWritten(t, h, f, 12, 1)
	if err := h.run(12); err != nil {
		t.Fatal(err)
	}
	if kept := deferredCount(t, h.estate); kept != 1 {
		t.Fatalf("%d records are kept, want the one unread: the premise fails", kept)
	}
	restoredFrom(t, h, 1, 12, 5)
	upgradedReads(t, h)
	if !appliedAt(h, 11) {
		t.Error("the upgraded build dropped a record these rows had consumed before the reanchor")
	}
}

// A MALFORMED RECORD IS SAID ONCE, whatever reanchor stands between its commit and the next
// start: one applied before is behind the checkpoint the rows go on from, and one kept
// unread leaves its table in the transaction that applies it.
//
// Mutation: leave a kept record where it is once it is applied, and the second start says it
// again.
func TestAMalformedRecordIsSaidOnceAcrossAReanchor(t *testing.T) {
	t.Parallel()
	h, f := newApplyHarness(t, probeDomain{}), newReanchorFixture(t)
	seedCursor(t, h.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 10}, reanchorCreated)
	h.rebuild(probeDomain{}, reanchorCreated)
	wrong := map[uint64][]string{11: {"it names no turn"}, 12: {"it names no seat"}}
	h.applier.malformed = wrong
	offerUnread(t, h, f, 11, 1)
	offerWritten(t, h, f, 12, 1)
	if err := h.run(12); err != nil {
		t.Fatal(err)
	}
	if said := h.counter(metrics.StatelogRecordsMalformed); said != 1 {
		t.Fatalf("%d malformed records were counted, want the one applied: the other is kept unread", said)
	}
	restoredFrom(t, h, 1, 12, 5)
	for i, want := range []uint64{1, 0} {
		h.rebuild(upgradedDomain{reads: needsLater}, reanchorCreated)
		h.applier.malformed = wrong
		readsNext(t, h)
		if said := h.counter(metrics.StatelogRecordsMalformed); said != want {
			t.Errorf("start %d after the reanchor counted %d malformed records, want %d", i+1, said, want)
		}
	}
}

// offerWritten hands h's applier the record at seq, written in gen, under the instant f's
// log has for it.
func offerWritten(t *testing.T, h *applyHarness, f *reanchorFixture, seq uint64, gen uint32) {
	t.Helper()
	offerAt(t, h, f, seq, gen, nil)
}

// offerUnread is [offerWritten] of a record only a later build reads.
func offerUnread(t *testing.T, h *applyHarness, f *reanchorFixture, seq uint64, gen uint32) {
	t.Helper()
	offerAt(t, h, f, seq, gen, needsLater)
}

func offerAt(t *testing.T, h *applyHarness, f *reanchorFixture, seq uint64, gen uint32, needs []string) {
	t.Helper()
	letter := string(rune('a' + seq))
	e := env(seq, "edit", letter, "op-"+letter, needs)
	e.Gen = gen
	_, _, stored, ok, err := f.log.At(t.Context(), seq)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		stored = reanchorCreated.Add(time.Duration(seq) * time.Second)
	}
	h.fetch.offerStored(seq, stored, e)
}

// restoredFrom re-anchors h's rows, at seq of gen, over a log restored to end at last, a
// record they hold.
func restoredFrom(t *testing.T, h *applyHarness, gen uint32, seq, last uint64) {
	t.Helper()
	f := newReanchorFixture(t)
	f.estate, f.log.seq = h.estate, last-1
	f.log.put("probe.object.last", "op-last", probeBody(t, last, "op-last"))
	holdRecord(t, h.estate, last, "op-last")
	in := reanchorInputs()
	in.KeyedTo, in.Generation, in.Position, in.Highest, in.FirstSeq, in.LastSeq = reanchorCreated, gen, seq, seq, 1, last
	if plan, err := statelog.Reanchor(t.Context(), f.deps(probeDomain{}), in, confirmed()); err != nil ||
		plan.Case != statelog.ReanchorRestored {
		t.Fatalf("the restored reanchor = %+v (%v)", plan, err)
	}
}

// upgradedReads restarts h under the build that reads what it kept, up to one more record.
func upgradedReads(t *testing.T, h *applyHarness) {
	t.Helper()
	h.rebuild(upgradedDomain{reads: needsLater}, reanchorCreated)
	readsNext(t, h)
}

// readsNext runs h over one more record of its rows' generation.
func readsNext(t *testing.T, h *applyHarness) {
	t.Helper()
	at, _ := cursorOf(t, h.estate, probeStream)
	e := env(at.Seq+1, "edit", "z", "op-z", nil)
	e.Gen = at.Generation
	h.fetch.offerStored(at.Seq+1, reanchorCreated.Add(time.Duration(at.Seq+1)*time.Second), e)
	if err := h.run(at.Seq + 1); err != nil {
		t.Fatal(err)
	}
}

// deferredCount is how many records db keeps for a build that reads them.
func deferredCount(t *testing.T, db store.ReplicatedHandle) int {
	t.Helper()
	var n int
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM probe_log_deferred`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}
