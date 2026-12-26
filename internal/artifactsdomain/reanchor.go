package artifactsdomain

import (
	"encoding/json"
	"fmt"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE ARTIFACTS LOG'S HALF OF A REANCHOR is one record ([statelog.Reanchor]
// owns the steps), from which the applier writes `artifacts_log_generations`.
// No version reset: positions in the new generation are above every old one by
// construction, so every version guard and history position still compares.

// GenerationRecord is the artifacts log's [statelog.GenerationEncoder].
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

// GenerationRecord encodes the new generation's record, create-only on its own
// subject, under [statelog.GenerationFacts.OpID], authored by the operator who
// ran the reanchor.
func (GenerationRecord) GenerationRecord(f statelog.GenerationFacts) (statelog.GenerationRecord, bool, error) {
	subject := GenerationSubject(f.Generation)
	actor := generationActor(f)
	body, err := json.Marshal(Generation{
		Generation: f.Generation, By: actor.Name,
		PrevHighest: f.Inputs.Highest, From: f.Inputs.Through, GivenUp: f.GivenUp, Gates: f.Gates, Rows: f.Rows, StreamAt: f.Inputs.StreamCreatedAt.UTC(),
	})
	if err != nil {
		return statelog.GenerationRecord{}, false, fmt.Errorf("artifactsdomain: "+
			"encode generation %d: %w", f.Generation, err)
	}
	opID := f.OpID()
	encoded, err := Encode(MutationRecord{
		RecordEnvelope: RecordEnvelope{
			OpID: opID, Subject: subject, Op: OpGeneration,
			CreatedAt: f.At.UTC(), Gen: f.Generation, Writer: f.Writer,
			Scope: ScopeSet{Subject: true},
		},
		Mutation: body,
		Actor:    actor.Name, ActorKind: actor.Kind, OperatorID: actor.OperatorID,
	})
	if err != nil {
		return statelog.GenerationRecord{}, false, err
	}
	return statelog.GenerationRecord{
		Subject: subject.framework(), OpID: opID, Payload: encoded,
	}, true, nil
}

// generationActor is a generation record's author, by
// [statelog.GenerationFacts.Author]; NOBODY NAMED IS THE NODE, recorded under
// its own id as the engine.
func generationActor(f statelog.GenerationFacts) iam.Actor {
	party, named := f.Author()
	if !named {
		return iam.Actor{Name: f.Writer, Kind: iam.ActorSystem}
	}
	return party
}
