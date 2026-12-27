package emaildomain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
)

// THE EMAIL DOMAIN IS CERTIFIED BY THE FRAMEWORK'S OWN SUITE, from its declaration through
// its envelope, determinism, idempotency, stamp, evictions and node gates, as every other
// domain is.
func TestTheEmailDomainIsACertifiedDomain(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return statelogtest.Candidate{
			Domain:  emaildomain.Domain{},
			Applier: emaildomain.NewApplier(nil),
			Record:  emaildomain.Record{},
			Payload: recordPayload,
			// Migrate is nil: the tables ship in the replicated estate's own migration.
			Encode:        encodeSuiteRecord,
			Carrying:      carryingSuiteRecord,
			Kinds:         kindNames(),
			Rows:          emaildomain.NewRows,
			Write:         suiteWrite,
			EncodeGate:    encodeSuiteGate,
			EncodeBarrier: emaildomain.EncodeBarrier,
			EncodeTrimmed: emaildomain.EncodeTrimmed,
		}
	})
}

// THE EMAIL GATE READER KEEPS THE RULE EVERY READER SHARES, on the one gate this log has: a
// writer's eviction window, half-open at both ends.
func TestTheEmailGateReaderKeepsTheEvictionWindow(t *testing.T) {
	t.Parallel()
	statelogtest.RunEvictionGates(t, func(t *testing.T) statelogtest.EvictionGateCandidate {
		change := func(id, writer, opID string) ([]byte, error) {
			return rawRecord(emaildomain.BookSubject(), writer, opID, emaildomain.OpChange, suiteChange(id))
		}
		return statelogtest.EvictionGateCandidate{
			Candidate: statelogtest.Candidate{
				Domain:  emaildomain.Domain{},
				Applier: emaildomain.NewApplier(nil),
				Encode:  encodeSuiteRecord,
				Kinds:   kindNames(),
			},
			Reader:       func(db store.ReplicatedReader) statelog.Gates { return emaildomain.NewGates(db) },
			Kind:         string(emaildomain.KindBook),
			SubjectKinds: kindNames(),
			Create:       change, Write: change,
			Evict: func(node, writer, opID string) ([]byte, error) {
				return rawRecord(emaildomain.EvictionSubject(node), writer, opID, emaildomain.OpEviction,
					evictionOf(node, false))
			},
			Readmit: func(node, writer, opID string) ([]byte, error) {
				return rawRecord(emaildomain.EvictionSubject(node), writer, opID, emaildomain.OpEviction,
					evictionOf(node, true))
			},
			// THE EVICTION IS THE ONLY GATE, said with an empty map: a deletion is none.
			ApplyGates: map[string]func(id, writer, opID string) ([]byte, error){},
		}
	})
}

// kindNames is every kind the domain writes, from the enum.
func kindNames() []string {
	out := make([]string, 0, len(emaildomain.ObjectKinds))
	for _, k := range emaildomain.ObjectKinds {
		out = append(out, string(k))
	}
	return out
}

// suiteStamped is the instant every suite record names.
var suiteStamped = time.Unix(1_700_000_000, 0).UTC()

// suiteChange is a decision that writes the email called id whole, moves it one step on,
// counts it, blocks an address and deletes another email.
func suiteChange(id string) emaildomain.Change {
	row := emaildomain.Row{Step: emaildomain.Step{ID: id, State: email.StateAccepted, AgentKey: "maya",
		DueAt: store.EncodeTime(suiteStamped)}, Agent: "maya", Kind: email.KindMail, Who: email.WhoOutsider,
		At: store.EncodeTime(suiteStamped), WriterKey: "w", Sealed: "sealed", Size: 7}
	step := row.Step
	step.State = email.StateHanded
	return emaildomain.Change{Rows: []emaildomain.Row{row}, Steps: []emaildomain.Step{step},
		Counts: []emaildomain.Count{{Scope: "org", Counter: "received", Period: "day", Label: "2031-04-07", Used: 1}},
		Blocks: []emaildomain.Block{{AddressKey: "a/" + id, Why: "no_mail"}}, Gone: []string{"gone/" + id}}
}

// encodeSuiteRecord builds one valid record of each kind about id, stating needs.
func encodeSuiteRecord(kind, id, opID string, needs []string) ([]byte, error) {
	subject, op, payload := emaildomain.Subject{Kind: emaildomain.ObjectKind(kind), ID: id}, emaildomain.OpBarrier, any(nil)
	switch subject.Kind {
	case emaildomain.KindBook:
		subject, op, payload = emaildomain.BookSubject(), emaildomain.OpChange, suiteChange(id)
	case emaildomain.KindEviction:
		op, payload = emaildomain.OpEviction, evictionOf(id, false)
	case emaildomain.KindGeneration:
		subject, op = emaildomain.GenerationSubject(2), emaildomain.OpGeneration
		payload = emaildomain.Generation{Generation: 2, By: "suite", StreamAt: suiteStamped}
	case emaildomain.KindTrimmed:
		op = emaildomain.OpTrimmed
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return emaildomain.Encode(emaildomain.Record{Envelope: emaildomain.Envelope{Needs: needs, OpID: opID,
		Subject: subject, Op: op, Gen: 1, Writer: "suite-node"}, Mutation: body})
}

// carryingSuiteRecord is a record carrying exactly one versioned field. The email log has
// none but the framework's own, which the suite carries itself.
func carryingSuiteRecord(field statelog.VersionedField) ([]byte, error) {
	return nil, fmt.Errorf("no suite record carries %s: add one here with its row", field.Name)
}

// evictionOf is node's eviction, or its readmission.
func evictionOf(node string, readmit bool) emaildomain.Eviction {
	return emaildomain.Eviction{NodeID: node, EvictedBy: "suite", EvictedAt: suiteStamped, Readmitted: readmit}
}

// encodeSuiteGate is a node's eviction or readmission as a peer publishes it.
func encodeSuiteGate(node string, readmit bool) ([]byte, error) {
	opID := "suite-evict-" + node
	if readmit {
		opID = "suite-readmit-" + node
	}
	return rawRecord(emaildomain.EvictionSubject(node), "suite-peer", opID, emaildomain.OpEviction,
		evictionOf(node, readmit))
}

// rawRecord is one record as a writer stamps it.
func rawRecord(subject emaildomain.Subject, writer, opID string, op emaildomain.OpKind, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return emaildomain.Encode(emaildomain.Record{Envelope: emaildomain.Envelope{OpID: opID, Subject: subject, Op: op,
		Gen: 1, Writer: writer}, Mutation: body})
}

// suiteWrite is one write through each of the domain's own writers.
func suiteWrite(ctx context.Context, pub *statelog.Publisher, _ store.ReplicatedReader) error {
	w, err := emaildomain.NewGateWriter(pub)
	if err != nil {
		return err
	}
	_, err = w.EvictNode(ctx, iam.Actor{Name: "suite", Kind: iam.ActorSystem},
		statelog.NewOpID(time.Now(), "suite"), "node-"+uuid.NewString())
	return err
}

// recordPayload is the zero value of what a record of (kind, op) carries, off the domain's
// own decoder.
func recordPayload(kind, op string) (any, error) {
	return emaildomain.DecodeMutation(emaildomain.Record{Envelope: emaildomain.Envelope{
		Subject: emaildomain.Subject{Kind: emaildomain.ObjectKind(kind)}, Op: emaildomain.OpKind(op),
	}, Mutation: []byte(`{}`)})
}
