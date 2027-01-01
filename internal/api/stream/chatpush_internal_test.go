package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/presence"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE CHAT ARM'S TESTS ARE INTERNAL, because what they protect is a decision
// taken between a committed record and a socket's own queue — the watcher
// registry, the visibility filter and the presence gather — none of which has
// an exported surface to drive it through. The alternative is a real
// WebSocket per case to assert that a private room did NOT arrive, which is a
// test that passes for the wrong reason whenever the socket is slow. The
// socket's own joining of the hub is held at the end of this file, through
// the handler's serveSocket.

// permissiveRooms answers every room it holds, with this viewer's membership,
// AND DECIDES NOTHING.
//
// That is the whole point of the fixture. The real reader refuses a room the
// viewer may not read as `not found`, so a stub that did the same would make
// every case below pass with the filter deleted — the thing under test is
// what [ChatHub.maySee] does with a room it was handed.
type permissiveRooms struct {
	rooms   map[string]chatlet.Channel
	members map[string][]string
	err     error
}

func (p permissiveRooms) Channel(_ context.Context, viewer, channelID string,
	_ statelog.Freshness) (chatlet.ChannelDetail, error) {

	if p.err != nil {
		return chatlet.ChannelDetail{}, p.err
	}
	room, held := p.rooms[channelID]
	if !held {
		return chatlet.ChannelDetail{}, errors.New("no such room")
	}
	return chatlet.ChannelDetail{
		Channel: room,
		Member:  slices.Contains(p.members[channelID], viewer),
	}, nil
}

// ChannelHere answers as Channel does: which of the two reads a pass makes is
// [recordingRooms]' concern, not the filter's.
func (p permissiveRooms) ChannelHere(ctx context.Context, viewer, channelID string,
	fresh statelog.Freshness) (chatlet.ChannelDetail, error) {
	return p.Channel(ctx, viewer, channelID, fresh)
}

// The two rooms every case here holds, by the ids a room has: UUIDs, so a
// room's presence can be told on the hub (internal/presence names a room by
// one).
var (
	privateRoom = uuid.NewSHA1(uuid.NameSpaceURL, []byte("chat-suite-private")).String()
	publicRoom  = uuid.NewSHA1(uuid.NameSpaceURL, []byte("chat-suite-public")).String()
)

// twoRooms is a private room alice is in and bob is not, plus a public one.
func twoRooms() permissiveRooms {
	return permissiveRooms{
		rooms: map[string]chatlet.Channel{
			privateRoom: {ID: privateRoom, Kind: chatlet.KindPrivate},
			publicRoom:  {ID: publicRoom, Kind: chatlet.KindPublic},
		},
		members: map[string][]string{privateRoom: {"alice"}},
	}
}

// chatClock is the instant every hub here is pinned to.
var chatClock = time.Unix(1_700_000_000, 0).UTC()

// hubOver builds a hub over rooms, on this node, at [chatClock], with a running
// presence hub of its own over an in-memory broker: the real hub, so a chat
// room's presence is certified through what carries it, never a stub that
// agrees with this package. The chat hub itself is not started, so a case
// drives its committed half by hand; one about presence starts it
// ([liveHubOver]), which is what hears the presence hub's fan-outs.
func hubOver(t *testing.T, rooms ChatRooms) *ChatHub {
	t.Helper()
	return NewChatHub(ChatHubOptions{
		Rooms:    func() ChatRooms { return rooms },
		Presence: presenceHub(t, memory.NewBroker(), "node-a"),
		Now:      func() time.Time { return chatClock },
	})
}

// liveHubOver is [hubOver], started.
func liveHubOver(t *testing.T, rooms ChatRooms) *ChatHub {
	t.Helper()
	h := hubOver(t, rooms)
	h.Start(t.Context())
	t.Cleanup(h.Stop)
	return h
}

// presenceHub is one node's running presence hub over broker, fanning out at
// once and lapsing a typing line in a blink, so a case waits milliseconds.
func presenceHub(t *testing.T, broker *memory.Broker, node string) *presence.Hub {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	wire, err := signedask.NewOneWay[presence.Frame](presence.Channel,
		recordseal.OneKey("k1", "the chat arm suite's fleet key material"),
		presence.FrameClockAllowance)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := presence.New(presence.Options{Queue: q, Wire: wire, Node: node,
		AskBudget: 200 * time.Millisecond, Coalesce: 5 * time.Millisecond,
		Broadcast: 5 * time.Millisecond, TypingLapse: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Stop(context.Background()) })
	return hub
}

// chatPerson is a person acting as their own human seat and holding Chatlet
// — the one principal a socket is shown chat as. Their login is not their
// handle, as a person's never has to be.
func chatPerson(seat string) iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: seat + ".login", Kind: iam.KindPerson,
		Seat: seat, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantChatlet}}
}

// watcherFor is one socket of p's, joined to h as the handler joins it: built
// with p's audience and registered under the seat [chatViewerOf] names.
func watcherFor(t *testing.T, h *ChatHub, p iam.Principal) *Client {
	t.Helper()
	c := NewClient(NewAudience(p, nil))
	if !h.join(c, chatViewerOf(p)) {
		t.Fatalf("%s acting as %q was not joined", p.Login, p.Seat)
	}
	return c
}

// chatKinds is what a client was sent, in order, each frame applied to its
// [screen].
func chatKinds(c *Client) []Kind {
	var out []Kind
	for _, f := range drainClient(c) {
		screenOf(c).apply(f)
		out = append(out, f.Kind())
	}
	return out
}

// dataAs decodes one frame's `data` as a browser receives it.
func dataAs[T any](t *testing.T, f *Frame) T {
	t.Helper()
	var outer struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(f.Raw(), &outer); err != nil {
		t.Fatalf("decode %s: %v", f.Raw(), err)
	}
	var out T
	if err := json.Unmarshal(outer.Data, &out); err != nil {
		t.Fatalf("decode the %s frame's data %s: %v", f.Kind(), outer.Data, err)
	}
	return out
}

func post(channelID string, seq int64) chatlet.Applied {
	return chatlet.Applied{
		Position:   statelog.Position{Stream: topics.ChatLogStream, Generation: 1, Seq: uint64(seq)},
		Subject:    chatlet.MessageSubject(channelID),
		Op:         chatlet.OpPost,
		OpID:       "op-1",
		ChannelID:  channelID,
		MessageID:  "m-1",
		ChannelSeq: seq,
		Actor:      "alice",
		ActorKind:  chatlet.AuthorHuman,
		At:         chatClock,
	}
}

// recordingRooms is [permissiveRooms] that remembers which read each decision
// made, and at what freshness.
type recordingRooms struct {
	permissiveRooms
	mu    sync.Mutex
	reads []string
	fresh []statelog.Freshness
}

func (r *recordingRooms) record(read string, fresh statelog.Freshness) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, read)
	r.fresh = append(r.fresh, fresh)
}

func (r *recordingRooms) Channel(ctx context.Context, viewer, channelID string,
	fresh statelog.Freshness) (chatlet.ChannelDetail, error) {
	r.record("channel", fresh)
	return r.permissiveRooms.Channel(ctx, viewer, channelID, fresh)
}

func (r *recordingRooms) ChannelHere(ctx context.Context, viewer, channelID string,
	fresh statelog.Freshness) (chatlet.ChannelDetail, error) {
	r.record("here", fresh)
	return r.permissiveRooms.Channel(ctx, viewer, channelID, fresh)
}

// ---- the committed half ------------------------------------------------ //

