package chatlet_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A MESSAGE RECORD IS DECIDED WHERE IT IS APPLIED, AND ITS WRITER IS TOLD.
//
// Each case below is the same race: a record ahead of the writer's on the log,
// appended and not yet applied, so the writer decides on rows that do not hold
// it and publishes — and the applier, which holds both in the log's order,
// refuses the writer's record at its position. Before the verdict, every one
// of them was answered `applied` for a record that did nothing.

// peerAppend appends a record another node of the fleet wrote and does NOT
// apply it, returning the log's end after it.
func (r *writeRound) peerAppend(rec chatlet.MutationRecord) uint64 {
	r.t.Helper()
	body, err := chatlet.Encode(rec)
	if err != nil {
		r.t.Fatalf("encode the peer's record: %v", err)
	}
	subject := topics.ChatLogSubject(string(rec.Subject.Kind), rec.Subject.ID)
	if _, _, err := r.log.Append(r.t.Context(), subject, rec.OpID, nil,
		r.signer.Seal(body)); err != nil {
		r.t.Fatalf("append the peer's record: %v", err)
	}
	end, err := r.log.End(r.t.Context())
	if err != nil {
		r.t.Fatalf("read the log's end: %v", err)
	}
	return end
}

// raced runs a gesture whose decision is taken before a peer's record ahead of
// it is applied: the peer's record is appended, the gesture decides on rows
// without it and publishes, and only then does this node's applier reach both,
// in the log's order.
func (r *writeRound) raced(peer chatlet.MutationRecord,
	gesture func(ctx context.Context) (chatlet.Written, error)) (chatlet.Written, error) {

	r.t.Helper()
	ahead := r.peerAppend(peer)
	type answer struct {
		w   chatlet.Written
		err error
	}
	done := make(chan answer, 1)
	go func() {
		w, err := gesture(r.t.Context())
		done <- answer{w, err}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		end, err := r.log.End(r.t.Context())
		if err != nil {
			r.t.Fatalf("read the log's end: %v", err)
		}
		if end > ahead {
			break
		}
		select {
		case a := <-done:
			r.t.Fatalf("the gesture answered before it appended, on rows that did "+
				"not hold the peer's record — nothing below is under test: %+v, %v",
				a.w, a.err)
		default:
		}
		if time.Now().After(deadline) {
			r.t.Fatal("the gesture never appended its record")
		}
		time.Sleep(time.Millisecond)
	}
	r.drain()
	a := <-done
	return a.w, a.err
}

// peerOn is a record another node wrote on subject.
func peerOn(t *testing.T, subject chatlet.Subject, op chatlet.OpKind, opID string,
	payload any) chatlet.MutationRecord {

	t.Helper()
	return chatlet.MutationRecord{
		RecordEnvelope: chatlet.RecordEnvelope{
			OpID: opID, Subject: subject, Op: op,
			CreatedAt: chatAt, Writer: "node-b",
			Scope: chatlet.ScopeSet{Subject: true},
		},
		Actor: "grace", ActorKind: chatlet.AuthorAgent,
		Mutation: mustJSON(t, payload),
	}
}

// verdictOf is the verdict this node's applier wrote for an operation.
func (r *writeRound) verdictOf(opID string) chatlet.Verdict {
	r.t.Helper()
	var v string
	if err := r.db.Read(r.t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(r.t.Context(),
			`SELECT verdict FROM chat_verdicts WHERE op_id = ? ORDER BY position LIMIT 1`,
			opID).Scan(&v)
	}); err != nil {
		r.t.Fatalf("read the verdict of %s: %v", opID, err)
	}
	return chatlet.Verdict(v)
}

// refused holds a refused gesture's answer: the domain's sentinel, the
// verdict on the answer and in the rows, and no message named.
func refused(t *testing.T, r *writeRound, what string, got chatlet.Written, err error,
	sentinel error, verdict chatlet.Verdict) {

	t.Helper()
	if !errors.Is(err, sentinel) {
		t.Fatalf("%s was answered %v, want %v — a record the applier refused "+
			"answered as said is a remark the writer believes is in the room", what,
			err, sentinel)
	}
	if got.Verdict != verdict || r.verdictOf(got.ChangeID) != verdict {
		t.Errorf("%s: the answer carries verdict %q and the rows %q, want %q", what,
			got.Verdict, r.verdictOf(got.ChangeID), verdict)
	}
	if got.Message.ID != "" {
		t.Errorf("%s: a refused gesture names message %q", what, got.Message.ID)
	}
	if got.Outcome.Outcome != statelog.OutcomeApplied {
		t.Errorf("%s: the outcome is %q — the record was consumed, and the refusal "+
			"is what it did", what, got.Outcome.Outcome)
	}
}

