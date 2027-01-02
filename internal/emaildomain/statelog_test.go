package emaildomain_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/events/types"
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
			// WHAT A RECORD DOES WHERE ONE BEFORE IT WAS LOST.
			Lost: lostRows(),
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

// WHAT THE EMAIL LOG SAYS OF ITSELF, each answer one whose opposite nobody would notice until
// it did harm.
func TestTheEmailDomainsDeclaration(t *testing.T) {
	t.Parallel()
	d := emaildomain.Domain{}
	if d.GatesSeatAdmission() {
		t.Error("strangers cause this log's records, so a flood of email would keep every agent from starting")
	}
	if !d.ClaimsIdentity() {
		t.Error("a node whose copy differs from the others would go on deciding about emails")
	}
	if spec := d.Stream(); spec.Replay != statelog.ReplayStrict {
		t.Errorf("the replay is %q: a record that is passed over is an email that nobody answers", spec.Replay)
	}
	if group := d.FeedGroup(); group != "" {
		t.Errorf("the feed group is %q, which nobody reads, so the trim would wait for it for good", group)
	}
	if d.Name() != "email" || d.Stream().Name != "CREWLET_EMAIL_LOG" {
		t.Errorf("the log is %q on %q: what runs already is found by these two names", d.Name(), d.Stream().Name)
	}
}

// A SERVER THAT IS OUT TAKES NO EMAIL, AND ONE THAT WAS TAKEN BACK DOES AGAIN. Every other
// server drops what the first one writes, so it must not tell a sender yes.
//
// Mutation: have Fence.Evicted answer found alone.
func TestAServerThatWasTakenBackTakesEmailAgain(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	gate, err := emaildomain.NewGateWriter(b.publisher)
	if err != nil {
		t.Fatal(err)
	}
	jane := iam.Actor{Name: "jane.doe", Kind: iam.ActorHuman}
	for i, step := range []struct {
		write func(context.Context, iam.Actor, string, string, ...statelog.Position) (statelog.Result, error)
		out   bool
	}{{gate.EvictNode, true}, {gate.ReadmitNode, false}} {
		if _, err := step.write(t.Context(), jane, statelog.NewOpID(time.Now(), "gate"), "node-a"); err != nil {
			t.Fatalf("gate %d: %v", i, err)
		}
		a.caughtUp(t)
		s, err := a.Take(t.Context(), arrival(t, i))
		var refused *statelog.Unavailable
		if out := errors.As(err, &refused) && refused.Reason == statelog.ReasonEvicted; out != step.out {
			t.Errorf("out %v: an email stands %+v, %v", step.out, s, err)
		}
	}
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

// AN EVICTION AND A REANCHOR SAY WHO RAN THEM, as on every log: the name, its kind and the
// credential it acted through, by which a stolen token is found. A reanchor that names nobody
// is the node's own.
//
// Mutation: leave the credential out of stamped, or out of GenerationRecord.
func TestAnEvictionAndAReanchorSayWhoRanThem(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	jane := iam.Actor{Name: "jane.doe", Kind: iam.ActorHuman, OperatorID: "pat:0192f00d"}
	names := func(what string, payload []byte, want iam.Actor) {
		t.Helper()
		record, err := emaildomain.Decode(payload)
		if err != nil {
			t.Fatalf("decode %s: %v", what, err)
		}
		if got := (iam.Actor{Name: record.Actor, Kind: record.ActorKind, OperatorID: record.OperatorID}); got != want {
			t.Errorf("%s names %+v, want %+v", what, got, want)
		}
	}
	w, err := emaildomain.NewGateWriter(n.publisher)
	if err != nil {
		t.Fatal(err)
	}
	for what, gate := range map[string]func(context.Context, iam.Actor, string, string, ...statelog.Position) (statelog.Result, error){
		"an eviction": w.EvictNode, "a readmission": w.ReadmitNode,
	} {
		if _, err := gate(t.Context(), jane, statelog.NewOpID(time.Now(), "gate"), "node-gone"); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		records := n.payloads(t)
		names(what, records[len(records)-1], jane)
	}
	facts := statelog.GenerationFacts{Generation: 2, Writer: "node-a", By: jane.Name, ByKind: jane.Kind,
		OperatorID: jane.OperatorID, Inputs: statelog.ReanchorInputs{StreamCreatedAt: suiteStamped}}
	for want, by := range map[iam.Actor]string{jane: jane.Name, {Name: "node-a", Kind: iam.ActorSystem}: ""} {
		facts.By = by
		record, _, err := emaildomain.GenerationRecord{}.GenerationRecord(facts)
		if err != nil {
			t.Fatalf("encode a generation: %v", err)
		}
		names("a reanchor", record.Payload, want)
	}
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

// carryingSuiteRecord is a record carrying exactly one versioned field. The framework's own
// the suite carries itself.
func carryingSuiteRecord(field statelog.VersionedField) ([]byte, error) {
	change := suiteChange("carrying")
	switch field.Name {
	case "Row.WorkingFor":
		change.Rows[0].WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "dana", Grants: &[]iam.Grant{iam.GrantWorklet}}
	case "Row.WorkingFor.WordsOf":
		change.Rows[0].WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "dana",
			WordsOf: types.EmailConversation(uuid.NewSHA1(uuid.Nil, []byte("carrying")))}
	case "Row.WorkingForAccount":
		change.Rows[0].WorkingForAccount = "0198f2a4-6c1e-7d3a-9b52-4f8e0c7a1d63"
	case "Row.Stray":
		change.Rows[0].Stray = true
	case "Row.Encryption":
		change.Rows[0].Encryption = email.EncryptionToServer
	case "Step.Encryption":
		change.Steps[0].Encryption = email.EncryptionToServer
	default:
		return nil, fmt.Errorf("no suite record carries %s: add one here with its row", field.Name)
	}
	return rawRecord(emaildomain.BookSubject(), "suite-node", "suite-carrying", emaildomain.OpChange, change)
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
