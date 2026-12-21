package screen

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/costlimit"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("browser.screen")

// WatchLapse is how long a viewer node's watch lease lives past its last
// renewal: thirty seconds, the live feed's idle (internal/sandbox's liveIdle),
// three of the renewals a viewer's node sends, so a renewal or two lost stop
// no screen and a viewer gone stops it within half a minute.
const WatchLapse = 30 * time.Second

// MaxWatchNodes bounds the viewer nodes a hub keeps a lease for: far past the
// nodes a fleet runs. A new node's watch past it replaces the lease nearest its
// lapse rather than being refused: the screen is broadcast to every follower of
// the job, so the node replaced loses no frame, only its people from the view
// until it renews, and a refusal would leave them a panel that never opens.
const MaxWatchNodes = 64

// MaxViewWatchers bounds the people a view names, each once whichever nodes
// watch for them, sorted by name, with a count of the rest: far past the people
// watching one agent, and a list a person reads.
const MaxViewWatchers = 64

// RelaySilent is how long a hub goes without hearing its box's relay before
// its view says so: three of the relay's heartbeats (httprelay's Heartbeat),
// since the bridge holds a relay's poll at most ten seconds and the relay polls
// again at once, so a live relay is heard at least that often.
const RelaySilent = 3 * httprelay.Heartbeat

// replacedBoots is how many boots a hub remembers having replaced: more
// supervisor restarts than one job sees, each one ensure's.
const replacedBoots = 8

// errOvertaken is a watch or an unwatch of a node older than the node's live
// lease, or than its unwatch while the hub remembers it ([Hub.Watch]): it
// changed nothing.
var errOvertaken = errors.New("screen: the hub applied a newer watch or unwatch of the node")

// ErrNoLaunch is a hub asked for no job.
var ErrNoLaunch = errors.New("screen: a hub serves one job, and its options name no job's launch id")

// ErrNoLimits is a hub asked for without its node's limits ([NewLimits]).
var ErrNoLimits = errors.New("screen: a hub takes posts only under its node's limits, and none were handed")

// HubOptions are what a hub serves.
type HubOptions struct {
	// Launch is the job the hub serves, the launch its check-ins must name
	// and its live subject is named by. Required.
	Launch uuid.UUID
	// Turn and Seat name the job's run and seat for the operator's log.
	Turn, Seat string
	// Serving is a hub that serves from the first: a job opened again from a
	// record whose browser was ready. False waits for [Hub.Serve].
	Serving bool
	// Limits are the node's ([NewLimits]). Required.
	Limits Limits
	// Publisher is the node's ([NewPublisher]), which sends what the hub
	// broadcasts while watched. Required: a hub that could not tell the fleet
	// could be watched from no node, its own included.
	Publisher *Publisher
	// Control is the job's control of its browser, which the hub asks what
	// each poll's answer carries of a person's hold and what its view shows
	// of it, and closes with itself. Optional: nil serves no control,
	// answering every poll as one nobody holds and holding none for a read,
	// its view showing no control and none served, as on a node whose store
	// offers no control class. Never a typed nil.
	Control JobControl
}

// JobControl is what a hub asks of its job's control of the browser, which
// internal/browser/control's Job implements: what each poll's answer carries
// of a person's control, what the hub's view shows of it, and what the box
// said of it, in its states' hold, its check-ins, its hold reports, its
// batches' outcomes and its frames' tags. The hub calls it holding its own
// lock; the control calls the hub back only through the wake Attach hands it,
// from its own goroutines and timers, holding no lock of its own, and never
// inside a call the hub made.
type JobControl interface {
	// Attach hands the control the hub's wake, which raises its level.
	Attach(wake func())
	// Poll is what a poll's answer carries of the hold and the commands past
	// after, as many as fit room, the bytes the answer's bound leaves beside
	// the hub's own fields, and whether the box is asked the control rate; or
	// browser.ErrHoldUnread until the control has read the job's lease.
	Poll(after int64, room int) (control.Poll, error)
	// Box hands the control the box's word on its hold, from a state taken.
	Box(hold *browser.StateHold)
	// Checkin hands the control a check-in taken, answering whether what the
	// poll's answer carries moved, which the hub's level then follows.
	Checkin(c browser.Checkin) bool
	// View is what the hub's view shows of a person's control, heard whether
	// the hub heard its relay within RelaySilent: nil for none.
	View(heard bool) *control.View
	// Report hands the control a hold's report its box posted.
	Report(r browser.HoldReport)
	// Outcome hands the control a batch's outcome its box posted.
	Outcome(o browser.Outcome)
	// Frame hands the control the batch tag of a frame taken as the newest.
	Frame(tag *browser.BatchTag)
	// Close ends the control with the hub, saying whether the run is over.
	Close(runOver bool)
}