// A COMMITTED FRAME IS DECIDED HERE, AT ITS BATCH'S OWN POSITION; PRESENCE IS
// NOT.
//
// The batch is this node's applier's, so its copy holds it — while the
// estate's ordinary walk asks a peer first whenever that copy lags, which a
// burst is what causes, making every decision a round trip to a node that may
// not have applied the record. And the floor holds whichever copy answers to
// the batch: one that had not applied a membership change would decide against
// the rows from before it. A presence decision is about no record, so it reads
// whichever copy the walk prefers, at no floor.
func TestACommittedFrameIsDecidedHereAtItsBatchsPosition(t *testing.T) {
	t.Parallel()
	rooms := &recordingRooms{permissiveRooms: twoRooms()}
	h := hubOver(t, rooms)
	alice := watcherFor(t, h, chatPerson("alice"))
	watcherFor(t, h, chatPerson("bob"))

	h.fan(t.Context(), []chatlet.Applied{post(privateRoom, 9), post(publicRoom, 7)})
	want := statelog.Position{Stream: topics.ChatLogStream, Generation: 1, Seq: 9}
	rooms.mu.Lock()
	reads, fresh := slices.Clone(rooms.reads), slices.Clone(rooms.fresh)
	rooms.reads, rooms.fresh = nil, nil
	rooms.mu.Unlock()
	if len(reads) == 0 {
		t.Fatal("the batch was decided without a read")
	}
	for i, read := range reads {
		if read != "here" || fresh[i].Level != statelog.ReadStale || fresh[i].Floor(want.Stream) != want || len(fresh[i].Floors) != 1 {
			t.Errorf("a committed frame was decided by %q at %+v, want this node's "+
				"copy first at stale from %v", read, fresh[i], want)
		}
	}

	h.presenceFrame(t.Context(), alice, publicRoom, presence.Viewing, presence.Focus{})
	rooms.mu.Lock()
	defer rooms.mu.Unlock()
	if len(rooms.reads) == 0 {
		t.Fatal("the presence join decided nothing, so the presence half asserts nothing")
	}
	for i, read := range rooms.reads {
		if read != "channel" || len(rooms.fresh[i].Floors) != 0 {
			t.Errorf("a presence decision was made by %q at %+v, want the walk's "+
				"own read at no floor", read, rooms.fresh[i])
		}
	}
}

// A FRAME FROM A PRIVATE ROOM NEVER REACHES SOMEBODY WHO IS NOT IN IT.
//
// This is the one failure this whole arm exists to prevent. Without the
// per-recipient filter a message in a private room is delivered to whoever
// happened to have a tab open — and the excerpt on the frame means the words
// themselves go with it.
func TestAChatFrameForAPrivateRoomNeverReachesANonMember(t *testing.T) {
	t.Parallel()
	h := hubOver(t, twoRooms())
	inside := watcherFor(t, h, chatPerson("alice"))
	outside := watcherFor(t, h, chatPerson("bob"))

	h.fan(t.Context(), []chatlet.Applied{post(privateRoom, 7)})

	if got := chatKinds(inside); !slices.Equal(got, []Kind{KindChatPosted}) {
		t.Errorf("the member was sent %v, want one %s", got, KindChatPosted)
	}
	if got := chatKinds(outside); len(got) != 0 {
		t.Errorf("a private room's message reached a non-member as %v", got)
	}
}

// A COMMITTED CHAT RECORD IS TIMED FROM ITS BROKER INSTANT WHEN A VIEWER IS
// SHOWN IT, AND NOT OTHERWISE.
//
// Change visibility is the record's storing to its push, and the record's own
// `at` is the broker's instant every node renders. A record in a room nobody
// watching may read was shown to nobody: no event, or a private room's every
// message would read as visible to the people it was kept from.
//
// Mutation: time the fan before it knows who was sent the frame, and the
// private room's record is timed.
func TestACommittedChatRecordIsTimedWhenAViewerIsShownIt(t *testing.T) {
	t.Parallel()
	judge := &stampsOf{}
	h := NewChatHub(ChatHubOptions{
		Rooms:      func() ChatRooms { return twoRooms() },
		Presence:   presenceHub(t, memory.NewBroker(), "node-a"),
		Objectives: judge,
		Now:        func() time.Time { return chatClock },
	})
	watcherFor(t, h, chatPerson("bob"))

	shown, hidden := post(publicRoom, 7), post(privateRoom, 8)
	shown.At, hidden.At = chatClock.Add(-time.Second), chatClock.Add(-2*time.Second)
	h.fan(t.Context(), []chatlet.Applied{shown, hidden})

	if got := judge.all(); !slices.Equal(got, []time.Time{shown.At}) {
		t.Errorf("chat pushes were timed from %v, want only the public room's record at %v",
			got, shown.At)
	}
}

// stampsOf is an objective meter that keeps every stamp it was handed for
// change visibility.
type stampsOf struct {
	mu     sync.Mutex
	stamps []time.Time
}

func (s *stampsOf) RecordSince(n objectives.Name, stamp time.Time, answered bool) {
	if n != objectives.ChangeVisibility || !answered {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stamps = append(s.stamps, stamp)
}

func (s *stampsOf) all() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stamps)
}

// A PERSON TAKEN OUT OF A PRIVATE ROOM IS TOLD IT CHANGED; NOBODY ELSE OUTSIDE IS.
//
// A frame is decided at its batch's own position, and that position is exactly
// where the removed stopped being able to read the room — so the visibility
// rule alone sent them nothing, and the room stayed in their rail, openable and
// badged, until something else made it read again. The record says who it took
// out ([chatlet.Applied.Removed]); they are sent the change, a frame naming no
// member, and somebody who was never in the room still is not.
func TestAPersonTakenOutOfAPrivateRoomIsToldItChanged(t *testing.T) {
	t.Parallel()
	rooms := twoRooms()
	// AT THE BATCH'S POSITION alice is already gone: the room's only member
	// is carol, who the same record kept.
	rooms.members[privateRoom] = []string{"carol"}
	h := hubOver(t, rooms)
	removed := watcherFor(t, h, chatPerson("alice"))
	kept := watcherFor(t, h, chatPerson("carol"))
	stranger := watcherFor(t, h, chatPerson("bob"))

	members := chatlet.Applied{
		Position:  statelog.Position{Stream: topics.ChatLogStream, Generation: 1, Seq: 12},
		Subject:   chatlet.ChannelSubject(privateRoom),
		Op:        chatlet.OpMembers,
		OpID:      "op-members",
		ChannelID: privateRoom,
		Actor:     "carol",
		ActorKind: chatlet.AuthorHuman,
		At:        chatClock,
		Removed:   []string{"alice"},
	}
	h.fan(t.Context(), []chatlet.Applied{members})

	frames := drainClient(removed)
	if len(frames) != 1 || frames[0].Kind() != KindChatMembershipChanged {
		t.Fatalf("the person taken out of the room was sent %v, want one %s — "+
			"their rail keeps the room until something else reads it again",
			frames, KindChatMembershipChanged)
	}
	if got := dataAs[ChatChange](t, frames[0]); got.ChannelID != privateRoom || got.OpID != "op-members" {
		t.Errorf("the removal frame is %+v, want the room's own membership record", got)
	}
	if got := chatKinds(kept); !slices.Equal(got, []Kind{KindChatMembershipChanged}) {
		t.Errorf("a member the record kept was sent %v", got)
	}
	if got := chatKinds(stranger); len(got) != 0 {
		t.Errorf("somebody never in the private room was sent %v about it", got)
	}
}

// A FRAME FROM A PUBLIC ROOM REACHES EVERY SEAT, joined or not, with the
// sequence that lets a client tell a frame it can apply from a hole it must
// refetch — and in ONE encode for all of them, since the frame is the same.
// Without the reach the filter could be "send nothing" and the case above
// would still pass.
func TestAChatFrameForAPublicRoomReachesEverySeatInOneEncode(t *testing.T) {
	t.Parallel()
	h := hubOver(t, twoRooms())
	joined := watcherFor(t, h, chatPerson("alice"))
	stranger := watcherFor(t, h, chatPerson("bob"))

	h.fan(t.Context(), []chatlet.Applied{post(publicRoom, 3)})

	var sent []*Frame
	for name, client := range map[string]*Client{"a member": joined, "a non-member": stranger} {
		got := drainClient(client)
		if len(got) != 1 {
			t.Fatalf("%s was sent %d frames for a public room", name, len(got))
		}
		change := dataAs[ChatChange](t, got[0])
		if change.ChannelSeq != 3 || change.MessageID != "m-1" ||
			change.ChannelID != publicRoom || change.Op != chatlet.OpPost {
			t.Errorf("%s was sent %+v", name, change)
		}
		sent = append(sent, got[0])
	}
	if sent[0] != sent[1] {
		t.Error("one committed frame to two viewers in one posture was encoded twice")
	}
}

