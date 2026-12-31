package executordomain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// EVERY RECORD AT EVERY CAP FITS THE DECLARED BOUND.
//
// The declared largest record is a LIMIT: the publisher refuses a record past
// it `record_too_large`, after its turn already ended. So the worst record each
// bound admits is built through the writer's own encoder, every text field at
// its cap and of `<` (six bytes JSON-escaped), and the declaration is held
// within four times it, or the gate reserve it sizes is room no append uses.
// Each carries every field its op may state, whose names it states beside them.
//
// Mutation: raise CompletedWorkMaxBytes to 64 KiB, or MaxServed to 32, and the
// worst end no longer fits; halve MaxRecordBytes and neither does it; raise
// MediaMaxCount to 512 and the worst capture no longer fits.
func TestEveryRecordAtEveryCapFitsTheDeclaredBound(t *testing.T) {
	t.Parallel()
	handle := strings.Repeat("a", iam.MaxLogin)
	turn := statelog.NewOpID(monday, "")
	conversation := worst(ConversationKeyMaxBytes)
	ending := worstEnding()
	if _, left := ending.Held(); len(left) != 0 {
		t.Fatalf("the premise: an ending fitted to its caps is held without %v", left)
	}
	// DISTINCT AND NONE THE TURN'S OWN, every byte one JSON escapes to six.
	served := make([]string, MaxServed)
	for i := range served {
		served[i] = worst(i) + ">" + worst(ConversationKeyMaxBytes-1-i)
	}
	absorbs := make([]string, MaxAbsorbs)
	for i := range absorbs {
		absorbs[i] = statelog.NewOpID(monday, "")
	}
	held := executorkeep.EmailHeld(worst(executorkeep.EmailHeldMaxBytes))
	media := make([]CaptureMedia, executorkeep.MediaMaxCount)
	for i := range media {
		media[i] = CaptureMedia{Digest: fmt.Sprintf("%064x", i), Object: objstore.KeyAt(monday).String(),
			ObjectHash: strings.Repeat("f", 64), ObjectSize: 1 << 62,
			ContentKey: worst(secrets.MaxStreamKeyIDBytes), Carried: true}
	}
	shed := make([]executorkeep.ShedPlan, executorkeep.ShedPlansMaxNamed)
	for i := range shed {
		shed[i] = executorkeep.ShedPlan{Path: strings.Repeat("p", executorkeep.ShedPathMaxBytes), Bytes: 1 << 62}
	}
	records := map[string]struct {
		subject Subject
		op      OpKind
		scope   ScopeSet
		payload any
	}{
		"an end": {ConversationSubject(handle, conversation, turn), OpEnd, seatScope(handle),
			End{Handle: handle, Turn: turn, ConversationKey: conversation,
				WorkKey: worst(WorkKeyMaxBytes), AskExcerpt: worst(AskExcerptMaxBytes),
				WorkItem: strings.Repeat("w", executorkeep.WorkItemMaxBytes),
				WorkedFor: &executorkeep.WorkedFor{Kind: executorkeep.WorkedForKind(strings.Repeat("k", executorkeep.WordMaxBytes)),
					Name: worst(executorkeep.ActorMaxBytes), WordsOf: strings.Repeat("w", executorkeep.EmailHeldMaxBytes)},
				Emails: held, Ending: ending, Served: served, SeenRemoval: 1 << 62}},
		"a capture": {ConversationSubject(handle, conversation, turn), OpCapture, seatScope(handle),
			Capture{Handle: handle, Turn: turn, ConversationKey: conversation,
				WorkKey: worst(WorkKeyMaxBytes), Harness: worst(executorkeep.HarnessMaxBytes),
				HarnessVersion: worst(executorkeep.HarnessVersionMaxBytes), SessionID: worst(executorkeep.SessionIDMaxBytes),
				Entry:  worst(executorkeep.EntryMaxBytes),
				Object: objstore.KeyAt(monday).String(), ObjectHash: strings.Repeat("f", 64),
				ObjectSize: executorkeep.SealedMaxBytes, ContentKey: worst(secrets.MaxStreamKeyIDBytes),
				ArchiveFormat: 1 << 30, Media: media, ArchiveBytes: executorkeep.ArchiveMaxBytes,
				LaunchSeq: 1 << 62, CaptureSeq: 1 << 62,
				Home: worst(executorkeep.PathMaxBytes), Workspace: worst(executorkeep.PathMaxBytes),
				ContextTokens: 1 << 62, Interrupted: true, Trimmed: true, PlainBytes: 1 << 62,
				ShedPlans:   &executorkeep.ShedPlans{Files: shed, More: 1 << 62, MoreBytes: 1 << 62},
				ReadThrough: 1 << 62, Absorbs: absorbs, Emails: held, SeenRemoval: 1 << 62,
				SeatBudget: 1 << 62}},
		"a begin": {ConversationSubject(handle, conversation, turn), OpBegin, ScopeSet{Subject: true},
			Begin{Handle: handle, Turn: turn, ConversationKey: conversation,
				WorkKey: worst(WorkKeyMaxBytes), ReadThrough: 1 << 62, Absorbs: absorbs,
				BaseTurn: absorbs[0], BaseObject: objstore.KeyAt(monday).String(),
				BaseHash: strings.Repeat("f", 64), Emails: held, SeenRemoval: 1 << 62}},
		"a delete": {ConversationSubject(handle, conversation, turn), OpDelete,
			seatScope(handle), Delete{Handle: handle, Turn: turn,
				ConversationKey: conversation, Cutoff: monday}},
		"a seat's removal": {SeatSubject(handle), OpSeatDelete, ScopeSet{Subject: true},
			SeatDelete{Handle: handle}},
		"a removal's retention": {SeatSubject(handle), OpDelete, ScopeSet{Subject: true},
			Delete{Handle: handle, Cutoff: monday}},
	}
	largest := 0
	stamp := statelog.Stamp{Writer: strings.Repeat("n", 128), Gen: 1 << 22}
	by := iam.Actor{Name: strings.Repeat("e", iam.MaxLogin), Kind: iam.ActorSystem,
		OperatorID: strings.Repeat("o", iam.MaxLogin)}
	for name, r := range records {
		decided, err := decision(stamp, by, r.subject, r.op, r.scope,
			statelog.NewOpID(monday, "executor-capture"), r.payload, monday.Add(time.Hour+123456789))
		if err != nil {
			t.Fatalf("%s: encode: %v", name, err)
		}
		var stated RecordEnvelope
		if err := json.Unmarshal(decided.Payload, &stated); err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		for _, field := range versionedFields {
			if field.Op == string(r.op) && !slices.Contains(stated.Needs, field.Name) {
				t.Errorf("%s states no %s, so this measures less than one that carries it", name, field.Name)
			}
		}
		size := len(decided.Payload)
		t.Logf("%s at its caps encodes to %d bytes (%.1f KiB)", name, size, float64(size)/1024)
		if size > MaxRecordBytes {
			t.Errorf("%s at its caps is %d bytes and the log's largest record is %d: the "+
				"publisher would refuse it", name, size, MaxRecordBytes)
		}
		largest = max(largest, size)
	}
	if largest*4 < MaxRecordBytes {
		t.Errorf("the worst record is %d bytes and the declaration %d: a bound four "+
			"times the worst record sizes a gate reserve no append could use",
			largest, MaxRecordBytes)
	}
	if MaxRecordBytes > statelog.MaxTransportRecordBytes {
		t.Errorf("the declaration %d is past what the transport carries (%d)",
			MaxRecordBytes, statelog.MaxTransportRecordBytes)
	}
}