// Hub is one job's browser screen on the node holding its seat, for one
// bridge opening (the package doc). Safe for concurrent use.
type Hub struct {
	id         string
	launch     uuid.UUID
	launchID   string
	turn, seat string
	limits     Limits
	publisher  *Publisher
	control    JobControl
	started    time.Time
	heard      sync.Once

	mu      sync.Mutex
	closed  bool
	serving bool
	// boot is the boot the hub takes posts under, "" before the first, and
	// replaced the ones it replaced, oldest first.
	boot     string
	replaced []string
	// seq and rev are the newest frame's and state's numbers under boot.
	seq, rev int64
	frame    *frame
	state    *browser.State
	checkin  *checkin
	// relaySeen is when the hub last heard its relay, by its own clock, zero
	// before the first.
	relaySeen time.Time
	// level rises with every change of whether anybody watches, and held is
	// the held poll's channel, closed when it moves.
	level  int
	held   chan struct{}
	leases map[string]lease
	// unwatched is, by node, the newest unwatch the hub applied, kept for
	// [WatchLapse] so a watch the node decided before it, landing after it,
	// changes nothing ([Hub.Unwatch]).
	unwatched map[string]unwatched
	lapse     *time.Timer
	// sender broadcasts while a lease lives (publish.go). n counts what it
	// sent, viewN and frameN are the n that last sent the view and the frame,
	// and sentView and sentFrame are what they sent.
	sender           *sender
	n, viewN, frameN int64
	sentView         *View
	sentFrame        *frame
}

// lease is a viewer node's watch: until when, by the hub's clock, the number
// the node decided it under, and the node's watchers, the people it names and
// how many more it counts.
type lease struct {
	until  time.Time
	order  int64
	people []Watcher
	more   int
}

// unwatched is a node's newest unwatch the hub applied: the number the node
// decided it under, and until when, by the hub's clock, it is remembered.
type unwatched struct {
	order int64
	until time.Time
}

// checkin is the newest check-in a hub keeps: whether the job's model
// connection holds the box's browser, whether a supervisor answers the relay,
// and since when by the HUB'S clock, never the box's, which the engine never
// compares with its own. sinceMS is the box's own word on since when, read
// only to tell a change the hub did not see between two check-ins.
type checkin struct {
	connected  bool
	supervisor browser.SupervisorPresence
	since      time.Time
	sinceMS    int64
}

// NewHub builds a job's hub, waiting unless opts.Serving, under an id of its
// own: 32 lower-case hex digits from crypto/rand, which its poll's answer and
// everything it broadcasts name. It hands its job's control its wake; a
// control it refuses is the caller's to close.
func NewHub(opts HubOptions) (*Hub, error) {
	switch {
	case opts.Launch == uuid.Nil:
		return nil, ErrNoLaunch
	case !opts.Limits.complete():
		return nil, ErrNoLimits
	case opts.Publisher == nil:
		return nil, ErrNoPublisher
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	h := &Hub{id: hex.EncodeToString(raw[:]), launch: opts.Launch, launchID: opts.Launch.String(),
		turn: opts.Turn, seat: opts.Seat, limits: opts.Limits, publisher: opts.Publisher, control: opts.Control,
		started: time.Now(), serving: opts.Serving, leases: map[string]lease{}, unwatched: map[string]unwatched{}}
	if h.control != nil {
		h.control.Attach(h.controlMoved)
	}
	return h, nil
}

// ID is the hub's id, which every answer it gives its relay while it serves
// names in [browser.HubHeader] (internal/api/mcpbridge), and a poll's 200 in
// its body too.
func (h *Hub) ID() string { return h.id }

// Serving reports whether the hub serves its job's browser: false while its
// launch's ensure has not answered ready at or above the floor.
func (h *Hub) Serving() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.serving
}

