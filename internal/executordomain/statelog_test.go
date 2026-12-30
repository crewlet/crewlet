package executordomain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
)

// THE EXECUTOR DOMAIN IS CERTIFIED BY THE FRAMEWORK'S OWN SUITE, from its
// declaration through its envelope, determinism, idempotency, versioned fields,
// stamp, evictions and node gates, exactly as every other domain is.
func TestTheExecutorDomainIsACertifiedDomain(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return statelogtest.Candidate{
			Domain:  executordomain.Domain{},
			Applier: executordomain.NewApplier(),
			Record:  executordomain.MutationRecord{},
			Payload: recordPayload,
			// WHAT A RECORD DOES WHERE ONE BEFORE IT WAS LOST.
			Lost: lostRows(),
			// Migrate is nil: these tables ship in the replicated estate's
			// own migration (0073), so a fresh store already has them.
			Encode: encodeSuiteRecord,
			// A RECORD CARRYING EACH VERSIONED FIELD, which a build that does not
			// read it retains rather than applies.
			Carrying:   carryingSuiteRecord,
			Kinds:      kindNames(),
			Rows:       executordomain.NewRows,
			Write:      suiteWrite,
			EncodeGate: encodeSuiteGate,
			// THE PRODUCTION ENCODER of the read index's barrier, which the
			// suite holds to writing no row.
			EncodeBarrier: executordomain.EncodeBarrier,
			// THE PRODUCTION ENCODER the engine hands the trim (ADR-0080).
			EncodeTrimmed: executordomain.EncodeTrimmed,
		}
	})
}

// THE EXECUTOR GATE READER KEEPS THE RULE EVERY READER SHARES, on the one gate
// this log has: a writer's eviction window, half-open at both ends, on every
// kind the applier drops it on. A tombstone is a guard rather than a gate, so
// there is no deletion family to run.
func TestTheExecutorGateReaderKeepsTheEvictionWindow(t *testing.T) {
	t.Parallel()
	statelogtest.RunEvictionGates(t, func(t *testing.T) statelogtest.EvictionGateCandidate {
		return statelogtest.EvictionGateCandidate{
			Candidate: statelogtest.Candidate{
				Domain:  executordomain.Domain{},
				Applier: executordomain.NewApplier(),
				Encode:  encodeSuiteRecord,
				Kinds:   kindNames(),
			},
			Reader:       func(db store.ReplicatedReader) statelog.Gates { return executordomain.NewGates(db) },
			Kind:         string(executordomain.KindConversation),
			SubjectKinds: kindNames(),
			Create: func(id, writer, opID string) ([]byte, error) {
				return captureRecord(id, writer, opID, 1)
			},
			Write: func(id, writer, opID string) ([]byte, error) {
				return captureRecord(id, writer, opID, 2)
			},
			Evict: func(node, writer, opID string) ([]byte, error) {
				return rawRecord(executordomain.EvictionSubject(node), writer, opID,
					executordomain.OpEviction, executordomain.ScopeSet{Subject: true},
					evictionOf(node, false))
			},
			Readmit: func(node, writer, opID string) ([]byte, error) {
				return rawRecord(executordomain.EvictionSubject(node), writer, opID,
					executordomain.OpEviction, executordomain.ScopeSet{Subject: true},
					evictionOf(node, true))
			},
			// THE EVICTION IS THE ONLY GATE: said with an empty map, which
			// is an answer, where nil would be one left unsaid.
			ApplyGates: map[string]func(id, writer, opID string) ([]byte, error){},
		}
	})
}

// kindNames is every kind the domain writes, from the enum.
func kindNames() []string {
	out := make([]string, 0, len(executordomain.ObjectKinds))
	for _, k := range executordomain.ObjectKinds {
		out = append(out, string(k))
	}
	return out
}

// suiteStamped is the instant every suite record is stamped at.
var suiteStamped = time.Unix(1_700_000_000, 0).UTC()

// suiteConversation is the conversation every suite capture is about.
const suiteConversation = "chat:suite"

// suiteTurn is the turn a suite record about id is about: derived, so the
// same id names the same turn in every record the suite builds.
func suiteTurn(id string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("turn/"+id)).String()
}

// suiteObject is a valid object key, minted at the suite's instant.
var suiteObject = objstore.KeyAt(suiteStamped).String()

