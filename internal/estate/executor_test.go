package estate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// executorStream is the executor log's stream, as a floor names it.
var executorStream = floorStreams[executorDomain]

// The turns the cases speak of, run ids in their canonical spelling.
const (
	liveTurn  = "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6d"
	endedTurn = "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6e"
)

// conversation is the conversation the cases' turns are on.
const conversation = "C0FOUNDER/1700000000.000100"

// crossedAt is the instant the cases' rows and listings carry.
var crossedAt = time.Unix(1_700_000_000, 0).UTC()

// sessionKey is the object every case's session names, minted once: a key is
// random past its instant, and answers naming two keys could not be compared.
var sessionKey = objstore.KeyAt(crossedAt)

// mediaKey is the object every case's media names, minted once for
// [sessionKey]'s reason.
var mediaKey = objstore.KeyAt(crossedAt)

// mediaOf is one media object a session keeps apart, with every field set.
func mediaOf() executorkeep.MediaObject {
	return executorkeep.MediaObject{Digest: strings.Repeat("ab", executorkeep.MediaDigestBytes),
		Object: objstore.Object{Key: mediaKey, Hash: objstore.HashOf([]byte("media")), Size: 4 << 20}, ContentKey: "k1"}
}

// atLog is a position on the executor log.
func atLog(seq uint64) statelog.Position {
	return statelog.Position{Stream: executorStream, Generation: 1, Seq: seq}
}

// engineCall is a write's call as the engine makes it, under opID.
func engineCall(opID string) executordomain.Call {
	return executordomain.Call{
		By:   iam.Actor{Name: "executor", Kind: iam.ActorSystem, OperatorID: "node-1"},
		OpID: opID,
	}
}

// fullSummary is a kept summary with every field set.
func fullSummary() *executorkeep.Summary {
	return &executorkeep.Summary{Object: objstore.Object{Key: sessionKey, Hash: objstore.HashOf([]byte("summary")),
		Size: 512}, ContentKey: "k1", At: crossedAt, Bytes: 4096, Kept: 400, Cut: true, Harness: "claude-code",
		Session: "sess-1", Place: executorkeep.CapturePlace{LaunchSeq: 2, CaptureSeq: 3}}
}

// fullEnding is an ending with every field set.
func fullEnding() executorkeep.Ending {
	return executorkeep.Ending{Outcome: executorkeep.OutcomeStopped, Decision: "done",
		HandedTo:  "0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7",
		Delivered: true, DeliveredTo: "chatlet", DeliveredAlso: []string{"slack"}, DeliveryUnknown: true,
		CompletedWork: "shipped", BlockedOn: "a review", StoppedBy: "jane", StopReason: "enough",
		Failure:  "a guard",
		Unkept:   &executorkeep.Unkept{Loss: executorkeep.LossStoreRefused, LaunchSeq: 2, CaptureSeq: 1, Reason: "refused for space"},
		WentOn:   true,
		LastWord: &executorkeep.CapturePlace{LaunchSeq: 2, CaptureSeq: 1},
		SpentSessions: []executorkeep.SpentSession{{Session: "s-ran-out",
			Loss: executorkeep.LossContextExhausted}},
		Unstarted: &executorkeep.Unstarted{Session: "s-did-not-start", Times: 1},
		NotContinued: []executorkeep.NotContinued{{Loss: executorkeep.LossCaptureLate,
			Instead: executorkeep.InsteadOlder,
			Older:   &executorkeep.CapturePlace{LaunchSeq: 1, CaptureSeq: 2}, Detail: "a newer capture was being kept"}},
		Summary: fullSummary(), KeptOn: "node-b"}
}

// sessionOf is one turn's row with every field set, so a field the wire
// dropped arrives as its zero value and is named.
func sessionOf(handle, turn, conversationKey string) executordomain.Session {
	ending := fullEnding()
	return executordomain.Session{
		Handle: handle, Turn: turn, ConversationKey: conversationKey, WorkKey: "wk-1",
		Harness: "claude-code", HarnessVersion: "2.1.0", Entry: "0123456789abcdef0123456789abcdef",
		SessionID: "sess-1", Object: objstore.Object{Key: sessionKey, Hash: objstore.HashOf([]byte(turn)), Size: 42},
		ContentKey: "k1", ArchiveFormat: 1, Media: []executorkeep.MediaObject{mediaOf()}, ArchiveBytes: 3 << 20,
		PlainBytes: 9 << 20,
		LaunchSeq:  2, CaptureSeq: 3,
		Home: "/home/agent", Workspace: "/work", ContextTokens: 61_000, Interrupted: true, Trimmed: true,
		ShedPlans:  &executorkeep.ShedPlans{Files: []executorkeep.ShedPlan{{Path: "tasks/sess-1/1.json", Bytes: 2 << 20}}},
		PlansReset: executordomain.PlanReset{Position: atLog(6), ByKind: "human", By: "ada", At: crossedAt},
		CapturedAt: crossedAt, ReadThrough: atLog(4), Absorbs: []string{endedTurn},
		BaseTurn: endedTurn, RetiredBy: endedTurn, RetiredLoss: executorkeep.LossRequestRefused,
		EndedAt: crossedAt, EndedAtPosition: atLog(5),
		Ending:     &ending,
		AskExcerpt: "what " + handle + " was asked",
		Summary:    fullSummary(),
		WorkItem:   "worklet:t-1",
		WorkedFor:  &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "lead", WordsOf: sightOf.Conversation},
		Emails:     executorkeep.EmailHeld(sightOf.Conversation),
	}
}

// sightOf is a turn's bound with every field set.
var sightOf = executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread,
	Conversation: "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7", Turn: liveTurn}

// endedSinceOf is an ask for the turns of swe ended since, every field set.
func endedSinceOf() executordomain.EndedSinceAsk {
	return executordomain.EndedSinceAsk{Handle: "swe", ConversationKey: conversation, WorkItem: "worklet:t-1",
		After: atLog(3).Packed(), At: crossedAt, Briefed: atLog(4).Packed(), Seen: headSight}
}

// captureOf is a capture of one of swe's turns with every field set.
func captureOf(turn string) executordomain.NewCapture {
	return executordomain.NewCapture{
		Handle: "swe", Turn: turn, ConversationKey: conversation, WorkKey: "wk-1",
		Harness: "claude-code", HarnessVersion: "2.1.0", Entry: "0123456789abcdef0123456789abcdef",
		SessionID: "sess-1", Object: objstore.Object{Key: sessionKey, Hash: objstore.HashOf([]byte(turn)), Size: 42},
		ContentKey: "k1", ArchiveFormat: 1, LaunchSeq: 1, CaptureSeq: 2,
		Home: "/home/agent", Workspace: "/work", ContextTokens: 61_000, Interrupted: true, Trimmed: true,
		ShedPlans: &executorkeep.ShedPlans{Files: []executorkeep.ShedPlan{{Path: "tasks/sess-1/1.json", Bytes: 2 << 20}}},
		Media:     []executordomain.NewMedia{{MediaObject: mediaOf(), Carried: true}}, ArchiveBytes: 3 << 20,
		PlainBytes:  9 << 20,
		ReadThrough: atLog(4), Absorbs: []string{endedTurn},
		SeatBudget: 64 << 20, Emails: executorkeep.EmailOfMany,
	}
}

// beginOf is a begin of one of swe's turns with every field set.
func beginOf(turn string) executordomain.NewBegin {
	return executordomain.NewBegin{
		Handle: "swe", Turn: turn, ConversationKey: conversation, WorkKey: "wk-1",
		ReadThrough: atLog(4), Absorbs: []string{endedTurn}, BaseTurn: endedTurn,
		BaseObject: objstore.Object{Key: sessionKey, Hash: objstore.HashOf([]byte(endedTurn)), Size: 42},
		Emails:     executorkeep.EmailOfSite,
	}
}

// whole fails for every field of v, a struct, that arrived at its zero value:
// a field the wire dropped reads as zero on the far side, and says nothing.
func whole(t *testing.T, what string, v any) {
	t.Helper()
	rv := reflect.ValueOf(v)
	for i := range rv.NumField() {
		if rv.Field(i).IsZero() {
			t.Errorf("%s crossed without its %s", what, rv.Type().Field(i).Name)
		}
	}
}

// sameHere fails where a data node's own router answered a call with anything
// but what the routed call was answered with.
func sameHere[R any](t *testing.T, what string, routed, local R, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s answered in-process: %v", what, err)
		return
	}
	if !reflect.DeepEqual(routed, local) {
		t.Errorf("%s answered in-process\n%+v\nand routed\n%+v\na consumer can tell the two "+
			"apart", what, local, routed)
	}
}

// WHOM THE LOG HAS EVICTED CROSSES WHOLE, in the order the data node said it, and is the same in-process.
//
// Mutation: have the operation answer nothing for the half it was handed.
func TestWhomTheLogEvictedCrossesWhole(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t)
		serveExecutor(t, f.start(t), "data-x", &logbook{})
		f.placement.set(func(p *fakePlacement) { p.nodes = []string{"data-x"} })
		local, err := NewRouter(RouterOptions{Self: "data-self", Queue: f.start(t),
			Placement: &fakePlacement{}, Git: &fakePlacement{}, Session: NewSession(), Timing: Production(),
			Envelopes: fleetEnvelopes, Local: &logbook{}})
		if err != nil {
			t.Fatal(err)
		}
		evicted, err := f.client.ExecutorEvicted(t.Context())
		if err != nil || !slices.Equal(evicted, []string{"node-c", "node-a"}) {
			t.Errorf("whom the log evicted = (%v, %v)", evicted, err)
		}
		here, err := local.ExecutorEvicted(t.Context())
		sameHere(t, "whom the log evicted", evicted, here, err)
	})
}

// serveExecutor makes local answer the fleet as the data node name, on q.
func serveExecutor(t *testing.T, q Server, name string, local LocalBackends) {
	t.Helper()
	stop, err := Serve(t.Context(), q, ServerOptions{Held: signedasktest.Uncounted, Incarnation: bootOf(name), Local: local, Envelopes: fleetEnvelopes})
	if err != nil {
		t.Fatalf("serve %s: %v", name, err)
	}
	t.Cleanup(func() { _ = stop(context.Background()) })
}

// logbook is one data node's executor log for the crossing case: reads answer
// rows built from what they were asked, writes record their call and input, and
// a few inputs answer the refusals a caller branches on.
type logbook struct {
	mu       sync.Mutex
	heard    []string
	calls    []executordomain.Call
	begun    []executordomain.NewBegin
	captured []executordomain.NewCapture
	ended    []executordomain.NewEnd
	turns    []executordomain.HarnessTurn
	writes   []string
	floors   []statelog.Position
	sealed   secrets.KeyCounts
	boxes    []executordomain.NewBoxArchive
}

func (l *logbook) For(context.Context, string) (Backend, bool) {
	return Backend{
		Executor: ExecutorHalf{Reader: l, Writer: l, Evicted: l.Evicted},
		Reached: func(_ context.Context, at statelog.Position) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.floors = append(l.floors, at)
			return nil
		},
	}, true
}

// asked records a read and the level it crossed at.
func (l *logbook) asked(op string, fresh statelog.Freshness) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.heard = append(l.heard, op+":"+string(fresh.Level))
}

// wrote records a write and answers it applied, at one fixed position, so the
// same write answers the same wherever it is asked from.
func (l *logbook) wrote(op string, c executordomain.Call) statelog.Result {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writes = append(l.writes, op)
	l.calls = append(l.calls, c)
	return statelog.Result{Outcome: statelog.OutcomeApplied, OpID: c.OpID, Position: atLog(10)}
}

// headSight is a next turn's bound with every field set.
var headSight = executordomain.HeadSight{Emails: sightOf,
	WorksFor: executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "dana"},
	CameWith: executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, WordsOf: sightOf.Conversation}}

