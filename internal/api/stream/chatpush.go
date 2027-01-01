package stream

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/presence"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE CHAT ARM OF THE LIVE CHANNEL, and the one rule that shapes it: EVERY
// FRAME IS FILTERED BY THE RECIPIENT'S OWN VISIBILITY BEFORE IT LEAVES.
//
// [Hub.Broadcast] carries facts every socket may read; a transcript is not
// one, and a private room's very existence discloses who talks to whom. So
// every chat kind is [RouteViewer], which [Hub.Broadcast] refuses, and this
// arm keeps its own watchers, each with the SEAT its socket acts as. The
// decision is [chatlet.Visible], never a second idea of "is this room
// private". What it admits leaves by the one fan-out ([fanOut]), which decides
// need, posture and encode as for every kind; need and posture are asked
// before the room is read ([Client.admits]).

// The viewer is the socket's, fixed for its life: lifetime.go closes a socket
// when what it acts as moves, so its seat is decided ONCE at its join by
// [chatViewerOf] ([iam.ActorFor], where a chat write's author comes from:
// whoever may post is whoever may be shown), never per pass, which would be an
// identity read per socket per batch.

// Three things travel here, only one a record. A COMMITTED RECORD arrives
// through [chatlet.Observer] after a batch commits (the applier's, or a peer's
// relayed): a courtesy, not a delivery, since wakes are derived by something
// that outlives the writer (internal/changefeed) and a missed frame refetches
// exactly by the per-channel sequence. A dropped batch or a gap owes every
// screen a re-read ([ChatHub.Reread]).

// PRESENCE (who looks, who types, which seat works on a message) is never
// durable: a keystroke on the log would be a row every data node applies and
// every backup carries. It is the presence hub's (internal/presence, ADR-0038),
// as an artifact's room is: a `presence` frame joins the socket once the
// room's visibility admits its viewer ([ChatHub.presenceFrame]), and sockets
// get the hub's fan-out ([ChatHub.presenceChanged]). A seat's working
// indicator is a member of the same room ([ChatHub.SetStatus]).

// A PERSON'S OWN READ STATE is pushed from the DURABLE RECORD: every node
// serving sockets watches the read-state records ([coord.ChatReads]) and
// pushes a change to that seat's own sockets only ([ChatHub.watchReads]).
//
// Nothing here may block the applier: [ChatHub.Applied] runs on its goroutine
// (or the relay follower's) between batches, so a slow observer is a node
// applying slowly. It hands the batch to this hub's buffer and returns; a full
// buffer DROPS rather than waits, owing every screen the covering re-read.

// The chat push kinds.
//
// A PUSH KIND IS WHAT HAPPENED AND A QUERY NAME IS WHAT IS BEING ASKED, and
// the two namespaces must stay disjoint — an envelope carries a `kind` and
// nothing else says which direction it was travelling, so a name in both
// makes a frame unreadable without knowing who sent it. The past tense is how
// that is kept true by construction here, and a gate asserts it against the
// registry's own names.
const (
	// KindChatPosted is a new message: a room post or a thread reply.
	KindChatPosted Kind = "chat_posted"

	// KindChatEdited is a message whose body was rewritten in place.
	KindChatEdited Kind = "chat_edited"

	// KindChatDeleted is a tombstone: the row survives with its body
	// blanked, so a thread does not lose the message it hangs off.
	KindChatDeleted Kind = "chat_deleted"

	// KindChatReacted is one emoji put on or taken off a message.
	KindChatReacted Kind = "chat_reacted"

	// KindChatTaken is a seat's running turn having taken a message, on the
	// message's receipt ([chatlet.OpTake]).
	KindChatTaken Kind = "chat_taken"

	// KindChatRoomChanged is a room's own state moving: created, patched,
	// its horizon set, erased or pruned.
	//
	// ONE KIND FOR ALL OF THEM, because a client does one thing with them:
	// read the room again. An erase and a prune remove messages without the
	// record saying which.
	//
	// A FRAME OF IT NAMING NO ROOM (`channel_id` empty) IS A GAP: what this
	// socket was shown has a hole (the engine switched its batch source, or
	// this hub dropped a batch) and the screen reads every room it holds.
	// See [ChatHub.Reread].
	KindChatRoomChanged Kind = "chat_room_changed"

	// KindChatMembershipChanged is a room's membership set being replaced,
	// which includes somebody joining or leaving.
	KindChatMembershipChanged Kind = "chat_membership_changed"

	// KindChatCursorMoved is one person's own read state moving — where
	// they have read to, what they have muted, whether they are in
	// do-not-disturb — whole, as a [ChatRead], which says the state a
	// client keeps where a push and a rail read race each other.
	//
	// IT REACHES THAT PERSON'S OWN SOCKETS AND NOBODY ELSE'S, on every
	// node serving sockets, derived from the coordination record. A cursor
	// is a fact about one reader's attention: it is not on the log, nobody
	// replays it, and a second tab — attached to whichever node its load
	// balancer picked — is the only thing in the world that wants it.
	KindChatCursorMoved Kind = "chat_cursor_moved"

	// KindChatPresence is who is looking at, typing in, or working on a
	// message in the room this socket's `presence` frame named
	// ([ChatPresence]): the room whole as the socket joins it, and every
	// change the presence hub fans out after.
	//
	// NOT PAST TENSE, because it is not a thing that happened: it is the
	// room's presence, as [KindArtifactPresence] is an artifact's.
	KindChatPresence Kind = "chat_presence"
)

// ChatPushKinds is every kind this arm emits.
//
// Stated as a list so a gate can hold it against the read registry's own
// names — see the kinds above for why the two namespaces may not overlap —
// and against the route table, where every one is [RouteViewer].
func ChatPushKinds() []Kind {
	return []Kind{
		KindChatPosted, KindChatEdited, KindChatDeleted, KindChatReacted, KindChatTaken,
		KindChatRoomChanged, KindChatMembershipChanged, KindChatCursorMoved,
		KindChatPresence,
	}
}