// captureOf is a capture of id's turn at capture ordinal seq.
func captureOf(id string, seq int64) executordomain.Capture {
	return executordomain.Capture{
		Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
		Harness: "claude-code", SessionID: "session-" + id, Object: suiteObject,
		ObjectHash: string(objstore.HashOf([]byte(id))), ObjectSize: 1024,
		ContentKey: "k1", ArchiveFormat: 1, LaunchSeq: 1, CaptureSeq: seq,
		SeatBudget: executorkeep.SealedMaxBytes,
	}
}

// captureRecord is a capture of id's turn, written by writer.
func captureRecord(id, writer, opID string, seq int64) ([]byte, error) {
	turn := suiteTurn(id)
	return rawRecord(executordomain.ConversationSubject(id, suiteConversation, turn), writer,
		opID, executordomain.OpCapture, seatScope(id), captureOf(id, seq))
}

// seatScope is the scope a capture declares: its seat.
func seatScope(handle string) executordomain.ScopeSet {
	return executordomain.ScopeSet{Terms: []executordomain.ScopeTerm{
		{Kind: executordomain.TermSeat, Seat: handle}}}
}

// encodeSuiteRecord builds one valid record of each kind about id, stating needs
// beside what it carries. The first three kinds are a real sequence
// ([executordomain.ObjectKinds]).
func encodeSuiteRecord(kind, id, opID string, needs []string) ([]byte, error) {
	subject, op, scope, payload := suitePayload(executordomain.ObjectKind(kind), id)
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return executordomain.Encode(executordomain.MutationRecord{
		RecordEnvelope: executordomain.RecordEnvelope{
			Needs: needs, OpID: opID, Subject: subject, Op: op,
			CreatedAt: suiteStamped, Gen: 1, Writer: "suite-node", Scope: scope,
		},
		Mutation: body, Actor: "suite", ActorKind: iam.ActorSystem,
	})
}

// suitePayload is one valid (subject, op, scope, payload) per kind about id.
func suitePayload(kind executordomain.ObjectKind, id string) (
	executordomain.Subject, executordomain.OpKind, executordomain.ScopeSet, any) {

	sentinel := executordomain.ScopeSet{Subject: true}
	switch kind {
	case executordomain.KindConversation:
		return executordomain.ConversationSubject(id, suiteConversation, suiteTurn(id)),
			executordomain.OpCapture, seatScope(id), captureOf(id, 1)
	case executordomain.KindSeat:
		return executordomain.SeatSubject(id), executordomain.OpSeatDelete, sentinel,
			executordomain.SeatDelete{Handle: id}
	case executordomain.KindEviction:
		return executordomain.EvictionSubject(id), executordomain.OpEviction, sentinel,
			evictionOf(id, false)
	case executordomain.KindGeneration:
		return executordomain.GenerationSubject(2), executordomain.OpGeneration, sentinel,
			executordomain.Generation{Generation: 2, By: "suite", StreamAt: suiteStamped}
	case executordomain.KindBarrier:
		return executordomain.Subject{Kind: kind, ID: id}, executordomain.OpBarrier, sentinel, nil
	case executordomain.KindHarness:
		return executordomain.HarnessSubject(id, "claude-code"), executordomain.OpHarnessApply, seatScope(id),
			harnessOf(id)
	}
	return executordomain.Subject{Kind: kind, ID: id}, executordomain.OpSeatDelete, sentinel,
		executordomain.SeatDelete{Handle: id}
}

// harnessOf is one turn's apply of id's harness files: one memory file
// written whole, inline.
func harnessOf(id string) executordomain.HarnessFiles {
	content := "remember " + id
	turn := executorkeep.TurnProvenance{Turn: suiteTurn(id)}
	return executordomain.HarnessFiles{Handle: id, Harness: "claude-code", Turn: &turn,
		Put: []executordomain.HarnessPut{{Path: "memory/" + id + ".md", Kind: executorkeep.FileMemory,
			Format: executorkeep.WholeFile.Name(), Digest: executorkeep.FileDigest(content),
			Size: int64(len(content)), Content: content,
			Entries: []executordomain.HarnessEntries{{Turn: turn.Turn, Keys: []string{""}}}}}}
}