// Serve makes a waiting hub serve: its job's ensure answered ready at or
// above the floor, before the job starts, so the relay finds it serving.
func (h *Hub) Serve() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.serving = true
}

// Frame takes a frame of its relay's: meta, its [browser.FrameHeader], and its
// JPEG, which read reads within its bound once the post is charged and the
// hub keeps rather than copies. Charged first ([Hub.admit]), then read whole
// (browser.ParseFrameMeta and browser.CheckJPEG), then held to the boot rule
// (the package doc's "The newest only"), and kept only while a watch lease
// lives, for the hub's sender to broadcast; one taken as the newest hands its
// job's control the tag of the batch it shows. nil for a frame taken or
// dropped as stale alike.
func (h *Hub) Frame(ctx context.Context, meta string, read func() ([]byte, error)) error {
	jpeg, err := h.admit(ctx, "frame", h.limits.Frames, read)
	if err != nil {
		return err
	}
	m, err := browser.ParseFrameMeta(meta, len(jpeg))
	if err == nil {
		err = browser.CheckJPEG(jpeg, m)
	}
	if err != nil {
		return h.refused(ctx, "frame", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.ErrScreenClosed
	}
	if !h.takesLocked(m.Boot) || (m.Boot == h.boot && m.Seq <= h.seq) {
		return nil
	}
	h.seq = m.Seq
	if m.Batch != nil && h.control != nil {
		h.control.Frame(m.Batch)
	}
	if len(h.leases) > 0 {
		f := &frame{Meta: m, JPEG: jpeg}
		if h.frame != h.sentFrame {
			f = f.after(h.frame)
		}
		h.frame = f
		h.changedLocked()
	}
	return nil
}

// State takes a state of its relay's, charged first ([Hub.admit]), then
// read whole (browser.ParseState) and held to the boot rule by its rev. nil
// for a state taken or dropped as stale alike.
func (h *Hub) State(ctx context.Context, read func() ([]byte, error)) error {
	body, err := h.admit(ctx, "state", h.limits.States, read)
	if err != nil {
		return err
	}
	s, err := browser.ParseState(body)
	if err != nil {
		return h.refused(ctx, "state", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.ErrScreenClosed
	}
	if !h.takesLocked(s.Boot) || (s.Boot == h.boot && s.Rev <= h.rev) {
		return nil
	}
	h.rev, h.state = s.Rev, &s
	if h.control != nil {
		h.control.Box(s.Hold)
	}
	h.changedLocked()
	return nil
}

// Checkin takes a check-in of its relay's, charged first ([Hub.admit]),
// then read whole for the hub's own job (browser.ParseCheckin). The newest is
// kept, dated by the hub's clock when it says another connection than the
// last did, and handed to the job's control, the level rising where that
// moved the poll's answer.
func (h *Hub) Checkin(ctx context.Context, read func() ([]byte, error)) error {
	body, err := h.admit(ctx, "checkin", h.limits.Checkins, read)
	if err != nil {
		return err
	}
	c, err := browser.ParseCheckin(body, h.launchID)
	if err != nil {
		return h.refused(ctx, "checkin", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.ErrScreenClosed
	}
	since := time.Now().UTC()
	if last := h.checkin; last != nil && last.connected == c.Connected && last.sinceMS == c.SinceMS {
		since = last.since
	}
	h.checkin = &checkin{connected: c.Connected, supervisor: c.Supervisor, since: since, sinceMS: c.SinceMS}
	if h.control != nil && h.control.Checkin(c) {
		h.moveLocked()
	}
	h.changedLocked()
	return nil
}

// Outcome takes an outcome of its relay's, charged first ([Hub.admit]), then
// read whole as its t says (browser.OutcomeKindOf): a hold's report
// (browser.ParseHoldReport) or a batch's outcome (browser.ParseOutcome),
// handed to the job's control, which drops one of no hold it traces or no
// batch it waits on, as a hub with no control drops every one. nil for one
// taken or dropped alike.
func (h *Hub) Outcome(ctx context.Context, read func() ([]byte, error)) error {
	body, err := h.admit(ctx, "outcome", h.limits.Outcomes, read)
	if err != nil {
		return err
	}
	kind, err := browser.OutcomeKindOf(body)
	if err != nil {
		return h.refused(ctx, "outcome", err)
	}
	var hand func(JobControl)
	if kind == browser.OutcomeBatch {
		o, err := browser.ParseOutcome(body)
		if err != nil {
			return h.refused(ctx, "outcome", err)
		}
		hand = func(c JobControl) { c.Outcome(o) }
	} else {
		r, err := browser.ParseHoldReport(body)
		if err != nil {
			return h.refused(ctx, "outcome", err)
		}
		hand = func(c JobControl) { c.Report(r) }
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.ErrScreenClosed
	}
	if h.control != nil {
		hand(h.control)
	}
	return nil
}

// admit is the first steps of a post of verb, in their order: the hub has
// heard its relay, it is open, the post is paid for on limiter, and only then
// is read called for its body. So a post past its rate is refused before a
// byte of it is read, and one whose body is refused, or past its bound, has
// paid as a taken one does. An error read answers is answered as it is.
func (h *Hub) admit(ctx context.Context, verb string, limiter *costlimit.Limiter,
	read func() ([]byte, error)) ([]byte, error) {
	h.hear(ctx)
	if err := h.open(); err != nil {
		return nil, err
	}
	if err := charge(limiter, h.launchID); err != nil {
		return nil, h.refused(ctx, verb, err)
	}
	return read()
}

// takesLocked reports whether a post of boot may be taken at all, replacing
// the current boot with it where it is one the hub has not seen; under mu.
// A post of the current boot is then held to its number by the caller.
func (h *Hub) takesLocked(boot string) bool {
	switch {
	case boot == h.boot:
		return true
	case h.wasReplacedLocked(boot):
		return false
	}
	if h.boot != "" {
		h.replaced = append(h.replaced, h.boot)
		if over := len(h.replaced) - replacedBoots; over > 0 {
			h.replaced = h.replaced[over:]
		}
	}
	h.boot, h.seq, h.rev, h.frame, h.state = boot, 0, 0, nil, nil
	return true
}

// wasReplacedLocked reports whether boot is one the hub replaced and still
// remembers; under mu. Boots are compared for equality alone: they have no
// order.
func (h *Hub) wasReplacedLocked(boot string) bool {
	for _, gone := range h.replaced {
		if gone == boot {
			return true
		}
	}
	return false
}

// Poll answers its relay's poll q: the answer as it stands, and nil where it
// is answered now, q naming another hub or a level below the hub's, or an
// after its job's control holds commands past. A poll naming no after holds
// no cursor to pass them with, as a relay that reads none names none ever, so
// commands answer it only as the level moves: answered at once, such a relay
// would ask again at once for as long as one waits. Else the poll is held,
// and the channel closes when it moves: the level moved, a newer poll took
// its place, or the hub closed; [Hub.Answer] is then its answer. Every poll
// answers the one held before it at once, so one poll a job is held. Until
// its job's control has read the lease, every poll is held, whatever it
// names, and answered [browser.ErrHoldUnread] at its hold's end.
// [browser.ErrScreenClosed] once the hub has closed.
func (h *Hub) Poll(ctx context.Context, q browser.PollQuery) (browser.PollAnswer, <-chan struct{}, error) {
	h.hear(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.PollAnswer{}, nil, browser.ErrScreenClosed
	}
	if h.held != nil {
		close(h.held)
		h.held = nil
	}
	answer, err := h.answerLocked(q)
	if err == nil && (q.Hub != h.id || q.Level < h.level || q.NamesAfter && len(answer.Commands) > 0) {
		return answer, nil, nil
	}
	h.held = make(chan struct{})
	return answer, h.held, nil
}

// Answer is the hub's answer to the poll q as it stands now, for one whose
// hold ended or moved; [browser.ErrHoldUnread] while its job's control has
// not read the lease, and [browser.ErrScreenClosed] once the hub has closed.
func (h *Hub) Answer(q browser.PollQuery) (browser.PollAnswer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.PollAnswer{}, browser.ErrScreenClosed
	}
	return h.answerLocked(q)
}

// answerLocked is the poll q's answer as the hub stands, every field set; its
// hold, commands and cursor its job's control's, handed q's after, read as 0
// where q names another hub, since only this hub's cursor passes its
// commands, and the room the answer's bound leaves beside the hub's own
// fields; or no hold, no commands and a cursor of 0 with no control. Under
// mu. The rate, the slots a second a watched box's frames are paced to, is
// browser.ControlFPS where the control says so and WatchFPS otherwise, set
// whether or not anybody watches, since it says how fast, never whether.
func (h *Hub) answerLocked(q browser.PollQuery) (browser.PollAnswer, error) {
	answer := browser.PollAnswer{V: browser.WireVersion, Hub: h.id, Level: h.level,
		Watch: browser.Watch{On: len(h.leases) > 0, FPS: browser.WatchFPS}, Commands: []browser.Command{}}
	if h.control == nil {
		return answer, nil
	}
	after := q.After
	if q.Hub != h.id {
		after = 0
	}
	// THE ROOM IS MEASURED AT THE CONTROL RATE, the wider: whether the box is
	// asked for it is the control's answer to the room.
	widest := answer
	widest.Watch.FPS = browser.ControlFPS
	held, err := h.control.Poll(after, roomBeside(widest))
	if err != nil {
		return browser.PollAnswer{}, err
	}
	answer.Hold, answer.Cursor, answer.Commands = held.Hold, held.Cursor, held.Commands
	if held.Fast {
		answer.Watch.FPS = browser.ControlFPS
	}
	return answer, nil
}

// roomBeside is the bytes browser.MaxPollAnswerBytes leaves beside a's own
// fields, a carrying no hold, a cursor of 0 and no commands: what the hold,
// the cursor and the commands its job's control adds may take, as
// encoding/json writes the answer. A PollAnswer of strings and numbers always
// encodes; one that would not leaves no room, its control's first command
// still carried.
func roomBeside(a browser.PollAnswer) int {
	raw, err := json.Marshal(a)
	if err != nil {
		return 0
	}
	return browser.MaxPollAnswerBytes - len(raw)
}

// controlMoved is the wake a hub hands its job's control, called when what a
// poll's answer carries of a person's control moved, its hold or a command
// queued: the level rises, answering the held poll, and the sender is woken.
// Nothing once the hub has closed.
func (h *Hub) controlMoved() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.moveLocked()
	h.changedLocked()
}

// moveLocked raises the level and answers the held poll; under mu.
func (h *Hub) moveLocked() {
	h.level++
	if h.held != nil {
		close(h.held)
		h.held = nil
	}
}

// Watch sets node's watch lease to [WatchLapse] from now, naming the people
// watching from it and counting more it does not name, the first lease turning
// the box's screen on and starting the hub's sender: a renewal of a live lease
// changes nothing a poll reads, and only a renewal naming other people changes
// the view. Past [MaxWatchNodes] nodes, a new one's lease replaces the lease
// nearest its lapse. [browser.ErrScreenClosed] once the hub has closed.
//
// A NODE'S WATCHES AND UNWATCHES ARE ORDERED BY order, the number its viewer
// drew as it decided each, since two of them cross the broker independently: a
// watch older than the node's lease, or than its unwatch the hub remembers, is
// [errOvertaken] and changes nothing.
func (h *Hub) Watch(node string, order int64, people []Watcher, more int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.ErrScreenClosed
	}
	if h.overtakenLocked(node, order, time.Now()) {
		return errOvertaken
	}
	delete(h.unwatched, node)
	if _, renewed := h.leases[node]; !renewed && len(h.leases) >= MaxWatchNodes {
		delete(h.leases, h.nearestLapseLocked())
	}
	if len(h.leases) == 0 {
		h.moveLocked()
		h.sender = h.publisher.start(h)
	}
	h.leases[node] = lease{until: time.Now().Add(WatchLapse), order: order, people: slices.Clone(people),
		more: more}
	h.changedLocked()
	h.armLocked()
	return nil
}