// ONLY A PERSON ACTING AS THEIR SEAT, HOLDING CHAT, IS SHOWN CHAT — and the
// seat is the one they act as, never their login.
//
// A credential acting as itself (a Tier A token, a service account bound to
// none) is no seat: [chatlet.Visible] reads any non-empty viewer as somebody who
// may read every public room, so a login handed in as the viewer would be
// shown the company's conversation as nobody. An agent's own principal is a
// seat but no person. A person without the app is not its reader. None of
// them is registered at all; a machine the directory binds to a person is
// composed as that person and is.
func TestOnlyAPersonActingAsTheirSeatWithChatIsShownChat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		p    iam.Principal
		want string
	}{
		{"a person with chat", chatPerson("alice"), "alice"},
		{"a token the directory binds to a person", iam.Principal{Login: "ci-bot",
			Kind: iam.KindPerson, Seat: "alice", Via: "pat:7", Stage: iam.StageActive,
			Grants: []iam.Grant{iam.GrantChatlet}}, "alice"},
		{"a person without chat", iam.Principal{Login: "bob.login", Kind: iam.KindPerson,
			Seat: "bob", Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}}, ""},
		{"a credential acting as itself", iam.Principal{Login: "token:pipeline",
			Kind: iam.KindMachine, Stage: iam.StageActive, Grants: iam.AllGrants}, ""},
		{"an agent's own principal", iam.Principal{Login: "seat:agent-swe",
			Kind: iam.KindSeat, Seat: "agent-swe", Stage: iam.StageActive,
			Grants: []iam.Grant{iam.GrantChatlet}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := chatViewerOf(tc.p); got != tc.want {
				t.Fatalf("the viewer is %q, want %q", got, tc.want)
			}
			h := hubOver(t, twoRooms())
			c := NewClient(NewAudience(tc.p, nil))
			if joined := h.join(c, chatViewerOf(tc.p)); joined != (tc.want != "") {
				t.Fatalf("joined = %v", joined)
			}
			h.fan(t.Context(), []chatlet.Applied{post(publicRoom, 1)})
			if got := chatKinds(c); (len(got) == 1) != (tc.want != "") {
				t.Errorf("was sent %v", got)
			}
		})
	}
}

// AND A FRAME NEEDS THE READER'S `chatlet` WHATEVER THE HUB DECIDED: the
// audience's need is checked on the one fan-out every push leaves by, so a
// socket somehow joined without the app is still sent nothing. Without this
// the join above would be the only lock.
func TestAChatFrameNeedsItsReadersChatApp(t *testing.T) {
	t.Parallel()
	h := hubOver(t, twoRooms())
	withoutChat := iam.Principal{Login: "bob.login", Kind: iam.KindPerson, Seat: "bob",
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}}
	c := NewClient(NewAudience(withoutChat, nil))
	h.join(c, "bob")
	h.fan(t.Context(), []chatlet.Applied{post(publicRoom, 1)})
	h.Reread()
	h.reread(t.Context())
	if got := chatKinds(c); len(got) != 0 {
		t.Errorf("a reader without Chatlet was sent %v", got)
	}
	for _, kind := range ChatPushKinds() {
		if NewAudience(withoutChat, nil).Receives(kind) {
			t.Errorf("%s reaches a reader without chat", kind)
		}
		if !NewAudience(chatPerson("alice"), nil).Receives(kind) {
			t.Errorf("%s does not reach a reader with chat", kind)
		}
	}
}

// A VISIBILITY DECISION THAT CANNOT BE MADE FAILS CLOSED.
//
// A store that will not answer is not permission to show a transcript. The
// screen repairs itself on its next read.
func TestAFrameWhoseVisibilityCannotBeDecidedIsWithheld(t *testing.T) {
	t.Parallel()
	broken := twoRooms()
	broken.err = errors.New("this node is behind the log")
	h := hubOver(t, broken)
	client := watcherFor(t, h, chatPerson("alice"))

	h.fan(t.Context(), []chatlet.Applied{post(publicRoom, 1)})

	if got := chatKinds(client); len(got) != 0 {
		t.Errorf("a frame went out on a read that failed: %v", got)
	}
}

// AND NO ROOM READER IS NO FRAME AT ALL: a node whose Chatlet half is not
// up cannot decide, and a filter that cannot be run is not permission to skip
// it.
func TestAHubWithNoRoomReaderSendsNothing(t *testing.T) {
	t.Parallel()
	h := NewChatHub(ChatHubOptions{Rooms: func() ChatRooms { return nil }})
	client := watcherFor(t, h, chatPerson("alice"))
	h.fan(t.Context(), []chatlet.Applied{post(publicRoom, 1)})
	if got := chatKinds(client); len(got) != 0 {
		t.Errorf("a frame went out with no room reader: %v", got)
	}
}

// EVERY OP IS EITHER A FRAME OR NAMED AS THE FRAMEWORK'S OWN.
//
// An eviction, a generation, a barrier and the trim's trimmed record change no
// room; a default arm that pushed them would put a frame with no case on every
// open socket. And every op that is about a conversation has a kind — over the
// domain's own list, so an op added there is a decision made here rather than
// a gesture silently invisible on every screen.
func TestEveryChatOpIsAFrameOrTheFrameworksOwn(t *testing.T) {
	t.Parallel()
	machinery := []chatlet.OpKind{
		chatlet.OpEviction, chatlet.OpGeneration, chatlet.OpBarrier, chatlet.OpTrimmed,
	}
	for _, op := range chatlet.OpKinds {
		kind, push := chatPushKind(op)
		switch {
		case slices.Contains(machinery, op) && push:
			t.Errorf("the framework's %s would be pushed as %q", op, kind)
		case !slices.Contains(machinery, op) && !push:
			t.Errorf("%s reaches no open screen", op)
		case push && RouteOf(kind) != RouteViewer:
			t.Errorf("%s is pushed as %q, which is not routed per viewer", op, kind)
		}
	}
}

// EVERY VIEWER-ROUTED KIND IS THE CHAT HUB'S, AND EACH HAS A PRODUCER.
//
// A kind routed per viewer that nothing here produces is a route nobody
// takes; one this hub produces that the route table sends another way would
// be fanned out by route — a private room on every tab. The committed records'
// kinds come from [chatPushKind]; presence and a person's read state have a
// path each, held by their own cases below.
func TestEveryViewerRoutedKindIsTheChatHubsAndProduced(t *testing.T) {
	t.Parallel()
	produced := map[Kind]bool{KindChatPresence: true, KindChatCursorMoved: true}
	for _, op := range chatlet.OpKinds {
		if kind, push := chatPushKind(op); push {
			produced[kind] = true
		}
	}
	routed := map[Kind]bool{}
	for kind, route := range routes {
		if route == RouteViewer {
			routed[kind] = true
		}
	}
	listed := map[Kind]bool{}
	for _, kind := range ChatPushKinds() {
		listed[kind] = true
	}
	for name, set := range map[string]map[Kind]bool{
		"produced": produced, "routed per viewer": routed,
	} {
		if !maps.Equal(set, listed) {
			t.Errorf("the kinds %s are %v, want exactly ChatPushKinds %v",
				name, slices.Sorted(maps.Keys(set)), slices.Sorted(maps.Keys(listed)))
		}
	}
	for kind := range listed {
		if need, _ := NeedOf(kind); need != NeedChatlet {
			t.Errorf("%s is read by %q, want Chatlet", kind, need)
		}
	}
}

