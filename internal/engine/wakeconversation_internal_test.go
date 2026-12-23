package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// prioritize is the words a person posted twice, in two threads of one room.
const prioritize = "please prioritize this work for me and set a due date for it in the next 8 hours"

// threadKey is the conversation identity of room's thread under root.
func threadKey(room, root string) string {
	return chatlet.MessageConversation(chatlet.Channel{ID: room, Kind: chatlet.KindPublic},
		chatlet.Message{ID: root + "-reply", ThreadRoot: root})
}

// chatReply publishes to swe's inbox author's reply in room's thread under
// root, reaching swe for reason, as the chat parser and the notification
// service deliver it; its message id is root-reason.
func (r *routerRig) chatReply(t *testing.T, author, room, root, words string, reason chatlet.Reason) *events.Event {
	t.Helper()
	record := chatlet.MutationRecord{
		RecordEnvelope: chatlet.RecordEnvelope{
			V: chatlet.RecordVersion, OpID: "op-" + room + root + string(reason) + words,
			Subject: chatlet.MessageSubject(room), Op: chatlet.OpPost, Writer: "node-a",
		},
		Actor: author, ActorKind: chatlet.AuthorHuman,
		Notify: &chatlet.Notify{
			MessageID: root + "-" + string(reason), ChannelID: room, ChannelName: "launch",
			ChannelKind: chatlet.KindPublic, ThreadRoot: root, Author: author,
			AuthorKind: chatlet.AuthorHuman, Excerpt: words,
			Recipients: []chatlet.Recipient{{Handle: "swe", Reason: reason}},
		},
	}
	payload, err := chatlet.Encode(record)
	if err != nil {
		t.Fatal(err)
	}
	delivery, wake, err := chatlet.NewTranslator(nil).Translate(t.Context(),
		changefeed.Record{Payload: payload, Key: record.Subject.Wire()})
	if err != nil || !wake {
		t.Fatalf("the chat record relayed nothing: %v", err)
	}
	ev := deliveredTo(t, r.e.Company().Org, r.e.notify.registry, "swe",
		rawDelivery(t, chatlet.Source, delivery.Body))
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// takenReceipts records each take the engine writes, or refuses every one,
// signalling each on landed.
type takenReceipts struct {
	mu     sync.Mutex
	took   []string
	landed chan struct{}
}

// await is every take once n have landed, or the test's end.
func (k *takenReceipts) await(t *testing.T, n int) []string {
	t.Helper()
	for len(k.all()) < n {
		select {
		case <-k.landed:
		case <-t.Context().Done():
			t.Fatalf("%d takes landed, want %d", len(k.all()), n)
		}
	}
	return k.all()
}

func (k *takenReceipts) TakeReceipt(_ context.Context, actor chatlet.Actor, room, message, handle string,
	as chatlet.Taken) (chatlet.Written, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if actor.Kind != chatlet.AuthorSystem {
		return chatlet.Written{}, errors.New("a take written as somebody other than the engine")
	}
	k.took = append(k.took, handle+" "+string(as)+" "+room+"/"+message)
	k.landed <- struct{}{}
	return chatlet.Written{}, nil
}

func (k *takenReceipts) all() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.took)
}

// busyInThread is a rig whose run of swe works for boss, a person who leads it,
// in room-1's thread under root-a, every take recorded through the engine's
// hand-over.
func busyInThread(t *testing.T) (*routerRig, *takenReceipts) {
	t.Helper()
	r := chartRigFor(t, newRouterRigFor(t, "boss", threadKey("room-1", "root-a")))
	takes := &takenReceipts{landed: make(chan struct{}, 8)}
	r.e.receipts = takes
	r.runs.telling(func(ctx context.Context, handle string, took tookWakes) {
		r.e.tookOver(ctx, handle, took)
		r.handed <- took
	})
	return r, takes
}

// withDirector adds Director to r's chart, a person who manages boss and so
// leads swe without being its run's requester.
func withDirector(r *routerRig) {
	company := *r.e.Company()
	chart := &org.Organization{Name: "Acme", Roles: append(slices.Clone(company.Org.Roles),
		&org.Role{Name: "Director", Kind: org.KindHuman, Manages: []string{"boss"}})}
	company.Org = chart
	r.e.epoch.current.Store(&company)
	r.e.notify.registry = notify.NewRegistry(chart, nil)
}

// runsAlone reports whether ev's delivery still runs as a turn of its own.
func runsAlone(t *testing.T, r *routerRig, ev *events.Event) bool {
	t.Helper()
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	surviving, _ := d.dropWorked(t.Context(), "swe", []*events.Event{ev})
	return len(surviving) == 1
}