// overtakenLocked reports whether node's watch or unwatch decided under order
// is older than one the hub applied for the node and still holds: its lease's,
// or its unwatch's while remembered at now; under mu.
func (h *Hub) overtakenLocked(node string, order int64, now time.Time) bool {
	if l, ok := h.leases[node]; ok && order < l.order {
		return true
	}
	u, ok := h.unwatched[node]
	return ok && now.Before(u.until) && order < u.order
}

// nearestLapseLocked is the node whose lease lapses first; under mu, with a
// lease held.
func (h *Hub) nearestLapseLocked() string {
	var nearest string
	var at time.Time
	for node, l := range h.leases {
		if nearest == "" || l.until.Before(at) || (l.until.Equal(at) && node < nearest) {
			nearest, at = node, l.until
		}
	}
	return nearest
}

// Unwatch drops node's watch lease, the last turning the box's screen off,
// unless order, the number node's viewer drew as it decided the unwatch, is
// older than the lease's ([errOvertaken], as for [Hub.Watch]). The unwatch is
// remembered for [WatchLapse], lease or none, so a watch node decided before
// it and still crossing the broker, an ask its asker gave up on included,
// takes no lease when it lands, the node's first watch too: an ask lives the
// fleet's read budget, far inside that, and a watch held back in transit
// longer still keeps the screen on, listing the people it named, for at most
// [WatchLapse]. At most [MaxWatchNodes] are remembered, the one nearest its
// end going first. [browser.ErrScreenClosed] once the hub has closed.
func (h *Hub) Unwatch(node string, order int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.ErrScreenClosed
	}
	now := time.Now()
	if h.overtakenLocked(node, order, now) {
		return errOvertaken
	}
	h.rememberUnwatchLocked(node, order, now)
	if _, ok := h.leases[node]; !ok {
		return nil
	}
	delete(h.leases, node)
	h.unwatchedLocked()
	h.changedLocked()
	h.armLocked()
	return nil
}