// A REACTION PAST THE CAP IS REFUSED, and the writer says so: the thirty-
// second emoji landed from another node while this one's snapshot still held
// thirty-one, so its thirty-third was published — and is answered with the
// refusal the writer would have given had its snapshot held the thirty-second,
// which a later reaction on the same message is, before anything is appended.
//
// Mutation: answer [chatlet.VerdictReactionsFull] as landed in Store.decided, or
// drop the verdict read, and the race answers applied.
func TestAReactionPastTheCapIsRefusedAndTheWriterIsTold(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane"))
	room := r.room(person("jane"), "launch")
	said := r.say(person("jane"), room.Channel.ID, "ship it", "k-1")
	react := func(i int, emoji string) chatlet.MutationRecord {
		return peerOn(t, chatlet.MessageSubject(room.Channel.ID), chatlet.OpReact,
			fmt.Sprintf("5e2c1b90-0000-7000-8000-%012d", i), chatlet.Reaction{
				V: chatlet.DocumentVersion, MessageID: said.Message.ID, Emoji: emoji,
				By: "grace", Cap: chatlet.MaxReactionEmoji,
			})
	}
	for i := range chatlet.MaxReactionEmoji - 1 {
		r.peerRecord(react(i, fmt.Sprintf(":e%d:", i)))
	}

	got, err := r.raced(react(chatlet.MaxReactionEmoji, ":the-last-one:"),
		func(ctx context.Context) (chatlet.Written, error) {
			return r.store.React(ctx, keyed(person("jane"), requested("k-2")),
				room.Channel.ID, said.Message.ID, ":one-too-many:")
		})
	refused(t, r, "a reaction past the cap", got, err, chatlet.ErrReactionsFull,
		chatlet.VerdictReactionsFull)
	if n := r.count(`SELECT COUNT(DISTINCT emoji) FROM chat_reactions WHERE message_id = ?`,
		said.Message.ID); n != chatlet.MaxReactionEmoji {
		t.Errorf("the message carries %d distinct emoji, want %d", n, chatlet.MaxReactionEmoji)
	}

	// AND THE NEXT ONE IS REFUSED BEFORE IT IS APPENDED, in the same words:
	// this snapshot holds the message full.
	before, err := r.log.End(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.store.React(t.Context(), keyed(person("jane"), requested("k-3")),
		room.Channel.ID, said.Message.ID, ":another:")
	if !errors.Is(err, chatlet.ErrReactionsFull) || errors.Is(err, chatlet.ErrInvalid) {
		t.Fatalf("a reaction on a full message was answered %v, want the "+
			"message's state (chatlet.ErrReactionsFull) and no field refusal", err)
	}
	if after, err := r.log.End(t.Context()); err != nil || after != before {
		t.Errorf("a reaction this snapshot holds full was appended (%d -> %d, %v)",
			before, after, err)
	}
}

// AN EDIT OF A MESSAGE TAKEN BACK AHEAD OF IT IS REFUSED: the delete landed
// from another node while this one's snapshot still held the words, so the
// edit was published — and writing text into the tombstone would undo a
// deletion nobody asked to undo, so the applier refuses it and the writer
// answers not found, as it would have with the delete in hand.
//
// Mutation: drop the tombstone arm's verdict in applyEdit (answer it applied)
// and the writer reports an edit that changed nothing.
func TestAnEditOfAMessageTakenBackAheadOfItIsRefused(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane"))
	room := r.room(person("jane"), "launch")
	said := r.say(person("jane"), room.Channel.ID, "ship it friday", "k-1")

	got, err := r.raced(peerOn(t, chatlet.MessageSubject(room.Channel.ID), chatlet.OpDelete,
		"5e2c1b90-0000-7000-8000-00000000d001", chatlet.MessageDelete{
			V: chatlet.DocumentVersion, MessageID: said.Message.ID,
			DeletedBy: "jane", DeletedByKind: chatlet.AuthorHuman,
		}),
		func(ctx context.Context) (chatlet.Written, error) {
			return r.store.Edit(ctx, keyed(person("jane"), requested("k-2")),
				room.Channel.ID, said.Message.ID, chatlet.EditMessage{Body: "ship it monday"})
		})
	refused(t, r, "an edit of a tombstone", got, err, chatlet.ErrNotFound,
		chatlet.VerdictDeleted)
	if n := r.count(`SELECT COUNT(*) FROM chat_messages WHERE id = ? AND body = '' AND `+
		`deleted_at IS NOT NULL AND edited_at IS NULL`, said.Message.ID); n != 1 {
		t.Error("the edit wrote into the tombstone")
	}
}

// A POST INTO A ROOM ARCHIVED AHEAD OF IT IS REFUSED, and so is its retry: the
// archive landed from another node while this one's snapshot held the room
// open, so the post was published — and is in no room, so the writer answers
// archived, and the same call made again is answered from the ledger with the
// first copy's verdict rather than as said.
//
// Mutation: read the verdict only where the answer is not collapsed and the
// retry answers applied; drop the archived arm in applyPost and the message
// lands in an archived room.
func TestAPostIntoARoomArchivedAheadOfItIsRefusedAndSoIsItsRetry(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane"))
	room := r.room(person("jane"), "launch")
	archived := true
	post := func(ctx context.Context) (chatlet.Written, error) {
		return r.store.Post(ctx, keyed(person("jane"), requested("k-1")), room.Channel.ID,
			chatlet.NewMessage{Body: "anybody there?"})
	}
	got, err := r.raced(peerOn(t, chatlet.ChannelSubject(room.Channel.ID), chatlet.OpPatch,
		"5e2c1b90-0000-7000-8000-00000000a001",
		chatlet.ChannelPatch{V: chatlet.DocumentVersion, Archived: &archived}), post)
	refused(t, r, "a post into a room archived ahead of it", got, err, chatlet.ErrArchived,
		chatlet.VerdictArchived)
	if n := r.count(`SELECT COUNT(*) FROM chat_messages WHERE channel_id = ? AND event = ''`,
		room.Channel.ID); n != 0 {
		t.Fatalf("the archived room holds %d messages", n)
	}

	retried, err := post(t.Context())
	if !errors.Is(err, chatlet.ErrArchived) || !retried.Outcome.Collapsed {
		t.Fatalf("the retry was answered %+v, %v — want the first copy's refusal, "+
			"from the ledger", retried, err)
	}
}

// A POST BY AN AUTHOR TAKEN OUT OF A PRIVATE ROOM AHEAD OF IT IS REFUSED: the
// membership that left her out landed from another node while this one's
// snapshot still had her in.
//
// THE REFUSAL NAMES THE ROOM AS A PERSON KNOWS IT, `#deal-room`, not by its id;
// its CLASS is the decide's for somebody outside a private room, not found,
// since a surface answers the verdict and the decide alike.
//
// Mutation: stop carrying MembersOnly on the post and the message lands; name
// the room by its id again and the sentence does; refuse it as forbidden and
// the class does.
func TestAPostByAnAuthorTakenOutOfAPrivateRoomAheadOfItIsRefused(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane", "kim"))
	room, err := r.store.CreateChannel(t.Context(), person("jane"), chatlet.NewChannel{
		Name: "deal-room", Kind: chatlet.KindPrivate, Members: members("kim"),
	})
	if err != nil {
		t.Fatalf("create the private room: %v", err)
	}
	r.drain()

	got, err := r.raced(peerOn(t, chatlet.ChannelSubject(room.Channel.ID), chatlet.OpMembers,
		"5e2c1b90-0000-7000-8000-00000000b001", chatlet.MemberSet{
			V: chatlet.DocumentVersion, Members: []chatlet.Member{{Handle: "kim"}},
		}),
		func(ctx context.Context) (chatlet.Written, error) {
			return r.store.Post(ctx, keyed(person("jane"), requested("k-1")),
				room.Channel.ID, chatlet.NewMessage{Body: "my last word"})
		})
	refused(t, r, "a post by an author taken out of the room", got, err,
		chatlet.ErrNotFound, chatlet.VerdictNotMember)
	if said := chatlet.Sentence(err); !strings.Contains(said, "#deal-room") ||
		strings.Contains(said, room.Channel.ID) {
		t.Errorf("the refusal reads %q, want it to name #deal-room and no id", said)
	}
	if n := r.count(`SELECT COUNT(*) FROM chat_messages WHERE channel_id = ? AND event = ''`,
		room.Channel.ID); n != 0 {
		t.Fatalf("the private room holds %d messages from an author not in it", n)
	}
}

// A REFUSED POST WAKES NOBODY, and an undecided one wakes as it always did.
//
// The change feed derives a wake from what this node's applier decided: a post
// it refused is in no room, so a seat woken for it would open the room to
// answer words nobody can read. Where this node has not decided the record —
// its applier further behind than one pull, or the decisions unreadable — the
// wake is the record's, because a feed that waited for an applier would make
// the company's notifications wait on the slowest data node.
//
// Mutation: ignore the verdict in Translator.landed and the refused post
// wakes; withhold the wake where nothing is decided and the lagging case goes
// quiet.
func TestARefusedPostWakesNobodyAndAnUndecidedOneWakesAsBefore(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane"))
	room := r.room(person("jane"), "launch", "grace")
	said, err := r.store.Post(t.Context(), keyed(person("jane"), requested("k-1")),
		room.Channel.ID, chatlet.NewMessage{Body: "@grace can you look?",
			Mentions: []string{"grace"}})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	r.drain()
	saidAt := r.consumed
	archived := true
	_, err = r.raced(peerOn(t, chatlet.ChannelSubject(room.Channel.ID), chatlet.OpPatch,
		"5e2c1b90-0000-7000-8000-00000000a002",
		chatlet.ChannelPatch{V: chatlet.DocumentVersion, Archived: &archived}),
		func(ctx context.Context) (chatlet.Written, error) {
			return r.store.Post(ctx, keyed(person("jane"), requested("k-2")),
				room.Channel.ID, chatlet.NewMessage{Body: "@grace still there?",
					Mentions: []string{"grace"}})
		})
	if !errors.Is(err, chatlet.ErrArchived) {
		t.Fatalf("the raced post was answered %v, so nothing below is under test", err)
	}
	refusedAt := r.consumed

	decided := chatlet.NewTranslator(chatlet.NodeDecisions{Estate: r.db.Reader(),
		Applied: r.waiter})
	if _, wake, err := decided.Translate(t.Context(), r.feedRecord(refusedAt)); err != nil ||
		wake {
		t.Errorf("a post the applier refused woke somebody (%v)", err)
	}
	if _, wake, err := decided.Translate(t.Context(), r.feedRecord(saidAt)); err != nil ||
		!wake {
		t.Errorf("a post the applier applied woke nobody (%v) — %s", err, said.ChangeID)
	}

	// AN APPLIER FURTHER BEHIND THAN ONE PULL is not waited for, and the
	// wake is the record's.
	lagging := chatlet.NewTranslator(chatlet.NodeDecisions{Estate: r.db.Reader(),
		Applied: behind{}})
	started := time.Now()
	rec := r.feedRecord(refusedAt)
	rec.Position += uint64(chatlet.DecisionLagRecords) + 1
	if _, wake, err := lagging.Translate(t.Context(), rec); err != nil || !wake {
		t.Errorf("a post this node has not decided woke nobody (%v)", err)
	}
	if took := time.Since(started); took >= chatlet.DecisionWait {
		t.Errorf("the feed waited %v for an applier a pull behind the record", took)
	}

	// AND DECISIONS THAT CANNOT BE READ FAIL OPEN, rather than leave a
	// person untold.
	unread := chatlet.NewTranslator(chatlet.NodeDecisions{})
	if _, wake, err := unread.Translate(t.Context(), r.feedRecord(refusedAt)); err != nil ||
		!wake {
		t.Errorf("a post whose verdict could not be read woke nobody (%v)", err)
	}
}

// A VERDICT IS READ FROM THE ROWS THE FEED WAITED FOR: where a snapshot replaced them in between they are waited for
// again, and over a second one there is no answer, so the wake is the record's.
//
// Mutation: read the verdict without asking whether the file is the same, and the second case waits once.
func TestAVerdictIsReadFromTheRowsTheFeedWaitedFor(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane"))
	room := r.room(person("jane"), "launch", "grace")
	if _, err := r.store.Post(t.Context(), keyed(person("jane"), requested("k-1")), room.Channel.ID,
		chatlet.NewMessage{Body: "hello"}); err != nil {
		t.Fatal(err)
	}
	r.drain()
	rec := r.feedRecord(r.consumed)
	at := statelog.Position{Stream: rec.Stream, Generation: uint32(rec.Gen), Seq: rec.Position}
	for swaps, answers := range []bool{true, true, false} {
		applied := &replacing{chatWaiter: r.waiter, r: r, swaps: swaps}
		v, ok, err := chatlet.NodeDecisions{Estate: r.db.Reader(), Applied: applied}.Decided(t.Context(), rec.ID, at)
		if err != nil || ok != answers || applied.waits != min(swaps+1, 2) {
			t.Errorf("over %d replaced files it answered %q, %v (%v) after %d waits, want an answer %v after %d",
				swaps, v, ok, err, applied.waits, answers, min(swaps+1, 2))
		}
	}
}

// NOTHING IS WAITED FOR ON AN APPLIER A GENERATION BEHIND: it gets to the record by a snapshot or a
// row that reads again, which no post waits for.
//
// Mutation: wait, and every wake is two seconds late.
func TestAVerdictOfALaterGenerationIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane"))
	applied := &replacing{chatWaiter: r.waiter, r: r}
	at := applied.Reached()
	at.Stream, at.Generation = chatlet.Domain{}.Stream().Name, at.Generation+1
	if _, ok, err := (chatlet.NodeDecisions{Estate: r.db.Reader(), Applied: applied}).Decided(t.Context(), "op-1", at); ok || err != nil || applied.waits != 0 {
		t.Errorf("= %v (%v) after %d waits, want no answer after none", ok, err, applied.waits)
	}
}