// A CHAT FRAME IS NEVER BROADCAST. The shared fan-out is over every open
// socket, so a chat kind handed to it is a private room on every tab — and it
// is refused there, whoever calls it.
func TestAChatFrameIsNeverBroadcast(t *testing.T) {
	t.Parallel()
	hub := NewHub()
	defer hub.Close()
	reader := NewClient(NewAudience(chatPerson("alice"), nil))
	hub.Register(reader)
	for _, kind := range ChatPushKinds() {
		hub.Broadcast(Push(kind, ChatChange{ChannelID: privateRoom}, chatClock))
	}
	if got := chatKinds(reader); len(got) != 0 {
		t.Errorf("a broadcast delivered chat frames %v", got)
	}
}

// A DEGRADED NODE SENDS NO CHAT FRAME: its copy is the one nobody vouches for,
// and a degraded client keeps only what answers it and the health frame.
//
// AND A COMMITTED FRAME IT WILL NEVER BE SENT COSTS NO VISIBILITY READ: the
// posture is asked before the room is, so a degraded node — every socket on it
// degraded — does not read a room through the router for every batch only to
// withhold each frame. Its presence frame still joins the room, which is why it
// may read; what the room is pushed is withheld from it all the same.
func TestADegradedClientIsSentNoChatFrame(t *testing.T) {
	t.Parallel()
	rooms := &recordingRooms{permissiveRooms: twoRooms()}
	h := hubOver(t, rooms)
	client := watcherFor(t, h, chatPerson("alice"))
	if !client.SetPosture(FrameDegraded) {
		t.Fatal("the posture did not take")
	}
	h.fan(t.Context(), []chatlet.Applied{post(publicRoom, 1)})
	rooms.mu.Lock()
	read := slices.Clone(rooms.reads)
	rooms.mu.Unlock()
	if len(read) != 0 {
		t.Errorf("a committed frame no socket would be sent read its room: %v", read)
	}
	h.presenceFrame(t.Context(), client, publicRoom, presence.Viewing, presence.Focus{})
	if got := chatKinds(client); len(got) != 0 {
		t.Errorf("a degraded client was sent %v", got)
	}
}

// ---- a gap -------------------------------------------------------------- //

// A GAP IS A RE-READ OF EVERY ROOM, FOR EVERY WATCHER: one `chat_room_changed`
// naming no room, since nothing between is replayed and a frame per room
// would need to know what every screen holds. A socket not joined is told
// nothing, as it is told nothing else.
func TestAGapTellsEveryWatcherToReadItsRoomsAgain(t *testing.T) {
	t.Parallel()
	h := hubOver(t, twoRooms())
	h.Start(t.Context())
	t.Cleanup(h.Stop)
	alice := watcherFor(t, h, chatPerson("alice"))
	bob := watcherFor(t, h, chatPerson("bob"))
	stranger := NewClient(NewAudience(chatPerson("carol"), nil))

	h.Reread()
	for name, c := range map[string]*Client{"alice": alice, "bob": bob} {
		f := nextFrame(t, c, KindChatRoomChanged)
		if change := dataAs[ChatChange](t, f); change.ChannelID != "" {
			t.Errorf("%s's gap names room %q, want none", name, change.ChannelID)
		}
	}
	if got := chatKinds(stranger); len(got) != 0 {
		t.Errorf("a socket not joined was told %v", got)
	}
}

// nextFrame waits for a client's next frame of kind, failing after a bound.
func nextFrame(t *testing.T, c *Client, kind Kind) *Frame {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f, open := <-c.Out():
			if !open {
				t.Fatalf("the client was closed waiting for %s", kind)
			}
			screenOf(c).apply(f)
			if f.Kind() == kind {
				return f
			}
		case <-deadline:
			t.Fatalf("no %s frame within five seconds", kind)
		}
	}
}

// THE APPLIER IS NEVER BLOCKED BY THE FAN-OUT, AND WHAT IT DROPS IS REPAIRED.
//
// [ChatHub.Applied] runs on the applier's goroutine between batches; waiting
// on a slow fan-out would make the node's LOG apply slowly and, past the
// deferral grace, shed its seats. So a full buffer drops, says so, and owes
// every screen the covering re-read: the last messages before a quiet spell
// would otherwise be missing until a reload, since only a later message
// reveals a gap in a room's sequence.
//
// This case HANGS rather than fails if the drop becomes a wait: there is no
// bound to assert against a deadlock.
func TestTheApplierIsNeverBlockedAndADropIsRepaired(t *testing.T) {
	t.Parallel()
	h := hubOver(t, twoRooms())
	client := watcherFor(t, h, chatPerson("alice"))

	// Nothing is draining: no loop is running, which is exactly the state
	// a node in a burst is in for a moment.
	for i := range chatAppliedQueue * 2 {
		h.Applied([]chatlet.Applied{post(publicRoom, int64(i))})
	}
	h.mu.Lock()
	dropped := h.dropped
	h.mu.Unlock()
	if dropped.total == 0 {
		t.Fatal("nothing was dropped, so the buffer either grew without bound " +
			"or the applier waited")
	}
	if dropped.said.IsZero() {
		t.Error("the drops were counted and said nowhere while the hub ran")
	}
	if !h.rereadOwed.Load() {
		t.Fatal("a dropped batch owes no screen a re-read")
	}
	h.Start(t.Context())
	t.Cleanup(h.Stop)
	if change := dataAs[ChatChange](t, nextFrame(t, client, KindChatRoomChanged)); change.ChannelID != "" {
		t.Errorf("the repair names room %q, want every room", change.ChannelID)
	}
}

// A DROP IS SAID WHILE IT IS HAPPENING, AND NOT ONCE PER FRAME.
//
// The first drop writes a line at once; drops inside [chatDropReportEvery] of
// it are counted for the next; the first drop past the window says everything
// since; and what is left when the hub stops is said then.
func TestADropIsSaidAsItHappensAtMostOncePerWindow(t *testing.T) {
	t.Parallel()
	var d dropTally
	at := time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC)
	if n := d.drop(at); n != 1 {
		t.Fatalf("the first drop is said as %d, want 1 at once", n)
	}
	for i := range 5 {
		if n := d.drop(at.Add(time.Duration(i+1) * time.Second)); n != 0 {
			t.Fatalf("a drop inside the window wrote a line of %d", n)
		}
	}
	if n := d.drop(at.Add(chatDropReportEvery)); n != 6 {
		t.Errorf("the first drop past the window says %d, want the 5 held and itself", n)
	}
	d.drop(at.Add(chatDropReportEvery + time.Second))
	if n := d.rest(); n != 1 || d.total != 8 {
		t.Errorf("the hub's last word says %d of %d, want the 1 no line said of 8", n, d.total)
	}
	if n := d.rest(); n != 0 {
		t.Errorf("a second last word repeats %d", n)
	}
}

// ---- a person's own read state ------------------------------------------ //