// THE SAME WORDS IN ANOTHER THREAD ARE ANOTHER MESSAGE. A person who leads the
// seat, whom its run works for, posts in another thread the words the run was
// asked in its own: said to the seat they join the run, as any message a lead
// puts to it does, and a reply there that asks the seat nothing is about no
// run's work and gets a turn of its own, its receipt saying nothing of the run.
//
// Mutation: match a conversation by its room, or its words, and the reply joins.
func TestTheSameWordsFromAnotherThreadAreAnotherMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, room string
		reason     chatlet.Reason
		joins      bool
	}{
		{"a reply in another thread the seat follows", "room-1", chatlet.ReasonReply, false},
		{"a reply in another room", "room-2", chatlet.ReasonReply, false},
		{"a mention in another thread", "room-1", chatlet.ReasonMention, true},
		{"a mention in another room", "room-2", chatlet.ReasonMention, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, takes := busyInThread(t)
			other := r.chatReply(t, "boss", tc.room, "root-b", prioritize, tc.reason)
			route := newSeatRoute()
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, route)
			if !route.memo.done(r.job, other.ID.String()) {
				t.Error("the message is undecided, so every read weighs it again")
			}
			if got := slices.Contains(r.filed(t), other.ID.String()); got != tc.joins {
				t.Errorf("filed on the run's record %v, want %v", got, tc.joins)
			}
			if got := takes.all(); !runsAlone(t, r, other) || len(got) != 0 {
				t.Errorf("unread, its receipt says the running turn took it (%v), or its delivery runs no turn", got)
			}
		})
	}
}

// A PERSON'S MESSAGE A RUNNING TURN READ SAYS SO ON ITS RECEIPT, WHOEVER WROTE
// IT, and says nothing before: the requester's, director's, who leads the seat
// and is not the requester, and ceo's, who leads nothing. Once read it is
// claimed, so its delivery runs no turn.
//
// Mutation: drop the take from the hand-over, or say it at the filing, and a
// case goes red.
func TestAPersonsMessageTakenByARunningTurnSaysSoOnItsReceipt(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"boss", "director", "ceo"} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			r, takes := busyInThread(t)
			withDirector(r)
			said := r.chatReply(t, writer, "room-1", "root-a", "@swe use staging", chatlet.ReasonMention)
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
			if got := takes.all(); len(got) != 0 || !runsAlone(t, r, said) {
				t.Fatalf("the receipt says %v before the run read the message, or it was claimed", got)
			}
			readTheWake(t, r)
			if runsAlone(t, r, said) {
				t.Error("the read message still runs as a turn of its own")
			}
			if got := takes.await(t, 1); !slices.Equal(got, []string{"swe joined room-1/root-a-mention"}) {
				t.Errorf("the read message's receipt says %v, want joined", got)
			}
		})
	}
}

// readTheWake has run-1's job read and settle the one wake on its record, as
// its harness's hook does, and waits for the engine's hand-over.
func readTheWake(t *testing.T, r *routerRig) {
	t.Helper()
	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, 1)
	read := box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall())
	settled, err := r.store.SettleHook(t.Context(), "run-1", sandbox.HookSettle{Launch: r.job,
		Held: []string{takeOf(t, read)}})
	if err != nil {
		t.Fatal(err)
	}
	r.runs.confirmed(t.Context(), mustRow(t, r.store, "run-1"), settled)
	<-r.handed
}

// A SAME-THREAD DUPLICATE FROM THE RUN'S REQUESTER JOINS: filed on the run's
// record, and once read it is claimed, its delivery skipped joined and its
// receipt saying so.
//
// Mutation: drop a wake whose words the run was given already, or leave it
// running beside the run, and this goes red.
func TestASameThreadDuplicateStillJoinsTheRunningRun(t *testing.T) {
	t.Parallel()
	r, takes := busyInThread(t)
	again := r.chatReply(t, "boss", "room-1", "root-a", "@swe "+prioritize, chatlet.ReasonMention)
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
	if got := r.filed(t); !slices.Equal(got, []string{again.ID.String()}) {
		t.Fatalf("the record holds wakes %v, want the duplicate", got)
	}
	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, 1)
	read := box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall())
	settled, err := r.store.SettleHook(t.Context(), "run-1", sandbox.HookSettle{Launch: r.job,
		Held: []string{takeOf(t, read)}})
	if err != nil {
		t.Fatal(err)
	}
	r.runs.confirmed(t.Context(), mustRow(t, r.store, "run-1"), settled)
	<-r.handed
	if runsAlone(t, r, again) {
		t.Error("the read duplicate still runs as a turn of its own")
	}
	if got := takes.await(t, 1); !slices.Equal(got, []string{"swe joined room-1/root-a-mention"}) {
		t.Errorf("the duplicate's receipt says %v, want joined", got)
	}
}
