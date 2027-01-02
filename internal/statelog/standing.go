package statelog

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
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
// found=false and the caller falls back to the rows. What the rows add to that
// word is [Standings]'.

// EvictionProbe is a domain whose evictions and readmissions can be read
// straight off its log, for [Standings].
// Optional: a domain with no eviction gate has no subject to read.
type EvictionProbe interface {
	// EvictionSubject is the subject a node's evictions and readmissions
	// are published on, in the domain's own naming.
	EvictionSubject(node string) Subject

	// Evicts decodes one record from that subject.
	Evicts(payload []byte) (NodeGate, error)

	// Generations is the log's generation record, which may carry evictions
	// from a deleted one ([Decided.Evicted]).
	Generations() GenerationEncoder

	// SetEvictions leaves the rows holding exactly evicted on stream, in the
	// transaction that re-anchors them: on a log built again those its
	// generation record carries, from that record on, and where it lost its
	// beginning that the one that re-anchors it is back there; on a restored
	// one what that record says and the log since ([Reanchor]).
	SetEvictions(ctx context.Context, tx *sql.Tx, stream string, evicted []EvictionRow) error
}

// LastReads is what the broker answers about the last record on a subject.
type LastReads interface {
	// LastSeq is the last sequence on a subject, false with a nil error where it holds none.
	LastSeq(ctx context.Context, subject string) (seq uint64, found bool, err error)
}

// StandingReads is what the broker answers about where records stand on one log.
type StandingReads interface {
	LastReads

	// Next is the first sequence at or after from on a subject filter matches, false with a
	// nil error where there is none.
	Next(ctx context.Context, filter string, from uint64) (seq uint64, found bool, err error)

	// Span is the creation instant of the stream the log is now, and both its ends.
	Span(ctx context.Context) (created time.Time, first, last uint64, err error)
}

// StandingLog is a log as a standing read needs it: where its records stand and a
// read of one record's BODY back — a [VerifiedReader], because every read here
// decodes what it reads and the log holds signed frames.
type StandingLog interface {
	StandingReads
	VerifiedReader
}

// GenerationLog is a log as its generation records are read: each is the last on a subject
// of its own.
type GenerationLog interface {
	LastReads
	VerifiedReader
}

// SubjectLog is a domain's raw log as the broker answers it: a record by its
// sequence (the signed frame), and where its records stand.
type SubjectLog interface {
	LogReader
	StandingReads
}

// StandingOf is log as a standing read takes it: its own reads, and every record
// read back opened under v — the one way to build a [StandingLog] from a domain's
// log, so no caller writes the pairing for itself.
func StandingOf(log SubjectLog, v *recordseal.Verifier) StandingLog {
	return standing{VerifiedReader: VerifiedLog{Log: log, Verifier: v}, StandingReads: log}
}

// standing is a [StandingLog] made of a verified reader and whatever answers where
// records stand: a domain's raw log ([StandingOf]), or a publisher's
// ([Deps.Standings]) beside the verified reader it already holds.
type standing struct {
	VerifiedReader
	StandingReads
}

// standingRecord is what evicted or readmitted node: a record on its eviction subject, or an
// eviction the generation record at seq carried from a deleted log, stored there at at.
type standingRecord struct {
	node   string
	by     string
	seq    uint64
	at     time.Time
	gen    uint32
	writer string
	opID   string
	evicts bool

	// names is where the record says node stood ([PeerStands]), nil where it doesn't.
	names *PeerStands

	carried bool

	// listed is one a generation record says stood, whose own gate the log doesn't hold, and
	// lost one that counts from that record on alone ([CarriedEviction.Lost]).
	listed, lost bool

	// unread is [CarriedEviction.Unread], for the generation record that is being written.
	unread bool
}

// gateReader reads one domain's gate records off its log.
type gateReader struct {
	domain Domain
	probe  EvictionProbe
	prefix string
	stream string
	log    StandingLog

	// past is the records [gateReader.fold] steps over where it can't read them ([gateReader.without]).
	past map[uint64]bool
}

