package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/recordseal"
)

// A NODE'S STANDING ON A LOG, READ OFF THE LOG ITSELF.
//
// The domain's rows answer for a node whose applier runs, not for one a peer
// re-anchored past: its applier stops before the new generation, so the
// eviction of the peer that stranded it, which ends that peer's generation
// counting as the fleet's, never reaches its rows. So the LAST record on the
// node's eviction subject (an eviction, or a readmission) is its standing,
// applied or not; an empty subject (never gated, or trimmed) answers
// found=false and the caller falls back to the rows. Unlike the applier, this
// ignores whether that record's writer was evicted: fence 0 refuses such a
// writer, and the question is the operator's latest decision.

// EvictionProbe is a domain whose evictions and readmissions can be read
// straight off its log, for [EvictedOnLog].
// Optional: a domain with no eviction gate has no subject to read.
type EvictionProbe interface {
	// EvictionSubject is the subject a node's evictions and readmissions
	// are published on, in the domain's own naming.
	EvictionSubject(node string) Subject

	// Evicts decodes one record from that subject, reporting true for an
	// eviction and false for a readmission.
	Evicts(payload []byte) (bool, error)
}

// StandingLog is a log as a standing read needs it: the per-subject probe and a
// read of one record's BODY back — a [VerifiedReader], because every read here
// decodes what it reads and the log holds signed frames.
type StandingLog interface {
	LastSeq(ctx context.Context, subject string) (seq uint64, found bool, err error)
	VerifiedReader
}

// SubjectLog is a domain's raw log as the broker answers it: a record by its
// sequence (the signed frame) and the last sequence on one subject.
type SubjectLog interface {
	LogReader
	LastSeq(ctx context.Context, subject string) (seq uint64, found bool, err error)
}

// StandingOf is log as a standing read takes it: its own per-subject probe,
// and every record read back opened under v — the one way to build a
// [StandingLog] from a domain's log, so no caller writes the pairing for
// itself.
func StandingOf(log SubjectLog, v *recordseal.Verifier) StandingLog {
	return standing{VerifiedReader: VerifiedLog{Log: log, Verifier: v}, last: log}
}

// standing is a [StandingLog] made of a verified reader and whatever answers
// the per-subject probe: a domain's raw log ([StandingOf]), or a publisher's
// appender beside the verified reader it already holds.
type standing struct {
	VerifiedReader
	last interface {
		LastSeq(ctx context.Context, subject string) (seq uint64, found bool, err error)
	}
}

func (s standing) LastSeq(ctx context.Context, subject string) (uint64, bool, error) {
	return s.last.LastSeq(ctx, subject)
}

// EvictedOnLog reports node's standing on one of domain d's logs — the one
// spec names, which log reads — as the last record on its eviction subject
// states it: evicted true for an eviction and false for a readmission, and
// found false when the subject holds nothing or d keeps no eviction gate.
func EvictedOnLog(ctx context.Context, d Domain, spec StreamSpec, log StandingLog,
	node string) (evicted, found bool, err error) {
	probe, gated := d.(EvictionProbe)
	if !gated {
		return false, false, nil
	}
	last, found, err := lastStanding(ctx, probe, spec.SubjectPrefix, spec.Name, log, node)
	return last.evicts, found, err
}

// EvictionInForce is the broker's instant of the eviction of node that is the last word on
// its subject of domain d's log, and zero where the log holds none or a readmission since.
func EvictionInForce(ctx context.Context, d Domain, spec StreamSpec, log StandingLog,
	node string) (time.Time, error) {

	probe, gated := d.(EvictionProbe)
	if !gated {
		return time.Time{}, nil
	}
	last, found, err := lastStanding(ctx, probe, spec.SubjectPrefix, spec.Name, log, node)
	if err != nil || !found || !last.evicts {
		return time.Time{}, err
	}
	return last.at, nil
}

// standingRecord is the last record on a node's eviction subject.
type standingRecord struct {
	seq    uint64
	at     time.Time
	evicts bool
}

