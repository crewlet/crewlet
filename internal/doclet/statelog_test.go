package doclet_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
)

// THE PAGES DOMAIN IS CERTIFIED BY THE FRAMEWORK'S OWN SUITE.
//
// What the tracker's alone could not exercise is the case a single strict
// domain makes invisible: with one strict domain and one compacted, a
// checkpoint, a readiness input and an identity claim are each one value, and
// "per domain" and "per node" are indistinguishable. Two strict domains on one
// node is what tells them apart.
func TestThePagesDomainIsACertifiedDomain(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return statelogtest.Candidate{
			Domain: doclet.Domain{},
			// A NIL SKILL DETECTOR, which is the case the Divergent
			// class exists for: this build has no parser wired, so it
			// writes skill = 0 where a build with one writes 1, and
			// the identity claim must still hold. A suite run with a
			// detector would prove the easy half.
			Applier: doclet.NewApplier(nil, nil),
			Record:  doclet.MutationRecord{},
			Payload: recordPayload,
			// Migrate is nil: these tables ship in the replicated
			// estate's own migration, so a fresh store already has
			// them. A domain that created its tables from test code
			// would be a schema the suite proved and the migration
			// did not.
			Encode: encodeSuiteRecord,
			// EVERY VERSIONED FIELD of the domain's table, carried by a record
			// built through the production encoder ([carryingSuiteRecord]).
			Carrying: carryingSuiteRecord,
			Kinds:    suiteKinds(),
			Rows:     doclet.NewRows,
			Write:    suiteWrite,
			// THE PRODUCTION ENCODER the engine hands the trim.
			EncodeTrimmed: doclet.EncodeTrimmed,
			// WHAT A RECORD DOES WHERE ONE BEFORE IT WAS LOST.
			Lost:    lostRows(),
			History: lostHistory,
			// AND OF ITS READ INDEX'S BARRIER, which the engine registers
			// for this log: certified to write no row.
			EncodeBarrier: doclet.EncodeBarrier,
			// THE GATE RECORD, which this domain had an applier, a fence
			// and a table for and no writer — so the trim never learned an
			// evicted node had left this log.
			EncodeGate: encodeSuiteGate,
		}
	})
}

// encodeSuiteGate is the eviction record a peer's store publishes onto this
// log — or, with readmit, the inverse commit that takes the node back.
func encodeSuiteGate(node string, readmit bool) ([]byte, error) {
	op, payload, scope := suitePayload(doclet.KindEviction, node)
	eviction := payload.(doclet.Eviction)
	eviction.Readmitted = readmit
	body, err := marshal(eviction)
	if err != nil {
		return nil, err
	}
	opID := "suite-evict-" + node
	if readmit {
		opID = "suite-readmit-" + node
	}
	return doclet.Encode(doclet.MutationRecord{
		RecordEnvelope: doclet.RecordEnvelope{
			OpID:    opID,
			Subject: doclet.EvictionSubject(node), Op: op, Scope: scope,
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1,
			Writer: "suite-peer",
		},
		Mutation: body, Actor: "suite", ActorKind: doclet.AuthorOperator,
	})
}

// suiteWrite is one write through Doclet's own [doclet.Store],
// the builder every write path in the domain shares, which is where the
// framework's stamp is kept or lost.
func suiteWrite(ctx context.Context, pub *statelog.Publisher, db store.ReplicatedReader) error {
	s, err := doclet.NewStore(doclet.Options{Publisher: pub, DB: db})
	if err != nil {
		return err
	}
	_, _, err = s.EnsureContainer(ctx, activation(0), suiteContainer, "The suite's space", "")
	return err
}

// suiteKinds is every kind, derived from the enum rather than typed again.
func suiteKinds() []string {
	out := make([]string, 0, len(doclet.ObjectKinds))
	for _, k := range doclet.ObjectKinds {
		out = append(out, string(k))
	}
	return out
}