// gateReaderOf is domain d's, and false where d keeps no eviction gate.
func gateReaderOf(d Domain, spec StreamSpec, log StandingLog) (gateReader, bool) {
	probe, gated := d.(EvictionProbe)
	return gateReader{domain: d, probe: probe, prefix: spec.SubjectPrefix, stream: spec.Name, log: log}, gated
}

// evictions is whether domain d keeps an eviction gate, read off its log.
func evictions(d Domain) bool {
	_, gated := d.(EvictionProbe)
	return gated
}

// subject is the wire subject of node's evictions and readmissions.
func (g gateReader) subject(node string) string {
	return wireSubject(g.prefix, g.probe.EvictionSubject(node))
}

// nodeOf is the node whose evictions are on subject.
func (g gateReader) nodeOf(subject string) string {
	return strings.TrimPrefix(subject, g.subject("")+".")
}

// last is the last record on node's eviction subject, and found false when the
// subject holds nothing. The sequence lets [Publisher.unresolved] place it against
// another node's copy of its operation: below the copy it decides it, above it says
// nothing.
func (g gateReader) last(ctx context.Context, node string) (last standingRecord, found bool, err error) {
	subject := g.subject(node)
	seq, held, err := g.log.LastSeq(ctx, subject)
	if err != nil {
		return standingRecord{}, false, fmt.Errorf("statelog: read %s's eviction subject on %s: %w",
			node, g.stream, err)
	}
	if !held {
		return standingRecord{}, false, nil
	}
	last, got, found, err := g.at(ctx, seq)
	switch {
	case err != nil || !found:
		// NOT FOUND, trimmed between the two reads: the rows, the caller's
		// fallback, hold what the trim removed.
		return standingRecord{}, false, err
	case got != subject:
		return standingRecord{}, false, fmt.Errorf("statelog: the broker named sequence %d of %s "+
			"as the last on %s and holds a record of %s there", seq, g.stream, subject, got)
	}
	return last, true, nil
}

// at is the gate record at seq and the subject it is on, false where the log no longer
// holds it.
func (g gateReader) at(ctx context.Context, seq uint64) (rec standingRecord, subject string, found bool, err error) {
	subject, payload, stored, ok, err := g.log.At(ctx, seq)
	if err != nil {
		err = fmt.Errorf("statelog: read the gate record at sequence %d of %s: %w", seq, g.stream, err)
		if errors.As(err, new(*UnopenedRecord)) {
			err = &unreadGate{seq: seq, subject: subject, stored: stored, err: err}
		}
		return standingRecord{}, "", false, err
	}
	if !ok {
		return standingRecord{}, "", false, nil
	}
	env, err := g.domain.Envelope(payload)
	if err != nil {
		return standingRecord{}, "", false, &unreadGate{seq: seq, subject: subject, stored: stored,
			err: fmt.Errorf("statelog: decode the envelope of the gate record at sequence %d of %s: %w", seq, g.stream, err)}
	}
	gate, err := g.probe.Evicts(payload)
	if err != nil {
		return standingRecord{}, "", false, &unreadGate{seq: seq, subject: subject, stored: stored,
			err: fmt.Errorf("statelog: decode the gate record at sequence %d of %s: %w", seq, g.stream, err)}
	}
	return standingRecord{node: g.nodeOf(subject), by: gate.By, seq: seq, at: stored, gen: env.Gen, writer: env.Writer, opID: env.OpID,
		evicts: gate.Evicts, names: gate.Stands}, subject, true, nil
}

// GenerationOpeners reads, off the log, which node opened each generation of
// domain d above `above`: the writer of each one's generation record.
//
// The log, not the register: a reanchor appends its record before it commits
// its checkpoint or publishes its position, so a node that died in between
// opened a generation no row names, and a number taken from the register would
// lose to that record on every attempt. A domain that keeps no generation
// record answers an empty map.
func GenerationOpeners(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder,
	log StandingLog, above uint32) (map[uint32]string, error) {

	opened, err := OpenedGenerations(ctx, d, spec, enc, log)
	if err != nil {
		return nil, err
	}
	out := map[uint32]string{}
	for gen, by := range opened {
		if gen > above {
			out[gen] = by.Node
		}
	}
	return out, nil
}

// OpenedBy is the record that opened a generation: who wrote it, and where it stands on the log.
type OpenedBy struct {
	Node     string
	Seq      uint64
	StoredAt time.Time
}