// meetsAsk is what a meet asks of a seat's sessions, with every field set.
var meetsAsk = executordomain.SessionsForAsk{Handle: "swe", Item: "worklet:task/7", Limit: 5,
	Sight: executordomain.MeetSight{Own: conversation, There: executordomain.HeadSight{Emails: sightOf,
		WorksFor: executorkeep.WorkedFor{Kind: executorkeep.WorkedForCredential, Name: "ada"},
		CameWith: executorkeep.WorkedFor{Kind: executorkeep.WorkedForCredential}}, Elsewhere: headSight},
	Works: executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "dana", WordsOf: sightOf.Conversation}}

func (l *logbook) SeenHead(ctx context.Context, handle, conversationKey string, seen executordomain.HeadSight,
	fresh statelog.Freshness) (executordomain.Head, error) {
	if seen != headSight {
		return executordomain.Head{}, fmt.Errorf("asked by %+v, want %+v", seen, headSight)
	}
	head, err := l.Head(ctx, handle, conversationKey, fresh)
	head.EndingsOmitted = 7
	return head, err
}

func (l *logbook) Head(_ context.Context, handle, conversationKey string,
	fresh statelog.Freshness) (executordomain.Head, error) {
	l.asked("head", fresh)
	head, ended := sessionOf(handle, liveTurn, conversationKey), sessionOf(handle, endedTurn, conversationKey)
	return executordomain.Head{Session: &head, Endings: []executordomain.Session{ended}, EndingsOmitted: 2,
		Siblings: []executordomain.Session{ended}, SiblingsOmitted: 1, Position: atLog(9)}, nil
}

// searchedWithin is the window every case asks for past sessions within, to the
// nanosecond, so a wire that rounds it answers another question.
var searchedWithin = executorkeep.SearchedKept{After: time.Date(2026, 12, 10, 7, 30, 0, 123456789, time.UTC),
	Before: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)}

func (l *logbook) Searched(_ context.Context, handle, conversationKey, harness string,
	kept executorkeep.SearchedKept, sight executorkeep.EmailSight,
	fresh statelog.Freshness) (executordomain.SearchedHeads, error) {
	l.asked("searched", fresh)
	if kept != searchedWithin || sight != sightOf {
		return executordomain.SearchedHeads{}, fmt.Errorf("asked within %+v by %+v, want %+v by %+v", kept, sight,
			searchedWithin, sightOf)
	}
	s := sessionOf(handle, endedTurn, conversationKey+"/other")
	s.Harness = harness
	return executordomain.SearchedHeads{Sessions: []executordomain.Session{s}, Cut: []string{liveTurn},
		CutUnread: 3}, nil
}

func (l *logbook) EndedSince(_ context.Context, ask executordomain.EndedSinceAsk,
	fresh statelog.Freshness) (executordomain.EndedSince, error) {
	l.asked("ended_since", fresh)
	if want := endedSinceOf(); !reflect.DeepEqual(ask, want) {
		return executordomain.EndedSince{}, fmt.Errorf("asked %+v, want %+v", ask, want)
	}
	return executordomain.EndedSince{Turns: []executordomain.Session{sessionOf(ask.Handle, endedTurn,
		ask.ConversationKey)}, Total: 9, Unbriefed: 2, Position: atLog(8)}, nil
}

func (l *logbook) Session(_ context.Context, handle, turn string,
	fresh statelog.Freshness) (executordomain.SessionRead, error) {
	l.asked("session", fresh)
	if turn == endedTurn {
		return executordomain.SessionRead{}, fmt.Errorf("%w: %s's turn %s", executordomain.ErrNotFound,
			handle, turn)
	}
	return executordomain.SessionRead{Session: sessionOf(handle, turn, conversation), Head: endedTurn,
		Position: atLog(7), Complete: true}, nil
}

// SeenSession, SeenSessions and SessionsFor answer as a person's reads do, and refuse a bound that is not the case's.
func (l *logbook) SeenSession(ctx context.Context, handle, turn string, sight executorkeep.EmailSight,
	fresh statelog.Freshness) (executordomain.SessionRead, error) {
	if sight != sightOf {
		return executordomain.SessionRead{}, fmt.Errorf("asked by %+v, want %+v", sight, sightOf)
	}
	read, err := l.Session(ctx, handle, turn, fresh)
	read.Session.AskExcerpt = "seen"
	return read, err
}

func (l *logbook) SeenSessions(ctx context.Context, handle, cursor string, limit int, sight executorkeep.EmailSight,
	fresh statelog.Freshness) (executordomain.Page, error) {
	if sight != sightOf {
		return executordomain.Page{}, fmt.Errorf("asked by %+v, want %+v", sight, sightOf)
	}
	page, err := l.Sessions(ctx, handle, cursor, limit, fresh)
	page.Next = "seen/" + page.Next
	return page, err
}

func (l *logbook) SessionsFor(_ context.Context, ask executordomain.SessionsForAsk,
	fresh statelog.Freshness) ([]executordomain.Session, error) {
	l.asked("sessions_for", fresh)
	if ask != meetsAsk {
		return nil, fmt.Errorf("asked for %+v, want %+v", ask, meetsAsk)
	}
	return []executordomain.Session{sessionOf(ask.Handle, liveTurn, conversation), sessionOf(ask.Handle, endedTurn, conversation)}, nil
}

func (l *logbook) Sessions(_ context.Context, handle, cursor string, limit int,
	fresh statelog.Freshness) (executordomain.Page, error) {
	l.asked("sessions", fresh)
	return executordomain.Page{Sessions: []executordomain.Session{sessionOf(handle, liveTurn, conversation)},
		Heads: map[string]string{conversation: endedTurn},
		Next:  fmt.Sprintf("%s+%d", cursor, limit), Position: atLog(8), Complete: true}, nil
}

// Search answers a page of one hit built from what it was asked: the query in
// its snippet, the cursor and the limit in its next cursor.
func (l *logbook) Search(_ context.Context, handle string, ask executordomain.SessionSearch,
	fresh statelog.Freshness) (executordomain.SearchPage, error) {
	l.asked("search", fresh)
	if ask.Query == "" {
		return executordomain.SearchPage{}, fmt.Errorf("%w: the query holds no word", executordomain.ErrInvalid)
	}
	if ask.Sight != sightOf {
		return executordomain.SearchPage{}, fmt.Errorf("asked by %+v, want %+v", ask.Sight, sightOf)
	}
	return executordomain.SearchPage{
		Hits: []executordomain.SearchHit{{Session: sessionOf(handle, liveTurn, conversation),
			Matched: []executordomain.SearchField{executordomain.SearchAsked}, Snippet: ask.Query}},
		Next:    fmt.Sprintf("%s+%d", ask.Cursor, ask.Limit),
		Scanned: 7, Exhausted: true, Position: atLog(6), Complete: true,
	}, nil
}

func (l *logbook) Expired(_ context.Context, cutoff time.Time, limit int) ([]executordomain.Expiry, error) {
	return []executordomain.Expiry{{Handle: "swe", ConversationKey: fmt.Sprint(limit),
		Turn: endedTurn, At: cutoff}}, nil
}

func (l *logbook) Unended(_ context.Context, before time.Time, limit int) ([]executordomain.Expiry, error) {
	return []executordomain.Expiry{{Handle: "swe", ConversationKey: fmt.Sprint(limit),
		Turn: liveTurn, At: before}}, nil
}

func (l *logbook) HandlesPage(ctx context.Context, _ string,
	fresh statelog.Freshness) (executordomain.HandlesPage, error) {
	handles, err := l.Handles(ctx, fresh)
	return executordomain.HandlesPage{Handles: handles}, err
}

func (l *logbook) Handles(_ context.Context, fresh statelog.Freshness) ([]string, error) {
	l.asked("handles", fresh)
	if fresh.Level == statelog.ReadStale {
		return nil, fmt.Errorf("%w: list the seats holding sessions", executordomain.ErrIncomplete)
	}
	return []string{"cto", "swe"}, nil
}

// heldSession is the one session id the logbook's rows name.
const heldSession = "session_0b9c1d3e-5f70-4a8b-9c1d-2e3f4a5b6c7d"

func (l *logbook) SessionHeld(_ context.Context, sessionID string, fresh statelog.Freshness) (bool, error) {
	l.asked("session_held", fresh)
	return sessionID == heldSession, nil
}

func (l *logbook) SealedKeys(context.Context) (executordomain.SealedCount, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return executordomain.SealedCount{Values: maps.Clone(l.sealed)}, nil
}

// boxKey is the object every case's sealed box names, minted once for
// [sessionKey]'s reason.
var boxKey = objstore.KeyAt(crossedAt)

// memoryLaunch is the digest every case's sealed box names of its last
// launch's memory record.
const memoryLaunch = "5160bd218fe70bef87f3d0d7921cfeff02a4aff0c26e5ed115e46bdb2ed58cf6"

// boxOf is the sealed box handle's turn left, with every field set.
func boxOf(handle, turn string) executorkeep.BoxArchiveRow {
	object := objstore.Object{Key: boxKey, Hash: objstore.HashOf([]byte("box/" + turn)), Size: 1 << 20}
	return executorkeep.BoxArchiveRow{Handle: handle, Turn: turn, ConversationKey: conversation,
		Object: object, Base: executorkeep.BoxBaseDelta, BaseKey: "home-1", ImageID: "sha256:img",
		Harness: "claude-code", Cell: "container", Setup: "setup-1", BoxSince: crossedAt,
		MadeAt: crossedAt.Add(time.Hour), LeftOut: []string{".config/tool/token"}, LeftOutMore: 2,
		MemoryLaunch: memoryLaunch, TakenBy: liveTurn, Tries: 2, Version: 7}
}

func (l *logbook) BoxArchive(_ context.Context, handle, turn string,
	fresh statelog.Freshness) (executorkeep.BoxArchiveRow, error) {
	l.asked("box_archive", fresh)
	if turn == liveTurn {
		return executorkeep.BoxArchiveRow{}, fmt.Errorf("%w: %s's box archive of turn %s",
			executordomain.ErrNotFound, handle, turn)
	}
	return boxOf(handle, turn), nil
}

// BoxNaming answers that the row's name landed only where it is boxOf's own, whole.
func (l *logbook) BoxNaming(_ context.Context, row executorkeep.BoxArchiveRow) (executorkeep.BoxNaming, error) {
	if row.Turn == liveTurn {
		return "", fmt.Errorf("%w: what came of naming it", executordomain.ErrIncomplete)
	}
	if !reflect.DeepEqual(row, boxOf(row.Handle, row.Turn)) {
		return executorkeep.BoxNamingMoot, nil
	}
	return executorkeep.BoxNamingPassed, nil
}

// Evicted answers two nodes, the last one first.
func (l *logbook) Evicted(context.Context) ([]string, error) {
	return []string{"node-c", "node-a"}, nil
}

func (l *logbook) AgedBoxArchives(_ context.Context, before time.Time,
	limit int) ([]executorkeep.BoxArchiveRow, error) {
	box := boxOf("swe", endedTurn)
	box.BoxSince, box.ConversationKey = before, fmt.Sprint(limit)
	return []executorkeep.BoxArchiveRow{box}, nil
}

func (l *logbook) NameBoxArchive(_ context.Context, c executordomain.Call,
	n executordomain.NewBoxArchive) (statelog.Result, error) {
	if n.Turn == liveTurn {
		return statelog.Result{}, fmt.Errorf("%w: %s's turn %s keeps no session", executordomain.ErrNotFound,
			n.Handle, n.Turn)
	}
	res := l.wrote("name_box", c)
	l.mu.Lock()
	l.boxes = append(l.boxes, n)
	l.mu.Unlock()
	return res, nil
}

func (l *logbook) TakeBoxArchive(_ context.Context, c executordomain.Call,
	t executordomain.BoxTaker) (statelog.Result, error) {
	if t.By == endedTurn {
		return statelog.Result{}, fmt.Errorf("%w: %s's box of turn %s", executordomain.ErrBoxArchiveTaken,
			t.Handle, t.Turn)
	}
	return l.wrote(fmt.Sprintf("take_box:%+v", t), c), nil
}

