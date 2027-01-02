package statelog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// StoodIn is how far db's rows have read d's log, zero for nowhere. IN A GENERATION ONCE THEY CONSUMED THE
// RECORD THAT OPENED IT: one they only saw opened, or were passed by, isn't theirs.
//
// BY THE NEWEST RECORD THEY HOLD, not the checkpoint: a read's barrier moves that and says nothing, so one that a
// restore took is no loss to ask about. On a log each node re-anchors for itself they name none, and no record opens a
// generation: there it is the checkpoint, in its own.
func StoodIn(ctx context.Context, db ReadEstate, d Domain) (coord.StoodIn, error) {
	cp, reanchors, held, err := reanchoredCheckpoint(ctx, db, d.Stream().Name)
	if err != nil || !held || cp.At.Seq == 0 {
		return coord.StoodIn{}, err
	}
	if d.ClaimsIdentity() && cp.At.Generation > 0 && !slices.ContainsFunc(reanchors, func(r reanchorRow) bool {
		return r.opened == cp.At.Generation && r.openerSeq > 0 && r.openerSeq <= cp.At.Seq
	}) {
		return coord.StoodIn{}, nil
	}
	at := coord.StoodIn{StreamCreatedAt: cp.KeyedTo, Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt}
	if !d.ClaimsIdentity() {
		return at, nil
	}
	newest, found, err := NewestConsumed(ctx, db, d)
	if err != nil || !found || newest.Generation != at.Generation {
		return coord.StoodIn{}, err
	}
	at.Seq, at.StoredAt = newest.Seq, newest.StoredAt
	return at, nil
}

// StoodSince is what a node's row says of where it stood once its rows say now, was what the row before said and
// live the creation instant of the log. ONLY FORWARD: a database replaced by an older copy says less than was,
// which is all that is left of what it had read. An earlier log's gives way only to a generation of a later one:
// a node that came up there with an empty database never decided to go on without what it had read.
func StoodSince(was, now coord.StoodIn, live time.Time) coord.StoodIn {
	switch {
	case now.Seq == 0:
		return was
	case was.Seq == 0:
		return now
	case SameRecord(was.StreamCreatedAt, now.StreamCreatedAt):
		// BY WHEN IT WAS STORED in one generation: a restore gives its sequences, and its number, out again.
		if now.Generation > was.Generation || now.Generation == was.Generation && !was.StoredAt.After(now.StoredAt) {
			return now
		}
	case now.Generation > 0 && (SameRecord(now.StreamCreatedAt, live) ||
		!SameRecord(was.StreamCreatedAt, live) && now.StreamCreatedAt.After(was.StreamCreatedAt)):
		return now
	}
	return was
}

// furthestStood is which of a and b, two words of one node in no known order, is the furthest that it ever read, on the log created
// at live: the one that the other gives way to ([StoodSince]). NUMBERS OF TWO LOGS AREN'T COMPARED. Where neither gives way, one
// is of an earlier log, and that one it is, also over a place on the log as it is now: nothing here shows that it was given up.
// On one log each gives way to the other only where both were stored in one instant, and the higher sequence is the later there.
func furthestStood(a, b coord.StoodIn, live time.Time) coord.StoodIn {
	one, other := StoodSince(a, b, live), StoodSince(b, a, live)
	if SameRecord(one.StreamCreatedAt, other.StreamCreatedAt) {
		if other.Seq > one.Seq {
			return other
		}
		return one
	}
	if other.StreamCreatedAt.Before(one.StreamCreatedAt) {
		return other
	}
	return one
}

// stoodAt is whether s is a place in the very generation that rec opened, on log, created at live: at its record
// or past it, by THE VERY RECORD s names, which no clock of a broker's moves. Where a restore took that one, all
// that is left is when it was stored: another generation it let have the same number was opened later. Told wrong
// there, the verb still asks about what this node had read ([ReadBefore]).
func stoodAt(ctx context.Context, log LogReader, s coord.StoodIn, rec openedGeneration, live time.Time) (bool, error) {
	if s.Generation == 0 || s.Generation != rec.gen || s.Seq < rec.seq || !SameRecord(s.StreamCreatedAt, live) {
		return false, nil
	}
	held, err := HoldsRecord(ctx, log, s.Seq, s.StoredAt)
	return err == nil && (held || s.StoredAt.After(rec.stored)), err
}