// OpenedGenerations is [GenerationOpeners] of every generation that log holds the record of, with the record's place.
func OpenedGenerations(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log StandingLog) (map[uint32]OpenedBy, error) {
	records, err := openersOn(ctx, d, spec, enc, log, 0)
	if err != nil {
		return nil, err
	}
	out := make(map[uint32]OpenedBy, len(records))
	for _, rec := range records {
		out[rec.gen] = OpenedBy{Node: rec.writer, Seq: rec.seq, StoredAt: rec.stored}
	}
	return out, nil
}

// openersOn is every generation record log holds, in its order, but the one at sequence but.
//
// LISTED, NEVER WALKED BY NUMBER: a trim takes the records of the lowest numbers first, so
// one that is missing says nothing of those above it.
func openersOn(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log StandingLog,
	but uint64) ([]openedGeneration, error) {

	subject, keeps := enc.GenerationSubject(1)
	if !keeps {
		return nil, nil
	}
	filter := wireSubject(spec.SubjectPrefix, Subject{Kind: subject.Kind, ID: ">"})
	var out []openedGeneration
	for from := uint64(1); ; {
		seq, found, err := log.Next(ctx, filter, from)
		if err != nil {
			return nil, fmt.Errorf("statelog: read %s's next generation record from %d: %w", spec.Name, from, err)
		}
		if !found {
			return out, nil
		}
		if from = seq + 1; seq == but {
			continue
		}
		rec, err := openedAt(ctx, d, spec, log, seq)
		if err != nil {
			return nil, err
		}
		if rec.payload != nil {
			out = append(out, rec)
		}
	}
}

// openedMeanwhile is the records on the log, by neither this node nor an evicted one, that
// opened a generation below gen and aren't ones the plan already weighed. It looks as far as
// the record of gen itself, which [generationIsOurs] judges, and at the whole log before there
// is one. On a log that wasn't built again, those that stood when it was read are the history
// these rows share, which the plan weighed.
//
// WEIGHED, UNDER [ReanchorGuard.Force], is what the peers it goes past ([ReanchorInputs.goesOn])
// had opened when the log was read. One of theirs above that, or anybody else's, is news.
//
// NOR ONE WHOSE WRITER IS GONE ([Standings.Gone]), also by an eviction this node made after a
// refusal from here, nor one that applies nowhere, its writer evicted at it.
func openedMeanwhile(ctx context.Context, d ReanchorDeps, spec StreamSpec, in ReanchorInputs, gen uint32,
	guard ReanchorGuard) ([]openedGeneration, error) {

	log := standing{VerifiedReader: d.Stream, StandingReads: d.Stream}
	subject, _ := d.Record.GenerationSubject(gen)
	before, held, err := log.LastSeq(ctx, wireSubject(spec.SubjectPrefix, subject))
	if err != nil {
		return nil, fmt.Errorf("statelog: read %s's generation %d subject: %w", spec.Name, gen, err)
	}
	below := before
	if !held {
		before, below = math.MaxUint64, 0
	}
	records, err := openersOn(ctx, d.Domain, spec, d.Record, log, before)
	if err != nil {
		return nil, err
	}
	dropped := map[uint32]standingRecord{}
	if g, gated := gateReaderOf(d.Domain, spec, log); gated {
		gates, foldErr := g.fold(ctx, nil)
		if foldErr != nil {
			return nil, foldErr
		}
		until, _ := slices.BinarySearchFunc(gates.events, before, func(e gateEvent, seq uint64) int {
			return cmp.Compare(e.seq, seq)
		})
		dropped = gates.replay(gates.events[:until], false).dropped
	}
	which, _, err := in.Case()
	if err != nil {
		return nil, err
	}
	var others []openedGeneration
	for _, rec := range records {
		if which != ReanchorRecreated && rec.seq <= in.LastSeq {
			continue
		}
		weighed := guard.Force && in.goesOn() && rec.seq <= in.LastSeq && slices.Contains(in.ReanchoredPeers, rec.writer)
		_, nowhere := dropped[rec.gen]
		if rec.gen >= gen || rec.seq > before || rec.writer == "" || rec.writer == d.NodeID || weighed || nowhere {
			continue
		}
		if d.PeerGone != nil {
			out, err := d.PeerGone(ctx, rec.writer, in.over(), below)
			if err != nil {
				return nil, fmt.Errorf("statelog: read whether %s, which opened generation %d of %s, is "+
					"gone: %w", rec.writer, rec.gen, spec.Name, err)
			}
			if out {
				continue
			}
		}
		others = append(others, rec)
	}
	return others, nil
}