func (l *logbook) ReturnBoxArchive(_ context.Context, c executordomain.Call,
	t executordomain.BoxTaker) (statelog.Result, error) {
	return l.wrote(fmt.Sprintf("return_box:%+v", t), c), nil
}

func (l *logbook) ResetPlans(_ context.Context, c executordomain.Call, handle, conversationKey,
	turn string) (executordomain.PlanResetResult, error) {
	if turn == liveTurn {
		return executordomain.PlanResetResult{}, fmt.Errorf("%w: %s's turn %s", executordomain.ErrNotFound,
			handle, turn)
	}
	res := l.wrote(fmt.Sprintf("reset_plans:%s:%s:%s:%s:%s", handle, conversationKey, turn, c.By.Kind, c.By.Name), c)
	return executordomain.PlanResetResult{Result: res, Recorded: true, Reset: executordomain.PlanReset{
		Position: res.Position, ByKind: string(c.By.Kind), By: c.By.Name, At: crossedAt}}, nil
}

// followUpID is the follow-up every case names.
var followUpID = uuid.MustParse("0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c70")

// followUpOf is a pending follow-up of handle's, with every field set.
func followUpOf(handle string) executordomain.FollowUp {
	return executordomain.FollowUp{ID: followUpID, Handle: handle, Turn: endedTurn, ConversationKey: conversation,
		Task: "Check the deploy.", At: crossedAt.Add(time.Hour), Cron: "0 9 * * *", Timezone: "Europe/Paris",
		Until: crossedAt.Add(48 * time.Hour), WorkingFor: &types.WorkingFor{Kind: types.WorkingForCredential,
			Seat: "ci", Login: "ci-bot", Apps: []iam.Grant{"github"}, Grants: &[]iam.Grant{"github"},
			WordsOf: types.WordsUntold},
		WorkItem: &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"},
		Asked:    types.Asked{Order: "ada, in chat: Ask Tom.", Proposed: "Shall I ask Tom?"},
		Emails:   executorkeep.EmailOfMany,
		ByKind:   string(iam.ActorAgent), By: handle, ScheduledAt: crossedAt, Position: atLog(8),
		Next: crossedAt.Add(2 * time.Hour), LastFire: crossedAt.Add(time.Minute), LastLabel: "20231114T2214Z"}
}

func (l *logbook) FollowUps(_ context.Context, handle string,
	fresh statelog.Freshness) ([]executordomain.FollowUp, error) {
	l.asked("followups", fresh)
	return []executordomain.FollowUp{followUpOf(handle)}, nil
}

func (l *logbook) FollowUpsWorkingFor(_ context.Context, seat, cursor string,
	fresh statelog.Freshness) (executordomain.FollowUpsPage, error) {
	l.asked("followups_working_for", fresh)
	f := followUpOf(cursor)
	f.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat, Grants: &[]iam.Grant{"github"}}
	return executordomain.FollowUpsPage{FollowUps: []executordomain.FollowUp{f}, Next: "next/" + seat}, nil
}

func (l *logbook) DueFollowUps(_ context.Context, at time.Time,
	after executordomain.FollowUpCursor) ([]executordomain.FollowUp, error) {
	f := followUpOf(after.Handle)
	f.Next, f.LastFire = at, after.Next
	return []executordomain.FollowUp{f}, nil
}

func (l *logbook) SetFollowUp(_ context.Context, c executordomain.Call,
	n executordomain.NewFollowUp) (executordomain.FollowUpResult, error) {
	if n.Task == "" {
		return executordomain.FollowUpResult{}, fmt.Errorf("%w: task is blank", executordomain.ErrInvalid)
	}
	res := l.wrote(fmt.Sprintf("set_followup:%s:%s:%s:%s", n.Handle, n.ID, c.By.Kind, c.By.Name), c)
	f := followUpOf(n.Handle)
	f.Position = res.Position
	return executordomain.FollowUpResult{Result: res, FollowUp: f, Recorded: true}, nil
}

func (l *logbook) CancelFollowUp(_ context.Context, c executordomain.Call, handle string,
	id uuid.UUID) (statelog.Result, error) {
	if id != followUpID {
		return statelog.Result{}, fmt.Errorf("%w: %s's follow-up %s", executordomain.ErrNotFound, handle, id)
	}
	return l.wrote(fmt.Sprintf("cancel_followup:%s:%s:%s:%s", handle, id, c.By.Kind, c.By.Name), c), nil
}

func (l *logbook) FollowUpFired(_ context.Context, c executordomain.Call, handle string, id uuid.UUID,
	fire time.Time, label string) (statelog.Result, error) {
	return l.wrote(fmt.Sprintf("followup_fired:%s:%s:%s:%s", handle, id, fire.Format(time.RFC3339), label), c), nil
}

func (l *logbook) ReleaseBoxArchive(_ context.Context, c executordomain.Call, handle, conversationKey,
	turn, holder string, object objstore.Key, reason executorkeep.BoxRelease) (statelog.Result, error) {
	return l.wrote(fmt.Sprintf("release_box:%s:%s:%s:%s:%s:%s", handle, conversationKey, turn, holder, object, reason),
		c), nil
}

func (l *logbook) Begin(_ context.Context, c executordomain.Call,
	n executordomain.NewBegin) (executordomain.BeginResult, error) {
	if n.Turn == endedTurn {
		return executordomain.BeginResult{}, fmt.Errorf("%w: %s's turn %s", executordomain.ErrTurnEnded,
			n.Handle, n.Turn)
	}
	res := l.wrote("begin", c)
	l.mu.Lock()
	l.begun = append(l.begun, n)
	l.mu.Unlock()
	return executordomain.BeginResult{Result: res, Held: true}, nil
}

func (l *logbook) Capture(_ context.Context, c executordomain.Call,
	n executordomain.NewCapture) (executordomain.CaptureResult, error) {
	if n.Turn == endedTurn {
		return executordomain.CaptureResult{}, fmt.Errorf("%w: %s's turn %s", executordomain.ErrTurnEnded,
			n.Handle, n.Turn)
	}
	res := l.wrote("capture", c)
	l.mu.Lock()
	l.captured = append(l.captured, n)
	l.mu.Unlock()
	return executordomain.CaptureResult{Result: res, Recorded: true}, nil
}

func (l *logbook) End(_ context.Context, c executordomain.Call,
	n executordomain.NewEnd) (statelog.Result, error) {
	res := l.wrote("end", c)
	l.mu.Lock()
	l.ended = append(l.ended, n)
	l.mu.Unlock()
	return res, nil
}

func (l *logbook) EndLost(_ context.Context, c executordomain.Call, handle, conversationKey, turn string,
	before time.Time) (statelog.Result, error) {
	return l.wrote(fmt.Sprintf("end_lost:%s:%s:%s:%s", handle, conversationKey, turn,
		before.Format(time.RFC3339)), c), nil
}

func (l *logbook) DeleteExpired(_ context.Context, c executordomain.Call, handle, conversationKey,
	turn string, cutoff time.Time) (statelog.Result, error) {
	if turn == liveTurn {
		return statelog.Result{}, fmt.Errorf("%w: %s's turn %s was captured after it was listed",
			executordomain.ErrNotDue, handle, turn)
	}
	return l.wrote(fmt.Sprintf("delete_expired:%s:%s:%s:%s", handle, conversationKey, turn,
		cutoff.Format(time.RFC3339)), c), nil
}

func (l *logbook) ExpireRemoval(_ context.Context, c executordomain.Call, handle string,
	cutoff time.Time) (statelog.Result, error) {
	return l.wrote(fmt.Sprintf("expire_removal:%s:%s", handle, cutoff.Format(time.RFC3339)), c), nil
}

func (l *logbook) DeleteSeat(_ context.Context, c executordomain.Call, handle string) (statelog.Result, error) {
	return l.wrote("delete_seat:"+handle, c), nil
}

// harnessProvenance is a turn's provenance with every field set.
func harnessProvenance() executorkeep.TurnProvenance {
	return executorkeep.TurnProvenance{Turn: liveTurn, MoreAuthors: 1, Outside: true, Web: true,
		Authors: []executorkeep.EntryAuthor{{Kind: iam.ActorHuman, Seat: "cto"}}}
}

// harnessLeftOuts is what an apply left out, a file named, its every field set, and one
// counted.
func harnessLeftOuts() executorkeep.LeftOuts {
	return executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "memory/big.md",
		Why: executorkeep.LeftStoreRefused, Size: 8 << 10, Config: true, Entry: "env.NODE_ENV"}}, More: 1}
}

// harnessFileOf is one harness file with every field set, so a field the
// router drops shows as zero.
func harnessFileOf(handle, harness, path string) executordomain.HarnessFile {
	prov := harnessProvenance()
	return executordomain.HarnessFile{Handle: handle, Harness: harness, Path: path,
		Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(), Digest: "digest-1", Size: 5,
		Executable: true, Unloaded: true, Binary: true, KeptBytes: 7, Inline: true, Content: "notes",
		Object:     objstore.Object{Key: sessionKey, Hash: objstore.HashOf([]byte(path)), Size: 9},
		ContentKey: "k1", WrittenBy: "engine", WrittenAt: crossedAt,
		Entries: []executordomain.HarnessEntry{{Key: "memory/a.md", Turn: liveTurn, Provenance: &prov}}}
}

// harnessSetOf is one harness's set with every field set.
func harnessSetOf(handle, harness string) executordomain.HarnessSet {
	return executordomain.HarnessSet{Handle: handle, Harness: harness, Version: "1.5",
		Files:    []executordomain.HarnessFile{harnessFileOf(handle, harness, "MEMORY.md")},
		LeftOuts: []executordomain.HarnessLeftOut{{Turn: liveTurn, At: crossedAt, LeftOuts: harnessLeftOuts()}},
		Unmerged: []executordomain.HarnessUnmerged{unmergedOf("memory/a.md", "d1")}}
}

// harnessTurnOf is a turn's capture with every field set: its one change
// carries its content inline and in an object at once, which no writer takes
// and the router carries all the same.
func harnessTurnOf(harness string) executordomain.HarnessTurn {
	captured := "- memory/a.md a\n- memory/b.md b\n"
	base := executorkeep.BaseOf(executorkeep.WholeFile, "- memory/a.md a\n")
	base.Unsplit, base.Executable = true, true
	base.Entries = []executorkeep.EntryDigest{{Key: "dirtyMutations",
		Digest: executorkeep.FileDigest(`  "dirtyMutations": 2`), Text: `  "dirtyMutations": 2`}}
	sealed := executorkeep.SealedObject{Object: objstore.Object{Key: sessionKey,
		Hash: objstore.HashOf([]byte(captured)), Size: int64(len(captured))}, ContentKey: "k1"}
	return executordomain.HarnessTurn{Handle: "swe", Harness: harness, Provenance: harnessProvenance(),
		Files: []executorkeep.FileChange{{Path: "MEMORY.md", Kind: executorkeep.FileMemory,
			Format: executorkeep.WholeFile.Name(), Base: &base, Digest: executorkeep.FileDigest(captured),
			Size: int64(len(captured)), Executable: true, Captured: &captured, Object: &sealed,
			Unloaded: true, Binary: true, StateFile: true}},
		LeftOut: harnessLeftOuts(),
		Beside:  map[string]string{"skills/deploy/SKILL.md": executorkeep.FileDigest(captured)},
		Together: []executorkeep.Together{{Path: "memory.sqlite", Digest: executorkeep.FileDigest(captured),
			With: []string{"summaries"}, Again: []string{"summaries"}}},
		SetAt: 7, Open: []string{"MEMORY.md"},
		Job: &executordomain.HarnessJob{Launch: "l1", Running: true, Waits: true, Deleted: map[string]int64{"MEMORY.md": 6},
			Handed: map[string]executordomain.HandedText{"MEMORY.md": {Digest: executorkeep.FileDigest(captured), Merged: true}},
			Past:   []executordomain.HarnessUnmergedText{{Path: "MEMORY.md", Digest: "d1"}}},
		Unless: "op-final", FiledAt: time.Unix(1_700_000_000, 0).UTC()}
}

