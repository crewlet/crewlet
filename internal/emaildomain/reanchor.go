package emaildomain

import (
	"encoding/json"
	"fmt"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// GenerationRecord is the email log's half of a reanchor: one record saying that the log
// was adopted at a new generation ([statelog.GenerationEncoder]). It resets no row.
type GenerationRecord struct{}

// GenerationSubject is the subject generation gen's record is published on.
func (GenerationRecord) GenerationSubject(gen uint32) (statelog.Subject, bool) {
	return GenerationSubject(gen).framework(), true
}

// GenerationDecided is whose rows a generation record decided about.
func (GenerationRecord) GenerationDecided(payload []byte) (statelog.Decided, error) {
	rec, err := Decode(payload)
	if err != nil {
		return statelog.Decided{}, err
	}
	body, err := decodePayload[Generation](rec)
	return statelog.Decided{From: body.From, GivenUp: body.GivenUp, Gates: body.Gates, Rows: body.Rows}, err
}

// GenerationRecord encodes the reanchor's record for the new generation, create-only on
// the generation's own subject, under the operation id the framework derives
// ([statelog.GenerationFacts.OpID]). It names the operator who ran it, or the node as the
// engine where nobody is named.
func (GenerationRecord) GenerationRecord(f statelog.GenerationFacts) (statelog.GenerationRecord, bool, error) {
	by, named := f.Author()
	if !named {
		by = iam.Actor{Name: f.Writer, Kind: iam.ActorSystem}
	}
	body, err := json.Marshal(Generation{
		Generation: f.Generation, By: by.Name, PrevHighest: f.Inputs.Highest,
		StreamAt: f.Inputs.StreamCreatedAt.UTC(), From: f.Inputs.Through, GivenUp: f.GivenUp,
		Gates: f.Gates, Rows: f.Rows,
	})
	if err != nil {
		return statelog.GenerationRecord{}, false, fmt.Errorf("emaildomain: encode generation %d: %w", f.Generation, err)
	}
	subject := GenerationSubject(f.Generation)
	encoded, err := Encode(Record{Envelope: Envelope{OpID: f.OpID(), Subject: subject, Op: OpGeneration,
		Gen: f.Generation, Writer: f.Writer}, Mutation: body, Actor: by.Name, ActorKind: by.Kind, OperatorID: by.OperatorID})
	if err != nil {
		return statelog.GenerationRecord{}, false, err
	}
	return statelog.GenerationRecord{Subject: subject.framework(), OpID: f.OpID(), Payload: encoded}, true, nil
}