// The arm's timings, and every number here is tied to what it buys.
const (
	// ChatStatusRefresh is what the working-indicator driver re-asserts
	// at: [presence.Rebroadcast]. See [ChatHub.StatusRefresh].
	ChatStatusRefresh = presence.Rebroadcast

	// ChatVisibilityBudget bounds ONE visibility decision.
	//
	// A live frame that cannot be decided inside it is DROPPED, never
	// sent: the room may be one this viewer is not in. Two seconds is
	// past the point at which a frame is live at all — a person watching
	// a room would rather refetch than be handed a line late — and it
	// stops a stalled store read from holding the whole fan-out behind
	// one viewer. It is the budget a fleet-wide history read gets
	// ([eventfan.FleetReadBudget]) for the same reason: past it, the
	// screen is better served by its own next read.
	ChatVisibilityBudget = 2 * time.Second

	// chatAppliedQueue is how many committed batches may wait for the
	// fan-out.
	//
	// Sixty-four. The applier must never wait here (see the package doc
	// above), so this is what absorbs a burst of applies while one
	// batch's visibility reads are in flight; past it a batch is dropped
	// and every screen is owed a re-read. It is small deliberately: a deep
	// queue would mean rendering a conversation minutes behind the rows,
	// which is worse than a re-read.
	chatAppliedQueue = 64

	// chatDropReportEvery is how often a hub says it is dropping, while it
	// runs.
	//
	// A MINUTE. A drop is a batch the live fan-out could not take, each
	// repaired by the re-read it owes every screen, so no single one is
	// worth a line. A stream of them is a node that cannot keep up,
	// though, and a line written only when the hub STOPPED is, for a node
	// that runs for months, never. So the first drop is said at once, and
	// then at most one line a minute names how many went since the last:
	// a burst is one line, a sustained overload a line a minute rather
	// than one per batch, and the rest is said as the hub stops.
	chatDropReportEvery = time.Minute

	// chatReadRewatchBase and chatReadRewatchCeiling space the read-state
	// watch's re-watch after it ends. The ceiling is how long a person's
	// other tabs may go without hearing their read state move while the
	// store recovers, so it is the fleet's own freshness cadence
	// ([coord.ReconcileInterval], fifteen seconds) — which is also how
	// often a tab flushes its read state, so a re-watch at the ceiling
	// misses at most the one flush its next rail read repairs. The base is
	// the seat-pause watch's, for the same store.
	chatReadRewatchBase    = 500 * time.Millisecond
	chatReadRewatchCeiling = coord.ReconcileInterval
)

// ChatRooms answers whether one viewer may read one room.
//
// Declared by the consumer and kept to the two reads this arm makes: a room
// read refuses a room the viewer may not read as NOT FOUND, and hands back the
// room and this viewer's membership for the rooms it does serve — which is
// exactly the pair [chatlet.Visible] decides from. A node hands it the estate
// router's facade ([estate.Chat]).
type ChatRooms interface {
	// Channel is the read a PRESENCE decision makes — who may be told
	// about a room somebody is looking at — which is about no record in
	// particular, so whichever copy the estate's walk prefers answers it.
	Channel(ctx context.Context, viewer, channelID string,
		fresh statelog.Freshness) (chatlet.ChannelDetail, error)

	// ChannelHere is the read a COMMITTED FRAME'S decision makes: asked of
	// this node's own copy first even while it lags its log, because that
	// copy's applier is the one announcing the record and holds it by
	// construction, where a peer the walk preferred might not yet — see
	// [ChatHub.fan].
	ChannelHere(ctx context.Context, viewer, channelID string,
		fresh statelog.Freshness) (chatlet.ChannelDetail, error)
}

// roomRead is one of [ChatRooms]' two reads, as a pass chooses it.
type roomRead func(ctx context.Context, viewer, channelID string,
	fresh statelog.Freshness) (chatlet.ChannelDetail, error)

// ChatReadWatch is the coordination store's read-state watch, as this arm
// consumes it: every record that exists, the marker, then every change.
// See [coord.ChatReads.WatchChatReads].
type ChatReadWatch interface {
	WatchChatReads(ctx context.Context) (<-chan coord.ChatReadUpdate, error)
}

// ChatPresence is a `chat_presence` push: one chat room's presence, as the
// presence hub fans it out ([presence.Change]), named by the room's id as
// every chat frame names its room.
//
// Roster set is the room WHOLE, as a joining socket is handed it: replace what
// was held. Otherwise it is a change: members new or changed, and sessions no
// longer presented. A person's member is viewing or, while typing, editing;
// a seat working on an answer is an agent's member, editing, its status the
// line beside it. Past [presence.RoomTop] members the room presents the most
// recent and counts the rest. A ROSTER NAMING NO MEMBER is also what a socket
// taken out of a room is sent ([ChatHub.withdrawPresence]), emptying it.
type ChatPresence struct {
	ChannelID string            `json:"channel_id"`
	Roster    bool              `json:"roster,omitempty"`
	Upsert    []presence.Member `json:"upsert"`
	Leave     []string          `json:"leave"`
	Counts    *presence.Counts  `json:"counts,omitempty"`
	Truncated bool              `json:"truncated"`
}

// ChatRead is a `chat_cursor_moved` push: one seat's read state, whole.
//
// Replaces set is a state out of a watch's first answer, which is what the
// coordination store holds now ([ChatHub.watchReads]): it takes the place of
// the one held, whatever the two revisions, since a store put back from an
// older copy goes on below them. Otherwise the revision orders the two
// ([coord.ChatReadState.Revision]), and a lower one is late.
type ChatRead struct {
	coord.PersonChatRead
	Replaces bool `json:"replaces"`
}

// ChatChange is one committed chat record as a socket renders it.
//
// It is evidence that something landed, never a copy of the message: a second
// rendering path would disagree with the transcript. It carries the room, the
// message and the CONTIGUOUS per-room sequence, so a client holding 41 and
// handed 43 asks for 42. The excerpt (at most [chatlet.MaxExcerpt] bytes),
// mentions, thread root and the room's name and kind come from the record's
// routing snapshot, absent on records with none (a system line, a delete, a
// reaction, a room record), and substitute for no read of the room.
//
// THE WAKE SET IS DELIBERATELY NOT HERE: a routing fact about seats, it would
// publish delivery decisions to every tab.
type ChatChange struct {
	// ChannelID is the room. EMPTY ONLY ON A GAP — a `chat_room_changed`
	// that names no room, which asks a screen to read every room again
	// ([ChatHub.Reread]).
	ChannelID string `json:"channel_id"`

	// Op is the record's own word for what happened — `post`, `edit`,
	// `react` — rather than a second vocabulary of this transport's. It
	// is the value the event store's own column carries.
	Op chatlet.OpKind `json:"op,omitempty"`

	// OpID is the record's idempotency key, so a client that made this
	// gesture recognises its own effect coming back and renders it once.
	OpID string `json:"op_id,omitempty"`

	MessageID  string `json:"message_id,omitempty"`
	ChannelSeq int64  `json:"channel_seq,omitempty"`
	ThreadRoot string `json:"thread_root,omitempty"`

	Author     string             `json:"author,omitempty"`
	AuthorKind chatlet.AuthorKind `json:"author_kind,omitempty"`

	// At is the BROKER'S own instant, which is what every node renders —
	// a local clock here would make one viewer's timeline disagree with
	// another's.
	At time.Time `json:"at,omitzero"`

	// Position is where the record sits on the log. It is what a read
	// cursor stores, so a client that has rendered this frame can flush
	// its own cursor without a fetch.
	Position statelog.Position `json:"position,omitzero"`

	Excerpt  string   `json:"excerpt,omitempty"`
	Mentions []string `json:"mentions,omitempty"`

	// ChannelName and ChannelKind render a toast for a room the tab is
	// not looking at. Empty for a direct conversation, which has no name,
	// and on a record that carries no routing snapshot (see above).
	ChannelName string       `json:"channel_name,omitempty"`
	ChannelKind chatlet.Kind `json:"channel_kind,omitempty"`
}