// A PERSON'S READ STATE REACHES THEIR OWN SOCKETS AND NOBODY ELSE'S, pushed
// from the coordination record itself — the twin the engine's suite certifies
// — on a node serving sockets: a flush through any surface on any node is a
// record every node's watch hears.
func TestAReadStateReachesOnlyItsOwnPersonsSockets(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	h := NewChatHub(ChatHubOptions{
		Rooms: func() ChatRooms { return twoRooms() }, Reads: fleet,
		Now: func() time.Time { return chatClock },
	})
	h.Start(t.Context())
	t.Cleanup(h.Stop)
	// JOINED BEFORE THE WATCH BEGINS, whose first answer names neither: the
	// state each is sent at its marker says that the watch hears from here on.
	mine := watcherFor(t, h, chatPerson("alice"))
	other := watcherFor(t, h, chatPerson("bob"))
	h.AttachSockets()
	for who, client := range map[string]*Client{"alice": mine, "bob": other} {
		got := dataAs[ChatRead](t, nextFrame(t, client, KindChatCursorMoved))
		if got.Handle != who || got.Revision != 0 || !got.Replaces {
			t.Fatalf("%s, with no record yet, was sent %+v as the watch began", who, got)
		}
	}

	written, err := fleet.AdvanceChatRead(t.Context(), "alice", coord.ChatReadDelta{
		Cursors: map[string]int64{publicRoom: 7}, At: chatClock,
	})
	if err != nil {
		t.Fatal(err)
	}
	pushed := dataAs[ChatRead](t, nextFrame(t, mine, KindChatCursorMoved))
	if pushed.Handle != "alice" || pushed.Cursors[publicRoom] != 7 ||
		pushed.Revision != written.Revision || pushed.Replaces {
		t.Errorf("the push is %+v, want alice's state at revision %d, which orders it", pushed,
			written.Revision)
	}
	// AND NOT BOB'S: a write of his own, after hers, is what he hears first.
	if _, err := fleet.AdvanceChatRead(t.Context(), "bob", coord.ChatReadDelta{
		Mute: []string{publicRoom}, At: chatClock,
	}); err != nil {
		t.Fatal(err)
	}
	if got := dataAs[ChatRead](t, nextFrame(t, other, KindChatCursorMoved)); got.Handle != "bob" {
		t.Errorf("bob's socket was handed %s's read state", got.Handle)
	}
}

// AND WHAT IS PUSHED IS THE PERSON'S OWN STATE: never the reconcile's absence
// stamp, which is the sweep's machinery, and nothing for a forgotten record,
// whose seat left the company and whose sockets closed with it.
func TestAPushedReadStateIsThePersonsOwn(t *testing.T) {
	t.Parallel()
	h := hubOver(t, twoRooms())
	client := watcherFor(t, h, chatPerson("alice"))
	stamped := coord.ChatReadState{Cursors: map[string]int64{publicRoom: 3},
		Revision: 5, Absence: coord.Absence[coord.InChatReads]{Absent: true,
			Since: coord.StoredOn[coord.InChatReads](chatClock)}}

	h.pushRead(coord.ChatReadUpdate{Handle: "alice", State: &stamped}, false)
	frames := drainClient(client)
	if len(frames) != 1 {
		t.Fatalf("the update pushed %d frames", len(frames))
	}
	var raw map[string]any
	if err := json.Unmarshal(frames[0].Raw(), &raw); err != nil {
		t.Fatal(err)
	}
	if data, _ := raw["data"].(map[string]any); data == nil || data["absent_since"] != nil || data["absent"] != nil {
		t.Errorf("the push carries the reconcile's stamp: %v", raw["data"])
	}

	h.pushRead(coord.ChatReadUpdate{Handle: "alice", State: nil}, false)
	if got := chatKinds(client); len(got) != 0 {
		t.Errorf("a forgotten record pushed %v", got)
	}
}

// countingReads is a read-state watch that counts each watch it was asked for
// and hands out a channel the case closes to end it.
type countingReads struct {
	mu      sync.Mutex
	watches int
	open    chan coord.ChatReadUpdate
	asked   chan struct{}
}

func (c *countingReads) WatchChatReads(ctx context.Context) (<-chan coord.ChatReadUpdate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watches++
	open := make(chan coord.ChatReadUpdate)
	c.open = open
	select {
	case c.asked <- struct{}{}:
	default:
	}
	return open, nil
}

// deliver hands updates to the watch the hub holds, in order, and returns once
// the hub took each.
func (c *countingReads) deliver(t *testing.T, updates ...coord.ChatReadUpdate) {
	t.Helper()
	c.mu.Lock()
	open := c.open
	c.mu.Unlock()
	taken := make(chan struct{})
	go func() {
		defer close(taken)
		for _, u := range updates {
			open <- u
		}
	}()
	waitFor(t, taken, "the hub taking what its watch was handed")
}

// end closes the watch the hub holds, as a store does when its watch fails.
func (c *countingReads) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	close(c.open)
}

// THE READ-STATE WATCH RUNS ONLY WHERE SOCKETS ARE SERVED, AND IS BEGUN AGAIN
// WHEN IT ENDS.
//
// A node that serves no socket has nobody to push to, and a watch there would
// hear every flush in the company for nothing — and a watch that ended and
// was not begun again would leave every tab on this node deaf to its person's
// other tabs for the life of the process.
func TestTheReadWatchRunsWhereSocketsAreServedAndIsBegunAgain(t *testing.T) {
	t.Parallel()
	reads := &countingReads{asked: make(chan struct{}, 4)}
	h := NewChatHub(ChatHubOptions{Reads: reads})
	// UNDER A CONTEXT NOTHING ENDS, as the process starts it: only Stop
	// can end the hub here, which is what the last half of this asserts.
	h.Start(context.WithoutCancel(t.Context()))
	select {
	case <-reads.asked:
		t.Fatal("a hub serving no socket watched the read state")
	case <-time.After(100 * time.Millisecond):
	}
	if h.ServesSockets() {
		t.Fatal("a hub no socket surface was built over says it serves sockets")
	}

	h.AttachSockets()
	if !h.ServesSockets() {
		t.Fatal("a hub the socket surface was built over says it serves none")
	}
	waitFor(t, reads.asked, "the watch once sockets were served")
	reads.end()
	waitFor(t, reads.asked, "the watch begun again after it ended")
	// AND THE HUB STOPS while a watch it holds is open and the store has
	// not closed it: its stop never waits on the store, and ends the
	// watch it began.
	stopped := make(chan struct{})
	go func() { h.Stop(); close(stopped) }()
	waitFor(t, stopped, "the hub stopping while its read watch was open")
}

// readOf is a seat's record as a watch delivers it: read through seq in the
// public room, written at revision.
func readOf(seat string, seq int64, revision uint64) coord.ChatReadUpdate {
	return coord.ChatReadUpdate{Handle: seat, State: &coord.ChatReadState{
		Cursors: map[string]int64{publicRoom: seq}, Revision: revision,
	}}
}

// sentRead is what a case compares of a read state a socket was sent.
type sentRead struct {
	seat     string
	seq      int64
	revision uint64
	replaces bool
}

// nextRead is the next read state client is sent.
func nextRead(t *testing.T, client *Client) sentRead {
	t.Helper()
	got := dataAs[ChatRead](t, nextFrame(t, client, KindChatCursorMoved))
	return sentRead{got.Handle, got.Cursors[publicRoom], got.Revision, got.Replaces}
}

// WHAT THE STORE HOLDS AS A WATCH BEGINS TAKES THE PLACE OF WHAT A TAB HOLDS,
// WHATEVER THE TWO REVISIONS, and the revision orders what the watch delivers
// after it.
//
// A store put back from an older copy goes on below the revisions the tabs
// hold, and every watch of it is begun again: sent like any other, each of its
// states would be late to a tab that was open meanwhile, for as long as the
// store took to pass them.
//
// Mutation: send the first answer's states unmarked, or mark what follows it.
func TestAWatchsFirstAnswerReplacesWhatATabHolds(t *testing.T) {
	t.Parallel()
	reads := &countingReads{asked: make(chan struct{}, 4)}
	h := NewChatHub(ChatHubOptions{Reads: reads})
	h.Start(t.Context())
	t.Cleanup(h.Stop)
	tab := watcherFor(t, h, chatPerson("alice"))
	h.AttachSockets()

	waitFor(t, reads.asked, "the watch once sockets were served")
	reads.deliver(t, readOf("alice", 9, 500), coord.ChatReadUpdate{Current: true},
		readOf("alice", 10, 501))
	reads.end()
	waitFor(t, reads.asked, "the watch begun again after it ended")
	reads.deliver(t, readOf("alice", 4, 50), coord.ChatReadUpdate{Current: true},
		readOf("alice", 5, 51))

	for _, want := range []sentRead{
		{"alice", 9, 500, true}, {"alice", 10, 501, false},
		{"alice", 4, 50, true}, {"alice", 5, 51, false},
	} {
		if got := nextRead(t, tab); got != want {
			t.Fatalf("the tab was sent %+v, want %+v", got, want)
		}
	}
}