// encodeSuiteRecord builds one valid record of each kind, stating it needs the
// fields named beside those it carries.
//
// ONE THIS BUILD DOES NOT READ STILL ENCODES, because that is exactly what a
// newer peer publishes and what this build has to retain.
func encodeSuiteRecord(kind, id, opID string, needs []string) ([]byte, error) {
	// A TITLE'S ID IS COMPOSED — "<CONTAINER>.<normalised title>" — so the
	// plain token the suite hands out is placed into the title position
	// rather than used raw. The suite never asserts the id round-trips; it
	// asserts the domain can encode, envelope and apply what it built.
	subject := doclet.Subject{Kind: doclet.ObjectKind(kind), ID: id}
	if doclet.ObjectKind(kind) == doclet.KindTitle {
		subject = doclet.TitleSubject(suiteContainer, "Page "+id)
	}
	rec := doclet.MutationRecord{
		RecordEnvelope: doclet.RecordEnvelope{
			Needs:     needs,
			OpID:      opID,
			Subject:   subject,
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
			Gen:       1,
			Writer:    "suite-node",
		},
		Actor:     "suite",
		ActorKind: doclet.AuthorOperator,
	}
	op, payload, scope := suitePayload(doclet.ObjectKind(kind), id)
	rec.Op = op
	rec.Scope = scope
	if payload != nil {
		body, err := marshal(payload)
		if err != nil {
			return nil, err
		}
		rec.Mutation = body
	}
	return doclet.Encode(rec)
}

// carryingSuiteRecord is a record carrying one versioned field, through the
// production encoder, which names it.
func carryingSuiteRecord(field statelog.VersionedField) ([]byte, error) {
	op, payload, scope := suitePayload(doclet.KindContainer, "carrying")
	body, err := marshal(payload)
	if err != nil {
		return nil, err
	}
	rec := doclet.MutationRecord{
		RecordEnvelope: doclet.RecordEnvelope{
			OpID: "suite-carrying", Op: op, Scope: scope,
			Subject:   doclet.Subject{Kind: doclet.KindContainer, ID: "carrying"},
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1, Writer: "suite-node",
		},
		Mutation: body, Actor: "suite", ActorKind: doclet.AuthorOperator,
	}
	switch field.Name {
	case "MutationRecord.ActorApps":
		// A CREDENTIAL'S WRITE, whose apps ride beside its login.
		rec.Actor, rec.ActorKind, rec.OperatorID = "token:ci", doclet.AuthorOperator, "token:ci"
		rec.ActorApps = []iam.Grant{iam.GrantDoclet}
	case "MutationRecord.WorkingFor", "WorkingFor.Grants", "WorkingFor.WordsOf":
		// AN AGENT'S WRITE MADE IN A TURN A PERSON WOKE: whom it was
		// written for rides beside the agent, pinned to the grants that
		// turn held for them.
		rec.Actor, rec.ActorKind = "dev", doclet.AuthorAgent
		rec.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
		if field.Name == "WorkingFor.Grants" {
			none := []iam.Grant{} // AN EMPTY PIN, which must still be carried
			rec.WorkingFor.Grants = &none
		}
		if field.Name == "WorkingFor.WordsOf" {
			rec.WorkingFor.WordsOf = "email:7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77"
		}
	case "Notify.Asks":
		// AN AGENT'S COMMENT STATING IT ASKS NOTHING, which every build must
		// carry: the statement is what makes it wake no agent.
		asks := false
		rec.Actor, rec.ActorKind = "ana", doclet.AuthorAgent
		rec.Notify = &doclet.Notify{Kind: doclet.ChangeComment, PageID: "p-1", Asks: &asks}
	case "Notify.TitleFromOutside":
		// A CHANGE OF A PAGE WHOSE TITLE CAME WITH AN OUTSIDER'S WORDS.
		rec.Notify = &doclet.Notify{Kind: doclet.ChangeSaved, PageID: "p-1", TitleFromOutside: true}
	case "Page.TitleFromOutside":
		// A TITLE THAT AN AGENT WRITES AT SUCH WORK, which the page keeps.
		op, payload, scope := suitePayload(doclet.KindTitle, "carrying")
		created := payload.(doclet.CreatePayload)
		created.TitleFromOutside = true
		body, err := json.Marshal(created)
		if err != nil {
			return nil, err
		}
		rec.Op, rec.Scope, rec.Mutation = op, scope, body
		rec.Subject = doclet.TitleSubject(created.Container, created.Title)
	case "Notify.Awaiting":
		// A REPLY NAMING THE AGENT THAT ASKED IN ITS THREAD.
		rec.Notify = &doclet.Notify{Kind: doclet.ChangeComment, PageID: "p-1",
			Awaiting: []string{"ana"}}
	case "CommentPatch.Closes":
		// A COMMENT ANSWERING AN OPEN ASK, which the applier marks answered.
		body, err := json.Marshal(doclet.PagePatch{V: doclet.DocumentVersion,
			Comment: &doclet.CommentPatch{ID: "c-2", Closes: []string{"c-1"}}})
		if err != nil {
			return nil, err
		}
		rec.Mutation = body
	case "CommentPatch.Asks":
		// A COMMENT KEEPING ITS AUTHOR'S STATEMENT, for its edits and replies.
		asks := true
		body, err := json.Marshal(doclet.PagePatch{V: doclet.DocumentVersion,
			Comment: &doclet.CommentPatch{ID: "c-1", Asks: &asks}})
		if err != nil {
			return nil, err
		}
		rec.Mutation = body
	default:
		return nil, fmt.Errorf("no suite record carries %s: add one here with its row", field.Name)
	}
	return doclet.Encode(rec)
}