func (l *logbook) HarnessSet(_ context.Context, handle, harness string,
	fresh statelog.Freshness) (executordomain.HarnessRead, error) {
	l.asked("harness_set", fresh)
	return executordomain.HarnessRead{Set: harnessSetOf(handle, harness), Position: atLog(5), Complete: true}, nil
}

func (l *logbook) HarnessInstants(_ context.Context, _, _ string, fresh statelog.Freshness) (
	executordomain.HarnessInstants, error) {
	l.asked("harness_instants", fresh)
	at := time.Unix(1_700_000_000, 0).UTC()
	return executordomain.HarnessInstants{Version: "1.5", Files: map[string]time.Time{"MEMORY.md": at},
		Turns: map[string]time.Time{endedTurn: at}, Lost: map[string]time.Time{"gone.md": at}, Deletes: map[string]int64{"gone.md": 5}, SeatRemovedAt: at, Complete: true}, nil
}

func (l *logbook) HarnessSets(_ context.Context, handle, after string,
	fresh statelog.Freshness) (executordomain.HarnessPage, error) {
	l.asked("harness_sets", fresh)
	return executordomain.HarnessPage{Sets: []executordomain.HarnessSet{harnessSetOf(handle, "claude-code")},
		Next: after + "+1"}, nil
}

func (l *logbook) HarnessFile(_ context.Context, handle, harness, path string,
	fresh statelog.Freshness) (executordomain.HarnessFile, error) {
	l.asked("harness_file", fresh)
	if path == "gone.md" {
		return executordomain.HarnessFile{}, fmt.Errorf("%w: %s's %s file %s", executordomain.ErrNotFound,
			handle, harness, path)
	}
	return harnessFileOf(handle, harness, path), nil
}

func (l *logbook) HarnessOpen(_ context.Context, _, harness string, fresh statelog.Freshness) (
	executordomain.HarnessOpenTexts, error) {
	l.asked("harness_open", fresh)
	return executordomain.HarnessOpenTexts{Texts: []executordomain.HarnessUnmerged{{Path: harness + ".md",
		Kind: executorkeep.FileMemory, Digest: "d1", Size: 4, Content: "text", Turn: "t1", KeptAt: time.Unix(1, 0).UTC(),
		Provenance: &executorkeep.TurnProvenance{Turn: "t1"}, Shown: 1}}, Complete: true}, nil
}

func (l *logbook) HarnessSaved(_ context.Context, _, _, launch string, fresh statelog.Freshness) (
	executordomain.HarnessSavedCopies, error) {
	l.asked("harness_saved", fresh)
	base := *harnessTurnOf("claude-code").Files[0].Base
	return executordomain.HarnessSavedCopies{Files: map[string]executordomain.HarnessSavedFile{
		launch + ".md": {Path: launch + ".md", Base: &base, Stored: "d1", Refused: "d2", Unkept: true, Given: true}}, Complete: true}, nil
}

func (l *logbook) HarnessUnmerged(_ context.Context, handle, harness, path, digest string,
	fresh statelog.Freshness) (executordomain.HarnessUnmerged, error) {
	l.asked("harness_unmerged", fresh)
	if digest == "gone" {
		return executordomain.HarnessUnmerged{}, fmt.Errorf("%w: %s's %s text %s", executordomain.ErrNotFound,
			handle, harness, digest)
	}
	return unmergedOf(path, digest), nil
}

// unmergedOf is a text no run has merged, every field of it set.
func unmergedOf(path, digest string) executordomain.HarnessUnmerged {
	f := harnessFileOf("swe", "claude-code", path)
	return executordomain.HarnessUnmerged{Path: path, Kind: f.Kind, Digest: digest, Size: 9, Content: "one run's",
		Turn: endedTurn, Provenance: &executorkeep.TurnProvenance{Turn: endedTurn, Outside: true}, KeptAt: f.WrittenAt}
}

// harnessWrote records a harness write and answers it recorded, with what an
// apply left out.
func (l *logbook) harnessWrote(op string, c executordomain.Call) executordomain.HarnessResult {
	return executordomain.HarnessResult{Result: l.wrote(op, c), LeftOut: harnessLeftOuts(), Recorded: true,
		RecordsKept: []string{"skills/.usage.json"}, Yielded: true, Standing: []executordomain.HarnessStanding{
			{Path: "memory/a.md", Wrote: "d1", Stored: "d2", Content: "- [A](a.md)\n", Deleted: 9, NoRoom: true, Lines: true}}}
}

func (l *logbook) ApplyHarnessTurn(_ context.Context, c executordomain.Call,
	t executordomain.HarnessTurn) (executordomain.HarnessResult, error) {
	if t.Harness == "objectless" {
		return executordomain.HarnessResult{}, executordomain.ErrNoObjects
	}
	res := l.harnessWrote("apply_harness_turn", c)
	l.mu.Lock()
	l.turns = append(l.turns, t)
	l.mu.Unlock()
	return res, nil
}

func (l *logbook) RemoveHarnessFile(_ context.Context, c executordomain.Call,
	handle, harness, path string, with []string) (executordomain.HarnessResult, error) {
	return l.harnessWrote(fmt.Sprintf("remove_harness_file:%s:%s:%s:%s", handle, harness, path, strings.Join(with, "+")), c), nil
}

func (l *logbook) RemoveHarnessEntry(_ context.Context, c executordomain.Call,
	handle, harness, path, key string) (executordomain.HarnessResult, error) {
	return l.harnessWrote(fmt.Sprintf("remove_harness_entry:%s:%s:%s:%s", handle, harness, path, key), c), nil
}

func (l *logbook) RemoveHarnessUnmerged(_ context.Context, c executordomain.Call,
	handle, harness, path, digest string) (executordomain.HarnessResult, error) {
	return l.harnessWrote(fmt.Sprintf("remove_harness_unmerged:%s:%s:%s:%s", handle, harness, path, digest), c), nil
}