// suiteMedia is one media object a capture of id's names.
func suiteMedia(id string) []executordomain.CaptureMedia {
	return []executordomain.CaptureMedia{{Digest: strings.Repeat("ab", 32),
		Object: objstore.KeyAt(suiteStamped).String(), ObjectHash: string(objstore.HashOf([]byte("media-" + id))),
		ObjectSize: 4 << 20, ContentKey: "k1"}}
}

// carryingSuiteRecord is a record carrying the versioned field named and no other
// it can do without, what it needs left for the domain's encoder to state.
func carryingSuiteRecord(field statelog.VersionedField) ([]byte, error) {
	const id = "carrying"
	var (
		op      executordomain.OpKind
		scope   executordomain.ScopeSet
		payload any
		subject = executordomain.ConversationSubject(id, suiteConversation, suiteTurn(id))
	)
	switch field.Name {
	case "RecordEnvelope.Op harness_apply":
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), harnessOf(id)
	case "HarnessFiles.Put.Executable":
		h := harnessOf(id)
		h.Put[0].Executable = true
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.Put.Unloaded":
		h := harnessOf(id)
		h.Put[0].Unloaded = true
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.Put.Binary":
		h := harnessOf(id)
		put := &h.Put[0]
		put.Path, put.Binary, put.Content = "memory/"+id+".sqlite", true, ""
		put.Object, put.ObjectHash = objstore.KeyAt(suiteStamped).String(), string(objstore.HashOf([]byte("store-"+id)))
		put.ObjectSize, put.ContentKey = 8<<10, "k1"
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.LeftOut.Files.Size":
		h := harnessOf(id)
		h.LeftOut.AddSized("memory/"+id+".sqlite", executorkeep.LeftStoreRefused, 8<<10)
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.LeftOut.Files.Config":
		h := harnessOf(id)
		h.LeftOut.Name(executorkeep.FileChange{Path: ".claude/hooks/" + id + ".bin",
			Kind: executorkeep.FileConfig}.Left(executorkeep.LeftNotText, 0))
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.LeftOut.Files.Entry":
		h := harnessOf(id)
		h.LeftOut.Name(executorkeep.LeftOut{Path: ".claude/settings.json", Entry: "env." + strings.ToUpper(id),
			Why: executorkeep.LeftHoldsSecret})
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.AsOf":
		h := harnessOf(id)
		h.AsOf = suiteStamped
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.Unmerged":
		h, left := harnessOf(id), "what "+id+" left"
		h.Unmerged = []executordomain.HarnessUnmerged{{Path: "memory/" + id + "-lost.md", Kind: executorkeep.FileMemory,
			Digest: executorkeep.FileDigest(left), Size: int64(len(left)), Content: left, Turn: h.Turn.Turn}}
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.UnmergedAgain":
		h := harnessOf(id)
		h.UnmergedAgain = []executordomain.HarnessUnmergedText{{Path: "memory/" + id + ".md",
			Digest: executorkeep.FileDigest(id)}}
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.ByPerson":
		subject, op, scope = executordomain.HarnessSubject(id, "claude-code"), executordomain.OpHarnessRemove, seatScope(id)
		payload = executordomain.HarnessFiles{Handle: id, Harness: "claude-code", ByPerson: true,
			Remove: []string{"memory/" + id + ".md"}}
	case "HarnessFiles.Saved":
		h := harnessOf(id)
		h.Saved = &executordomain.HarnessSaved{Launch: "launch-" + id, Files: []executordomain.HarnessSavedFile{
			{Path: "memory/" + id + ".md", Base: &executorkeep.FileBase{Digest: executorkeep.FileDigest(id)},
				Stored: executorkeep.FileDigest(id)}}}
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.UnmergedGone":
		subject, op, scope = executordomain.HarnessSubject(id, "claude-code"), executordomain.OpHarnessRemove, seatScope(id)
		payload = executordomain.HarnessFiles{Handle: id, Harness: "claude-code",
			UnmergedGone: []executordomain.HarnessUnmergedText{{Path: "memory/" + id + ".md",
				Digest: executorkeep.FileDigest(id)}}}
	case "HarnessFiles.UnmergedYielded":
		h := harnessOf(id)
		h.UnmergedGone = []executordomain.HarnessUnmergedText{{Path: "memory/" + id + ".md",
			Digest: executorkeep.FileDigest(id)}}
		h.UnmergedYielded = h.UnmergedGone
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.Wide":
		// ONE FILE MORE than a build before it applies, each removed.
		wide := executordomain.HarnessFiles{Handle: id, Harness: "claude-code", Wide: true}
		for i := range 257 {
			wide.Remove = append(wide.Remove, fmt.Sprintf("memory/%d.md", i))
		}
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessRemove, seatScope(id), wide
	case "HarnessFiles.Put.Kind config":
		h := harnessOf(id)
		h.Put[0].Kind = executorkeep.FileConfig
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "HarnessFiles.Unmerged.Kind config":
		h, left := harnessOf(id), "echo "+id
		h.Unmerged = []executordomain.HarnessUnmerged{{Path: "hooks/" + id + ".sh", Kind: executorkeep.FileConfig,
			Digest: executorkeep.FileDigest(left), Size: int64(len(left)), Content: left, Turn: h.Turn.Turn}}
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessApply, seatScope(id), h
	case "RecordEnvelope.Op harness_remove":
		subject, op, scope = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessRemove, seatScope(id)
		payload = executordomain.HarnessFiles{Handle: id, Harness: "claude-code",
			Remove: []string{"memory/" + id + ".md"}}
	case "RecordEnvelope.Op harness_remove_entry":
		h := harnessOf(id)
		h.Turn, h.Put[0].Entries[0].Turn = nil, ""
		subject, op, scope, payload = executordomain.HarnessSubject(id, "claude-code"),
			executordomain.OpHarnessRemoveEntry, seatScope(id), h
	case "RecordEnvelope.Op begin":
		op, scope, payload = executordomain.OpBegin, executordomain.ScopeSet{Subject: true}, beginOf(id)
	case "Capture.ContextTokens":
		c := captureOf(id, 1)
		c.ContextTokens = 61_000
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "Capture.Entry":
		c := captureOf(id, 1)
		c.Entry = "0123456789abcdef0123456789abcdef"
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "Capture.Interrupted":
		c := captureOf(id, 1)
		c.Interrupted = true
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "Capture.Trimmed":
		c := captureOf(id, 1)
		c.Trimmed = true
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "Capture.ShedPlans":
		// A SESSION WHOSE PACK SHED A PLAN FILE to fit the bound: an older build
		// retains the capture rather than show the session's plans as whole.
		c := captureOf(id, 1)
		c.ShedPlans = &executorkeep.ShedPlans{Files: []executorkeep.ShedPlan{{Path: "tasks/" + id + "/1.json",
			Bytes: 2 << 20}}}
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "Capture.Media":
		// A SESSION KEEPING A PAYLOAD APART: an older build retains the capture
		// rather than name a text object whose frames no row of its own names.
		c := captureOf(id, 1)
		c.Media = suiteMedia(id)
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "Capture.ArchiveBytes":
		// THE SAME SESSION, SAYING THE ARCHIVE ITS MEDIA RESTORE TO: an older
		// build retains the capture rather than budget its restore short.
		c := captureOf(id, 1)
		c.Media, c.ArchiveBytes = suiteMedia(id), 9<<20
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "Capture.PlainBytes":
		// A SESSION SAYING THE PLAINTEXT ITS ARCHIVE EXPANDS TO: an older build
		// retains the capture rather than weigh its launch at the bound.
		c := captureOf(id, 1)
		c.PlainBytes = 9 << 20
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "Capture.Emails":
		c := captureOf(id, 1)
		c.Emails = executorkeep.EmailOfMany
		op, scope, payload = executordomain.OpCapture, seatScope(id), c
	case "End.Ending.SpentSessions":
		// A TURN WHOSE LAUNCH SPENT ITS SESSION, naming how: an older build
		// retains the end rather than leave the session on its rows alone.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeFailed,
				SpentSessions: []executorkeep.SpentSession{{Session: "session-" + id,
					Loss: executorkeep.LossRequestRefused}}}}
	case "End.Ending.Unstarted":
		// A TURN WHOSE RUN DID NOT START IN ITS SESSION: an older build retains
		// the end rather than lose the count.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeFailed,
				Unstarted: &executorkeep.Unstarted{Session: "session-" + id, Times: 1}}}
	case "End.Ending.Summary":
		// A TURN WHOSE BOX READ KEPT ITS NEWEST SUMMARY: an older build retains
		// the end rather than leave the summary's object named by no row.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, Summary: suiteSummary()}}
	case "End.Ending.Summary.Place":
		// THE SAME SUMMARY, PLACED among the turn's captures: an older build
		// retains the end rather than keep a summary no reader can place.
		summary := suiteSummary()
		summary.Place = executorkeep.CapturePlace{LaunchSeq: 1, CaptureSeq: 2}
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, Summary: summary}}
	case "End.Ending.KeptOn":
		// A TURN WHOSE BOX ITS NODE KEPT for the conversation's next turn: an
		// older build retains the end rather than lose where the box is.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, KeptOn: "node-a"}}
	case "End.Ending.DeliveredAlso":
		// A TURN THAT OWED TWO WRITERS on two surfaces: an older build retains
		// the end rather than say the turn owed its first writer alone.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, Delivered: true,
				DeliveredTo: "slack", DeliveredAlso: []string{"jira"}}}
	case "End.Ending.HandedTo":
		// A TURN WHOSE WORK ANOTHER RUN OF ITS SEAT TOOK: an older build retains
		// the end rather than tell the next turn it answered nobody.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, Decision: "handed_over",
				HandedTo: "0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7"}}
	case "RecordEnvelope.Op box_archive":
		// A TURN'S BOX SEALED for its conversation's next turn: an older build
		// retains the record rather than leave the object named by no row.
		op, scope = executordomain.OpBoxArchive, seatScope(id)
		payload = executordomain.BoxArchive{Handle: id, Turn: suiteTurn(id),
			ConversationKey: suiteConversation, Act: executordomain.BoxArchiveRelease,
			Object: objstore.KeyAt(suiteStamped).String(), Reason: executorkeep.BoxReleaseRestored}
	case "BoxArchive.MemoryLaunch":
		// A SEALED BOX NAMING ITS LAST LAUNCH'S MEMORY RECORD: an older build
		// retains the name rather than keep a row no restore is brought back
		// to that launch's setup by.
		op, scope = executordomain.OpBoxArchive, seatScope(id)
		payload = executordomain.BoxArchive{Handle: id, Turn: suiteTurn(id),
			ConversationKey: suiteConversation, Act: executordomain.BoxArchiveName,
			Object: objstore.KeyAt(suiteStamped).String(), ObjectHash: string(objstore.HashOf([]byte(id))),
			ObjectSize: 1 << 20, Base: executorkeep.BoxBaseWhole, Harness: "claude-code", Cell: "container",
			Setup: "setup-1", BoxSince: suiteStamped, Budget: executorkeep.BoxArchiveMaxBytes,
			MemoryLaunch: strings.Repeat("ab", 32)}
	case "BoxArchive.Held":
		// A SEALED BOX GIVEN BACK BY THE TURN THAT TOOK IT, its restore counted: an older
		// build retains the act rather than keep a row that is held for good and counts no
		// try, or, of a take, one another turn's than every other node's.
		op, scope = executordomain.OpBoxArchive, seatScope(id)
		payload = executordomain.BoxArchive{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Act: executordomain.BoxArchiveReturn, Object: objstore.KeyAt(suiteStamped).String(),
			By: suiteTurn(id + "/next"), Held: &executordomain.BoxHeld{Tries: 1}}
	case "RecordEnvelope.Op plans_reset":
		// A PERSON'S RESET OF A CONVERSATION'S PLANS: an older build retains the
		// record rather than restore the plans the person reset.
		op, scope = executordomain.OpPlansReset, seatScope(id)
		payload = executordomain.PlansReset{Handle: id, ConversationKey: suiteConversation,
			Turn: suiteTurn(id)}
	case "RecordEnvelope.Op followup_set":
		// A FOLLOW-UP A SEAT SCHEDULED: an older build retains the record rather
		// than hold a seat no follow-up of which it can fire or list.
		subject, op, scope = executordomain.SeatSubject(id), executordomain.OpFollowUpSet, seatScope(id)
		payload = executordomain.FollowUpSet{Handle: id, ID: suiteFollowUp(id), Turn: suiteTurn(id),
			Task: "Check the deploy.", At: suiteStamped.Add(time.Hour), Until: suiteStamped.Add(time.Hour),
			Next: suiteStamped.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody}}
	case "FollowUpSet.WorkItem":
		// A FOLLOW-UP NAMING THE WORK IT IS ON: an older build retains the
		// record rather than hold a row whose fires are charged to nothing.
		subject, op, scope = executordomain.SeatSubject(id), executordomain.OpFollowUpSet, seatScope(id)
		payload = executordomain.FollowUpSet{Handle: id, ID: suiteFollowUp(id), Turn: suiteTurn(id),
			Task: "Check the deploy.", At: suiteStamped.Add(time.Hour), Until: suiteStamped.Add(time.Hour),
			Next: suiteStamped.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody},
			WorkItem: &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"}}
	case "FollowUpSet.Asked":
		// A FOLLOW-UP NAMING ITS ORDER: an older build retains the record rather
		// than hold a row whose emails are checked against no order.
		subject, op, scope = executordomain.SeatSubject(id), executordomain.OpFollowUpSet, seatScope(id)
		payload = executordomain.FollowUpSet{Handle: id, ID: suiteFollowUp(id), Turn: suiteTurn(id),
			Task: "Check the deploy.", At: suiteStamped.Add(time.Hour), Until: suiteStamped.Add(time.Hour),
			Next: suiteStamped.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody},
			Asked: types.Asked{Order: "jane, in chat: Yes, tomorrow.", Proposed: "Shall I check it tomorrow?"}}
	case "FollowUpSet.WorkingFor.WordsOf":
		// A FOLLOW-UP OF WORK THAT CAME WITH AN OUTSIDER'S WORDS: an older build
		// retains the record rather than hold a row that says nothing of them.
		subject, op, scope = executordomain.SeatSubject(id), executordomain.OpFollowUpSet, seatScope(id)
		payload = executordomain.FollowUpSet{Handle: id, ID: suiteFollowUp(id), Turn: suiteTurn(id),
			Task: "Check the deploy.", At: suiteStamped.Add(time.Hour), Until: suiteStamped.Add(time.Hour),
			Next: suiteStamped.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody,
				WordsOf: types.EmailConversation(uuid.NewSHA1(uuid.Nil, []byte("carrying")))}}
	case "FollowUpSet.Asked.Freed":
		// A FOLLOW-UP THAT TAKES A PERSON'S WORD ALONG: an older build retains the record
		// rather than hold a row that is one word short of every other node's.
		subject, op, scope = executordomain.SeatSubject(id), executordomain.OpFollowUpSet, seatScope(id)
		payload = executordomain.FollowUpSet{Handle: id, ID: suiteFollowUp(id), Turn: suiteTurn(id),
			Task: "Check the deploy.", At: suiteStamped.Add(time.Hour), Until: suiteStamped.Add(time.Hour),
			Next: suiteStamped.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody},
			Asked: types.Asked{Order: "jane, in chat: Yes, tomorrow.", Freed: true}}
	case "FollowUpSet.Emails":
		// A FOLLOW-UP PLANNED OUT OF AN EMAIL: an older build retains the record rather
		// than show its task to a turn that may not see the email.
		subject, op, scope = executordomain.SeatSubject(id), executordomain.OpFollowUpSet, seatScope(id)
		payload = executordomain.FollowUpSet{Handle: id, ID: suiteFollowUp(id), Turn: suiteTurn(id),
			Task: "Check the deploy.", At: suiteStamped.Add(time.Hour), Until: suiteStamped.Add(time.Hour),
			Next: suiteStamped.Add(time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody},
			Emails: executorkeep.EmailOfMany}
	case "RecordEnvelope.Op followup_cancel":
		subject, op, scope = executordomain.SeatSubject(id), executordomain.OpFollowUpCancel, seatScope(id)
		payload = executordomain.FollowUpCancel{Handle: id, ID: suiteFollowUp(id)}
	case "RecordEnvelope.Op followup_fired":
		subject, op, scope = executordomain.SeatSubject(id), executordomain.OpFollowUpFired, seatScope(id)
		payload = executordomain.FollowUpFired{Handle: id, ID: suiteFollowUp(id),
			Fire: suiteStamped.Add(time.Hour), Label: executordomain.FollowUpOnceLabel}
	case "End.Ending.WentOn":
		// A STOP WHOSE BOX WAS GONE, its turn having gone on past the session
		// its row names: the end that says so, and nothing else newer.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeStopped, WentOn: true}}
	case "End.Ending.LastWord":
		// A TURN'S LAST WORD ALONE, without the went_on every end this build writes
		// names beside it, so the record names the field by its own path.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeFailed,
				LastWord: &executorkeep.CapturePlace{LaunchSeq: 1, CaptureSeq: 1}}}
	case "End.Served":
		// A TURN WHOSE RUN READ A WAKE OF ANOTHER CONVERSATION, which then reads
		// the turn's row: the end that names it, and nothing else newer.
		op, scope = executordomain.OpEnd, seatScope(id)
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}, Served: []string{"chat:other"}}
	case "End.WorkItem":
		// A TURN CHARGED TO A WORK ITEM, which a run of the seat on that item is
		// told of when it is carried on.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}, WorkItem: "worklet:t-1"}
	case "Begin.Emails":
		// A TURN THAT AN EMAIL'S WORDS REACHED, from its first record on: an older build
		// retains each record that says so rather than show the turn to every other.
		op, scope = executordomain.OpBegin, executordomain.ScopeSet{Subject: true}
		payload = executordomain.Begin{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Emails: executorkeep.EmailOfSite}
	case "End.Emails":
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}, Emails: executorkeep.EmailOfSite}
	case "End.WorkedFor":
		// A TURN THAT SAYS WHOM IT WORKED FOR.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending:    executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted},
			WorkedFor: &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "lead"}}
	case "End.WorkedFor.WordsOf":
		// AND WHOSE WORDS CAME WITH THAT WORK: an older build retains the end rather than
		// keep a session that seems to have none, which any colleague's work may go on with.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending:    executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted},
			WorkedFor: &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "lead", WordsOf: string(bobsThread)}}
	case "End.Ending.Unkept.Loss":
		// A TURN WHOSE NEWEST CAPTURE WAS NOT KEPT, naming why in the one
		// vocabulary: an older build retains the end rather than say it bare.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
				Unkept: &executorkeep.Unkept{LaunchSeq: 1, CaptureSeq: 1, Loss: executorkeep.LossTooLarge,
					Reason: "suite: too large"}}}
	case "End.Ending.NotContinued":
		// A TURN WHOSE RUN STARTED FRESH: the end that says what it did not continue.
		op, scope = executordomain.OpEnd, executordomain.ScopeSet{Subject: true}
		payload = executordomain.End{Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
				NotContinued: []executorkeep.NotContinued{{Loss: executorkeep.LossTooLarge,
					Instead: executorkeep.InsteadFresh}}}}
	default:
		return nil, fmt.Errorf("no suite record carries %s: add one here with its row", field.Name)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return executordomain.Encode(executordomain.MutationRecord{
		RecordEnvelope: executordomain.RecordEnvelope{
			OpID: "suite-carrying", Subject: subject,
			Op: op, CreatedAt: suiteStamped, Gen: 1, Writer: "suite-node", Scope: scope,
		},
		Mutation: body, Actor: "suite", ActorKind: iam.ActorSystem,
	})
}

