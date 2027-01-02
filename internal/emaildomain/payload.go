package emaildomain

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// THE TYPED PAYLOADS, one per (kind, op). A record carries its complete values, decided by
// the writer, so a replay from zero writes the rows the first apply did. Ids travel as
// text: an id a decoder refused would stall the log on every node.

// Eviction is a node's removal from this log, or its readmission.
type Eviction struct {
	NodeID string `json:"node_id"`

	EvictedBy string    `json:"evicted_by,omitempty"`
	EvictedAt time.Time `json:"evicted_at"`

	// Readmitted makes this the inverse commit rather than a delete.
	Readmitted bool `json:"readmitted,omitempty"`

	// Stands is where the evicted node stood as this was written ([statelog.Standings.Gone]).
	Stands *statelog.PeerStands `json:"stands,omitempty"`

	// Past is what the gate was decided without, for whoever reads it: no applier goes by it ([statelog.GatePast]).
	Past *statelog.GatePast `json:"past,omitempty"`
}

// Generation is a reanchor's record.
type Generation struct {
	Generation  uint32    `json:"generation"`
	By          string    `json:"by,omitempty"`
	PrevHighest uint64    `json:"prev_highest,omitempty"`
	StreamAt    time.Time `json:"stream_created_at"`

	// From is the generations of this log the re-anchored rows went through, and GivenUp
	// whose rows the operator accepted losing ([statelog.Decided]).
	From    []uint32           `json:"from,omitempty"`
	GivenUp []statelog.GivenUp `json:"given_up,omitempty"`

	// Gates is what it says of the node gates on its log ([statelog.Decided]).
	Gates statelog.DecidedGates `json:"gates,omitzero"`

	// Rows is every reanchor those rows stand after, this one first ([statelog.Decided]).
	Rows []statelog.ReanchoredRows `json:"rows,omitempty"`
}

// DecodeMutation reads the typed payload for one record. The dispatch is on (kind, op)
// alone, so an unknown pair is an error naming both.
func DecodeMutation(rec Record) (any, error) {
	k, op := rec.Subject.Kind, rec.Op
	switch {
	case k == KindBook && op == OpChange:
		return decodePayload[Change](rec)
	case k == KindEviction && op == OpEviction:
		return decodePayload[Eviction](rec)
	case k == KindGeneration && op == OpGeneration:
		return decodePayload[Generation](rec)
	case k == KindBarrier && op == OpBarrier, k == KindTrimmed && op == OpTrimmed:
		// The two payload-free records: nil is their value.
		return nil, nil
	}
	return nil, fmt.Errorf("emaildomain: no payload shape for (%s, %s): a pair this build "+
		"does not know is a newer peer's record", k, op)
}

// decodePayload reads one typed payload.
func decodePayload[T any](rec Record) (T, error) {
	var out T
	if len(rec.Mutation) == 0 {
		return out, fmt.Errorf("emaildomain: the record on %s carries no payload, and "+
			"(%s, %s) needs one", rec.Subject, rec.Subject.Kind, rec.Op)
	}
	if err := json.Unmarshal(rec.Mutation, &out); err != nil {
		return out, fmt.Errorf("emaildomain: decode the %s payload on %s: %w", rec.Op, rec.Subject, err)
	}
	return out, nil
}

// EncodeBarrier renders the read index's payload-free append. An op id is refused: a
// repeat would be answered from the dedupe cache with no quorum.
func EncodeBarrier(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.BarrierKind {
		return nil, fmt.Errorf("emaildomain: %q is not a barrier envelope", env.Kind)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("emaildomain: a barrier carries no op id and this one has one")
	}
	return Encode(Record{Envelope: Envelope{Subject: BarrierSubject(), Op: OpBarrier, Gen: env.Gen}})
}

// EncodeTrimmed renders the trim's trimmed record (ADR-0080). The writer travels, so the
// eviction gate can drop an evicted node's; no op id.
func EncodeTrimmed(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.TrimmedKind || env.Subject.Kind != statelog.TrimmedKind {
		return nil, fmt.Errorf("emaildomain: a %q envelope on %q is not a trimmed record",
			env.Kind, env.Subject)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("emaildomain: a trimmed record carries no op id and this one has one")
	}
	floor, err := statelog.TrimmedFloor(Domain{}.Stream().Name, env.Subject)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: %w", err)
	}
	return Encode(Record{Envelope: Envelope{Subject: TrimmedSubject(floor), Op: OpTrimmed,
		Gen: env.Gen, Writer: env.Writer}})
}