// NumberUsed is the highest generation of the log created at live that a node's row in the register shows, by where
// its rows stand on the log created then or by where it stood: NO REANCHOR OPENS IT AGAIN, over other rows. A
// restore takes the record that opened it, and a database put back forgets it, but a copy may still stand there.
func NumberUsed(created time.Time, gen uint32, stood coord.StoodIn, live time.Time) uint32 {
	used := uint32(0)
	if SameRecord(created, live) {
		used = gen
	}
	if SameRecord(stood.StreamCreatedAt, live) {
		used = max(used, stood.Generation)
	}
	return used
}

// ReadBefore is how far this node had read by stood, its row in the register, where db's rows don't hold that and
// don't come to it by the log: ITS DATABASE WAS REPLACED SINCE, and what it had read went with it. Nil where
// nothing says so. open is that this node asks about it already ([JudgeRead]).
func ReadBefore(ctx context.Context, db ReadEstate, log LogReader, in ReanchorInputs, stood coord.StoodIn, open bool) (*HeldRecord, error) {
	if !in.ClaimsIdentity || stood.Seq == 0 {
		return nil, nil
	}
	cp, held, err := CheckpointOf(ctx, db, in.Stream)
	if err != nil {
		return nil, err
	}
	if reads, err := rowsRead(ctx, db, log, cp, held, stood, in.StreamCreatedAt, in.FirstSeq, open); err != nil || reads {
		return nil, err
	}
	if SameRecord(stood.StreamCreatedAt, in.StreamCreatedAt) {
		// ON THE LOG, it is read again, or what a trim took before it is asked about as the log's beginning. SO IS THE
		// RECORD ITSELF where the trim took it too, of the very generation that is gone on in. NOT IN A GENERATION THIS
		// REANCHOR GOES PAST: evicting who wrote there gave up what only that node had.
		if !open && stood.Seq < in.FirstSeq && stood.Generation == max(in.Generation, in.over()) {
			return nil, nil
		}
		if onLog, err := HoldsRecord(ctx, log, stood.Seq, stood.StoredAt); err != nil || onLog && !in.goesPast(stood.StreamCreatedAt, stood.Generation) {
			return nil, err
		}
	}
	read := heldRecord(stood)
	return &read, nil
}

// goesPast is whether a reanchor from these facts leaves out generation gen of the log created then: one of this
// log past its rows' that they don't go on over, as where a trim took the record that opened it.
func (in ReanchorInputs) goesPast(created time.Time, gen uint32) bool {
	own := in.Generation
	if IdentityOf(in.KeyedTo, in.StreamCreatedAt, !in.KeyedTo.IsZero()) != StreamSame {
		own = 0 // its number is of another log
	}
	return SameRecord(created, in.StreamCreatedAt) && gen > max(own, in.over())
}

// lostRead is whether this node had read more than its rows and the log hold, or may have.
func (in ReanchorInputs) lostRead() bool { return in.ReadBefore != nil || in.ReadUnread != "" }

// asksRowless is whether this node asks that while its rows hold nothing of the log YET, as right after they were moved
// aside: they come with the log or a snapshot. [ReanchorInputs.Case] goes by it, so it asks no case.
func (in ReanchorInputs) asksRowless() bool { return in.KeyedTo.IsZero() && in.lostRead() }

// voidsAsked is which of [ReanchorInputs.Voids] the operator is asked about: what a node that isn't evicted may still hold. WHAT ONLY
// EVICTED NODES HAD IS VOID WITHOUT A QUESTION, as what they wrote is: evicting them was the decision. The plan lists it. NOT WHERE
// THE LOG STILL HELD IT THEN: nobody decided to do without that ([LostHolder.Before]). With the register unread nobody can say that
// it was only those.
func (in ReanchorInputs) voidsAsked() []LostRecord {
	if in.unlisted() {
		return in.Voids
	}
	return slices.DeleteFunc(slices.Clone(in.Voids), func(r LostRecord) bool {
		return !slices.ContainsFunc(r.Holders, func(h LostHolder) bool { return !h.consents() })
	})
}