// EVERY EXECUTOR OPERATION CROSSES WHOLE, AND A CONSUMER CANNOT TELL LOCAL FROM
// ROUTED: every argument (the engine's call included) and every answer crosses,
// each refusal keeps the identity the engine branches on, each read crosses at
// its caller's level, and a data node's own router answers the same calls
// in-process exactly as routed, an empty sealed count included, which the wire
// leaves out.
//
// Mutation: drop a field from an operation's args type (a search's query,
// cursor or limit among them), the empty-map answer from
// ExecutorReads.SealedKeys, or a sentinel from the registry, and a row goes red.
func TestEveryExecutorOperationCrossesWhole(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	book := &logbook{sealed: secrets.KeyCounts{"k0": 1, "k1": 2}}
	serveExecutor(t, f.start(t), "data-x", book)
	f.placement.set(func(p *fakePlacement) { p.nodes = []string{"data-x"} })
	// The same copy answered in-process by a data node that asks nobody
	// else: a walk that left it would find no node and fail.
	local, err := NewRouter(RouterOptions{Self: "data-self", Queue: f.start(t),
		Placement: &fakePlacement{}, Git: &fakePlacement{}, Session: NewSession(), Timing: Production(),
		Envelopes: fleetEnvelopes, Local: book})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	reads, here := f.client.ExecutorReads(), local.ExecutorReads()

	linearizable := statelog.Freshness{Level: statelog.ReadLinearizable}
	head, err := reads.Head(ctx, "swe", conversation, linearizable)
	if err != nil || head.Session == nil || len(head.Endings) != 1 || len(head.Siblings) != 1 ||
		head.Position != atLog(9) {
		t.Fatalf("head = (%+v, %v)", head, err)
	}
	whole(t, "a head", head)
	whole(t, "the head's session", *head.Session)
	whole(t, "the head's ending", *head.Session.Ending)
	whole(t, "an ending", head.Endings[0])
	hereHead, err := here.Head(ctx, "swe", conversation, linearizable)
	sameHere(t, "head", head, hereHead, err)
	whole(t, "the case's next turn", headSight)
	seenHead, err := reads.SeenHead(ctx, "swe", conversation, headSight, linearizable)
	if err != nil || seenHead.EndingsOmitted != 7 {
		t.Errorf("a next turn's read of a head = (%+v, %v), want it answered within its bound", seenHead, err)
	}
	hereSeenHead, err := here.SeenHead(ctx, "swe", conversation, headSight, linearizable)
	sameHere(t, "a next turn's read of a head", seenHead, hereSeenHead, err)

	searched, err := reads.Searched(ctx, "swe", conversation, "hermes", searchedWithin, sightOf,
		executordomain.SearchedRead())
	if err != nil || len(searched.Sessions) != 1 || searched.Sessions[0].Harness != "hermes" ||
		searched.Sessions[0].ConversationKey != conversation+"/other" ||
		!slices.Equal(searched.Cut, []string{liveTurn}) || searched.CutUnread != 3 {
		t.Fatalf("searched = (%+v, %v)", searched, err)
	}
	whole(t, "a searched session", searched.Sessions[0])
	hereSearched, err := here.Searched(ctx, "swe", conversation, "hermes", searchedWithin, sightOf,
		executordomain.SearchedRead())
	sameHere(t, "searched", searched, hereSearched, err)

	whole(t, "the case's ask for what ended", endedSinceOf())
	since, err := reads.EndedSince(ctx, endedSinceOf(), executordomain.RelaunchRead())
	if err != nil || len(since.Turns) != 1 {
		t.Fatalf("ended since = (%+v, %v)", since, err)
	}
	whole(t, "the turns ended since", since)
	whole(t, "a turn ended since", since.Turns[0])
	hereSince, err := here.EndedSince(ctx, endedSinceOf(), executordomain.RelaunchRead())
	sameHere(t, "ended since", since, hereSince, err)

	sessionLevel := statelog.Freshness{Level: statelog.ReadSession}
	row, err := reads.Session(ctx, "swe", liveTurn, sessionLevel)
	if err != nil || row.Session.Turn != liveTurn || row.Session.Handle != "swe" || row.Position != atLog(7) {
		t.Errorf("session = (%+v, %v)", row, err)
	}
	whole(t, "a session's read", row)
	whole(t, "a session", row.Session)
	if len(row.Session.Media) == 1 {
		whole(t, "a session's media", row.Session.Media[0])
	}
	hereRow, err := here.Session(ctx, "swe", liveTurn, sessionLevel)
	sameHere(t, "session", row, hereRow, err)
	if _, err := reads.Session(ctx, "swe", endedTurn, sessionLevel); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("a turn with no row crossed as %v", err)
	}

	whole(t, "the case's bound", sightOf)
	seen, err := reads.SeenSession(ctx, "swe", liveTurn, sightOf, sessionLevel)
	if err != nil || seen.Session.AskExcerpt != "seen" {
		t.Errorf("a turn's read of a session = (%+v, %v), want it answered within its bound", seen, err)
	}
	hereSeen, err := here.SeenSession(ctx, "swe", liveTurn, sightOf, sessionLevel)
	sameHere(t, "a turn's read of a session", seen, hereSeen, err)

	prefix := statelog.Freshness{Level: statelog.ReadConsistentPrefix}
	seenPage, err := reads.SeenSessions(ctx, "swe", "c", 5, sightOf, prefix)
	if err != nil || seenPage.Next != "seen/c+5" {
		t.Errorf("a turn's read of a page = (%+v, %v), want it answered within its bound", seenPage, err)
	}
	hereSeenPage, err := here.SeenSessions(ctx, "swe", "c", 5, sightOf, prefix)
	sameHere(t, "a turn's read of a page", seenPage, hereSeenPage, err)
	whole(t, "a next turn's bound", headSight)
	whole(t, "a meet's ask", meetsAsk)
	whole(t, "a meet's bound", meetsAsk.Sight)
	offered, err := reads.SessionsFor(ctx, meetsAsk, prefix)
	if err != nil || len(offered) != 2 {
		t.Errorf("the sessions a meet may be about = (%+v, %v), want its ask crossed whole", offered, err)
	}
	hereOffered, err := here.SessionsFor(ctx, meetsAsk, prefix)
	sameHere(t, "the sessions a meet may be about", offered, hereOffered, err)
	for _, none := range []executorkeep.EmailSight{{}, {Turn: liveTurn}} {
		_, one := reads.SeenSession(ctx, "swe", liveTurn, none, sessionLevel)
		_, many := reads.SeenSessions(ctx, "swe", "c", 5, none, prefix)
		_, line := reads.SeenHead(ctx, "swe", conversation, executordomain.HeadSight{Emails: none}, linearizable)
		if !errors.Is(one, executordomain.ErrInvalid) || !errors.Is(many, executordomain.ErrInvalid) ||
			!errors.Is(line, executordomain.ErrInvalid) {
			t.Errorf("a turn's read that names no bound (%+v) is answered (%v, %v, %v): on the wire it is a person's",
				none, one, many, line)
		}
	}

	page, err := reads.Sessions(ctx, "swe", "c", 5, prefix)
	if err != nil || page.Next != "c+5" || len(page.Sessions) != 1 {
		t.Errorf("sessions = (%+v, %v)", page, err)
	}
	whole(t, "a page", page)
	herePage, err := here.Sessions(ctx, "swe", "c", 5, prefix)
	sameHere(t, "sessions", page, herePage, err)

	ask := executordomain.SessionSearch{Query: "zebra deploy", Cursor: "c", Limit: 4, Sight: sightOf}
	whole(t, "the case's search", ask)
	found, err := reads.Search(ctx, "swe", ask, linearizable)
	if err != nil || len(found.Hits) != 1 || found.Hits[0].Snippet != ask.Query || found.Next != "c+4" ||
		found.Hits[0].Session.Handle != "swe" || found.Position != atLog(6) {
		t.Errorf("search = (%+v, %v)", found, err)
	}
	whole(t, "a search's page", found)
	if len(found.Hits) == 1 {
		whole(t, "a search's hit", found.Hits[0])
		whole(t, "a hit's session", found.Hits[0].Session)
	}
	hereFound, err := here.Search(ctx, "swe", ask, linearizable)
	sameHere(t, "search", found, hereFound, err)
	if _, err := reads.Search(ctx, "swe", executordomain.SessionSearch{}, linearizable); !errors.Is(err,
		executordomain.ErrInvalid) {
		t.Errorf("a search the domain refused crossed as %v", err)
	}

	expired, err := reads.Expired(ctx, crossedAt, 7)
	if err != nil || len(expired) != 1 || !expired[0].At.Equal(crossedAt) ||
		expired[0].ConversationKey != "7" || expired[0].Turn != endedTurn {
		t.Errorf("expired = (%+v, %v)", expired, err)
	}
	hereExpired, err := here.Expired(ctx, crossedAt, 7)
	sameHere(t, "expired", expired, hereExpired, err)

	unended, err := reads.Unended(ctx, crossedAt, 3)
	if err != nil || len(unended) != 1 || !unended[0].At.Equal(crossedAt) ||
		unended[0].ConversationKey != "3" || unended[0].Turn != liveTurn {
		t.Errorf("unended = (%+v, %v)", unended, err)
	}
	hereUnended, err := here.Unended(ctx, crossedAt, 3)
	sameHere(t, "unended", unended, hereUnended, err)

	handles, err := reads.Handles(ctx, linearizable)
	if err != nil || !slices.Equal(handles, []string{"cto", "swe"}) {
		t.Errorf("handles = (%v, %v)", handles, err)
	}
	if _, err := reads.Handles(ctx, statelog.Freshness{Level: statelog.ReadStale}); !errors.Is(err,
		executordomain.ErrIncomplete) {
		t.Errorf("a listing a node cannot answer whole crossed as %v, which a retirement would "+
			"read as a shorter list", err)
	}

	for id, want := range map[string]bool{heldSession: true, "session_7d6c5b4a-3f2e-4d1c-8b9a-07f5e3d1c9b0": false} {
		if held, err := reads.SessionHeld(ctx, id, linearizable); err != nil || held != want {
			t.Errorf("session %s held = (%v, %v), want %v", id, held, err, want)
		}
	}

	count, err := reads.SealedKeys(ctx)
	if err != nil || count.Values["k0"] != 1 || count.Values["k1"] != 2 || count.Outside("k1") != 1 {
		t.Errorf("sealed keys = (%+v, %v)", count, err)
	}
	book.mu.Lock()
	book.sealed = secrets.KeyCounts{}
	book.mu.Unlock()
	none, err := reads.SealedKeys(ctx)
	if err != nil || none.Values == nil || len(none.Values) != 0 {
		t.Errorf("an empty count crossed as (%+v, %v), want an empty map as the domain answers it", none, err)
	}
	hereNone, err := here.SealedKeys(ctx)
	sameHere(t, "an empty count", none, hereNone, err)

	set, err := reads.HarnessSet(ctx, "swe", "claude-code", linearizable)
	if err != nil || set.Position != atLog(5) || len(set.Set.Files) != 1 || len(set.Set.LeftOuts) != 1 {
		t.Fatalf("harness set = (%+v, %v)", set, err)
	}
	whole(t, "a harness set's read", set)
	whole(t, "a harness set", set.Set)
	whole(t, "what a set's take left out", set.Set.LeftOuts[0])
	whole(t, "a left-out list", set.Set.LeftOuts[0].LeftOuts)
	whole(t, "a left-out file", set.Set.LeftOuts[0].Files[0])
	setFile := set.Set.Files[0]
	whole(t, "a harness file", setFile)
	whole(t, "a harness file's object", setFile.Object)
	whole(t, "a harness entry", setFile.Entries[0])
	whole(t, "an entry's provenance", *setFile.Entries[0].Provenance)
	whole(t, "a provenance's author", setFile.Entries[0].Provenance.Authors[0])
	hereSet, err := here.HarnessSet(ctx, "swe", "claude-code", linearizable)
	sameHere(t, "harness set", set, hereSet, err)

	instants, err := reads.HarnessInstants(ctx, "swe", "claude-code", linearizable)
	if err != nil {
		t.Errorf("harness instants = (%+v, %v)", instants, err)
	}
	whole(t, "a harness set's instants", instants)
	hereInstants, err := here.HarnessInstants(ctx, "swe", "claude-code", linearizable)
	sameHere(t, "harness instants", instants, hereInstants, err)

	sets, err := reads.HarnessSets(ctx, "swe", "codex", linearizable)
	if err != nil || sets.Next != "codex+1" || len(sets.Sets) != 1 {
		t.Errorf("harness sets = (%+v, %v)", sets, err)
	}
	whole(t, "a page of harness sets", sets)
	hereSets, err := here.HarnessSets(ctx, "swe", "codex", linearizable)
	sameHere(t, "harness sets", sets, hereSets, err)

	file, err := reads.HarnessFile(ctx, "swe", "claude-code", "memory/a.md", linearizable)
	if err != nil || file.Path != "memory/a.md" || file.Harness != "claude-code" {
		t.Errorf("harness file = (%+v, %v)", file, err)
	}
	whole(t, "a harness file read alone", file)
	hereFile, err := here.HarnessFile(ctx, "swe", "claude-code", "memory/a.md", linearizable)
	sameHere(t, "harness file", file, hereFile, err)
	if _, err := reads.HarnessFile(ctx, "swe", "claude-code", "gone.md", linearizable); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("a harness file the set does not hold crossed as %v", err)
	}

	open, err := reads.HarnessOpen(ctx, "swe", "claude-code", linearizable)
	if err != nil || len(open.Texts) != 1 || open.Texts[0].Content != "text" {
		t.Errorf("the texts a launch shows = (%+v, %v)", open, err)
	}
	whole(t, "the texts a launch shows", open)
	hereOpen, err := here.HarnessOpen(ctx, "swe", "claude-code", linearizable)
	sameHere(t, "the texts a launch shows", open, hereOpen, err)

	saved, err := reads.HarnessSaved(ctx, "swe", "claude-code", "l1", linearizable)
	if err != nil || saved.Files["l1.md"].Base == nil {
		t.Errorf("a job's saved copies = (%+v, %v)", saved, err)
	}
	whole(t, "a job's saved copies", saved)
	whole(t, "a saved copy", saved.Files["l1.md"])
	hereSaved, err := here.HarnessSaved(ctx, "swe", "claude-code", "l1", linearizable)
	sameHere(t, "a job's saved copies", saved, hereSaved, err)

	unmerged, err := reads.HarnessUnmerged(ctx, "swe", "claude-code", "memory/a.md", "d1", linearizable)
	if err != nil || !reflect.DeepEqual(unmerged, unmergedOf("memory/a.md", "d1")) {
		t.Errorf("unmerged text = (%+v, %v)", unmerged, err)
	}
	hereUnmerged, err := here.HarnessUnmerged(ctx, "swe", "claude-code", "memory/a.md", "d1", linearizable)
	sameHere(t, "unmerged text", unmerged, hereUnmerged, err)
	if _, err := reads.HarnessUnmerged(ctx, "swe", "claude-code", "memory/a.md", "gone", linearizable); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("an unmerged text the set does not keep crossed as %v", err)
	}

	box, err := reads.BoxArchive(ctx, "swe", endedTurn, linearizable)
	if err != nil || !reflect.DeepEqual(box, boxOf("swe", endedTurn)) {
		t.Errorf("box archive = (%+v, %v)", box, err)
	}
	whole(t, "a box archive", box)
	hereBox, err := here.BoxArchive(ctx, "swe", endedTurn, linearizable)
	sameHere(t, "box archive", box, hereBox, err)
	if _, err := reads.BoxArchive(ctx, "swe", liveTurn, linearizable); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("a turn with no box crossed as %v", err)
	}
	naming, err := reads.BoxNaming(ctx, boxOf("swe", endedTurn))
	if err != nil || naming != executorkeep.BoxNamingPassed {
		t.Errorf("a box's naming = (%q, %v)", naming, err)
	}
	hereNaming, err := here.BoxNaming(ctx, boxOf("swe", endedTurn))
	sameHere(t, "a box's naming", naming, hereNaming, err)
	if got, err := reads.BoxNaming(ctx, boxOf("swe", liveTurn)); !errors.Is(err, executordomain.ErrIncomplete) || got != "" {
		t.Errorf("a naming the serving node cannot answer crossed as (%q, %v)", got, err)
	}
	aged, err := reads.AgedBoxArchives(ctx, crossedAt, 5)
	if err != nil || len(aged) != 1 || !aged[0].BoxSince.Equal(crossedAt) || aged[0].ConversationKey != "5" {
		t.Errorf("aged box archives = (%+v, %v)", aged, err)
	}
	hereAged, err := here.AgedBoxArchives(ctx, crossedAt, 5)
	sameHere(t, "aged box archives", aged, hereAged, err)

	follows, err := reads.FollowUps(ctx, "swe", linearizable)
	if err != nil || len(follows) != 1 || !reflect.DeepEqual(follows[0], followUpOf("swe")) {
		t.Errorf("followups = (%+v, %v)", follows, err)
	}
	whole(t, "a follow-up", follows[0])
	whole(t, "a follow-up's requester", *follows[0].WorkingFor)
	hereFollows, err := here.FollowUps(ctx, "swe", linearizable)
	sameHere(t, "followups", follows, hereFollows, err)
	cursor := followUpOf("cto").Cursor()
	due, err := reads.DueFollowUps(ctx, crossedAt, cursor)
	if err != nil || len(due) != 1 || !due[0].Next.Equal(crossedAt) || due[0].Handle != "cto" ||
		!due[0].LastFire.Equal(cursor.Next) {
		t.Errorf("due followups = (%+v, %v)", due, err)
	}
	whole(t, "a cursor", cursor)
	hereDue, err := here.DueFollowUps(ctx, crossedAt, cursor)
	sameHere(t, "due followups", due, hereDue, err)

	mine, err := reads.FollowUpsWorkingFor(ctx, "ada", "swe", linearizable)
	if err != nil || len(mine.FollowUps) != 1 || mine.FollowUps[0].Handle != "swe" ||
		mine.FollowUps[0].WorkingFor.Seat != "ada" || mine.Next != "next/ada" {
		t.Errorf("followups working for ada = (%+v, %v)", mine, err)
	}
	whole(t, "a page of follow-ups", mine)
	hereMine, err := here.FollowUpsWorkingFor(ctx, "ada", "swe", linearizable)
	sameHere(t, "followups working for", mine, hereMine, err)

	writes, hereWrites := f.client.ExecutorWrites(), local.ExecutorWrites()
	begin := beginOf(liveTurn)
	whole(t, "the case's begin", begin)
	beginCall := engineCall("op-begin")
	begun, err := writes.Begin(ctx, beginCall, begin)
	if err != nil || !begun.Held || begun.Outcome != statelog.OutcomeApplied ||
		begun.OpID != beginCall.OpID || begun.Position != atLog(10) {
		t.Errorf("begin = (%+v, %v)", begun, err)
	}
	hereBegun, err := hereWrites.Begin(ctx, beginCall, begin)
	sameHere(t, "begin", begun, hereBegun, err)
	if _, err := writes.Begin(ctx, beginCall, beginOf(endedTurn)); !errors.Is(err,
		executordomain.ErrTurnEnded) {
		t.Errorf("a begin of an ended turn's refusal crossed as %v", err)
	}

	call := engineCall("op-capture")
	capture := captureOf(liveTurn)
	whole(t, "the case's capture", capture)
	whole(t, "the case's media", capture.Media[0])
	whole(t, "the case's media object", capture.Media[0].MediaObject)
	captured, err := writes.Capture(ctx, call, capture)
	if err != nil || !captured.Recorded || captured.Outcome != statelog.OutcomeApplied ||
		captured.OpID != call.OpID || captured.Position != atLog(10) {
		t.Errorf("capture = (%+v, %v)", captured, err)
	}
	hereCaptured, err := hereWrites.Capture(ctx, call, capture)
	sameHere(t, "capture", captured, hereCaptured, err)
	if _, err := writes.Capture(ctx, call, captureOf(endedTurn)); !errors.Is(err,
		executordomain.ErrTurnEnded) {
		t.Errorf("a capture of an ended turn's refusal crossed as %v", err)
	}

	ending := fullEnding()
	whole(t, "the case's ending", ending)
	end := executordomain.NewEnd{Handle: "swe", Turn: liveTurn, ConversationKey: conversation,
		WorkKey: "wk-1", Ask: "ship it", Ending: ending, WorkItem: "worklet:t-1",
		WorkedFor: &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "lead"}}
	endCall := engineCall("op-end")
	ended, err := writes.End(ctx, endCall, end)
	if err != nil || ended.OpID != endCall.OpID || ended.Outcome != statelog.OutcomeApplied {
		t.Errorf("end = (%+v, %v)", ended, err)
	}
	hereEnded, err := hereWrites.End(ctx, endCall, end)
	sameHere(t, "end", ended, hereEnded, err)

	newBox := executordomain.NewBoxArchive{Handle: "swe", Turn: endedTurn, ConversationKey: conversation,
		Object: boxOf("swe", endedTurn).Object, Base: executorkeep.BoxBaseDelta, BaseKey: "home-1",
		ImageID: "sha256:img", Harness: "claude-code", Cell: "container", Setup: "setup-1",
		BoxSince: crossedAt, Budget: 4 << 30, LeftOut: []string{".config/tool/token"}, LeftOutMore: 2,
		MemoryLaunch: memoryLaunch}
	whole(t, "the case's box", newBox)
	taker := executordomain.BoxTaker{Handle: "swe", Turn: endedTurn, ConversationKey: conversation, Object: boxKey,
		By: liveTurn, Held: endedTurn, Seen: 7, Tries: 2}
	whole(t, "the case's taker", taker)
	for name, write := range map[string]func() (statelog.Result, error){
		"end_lost:swe:" + conversation + ":" + liveTurn + ":2023-11-14T22:13:20Z": func() (statelog.Result, error) {
			return writes.EndLost(ctx, call, "swe", conversation, liveTurn, crossedAt)
		},
		"delete_expired:swe:" + conversation + ":" + endedTurn + ":2023-11-14T22:13:20Z": func() (statelog.Result, error) {
			return writes.DeleteExpired(ctx, call, "swe", conversation, endedTurn, crossedAt)
		},
		"expire_removal:cto:2023-11-14T22:13:20Z": func() (statelog.Result, error) {
			return writes.ExpireRemoval(ctx, call, "cto", crossedAt)
		},
		"delete_seat:cto":                    func() (statelog.Result, error) { return writes.DeleteSeat(ctx, call, "cto") },
		fmt.Sprintf("take_box:%+v", taker):   func() (statelog.Result, error) { return writes.TakeBoxArchive(ctx, call, taker) },
		fmt.Sprintf("return_box:%+v", taker): func() (statelog.Result, error) { return writes.ReturnBoxArchive(ctx, call, taker) },
		"release_box:swe:" + conversation + ":" + endedTurn + ":" + liveTurn + ":" + boxKey.String() + ":corrupt": func() (
			statelog.Result, error) {
			return writes.ReleaseBoxArchive(ctx, call, "swe", conversation, endedTurn, liveTurn, boxKey,
				executorkeep.BoxReleaseCorrupt)
		},
		"name_box": func() (statelog.Result, error) { return writes.NameBoxArchive(ctx, call, newBox) },
	} {
		if res, err := write(); err != nil || res.Outcome != statelog.OutcomeApplied {
			t.Errorf("%s = (%+v, %v)", name, res, err)
		}
		book.mu.Lock()
		ran := slices.Contains(book.writes, name)
		book.mu.Unlock()
		if !ran {
			t.Errorf("the serving node never ran %s with the arguments the engine gave it", name)
		}
	}
	if _, err := writes.DeleteExpired(ctx, call, "swe", conversation, liveTurn, crossedAt); !errors.Is(err,
		executordomain.ErrNotDue) {
		t.Errorf("a delete no longer due crossed as %v", err)
	}
	held := taker
	held.By = endedTurn
	if _, err := writes.TakeBoxArchive(ctx, call, held); !errors.Is(err, executordomain.ErrBoxArchiveTaken) {
		t.Errorf("a take another turn holds crossed as %v", err)
	}
	if _, err := writes.NameBoxArchive(ctx, call, executordomain.NewBoxArchive{Handle: "swe",
		Turn: liveTurn}); !errors.Is(err, executordomain.ErrNotFound) {
		t.Errorf("a box of a turn keeping no session crossed as %v", err)
	}

	person := executordomain.Call{By: iam.Actor{Name: "ada", Kind: iam.ActorHuman, OperatorID: "ada"},
		OpID: call.OpID}
	reset, err := writes.ResetPlans(ctx, person, "swe", conversation, endedTurn)
	if err != nil || !reset.Recorded || reset.Outcome != statelog.OutcomeApplied {
		t.Errorf("reset_plans = (%+v, %v)", reset, err)
	}
	whole(t, "a plan reset's answer", reset.Reset)
	book.mu.Lock()
	ranReset := slices.Contains(book.writes, "reset_plans:swe:"+conversation+":"+endedTurn+":human:ada")
	book.mu.Unlock()
	if !ranReset {
		t.Errorf("the serving node never ran the reset with the person riding as the call's actor")
	}
	hereReset, err := hereWrites.ResetPlans(ctx, person, "swe", conversation, endedTurn)
	sameHere(t, "reset_plans", reset, hereReset, err)
	if _, err := writes.ResetPlans(ctx, person, "swe", conversation, liveTurn); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("a reset of a turn no conversation holds crossed as %v", err)
	}

	seat := executordomain.Call{By: iam.Actor{Name: "swe", Kind: iam.ActorAgent}, OpID: call.OpID}
	newFollowUp := executordomain.NewFollowUp{ID: followUpID, Handle: "swe", Turn: liveTurn,
		ConversationKey: conversation, Task: "Check the deploy.", At: crossedAt.Add(time.Hour),
		Cron: "0 9 * * *", Timezone: "Europe/Paris", Until: crossedAt.Add(48 * time.Hour),
		WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder",
			Grants: &[]iam.Grant{iam.GrantWorklet}},
		WorkItem: &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"},
		Asked:    types.Asked{Order: "founder, in chat: Ask Tom."}, Emails: executorkeep.EmailOfMany}
	whole(t, "the case's follow-up", newFollowUp)
	scheduled, err := writes.SetFollowUp(ctx, seat, newFollowUp)
	if err != nil || !scheduled.Recorded || scheduled.Outcome != statelog.OutcomeApplied ||
		scheduled.FollowUp.ID != followUpID {
		t.Errorf("set_followup = (%+v, %v)", scheduled, err)
	}
	whole(t, "a follow-up's answer", scheduled)
	hereScheduled, err := hereWrites.SetFollowUp(ctx, seat, newFollowUp)
	sameHere(t, "set_followup", scheduled, hereScheduled, err)
	if _, err := writes.SetFollowUp(ctx, seat, executordomain.NewFollowUp{Handle: "swe"}); !errors.Is(err,
		executordomain.ErrInvalid) {
		t.Errorf("a refused follow-up crossed as %v", err)
	}
	for name, write := range map[string]func() (statelog.Result, error){
		"cancel_followup:swe:" + followUpID.String() + ":human:ada": func() (statelog.Result, error) {
			return writes.CancelFollowUp(ctx, person, "swe", followUpID)
		},
		"followup_fired:swe:" + followUpID.String() + ":2023-11-14T22:13:20Z:once": func() (statelog.Result, error) {
			return writes.FollowUpFired(ctx, call, "swe", followUpID, crossedAt, "once")
		},
	} {
		if res, err := write(); err != nil || res.Outcome != statelog.OutcomeApplied {
			t.Errorf("%s = (%+v, %v)", name, res, err)
		}
		book.mu.Lock()
		ran := slices.Contains(book.writes, name)
		book.mu.Unlock()
		if !ran {
			t.Errorf("the serving node never ran %s with the arguments the engine gave it", name)
		}
	}
	if _, err := writes.CancelFollowUp(ctx, person, "swe", uuid.New()); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("a cancel of a follow-up the seat does not hold crossed as %v", err)
	}

	turn := harnessTurnOf("claude-code")
	whole(t, "the case's harness turn", turn)
	whole(t, "the case's turn provenance", turn.Provenance)
	whole(t, "the case's store its files are kept with", turn.Together[0])
	whole(t, "the case's file change", turn.Files[0])
	whole(t, "the case's file base", *turn.Files[0].Base)
	whole(t, "the case's base entry", turn.Files[0].Base.Entries[0])
	applied, err := writes.ApplyHarnessTurn(ctx, call, turn)
	if err != nil || !applied.Recorded || applied.OpID != call.OpID || applied.Position != atLog(10) {
		t.Errorf("harness turn = (%+v, %v)", applied, err)
	}
	whole(t, "a harness write's result", applied)
	whole(t, "what a harness write left out", applied.LeftOut)
	hereApplied, err := hereWrites.ApplyHarnessTurn(ctx, call, turn)
	sameHere(t, "harness turn", applied, hereApplied, err)
	if _, err := writes.ApplyHarnessTurn(ctx, call, harnessTurnOf("objectless")); !errors.Is(err,
		executordomain.ErrNoObjects) {
		t.Errorf("a harness write on a node with no object store crossed as %v", err)
	}
	for name, write := range map[string]func() (executordomain.HarnessResult, error){
		"remove_harness_file:swe:claude-code:memory/b.md:memory/of-b+b.txt": func() (executordomain.HarnessResult, error) {
			return writes.RemoveHarnessFile(ctx, call, "swe", "claude-code", "memory/b.md", []string{"memory/of-b", "b.txt"})
		},
		"remove_harness_entry:swe:claude-code:MEMORY.md:memory/a.md": func() (executordomain.HarnessResult, error) {
			return writes.RemoveHarnessEntry(ctx, call, "swe", "claude-code", "MEMORY.md", "memory/a.md")
		},
		"remove_harness_unmerged:swe:claude-code:memory/a.md:d1": func() (executordomain.HarnessResult, error) {
			return writes.RemoveHarnessUnmerged(ctx, call, "swe", "claude-code", "memory/a.md", "d1")
		},
	} {
		if res, err := write(); err != nil || !res.Recorded || res.Outcome != statelog.OutcomeApplied {
			t.Errorf("%s = (%+v, %v)", name, res, err)
		}
		book.mu.Lock()
		ran := slices.Contains(book.writes, name)
		book.mu.Unlock()
		if !ran {
			t.Errorf("the serving node never ran %s with the arguments the engine gave it", name)
		}
	}

	book.mu.Lock()
	defer book.mu.Unlock()
	for i, got := range book.turns {
		if !reflect.DeepEqual(got, turn) {
			t.Errorf("harness turn %d ran as %+v, want the engine's %+v", i, got, turn)
		}
	}
	for _, want := range []string{"head:linearizable", "searched:consistent_prefix", "ended_since:linearizable", "session:session",
		"sessions:consistent_prefix", "search:linearizable", "handles:linearizable", "handles:stale", "session_held:linearizable",
		"box_archive:linearizable", "harness_set:linearizable", "harness_sets:linearizable",
		"harness_file:linearizable", "followups_working_for:linearizable"} {
		if !slices.Contains(book.heard, want) {
			t.Errorf("the serving node never read %s, as the caller asked: heard %v", want, book.heard)
		}
	}
	for i, got := range book.captured {
		if !reflect.DeepEqual(got, capture) {
			t.Errorf("capture %d ran as %+v, want the engine's %+v", i, got, capture)
		}
	}
	for i, got := range book.ended {
		if !reflect.DeepEqual(got, end) {
			t.Errorf("end %d ran as %+v, want the engine's %+v", i, got, end)
		}
	}
	for i, got := range book.boxes {
		if !reflect.DeepEqual(got, newBox) {
			t.Errorf("box %d was named as %+v, want the engine's %+v", i, got, newBox)
		}
	}
	for i, got := range book.begun {
		if !reflect.DeepEqual(got, begin) {
			t.Errorf("begin %d ran as %+v, want the engine's %+v", i, got, begin)
		}
	}
	for i, got := range book.calls {
		if strings.HasPrefix(book.writes[i], "reset_plans:") ||
			strings.HasPrefix(book.writes[i], "cancel_followup:") {
			if got != person {
				t.Errorf("write %s ran under %+v, want the person's call %+v", book.writes[i], got, person)
			}
			continue
		}
		if strings.HasPrefix(book.writes[i], "set_followup:") {
			if got.By != seat.By {
				t.Errorf("write %s ran under %+v, want the seat's call %+v", book.writes[i], got, seat)
			}
			continue
		}
		if got.By != call.By || (got.OpID != call.OpID && got.OpID != endCall.OpID &&
			got.OpID != beginCall.OpID) {
			t.Errorf("write %s ran under %+v, want the engine's own call", book.writes[i], got)
		}
	}
}