// ChatHubOptions configure the chat arm.
type ChatHubOptions struct {
	// Rooms decides who may see what, answered per call: the estate's chat
	// half comes up with the node's first company, which on a node that
	// booted with none is after this hub exists. NIL, OR A NIL ANSWER,
	// SERVES NO FRAME AT ALL — a filter that cannot be run is not
	// permission to skip it — and the first record applied with none says
	// so once, at warn, because a silently dead push path looks exactly
	// like a quiet company.
	Rooms func() ChatRooms

	// Presence is this node's presence hub, which a chat room's presence
	// rides as an artifact's does: who has a room open, who is typing in it
	// and which seat is answering there. Nil shows nobody in any room and
	// raises no working indicator — honest on an engine with no broker,
	// which has no peer to tell either.
	Presence ChatPresenceHub

	// Reads is the coordination store's read-state watch, which every
	// node serving sockets follows to push a person's read state to their
	// own tabs. Nil pushes none: a tab then learns its read state from the
	// rail alone.
	Reads ChatReadWatch

	// Objectives records the change visibility of every committed record
	// this hub pushes ([Objectives]); nil records nothing.
	Objectives Objectives

	// Now is injectable so a test can pin the instant a frame is stamped.
	Now func() time.Time
}

// ChatPresenceHub is the presence hub as a chat room uses it: a socket's
// join, its frames and its leave, an agent's working line touched and
// withdrawn, and the fan-out.
type ChatPresenceHub interface {
	Join(room presence.Room, who presence.Local, hand presence.Hand) (string, error)
	Update(room presence.Room, session string, activity presence.Activity,
		focus presence.Focus) error
	Leave(room presence.Room, session string)
	Touch(room presence.Room, a presence.Agent)
	Withdraw(room presence.Room, seat string, focus presence.Focus)
	OnChange(fn func(presence.Change)) (stop func())
}

// chatWatcher is one socket watching chat.
type chatWatcher struct {
	client *Client

	// viewer is the seat this socket watches as ([chatViewerOf]). NEVER
	// empty in the registry: a socket whose principal may not be shown
	// chat is not registered at all, which is what makes "a credential
	// acting as itself sees nothing" a property of the data structure
	// rather than of a check somebody has to remember.
	viewer string

	// room is the chat room this socket's presence is in, by its id, and
	// session the member it is there; the zero room is in none. One room
	// at a time, because a tab looks at one room at a time.
	room    uuid.UUID
	session string
}

// seenKey is one visibility decision: one viewer, one room.
type seenKey struct{ viewer, channel string }

// ChatHub is the chat arm of the live channel: the watchers, the visibility
// filter, a chat room's presence and the read-state push.
//
// ONE PER PROCESS, and its lifetime is the process's rather than the API's: a
// seat raises its working indicator on whichever node its turn runs on, and
// the presence hub tells the room open on another node, so the engine is
// attached to a hub on every node, whether or not that node serves an API
// ([ChatHub.ServesSockets] says which).
type ChatHub struct {
	opts ChatHubOptions
	now  func() time.Time

	// applied carries committed batches from the applier's goroutine to
	// this hub's own. Buffered, and a full buffer drops — see the package
	// doc.
	applied chan []chatlet.Applied

	// rereadOwed is set when every screen is owed a re-read — a gap in
	// what the engine hears, or a batch this hub dropped — and rereadWake
	// tells the fan loop. A FLAG rather than an item on the queue, so it
	// can never be the thing a full queue drops: the one signal that
	// repairs a drop cannot itself be dropped.
	rereadOwed atomic.Bool
	rereadWake chan struct{}

	// sockets is closed once the API's socket surface is built over this
	// hub ([ChatHub.AttachSockets]); serving says so to the engine.
	sockets     chan struct{}
	socketsOnce sync.Once
	serving     atomic.Bool

	mu       sync.Mutex
	watchers map[*Client]*chatWatcher

	started bool
	stop    chan struct{}
	done    chan struct{}

	// stopPresence stops hearing the presence hub's fan-outs; nil while
	// the hub is not running or has no presence.
	stopPresence func()

	// unwired says the missing-reader warning has been given. Once, not
	// per record: this is the busiest log in the engine.
	unwired sync.Once

	// dropped counts batches the fan-out could not keep up with, and says
	// so while the hub runs — see [chatDropReportEvery].
	dropped dropTally
}

// The hub is both halves the engine is handed for its own chat: the applier's
// observer and the working indicator's poster. Held here, where the methods
// are, so a signature drifting from either seam fails this package's build
// rather than the first consumer that happens to pass the hub along.
var (
	_ chatlet.Observer    = (*ChatHub)(nil)
	_ notify.StatusPoster = (*ChatHub)(nil)
)

// NewChatHub builds the chat arm.
func NewChatHub(opts ChatHubOptions) *ChatHub {
	h := &ChatHub{
		opts:       opts,
		now:        opts.Now,
		applied:    make(chan []chatlet.Applied, chatAppliedQueue),
		rereadWake: make(chan struct{}, 1),
		sockets:    make(chan struct{}),
		watchers:   map[*Client]*chatWatcher{},
	}
	if h.now == nil {
		h.now = func() time.Time { return time.Now().UTC() }
	}
	return h
}

// Start runs the fan-out and the read-state push until ctx is done or [Stop] is
// called, and hears the presence hub's fan-outs of chat rooms.
//
// TWO GOROUTINES, not one: a read-state watch is a stream with a loop of its
// own, and a live message must not wait behind it.
//
// Idempotent: a second call while one is running is a no-op rather than a
// second set of loops, which would leave goroutines [Stop] never joins.
func (h *ChatHub) Start(ctx context.Context) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return
	}
	h.started = true
	stop, done := make(chan struct{}), make(chan struct{})
	h.stop, h.done = stop, done
	if h.opts.Presence != nil {
		h.stopPresence = h.opts.Presence.OnChange(h.presenceChanged)
	}
	h.mu.Unlock()

	var loops sync.WaitGroup
	loops.Go(func() { h.fanLoop(ctx, stop) })
	loops.Go(func() { h.readsLoop(ctx, stop) })

	go func() {
		defer close(done)
		loops.Wait()
	}()
}