// voidsLost is [ReanchorInputs.Voids] as the answer lists them.
func (in ReanchorInputs) voidsLost() (lost LostReadings) {
	asked := in.voidsAsked()
	for _, r := range in.Voids {
		lost = append(lost, LostReading{HeldRecord: r.Held, Opened: r.Opened, Untold: r.Untold,
			Asked: slices.ContainsFunc(asked, func(other LostRecord) bool { return other.Held.is(r.Held) })})
	}
	return lost
}

// voidsSaid is [ReanchorInputs.voidsAsked] for a sentence, record by record: who may still hold each, since one node seldom has all.
func (in ReanchorInputs) voidsSaid() string {
	var lack, untold []string
	for _, r := range in.voidsAsked() {
		nodes := make([]string, len(r.Holders))
		for k, h := range r.Holders {
			nodes[k] = h.Node
		}
		said := r.String()
		if !in.unlisted() {
			said += ", which " + words.And(nodes) + " may still hold"
		}
		switch {
		case r.Untold:
			untold = append(untold, said)
			continue
		case r.Part:
			said += ", though these rows may have some of it"
		}
		lack = append(lack, said)
	}
	says, theirs := "this reanchor goes past generations of "+in.Stream+" that were opened over more than the log still holds", "theirs"
	if in.unlisted() {
		theirs = "every other one's"
	}
	if later := laterThanSaid(in.voidsAsked()); later != "" {
		says += ". " + later
	}
	if len(lack) > 0 {
		says += ". This node's rows lack " + strings.Join(lack, "; ") + ". Whoever takes this node's rows no longer has it. To keep it, " +
			"go on with the rows of a node that holds it, not with these"
	}
	if len(untold) > 0 {
		says += ". Nobody can tell any more whether this node's rows hold " + strings.Join(untold, "; ") + ". So keep a copy of this " +
			"node's database and of " + theirs + " before either goes on"
	}
	if in.unlisted() {
		says += ". The positions register couldn't be read, so nobody can say which node may still hold that"
	}
	return says
}

// alsoVoids is refusal, which the force flag accepts and which may be nil, and what the discard flag accepts besides, unless it was
// given: NOBODY IS LED FROM ONE FLAG TO THE NEXT, and told what goes by the second once the first is given.
func (in ReanchorInputs) alsoVoids(refusal error, guard ReanchorGuard) error {
	if refusal == nil || guard.Discard || len(in.voidsAsked()) == 0 {
		return refusal
	}
	return in.withVoids(refusal, "give the discard flag as well")
}

// withVoids is refusal, which may be nil, and [ReanchorInputs.voidsSaid], with the way to the rows of each evicted holder whose eviction
// gave nothing of it up, and how else it goes on.
func (in ReanchorInputs) withVoids(refusal error, otherwise string) error {
	var before []string
	for _, r := range in.voidsAsked() {
		for _, h := range r.Holders {
			if h.Evicted && h.Before && !slices.Contains(before, h.Node) {
				before = append(before, h.Node)
			}
		}
	}
	return in.evictedBefore(joined(refusal, in.voidsSaid()+". Otherwise "+otherwise), before...)
}

// alsoUnlisted is refusal, which the discard flag accepts, and that the positions register couldn't be read, which takes the force
// flag besides, unless it was given: [ReanchorInputs.alsoVoids] the other way round.
func (in ReanchorInputs) alsoUnlisted(refusal error, guard ReanchorGuard) error {
	if guard.Force || !in.ClaimsIdentity || !in.unlisted() {
		return refusal
	}
	return joined(refusal, "the positions register couldn't be read, so whether this is the most caught-up node is unknown. Re-run in "+
		"a minute, or give the force flag as well if that's accepted")
}