// openedGeneration is one generation record as the log holds it: seq is zero where its
// subject holds nothing, and payload nil also where the trim took it between the reads.
type openedGeneration struct {
	gen     uint32
	seq     uint64
	writer  string
	payload []byte
	stored  time.Time
}

// generationAt reads the record opening generation gen of domain d, with no payload where the
// log holds none or d keeps none: which rows went through gen is then unknown.
func generationAt(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder,
	log GenerationLog, gen uint32) (openedGeneration, error) {

	subject, keeps := enc.GenerationSubject(gen)
	if !keeps {
		return openedGeneration{}, nil
	}
	seq, held, err := log.LastSeq(ctx, wireSubject(spec.SubjectPrefix, subject))
	if err != nil {
		return openedGeneration{}, fmt.Errorf("statelog: read %s's generation %d subject: %w",
			spec.Name, gen, err)
	}
	if !held {
		return openedGeneration{}, nil
	}
	return openedAt(ctx, d, spec, log, seq)
}

// openedAt is the generation record at seq, with no payload where the log no longer holds it.
func openedAt(ctx context.Context, d Domain, spec StreamSpec, log VerifiedReader, seq uint64) (
	openedGeneration, error) {

	_, payload, stored, ok, err := log.At(ctx, seq)
	switch {
	case err != nil:
		return openedGeneration{}, fmt.Errorf("statelog: read %s's generation record at sequence %d: %w",
			spec.Name, seq, err)
	case !ok:
		return openedGeneration{seq: seq}, nil
	}
	env, err := d.Envelope(payload)
	if err != nil {
		return openedGeneration{}, fmt.Errorf("statelog: decode %s's generation record at sequence %d: %w",
			spec.Name, seq, err)
	}
	return openedGeneration{gen: env.Gen, seq: seq, writer: env.Writer, payload: payload, stored: stored}, nil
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

	// Gates is what it says of the node gates on the log.
	Gates DecidedGates

	// Rows is every reanchor those rows stand after, its own first; nil where it doesn't say.
	Rows []ReanchoredRows
}

// DecidedGates is what a reanchor decided about who is evicted: one field of each domain's
// generation record, which a build that doesn't read it stops at ([VersionedField.Gate]).
type DecidedGates struct {
	// Through is the generations past 0 those rows went through, whether or not the log still
	// holds the record of each: From names the ones it does. None on a log built again.
	Through []uint32 `json:"through,omitempty"`

	// Evicted is the evictions the re-anchored rows brought. IN THE RECORD, never as gates
	// after it: a reanchor that stops in between would leave some of them out, and every
	// node applies both at once.
	//
	// On a log built again they are from the one that was deleted, in force from this record
	// on for each node nothing on the new one has evicted or readmitted.
	Evicted []CarriedEviction `json:"evicted,omitempty"`

	// Since is, on any other log, the sequence from which those rows follow it, and Evicted
	// then everybody who stood evicted before that: a restored log lost gates the rows hold,
	// and holds some written since that they don't. 0 on a log built again.
	Since uint64 `json:"since,omitempty"`

	// Back is that the writer counts from this record on, whoever evicted it below: the log
	// was built again and lost its beginning, so nobody can tell whether that one could.
	Back bool `json:"back,omitempty"`
}

// gatesField is the name of each domain's row for it.
const gatesField = "Generation.Gates"

// GatesField is the row of a domain's field table for the gates its generation record, of op,
// decides under "mutation".
func GatesField(op string) VersionedField {
	return VersionedField{Name: gatesField, Op: op, Path: []string{"mutation", "gates"}, Gate: true}
}

