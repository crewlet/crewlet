package assistantdomain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
)

// THE ASSISTANT DOMAIN IS CERTIFIED BY THE FRAMEWORK'S OWN SUITE, from its
// declaration through its envelope, determinism, idempotency, versioned fields,
// stamp, evictions and node gates, exactly as every other domain is.
func TestTheAssistantDomainIsACertifiedDomain(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return statelogtest.Candidate{
			Domain:  assistantdomain.Domain{},
			Applier: assistantdomain.NewApplier(),
			Record:  assistantdomain.MutationRecord{},
			Payload: recordPayload,
			// WHAT A RECORD DOES WHERE ONE BEFORE IT WAS LOST.
			Lost: lostRows(),
			// Migrate is nil: these tables ship in the replicated estate's
			// own migration (0048), so a fresh store already has them.
			Encode:     encodeSuiteRecord,
			Carrying:   carryingSuiteRecord,
			Kinds:      kindNames(),
			Rows:       assistantdomain.NewRows,
			Write:      suiteWrite,
			EncodeGate: encodeSuiteGate,
			// The read index's production barrier encoder, held to writing no row.
			EncodeBarrier: assistantdomain.EncodeBarrier,
			// The production encoder the engine hands the trim (ADR-0080).
			EncodeTrimmed: assistantdomain.EncodeTrimmed,
		}
	})
}

// THE ASSISTANT GATE READER KEEPS THE RULE EVERY READER SHARES: the deletion
// marker first, over the subjects the applier's own marker covers (a
// conversation's and its turns' and proposals'), the purge's own record exempt,
// then the writer's eviction window.
func TestTheAssistantGateReaderKeepsTheSharedRule(t *testing.T) {
	t.Parallel()
	statelogtest.RunGates(t, func(t *testing.T) statelogtest.GateCandidate {
		return statelogtest.GateCandidate{
			Candidate: statelogtest.Candidate{
				Domain:  assistantdomain.Domain{},
				Applier: assistantdomain.NewApplier(),
				Encode:  encodeSuiteRecord,
				Kinds:   kindNames(),
			},
			Reader:       func(db store.ReplicatedReader) statelog.Gates { return assistantdomain.NewGates(db) },
			Kind:         string(assistantdomain.KindConversation),
			SubjectKinds: kindNames(),
			Create: func(id, writer, opID string) ([]byte, error) {
				return rawRecord(assistantdomain.KindConversation, id, writer, opID,
					assistantdomain.OpConversationCreated,
					assistantdomain.ConversationCreated{Owner: suiteOwner})
			},
			Write: func(id, writer, opID string) ([]byte, error) {
				return rawRecord(assistantdomain.KindConversation, id, writer, opID,
					assistantdomain.OpConversationTitled,
					assistantdomain.ConversationTitled{TitleSealed: "renamed by " + opID})
			},
			Purge: func(id, writer, opID string) ([]byte, error) {
				return rawRecord(assistantdomain.KindConversation, id, writer, opID,
					assistantdomain.OpConversationPurged,
					assistantdomain.ConversationPurged{Reason: assistantdomain.PurgeCleared})
			},
			Evict: func(node, writer, opID string) ([]byte, error) {
				return rawRecord(assistantdomain.KindEviction, node, writer, opID,
					assistantdomain.OpEviction, evictionOf(node, false))
			},
			Readmit: func(node, writer, opID string) ([]byte, error) {
				return rawRecord(assistantdomain.KindEviction, node, writer, opID,
					assistantdomain.OpEviction, evictionOf(node, true))
			},
		}
	})
}

// kindNames is every kind the domain writes, from the enum.
func kindNames() []string {
	out := make([]string, 0, len(assistantdomain.ObjectKinds))
	for _, k := range assistantdomain.ObjectKinds {
		out = append(out, string(k))
	}
	return out
}

// suiteOwner is the owner every suite record is about. Ids are opaque to the
// applier, so the gate family asks the reader about the very ids it handed out.
const suiteOwner = "suite-owner"

// suiteStamped is the instant every suite record is stamped at.
var suiteStamped = time.Unix(1_700_000_000, 0).UTC()