// A SEAT THAT A WATCH'S FIRST ANSWER DOES NOT NAME HAS NO RECORD, and its tabs
// are told so: a store put back from an older copy may lack a record they were
// sent, and a tab told nothing keeps marks, mutes and a do-not-disturb that
// nobody holds any more.
//
// Mutation: send nothing at the marker, or an empty state to a seat it named.
func TestASeatTheFirstAnswerDoesNotNameIsSentAnEmptyState(t *testing.T) {
	t.Parallel()
	reads := &countingReads{asked: make(chan struct{}, 4)}
	h := NewChatHub(ChatHubOptions{Reads: reads})
	h.Start(t.Context())
	t.Cleanup(h.Stop)
	tab, second := watcherFor(t, h, chatPerson("alice")), watcherFor(t, h, chatPerson("alice"))
	bob := watcherFor(t, h, chatPerson("bob"))
	h.AttachSockets()

	waitFor(t, reads.asked, "the watch once sockets were served")
	reads.deliver(t, readOf("alice", 9, 500), readOf("bob", 3, 480),
		coord.ChatReadUpdate{Current: true})
	reads.end()
	waitFor(t, reads.asked, "the watch begun again after it ended")
	// THE OLDER COPY HOLDS NOTHING OF ALICE'S. What she writes after it is what
	// each tab hears next, so nothing more was sent for the one empty state.
	reads.deliver(t, readOf("bob", 3, 40), coord.ChatReadUpdate{Current: true},
		readOf("alice", 2, 41), readOf("bob", 4, 42))

	for name, heard := range map[string]struct {
		client *Client
		want   []sentRead
	}{
		"alice's tab": {tab, []sentRead{
			{"alice", 9, 500, true}, {"alice", 0, 0, true}, {"alice", 2, 41, false},
		}},
		"alice's second tab": {second, []sentRead{
			{"alice", 9, 500, true}, {"alice", 0, 0, true}, {"alice", 2, 41, false},
		}},
		"bob's tab": {bob, []sentRead{
			{"bob", 3, 480, true}, {"bob", 3, 40, true}, {"bob", 4, 42, false},
		}},
	} {
		for _, want := range heard.want {
			if got := nextRead(t, heard.client); got != want {
				t.Fatalf("%s was sent %+v, want %+v", name, got, want)
			}
		}
	}
}

// waitFor fails the case unless ch yields within a bound.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never happened", what)
	}
}

// ---- presence ---------------------------------------------------------- //

// PRESENCE IS FILTERED BY THE SAME RULE AS A MESSAGE, IN BOTH DIRECTIONS.
//
// A tab may name any room it likes in a `presence` frame — it is saying where
// it is looking, not claiming a permission — so two things have to hold. It
// must learn nothing about a room it cannot open, and it must not APPEAR in
// that room to the people who can: a socket that could advertise itself into a
// private conversation by guessing its id would tell its members that a
// stranger was reading them.
//
// Mutation: drop the visibility decision from the join, and bob is in the
// private room and shown alice there.
func TestPresenceNeitherReachesNorNamesSomebodyOutsideTheRoom(t *testing.T) {
	t.Parallel()
	h := liveHubOver(t, twoRooms())
	inside := watcherFor(t, h, chatPerson("alice"))
	outside := watcherFor(t, h, chatPerson("bob"))
	typing := presence.Focus{Thread: "m-1"}
	h.presenceFrame(t.Context(), inside, privateRoom, presence.Editing, typing)
	h.presenceFrame(t.Context(), outside, privateRoom, presence.Editing, typing)

	shown := roomShown(t, inside, privateRoom, func(r shownRoom) bool {
		return r.members["alice"] == presence.Editing
	})
	if _, there := shown.members["bob"]; there {
		t.Errorf("the room shows %v — somebody who cannot open a room is not in it, "+
			"whatever their tab says", shown.members)
	}
	settleChat()
	if got := chatKinds(outside); len(got) != 0 {
		t.Errorf("a non-member was told about a private room's presence: %v", got)
	}
}

// A `presence` FRAME NAMING A ROOM JOINS IT, AND A TAB IS IN ONE ROOM AT A TIME.
//
// The join is handed the room whole, its own member in it, and a frame naming
// another room moves the socket: out of the first, whose members see it leave,
// and into the second. A frame naming no room takes it out of the one it was
// in. Each socket is shown only the room it is in.
//
// Mutation: skip the leave on a move, and alice stays in the public room.
func TestAPresenceFrameJoinsTheRoomItNamesAndATabIsInOneRoom(t *testing.T) {
	t.Parallel()
	h := liveHubOver(t, twoRooms())
	alice := watcherFor(t, h, chatPerson("alice"))
	bob := watcherFor(t, h, chatPerson("bob"))

	h.presenceFrame(t.Context(), alice, publicRoom, presence.Viewing, presence.Focus{})
	joined := nextFrame(t, alice, KindChatPresence)
	if got := dataAs[ChatPresence](t, joined); !got.Roster || got.ChannelID != publicRoom ||
		len(got.Upsert) != 1 || got.Upsert[0].Seat != "alice" {
		t.Fatalf("the join was handed %+v, want the room whole with alice in it", got)
	}
	h.presenceFrame(t.Context(), bob, publicRoom, presence.Viewing, presence.Focus{})
	roomShown(t, bob, publicRoom, func(r shownRoom) bool { return len(r.members) == 2 })

	h.presenceFrame(t.Context(), alice, privateRoom, presence.Viewing, presence.Focus{})
	roomShown(t, bob, publicRoom, func(r shownRoom) bool {
		_, there := r.members["alice"]
		return !there && len(r.members) == 1
	})
	h.presenceFrame(t.Context(), bob, "", presence.Viewing, presence.Focus{})
	waitUntil(t, func() bool {
		for _, w := range h.current() {
			if w.viewer == "bob" && w.session != "" {
				return false
			}
		}
		return true
	}, "a frame naming no room left bob in the room he was in")
}

// A RECORD THAT NARROWS A ROOM TAKES WHOEVER IT SHUTS OUT OF ITS PRESENCE.
//
// A membership replaced, a room made private: whoever the record took out, or
// may no longer read the room at the batch's position, leaves its presence at
// once, told so with a roster naming nobody and gone from what the others see,
// as an artifact's room withdraws a share. A presence decided only at the join
// would show a removed person the room until their tab moved.
//
// Mutation: drop the re-decision from the fan, and alice stays in the room;
// send a fan-out outside the lock it chooses its sockets under, with a pause
// between (the window a slow hand-off opens), and carol's typing, chosen for
// alice before she was taken out, reaches her after the emptying roster.
func TestARecordThatNarrowsARoomTakesWhoeverItShutsOutOfItsPresence(t *testing.T) {
	t.Parallel()
	rooms := twoRooms()
	rooms.members[privateRoom] = []string{"alice", "carol"}
	h := liveHubOver(t, rooms)
	alice := watcherFor(t, h, chatPerson("alice"))
	carol := watcherFor(t, h, chatPerson("carol"))
	h.presenceFrame(t.Context(), alice, privateRoom, presence.Viewing, presence.Focus{})
	h.presenceFrame(t.Context(), carol, privateRoom, presence.Viewing, presence.Focus{})
	roomShown(t, carol, privateRoom, func(r shownRoom) bool { return len(r.members) == 2 })
	roomShown(t, alice, privateRoom, func(r shownRoom) bool { return len(r.members) == 2 })

	// A FAN-OUT IN FLIGHT AS THE RECORD LANDS: carol starts typing, and the
	// room's next fan-out is on its way while alice is taken out.
	h.presenceFrame(t.Context(), carol, privateRoom, presence.Editing,
		presence.Focus{Thread: "m-1"})
	time.Sleep(10 * time.Millisecond)
	rooms.members[privateRoom] = []string{"carol"}
	removal := post(privateRoom, 11)
	removal.Op, removal.Subject, removal.Removed = chatlet.OpMembers,
		chatlet.ChannelSubject(privateRoom), []string{"alice"}
	h.fan(t.Context(), []chatlet.Applied{removal})

	roomShown(t, alice, privateRoom, func(r shownRoom) bool {
		return r.roster && len(r.members) == 0
	})
	roomShown(t, carol, privateRoom, func(r shownRoom) bool {
		_, there := r.members["alice"]
		return !there && len(r.members) == 1
	})
	// AND NOTHING OF THE ROOM REACHES HER AFTER: a fan-out sent once she was
	// taken out would show her its members again.
	settleChat()
	chatKinds(alice)
	if shown, err := screenOf(alice).shown(privateRoom); err != nil || len(shown.members) != 0 {
		t.Errorf("once taken out of the room alice is shown %v (%v), want nobody",
			shown.members, err)
	}
}