// suiteFollowUp is the follow-up a suite record about id is about: derived, so
// every record of one id names one follow-up.
func suiteFollowUp(id string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("followup/"+id)).String()
}

// suiteSummary is a summary a box read kept, as an end names it, at no place:
// which its own field alone states.
func suiteSummary() *executorkeep.Summary {
	return &executorkeep.Summary{Object: objstore.Object{Key: objstore.KeyAt(suiteStamped),
		Hash: objstore.Hash(strings.Repeat("ab", 32)), Size: 512}, ContentKey: "k1", At: suiteStamped,
		Bytes: 400, Kept: 400, Harness: "claude-code", Session: "session-carrying"}
}

// beginOf is the begin of id's turn: its first read, and the base it froze.
func beginOf(id string) executordomain.Begin {
	base := suiteTurn("base/" + id)
	return executordomain.Begin{
		Handle: id, Turn: suiteTurn(id), ConversationKey: suiteConversation,
		ReadThrough: 1, Absorbs: []string{base}, BaseTurn: base, BaseObject: suiteObject,
		BaseHash: string(objstore.HashOf([]byte(base))),
	}
}

// evictionOf is node's eviction, or its readmission.
func evictionOf(node string, readmit bool) executordomain.Eviction {
	return executordomain.Eviction{
		NodeID: node, EvictedBy: "suite",
		EvictedAt: suiteStamped, Readmitted: readmit,
	}
}