// encodeSuiteRecord builds one valid record of each kind about id, stating
// needs. The first three kinds are a real sequence: a conversation's create,
// a message on a turn of it, and a proposal made in it.
func encodeSuiteRecord(kind, id, opID string, needs []string) ([]byte, error) {
	subject, op, payload := suitePayload(assistantdomain.ObjectKind(kind), id)
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return assistantdomain.Encode(assistantdomain.MutationRecord{
		RecordEnvelope: assistantdomain.RecordEnvelope{
			Needs: needs, OpID: opID, Subject: subject, Op: op,
			CreatedAt: suiteStamped, Gen: 1, Writer: "suite-node",
			Scope: suiteScope(subject),
		},
		Mutation: body, Actor: "suite", ActorKind: iam.ActorHuman, OperatorID: "suite",
	})
}

// suiteScope is a suite record's scope: the subject alone, or the domain for an
// erasure.
func suiteScope(subject assistantdomain.Subject) assistantdomain.ScopeSet {
	if subject.Kind == assistantdomain.KindOwner {
		return assistantdomain.ScopeSet{Terms: []assistantdomain.ScopeTerm{
			{Kind: assistantdomain.TermDomain}}}
	}
	return assistantdomain.ScopeSet{Subject: true}
}

// suitePayload is one valid (subject, op, payload) per kind about id.
func suitePayload(kind assistantdomain.ObjectKind, id string) (
	assistantdomain.Subject, assistantdomain.OpKind, any) {

	derived := func(what string) string {
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte(what+"/"+id)).String()
	}
	switch kind {
	case assistantdomain.KindConversation:
		return assistantdomain.Subject{Kind: kind, ID: id}, assistantdomain.OpConversationCreated,
			assistantdomain.ConversationCreated{Owner: suiteOwner, TitleSealed: "sealed-title"}
	case assistantdomain.KindTurn:
		return assistantdomain.Subject{Kind: kind, ID: id + "." + derived("turn")},
			assistantdomain.OpMessageRecorded, assistantdomain.MessageRecorded{
				Message: derived("message"), Role: wire.RoleUser, TextSealed: "sealed-text",
			}
	case assistantdomain.KindProposal:
		return assistantdomain.Subject{Kind: kind, ID: id + "." + derived("proposal")},
			assistantdomain.OpProposalCreated, assistantdomain.ProposalCreated{
				Turn: derived("turn"), Owner: suiteOwner, Tool: "create_task",
				Scope: wire.ScopeServer, Method: "POST", Path: "/operator/act/create_task",
				RequestDigest: hex64("a"), Digest: "sha256:" + hex64("d"),
				OpKey: "suite-key", CardSealed: "sealed-card", ExpiresAt: fleettime.StoredLapse(suiteStamped),
			}
	case assistantdomain.KindOwner:
		return assistantdomain.Subject{Kind: kind, ID: id}, assistantdomain.OpOwnerErased,
			assistantdomain.OwnerErased{Owner: id}
	case assistantdomain.KindEviction:
		return assistantdomain.EvictionSubject(id), assistantdomain.OpEviction, evictionOf(id, false)
	case assistantdomain.KindGeneration:
		return assistantdomain.GenerationSubject(2), assistantdomain.OpGeneration,
			assistantdomain.Generation{Generation: 2, By: "suite", StreamAt: suiteStamped}
	}
	return assistantdomain.Subject{Kind: kind, ID: id}, assistantdomain.OpConversationTitled,
		assistantdomain.ConversationTitled{}
}

// evictionOf is node's eviction, or its readmission.
func evictionOf(node string, readmit bool) assistantdomain.Eviction {
	return assistantdomain.Eviction{
		NodeID: node, EvictedBy: "suite",
		EvictedAt: suiteStamped, Readmitted: readmit,
	}
}