// A GAP DECIDES AGAIN WHO MAY STAY IN A ROOM'S PRESENCE, AND KEEPS WHAT IT
// CANNOT DECIDE.
//
// A gap may have held the record that took somebody out of a room, which is
// what takes them out of its presence. So every socket is decided again: one
// the room no longer admits is taken out with a roster naming nobody, one it
// admits stays. An undecidable read keeps the socket: a gap is the
// possibility of a change, not evidence, and failing closed would empty every
// room on the node over a store blip.
//
// Mutation: drop the re-decision from the gap, and alice stays in the room;
// fail it closed, and carol is taken out by the blip.
func TestAGapDecidesAgainWhoMayStayInARoomsPresence(t *testing.T) {
	t.Parallel()
	rooms := &blippingRooms{permissiveRooms: twoRooms()}
	rooms.members[privateRoom] = []string{"alice", "carol"}
	h := liveHubOver(t, rooms)
	alice := watcherFor(t, h, chatPerson("alice"))
	carol := watcherFor(t, h, chatPerson("carol"))
	h.presenceFrame(t.Context(), alice, privateRoom, presence.Viewing, presence.Focus{})
	h.presenceFrame(t.Context(), carol, privateRoom, presence.Viewing, presence.Focus{})
	roomShown(t, carol, privateRoom, func(r shownRoom) bool { return len(r.members) == 2 })

	// THE BLIP FIRST: nothing can be decided, so nobody moves.
	rooms.fail(errors.New("the estate did not answer"))
	h.Reread()
	nextFrame(t, carol, KindChatRoomChanged)
	settleChat()
	for _, w := range h.current() {
		if w.session == "" {
			t.Errorf("%s was taken out of the room's presence by a read that "+
				"could not be decided", w.viewer)
		}
	}

	// THE REMOVAL THE GAP HID: alice is no longer a member, and no record
	// says so.
	rooms.fail(nil)
	rooms.members[privateRoom] = []string{"carol"}
	h.Reread()
	roomShown(t, alice, privateRoom, func(r shownRoom) bool {
		return r.roster && len(r.members) == 0
	})
	roomShown(t, carol, privateRoom, func(r shownRoom) bool {
		_, there := r.members["alice"]
		return !there && len(r.members) == 1
	})
}

// blippingRooms is [permissiveRooms] whose every read can be made to fail, as a
// store that does not answer fails it.
type blippingRooms struct {
	permissiveRooms
	mu  sync.Mutex
	err error
}

func (b *blippingRooms) fail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.err = err
}

func (b *blippingRooms) Channel(ctx context.Context, viewer, channelID string,
	fresh statelog.Freshness) (chatlet.ChannelDetail, error) {

	b.mu.Lock()
	err := b.err
	b.mu.Unlock()
	if err != nil {
		return chatlet.ChannelDetail{}, err
	}
	return b.permissiveRooms.Channel(ctx, viewer, channelID, fresh)
}

func (b *blippingRooms) ChannelHere(ctx context.Context, viewer, channelID string,
	fresh statelog.Freshness) (chatlet.ChannelDetail, error) {
	return b.Channel(ctx, viewer, channelID, fresh)
}

// A CLOSED SOCKET LEAVES THE ROOM'S PRESENCE AT ONCE, rather than its member
// standing until a lapse or an expiry: a socket that closed is a person who is
// demonstrably not in the room.
func TestALeavingSocketIsNoLongerPresent(t *testing.T) {
	t.Parallel()
	h := liveHubOver(t, twoRooms())
	alice := watcherFor(t, h, chatPerson("alice"))
	bob := watcherFor(t, h, chatPerson("bob"))
	h.presenceFrame(t.Context(), alice, publicRoom, presence.Editing, presence.Focus{})
	h.presenceFrame(t.Context(), bob, publicRoom, presence.Viewing, presence.Focus{})
	roomShown(t, bob, publicRoom, func(r shownRoom) bool { return len(r.members) == 2 })

	h.leave(alice)
	roomShown(t, bob, publicRoom, func(r shownRoom) bool {
		_, there := r.members["alice"]
		return !there
	})
}

// shownRoom is one chat room as a socket's presence frames left it: each
// member's seat and activity, the agents' working lines by thread, and whether
// the last frame was the room whole.
type shownRoom struct {
	members map[string]presence.Activity
	working map[string]presence.Member
	roster  bool
}

// screens is what each socket's chat presence frames have left it showing,
// kept across every read of the socket as a tab keeps its screen.
//
// A PRESENCE FRAME IS A CHANGE TO WHAT THE TAB SHOWS, so a reader that applied
// frames from nothing part way through the stream, or that missed one another
// read took off the socket, would show a room short of whoever that frame
// named: a member's upsert taken by a read waiting for another kind left a
// later wait seeing only the member who left. So every read of a socket in
// these cases applies what it takes to the one screen ([nextFrame],
// [chatKinds], [roomShown]).
var screens sync.Map // *Client → *screen

// screen is one socket's chat rooms as its presence frames left them.
type screen struct {
	mu    sync.Mutex
	rooms map[string]*roomScreen
	err   error
}

// roomScreen is one room on a [screen]: its members by session, and whether
// the last frame was the room whole.
type roomScreen struct {
	bySession map[string]presence.Member
	roster    bool
}

func screenOf(c *Client) *screen {
	s, _ := screens.LoadOrStore(c, &screen{rooms: map[string]*roomScreen{}})
	return s.(*screen)
}