// lastStanding is the last record on node's eviction subject of the log named
// stream, whose wire subjects carry prefix, and found false when the subject holds nothing. The sequence lets
// [Publisher.unresolved] place it against another node's copy of its
// operation: below the copy it decides it, above it says nothing.
func lastStanding(ctx context.Context, probe EvictionProbe, prefix, stream string,
	log StandingLog, node string) (last standingRecord, found bool, err error) {

	subject := wireSubject(prefix, probe.EvictionSubject(node))
	seq, held, err := log.LastSeq(ctx, subject)
	if err != nil {
		return standingRecord{}, false, fmt.Errorf("statelog: read %s's eviction subject on %s: %w",
			node, stream, err)
	}
	if !held {
		return standingRecord{}, false, nil
	}
	got, payload, at, ok, err := log.At(ctx, seq)
	switch {
	case err != nil:
		return standingRecord{}, false, fmt.Errorf("statelog: read %s's standing at sequence %d "+
			"of %s: %w", node, seq, stream, err)
	case !ok:
		// TRIMMED BETWEEN THE TWO READS: the rows, the caller's fallback,
		// hold what the trim removed.
		return standingRecord{}, false, nil
	case got != subject:
		return standingRecord{}, false, fmt.Errorf("statelog: the broker named sequence %d of %s "+
			"as the last on %s and holds a record of %s there", seq,
			stream, subject, got)
	}
	evicts, err := probe.Evicts(payload)
	if err != nil {
		return standingRecord{}, false, fmt.Errorf("statelog: decode %s's standing at sequence "+
			"%d of %s: %w", node, seq, stream, err)
	}
	return standingRecord{seq: seq, at: at, evicts: evicts}, true, nil
}

// GenerationOpeners reads, off the log, which node opened each generation of
// domain d above `above`: the writer of the generation record on each one's
// subject. It walks up from the generation after `above` through `through` —
// the highest the caller already knows of — and past it for as long as each
// subject holds a record.
//
// The log, not the register: a reanchor appends its record before it commits
// its checkpoint or publishes its position, so a node that died in between
// opened a generation no row names, and a number taken from the register would
// lose to that record on every attempt. A domain that keeps no generation
// record answers an empty map.
func GenerationOpeners(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder,
	log StandingLog, above, through uint32) (map[uint32]string, error) {

	out := map[uint32]string{}
	for gen := above + 1; gen > above && gen <= MaxGeneration; gen++ {
		rec, keeps, err := generationAt(ctx, d, spec, enc, log, gen)
		switch {
		case err != nil:
			return nil, err
		case !keeps || rec.seq == 0 && gen >= through:
			return out, nil
		case rec.payload != nil:
			out[gen] = rec.writer
		}
	}
	return out, nil
}

// openedBelow is the node, neither this one nor an evicted one, whose record opened a
// generation below gen on the log before the one at sequence before, and that generation:
// empty where none did.
func openedBelow(ctx context.Context, d ReanchorDeps, spec StreamSpec, gen uint32, before uint64) (
	string, uint32, error) {

	for below := uint32(1); below < gen; below++ {
		rec, keeps, err := generationAt(ctx, d.Domain, spec, d.Record, d.Stream, below)
		switch {
		case err != nil:
			return "", 0, err
		case !keeps:
			return "", 0, nil
		case rec.payload == nil || rec.seq > before || rec.writer == "" || rec.writer == d.NodeID:
			continue
		}
		if d.PeerEvicted != nil {
			evicted, err := d.PeerEvicted(ctx, rec.writer)
			if err != nil {
				return "", 0, fmt.Errorf("statelog: read whether %s, which opened generation %d of %s, is "+
					"evicted: %w", rec.writer, below, spec.Name, err)
			}
			if evicted {
				continue
			}
		}
		return rec.writer, below, nil
	}
	return "", 0, nil
}

// openedGeneration is one generation record as the log holds it: seq is zero where its
// subject holds nothing, and payload nil also where the trim took it between the reads.
type openedGeneration struct {
	seq     uint64
	writer  string
	payload []byte
	stored  time.Time
}

