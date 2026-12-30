package chatlet_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
)

// THE CHAT DOMAIN IS CERTIFIED BY THE FRAMEWORK'S OWN SUITE.
//
// What it exercises that a tracker's or a wiki's cannot is a log carrying TWO
// ARBITRATION DISCIPLINES: the first two records the suite publishes contend
// on their own subjects, and the third is sequenced, on a subject that
// arbitrates nothing and whose apply mints a number from log order. A domain
// that declared those the same way would pass every case a single-discipline
// domain has, and diverge the first time two people talked at once.
func TestTheChatDomainIsACertifiedDomain(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return statelogtest.Candidate{
			Domain: chatlet.Domain{},
			// A NIL OBSERVER, which is the live seam absent. The
			// socket sink belongs to the API layer, and a suite that
			// supplied one would be certifying that rather than the
			// applier — the contract is that nil is a no-op, and this
			// is the run that holds it to that.
			Applier: chatlet.NewApplier("suite-node", nil),
			Record:  chatlet.MutationRecord{},
			Payload: recordPayload,
			// Migrate is nil: these tables ship in the replicated
			// estate's own migration
			// (`replicated/0055_the_chat_domain_lands.sql`), so a fresh
			// store already has them. A domain that created its tables
			// from test code would be a schema the suite proved and the
			// migration did not.
			Encode: encodeSuiteRecord,
			// EVERY VERSIONED FIELD of the domain's table, carried by a record
			// built through the production encoder ([carryingSuiteRecord]).
			Carrying: carryingSuiteRecord,
			Kinds:    suiteKinds(),
			Rows:     chatlet.NewRows,
			Write:    suiteWrite,
			// THE GATE RECORD, which this domain had an applier, a fence
			// and a table for and no writer — so the trim never learned an
			// evicted node had left this log.
			EncodeGate: encodeSuiteGate,
			// THE PRODUCTION ENCODER of the read index's barrier, which the
			// suite holds to writing no row.
			EncodeBarrier: chatlet.EncodeBarrier,
			// THE PRODUCTION ENCODER the engine hands the trim (ADR-0080).
			EncodeTrimmed: chatlet.EncodeTrimmed,
			// WHAT A RECORD DOES WHERE ONE BEFORE IT WAS LOST.
			Lost:    lostRows(),
			History: lostHistory,
		}
	})
}