// rememberUnwatchLocked keeps node's unwatch under order until [WatchLapse]
// from now, dropping what has ended and, past [MaxWatchNodes], the one nearest
// its end; under mu.
func (h *Hub) rememberUnwatchLocked(node string, order int64, now time.Time) {
	var nearest string
	for n, u := range h.unwatched {
		switch {
		case !now.Before(u.until):
			delete(h.unwatched, n)
		case nearest == "" || u.until.Before(h.unwatched[nearest].until):
			nearest = n
		}
	}
	if _, kept := h.unwatched[node]; !kept && nearest != "" && len(h.unwatched) >= MaxWatchNodes {
		delete(h.unwatched, nearest)
	}
	h.unwatched[node] = unwatched{order: order, until: now.Add(WatchLapse)}
}

// unwatchedLocked turns the screen off where no lease is left: the level
// moves, the frame nothing reads any more goes, and the sender stops; under
// mu.
func (h *Hub) unwatchedLocked() {
	if len(h.leases) > 0 {
		return
	}
	h.moveLocked()
	h.frame, h.sentFrame = nil, nil
	if h.sender != nil {
		h.sender.stop()
		h.sender = nil
	}
}

// changedLocked wakes the hub's sender, if it has one, to send what changed:
// it sends only a view that differs from the one it last sent, or a frame it
// has not sent, so a wake for nothing new sends nothing; under mu.
func (h *Hub) changedLocked() {
	if h.sender != nil {
		h.sender.poke()
	}
}

