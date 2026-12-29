package worklet

import (
	"encoding/json"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
)

// THE TRACKER'S HALF OF A REANCHOR, and it is one record. A reanchor recovers
// a recreated stream (the tables are the truth, the stream a replay window) as
// a GENERATION TRANSITION, not a re-stamp, so an old position stays comparable
// and safely stale. [statelog.Reanchor] owns the steps and their order; this
// domain records that the transition happened, applied by [Applier] as the
// `tracker_log_generations` audit row, so a replay of the log reproduces it.
//
// There is no version reset, and there must not be one: `if_match` and the
// applier's guard compare a version against a position in the NEW generation,
// above every old version by construction, and a reset would collapse
// `tracker_body_revisions`' key column.

// GenerationRecord is the tracker's [statelog.GenerationEncoder].
type GenerationRecord struct{}

// generationReason is the audit row's account of why the log was adopted, BY
// CASE: `tracker_log_generations.reason` is the one place a later reader learns
// what happened to the log, and the cases have different consequences. A
// restored log also names what the operator accepted discarding, so the row
// says it was decided rather than lost.
func generationReason(f statelog.GenerationFacts) string {
	switch f.Case {
	case statelog.ReanchorRestored:
		reason := "the broker was restored from an older copy — the log ended " +
			"below the checkpoint or had been written past it — and it is " +
			"followed from its end"
		if f.Discarded != nil {
			reason += fmt.Sprintf("; the records written to it after the restore "+
				"that these rows did not hold were discarded on the operator's "+
				"word, the newest being %s", *f.Discarded)
		}
		return reason + goneReason(f)
	case statelog.ReanchorAbandoned:
		held := "a generation only an evicted node held"
		if f.Discarded != nil {
			held = "a generation an evicted node opened"
		}
		return "the log continued in " + held + "; it is followed from these rows' " +
			"checkpoint and that generation's records are void" + skippedReason(f)
	case statelog.ReanchorPassed:
		return "a trim had gone past the rows of the node that re-anchored it, and no node had more; it is followed " +
			"from these rows and the first record it held" + goneReason(f) + skippedReason(f)
	case statelog.ReanchorLost:
		return "the log had come back from an older copy and the database of the node that re-anchored it had been " +
			"replaced; it is followed from these rows, and what that node had read past its end was given up on the " +
			"operator's word" + skippedReason(f)
	case statelog.ReanchorRepeated:
		reason := "the broker was restored from a copy older than this node's last reanchor " +
			"of the log, before these rows had read its record; the log is followed from their " +
			"checkpoint again"
		if f.Discarded != nil {
			reason += fmt.Sprintf(", and what other nodes wrote in the generations it skips "+
				"is void on the operator's word, the newest being %s", *f.Discarded)
		}
		return reason
	case statelog.ReanchorReplaced:
		return "the database of the node that re-anchored it had been replaced; its rows went on from where " +
			"they and the log agree, through the generation that was open, whose rows were others" +
			lostReason(f) + goneReason(f) + skippedReason(f)
	}
	return "the stream was recreated and its sequences restarted" + skippedReason(f)
}

// goneReason is what a trim took that the rows never read.
func goneReason(f statelog.GenerationFacts) string {
	if f.Gone == nil {
		return ""
	}
	return fmt.Sprintf("; its records from %d to %d were gone from it, and the operator accepted going on "+
		"without those that these rows don't hold", f.Gone.From, f.Gone.To)
}

// lostReason is what the rows it was opened over had read, and neither the log nor these hold.
func lostReason(f statelog.GenerationFacts) string {
	if len(f.Lost) == 0 {
		return ""
	}
	return fmt.Sprintf("; those had read up to %s, which neither the log nor these rows hold, and the operator "+
		"gave that up", f.Lost)
}