// suitePayload is one valid (op, payload, scope) per kind.
//
// # Why the container, the title and the page are the first three kinds
//
// The suite publishes the FIRST THREE kinds a candidate declares, twice each,
// in order. So the declaration order decides what gets certified — and this
// domain's three are chosen to be a real sequence rather than three unrelated
// records: a container, a create on a title whose payload names the page, and
// then a patch on that page. A page patch on a page no create wrote is a
// malformed record under a strict replay, so any other order would certify a
// failure.
func suitePayload(kind doclet.ObjectKind, id string) (doclet.OpKind, any, doclet.ScopeSet) {
	switch kind {
	case doclet.KindContainer:
		return doclet.OpPatch, doclet.ContainerPayload{
			V: doclet.DocumentVersion, Key: id, Name: "The " + id + " space",
		}, doclet.ScopeSet{Subject: true}
	case doclet.KindTitle:
		return doclet.OpCreate, doclet.CreatePayload{
			V: doclet.DocumentVersion, PageID: id, Container: suiteContainer,
			Title: "Page " + id, Body: "# " + id + "\n\nbody\n",
			Status: doclet.StatusPublished, Author: "suite",
		}, doclet.ScopeSet{Subject: true, Container: suiteContainer}
	case doclet.KindPage:
		body := "# " + id + "\n\nedited\n"
		return doclet.OpPatch, doclet.PagePatch{
			V: doclet.DocumentVersion, Body: &body,
			Labels: []string{"runbook", "suite"},
		}, doclet.ScopeSet{Subject: true, Container: suiteContainer}
	case doclet.KindEviction:
		return doclet.OpEviction, doclet.Eviction{
			NodeID: id, EvictedBy: "suite",
			EvictedAt: time.Unix(1_700_000_000, 0).UTC(),
		}, doclet.ScopeSet{Subject: true}
	case doclet.KindGeneration:
		return doclet.OpGeneration, doclet.Generation{
			Generation: 2, By: "suite",
			StreamCreatedAt: time.Unix(1_700_000_000, 0).UTC(),
		}, doclet.ScopeSet{Subject: true}
	case doclet.KindBarrier:
		return doclet.OpBarrier, nil, doclet.ScopeSet{Subject: true}
	case doclet.KindTrimmed:
		return doclet.OpTrimmed, nil, doclet.ScopeSet{Subject: true}
	}
	return doclet.OpPatch, nil, doclet.ScopeSet{Subject: true}
}

// suiteContainer is the space every suite page lives in.
const suiteContainer = "SUITE"

// marshal is json.Marshal, named so the encode path reads as one step.
func marshal(v any) ([]byte, error) { return json.Marshal(v) }