// carryingSuiteRecord is an agent's post carrying one versioned field, through
// the production encoder, which names it.
func carryingSuiteRecord(field statelog.VersionedField) ([]byte, error) {
	post := chatlet.MessagePost{
		V: chatlet.DocumentVersion, MessageID: "message-carrying",
		Body: "the suite carries a field", Author: "suite-agent",
		AuthorKind: chatlet.AuthorAgent,
	}
	n := &chatlet.Notify{
		MessageID: post.MessageID, ChannelID: "carrying",
		ChannelKind: chatlet.KindPublic, Author: post.Author,
		AuthorKind: post.AuthorKind,
	}
	var carrier *types.WorkingFor
	switch field.Name {
	case "MessagePost.Asks":
		post.Asks = true
		n = nil
	case "Notify.Asks":
		n.Asks = true
	case "Notify.Held":
		n.Held = []chatlet.Recipient{{Handle: "colleague", Reason: chatlet.ReasonFollowAll}}
	case "Notify.Asked":
		n.Asked = []string{"colleague"}
	case "Notify.Answering":
		n.Answering = []string{"message-asked"}
	case "MutationRecord.WorkingFor", "WorkingFor.Grants", "WorkingFor.WordsOf":
		// THE AGENT'S POST WAKES THE ROOM, made in a turn a person woke:
		// whom it was written for rides beside the agent, pinned to the
		// grants that turn held for them.
		carrier = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
		if field.Name == "WorkingFor.Grants" {
			none := []iam.Grant{} // AN EMPTY PIN, which must still be carried
			carrier.Grants = &none
		}
		if field.Name == "WorkingFor.WordsOf" {
			carrier.WordsOf = "email:7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77"
		}
	case "RecordEnvelope.Op take", "ReceiptTake.As handed_back", "ReceiptTake.As stopped":
		// THE ENGINE'S TAKE OF THE MESSAGE, on a seat's receipt for it: joined,
		// or handed back or stopped, which replace a join.
		as := chatlet.TakenJoined
		switch field.Name {
		case "ReceiptTake.As handed_back":
			as = chatlet.TakenHandedBack
		case "ReceiptTake.As stopped":
			as = chatlet.TakenStopped
		}
		take, err := json.Marshal(chatlet.ReceiptTake{V: chatlet.DocumentVersion, MessageID: post.MessageID,
			Handle: "colleague", As: as})
		if err != nil {
			return nil, err
		}
		return chatlet.Encode(chatlet.MutationRecord{
			RecordEnvelope: chatlet.RecordEnvelope{
				OpID: "suite-carrying", Op: chatlet.OpTake,
				Subject:   chatlet.MessageSubject("carrying"),
				Scope:     chatlet.ScopeSet{Subject: true},
				CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1, Writer: "suite-node",
			},
			Mutation: take, Actor: "sessions", ActorKind: chatlet.AuthorSystem,
		})
	default:
		return nil, fmt.Errorf("no suite record carries %s: add one here with its row", field.Name)
	}
	body, err := json.Marshal(post)
	if err != nil {
		return nil, err
	}
	return chatlet.Encode(chatlet.MutationRecord{
		RecordEnvelope: chatlet.RecordEnvelope{
			OpID: "suite-carrying", Op: chatlet.OpPost,
			Subject:   chatlet.MessageSubject("carrying"),
			Scope:     chatlet.ScopeSet{Subject: true},
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1, Writer: "suite-node",
		},
		Mutation: body, Actor: post.Author, ActorKind: post.AuthorKind, WorkingFor: carrier, Notify: n,
	})
}

// suiteWrite is one write through chat's own [chatlet.Store] — the builder every
// gesture in the domain shares, which is where the framework's stamp is kept
// or lost.
func suiteWrite(ctx context.Context, pub *statelog.Publisher, db store.ReplicatedReader) error {
	s, err := chatlet.NewStore(chatlet.Options{Publisher: pub, DB: db, Roster: suiteRoster{}})
	if err != nil {
		return err
	}
	_, err = s.CreateChannel(ctx, chatlet.Actor{Handle: "suite", Kind: chatlet.AuthorHuman},
		chatlet.NewChannel{Name: "suite-room", Kind: chatlet.KindPublic})
	return err
}

// suiteRoster is a company of one person, which is all a room's create asks
// about.
type suiteRoster struct{}

func (suiteRoster) Seat(handle string) (exists, human bool) { return handle == "suite", true }
func (suiteRoster) Lead(string, string) string              { return "" }
func (suiteRoster) Senior([]string) string                  { return "" }
func (suiteRoster) Seats() []string                         { return []string{"suite"} }

// encodeSuiteGate is the eviction record a peer's store publishes onto this
// log — or, with readmit, the inverse commit that takes the node back.
func encodeSuiteGate(node string, readmit bool) ([]byte, error) {
	op, payload, scope := suitePayload(chatlet.KindEviction, node)
	eviction := payload.(chatlet.Eviction)
	eviction.Readmitted = readmit
	body, err := json.Marshal(eviction)
	if err != nil {
		return nil, err
	}
	opID := "suite-evict-" + node
	if readmit {
		opID = "suite-readmit-" + node
	}
	return chatlet.Encode(chatlet.MutationRecord{
		RecordEnvelope: chatlet.RecordEnvelope{
			OpID: opID, Subject: chatlet.EvictionSubject(node), Op: op, Scope: scope,
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1,
			Writer: "suite-peer",
		},
		Mutation: body, Actor: "suite", ActorKind: chatlet.AuthorHuman,
	})
}