// Stop ends the two loops and waits for them, stops hearing the presence hub,
// and says whatever was dropped since the last line [chatDropReportEvery]
// allowed. A hub stopped is not started again by its process.
func (h *ChatHub) Stop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	stop, done, running := h.stop, h.done, h.started
	h.started = false
	h.stop, h.done = nil, nil
	stopPresence := h.stopPresence
	h.stopPresence = nil
	batches, total := h.dropped.rest(), h.dropped.total
	h.mu.Unlock()
	if !running {
		return
	}
	if stopPresence != nil {
		stopPresence()
	}
	close(stop)
	<-done
	reportBatchesDropped(batches, total)
}

// AttachSockets says the API's socket surface is built over this hub, so what
// it hears is shown to somebody on this node — see [ChatHub.ServesSockets] —
// and starts its read-state push, which only a node serving sockets has
// anybody to push to. Called once by the API that mounts the socket; a second
// call changes nothing.
func (h *ChatHub) AttachSockets() {
	if h == nil {
		return
	}
	h.socketsOnce.Do(func() {
		h.serving.Store(true)
		close(h.sockets)
	})
}

// ServesSockets reports whether this node shows anybody what [ChatHub.Applied]
// hears: true once the API's socket surface is built over this hub, whether or
// not a screen is open right now, and false on a node that serves no API and
// attached its hub for the working indicator alone. A FACT ABOUT THE NODE,
// never a count of open screens — the engine's live relay follows a peer only
// for a node that answers true.
func (h *ChatHub) ServesSockets() bool {
	return h != nil && h.serving.Load()
}

// dropTally counts what one full buffer dropped and decides when to say so.
// Guarded by the hub's mutex.
type dropTally struct {
	total  int       // since the hub was built
	unsaid int       // since the last line
	said   time.Time // when the last line was written; zero before the first
}

// drop counts one, answering how many a line should say now: everything since
// the last line, or zero while the last is inside [chatDropReportEvery].
func (d *dropTally) drop(now time.Time) int {
	d.total++
	d.unsaid++
	if !d.said.IsZero() && now.Sub(d.said) < chatDropReportEvery {
		return 0
	}
	n := d.unsaid
	d.unsaid, d.said = 0, now
	return n
}

// rest answers what no line has said yet, for the hub's last word.
func (d *dropTally) rest() int {
	n := d.unsaid
	d.unsaid = 0
	return n
}

// reportBatchesDropped says n committed batches went undelivered, if any did.
//
// A WARN, because each is a frame every watching screen missed, and the
// cause — a fan-out slower than the applier — is the node's to fix.
func reportBatchesDropped(n, total int) {
	if n == 0 {
		return
	}
	log.Warn("chat_live_batches_dropped", "batches", n, "since_start", total,
		"hint", "the live fan-out fell behind the applier; the rows are "+
			"unaffected and every screen is told to read its rooms again")
}

// ---- the committed half ------------------------------------------------ //

// Applied is [chatlet.Observer]: the engine hands over what a transaction
// committed.
//
// IT NEVER BLOCKS AND IT NEVER READS. Both are the applier's contract: this
// runs on its goroutine between two transactions, so a visibility read here
// would put a store query inside the log's own loop. The batch is handed to
// this hub's buffer, and a full buffer is a DROP with a count — and a re-read
// owed to every screen, since a dropped batch is a hole no later frame
// reveals: a client sees a gap in a room's sequence only when the next message
// arrives, and the last ones said before a quiet spell would be missing until
// somebody reloaded.
func (h *ChatHub) Applied(batch []chatlet.Applied) {
	if h == nil || len(batch) == 0 {
		return
	}
	select {
	case h.applied <- batch:
	default:
		h.mu.Lock()
		say, total := h.dropped.drop(h.now()), h.dropped.total
		h.mu.Unlock()
		reportBatchesDropped(say, total)
		h.Reread()
	}
}

// Reread tells every chat screen on this node that what it was shown has a
// GAP: one `chat_room_changed` naming no room, to every watcher, which reads
// its rooms again. The engine switched the source its batches come from, or
// this hub dropped a batch; nothing between is replayed, and a frame per room
// would need every room each screen holds. Every socket in a room's presence
// is decided again too, since the gap may have held the record that took its
// viewer out ([ChatHub.presenceAfterGap]).
//
// NEVER BLOCKS AND IS NEVER LOST: it sets a flag the fan loop reads after
// every batch and on its own wake, so a burst of gaps is one re-read and a
// full queue cannot drop it. A screen is told after the batches queued ahead
// of it, which covers them.
func (h *ChatHub) Reread() {
	if h == nil {
		return
	}
	h.rereadOwed.Store(true)
	select {
	case h.rereadWake <- struct{}{}:
	default:
	}
}

// fanLoop delivers committed batches, and the re-read a gap owes.
func (h *ChatHub) fanLoop(ctx context.Context, stop <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case batch := <-h.applied:
			contained(ctx, "chat_fan", func() { h.fan(ctx, batch) })
		case <-h.rereadWake:
		}
		if h.rereadOwed.Swap(false) {
			contained(ctx, "chat_reread", func() { h.reread(ctx) })
		}
	}
}

// reread sends every watcher the frame that names no room, and decides again
// who may stay in the rooms' presence.
func (h *ChatHub) reread(ctx context.Context) {
	watchers := h.current()
	if len(watchers) == 0 {
		return
	}
	targets := make([]*Client, 0, len(watchers))
	for _, w := range watchers {
		targets = append(targets, w.client)
	}
	fanOut(targets, Push(KindChatRoomChanged, ChatChange{}, h.now()))
	h.presenceAfterGap(ctx, watchers)
}

// presenceAfterGap decides again whether every socket in a room's presence may
// still see the room, and takes out the ones it definitely may not.
//
// A GAP MAY HAVE HELD THE RECORD THAT NARROWED A ROOM, which is what takes a
// removed person out of its presence ([ChatHub.redecidePresence]); missed,
// they would see who is typing until their tab moved. So a gap re-decides
// every socket in a room.
//
// WHAT IT CANNOT DECIDE IT KEEPS, as an artifact's room does on a reset, not
// failing closed as a narrowing record's re-decision does: that record is
// evidence the room changed, a gap only the possibility, and a store blip
// would empty every room's presence on the node.
func (h *ChatHub) presenceAfterGap(ctx context.Context, watchers []chatWatcher) {
	rooms := h.rooms()
	if rooms == nil {
		return
	}
	for _, w := range watchers {
		if w.session == "" {
			continue
		}
		visible, err := h.sees(ctx, rooms.Channel, presenceRead, w.viewer, w.room.String())
		if err != nil {
			log.DebugContext(ctx, "chat_presence_kept_undecided", "channel", w.room,
				"error", err)
			continue
		}
		if !visible {
			h.withdrawPresence(w.client, w.room)
		}
	}
}