// worst is n bytes of `<`, six bytes each JSON-escaped: a text field at its
// cap at its heaviest.
func worst(n int) string { return strings.Repeat("<", n) }

// worstEnding is an ending with every field at its cap, at its heaviest: what
// [executorkeep.Ending.Held] keeps whole, the longest outcome, both delivery
// marks, and every engine word, surface and session id at its cap, each one JSON
// writes as itself (the ending leaves out one it escapes).
func worstEnding() executorkeep.Ending {
	word, session := strings.Repeat("s", executorkeep.WordMaxBytes), strings.Repeat("s", executorkeep.SessionIDMaxBytes)
	return executorkeep.Ending{
		Outcome: slices.MaxFunc(executorkeep.Outcomes, func(a, b executorkeep.Outcome) int {
			return len(a) - len(b)
		}),
		Decision: word, HandedTo: worst(executorkeep.TurnIDMaxBytes),
		DeliveryUnknown: true, Delivered: true, DeliveredTo: word,
		DeliveredAlso: slices.Repeat([]string{word}, executorkeep.DeliveredMaxSurfaces-1),
		CompletedWork: worst(executorkeep.CompletedWorkMaxBytes), BlockedOn: worst(executorkeep.BlockedOnMaxBytes),
		StoppedBy: worst(executorkeep.ActorMaxBytes), StopReason: worst(executorkeep.StopReasonMaxBytes),
		Failure: worst(executorkeep.FailureMaxBytes), KeptOn: worst(executorkeep.NodeIDMaxBytes),
		Unkept: &executorkeep.Unkept{Loss: executorkeep.Loss(word), LaunchSeq: 1 << 62, CaptureSeq: 1 << 62,
			Reason: worst(executorkeep.UnkeptReasonMaxBytes)},
		WentOn:   true,
		LastWord: &executorkeep.CapturePlace{LaunchSeq: 1 << 62, CaptureSeq: 1 << 62},
		SpentSessions: slices.Repeat([]executorkeep.SpentSession{{Session: session,
			Loss: executorkeep.Loss(word)}}, executorkeep.SpentMaxSessions),
		Unstarted: &executorkeep.Unstarted{Session: session, Times: executorkeep.UnstartedLimit},
		NotContinued: slices.Repeat([]executorkeep.NotContinued{{Loss: executorkeep.Loss(word),
			Instead: executorkeep.Instead(word), LostTurn: worst(executorkeep.TurnIDMaxBytes),
			OlderTurn: worst(executorkeep.TurnIDMaxBytes), Detail: worst(executorkeep.UnkeptReasonMaxBytes)}},
			executorkeep.NotContinuedMaxEntries),
		Summary: &executorkeep.Summary{Object: objstore.Object{Key: objstore.KeyAt(monday),
			Hash: objstore.Hash(strings.Repeat("f", 64)), Size: executorkeep.SummarySealedMaxBytes},
			ContentKey: worst(secrets.MaxStreamKeyIDBytes), At: monday.Add(123456789), Bytes: 1 << 62,
			Kept: executorkeep.SummaryMaxBytes, Cut: true, Harness: worst(executorkeep.HarnessMaxBytes),
			Session: session,
			Place:   executorkeep.CapturePlace{LaunchSeq: 1 << 62, CaptureSeq: 1 << 62}},
	}.Fit()
}