// generationAt reads the record opening generation gen of domain d, and reports false
// for a domain that keeps none.
func generationAt(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder,
	log StandingLog, gen uint32) (openedGeneration, bool, error) {

	subject, keeps := enc.GenerationSubject(gen)
	if !keeps {
		return openedGeneration{}, false, nil
	}
	seq, held, err := log.LastSeq(ctx, wireSubject(spec.SubjectPrefix, subject))
	if err != nil {
		return openedGeneration{}, true, fmt.Errorf("statelog: read %s's generation %d subject: %w",
			spec.Name, gen, err)
	}
	if !held {
		return openedGeneration{}, true, nil
	}
	_, payload, stored, ok, err := log.At(ctx, seq)
	switch {
	case err != nil:
		return openedGeneration{}, true, fmt.Errorf("statelog: read %s's generation %d record at "+
			"sequence %d: %w", spec.Name, gen, seq, err)
	case !ok:
		return openedGeneration{seq: seq}, true, nil
	}
	env, err := d.Envelope(payload)
	if err != nil {
		return openedGeneration{}, true, fmt.Errorf("statelog: decode %s's generation %d record at "+
			"sequence %d: %w", spec.Name, gen, seq, err)
	}
	return openedGeneration{seq: seq, writer: env.Writer, payload: payload, stored: stored}, true, nil
}

// Decided is what a generation record says of rows its operator decided about.
type Decided struct {
	// From is the generations of this log the re-anchored rows went through ([WentThrough]),
	// nil where the record doesn't say. That reanchor decided about every record of them
	// still on the log below its own: its rows held them, or the operator discarded them
	// ([Reanchor]).
	From []uint32

	// GivenUp is whose rows past the log it accepted losing ([ReanchorGuard.Force]).
	GivenUp []GivenUp
}

// GivenUp is one node's rows on one log, as the register had them when an operator
// re-anchored it and accepted losing what they hold.
type GivenUp struct {
	Node       string    `json:"node"`
	Generation uint32    `json:"generation"`
	Seq        uint64    `json:"seq"`
	StoredAt   time.Time `json:"stored_at"`
}

// Covers is whether rows at generation gen, whose newest record is newest, are among those
// given up: that node's, holding nothing newer than the operator knew of. One node's rows
// are one history, so its own earlier position and instant say what a peer's never could.
//
// BY THE NEWEST RECORD, NOT THE CHECKPOINT: a read barrier moves that and writes nothing.
func (g GivenUp) Covers(node string, gen uint32, newest ConsumedRecord) bool {
	return g.Node == node && g.Generation == gen && newest.Generation <= gen &&
		(newest.Generation < gen || newest.Seq <= g.Seq) &&
		!newest.StoredAt.IsZero() && !g.StoredAt.IsZero() &&
		!newest.StoredAt.Truncate(identityResolution).After(g.StoredAt.Truncate(identityResolution))
}

// DecidedBy is the writers of the generation records above cp that decided about node's
// rows at cp, whose newest record is newest: one that names them as given up, or one whose
// reanchor went through their generation where the log still holds all of them below it. A
// record the log lost decides nothing. Read as [GenerationOpeners] reads them.
//
// ALL OF THEM is the checkpoint's record on the log, and the newest above the record that
// opened their own generation: before that one stand the rows its opener kept, which no
// log holds, and another opener of the same number kept others.
func DecidedBy(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log StandingLog,
	node string, cp Checkpoint, newest ConsumedRecord, through uint32) ([]string, error) {

	at := cp.At.Generation
	onLog := newest.Generation == at
	if onLog {
		var err error
		if onLog, err = HoldsRecord(ctx, log, cp.At.Seq, cp.StoredAt); err != nil {
			return nil, err
		}
	}
	if onLog && at > 0 {
		own, _, err := generationAt(ctx, d, spec, enc, log, at)
		if err != nil {
			return nil, err
		}
		onLog = own.seq < newest.Seq
	}
	var writers []string
	for gen := at + 1; gen > at && gen <= MaxGeneration; gen++ {
		rec, keeps, err := generationAt(ctx, d, spec, enc, log, gen)
		switch {
		case err != nil:
			return nil, err
		case !keeps || rec.seq == 0 && gen >= through:
			return writers, nil
		case rec.payload == nil:
			continue
		}
		decided, err := enc.GenerationDecided(rec.payload)
		if err != nil {
			return nil, fmt.Errorf("statelog: decode whose rows %s's generation %d record at "+
				"sequence %d decides about: %w", spec.Name, gen, rec.seq, err)
		}
		if onLog && slices.Contains(decided.From, at) && cp.At.Seq < rec.seq ||
			slices.ContainsFunc(decided.GivenUp, func(g GivenUp) bool { return g.Covers(node, at, newest) }) {
			writers = append(writers, rec.writer)
		}
	}
	return writers, nil
}