// rawRecord is one record the gate family applies, written by writer.
func rawRecord(subject executordomain.Subject, writer, opID string, op executordomain.OpKind,
	scope executordomain.ScopeSet, payload any) ([]byte, error) {

	var body json.RawMessage
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = encoded
	}
	return executordomain.Encode(executordomain.MutationRecord{
		RecordEnvelope: executordomain.RecordEnvelope{
			OpID: opID, Subject: subject, Op: op,
			CreatedAt: suiteStamped, Gen: 1, Writer: writer, Scope: scope,
		},
		Mutation: body, Actor: "suite", ActorKind: iam.ActorSystem,
	})
}

// encodeSuiteGate is the eviction record a peer publishes onto this log.
func encodeSuiteGate(node string, readmit bool) ([]byte, error) {
	opID := "suite-evict-" + node
	if readmit {
		opID = "suite-readmit-" + node
	}
	return rawRecord(executordomain.EvictionSubject(node), "suite-peer", opID,
		executordomain.OpEviction, executordomain.ScopeSet{Subject: true},
		evictionOf(node, readmit))
}

// suiteWrite is one write through the domain's production writer, where the
// framework's stamp is kept or lost: a turn's end (no upload needed) saying its
// newest capture was not kept, and so naming a versioned field.
func suiteWrite(ctx context.Context, pub *statelog.Publisher, db store.ReplicatedReader) error {
	w, err := executordomain.NewWriter(executordomain.WriterDeps{Publisher: pub, DB: db})
	if err != nil {
		return err
	}
	_, err = w.End(ctx, executordomain.Call{
		By:   iam.Actor{Name: "suite", Kind: iam.ActorSystem},
		OpID: statelog.NewOpID(time.Now(), "suite"),
	}, executordomain.NewEnd{
		Handle: "suite-seat", Turn: uuid.NewString(), ConversationKey: suiteConversation,
		Ask: "Suite", Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
			Unkept: &executorkeep.Unkept{Loss: executorkeep.LossStoreRefused, LaunchSeq: 2, CaptureSeq: 1, Reason: "suite: not kept"}},
	})
	return err
}