// fan delivers one committed batch to every socket entitled to see it.
//
// THE VISIBILITY DECISION IS CACHED PER BATCH, NEVER BEYOND: a longer-lived
// cache would serve a private room to somebody just removed. Need and posture
// are asked first ([Client.admits]): a socket the frame never reaches is not
// worth a visibility read.
//
// EACH DECISION IS HELD TO THE BATCH'S OWN POSITION ([statelog.Freshness]'s
// floor, honoured at `stale`), asked of this node's copy first even while it
// lags ([ChatRooms.ChannelHere]): this node's applier announces the batch, so
// its copy holds it, while the ordinary walk asks a non-lagging peer first and
// a burst made every decision a round trip here, dropping queued batches.
func (h *ChatHub) fan(ctx context.Context, batch []chatlet.Applied) {
	watchers := h.current()
	if len(watchers) == 0 {
		return
	}
	rooms := h.rooms()
	if rooms == nil {
		h.unwired.Do(func() {
			log.Warn("chat_live_has_no_room_reader",
				"hint", "chat records are applying and no live frame can be "+
					"filtered, so no screen updates until it reads its rooms "+
					"again; the node's Chatlet half is not up")
		})
		return
	}
	at := statelog.FloorAt(statelog.ReadStale, batchPosition(batch))
	decided := map[seenKey]bool{}
	targets := make([]*Client, 0, len(watchers))
	for _, applied := range batch {
		kind, push := chatPushKind(applied.Op)
		if !push {
			continue
		}
		if kind == KindChatRoomChanged || kind == KindChatMembershipChanged {
			h.redecidePresence(ctx, rooms, at, decided, watchers, applied)
		}
		targets = targets[:0]
		for _, w := range watchers {
			if _, sent := w.client.admits(kind); !sent {
				continue
			}
			// THE PEOPLE THIS RECORD TOOK OUT OF THE ROOM are told it
			// changed, though at the batch's position they may no
			// longer read it — that position is exactly where they
			// stopped being able to, so the visibility rule alone left
			// a private room in their rail until something else made
			// it read again ([chatlet.Applied.Removed]). The frame names
			// the room and the record and no member, which is no more
			// than they knew.
			if slices.Contains(applied.Removed, w.viewer) ||
				h.maySee(ctx, rooms.ChannelHere, at, decided, w.viewer, applied.ChannelID) {
				targets = append(targets, w.client)
			}
		}
		if len(targets) > 0 {
			visible(h.opts.Objectives,
				fanOut(targets, Push(kind, chatChangeOf(applied), applied.At)), applied.At)
		}
	}
}

// redecidePresence takes out of a room's presence every socket in it whose
// viewer the record took out of the room or that may no longer read it at the
// batch's position: a membership replaced, a room made private, erased. Who
// may be in a room's presence is who may read the room, decided again by the
// one record that can narrow it, as an artifact's room is by a share
// withdrawn.
func (h *ChatHub) redecidePresence(ctx context.Context, rooms ChatRooms,
	at statelog.Freshness, decided map[seenKey]bool, watchers []chatWatcher,
	applied chatlet.Applied) {

	room, err := uuid.Parse(applied.ChannelID)
	if err != nil {
		return
	}
	for _, w := range watchers {
		if w.room != room {
			continue
		}
		if !slices.Contains(applied.Removed, w.viewer) &&
			h.maySee(ctx, rooms.ChannelHere, at, decided, w.viewer, applied.ChannelID) {
			continue
		}
		h.withdrawPresence(w.client, room)
	}
}

// batchPosition is the furthest position a committed batch reached: the floor
// every decision about it is held to. One applier wrote it, so every record in
// it is on the one log and the comparison never crosses streams.
func batchPosition(batch []chatlet.Applied) statelog.Position {
	var furthest statelog.Position
	for _, applied := range batch {
		if behind, err := furthest.Before(applied.Position); furthest.IsZero() ||
			(err == nil && behind) {
			furthest = applied.Position
		}
	}
	return furthest
}

// presenceRead is the freshness a presence join reads at: STALE, with no
// floor, because it is about no record — who may be told somebody is looking
// at a room — and a linearizable read would put a quorum barrier append on the
// broker for every tab that opens a room. A record that narrows the room is
// decided again at its own position ([ChatHub.redecidePresence]).
var presenceRead = statelog.Freshness{Level: statelog.ReadStale}

// maySee answers whether one viewer may be shown one room, through the
// domain's own rule.
//
// TWO NARROWINGS OF ONE DECISION, the second not redundant. The reader refuses
// a room this viewer may not read as NOT FOUND; [chatlet.Visible] is then
// applied to the room it serves, because this seam is an interface and a
// filter trusting its implementation would have no rule of its own.
//
// IT FAILS CLOSED: a read that errors drops the frame; the screen repairs
// itself on its next read. Read and freshness are the pass's ([ChatHub.fan],
// [presenceRead]).
func (h *ChatHub) maySee(ctx context.Context, read roomRead, fresh statelog.Freshness,
	decided map[seenKey]bool, viewer, channelID string) bool {

	if viewer == "" || channelID == "" {
		return false
	}
	key := seenKey{viewer: viewer, channel: channelID}
	if answer, known := decided[key]; known {
		return answer
	}
	answer, err := h.sees(ctx, read, fresh, viewer, channelID)
	if err != nil {
		// DEBUG, for the reason [ChatHub.sees] gives for its own line.
		log.DebugContext(ctx, "chat_live_frame_withheld", "channel", channelID,
			"error", err)
	}
	decided[key] = answer
	return answer
}

// sees is one visibility decision, THREE-VALUED: (true, nil) the viewer may
// see the room, (false, nil) definitely not — the room's own rule refuses
// them, or the reader answers that it serves them no such room — and (false,
// err) undecided, a read that failed or ran out of [ChatVisibilityBudget].
// [ChatHub.maySee] fails closed on the third; a re-decision after a gap keeps
// what it cannot decide ([ChatHub.presenceAfterGap]).
func (h *ChatHub) sees(ctx context.Context, read roomRead, fresh statelog.Freshness,
	viewer, channelID string) (bool, error) {

	readCtx, cancel := context.WithTimeout(ctx, ChatVisibilityBudget)
	defer cancel()
	detail, err := read(readCtx, viewer, channelID, fresh)
	switch {
	case errors.Is(err, chatlet.ErrNotFound):
		// A room the viewer may not read answers `not found`, which is
		// the ordinary case on any message in a private room: a
		// decision, and no line at all.
		return false, nil
	case err != nil:
		return false, err
	}
	return chatlet.Visible(viewer, detail.Channel, detail.Member), nil
}