// A SEATS-ONLY NODE'S CAPTURE IS RECORDED THROUGH A DATA NODE, and its
// position is that node's next floor on the executor log; so is a turn's begin.
//
// Unrouted, the session's object would be uploaded with nothing naming it, and
// collected. The write runs on the data node under the engine's whole call, and
// the next read this node sends waits to have applied it: a relaunch reads its
// turn's row to know whether it holds its base.
//
// Mutation: drop the capture's or the begin's Observe, or declare
// executor.session with no domain, and the next read carries no floor.
func TestASeatsOnlyNodesCaptureIsRecordedThroughADataNode(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]struct {
		call executordomain.Call
		run  func(ctx context.Context, w ExecutorWrites, call executordomain.Call) (statelog.Result, error)
	}{
		"a capture": {
			call: engineCall(executordomain.CaptureOpID(crossedAt, "swe", liveTurn, "launch-1", 1)),
			run: func(ctx context.Context, w ExecutorWrites, call executordomain.Call) (statelog.Result, error) {
				got, err := w.Capture(ctx, call, captureOf(liveTurn))
				if err == nil && !got.Recorded {
					return got.Result, fmt.Errorf("the capture answered %+v, unrecorded", got)
				}
				return got.Result, err
			},
		},
		"a begin": {
			call: engineCall(executordomain.BeginOpID(crossedAt, "swe", liveTurn)),
			run: func(ctx context.Context, w ExecutorWrites, call executordomain.Call) (statelog.Result, error) {
				got, err := w.Begin(ctx, call, beginOf(liveTurn))
				if err == nil && !got.Held {
					return got.Result, fmt.Errorf("the begin answered %+v, holding nothing", got)
				}
				return got.Result, err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFleet(t)
			book := &logbook{}
			serveExecutor(t, f.start(t), "data-a", book)
			f.placement.set(func(p *fakePlacement) { p.nodes = []string{"data-a"} })

			got, err := write.run(t.Context(), f.client.ExecutorWrites(), write.call)
			if err != nil || got.Outcome != statelog.OutcomeApplied {
				t.Fatalf("%s answered (%+v, %v), want it applied", name, got, err)
			}
			book.mu.Lock()
			calls := slices.Clone(book.calls)
			book.mu.Unlock()
			if len(calls) != 1 || calls[0] != write.call {
				t.Fatalf("the data node ran %+v, want the one write under the engine's call %+v",
					calls, write.call)
			}

			if _, err := f.client.ExecutorReads().Session(t.Context(), "swe", liveTurn,
				statelog.Freshness{Level: statelog.ReadSession}); err != nil {
				t.Fatalf("the read after %s: %v", name, err)
			}
			book.mu.Lock()
			floors := slices.Clone(book.floors)
			book.mu.Unlock()
			if !slices.Contains(floors, got.Position) {
				t.Errorf("the read after %s waited for %v, want its own %v", name, floors, got.Position)
			}
		})
	}
}