// THE KNOWLEDGE BASE'S GATE READER KEEPS THE RULE EVERY READER SHARES,
// certified by the same family as the tracker's.
//
// This reader answered the eviction before the deletion until it took the
// tracker's shape, and nothing noticed, because each reader was tested — where
// it was tested at all — against its own idea of the rule.
func TestThePagesGateReaderKeepsTheSharedRule(t *testing.T) {
	t.Parallel()
	statelogtest.RunGates(t, func(t *testing.T) statelogtest.GateCandidate {
		return statelogtest.GateCandidate{
			Candidate: statelogtest.Candidate{
				Domain:  doclet.Domain{},
				Applier: doclet.NewApplier(nil, nil),
				Encode:  encodeSuiteRecord,
				Kinds:   suiteKinds(),
			},
			Reader:       func(db store.ReplicatedReader) statelog.Gates { return doclet.NewGates(db) },
			Kind:         string(doclet.KindPage),
			SubjectKinds: kindNames(doclet.ObjectKinds),
			Create: func(id, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(doclet.TitleSubject(suiteContainer, "Page "+id),
					doclet.OpCreate, writer, opID, doclet.CreatePayload{
						V: doclet.DocumentVersion, PageID: id, Container: suiteContainer,
						Title: "Page " + id, Body: "# " + id + "\n",
						Status: doclet.StatusPublished, Author: "suite",
					})
			},
			Write: func(id, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(doclet.PageSubject(id), doclet.OpPatch, writer, opID,
					doclet.PagePatch{V: doclet.DocumentVersion, Labels: []string{opID}})
			},
			Purge: func(id, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(doclet.PageSubject(id), doclet.OpPurge, writer, opID,
					doclet.StatusPayload{V: doclet.DocumentVersion, Reason: "the gate suite"})
			},
			Evict: func(node, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(doclet.EvictionSubject(node), doclet.OpEviction,
					writer, opID, gateSuiteEviction(node, false))
			},
			Readmit: func(node, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(doclet.EvictionSubject(node), doclet.OpEviction,
					writer, opID, gateSuiteEviction(node, true))
			},
		}
	})
}

// kindNames is every kind the knowledge base writes, as the strings its
// envelope carries — the build's own list rather than one kept beside it, so a
// kind added to the domain is a kind the gate family asks about.
func kindNames(kinds []doclet.ObjectKind) []string {
	out := make([]string, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, string(k))
	}
	return out
}

// gateSuiteRecord is one record the gate family applies, written by writer.
func gateSuiteRecord(subject doclet.Subject, op doclet.OpKind, writer, opID string,
	payload any) ([]byte, error) {

	body, err := marshal(payload)
	if err != nil {
		return nil, err
	}
	scope := doclet.ScopeSet{Subject: true, Container: suiteContainer}
	if subject.Kind == doclet.KindEviction {
		scope = doclet.ScopeSet{Subject: true}
	}
	return doclet.Encode(doclet.MutationRecord{
		RecordEnvelope: doclet.RecordEnvelope{
			OpID: opID, Subject: subject, Op: op,
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1, Writer: writer,
			Scope: scope,
		},
		Mutation: body, Actor: "suite", ActorKind: doclet.AuthorOperator,
	})
}

// gateSuiteEviction is an eviction of node, or its readmission.
func gateSuiteEviction(node string, readmitted bool) doclet.Eviction {
	return doclet.Eviction{
		NodeID: node, EvictedBy: "suite",
		EvictedAt: time.Unix(1_700_000_000, 0).UTC(), Readmitted: readmitted,
	}
}

// recordPayload is the zero value of what a record of (kind, op) carries, off the
// domain's own decoder.
func recordPayload(kind, op string) (any, error) {
	return doclet.DecodeMutation(doclet.MutationRecord{
		RecordEnvelope: doclet.RecordEnvelope{
			Subject: doclet.Subject{Kind: doclet.ObjectKind(kind)}, Op: doclet.OpKind(op),
		},
		Mutation: []byte(`{}`),
	})
}