// WentThrough is the generations of this log, up to upTo, that db's rows went through,
// lowest first: 0, which is the log's alone, and each whose opener they consumed. From one
// history to the next a number means another opener, whose own rows are on no log.
//
// THE OPENER THE LOG HOLDS NOW, by sequence and instant, never copied from the record
// before, whose log can have been another. AND AT ITS OWN GENERATION ALONE: rows that
// replay a rebuilt log at 2 consume there the opener of its 1, and hold none of what that
// kept. One the trim or a restore removed is left out, which makes a node ask.
func WentThrough(ctx context.Context, db ReadEstate, d Domain, spec StreamSpec, enc GenerationEncoder,
	log StandingLog, upTo uint32) ([]uint32, error) {

	t, err := newTables(d, spec)
	if err != nil {
		return nil, err
	}
	through := []uint32{0}
	for gen := upTo; gen > 0; {
		rec, _, err := generationAt(ctx, d, spec, enc, log, gen)
		if err != nil {
			return nil, err
		}
		var held bool
		var below uint32
		if err = db.Read(ctx, func(tx *sql.Tx) error {
			held = false
			if rec.payload != nil {
				at, readErr := t.consumedAt(ctx, tx, Position{Stream: t.stream, Generation: gen, Seq: rec.seq})
				if readErr != nil {
					return readErr
				}
				held = !at.IsZero() && SameRecord(at, rec.stored)
			}
			var readErr error
			below, readErr = t.consumedBelow(ctx, tx, gen)
			return readErr
		}); err != nil {
			return nil, err
		}
		if held {
			through = append(through, gen)
		}
		gen = below
	}
	slices.Sort(through)
	return through, nil
}

// SaidThrough is gen where the record that opened it says its rows went through generation
// at of this log, and 0 where it doesn't or the log no longer holds it: up to which
// generation a peer's rows may answer for a record of at ([AskedRecord.Through]).
func SaidThrough(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log StandingLog,
	gen, at uint32) (uint32, error) {

	rec, _, err := generationAt(ctx, d, spec, enc, log, gen)
	if err != nil || rec.payload == nil {
		return 0, err
	}
	decided, err := enc.GenerationDecided(rec.payload)
	if err != nil {
		return 0, fmt.Errorf("statelog: decode which generations of %s the rows of its generation %d "+
			"went through: %w", spec.Name, gen, err)
	}
	if !slices.Contains(decided.From, at) {
		return 0, nil
	}
	return gen, nil
}

// OwnGeneration is the sequence of THIS node's own record opening generation
// gen of domain d, and false when the subject holds no record, another node's,
// or d keeps none: how a re-run of an interrupted reanchor finds its own
// earlier append.
//
// A reanchor that failed after its append leaves that record and nothing
// committed, and the re-run reads the log's end above it. Its walk back for
// records the rows lack would meet its own record first and refuse, hiding
// every later record beneath it, and a checkpoint at the end would leave the
// record applied nowhere, so both are bounded one below it
// ([ReanchorInputs.Opened]). Another node's record there bounds nothing: the
// transition reads it back and refuses ([Reanchor]).
func OwnGeneration(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder,
	log StandingLog, gen uint32, nodeID string) (uint64, bool, error) {

	rec, _, err := generationAt(ctx, d, spec, enc, log, gen)
	if err != nil || rec.payload == nil {
		return 0, false, err
	}
	return rec.seq, rec.writer == nodeID, nil
}