// sessionLog is the executor log the cases' data nodes share: the ledger a
// repeat is answered from, every operation id any node ran, and the turns
// ended on it in log order, which every copy applies.
type sessionLog struct {
	mu     sync.Mutex
	ledger map[string]statelog.Result
	ran    []string
	ended  []string
}

func newSessionLog() *sessionLog { return &sessionLog{ledger: map[string]statelog.Result{}} }

// record runs one write under opID as the log's ledger does: the first appends
// a record (effect runs under the log's lock), and a repeat is answered with
// the first's result, collapsed.
func (l *sessionLog) record(opID string, effect func()) statelog.Result {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ran = append(l.ran, opID)
	if first, ok := l.ledger[opID]; ok {
		first.Collapsed = true
		return first
	}
	if effect != nil {
		effect()
	}
	res := statelog.Result{Outcome: statelog.OutcomeApplied, OpID: opID,
		Position: atLog(uint64(len(l.ledger) + 1))}
	l.ledger[opID] = res
	return res
}

// replica is one data node's copy of the log, applied up to nothing yet.
func (l *sessionLog) replica() *sessionCopy {
	return &sessionCopy{log: l, applying: make(chan struct{})}
}

// sessionCopy is one data node's copy of a [sessionLog]: the executor half it
// serves, how far it has applied the log, and how it misbehaves.
type sessionCopy struct {
	// The reads and writes no case asks: calling one panics on the nil.
	ExecutorReader
	ExecutorWriter

	log *sessionLog

	mu sync.Mutex
	// heard is every operation this copy ran, as "<op>:<detail>".
	heard []string
	// applied is how many of the log's ends this copy has applied, and
	// applying is closed and replaced each time it moves.
	applied  int
	applying chan struct{}
	// unvouched answers every write `unknown`, unvouched by its ledger, and
	// runs nothing.
	unvouched bool
	// losing loses every reply this copy's server sends ([lossy]).
	losing bool
}

func (c *sessionCopy) For(context.Context, string) (Backend, bool) {
	return Backend{Executor: ExecutorHalf{Reader: c, Writer: c}}, true
}

func (c *sessionCopy) note(what string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.heard = append(c.heard, what)
}

func (c *sessionCopy) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.heard)
}

func (c *sessionCopy) set(change func(*sessionCopy)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

func (c *sessionCopy) vouches() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.unvouched
}

func (c *sessionCopy) Capture(_ context.Context, call executordomain.Call,
	_ executordomain.NewCapture) (executordomain.CaptureResult, error) {
	c.note("capture:" + call.OpID)
	if !c.vouches() {
		return executordomain.CaptureResult{Result: statelog.Result{Outcome: statelog.OutcomeUnknown,
			OpID: call.OpID, Unvouched: true}}, nil
	}
	return executordomain.CaptureResult{Result: c.log.record(call.OpID, nil), Recorded: true}, nil
}

func (c *sessionCopy) End(_ context.Context, call executordomain.Call,
	n executordomain.NewEnd) (statelog.Result, error) {
	c.note("end:" + call.OpID)
	if !c.vouches() {
		return statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: call.OpID, Unvouched: true}, nil
	}
	return c.log.record(call.OpID, func() { c.log.ended = append(c.log.ended, n.Turn) }), nil
}

// Head answers the conversation as this copy has applied it — at
// `linearizable` only once it has applied every end the log held when the read
// began, which is what the read index's barrier holds a read to.
func (c *sessionCopy) Head(ctx context.Context, handle, conversationKey string,
	fresh statelog.Freshness) (executordomain.Head, error) {
	c.note("head:" + string(fresh.Level))
	if fresh.Level == statelog.ReadLinearizable {
		c.log.mu.Lock()
		barrier := len(c.log.ended)
		c.log.mu.Unlock()
		if err := c.reach(ctx, barrier); err != nil {
			return executordomain.Head{}, err
		}
	}
	c.mu.Lock()
	applied := c.applied
	c.mu.Unlock()
	c.log.mu.Lock()
	ended := slices.Clone(c.log.ended[:applied])
	c.log.mu.Unlock()
	out := executordomain.Head{Position: atLog(uint64(applied))}
	for _, turn := range ended {
		out.Endings = append(out.Endings, executordomain.Session{Handle: handle, Turn: turn,
			ConversationKey: conversationKey,
			Ending:          &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}})
	}
	return out, nil
}

// reach waits until this copy has applied n of the log's ends.
func (c *sessionCopy) reach(ctx context.Context, n int) error {
	for {
		c.mu.Lock()
		applied, applying := c.applied, c.applying
		c.mu.Unlock()
		if applied >= n {
			return nil
		}
		select {
		case <-applying:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// apply brings this copy level with the log.
func (c *sessionCopy) apply() {
	c.log.mu.Lock()
	n := len(c.log.ended)
	c.log.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.applied = n
	close(c.applying)
	c.applying = make(chan struct{})
}

// lossy is a data node's server that runs every request and, while its copy is
// losing, loses the reply on its way back: the write ran, and the asking node
// never heard.
type lossy struct {
	t    *testing.T
	q    *memory.Queue
	node *sessionCopy
}

func (l lossy) Serve(ctx context.Context, subject string, answers int, h queue.AnswerFunc) (queue.Unsubscribe, error) {
	return l.q.Serve(ctx, subject, answers, func(ctx context.Context, raw []byte) ([]byte, error) {
		answer, err := h(ctx, raw)
		l.node.mu.Lock()
		losing := l.node.losing
		l.node.mu.Unlock()
		if losing {
			return nil, unanswered(l.t, "the reply was lost on its way back")
		}
		return answer, err
	})
}

// twoCopies is a fleet whose two data nodes, data-a and data-b, serve copies
// of one shared log through lossy servers, and the copy the fleet's client
// asks first.
func twoCopies(t *testing.T) (f *fleet, shared *sessionLog, copies map[string]*sessionCopy, first *sessionCopy) {
	t.Helper()
	f = newFleet(t)
	shared = newSessionLog()
	copies = map[string]*sessionCopy{}
	for _, name := range []string{"data-a", "data-b"} {
		copies[name] = shared.replica()
		serveExecutor(t, lossy{t: t, q: f.start(t), node: copies[name]}, name, copies[name])
	}
	f.placement.set(func(p *fakePlacement) { p.nodes = []string{"data-a", "data-b"} })
	firstName, _ := f.first(t, f.client)
	return f, shared, copies, copies[firstName]
}

// AN UNANSWERED CAPTURE IS ASKED AGAIN UNDER THE SAME OPERATION, AND LANDS
// ONCE: the first node lands it and its reply is lost, and the next node's
// ledger answers the same operation id with the first outcome rather than a
// second record. A once-write would stop at the silent node, unknown; a fresh
// id would land twice.
//
// Mutation: declare executor.capture an opOnceWrite and the capture answers
// ErrOutcomeUnknown, the second node never asked.
func TestAnUnansweredCaptureIsAskedAgainUnderTheSameOperationAndLandsOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f, shared, copies, first := twoCopies(t)
		first.set(func(c *sessionCopy) { c.losing = true })
		call := engineCall(executordomain.CaptureOpID(crossedAt, "swe", liveTurn, "launch-1", 1))

		got, err := f.client.ExecutorWrites().Capture(t.Context(), call, captureOf(liveTurn))
		if err != nil {
			t.Fatalf("a capture whose first node lost its reply failed: %v", err)
		}
		if got.Outcome != statelog.OutcomeApplied || !got.Recorded || !got.Collapsed ||
			got.Position != atLog(1) {
			t.Errorf("the capture answered %+v, want the first copy's record, collapsed onto it", got.Result)
		}
		for name, c := range copies {
			if asked := c.asked(); !slices.Equal(asked, []string{"capture:" + call.OpID}) {
				t.Errorf("%s ran %v, want the one capture under %s", name, asked, call.OpID)
			}
		}
		shared.mu.Lock()
		records, ran := len(shared.ledger), slices.Clone(shared.ran)
		shared.mu.Unlock()
		if records != 1 || !slices.Equal(ran, []string{call.OpID, call.OpID}) {
			t.Errorf("the log holds %d records from the operations %v, want one record from %s asked twice",
				records, ran, call.OpID)
		}
	})
}