// A SESSION ROW AT EVERY CAP FITS ITS BOUND: one [Session] as a read answers
// it, JSON encoded, every text field at its cap and at its heaviest, its
// ending the worst one, beside one cut head's turn, within
// [SessionRowMaxBytes], the row bound the searched read's answer is declared
// at (internal/estate's executor.searched).
//
// Mutation: raise MediaMaxCount to 512, or halve SessionRowMaxBytes, and the
// row no longer fits.
func TestASessionRowAtEveryCapFitsItsBound(t *testing.T) {
	t.Parallel()
	handle := strings.Repeat("a", iam.MaxLogin)
	at := objstore.Object{Key: objstore.KeyAt(monday), Hash: objstore.Hash(strings.Repeat("f", 64)), Size: 1 << 62}
	position := statelog.Position{Stream: worst(128), Generation: 1 << 31, Seq: 1 << 62}
	absorbs := make([]string, MaxAbsorbs)
	for i := range absorbs {
		absorbs[i] = statelog.NewOpID(monday, "")
	}
	media := make([]executorkeep.MediaObject, executorkeep.MediaMaxCount)
	for i := range media {
		media[i] = executorkeep.MediaObject{Digest: fmt.Sprintf("%064x", i), Object: at,
			ContentKey: worst(secrets.MaxStreamKeyIDBytes)}
	}
	shed := make([]executorkeep.ShedPlan, executorkeep.ShedPlansMaxNamed)
	for i := range shed {
		shed[i] = executorkeep.ShedPlan{Path: worst(executorkeep.PathMaxBytes), Bytes: 1 << 62}
	}
	ending := worstEnding()
	turn := statelog.NewOpID(monday, "")
	row := Session{Handle: handle, Turn: turn, ConversationKey: worst(ConversationKeyMaxBytes),
		WorkKey: worst(WorkKeyMaxBytes), Harness: worst(executorkeep.HarnessMaxBytes),
		HarnessVersion: worst(executorkeep.HarnessVersionMaxBytes), SessionID: worst(executorkeep.SessionIDMaxBytes),
		Entry: worst(executorkeep.EntryMaxBytes), Object: at, ContentKey: worst(secrets.MaxStreamKeyIDBytes),
		ArchiveFormat: 1 << 30, Media: media, ArchiveBytes: 1 << 62, PlainBytes: 1 << 62,
		LaunchSeq: 1 << 62, CaptureSeq: 1 << 62, Home: worst(executorkeep.PathMaxBytes),
		Workspace: worst(executorkeep.PathMaxBytes), ContextTokens: 1 << 62, Interrupted: true, Trimmed: true,
		ShedPlans:  &executorkeep.ShedPlans{Files: shed, More: 1 << 62, MoreBytes: 1 << 62},
		PlansReset: PlanReset{Position: position, ByKind: worst(16), By: worst(iam.MaxLogin), At: monday},
		CapturedAt: monday, ReadThrough: position, Absorbs: absorbs, BaseTurn: turn, RetiredBy: turn,
		RetiredLoss: executorkeep.Loss(worst(executorkeep.WordMaxBytes)), EndedAt: monday,
		EndedAtPosition: position, Ending: &ending, AskExcerpt: worst(AskExcerptMaxBytes),
		Emails: executorkeep.EmailHeld(worst(executorkeep.EmailHeldMaxBytes))}
	raw, err := json.Marshal(SearchedHeads{Sessions: []Session{row}, Cut: []string{turn}, CutUnread: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("a session row at its caps encodes to %d bytes (%.1f KiB)", len(raw), float64(len(raw))/1024)
	if len(raw) > SessionRowMaxBytes {
		t.Errorf("a session row at its caps is %d bytes, past the row bound %d", len(raw), SessionRowMaxBytes)
	}
}