// chatPushKind maps a record's op onto the frame it becomes, reporting false
// for the ops that are not about a conversation at all.
//
// TOTAL, with the machinery named rather than left to a default. An eviction,
// a generation and a barrier are the framework's own records: they change no
// room, and a default arm that pushed them would put a frame a client has no
// case for onto every open socket. Naming them is also what makes a NEW op
// fail visibly here — it is not pushed, and the switch is the one place that
// says so — rather than silently arriving as a kind nobody handles; a gate
// holds the switch to every op the domain declares.
func chatPushKind(op chatlet.OpKind) (Kind, bool) {
	switch op {
	case chatlet.OpPost:
		return KindChatPosted, true
	case chatlet.OpEdit:
		return KindChatEdited, true
	case chatlet.OpDelete:
		return KindChatDeleted, true
	case chatlet.OpReact:
		return KindChatReacted, true
	case chatlet.OpTake:
		return KindChatTaken, true
	case chatlet.OpCreate, chatlet.OpPatch, chatlet.OpRetention, chatlet.OpErase, chatlet.OpPrune:
		return KindChatRoomChanged, true
	case chatlet.OpMembers:
		return KindChatMembershipChanged, true
	case chatlet.OpEviction, chatlet.OpGeneration, chatlet.OpBarrier, chatlet.OpTrimmed:
		return "", false
	}
	return "", false
}

// chatChangeOf renders one committed record as a frame.
func chatChangeOf(applied chatlet.Applied) ChatChange {
	change := ChatChange{
		ChannelID: applied.ChannelID, Op: applied.Op, OpID: applied.OpID,
		MessageID: applied.MessageID, ChannelSeq: applied.ChannelSeq,
		Author: applied.Actor, AuthorKind: applied.ActorKind,
		At: applied.At, Position: applied.Position,
	}
	if n := applied.Notify; n != nil {
		change.ThreadRoot = n.ThreadRoot
		change.Excerpt = n.Excerpt
		change.Mentions = n.Mentions
		change.ChannelName = n.ChannelName
		change.ChannelKind = n.ChannelKind
	}
	return change
}

// ---- a person's own read state ----------------------------------------- //

// readsLoop pushes each person's read state to their own sockets on this node,
// from the coordination store's watch, for as long as the hub runs — once this
// node serves sockets ([ChatHub.AttachSockets]): a node that serves none has
// nobody to push to, and a watch there would hear every flush in the company
// for nothing.
//
// A WATCH THAT ENDS IS BEGUN AGAIN, spaced by [backoff.Doubling] from
// [chatReadRewatchBase] up to [chatReadRewatchCeiling], and sends every seat's
// state once more: a flush made while this node was not hearing is in its first
// answer ([ChatHub.watchReads]).
func (h *ChatHub) readsLoop(ctx context.Context, stop <-chan struct{}) {
	if h.opts.Reads == nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-stop:
		return
	case <-h.sockets:
	}
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-watchCtx.Done():
		}
	}()
	for attempt := 0; ; attempt++ {
		// EACH WATCH UNDER ITS OWN CONTEXT, ended with it: one its pass's panic
		// left open would hold the store's end of it until the hub stopped.
		one, end := context.WithCancel(watchCtx)
		reached := false
		contained(watchCtx, "chat_reads", func() { reached = h.watchReads(one) })
		end()
		if reached {
			attempt = 0
		}
		if watchCtx.Err() != nil {
			return
		}
		select {
		case <-watchCtx.Done():
			return
		case <-time.After(backoff.Doubling(attempt, chatReadRewatchBase, chatReadRewatchCeiling)):
		}
	}
}

// watchReads runs one watch to its end, reporting whether it ever reached the
// marker — which is what resets the re-watch's backoff.
//
// ITS FIRST ANSWER REPLACES WHAT EACH TAB HOLDS ([ChatRead]). A seat it did not
// name has no record, and its tabs are sent an empty state: a store put back
// from an older copy may lack a record they were sent. The answer was read at
// the leader after the watch was asked for, and the same watch delivers every
// change since, so a tab that held something newer is sent that right behind.
func (h *ChatHub) watchReads(ctx context.Context) bool {
	updates, err := h.opts.Reads.WatchChatReads(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.WarnContext(ctx, "chat_read_watch_failed", "error", err,
				"detail", "a person's other tabs do not hear their read state move "+
					"until this node watches again; each repairs on its next rail read")
		}
		return false
	}
	// named is every seat the first answer held a record of.
	named := map[string]bool{}
	current := false
	// ENDED BY ctx AS WELL AS BY THE CHANNEL, so the hub's stop never waits
	// on the store to keep its half of the contract: a goroutine this hub
	// started is one this hub can end.
	for done := false; !done; {
		select {
		case <-ctx.Done():
			return current
		case u, open := <-updates:
			switch {
			case !open:
				done = true
			case u.Current:
				current = true
				h.pushNoReads(named)
			default:
				if !current {
					named[u.Handle] = true
				}
				h.pushRead(u, !current)
			}
		}
	}
	if ctx.Err() == nil {
		log.WarnContext(ctx, "chat_read_watch_ended",
			"detail", "the watch stopped hearing the store; this node watches again")
	}
	return current
}

// pushRead pushes one record's state to its seat's sockets on this node.
//
// A FORGOTTEN RECORD PUSHES NOTHING: the maintenance sweep forgets a seat the
// company has lacked for a day, and by then every socket acting as it was
// closed as a seat that left (lifetime.go).
//
// THE RECONCILE'S ABSENCE STAMP IS NOT PUSHED, for the rail's reason: it is
// the sweep's machinery, and handed to a tab it is a date nobody chose sitting
// in their state. A stamp still moves the record's revision, so it is pushed
// as the state it leaves, which a tab keeps by that revision.
func (h *ChatHub) pushRead(u coord.ChatReadUpdate, replaces bool) {
	if u.Handle == "" || u.State == nil {
		return
	}
	h.mu.Lock()
	var targets []*Client
	for _, w := range h.watchers {
		if w.viewer == u.Handle {
			targets = append(targets, w.client)
		}
	}
	h.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	state := *u.State
	state.Absence = coord.Absence[coord.InChatReads]{}
	fanOut(targets, Push(KindChatCursorMoved, ChatRead{
		PersonChatRead: coord.PersonChatRead{Handle: u.Handle, ChatReadState: state},
		Replaces:       replaces,
	}, h.now()))
}

// pushNoReads sends every seat with a socket here that named lacks the state of
// a seat with no record, in the place of what its tabs hold.
func (h *ChatHub) pushNoReads(named map[string]bool) {
	for _, w := range h.current() {
		if named[w.viewer] {
			continue
		}
		named[w.viewer] = true // one push is every socket of the seat's
		h.pushRead(coord.ChatReadUpdate{Handle: w.viewer, State: &coord.ChatReadState{}}, true)
	}
}

// ---- the socket registry ----------------------------------------------- //