// replacing is an applier under which the file is replaced as each of the first swaps waits ends.
type replacing struct {
	*chatWaiter
	r            *writeRound
	swaps, waits int
}

func (w *replacing) WaitReached(ctx context.Context, at statelog.Position) error {
	err := w.chatWaiter.WaitReached(ctx, at)
	if w.waits++; w.waits <= w.swaps {
		if closed := w.r.node.CloseReplicated(); closed != nil {
			w.r.t.Fatal(closed)
		}
		if _, opened := w.r.node.OpenReplicated(ctx, 1); opened != nil {
			w.r.t.Fatal(opened)
		}
	}
	return err
}

// behind is an applier at the start of the log.
type behind struct{}

func (behind) Reached() statelog.Position {
	return statelog.Position{Stream: chatlet.Domain{}.Stream().Name}
}

func (behind) WaitReached(ctx context.Context, _ statelog.Position) error {
	<-ctx.Done()
	return ctx.Err()
}

// feedRecord is the record at seq as the change feed is handed it.
func (r *writeRound) feedRecord(seq uint64) changefeed.Record {
	r.t.Helper()
	_, payload, _, ok, err := r.log.At(r.t.Context(), seq)
	if err != nil || !ok {
		r.t.Fatalf("read record %d: %v (present: %v)", seq, err, ok)
	}
	body, verdict := r.verifier.Open(payload)
	if verdict != recordseal.Verified {
		r.t.Fatalf("record %d did not verify: %s", seq, verdict)
	}
	env, err := chatlet.DecodeEnvelope(body)
	if err != nil {
		r.t.Fatalf("decode record %d: %v", seq, err)
	}
	return changefeed.Record{ID: env.OpID, Position: seq,
		Stream: chatlet.Domain{}.Stream().Name, Gen: uint64(env.Gen),
		Key: env.Subject.String(), Payload: body}
}