// apply applies one frame a read took off the socket, as the dashboard applies
// it: a roster replaces the room, an upsert sets members, a leave removes them.
// A frame of another kind changes nothing.
func (s *screen) apply(f *Frame) {
	if f.Kind() != KindChatPresence {
		return
	}
	var outer struct {
		Data ChatPresence `json:"data"`
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := json.Unmarshal(f.Raw(), &outer); err != nil {
		s.err = fmt.Errorf("decode %s: %w", f.Raw(), err)
		return
	}
	got := outer.Data
	r := s.rooms[got.ChannelID]
	if r == nil {
		r = &roomScreen{bySession: map[string]presence.Member{}}
		s.rooms[got.ChannelID] = r
	}
	if got.Roster {
		clear(r.bySession)
	}
	for _, m := range got.Upsert {
		r.bySession[m.Session] = m
	}
	for _, session := range got.Leave {
		delete(r.bySession, session)
	}
	r.roster = got.Roster
}

// shown is room as the screen shows it now.
func (s *screen) shown(room string) (shownRoom, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := shownRoom{members: map[string]presence.Activity{},
		working: map[string]presence.Member{}}
	r := s.rooms[room]
	if r == nil {
		return out, s.err
	}
	out.roster = r.roster
	for _, m := range r.bySession {
		if m.Kind == iam.ActorAgent {
			out.working[m.Focus.Thread] = m
			continue
		}
		out.members[m.Seat] = m.Activity
	}
	return out, s.err
}

// roomShown is room on c's [screen] once done holds of it, applying every frame
// c is sent until it does and failing after two seconds.
func roomShown(t *testing.T, c *Client, room string, done func(shownRoom) bool) shownRoom {
	t.Helper()
	view := func() shownRoom {
		v, err := screenOf(c).shown(room)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := view(); done(v) {
		return v
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case f, open := <-c.Out():
			if !open {
				t.Fatalf("the socket closed waiting on %s's presence", room)
			}
			screenOf(c).apply(f)
			if v := view(); done(v) {
				return v
			}
		case <-deadline:
			t.Fatalf("%s's presence never got there: it shows %+v", room, view())
		}
	}
}

// settleChat waits long enough for a presence fan-out that must NOT happen to
// have had its chance.
func settleChat() { time.Sleep(150 * time.Millisecond) }

// ---- the working indicator --------------------------------------------- //

// `typing_status: addressed` RAISES THE INDICATOR ONLY WHERE THE RULE SAYS
// ADDRESSED.
//
// The mode is the company's own `chat.typing_status` and the rule is
// [chatlet.AddressRule] — the same value the prompt and the delivery gate read.
// A spinner over a turn that is allowed to end in silence, and a silence after
// a spinner, are one bug, so this asserts the two halves together: a mention
// raises it and an `@channel` does not.
func TestTheWorkingIndicatorFollowsTheCompanysTypingStatus(t *testing.T) {
	t.Parallel()
	addressed := chatTrigger(string(chatlet.ReasonMention))
	broadcast := chatTrigger(string(chatlet.ReasonCollective))

	for name, expect := range map[string]struct {
		mode             config.WorkingStatus
		addressed, quiet bool
	}{
		"addressed": {mode: config.StatusAddressed, addressed: true, quiet: false},
		"always":    {mode: config.StatusAlways, addressed: true, quiet: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := hubOver(t, twoRooms())
			driver := notify.NewStatusDriver(notify.StatusOptions{
				Poster: h, Mode: notify.StatusMode(expect.mode),
			})
			t.Cleanup(func() { driver.Stop(context.Background()) })

			if got := driver.Shows(addressed); got != expect.addressed {
				t.Errorf("a mention shows the indicator = %v, want %v",
					got, expect.addressed)
			}
			if got := driver.Shows(broadcast); got != expect.quiet {
				t.Errorf("an @channel shows the indicator = %v, want %v",
					got, expect.quiet)
			}
		})
	}
}

// AND RAISING IT PUTS THE SEAT IN THE ROOM IT IS ANSWERING, under the thread
// the reply will land in, with words and the turn a person can open — and it
// comes down the moment the turn ends, rather than lingering out the presence
// hub's expiry.
//
// Mutation: post the indicator with no turn or no thread, and the room shows
// neither; leave ClearStatus a no-op, and the seat stands after its turn.
func TestRaisingTheIndicatorPutsTheSeatInTheRoomItIsAnswering(t *testing.T) {
	t.Parallel()
	h := liveHubOver(t, twoRooms())
	viewer := watcherFor(t, h, chatPerson("alice"))
	h.presenceFrame(t.Context(), viewer, publicRoom, presence.Viewing, presence.Focus{})
	driver := notify.NewStatusDriver(notify.StatusOptions{
		Poster: h, Mode: notify.StatusMode(config.StatusAlways),
	})
	t.Cleanup(func() { driver.Stop(context.Background()) })

	session := driver.Begin(t.Context(), "agent-swe", "run-1", "execute",
		chatTrigger(string(chatlet.ReasonMention)))
	if session == nil {
		t.Fatal("no indicator was raised for a mention under `always`")
	}
	working := roomShown(t, viewer, publicRoom, func(r shownRoom) bool {
		return len(r.working) == 1
	}).working["m-1"]
	if working.Seat != "agent-swe" || working.Kind != iam.ActorAgent ||
		working.Activity != presence.Editing {
		t.Fatalf("the room shows %+v working under the thread, want agent-swe editing "+
			"under the one the reply will land in", working)
	}
	if working.Status == "" {
		t.Error("the indicator carries no words, although this backend renders " +
			"text — a reader then cannot tell which phase is running")
	}
	if working.Turn != "run-1" {
		t.Errorf("the indicator names turn %q, want the run holding it", working.Turn)
	}

	session.End(t.Context(), false)
	roomShown(t, viewer, publicRoom, func(r shownRoom) bool { return len(r.working) == 0 })
}

// THE BACKEND NAME IS THE DOMAIN'S OWN: the driver matches it against the
// `transport` key the chat parser stamps on every trigger, so a second
// spelling raises no indicator at all — silently, on every Chatlet turn.
func TestTheIndicatorAnswersToTheNameTheChatParserStamps(t *testing.T) {
	t.Parallel()
	h := hubOver(t, twoRooms())
	if h.StatusBackend() != chatlet.Source {
		t.Errorf("the poster answers to %q and the parser stamps %q",
			h.StatusBackend(), chatlet.Source)
	}
	if _, ok := notify.ConversationOf(chatTrigger(string(chatlet.ReasonMention)),
		h.StatusBackend()); !ok {
		t.Error("a Chatlet trigger does not resolve to a conversation on " +
			"this backend, so no indicator could ever be raised")
	}
}

// chatTrigger is a Chatlet wake's metadata, spelled with the keys the
// parser actually stamps.
func chatTrigger(reason string) map[string]string {
	return map[string]string{
		notify.TransportField:   chatlet.Source,
		notify.ChannelField:     publicRoom,
		notify.ChannelTypeField: string(chatlet.KindPublic),
		notify.ChannelNameField: "general",
		notify.MessageIDField:   "m-1",
		// EMPTY ON A TOP-LEVEL MESSAGE and stamped anyway, exactly as
		// the parser stamps it: the anchor beside it is where a reply
		// will go.
		notify.ThreadField:       "",
		notify.ThreadAnchorField: "m-1",
		notify.FollowReasonField: reason,
		notify.UserField:         "founder",
		notify.ActorField:        "founder",
		chatlet.MetaAuthorKind:   string(chatlet.AuthorHuman),
	}
}

// ---- the socket -------------------------------------------------------- //

// A SOCKET JOINS AS THE SEAT ITS PRINCIPAL ACTS AS, SAYS WHERE IT IS LOOKING,
// AND LEAVES WHEN WHAT ENDS ITS CREDENTIAL CLOSES IT.
//
// Through serveSocket, as the handler serves one: the join uses the principal
// the audience was built from, a chat `presence` frame puts the watcher in the
// room's presence, and a move naming nobody — which closes every socket for
// its handshake to decide again — takes the watcher out of the registry and
// the room, so a principal that moved is never shown chat as the seat it used
// to be.
func TestASocketJoinsAsItsSeatAndLeavesWhenItIsClosed(t *testing.T) {
	t.Parallel()
	h := liveHubOver(t, twoRooms())
	svc := newDecidingService(t, authz.NoChart{})
	alice := chatPerson("alice")
	s := serve(t, svc, socketCase{principal: alice, opened: sessionOf(alice),
		decide: resolvedAs(alice), chat: h})
	s.settled(t, 1)

	waitUntil(t, func() bool {
		watchers := h.current()
		return len(watchers) == 1 && watchers[0].viewer == "alice"
	}, "the socket never joined chat as alice")
	s.write(t, map[string]any{"kind": "presence", "room": presence.RoomChat,
		"channel_id": publicRoom, "activity": presence.Editing})
	waitUntil(t, func() bool {
		watchers := h.current()
		return len(watchers) == 1 && watchers[0].room.String() == publicRoom &&
			watchers[0].session != ""
	}, "the presence frame never put the watcher in the room")

	svc.CredentialsMoved(Moved{Everyone: true})
	if got := s.closedWith(t); got != CloseUndecided {
		t.Fatalf("the socket closed %d, want %d", got, CloseUndecided)
	}
	waitUntil(t, func() bool { return len(h.current()) == 0 },
		"a closed socket is still a chat watcher")
}