// skippedReason says whose records it made void in the generations it skipped, where the
// operator gave them up.
func skippedReason(f statelog.GenerationFacts) string {
	if f.Discarded == nil {
		return ""
	}
	return fmt.Sprintf("; what nodes that still count wrote in the generations it skips is void on the "+
		"operator's word, the newest being %s", *f.Discarded)
}

// generationActor is the author, the author kind and the credential a
// generation record carries, from [statelog.GenerationFacts.Author]'s party.
// It takes the facts' own kind and credential, never the author's name for
// both: the credential that ran the verb is what a revocation is about.
// Nobody named is the node, recorded as the node's own writer records itself.
func generationActor(f statelog.GenerationFacts) (author string, kind AuthorKind, operator string) {
	party, named := f.Author()
	if !named {
		return f.Writer, AuthorSystem, ""
	}
	return party.Name, AuthorKind(party.Kind), party.OperatorID
}

// GenerationSubject is the subject generation gen's record is published on —
// what a reader of the log asks to learn who opened a generation
// ([statelog.GenerationOpeners]).
func (GenerationRecord) GenerationSubject(gen uint32) (statelog.Subject, bool) {
	return wire(GenerationSubject(gen)), true
}

// GenerationDecided is whose rows a generation record decided about.
func (GenerationRecord) GenerationDecided(payload []byte) (statelog.Decided, error) {
	rec, err := Decode(payload)
	if err != nil {
		return statelog.Decided{}, err
	}
	var body Generation
	err = decodePayload(rec.Mutation, &body)
	return statelog.Decided{From: body.From, GivenUp: body.GivenUp, Gates: body.Gates, Rows: body.Rows}, err
}

// GenerationRecord encodes the reanchor's record for the NEW generation.
//
// It is create-only on the generation's own subject: two operators deriving the
// same generation number race at the broker and exactly one record lands.
//
// The operation id names the writer ([statelog.GenerationFacts.OpID]): two
// nodes deriving the same number are two operations, or the broker's duplicate
// window would acknowledge the second as landed. A re-run on one node is the
// same operation. [statelog.Reanchor] reads back whose record landed.
//
// The operator is the author ([generationActor]), not the node's SYSTEM actor:
// who ran the verb is what a reader of `tracker_log_generations` asks.
func (GenerationRecord) GenerationRecord(f statelog.GenerationFacts) (statelog.GenerationRecord, bool, error) {
	subject := GenerationSubject(f.Generation)
	scope := ScopeSet{Subject: true}
	// The state log's grammar: the id carries the instant a retry is judged
	// by and names the writing node.
	opID := f.OpID()
	author, kind, operator := generationActor(f)
	body, err := json.Marshal(Generation{
		Gen:                 f.Generation,
		PrevStreamCreatedAt: f.Inputs.KeyedTo.UTC(),
		NewStreamCreatedAt:  f.Inputs.StreamCreatedAt.UTC(),
		PrevLastSeqSeen:     f.Inputs.Highest,
		From:                f.Inputs.Through,
		GivenUp:             f.GivenUp,
		Gates:               f.Gates,
		Rows:                f.Rows,
		ReanchoredBy:        author,
		Reason:              generationReason(f),
	})
	if err != nil {
		return statelog.GenerationRecord{}, false, fmt.Errorf("worklet: encode "+
			"generation %d: %w", f.Generation, err)
	}
	// Gen and Writer are the record's own: it opens the generation it names,
	// and the eviction gate reads its writer.
	encoded, err := MutationRecord{
		RecordEnvelope: RecordEnvelope{
			OpID: opID, Subject: subject, Op: OpGeneration,
			CreatedAt: f.At.UTC(), Gen: f.Generation, Writer: f.Writer,
			Scope: scope,
		},
		Mutation:   body,
		Actor:      author,
		ActorKind:  kind,
		OperatorID: operator,
	}.Encode()
	if err != nil {
		return statelog.GenerationRecord{}, false, err
	}
	return statelog.GenerationRecord{
		Subject: wire(subject),
		OpID:    opID,
		Payload: encoded,
	}, true, nil
}