// AN UNVOUCHED EXECUTOR WRITE MOVES ON, UNDER THE SAME OPERATION, and the
// vouching node's answer is the engine's. Where no node vouches, the answer is
// that unknown, never an unserved estate, which says nothing ran and invites a
// second write under a fresh id.
//
// Mutation: declare executor.capture an opOnceWrite and the first node's
// unvouched unknown is the answer.
func TestAnUnvouchedExecutorWriteMovesOnUnderTheSameOperation(t *testing.T) {
	t.Parallel()
	f, _, copies, first := twoCopies(t)
	first.set(func(c *sessionCopy) { c.unvouched = true })
	call := engineCall(executordomain.CaptureOpID(crossedAt, "swe", liveTurn, "launch-1", 2))

	got, err := f.client.ExecutorWrites().Capture(t.Context(), call, captureOf(liveTurn))
	if err != nil || got.Outcome != statelog.OutcomeApplied || got.Unvouched || !got.Recorded {
		t.Fatalf("the capture answered (%+v, %v), want the vouching node's applied record", got, err)
	}
	for name, c := range copies {
		if !slices.Contains(c.asked(), "capture:"+call.OpID) {
			t.Errorf("%s ran %v, want the capture under %s", name, c.asked(), call.OpID)
		}
	}

	// NOBODY VOUCHES: the answer is the unknown, never an unserved estate.
	for _, c := range copies {
		c.set(func(c *sessionCopy) { c.unvouched = true })
	}
	endCall := engineCall(executordomain.EndOpID(crossedAt, "swe", liveTurn))
	res, err := f.client.ExecutorWrites().End(t.Context(), endCall, executordomain.NewEnd{
		Handle: "swe", Turn: liveTurn, ConversationKey: conversation,
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}})
	var unserved *ErrUnserved
	if err != nil || errors.As(err, &unserved) || res.Outcome != statelog.OutcomeUnknown ||
		!res.Unvouched || res.OpID != endCall.OpID {
		t.Fatalf("with no node vouching the end answered (%+v, %v), want its unvouched unknown", res, err)
	}
	for name, c := range copies {
		if !slices.Contains(c.asked(), "end:"+endCall.OpID) {
			t.Errorf("%s ran %v, want the end under %s", name, c.asked(), endCall.OpID)
		}
	}
}

// THE CONVERSATION READ WAITS FOR AN END ANOTHER NODE MADE: a seat that moved
// holds no floor for it, so a launch reads at `linearizable`, and the answering
// node's read-index barrier holds the read until its copy has applied the end.
// Read at `session`, the same copy answers the older head a launch must never
// continue.
//
// Mutation: drop Fresh from executorHeadArgs and the linearizable read answers
// at once, without the end.
func TestAConversationReadWaitsForAnEndAnotherNodeMade(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	shared := newSessionLog()
	data := shared.replica()
	serveExecutor(t, f.start(t), "data-a", data)
	f.placement.set(func(p *fakePlacement) { p.nodes = []string{"data-a"} })
	// The node the seat left ends its turn; the node it moved to launches.
	left, moved := f.router(t, "agent-left", nil), f.router(t, "agent-moved", nil)
	ctx := t.Context()
	if _, err := left.ExecutorWrites().End(ctx, engineCall(executordomain.EndOpID(crossedAt, "swe", liveTurn)),
		executordomain.NewEnd{Handle: "swe", Turn: liveTurn, ConversationKey: conversation,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
		t.Fatalf("end: %v", err)
	}

	behind, err := moved.ExecutorReads().Head(ctx, "swe", conversation,
		statelog.Freshness{Level: statelog.ReadSession})
	if err != nil || len(behind.Endings) != 0 {
		t.Fatalf("a session read with no floor answered (%+v, %v), want the copy as it stands, "+
			"before the end — without that this case proves nothing", behind, err)
	}

	type answer struct {
		head executordomain.Head
		err  error
	}
	read := make(chan answer, 1)
	go func() {
		head, err := moved.ExecutorReads().Head(ctx, "swe", conversation,
			statelog.Freshness{Level: statelog.ReadLinearizable})
		read <- answer{head, err}
	}()
	select {
	case got := <-read:
		t.Fatalf("the linearizable read answered (%+v, %v) before the copy applied the end",
			got.head, got.err)
	case <-time.After(100 * time.Millisecond):
	}
	data.apply()
	select {
	case got := <-read:
		if got.err != nil || len(got.head.Endings) != 1 || got.head.Endings[0].Turn != liveTurn {
			t.Errorf("the linearizable read answered (%+v, %v), want the end another node made",
				got.head, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the linearizable read never answered once the copy applied the end")
	}
	if heard := data.asked(); !slices.Contains(heard, "head:linearizable") {
		t.Errorf("the data node read %v, never at the level the launch asked", heard)
	}
}

// THE FACADES ARE THE DOMAIN'S OWN METHOD SETS, EXACTLY, signature for
// signature, and so are the halves a data node serves: a method the domain
// gained and a facade lacks is a call the engine makes in-process on a data
// node and cannot make on a node without `data`.
//
// Mutation: add a method to executordomain.Reader, or drop one from
// ExecutorReads, and the reader's row names it.
func TestTheExecutorFacadesAreTheDomainsMethodSets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		domain reflect.Type
		others []reflect.Type
	}{
		{reflect.TypeFor[*executordomain.Reader](),
			[]reflect.Type{reflect.TypeFor[ExecutorReader](), reflect.TypeFor[ExecutorReads]()}},
		{reflect.TypeFor[*executordomain.Writer](),
			[]reflect.Type{reflect.TypeFor[ExecutorWriter](), reflect.TypeFor[ExecutorWrites]()}},
	} {
		want := methodSet(tc.domain)
		if len(want) == 0 {
			t.Fatalf("%s has no exported method, so this compares nothing", tc.domain)
		}
		for _, other := range tc.others {
			got := methodSet(other)
			for _, name := range slices.Sorted(maps.Keys(want)) {
				if got[name] != want[name] {
					t.Errorf("%s.%s is %q, want the domain's %q", other, name, got[name], want[name])
				}
			}
			for _, name := range slices.Sorted(maps.Keys(got)) {
				if _, ok := want[name]; !ok {
					t.Errorf("%s.%s is no method of %s", other, name, tc.domain)
				}
			}
		}
	}
}

// methodSet is a type's exported methods, each by its signature without the
// receiver.
func methodSet(ty reflect.Type) map[string]string {
	out := map[string]string{}
	for i := range ty.NumMethod() {
		m := ty.Method(i)
		first := 1 // the receiver
		if ty.Kind() == reflect.Interface {
			first = 0
		}
		var in, results []string
		for j := first; j < m.Type.NumIn(); j++ {
			in = append(in, m.Type.In(j).String())
		}
		for j := range m.Type.NumOut() {
			results = append(results, m.Type.Out(j).String())
		}
		out[m.Name] = "(" + strings.Join(in, ", ") + ") (" + strings.Join(results, ", ") + ")"
	}
	return out
}

// THE FACADES ASK EXACTLY THE EXECUTOR LOG'S OPERATIONS, one per method: every
// executor read through the reader, every engine write through the writer, and
// nothing else, so a method wired to a surface's operation, or asking nothing,
// is named. Whom the log has evicted is the one read beside the reader's: the
// engine answers it, and the router asks it ([Router.ExecutorEvicted]).
//
// Mutation: point ExecutorWrites.End at opExecutorEndLost and the writer's
// operations lack executor.end; point ExecutorEvicted at opExecutorHandles.
func TestTheExecutorFacadesAskExactlyTheExecutorOperations(t *testing.T) {
	t.Parallel()
	asker := &recordingAsker{answer: reply{Node: "data-a", Unserved: unservedNoBackend,
		Detail: "data-a runs no native backend for it"}}
	r, err := NewRouter(RouterOptions{Self: "agent-1", Queue: asker,
		Placement: &fakePlacement{nodes: []string{"data-a"}}, Git: &fakePlacement{}, Session: NewSession(),
		Timing: Production(), Envelopes: fleetEnvelopes})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		facade any
		want   func(*opSpec) bool
	}{
		{r.ExecutorReads(), func(s *opSpec) bool {
			return s.domain == executorDomain && s.class == opRead && s != opExecutorEvicted.spec
		}},
		{r.ExecutorWrites(), func(s *opSpec) bool { return s.origin == originEngine && s.domain == executorDomain }},
	} {
		v := reflect.ValueOf(tc.facade)
		got := map[string]bool{}
		for i := range v.NumMethod() {
			method, m := v.Type().Method(i).Name, v.Method(i)
			in := make([]reflect.Value, m.Type().NumIn())
			in[0] = reflect.ValueOf(t.Context())
			for j := 1; j < len(in); j++ {
				in[j] = reflect.Zero(m.Type().In(j))
				switch in[j].Type() { // a turn's read that names no bound is refused unasked
				case reflect.TypeFor[executorkeep.EmailSight]():
					in[j] = reflect.ValueOf(sightOf)
				case reflect.TypeFor[executordomain.HeadSight]():
					in[j] = reflect.ValueOf(executordomain.HeadSight{Emails: sightOf})
				}
			}
			before := len(asker.requests())
			m.Call(in)
			sent := asker.requests()[before:]
			if len(sent) != 1 {
				t.Errorf("%s.%s asked %d operations, want one", v.Type().Name(), method, len(sent))
				continue
			}
			got[opened(sent[0].payload).Op] = true
		}
		want := map[string]bool{}
		for name, spec := range registry {
			if tc.want(spec) {
				want[name] = true
			}
		}
		if len(want) == 0 || !maps.Equal(got, want) {
			t.Errorf("%s asks %v, want exactly %v", v.Type().Name(),
				slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
		}
	}
	before := len(asker.requests())
	if _, err := r.ExecutorEvicted(t.Context()); err == nil {
		t.Error("whom the log evicted was answered by a node that runs nothing for it")
	}
	if sent := asker.requests()[before:]; len(sent) != 1 || opened(sent[0].payload).Op != opExecutorEvicted.spec.name {
		t.Errorf("whom the log evicted was asked in %d requests, want one of %s", len(sent), opExecutorEvicted.spec.name)
	}
}
