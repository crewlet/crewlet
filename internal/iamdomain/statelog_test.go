package iamdomain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
)

// THE IDENTITY ESTATE IS CERTIFIED BY THE FRAMEWORK'S OWN SUITE, as a domain
// whose ROWS ARE CIPHERTEXT: the determinism half compares table CONTENT, so
// it holds only because sealing happens at the WRITER, not on each node,
// which keeps names, addresses and seeds ciphertext on the log too.
func TestTheIdentityDomainIsACertifiedDomain(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return statelogtest.Candidate{
			Domain: iamdomain.Domain{},
			// NO DIRECTORY SIGNAL: nothing here rebuilds a registry.
			Applier: iamdomain.NewApplier("suite-node", nil),
			Record:  iamdomain.MutationRecord{},
			Payload: recordPayload,
			// WHAT A RECORD DOES WHERE ONE BEFORE IT WAS LOST.
			Lost: lostRows(),
			// Migrate is nil: the tables ship in the replicated estate's
			// migrations, so the suite proves the schema they create.
			Encode: encodeSuiteRecord,
			// A record carrying each versioned field alone, which a build
			// that does not read the field retains.
			Carrying: carryingSuiteRecord,
			Kinds:    suiteKinds(),
			Rows:     iamdomain.NewRows,
			Write:    suiteWrite,
			// THE PRODUCTION ENCODER the engine hands the trim (ADR-0080).
			EncodeTrimmed: iamdomain.EncodeTrimmed,
			// AND OF ITS READ INDEX'S BARRIER: certified to write no row.
			EncodeBarrier: iamdomain.EncodeBarrier,
			// THE GATE RECORD, through a peer's writer, so the trim learns
			// an evicted node has left this log.
			EncodeGate: encodeSuiteGate,
		}
	})
}

// suiteWrite is one write through [iamdomain.Writer]'s shared builder,
// [iamdomain.Writer.request], where the framework's stamp is kept or lost.
func suiteWrite(ctx context.Context, pub *statelog.Publisher, db store.ReplicatedReader) error {
	w, err := iamdomain.NewWriter(iamdomain.WriterDeps{
		Publisher: pub, DB: db, Actor: "suite", ActorKind: iam.KindMachine,
		Grants: []iam.Grant{iam.GrantAdmin}, Fleet: fleettime.New(nil, nil),
	})
	if err != nil {
		return err
	}
	_, err = w.EvictNode(ctx, statelog.NewOpID(time.Now(), "suite-evict"), "suite-peer")
	return err
}

// encodeSuiteGate is the eviction record a peer's writer publishes onto this
// log, or with readmit the inverse commit that takes the node back.
func encodeSuiteGate(node string, readmit bool) ([]byte, error) {
	opID := "suite-evict-" + node
	if readmit {
		opID = "suite-readmit-" + node
	}
	return gateSuiteRecord(iamdomain.EvictionSubject(node), iamdomain.OpEviction,
		"", "suite-peer", opID, iamdomain.RootScope(),
		iamdomain.Eviction{Readmit: readmit, By: "suite"})
}