// suiteKinds is every kind, derived from the enum rather than typed again.
func suiteKinds() []string {
	out := make([]string, 0, len(chatlet.ObjectKinds))
	for _, k := range chatlet.ObjectKinds {
		out = append(out, string(k))
	}
	return out
}

// encodeSuiteRecord builds one valid record of each kind, stating it needs the
// fields named beside those it carries.
//
// ONE THIS BUILD DOES NOT READ STILL ENCODES, because that is exactly what a
// newer peer publishes and what this build has to retain.
//
// EVERY ID IT DERIVES IS A PURE FUNCTION OF THE SUITE'S OWN, and that is not
// tidiness: the suite runs the same records into two fresh estates and
// compares what they hold, then runs them twice into one. A minted uuid
// anywhere here would write a second message on the second pass and report the
// applier as non-idempotent, which is the applier's contract failing for the
// test's reason.
func encodeSuiteRecord(kind, id, opID string, needs []string) ([]byte, error) {
	// A NAME CLAIM'S ID IS A COMPUTED TOKEN — the first sixteen bytes of
	// SHA-256 over the normalised name — so the plain token the suite
	// hands out is turned into a NAME and the subject is derived from
	// that. The applier recomputes the token from the payload and refuses
	// a record that arbitrated on one address while claiming another, so
	// using the suite's id raw would certify a record no node applies. The
	// suite never asserts the id round-trips; it asserts the domain can
	// encode, envelope and apply what it built.
	subject := chatlet.Subject{Kind: chatlet.ObjectKind(kind), ID: id}
	if chatlet.ObjectKind(kind) == chatlet.KindChannelName {
		name := suiteChannelName(id)
		if !chatlet.ValidName(name) {
			return nil, fmt.Errorf("the suite's object id %q became channel "+
				"name %q, which is not an address this build writes — a name "+
				"is lower-case alphanumerics and hyphens, at most %d bytes",
				id, name, chatlet.MaxChannelName)
		}
		subject = chatlet.ChannelNameSubject(name)
	}
	rec := chatlet.MutationRecord{
		RecordEnvelope: chatlet.RecordEnvelope{
			Needs:     needs,
			OpID:      opID,
			Subject:   subject,
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
			Gen:       1,
			Writer:    "suite-node",
		},
		Actor:     "suite",
		ActorKind: chatlet.AuthorHuman,
		// NO ROUTING SNAPSHOT. A wake is the write path's business and
		// nil is what "wakes nobody" means here — the same shape a
		// system line carries, and the one that keeps this suite about
		// the log.
	}
	op, payload, scope := suitePayload(chatlet.ObjectKind(kind), id)
	if post, ok := payload.(chatlet.MessagePost); ok && id == "suite-b" {
		// AN AGENT'S POST MADE FOR SOMEBODY, on half the messages, so the apply
		// cases hold the document's field it fills to one value on every
		// node and through a redelivery (ADR-0109).
		post.Author, post.AuthorKind = "dev", chatlet.AuthorAgent
		payload = post
		rec.Actor, rec.ActorKind = "dev", chatlet.AuthorAgent
		held := []iam.Grant{iam.GrantChatlet}
		rec.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &held}
	}
	rec.Op = op
	rec.Scope = scope
	if payload != nil {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("encode the %s payload for %q: %w", op, id, err)
		}
		rec.Mutation = body
	}
	return chatlet.Encode(rec)
}