// chatViewerOf is the seat a principal is shown chat as, or "" for one that
// may not be shown any: a person — or a machine the identity directory binds
// to them, which the guard composes as that person — acting as their human
// seat, and holding Chatlet.
//
// [iam.ActorFor] IS THE SAME FUNCTION A CHAT WRITE'S AUTHOR COMES FROM, so
// whoever may post in a room is exactly whoever's socket may be shown it. And
// it is never [iam.RecordOwner]: for a credential acting as itself that is
// its LOGIN, and [chatlet.Visible] reads any non-empty viewer as somebody who may
// read every public room.
func chatViewerOf(p iam.Principal) string {
	a := iam.ActorFor(p)
	if a.Kind != iam.ActorHuman || !p.Can(iam.GrantChatlet) {
		return ""
	}
	return a.Name
}

// join registers one socket under the seat it watches as, reporting whether it
// watches chat at all.
//
// A SOCKET THAT MAY NOT BE SHOWN CHAT IS NOT REGISTERED. Not registered and
// then filtered: such a principal has no membership anywhere, so every
// decision about it would be "no" — and a registry that held it would be one
// accidental change away from serving it the public rooms, which is a viewer
// the company never declared.
func (h *ChatHub) join(client *Client, viewer string) bool {
	viewer = strings.TrimSpace(viewer)
	if h == nil || client == nil || viewer == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watchers[client] = &chatWatcher{client: client, viewer: viewer}
	return true
}

// leave withdraws a socket, and with it the room's presence it was in.
//
// IMMEDIATELY, rather than waiting out [presence.TypingLapse]: a socket that
// closed is a person who is demonstrably not in the room, and the lapse exists
// for the tab that stays open and stops.
func (h *ChatHub) leave(client *Client) {
	if h == nil || client == nil {
		return
	}
	h.mu.Lock()
	w, watching := h.watchers[client]
	delete(h.watchers, client)
	h.mu.Unlock()
	if watching && w.session != "" && h.opts.Presence != nil {
		h.opts.Presence.Leave(presence.ChatRoom(w.room), w.session)
	}
}

// current is a copy of the watcher set, so no pass holds the lock across a
// store read or a send.
func (h *ChatHub) current() []chatWatcher {
	h.mu.Lock()
	defer h.mu.Unlock()
	watchers := make([]chatWatcher, 0, len(h.watchers))
	for _, w := range h.watchers {
		watchers = append(watchers, *w)
	}
	return watchers
}

func (h *ChatHub) rooms() ChatRooms {
	if h.opts.Rooms == nil {
		return nil
	}
	return h.opts.Rooms()
}

// ---- presence ---------------------------------------------------------- //

// presenceFrame is one socket's `presence` frame naming a chat room: where its
// tab is looking and whether its person is typing, under which thread. Called
// on the socket's room goroutine, in the order its frames arrived, so a leave
// never overtakes the join it undoes.
//
// A FRAME NAMING ANOTHER ROOM MOVES THE SOCKET, because a tab looks at one room
// at a time: out of the old room, into the named one once its visibility
// admits the viewer ([ChatHub.maySee]). A refusal leaves it in none, saying
// nothing, as a nonexistent room does. A frame naming no room takes it out.
//
// THE FRAME IS TRUSTED ABOUT ATTENTION, NEVER PERMISSION: naming a private
// room its viewer is not in puts it in nobody's presence.
func (h *ChatHub) presenceFrame(ctx context.Context, client *Client, channelID string,
	activity presence.Activity, focus presence.Focus) {

	if h == nil || client == nil || h.opts.Presence == nil {
		return
	}
	channelID = strings.TrimSpace(channelID)
	var room uuid.UUID
	if channelID != "" {
		parsed, err := uuid.Parse(channelID)
		if err != nil {
			// NOT A ROOM ANYBODY CAN BE IN: every room's id is a UUID.
			log.DebugContext(ctx, "chat_presence_frame_refused", "channel", channelID,
				"error", err.Error())
			return
		}
		room = parsed
	}
	h.mu.Lock()
	w, watching := h.watchers[client]
	var held chatWatcher
	if watching {
		held = *w
	}
	h.mu.Unlock()
	if !watching {
		return
	}
	if held.session != "" && held.room == room {
		if err := h.opts.Presence.Update(presence.ChatRoom(room), held.session, activity,
			focus); err != nil {
			log.DebugContext(ctx, "chat_presence_frame_refused", "channel", channelID,
				"error", err.Error())
		}
		return
	}
	if held.session != "" {
		h.withdrawPresence(client, held.room)
	}
	if room == uuid.Nil {
		return
	}
	rooms := h.rooms()
	if rooms == nil || !h.maySee(ctx, rooms.Channel, presenceRead, map[seenKey]bool{},
		held.viewer, channelID) {
		return
	}
	// THE ROSTER IS HANDED IN THE ROOM'S DELIVERY ORDER ([presence.Hub.Join]):
	// every fan-out the presence hub handed this hub before the join is one
	// the roster holds, and every one after reaches the socket after it. The
	// hand places the socket in the room and sends it the roster under this
	// hub's lock, which a fan-out holds while it chooses its sockets and
	// sends ([ChatHub.presenceChanged]) and a withdrawal while it takes a
	// socket out ([ChatHub.withdrawPresence]) — so the join is NEVER asked
	// with this hub's lock held: a fan-out in its sink waiting on that lock
	// holds the one the join waits on.
	session, err := h.opts.Presence.Join(presence.ChatRoom(room),
		presence.Local{Seat: held.viewer, Kind: iam.ActorHuman},
		func(session string, roster presence.Roster) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			cur, still := h.watchers[client]
			if !still || cur.session != "" {
				// THE SOCKET LEFT, or joined another room, while this
				// room's visibility was being decided.
				return false
			}
			cur.room, cur.session = room, session
			fanOut([]*Client{client}, Push(KindChatPresence, ChatPresence{
				ChannelID: channelID, Roster: true, Upsert: roster.Members, Leave: []string{},
				Counts: roster.Counts, Truncated: roster.Truncated}, h.now()))
			return true
		})
	switch {
	case errors.Is(err, presence.ErrDeclined):
		return
	case err != nil:
		log.WarnContext(ctx, "chat_presence_join_refused", "channel", channelID,
			"error", err.Error())
		return
	}
	if activity != presence.Viewing || focus != (presence.Focus{}) {
		if err := h.opts.Presence.Update(presence.ChatRoom(room), session, activity,
			focus); err != nil {
			log.DebugContext(ctx, "chat_presence_frame_refused", "channel", channelID,
				"error", err.Error())
		}
	}
}