// THE IDENTITY ESTATE'S GATE READER KEEPS THE RULE EVERY READER SHARES,
// certified by the same family as every other domain's. Its removal gate is
// keyed on the PERSON, so it is asked about the person's own subject; a record
// whose person is in its payload never reaches it ([iamdomain.Gates]).
func TestTheIdentityGateReaderKeepsTheSharedRule(t *testing.T) {
	t.Parallel()
	statelogtest.RunGates(t, func(t *testing.T) statelogtest.GateCandidate {
		return statelogtest.GateCandidate{
			Candidate: statelogtest.Candidate{
				Domain:  iamdomain.Domain{},
				Applier: iamdomain.NewApplier("suite-node", nil),
				Encode:  encodeSuiteRecord,
				Kinds:   suiteKinds(),
			},
			Reader: func(db store.ReplicatedReader) statelog.Gates { return iamdomain.NewGates(db) },
			// A PERSON: a removal's tombstone is this log's deletion marker.
			Kind: string(iamdomain.KindPerson),
			// EVERY KIND, so the applier is asked which the tombstone
			// covers: a directory record names its person in the payload
			// alone, and a session about somebody else is left alone.
			SubjectKinds: suiteKinds(),
			// AN ENROLMENT, on the directory, names the person in its
			// payload alone.
			Create: func(id, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(iamdomain.DirectorySubject(), iamdomain.OpEnrol,
					id, writer, opID, iamdomain.PeopleScope(id), iamdomain.Enrolled{
						V: iamdomain.DocumentVersion, Person: gateSuitePerson(nil),
						Holds: iamdomain.Identifiers{Login: id + ".suite"},
					})
			},
			Write: func(id, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(iamdomain.PersonSubject(id), iamdomain.OpUpdate,
					id, writer, opID, iamdomain.PeopleScope(id),
					gateSuitePerson([]iam.Grant{iam.GrantWorklet}))
			},
			// A REMOVAL IS THE PURGE: no inverse, and its tombstone drops
			// every later record about the person.
			Purge: func(id, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(iamdomain.DirectorySubject(), iamdomain.OpRemove,
					id, writer, opID, iamdomain.PeopleScope(id),
					iamdomain.Removal{})
			},
			Evict: func(node, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(iamdomain.EvictionSubject(node),
					iamdomain.OpEviction, "", writer, opID, iamdomain.RootScope(),
					iamdomain.Eviction{By: "suite"})
			},
			Readmit: func(node, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(iamdomain.EvictionSubject(node),
					iamdomain.OpEviction, "", writer, opID, iamdomain.RootScope(),
					iamdomain.Eviction{Readmit: true, By: "suite"})
			},
			// AN IDENTITY CHANGE arbitrates on the directory with its
			// person in the payload: only the body names its removal gate.
			About: func(id, writer, opID string) (statelog.Subject, []byte, error) {
				subject := iamdomain.DirectorySubject()
				body, err := gateSuiteRecord(subject, iamdomain.OpIdentity, id, writer,
					opID, iamdomain.PeopleScope(id),
					iamdomain.IdentityChange{V: iamdomain.DocumentVersion,
						Login: "moved." + id})
				return statelog.Subject{Kind: string(subject.Kind), ID: subject.ID},
					body, err
			},
		}
	})
}

// gateSuiteRecord is one record the gate family applies, written by writer.
func gateSuiteRecord(subject iamdomain.Subject, op iamdomain.OpKind, person,
	writer, opID string, scope iamdomain.ScopeSet, payload any) ([]byte, error) {

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return iamdomain.Encode(iamdomain.MutationRecord{
		RecordEnvelope: iamdomain.RecordEnvelope{
			OpID: opID, Subject: subject, Op: op,
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1, Writer: writer,
			Scope: scope,
		},
		Mutation: body, Person: person, Actor: "suite", ActorKind: iam.KindMachine,
	})
}

// gateSuitePerson is an enrolled person's document, holding grants.
func gateSuitePerson(grants []iam.Grant) iamdomain.Person {
	return iamdomain.Person{
		V: iamdomain.DocumentVersion, Kind: iam.KindPerson, Stage: iam.StageActive,
		NameSealed: "sealed:name", EmailSealed: "sealed:email", Grants: grants,
	}
}

// suiteKinds is every kind this domain declares, as the suite takes them.
func suiteKinds() []string {
	out := make([]string, 0, len(iamdomain.ObjectKinds))
	for _, kind := range iamdomain.ObjectKinds {
		out = append(out, string(kind))
	}
	return out
}

func encodeSuiteRecord(kind, id, opID string, needs []string) ([]byte, error) {
	rec := iamdomain.MutationRecord{
		RecordEnvelope: iamdomain.RecordEnvelope{
			Needs:     needs,
			OpID:      opID,
			Subject:   iamdomain.Subject{Kind: iamdomain.ObjectKind(kind), ID: id},
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
			Gen:       1,
			Writer:    "suite-node",
		},
		Actor:     "suite",
		ActorKind: iam.KindMachine,
	}
	// A SINGLETON KIND NAMES NO OBJECT, whatever id the suite hands it.
	if !rec.Subject.Kind.Identified() {
		rec.Subject.ID = ""
	}
	op, person, payload, scope := suitePayload(iamdomain.ObjectKind(kind), id)
	rec.Op = op
	rec.Person = person
	rec.Scope = scope
	if payload != nil {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		rec.Mutation = body
	}
	return iamdomain.Encode(rec)
}