// armLocked sets the hub's one timer to the first moment its leases or its
// view change by time alone: the earliest lease's lapse, and, while watched,
// the moment its relay passes [RelaySilent] unheard; or stops it where neither
// is to come. Under mu.
func (h *Hub) armLocked() {
	if h.lapse != nil {
		h.lapse.Stop()
		h.lapse = nil
	}
	var earliest time.Time
	for _, l := range h.leases {
		if earliest.IsZero() || l.until.Before(earliest) {
			earliest = l.until
		}
	}
	if quiet := h.lastHeardLocked().Add(RelaySilent); len(h.leases) > 0 && time.Now().Before(quiet) &&
		quiet.Before(earliest) {
		earliest = quiet
	}
	if !earliest.IsZero() {
		h.lapse = time.AfterFunc(time.Until(earliest), h.lapsed)
	}
}

// lapsed drops every lease whose time has come, by the hub's clock, and wakes
// the sender for a view the relay's silence changed.
func (h *Hub) lapsed() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	now := time.Now()
	gone := false
	for node, l := range h.leases {
		if !l.until.After(now) {
			delete(h.leases, node)
			gone = true
		}
	}
	if gone {
		h.unwatchedLocked()
	}
	h.changedLocked()
	h.armLocked()
}

// lastHeardLocked is when the hub last heard its relay, or its start for one
// never heard; under mu.
func (h *Hub) lastHeardLocked() time.Time {
	if h.relaySeen.IsZero() {
		return h.started
	}
	return h.relaySeen
}