// suitePayload is one valid (op, payload, scope) per kind.
//
// The suite publishes the FIRST THREE kinds a candidate declares, twice each,
// in order, so [chatlet.ObjectKinds]'s declaration order decides what is
// certified: a create on an ADDRESS naming the room it makes, a patch on that
// room, a message posted into it. A message in a room no create wrote is
// malformed under a strict replay.
//
// THE CREATE'S SCOPE HAS TWO TERMS: the record arbitrates on the name and
// writes the room too, so the sentinel would understate its blast radius and a
// node deferring it would let a later write to that room step over it.
func suitePayload(kind chatlet.ObjectKind, id string) (chatlet.OpKind, any, chatlet.ScopeSet) {
	switch kind {
	case chatlet.KindChannelName:
		name := suiteChannelName(id)
		create := chatlet.ChannelCreate{
			V: chatlet.DocumentVersion, ChannelID: id, Kind: chatlet.KindPublic,
			Name: name, Topic: "the suite's room",
			Members:       []chatlet.Member{{Handle: "suite", FollowAll: true}},
			CreatedBy:     "suite",
			CreatedByKind: chatlet.AuthorHuman,
		}
		return chatlet.OpCreate, create, chatlet.ScopeSet{Terms: []chatlet.ScopeTerm{
			{Kind: chatlet.TermName, ID: chatlet.ChannelToken(name)},
			{Kind: chatlet.TermChannel, ID: id},
		}}
	case chatlet.KindChannel:
		topic := "the suite's room, renamed in topic only"
		return chatlet.OpPatch, chatlet.ChannelPatch{
			V: chatlet.DocumentVersion, Topic: &topic,
		}, chatlet.ScopeSet{Subject: true}
	case chatlet.KindMessage:
		return chatlet.OpPost, chatlet.MessagePost{
			V: chatlet.DocumentVersion, MessageID: "message-" + id,
			Body: "the suite says something in " + id,
			// NO MENTIONS AND NO COLLECTIVE FLAG: both are routing,
			// and the record this suite publishes wakes nobody.
			Author: "suite", AuthorKind: chatlet.AuthorHuman,
		}, chatlet.ScopeSet{Subject: true}
	case chatlet.KindEviction:
		return chatlet.OpEviction, chatlet.Eviction{
			NodeID: id, EvictedBy: "suite",
			EvictedAt: time.Unix(1_700_000_000, 0).UTC(),
		}, chatlet.ScopeSet{Subject: true}
	case chatlet.KindGeneration:
		return chatlet.OpGeneration, chatlet.Generation{
			Generation: 2, By: "suite",
			StreamCreatedAt: time.Unix(1_700_000_000, 0).UTC(),
		}, chatlet.ScopeSet{Subject: true}
	case chatlet.KindBarrier:
		return chatlet.OpBarrier, nil, chatlet.ScopeSet{Subject: true}
	case chatlet.KindTrimmed:
		return chatlet.OpTrimmed, nil, chatlet.ScopeSet{Subject: true}
	}
	return chatlet.OpPost, nil, chatlet.ScopeSet{Subject: true}
}

// suiteChannelName is the address the suite's opaque object id stands for.
//
// THE SUITE HANDS OUT A TOKEN AND THIS DOMAIN'S FIRST KIND IS AN ADDRESS, so
// the two are held together HERE rather than by assuming the suite's ids are
// legal channel names. A name is lower-case alphanumerics and hyphens starting
// with an alphanumeric, at most [chatlet.MaxChannelName] bytes; the prefix is
// what guarantees the first character whatever the id was, and the refusal in
// [encodeSuiteRecord] is what says so out loud if the suite's ids ever change
// shape.
func suiteChannelName(id string) string {
	name := "room-" + strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(id))
	if len(name) > chatlet.MaxChannelName {
		name = name[:chatlet.MaxChannelName]
	}
	return name
}