// carryingSuiteRecord is a record carrying exactly the versioned field named
// and no other, what it needs left to the domain's encoder.
func carryingSuiteRecord(field statelog.VersionedField) ([]byte, error) {
	const id = "018f3a9c-0000-7000-8000-0000000ca44e"
	op, person, payload, scope := suitePayload(iamdomain.KindDirectory, id)
	subject := iamdomain.DirectorySubject()
	switch field.Name {
	case "Session.IssuerSession":
		op, person, payload, scope = suitePayload(iamdomain.KindSession, id)
		opened := payload.(iamdomain.Session)
		opened.IssuerSession = "issuer-session-blind-" + id
		payload, subject = opened, iamdomain.SessionSubject(id)
	case "Session.IssuerCheck":
		op, person, payload, scope = suitePayload(iamdomain.KindSession, id)
		opened := payload.(iamdomain.Session)
		opened.IssuerCheck = session.IssuerCheck{ID: id}
		payload, subject = opened, iamdomain.SessionSubject(id)
	case "RecordEnvelope.Op link":
		op, payload = iamdomain.OpLink, iamdomain.IssuerLink{
			V: iamdomain.DocumentVersion, Issuer: "issuer-blind-" + id}
	case "Identifiers.Issuer":
		enrolled := payload.(iamdomain.Enrolled)
		enrolled.Holds.Issuer = "issuer-blind-" + id
		payload = enrolled
	case "Sweep.Closed":
		op, person, payload, scope = suitePayload(iamdomain.KindSweep, id)
		swept := payload.(iamdomain.Sweep)
		swept.Closed = time.Unix(1_700_000_000, 0).UTC()
		payload, subject = swept, iamdomain.SweepSubject(swept.Bucket)
	case "Credential.RevokedAt":
		op, person, payload, scope = suitePayload(iamdomain.KindPerson, id)
		document := payload.(iamdomain.Person)
		document.Credentials = []iamdomain.Credential{revokedSuiteToken()}
		payload, subject = document, iamdomain.PersonSubject(id)
	case "Credential.RevokedAt under person":
		enrolled := payload.(iamdomain.Enrolled)
		enrolled.Person.Credentials = []iamdomain.Credential{revokedSuiteToken()}
		payload = enrolled
	default:
		return nil, fmt.Errorf("no carrying record for %s", field.Name)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return iamdomain.Encode(iamdomain.MutationRecord{
		RecordEnvelope: iamdomain.RecordEnvelope{
			OpID: "carrying-" + field.Name, Subject: subject,
			Op: op, CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1,
			Writer: "suite-node", Scope: scope,
		},
		Mutation: body, Person: person, Actor: "suite", ActorKind: iam.KindMachine,
	})
}

// revokedSuiteToken is a machine token its writer revoked.
func revokedSuiteToken() iamdomain.Credential {
	return iamdomain.Credential{V: iamdomain.DocumentVersion, ID: "suite-token",
		Method: iamdomain.MethodToken, Verifier: "suite-hash",
		RevokedAt: time.Unix(1_700_000_000, 0).UTC()}
}

// suitePerson is the person a session, a status change and a sweep are about.
const suitePerson = "018f3a9c-0000-7000-8000-00000000f00d"

// suitePayload is one valid (op, person, payload, scope) per kind: the
// directory enrols a person under the id and the person kind then changes
// their document, the sequence [iamdomain.ObjectKinds]' order certifies.
func suitePayload(kind iamdomain.ObjectKind, id string) (
	iamdomain.OpKind, string, any, iamdomain.ScopeSet) {

	person := iamdomain.PeopleScope(suitePerson)
	switch kind {
	case iamdomain.KindDirectory:
		return iamdomain.OpEnrol, id, iamdomain.Enrolled{
			V: iamdomain.DocumentVersion,
			Person: iamdomain.Person{
				V: iamdomain.DocumentVersion, Kind: iam.KindPerson,
				Stage:      iam.StageActive,
				NameSealed: "sealed:name", EmailSealed: "sealed:email",
				Grants: []iam.Grant{iam.GrantAdmin},
			},
			Holds: iamdomain.Identifiers{EmailBlind: "blind-" + id,
				Login: id + ".suite"},
		}, iamdomain.PeopleScope(id)
	case iamdomain.KindPerson:
		return iamdomain.OpUpdate, id, iamdomain.Person{
			V: iamdomain.DocumentVersion, Kind: iam.KindPerson,
			Stage:      iam.StageActive,
			NameSealed: "sealed:renamed", EmailSealed: "sealed:email",
			Grants: []iam.Grant{iam.GrantWorklet},
		}, iamdomain.PeopleScope(id)
	case iamdomain.KindSession:
		return iamdomain.OpOpen, suitePerson, iamdomain.Session{
			V: iamdomain.DocumentVersion, Person: suitePerson, Epoch: 1,
			AbsoluteExpiresAt: fleettime.StoredDeadline(time.Unix(1_800_000_000, 0).UTC()),
		}, person
	case iamdomain.KindSweep:
		return iamdomain.OpSweep, "", iamdomain.Sweep{
			V: iamdomain.DocumentVersion, Bucket: 0,
		}, iamdomain.BucketScope(0)
	case iamdomain.KindEviction:
		return iamdomain.OpEviction, "", iamdomain.Eviction{
			By: "suite",
		}, iamdomain.RootScope()
	case iamdomain.KindGeneration:
		return iamdomain.OpGeneration, "", iamdomain.Generation{
			Generation: 1, By: "suite",
		}, iamdomain.RootScope()
	case iamdomain.KindBarrier:
		return iamdomain.OpBarrier, "", nil, iamdomain.RootScope()
	case iamdomain.KindTrimmed:
		return iamdomain.OpTrimmed, "", nil, iamdomain.RootScope()
	}
	return iamdomain.OpUpdate, suitePerson, nil, person
}

// suiteOps is the ops each kind of record carries: what [iamdomain.Applier] applies on it.
var suiteOps = map[iamdomain.ObjectKind][]iamdomain.OpKind{
	iamdomain.KindDirectory: {iamdomain.OpEnrol, iamdomain.OpInvite, iamdomain.OpCancel, iamdomain.OpIdentity,
		iamdomain.OpLink, iamdomain.OpRemove},
	iamdomain.KindPerson:       {iamdomain.OpUpdate, iamdomain.OpStatus, iamdomain.OpRevoke, iamdomain.OpPassword},
	iamdomain.KindSession:      {iamdomain.OpOpen, iamdomain.OpClose},
	iamdomain.KindInvalidation: {iamdomain.OpInvalidate},
	iamdomain.KindSweep:        {iamdomain.OpSweep},
	iamdomain.KindEviction:     {iamdomain.OpEviction},
	iamdomain.KindGeneration:   {iamdomain.OpGeneration},
	iamdomain.KindBarrier:      {iamdomain.OpBarrier},
	iamdomain.KindTrimmed:      {iamdomain.OpTrimmed},
}

// recordPayload is the zero value of what a record of (kind, op) carries, by the
// decoder its applier reads the op with. No op is written on two kinds with two
// payloads, so the kind decides nothing.
func recordPayload(kind, op string) (any, error) {
	if !slices.Contains(suiteOps[iamdomain.ObjectKind(kind)], iamdomain.OpKind(op)) {
		return nil, fmt.Errorf("no record of %s is a %s", kind, op)
	}
	empty := []byte(`{}`)
	switch iamdomain.OpKind(op) {
	case iamdomain.OpInvite:
		return iamdomain.DecodeInvitation(empty)
	case iamdomain.OpCancel:
		return iamdomain.DecodeCancellation(empty)
	case iamdomain.OpEnrol:
		return iamdomain.DecodeEnrolled(empty)
	case iamdomain.OpIdentity:
		return iamdomain.DecodeIdentity(empty)
	case iamdomain.OpLink:
		return iamdomain.DecodeIssuerLink(empty)
	case iamdomain.OpUpdate:
		return iamdomain.DecodePerson(empty)
	case iamdomain.OpStatus:
		return iamdomain.DecodeStatus(empty)
	case iamdomain.OpRevoke:
		return iamdomain.DecodeRevocation(empty)
	case iamdomain.OpPassword:
		return iamdomain.DecodePasswordChange(empty)
	case iamdomain.OpRemove:
		return iamdomain.DecodeRemoval(empty)
	case iamdomain.OpOpen, iamdomain.OpClose:
		return iamdomain.DecodeSession(empty)
	case iamdomain.OpInvalidate:
		return iamdomain.DecodeInvalidation(empty)
	case iamdomain.OpSweep:
		return iamdomain.DecodeSweep(empty)
	case iamdomain.OpEviction:
		return iamdomain.DecodeEviction(empty)
	case iamdomain.OpGeneration:
		return iamdomain.DecodeGeneration(empty)
	case iamdomain.OpBarrier, iamdomain.OpTrimmed:
		return nil, nil
	}
	return nil, fmt.Errorf("no payload is stated for %q", op)
}