// rawRecord is one record the gate family applies, written by writer.
func rawRecord(kind assistantdomain.ObjectKind, id, writer, opID string,
	op assistantdomain.OpKind, payload any) ([]byte, error) {

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return assistantdomain.Encode(assistantdomain.MutationRecord{
		RecordEnvelope: assistantdomain.RecordEnvelope{
			OpID: opID, Subject: assistantdomain.Subject{Kind: kind, ID: id}, Op: op,
			CreatedAt: suiteStamped, Gen: 1, Writer: writer,
			Scope: assistantdomain.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "suite", ActorKind: iam.ActorHuman,
	})
}

// encodeSuiteGate is the eviction record a peer publishes onto this log.
func encodeSuiteGate(node string, readmit bool) ([]byte, error) {
	opID := "suite-evict-" + node
	if readmit {
		opID = "suite-readmit-" + node
	}
	return rawRecord(assistantdomain.KindEviction, node, "suite-peer", opID,
		assistantdomain.OpEviction, evictionOf(node, readmit))
}

// suiteWrite is one write through the production writer, where the
// framework's stamp is kept or lost.
func suiteWrite(ctx context.Context, pub *statelog.Publisher, db store.ReplicatedReader) error {
	sealer, err := assistantdomain.NewSealer(staticCipher())
	if err != nil {
		return err
	}
	w, err := assistantdomain.NewWriter(assistantdomain.WriterDeps{
		Publisher: pub, DB: db, Sealer: sealer,
	})
	if err != nil {
		return err
	}
	_, err = w.CreateConversation(ctx, assistantdomain.Call{
		Owner: uuid.New(), By: iam.Actor{Name: "suite", Kind: iam.ActorHuman},
		OpID: statelog.NewOpID(time.Now(), "suite"),
	}, uuid.New(), "Suite")
	return err
}

// carryingSuiteRecord is a record carrying exactly one versioned field, what it
// needs left for the encoder to state.
func carryingSuiteRecord(field statelog.VersionedField) ([]byte, error) {
	switch field.Name {
	case "RecordEnvelope.Op conversation_summarized":
		return rawRecord(assistantdomain.KindConversation, "carrying", "suite", "carrying",
			assistantdomain.OpConversationSummarized,
			assistantdomain.ConversationSummarized{SummarySealed: "sealed-summary", Through: 12})
	case "RecordEnvelope.Op conversation_planned":
		return rawRecord(assistantdomain.KindConversation, "carrying", "suite", "carrying",
			assistantdomain.OpConversationPlanned,
			assistantdomain.ConversationPlanned{PlansSealed: "sealed-plans"})
	case "ProposalCreated.Scope browser":
		return rawRecord(assistantdomain.KindProposal, "carrying.proposal", "suite", "carrying",
			assistantdomain.OpProposalCreated, assistantdomain.ProposalCreated{
				Turn: "turn", Owner: "suite", Tool: "browser_read", Scope: wire.ScopeBrowser,
				Method: "BROWSER", Path: "/browser-actions/browser.read", RequestDigest: hex64("a"),
				Digest: "sha256:" + hex64("d"), OpKey: "suite-key", CardSealed: "sealed-card",
				SourceRevision: "scope-1", ExpiresAt: fleettime.StoredLapse(suiteStamped),
			})
	case "TurnOpened.Browser":
		return rawRecord(assistantdomain.KindConversation, "carrying", "suite", "carrying",
			assistantdomain.OpTurnOpened, assistantdomain.TurnOpened{
				Turn: "turn", Owner: "suite", Seq: 1,
				Browser: &wire.TurnBrowser{PlanID: uuid.New(), Step: "make-key"},
			})
	case "MessageRecorded.Outside":
		return rawRecord(assistantdomain.KindTurn, "carrying", "suite", "carrying",
			assistantdomain.OpMessageRecorded, assistantdomain.MessageRecorded{
				Message: uuid.New().String(), Role: wire.RoleAssistant, TextSealed: "sealed-text",
				Outside: "api_answer",
			})
	case "TurnOpened.Asked":
		return rawRecord(assistantdomain.KindConversation, "carrying", "suite", "carrying",
			assistantdomain.OpTurnOpened, assistantdomain.TurnOpened{
				Turn: "turn", Owner: "suite", Seq: 1,
				Asked: &wire.TurnAsked{PlanID: uuid.New(), Step: "invite", Act: wire.PlanActMissing},
			})
	case "TurnOpened.Incarnation":
		return rawRecord(assistantdomain.KindConversation, "carrying", "suite", "carrying",
			assistantdomain.OpTurnOpened, assistantdomain.TurnOpened{
				Turn: "turn", Owner: "suite", Seq: 1, Node: "node-a", Incarnation: "node-a:boot-1",
			})
	case "TurnResumed.Incarnation":
		return rawRecord(assistantdomain.KindTurn, "carrying", "suite", "carrying",
			assistantdomain.OpTurnResumed, assistantdomain.TurnResumed{
				Node: "node-a", Incarnation: "node-a:boot-1",
			})
	}
	return nil, fmt.Errorf("no suite record carries %s: add one here with its row", field.Name)
}

// recordPayload is the zero value of what a record of (kind, op) carries, off the
// domain's own decoder.
func recordPayload(kind, op string) (any, error) {
	return assistantdomain.DecodeMutation(assistantdomain.MutationRecord{
		RecordEnvelope: assistantdomain.RecordEnvelope{
			Subject: assistantdomain.Subject{Kind: assistantdomain.ObjectKind(kind)}, Op: assistantdomain.OpKind(op),
		},
		Mutation: []byte(`{}`),
	})
}