// viewLocked is the hub's view as it stands at now ([View]), a person's
// control as its job's control shows it; under mu.
func (h *Hub) viewLocked(now time.Time) View {
	v := View{Outcome: OutcomeReady, RelaySeen: h.relaySeen.UTC(), ControlServed: h.control != nil}
	if !now.Before(h.lastHeardLocked().Add(RelaySilent)) {
		v.Outcome = OutcomeHelperSilent
	}
	if h.control != nil {
		v.Control = h.control.View(v.Outcome != OutcomeHelperSilent)
	}
	if s := h.state; s != nil {
		v.Running, v.Tabs, v.Boot, v.Rev = s.Running, s.Tabs, s.Boot, s.Rev
		v.Dialogs, v.FileChooser, v.Select = s.Dialogs, s.FileChooser, s.Select
	}
	if c := h.checkin; c != nil {
		v.Checkin = &Checkin{Connected: c.connected, Supervisor: c.supervisor, Since: c.since}
	}
	v.Watchers, v.WatchersMore = h.watchersLocked()
	return v
}

// watchersLocked is who watches, each person once whichever leases name them,
// under the name the newest renewal gave, sorted by name, at most
// [MaxViewWatchers], and how many more: those past it and every lease's own
// count; under mu.
func (h *Hub) watchersLocked() ([]Watcher, int) {
	named := map[uuid.UUID]Watcher{}
	renewed := map[uuid.UUID]time.Time{}
	more := 0
	for _, l := range h.leases {
		more += l.more
		for _, w := range l.people {
			if at, seen := renewed[w.Person]; !seen || l.until.After(at) {
				named[w.Person], renewed[w.Person] = w, l.until
			}
		}
	}
	all := slices.SortedFunc(maps.Values(named), func(a, b Watcher) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Person.String(), b.Person.String()))
	})
	if all == nil {
		all = []Watcher{}
	}
	if over := len(all) - MaxViewWatchers; over > 0 {
		more += over
		all = all[:MaxViewWatchers]
	}
	return all, more
}