// A VERDICT THE HORIZON LET GO IS UNKNOWN, NEVER DROPPED.
//
// A record with no verdict was dropped by every node's gate, or pruned past
// [chatlet.VerdictRetention]. The prune records how far back it reached, and an
// absence at or below that vouches for nothing: the writer answers `unknown`
// and unvouched, and the feed derives the wake from the record. An absence
// ABOVE it is the gate's, and a dropped post wakes nobody.
//
// Mutation: drop the watermark from writeVerdict, or stop reading it in
// verdictIn, and the retry is told its own eviction dropped it while the feed
// withholds the month-old post; write the watermark one position off and the
// prune is caught naming a position it did not remove.
func TestAVerdictTheHorizonLetGoIsUnknownNeverDropped(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane"))
	room := r.room(person("jane"), "launch", "grace")
	post := func(key, body string, mentions ...string) (chatlet.Written, error) {
		return r.store.Post(t.Context(), keyed(person("jane"), requested(key)),
			room.Channel.ID, chatlet.NewMessage{Body: body, Mentions: mentions})
	}
	said, err := post("k-1", "@grace can you look?", "grace")
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	r.drain()
	saidAt := r.consumed

	// A POST A GATE DROPS: the same words, from a node the fleet evicted
	// before they reached the log, which apply nowhere and write no verdict.
	operator := chatlet.Actor{Handle: "founder", Kind: chatlet.AuthorOperator,
		OperatorID: "founder"}
	if _, err := r.gate.EvictNode(t.Context(), operator, "op-evict", "node-b"); err != nil {
		t.Fatalf("EvictNode: %v", err)
	}
	r.drain()
	_, payload, _, ok, err := r.log.At(t.Context(), saidAt)
	if err != nil || !ok {
		t.Fatalf("read the post's record: %v (present: %v)", err, ok)
	}
	body, opened := r.verifier.Open(payload)
	if opened != recordseal.Verified {
		t.Fatalf("the post's record did not verify: %s", opened)
	}
	dropped, err := chatlet.Decode(body)
	if err != nil {
		t.Fatalf("decode the post's record: %v", err)
	}
	var words chatlet.MessagePost
	if err := json.Unmarshal(dropped.Mutation, &words); err != nil {
		t.Fatalf("decode the post: %v", err)
	}
	words.MessageID = "message-from-node-b"
	dropped.OpID, dropped.Writer = "5e2c1b90-0000-7000-8000-00000000c001", "node-b"
	dropped.Mutation = mustJSON(t, words)
	r.peerRecord(dropped)
	droppedAt := r.consumed
	if n := r.count(`SELECT COUNT(*) FROM chat_messages WHERE id = ?`,
		words.MessageID); n != 0 {
		t.Fatal("the evicted node's post applied, so nothing below is under test")
	}

	// A MONTH ON BY THE BROKER'S CLOCK, the next record's apply prunes the
	// first post's verdict — and says how far it reached.
	r.brokerShift = chatlet.VerdictRetention + time.Hour
	if _, err := post("k-2", "back after a month"); err != nil {
		t.Fatalf("post a month on: %v", err)
	}
	r.drain()
	if n := r.count(`SELECT COUNT(*) FROM chat_verdicts WHERE op_id = ?`,
		said.ChangeID); n != 0 {
		t.Fatalf("the month-old post still holds %d verdicts, so nothing below "+
			"is under test", n)
	}
	saidPacked := statelog.Position{Stream: chatlet.Domain{}.Stream().Name,
		Generation: said.Outcome.Position.Generation, Seq: saidAt}.Packed()
	if through := r.count(`SELECT through FROM chat_verdicts_lost WHERE id = 1`); int64(through) != saidPacked {
		t.Errorf("the prune says it reached %d, want %d — the position of the "+
			"one verdict it removed", through, saidPacked)
	}

	retried, err := post("k-1", "@grace can you look?", "grace")
	switch {
	case err != nil:
		t.Fatalf("the retry of the month-old post was answered %v — a decision "+
			"the horizon let go is no eviction of anybody", err)
	case retried.Outcome.Outcome != statelog.OutcomeUnknown || !retried.Outcome.Unvouched:
		t.Fatalf("the retry of the month-old post answered %+v, want `unknown` and "+
			"unvouched: whether it landed is no longer kept anywhere", retried.Outcome)
	case retried.Message.ID != "" || retried.Verdict != "" || !retried.Outcome.Position.IsZero():
		t.Errorf("an unknown answer names message %q, verdict %q and position %s",
			retried.Message.ID, retried.Verdict, retried.Outcome.Position)
	}

	decided := chatlet.NewTranslator(chatlet.NodeDecisions{Estate: r.db.Reader(),
		Applied: r.waiter})
	if _, wake, err := decided.Translate(t.Context(), r.feedRecord(saidAt)); err != nil ||
		!wake {
		t.Errorf("the month-old post woke nobody (%v) — a decision the horizon let "+
			"go is no decision, and the wake is the record's", err)
	}
	if _, wake, err := decided.Translate(t.Context(), r.feedRecord(droppedAt)); err != nil ||
		wake {
		t.Errorf("the post a gate dropped woke somebody (%v): above the prune's "+
			"reach, an absent verdict is still the gate's", err)
	}
	// THE CONTROL: the dropped post is one that WOULD wake grace, so the
	// silence above is the verdict's.
	if _, wake, err := chatlet.NewTranslator(chatlet.NodeDecisions{}).Translate(t.Context(),
		r.feedRecord(droppedAt)); err != nil || !wake {
		t.Fatalf("the dropped post would wake nobody undecided either (%v), so "+
			"nothing above is under test", err)
	}
}