// losing is refusal, which may be nil, and what this node had read before its database was replaced ([ReadBefore]) and what the
// generations it goes past were opened over ([ReanchorInputs.Voids]): ONE FLAG ACCEPTS ALL OF IT, so one refusal says it.
func (in ReanchorInputs) losing(refusal error) error {
	if len(in.voidsAsked()) > 0 {
		refusal = in.withVoids(refusal, "re-run with the discard flag")
	}
	if in.ReadBefore == nil {
		if in.ReadUnread == "" {
			return refusal
		}
		if in.served() {
			return joined(refusal, fmt.Sprintf("%s. %s. Otherwise re-run with the discard flag", in.ReadBy.unread(in.Stream, in.ReadUnread),
				takenBack(in.Stream, in.servedBy(), in.AsksEvicted)))
		}
		return joined(refusal, fmt.Sprintf("%s. %s, so look there first. Otherwise re-run with the discard flag, which "+
			"follows the log as it is and gives up for good what else this node may have read",
			in.ReadBy.unread(in.Stream, in.ReadUnread), in.ReadBy.waysToRead()))
	}
	if in.served() {
		return joined(refusal, fmt.Sprintf("by %s this node had read %s up to %s, and neither the log nor the rows it has "+
			"now hold that. %s.%s Otherwise re-run with the discard flag", cmp.Or(in.ReadBy, WitnessRegister).said(),
			in.Stream, *in.ReadBefore, takenBack(in.Stream, in.servedBy(), in.AsksEvicted), in.lostAsWell()))
	}
	which, gone := "this log", fmt.Sprintf("Neither %s nor the rows it has now hold that", in.Stream)
	if !SameRecord(in.ReadBefore.StreamCreatedAt, in.StreamCreatedAt) {
		which = "the log that this one was built in place of"
	} else if in.goesPast(in.ReadBefore.StreamCreatedAt, in.ReadBefore.Generation) {
		gone = fmt.Sprintf("The rows it has now don't hold that, and this reanchor goes past generation %d, so they "+
			"don't come to it, whatever %s still holds of it", in.ReadBefore.Generation, in.Stream)
	}
	held := ""
	if len(in.GonePeers) > 0 {
		each := "each of them, if its database still exists"
		if len(in.GonePeers) == 1 {
			each = "it, if its database still exists"
		}
		held = fmt.Sprintf(" The rows of %s, evicted since, may hold the same: start %s, FIRST%s. This node then "+
			"takes its rows.", words.And(in.GonePeers), each, in.thenReadmit(", ", in.GonePeers...))
	}
	say := fmt.Sprintf("this node's database was replaced. By %s it had read %s up to %s. "+
		"%s. If you still have the replaced database, %s. If you don't have it, this node's newest backup or another data "+
		"node may hold more, so look there first.%s%s Otherwise re-run with the discard flag, which gives "+
		"up for good what those rows don't hold of it", cmp.Or(in.ReadBy, WitnessRegister).said(), which, *in.ReadBefore, gone, in.back("that one"), held, in.lostAsWell())
	return joined(refusal, say)
}

// thenReadmit is how one of nodes, which was just started, is counted again, after lead. NOT AT ONCE: where a
// restore left the log behind this node's rows, every write from them is refused until a heartbeat has seen its
// row, and with it the generation it went on in ([Publisher.checkIdentity]). ONE THAT THE FLAG IS FOR gives no snapshot before
// it has re-anchored, and "" where none can be: this node takes an evicted one's too.
func (in ReanchorInputs) thenReadmit(lead string, nodes ...string) string {
	verb, can := in.readmitVerb(nodes...)
	if !can {
		return ""
	}
	return fmt.Sprintf("%swait a minute, so that this node has seen it, and readmit it (%s)%s", lead, verb, thenReanchor(verb))
}

// thenReanchor is what follows a readmission by verb that takes the force flag, or may.
func thenReanchor(verb string) string {
	if !strings.Contains(verb, "-force`") {
		return ""
	}
	return ", and re-anchor there what it names"
}

// evictedOthers is every node evicted from the log but this one, by its row in the register.
func (in ReanchorInputs) evictedOthers() (nodes []string) {
	for _, row := range in.Others {
		if row.Evicted {
			nodes = append(nodes, row.Node)
		}
	}
	return nodes
}

// joined is refusal, which may be nil, and say, which the same flag accepts.
func joined(refusal error, say string) error {
	var told *Telling
	if errors.As(refusal, &told) {
		return &Telling{Say: strings.TrimSuffix(told.Say, ".") + ". AND " + say, Err: told.Err}
	}
	return refuseReanchor("%s", say)
}