// next is what the hub's sender s sends now: the view where it differs from
// the one last sent, else the frame where it is not the one last sent, each
// numbered as it is taken to be sent, so a gap in the numbers a follower hears
// is a message lost, never one the hub replaced; false for nothing, or for a
// sender that is no longer the hub's.
func (h *Hub) next(s *sender) (liveMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.sender != s {
		return liveMessage{}, false
	}
	m := liveMessage{V: FleetWireVersion, LaunchID: h.launch, Hub: h.id}
	if v := h.viewLocked(time.Now()); h.sentView == nil || !sameView(v, *h.sentView) {
		h.n++
		h.viewN, h.sentView = h.n, &v
		m.N, m.Kind, m.View = h.n, liveView, &v
		return m, true
	}
	if h.frame != nil && h.frame != h.sentFrame {
		h.n++
		h.frameN, h.sentFrame = h.n, h.frame
		m.N, m.Kind, m.Frame = h.n, liveFrame, h.frame
		return m, true
	}
	return liveMessage{}, false
}

// Close ends the hub with its opening: the held poll is answered, the timer
// stopped, a watched hub's `closed` handed to its sender to broadcast, its
// job's control closed and told whether the run is over (runOver), the
// leases and everything kept dropped, and every later call answers
// [browser.ErrScreenClosed]. It never waits on the broker or the store: the
// bridge calls it as the opening ends. Safe to call more than once.
func (h *Hub) Close(runOver bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	if h.control != nil {
		h.control.Close(runOver)
	}
	if h.held != nil {
		close(h.held)
		h.held = nil
	}
	if h.lapse != nil {
		h.lapse.Stop()
		h.lapse = nil
	}
	if s := h.sender; s != nil {
		h.n++
		s.hand(liveMessage{V: FleetWireVersion, LaunchID: h.launch, Hub: h.id, N: h.n, Kind: liveClosed})
		h.sender = nil
	}
	h.leases, h.unwatched, h.frame, h.state, h.checkin = nil, nil, nil, nil, nil
	h.sentView, h.sentFrame = nil, nil
}

// open is [browser.ErrScreenClosed] once the hub has closed, else nil.
func (h *Hub) open() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return browser.ErrScreenClosed
	}
	return nil
}

// hear dates the relay's last contact by the hub's clock, on every post and
// poll, and says once, the first time the job's relay reaches its hub, that it
// did: the operator's sign that a box's relay reaches its seat's holder. A
// relay heard after its silence changes the view.
func (h *Hub) hear(ctx context.Context) {
	h.heard.Do(func() {
		log.InfoContext(ctx, "executor_browser_relay_heard", "turn_id", h.turn, "launch_id", h.launchID,
			"seat", h.seat, "hub", h.id)
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	now := time.Now()
	silent := !now.Before(h.lastHeardLocked().Add(RelaySilent))
	h.relaySeen = now
	if silent {
		h.changedLocked()
		h.armLocked()
	}
}

// refused logs a post the hub refused, at debug since the box can cause one
// at will, naming the verb and why, never the box's words, and answers err.
func (h *Hub) refused(ctx context.Context, verb string, err error) error {
	attrs := []any{"turn_id", h.turn, "launch_id", h.launchID, "seat", h.seat, "verb", verb}
	if invalid, ok := errors.AsType[*browser.Invalid](err); ok {
		attrs = append(attrs, "why", string(invalid.Why), "rule", invalid.Rule)
	} else if fast, ok := errors.AsType[*browser.TooFast](err); ok {
		attrs = append(attrs, "why", "too_fast", "retry_after_ms", fast.RetryAfter.Milliseconds())
	}
	log.DebugContext(ctx, "executor_browser_relay_refused", attrs...)
	return err
}