// EVERY RECORD OF A SEAT'S HARNESS FILES NAMES WHAT ITS WRITERS' WAIT ASKS OF
// EVERY READER, and nothing else: its op, so a build with no case for it retains
// the seat's records, and each field a build may have no column for, or no room for
// (a wide one), so none applies the record without. A late one's wait asks for its
// instant too. Mutations, each red: drop one op's row from the versioned-field
// table; drop any field's; leave the wide one out of either wait.
func TestEveryHarnessRecordNamesWhatItsWritersWaitAsks(t *testing.T) {
	t.Parallel()
	ordered, late := executordomain.HarnessRecordNeeds(), executordomain.HarnessLateRecordNeeds()
	for _, name := range late {
		raw, err := carryingSuiteRecord(statelog.VersionedField{Name: name})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		env, err := executordomain.DecodeEnvelope(raw)
		if err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		asked := ordered
		if !slices.Contains(ordered, name) {
			asked = late
		}
		unasked := slices.DeleteFunc(slices.Clone(env.Needs), func(need string) bool {
			return slices.Contains(asked, need)
		})
		if !slices.Contains(env.Needs, name) || len(unasked) > 0 {
			t.Errorf("a record carrying %s needs %q, want it named and nothing outside the %q its writers' "+
				"wait asks", name, env.Needs, asked)
		}
	}
}

// recordPayload is the zero value of what a record of (kind, op) carries, off the
// domain's own decoder.
func recordPayload(kind, op string) (any, error) {
	return executordomain.DecodeMutation(executordomain.MutationRecord{
		RecordEnvelope: executordomain.RecordEnvelope{
			Subject: executordomain.Subject{Kind: executordomain.ObjectKind(kind)}, Op: executordomain.OpKind(op),
		},
		Mutation: []byte(`{}`),
	})
}