// IsZero is whether it says nothing, and its record then leaves it out.
func (g DecidedGates) IsZero() bool {
	return len(g.Through) == 0 && g.Since == 0 && len(g.Evicted) == 0 && !g.Back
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
	node string, cp Checkpoint, newest ConsumedRecord) ([]string, error) {

	at := cp.At.Generation
	onLog := newest.Generation == at
	if onLog {
		var err error
		if onLog, err = HoldsRecord(ctx, log, cp.At.Seq, cp.StoredAt); err != nil {
			return nil, err
		}
	}
	records, err := openersOn(ctx, d, spec, enc, log, 0)
	if err != nil {
		return nil, err
	}
	if onLog && at > 0 {
		own := slices.IndexFunc(records, func(rec openedGeneration) bool { return rec.gen == at })
		onLog = own < 0 || records[own].seq < newest.Seq
	}
	var writers []string
	for _, rec := range records {
		if rec.gen <= at {
			continue
		}
		decided, err := enc.GenerationDecided(rec.payload)
		if err != nil {
			return nil, fmt.Errorf("statelog: decode whose rows %s's generation %d record at "+
				"sequence %d decides about: %w", spec.Name, rec.gen, rec.seq, err)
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
	log GenerationLog, upTo uint32) ([]uint32, error) {

	t, err := newTables(d, spec)
	if err != nil {
		return nil, err
	}
	through := []uint32{0}
	readAgain, err := t.readAgain(ctx, db, upTo)
	if err != nil {
		return nil, err
	}
	for gen := upTo; gen > 0; {
		rec, err := generationAt(ctx, d, spec, enc, log, gen)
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
	for _, opener := range readAgain {
		held, err := HoldsRecord(ctx, log, opener.Seq, opener.StoredAt)
		if err != nil {
			return nil, err
		}
		if held && !slices.Contains(through, opener.Generation) {
			through = append(through, opener.Generation)
		}
	}
	slices.Sort(through)
	return through, nil
}

// readAgain is the generations below upTo that the rows stand after a reanchor into and whose
// record they consumed at a later one: a node whose database was replaced reads the whole history
// in the generation it goes on into ([Followed]), and went through each of its reanchors all the
// same.
func (t tables) readAgain(ctx context.Context, db ReadEstate, upTo uint32) ([]Opener, error) {
	var out []Opener
	err := db.Read(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, err := readReanchors(ctx, tx, t.stream)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.opened >= upTo || r.openerSeq == 0 {
				continue
			}
			read, err := t.consumedRecord(ctx, tx, upTo, r.openerSeq, r.openerAt)
			if err != nil {
				return err
			}
			if read {
				out = append(out, r.openerOf())
			}
		}
		return nil
	})
	return out, err
}

// SaidThrough is gen where the record that opened it says its rows went through generation
// at of this log, and 0 where it doesn't or the log no longer holds it: up to which
// generation a peer's rows may answer for a record of at ([AskedRecord.Through]).
func SaidThrough(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	gen, at uint32) (uint32, error) {

	rec, err := generationAt(ctx, d, spec, enc, log, gen)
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
	log GenerationLog, gen uint32, nodeID string) (uint64, bool, error) {

	rec, err := generationAt(ctx, d, spec, enc, log, gen)
	if err != nil || rec.payload == nil {
		return 0, false, err
	}
	return rec.seq, rec.writer == nodeID, nil
}

// OpenedOver is whether the record that opened gen says it was opened over db's rows, and whether over others.
// One that names no rows says neither. Read BEFORE anything is asked: what the log holds past a
// generation that is finished is dropped with it where these rows go another way.
func OpenedOver(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	db ReadEstate, live time.Time, gen uint32) (these, others bool, err error) {

	rec, err := generationAt(ctx, d, spec, enc, log, gen)
	if err != nil || rec.payload == nil {
		return false, false, err
	}
	says, err := enc.GenerationDecided(rec.payload)
	if err != nil {
		return false, false, fmt.Errorf("statelog: decode over which rows %s's generation %d was opened: %w", spec.Name, gen, err)
	}
	cp, _, _, err := reanchoredCheckpoint(ctx, db, spec.Name)
	if err != nil || len(says.Rows) == 0 {
		return false, false, err
	}
	these = says.Rows[0].Held.is(heldBy(cp, live))
	return these, !these, nil
}