// withdrawPresence takes a socket out of the room's presence it is in, if it is
// still in that one, and empties the room it was shown: a roster naming nobody.
//
// THE EMPTY ROSTER IS SENT UNDER THE LOCK THAT TAKES THE SOCKET OUT, as a
// join's hand sends its roster under the lock that puts it in: a withdrawal decided
// on the fan-out's goroutine can meet the socket's own next frame joining the
// room again, and sent after the lock the roster naming nobody could overtake
// the join's and leave a tab in the room showing it empty. A fan-out of the
// room chooses its sockets and sends under the same lock
// ([ChatHub.presenceChanged]), so it reaches this socket before this roster or
// not at all.
func (h *ChatHub) withdrawPresence(client *Client, room uuid.UUID) {
	h.mu.Lock()
	w, watching := h.watchers[client]
	if !watching || w.session == "" || w.room != room {
		h.mu.Unlock()
		return
	}
	session := w.session
	w.room, w.session = uuid.Nil, ""
	fanOut([]*Client{client}, Push(KindChatPresence, ChatPresence{
		ChannelID: room.String(), Roster: true, Upsert: []presence.Member{},
		Leave: []string{}}, h.now()))
	h.mu.Unlock()
	h.opts.Presence.Leave(presence.ChatRoom(room), session)
}

// presenceChanged pushes one chat room's presence fan-out to the sockets in
// it: the presence hub's sink, on the hub's goroutine. Another kind of room is
// another surface's.
//
// TO THE SOCKETS IN THE ROOM AND NOBODY ELSE, the visibility filter for
// presence ([ChatHub.redecidePresence] removes a socket the room narrows).
// CHOSEN AND SENT UNDER THE HUB'S LOCK, which a join holds while handing its
// socket the roster and a withdrawal an empty one, so this fan-out reaches a
// socket wholly before or after either, never one taken out in between
// ([presence.Hub.Join] orders delivery). Sending is a non-blocking hand-off
// ([Client.send]), so the lock never spans a slow reader.
func (h *ChatHub) presenceChanged(c presence.Change) {
	if c.Room.Kind != presence.RoomChat {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var targets []*Client
	for _, w := range h.watchers {
		if w.session != "" && w.room == c.Room.ID {
			targets = append(targets, w.client)
		}
	}
	if len(targets) == 0 {
		return
	}
	fanOut(targets, Push(KindChatPresence, ChatPresence{
		ChannelID: c.Room.ID.String(), Upsert: c.Upsert, Leave: c.Leave, Counts: c.Counts,
		Truncated: c.Truncated}, h.now()))
}

// ---- the working indicator --------------------------------------------- //

// THE WORKING INDICATOR RIDES PRESENCE, NOT THE LOG.
//
// "Agent SWE is thinking…" is in-flight state, worthless once the turn ends
// and never replayed; on the log it would be two records per turn on the
// busiest stream, applied by every node and carried in every backup. So it is
// the seat's member of the room's presence (internal/presence): an agent,
// editing, focused on the thread its answer lands in, the phrase as status,
// raised on the node running the turn.
//
// Driven by [notify.StatusDriver], shared with a module's chat; this
// is the BACKEND half. `chat.typing_status` is the driver's mode and
// [chatlet.AddressRule] is what `addressed` means.

// StatusBackend implements [notify.StatusPoster]: the transport name the chat
// parser stamps on every trigger it produces.
//
// [chatlet.Source] rather than a literal, because the driver matches this against
// the trigger's own `transport` key — a second spelling would raise no
// indicator at all, silently, on every Chatlet turn.
func (h *ChatHub) StatusBackend() string { return chatlet.Source }

// SupportsStatusText implements [notify.StatusPoster].
//
// TRUE, unlike a composer typing indicator whose wording its client fixes: the
// frame carries the phrase and the dashboard renders it, so a person waiting
// learns which phase is running rather than merely that something is.
func (h *ChatHub) SupportsStatusText() bool { return true }

// StatusRefresh implements [notify.StatusPoster].
//
// [presence.Rebroadcast], FIFTEEN SECONDS, sized against the presence hub's
// own expiry: an agent's member leaves a room [presence.Expiry] after its last
// touch, three rebroadcasts, and this heartbeat is its touch — so a turn
// working longer than that keeps its line, and a node that died mid-turn takes
// it down within the expiry, as it takes its viewers. It was thirty seconds
// while the line lived in this hub's own memory and expired never; against a
// forty-five-second expiry that left one late heartbeat between a working seat
// and a room showing nobody.
func (h *ChatHub) StatusRefresh() time.Duration { return ChatStatusRefresh }

// AddressRule implements [notify.StatusPoster]: the domain's own answer to
// "was this message addressed to this seat?".
//
// [chatlet.AddressRule] and not a rule of this package's, because the same value
// decides three things that must never disagree — the prompt that tells an
// agent it was asked, the delivery gate that refuses to let an addressed turn
// end in silence, and this indicator. A spinner over a turn that is allowed to
// end in silence, and a silence after a spinner, are one bug.
func (h *ChatHub) AddressRule() notify.AddressRule { return chatlet.AddressRule() }

// SetStatus implements [notify.StatusPoster]: raise or update the indicator —
// the seat's member of the room's presence, touched.
//
// It reports false only for what no room can show: a hub with no presence, a
// post naming no seat, or a conversation that is not a room's id. A failed
// indicator is cosmetic and is not a turn's problem, which is why the seam
// reports a bool rather than an error.
func (h *ChatHub) SetStatus(_ context.Context, post notify.StatusPost) bool {
	room, ok := h.statusRoom(post.Handle, post.Channel)
	if !ok {
		return false
	}
	h.opts.Presence.Touch(room, presence.Agent{Seat: post.Handle, Turn: post.Turn,
		Activity: presence.Editing, Focus: presence.Focus{Thread: post.Thread},
		Status: post.Text, Queued: post.Queued})
	return true
}

// ClearStatus implements [notify.StatusPoster]: take the indicator down — the
// seat's member for the thread WITHDRAWN at once, never left to linger out its
// expiry, because a line still saying "is thinking…" after the answer landed
// says the seat is working on something it has finished.
//
// SEPARATE FROM SetStatus WITH AN EMPTY STRING, on the seam's own rule: the
// two are the same operation only on a backend that renders text, and
// overloading them makes "raise" and "clear" indistinguishable for one that
// does not.
func (h *ChatHub) ClearStatus(_ context.Context, handle, channel, thread string) bool {
	room, ok := h.statusRoom(handle, channel)
	if !ok {
		return false
	}
	h.opts.Presence.Withdraw(room, handle, presence.Focus{Thread: thread})
	return true
}

// statusRoom is the room a seat's indicator sits in, or false for one no room
// can show it in.
func (h *ChatHub) statusRoom(handle, channel string) (presence.Room, bool) {
	if h == nil || h.opts.Presence == nil || handle == "" {
		return presence.Room{}, false
	}
	id, err := uuid.Parse(channel)
	if err != nil {
		return presence.Room{}, false
	}
	return presence.ChatRoom(id), true
}