// THE CHAT GATE READER KEEPS THE HALF OF THE SHARED RULE THIS DOMAIN HAS.
//
// Chat keeps no deletion marker that can make a record apply nowhere: an erase's
// marker is keyed on message ids that live in a payload, and a record about an
// erased message still applies — it writes its ledger row and nothing else —
// so the publisher resolves it from the ledger like any other. What is left is
// the eviction window, and the family for a reader of exactly that shape holds
// it to the window and to the applier, and holds the erase and the prune —
// gates by their op — to NOT being node gates.
func TestTheChatGateReaderKeepsTheSharedWindow(t *testing.T) {
	t.Parallel()
	statelogtest.RunEvictionGates(t, func(t *testing.T) statelogtest.EvictionGateCandidate {
		return statelogtest.EvictionGateCandidate{
			Candidate: statelogtest.Candidate{
				Domain:  chatlet.Domain{},
				Applier: chatlet.NewApplier("suite-node", nil),
				Encode:  encodeSuiteRecord,
				Kinds:   suiteKinds(),
			},
			Reader:       func(db store.ReplicatedReader) statelog.Gates { return chatlet.NewGates(db) },
			Kind:         string(chatlet.KindMessage),
			SubjectKinds: suiteKinds(),
			Create: func(id, writer, opID string) ([]byte, error) {
				op, payload, scope := suitePayload(chatlet.KindChannelName, id)
				return gateSuiteRecord(chatlet.ChannelNameSubject(suiteChannelName(id)),
					op, scope, writer, opID, payload)
			},
			Write: func(id, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(chatlet.MessageSubject(id), chatlet.OpPost,
					chatlet.ScopeSet{Subject: true}, writer, opID, chatlet.MessagePost{
						V: chatlet.DocumentVersion, MessageID: "message-" + opID,
						Body: "the gate suite says " + opID, Author: "suite",
						AuthorKind: chatlet.AuthorHuman,
					})
			},
			Evict: func(node, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(chatlet.EvictionSubject(node), chatlet.OpEviction,
					chatlet.ScopeSet{Subject: true}, writer, opID, gateSuiteEviction(node, false))
			},
			Readmit: func(node, writer, opID string) ([]byte, error) {
				return gateSuiteRecord(chatlet.EvictionSubject(node), chatlet.OpEviction,
					chatlet.ScopeSet{Subject: true}, writer, opID, gateSuiteEviction(node, true))
			},
			// THE TWO OTHER GATES, each by its op on an ordinary room: both
			// delete rows, so a build that cannot read one must stop rather
			// than defer it — and neither is a node's eviction.
			ApplyGates: map[string]func(id, writer, opID string) ([]byte, error){
				"erase": func(id, writer, opID string) ([]byte, error) {
					return gateSuiteRecord(chatlet.ChannelSubject(id), chatlet.OpErase,
						chatlet.ScopeSet{Subject: true}, writer, opID, chatlet.MessageErase{
							V: chatlet.DocumentVersion, MessageIDs: []string{"message-" + id},
							By: "suite", ByKind: chatlet.AuthorHuman,
						})
				},
				"prune": func(id, writer, opID string) ([]byte, error) {
					return gateSuiteRecord(chatlet.ChannelSubject(id), chatlet.OpPrune,
						chatlet.ScopeSet{Subject: true}, writer, opID, chatlet.Prune{
							V: chatlet.DocumentVersion, Cutoff: time.Unix(1_600_000_000, 0).UTC(),
						})
				},
			},
		}
	})
}

// gateSuiteRecord is one record the gate family applies, written by writer.
func gateSuiteRecord(subject chatlet.Subject, op chatlet.OpKind, scope chatlet.ScopeSet,
	writer, opID string, payload any) ([]byte, error) {

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return chatlet.Encode(chatlet.MutationRecord{
		RecordEnvelope: chatlet.RecordEnvelope{
			OpID: opID, Subject: subject, Op: op, Scope: scope,
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Gen: 1, Writer: writer,
		},
		Mutation: body, Actor: "suite", ActorKind: chatlet.AuthorHuman,
	})
}

// gateSuiteEviction is an eviction of node, or its readmission.
func gateSuiteEviction(node string, readmitted bool) chatlet.Eviction {
	return chatlet.Eviction{
		NodeID: node, EvictedBy: "suite",
		EvictedAt: time.Unix(1_700_000_000, 0).UTC(), Readmitted: readmitted,
	}
}

// recordPayload is the zero value of what a record of (kind, op) carries, off the
// domain's own decoder.
func recordPayload(kind, op string) (any, error) {
	return chatlet.DecodeMutation(chatlet.MutationRecord{
		RecordEnvelope: chatlet.RecordEnvelope{
			Subject: chatlet.Subject{Kind: chatlet.ObjectKind(kind)}, Op: chatlet.OpKind(op),
		},
		Mutation: []byte(`{}`),
	})
}
