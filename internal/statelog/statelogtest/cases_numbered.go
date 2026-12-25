package statelogtest

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// runNumbered reports what [StopsANumberedBuild] found.
func runNumbered(t *testing.T, new Factory) {
	t.Helper()
	t.Run("a build that reads a record version refuses every record", func(t *testing.T) {
		if err := StopsANumberedBuild(new(t)); err != nil {
			t.Fatal(err)
		}
	})
}

// numberedEnvelope is the check every domain's envelope reader made while a
// record carried a version number, copied rather than imported because no reader
// here makes it any more: a version of zero, or none, is refused.
func numberedEnvelope(payload []byte) (int, error) {
	var env struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return 0, fmt.Errorf("decode the record envelope: %w", err)
	}
	if env.V <= 0 {
		return 0, fmt.Errorf("a record carries version %d", env.V)
	}
	return env.V, nil
}

// StopsANumberedBuild holds every record a domain can encode to being refused
// by a build that reads a version number. Refused, that build's applier stops
// ([statelog.ErrStopped]) and says so; read as some version, the record would be
// applied by rules its writer no longer keeps, and two nodes' rows would differ
// with nothing to say it.
//
// EVERY ENCODER, not one kind's: a gate, a barrier and the trim's record are
// each encoded by a function of their own. Exported and returning the verdict
// for [Declaration]'s reason.
func StopsANumberedBuild(c Candidate) error {
	name := c.Domain.Name()
	type encoded struct {
		what string
		body []byte
		err  error
	}
	var records []encoded
	add := func(what string, body []byte, err error) {
		records = append(records, encoded{what: what, body: body, err: err})
	}
	for _, kind := range c.Kinds {
		body, err := c.Encode(kind, "suite-object", "suite-op", nil)
		add("a "+kind+" record", body, err)
	}
	for _, field := range c.Domain.RecordFields() {
		if field.Retired {
			continue
		}
		if !c.carries(statelog.RecordFields{field}) {
			return fmt.Errorf("%s declares versioned fields and no record carrying one", name)
		}
		body, err := c.carrying(field)
		add("a record carrying "+field.Name, body, err)
	}
	if c.EncodeGate != nil {
		for what, readmit := range map[string]bool{"an eviction": false, "a readmission": true} {
			body, err := c.EncodeGate("suite-node", readmit)
			add(what, body, err)
		}
	}
	if c.EncodeTrimmed != nil {
		body, err := c.EncodeTrimmed(statelog.TrimmedEnvelope(
			statelog.Position{Stream: c.spec().Name, Generation: SuiteGeneration, Seq: 1}, SuiteWriter))
		add("a trimmed record", body, err)
	}
	if c.EncodeBarrier != nil {
		body, err := c.EncodeBarrier(statelog.Envelope{
			Kind:    statelog.BarrierKind,
			Subject: statelog.Subject{Kind: statelog.BarrierKind},
			Gen:     SuiteGeneration,
			Scope:   statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}},
		})
		add("a barrier", body, err)
	}
	if len(records) == 0 {
		return fmt.Errorf("%s's candidate encodes no record, so this certifies nothing", name)
	}
	for _, rec := range records {
		if rec.err != nil {
			return fmt.Errorf("%s could not encode %s: %w", name, rec.what, rec.err)
		}
		if err := refusedByANumberedBuild(rec.body); err != nil {
			return fmt.Errorf("%s: %s: %w", name, rec.what, err)
		}
	}
	return nil
}

// refusedByANumberedBuild reports a payload [numberedEnvelope] would read. The
// refusal must be over the VERSION: a payload that is not an object at all is
// refused too, and would pass for the wrong reason.
func refusedByANumberedBuild(payload []byte) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(payload, &object); err != nil {
		return fmt.Errorf("the record is not a JSON object: %w", err)
	}
	if v, err := numberedEnvelope(payload); err == nil {
		return fmt.Errorf("a build that reads a version number takes this record as "+
			"version %d and applies it by that version's rules — no record may carry "+
			"a \"v\" at its root", v)
	}
	return nil
}
