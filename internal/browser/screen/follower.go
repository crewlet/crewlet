package screen

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
)

// The viewer's half of a watch (the package doc's "A viewer's node follows
// each job once"): one follower a watched job on a viewer's node, for every
// stream of it the node serves.

// renewEvery is how often a follower renews a lease the holder took: a third
// of [WatchLapse], so two renewals lost keep the screen on. A follower whose
// record leaves nothing to ask re-reads it as often. At this pace the holder
// keeps 720 of a follower's ids for the two hours it keeps each
// ([ClockAllowance]), the steady state under [renewFloor]'s bound.
const renewEvery = WatchLapse / 3

// renewFloor is the least a node leaves between two asks of one launch's
// holder, a watch or an unwatch by any of its followers ([pacer]), so the
// holder keeps at most 7,200 of their ids a launch and viewer node for the two
// hours it keeps each ([ClockAllowance]). A follower's renewals start again
// from it, doubling to [renewEvery] (internal/backoff), after a reply that
// took no lease or a busy one, or a launch still starting; and a wake (a hub's
// `closed`, another hub's message or a gap in the numbers) brings the next
// renewal forward to it and starts the doubling again, so sustained wakes
// hold a follower at one ask a second.
const renewFloor = time.Second

// renewJitter spreads a follower's renewals by a fifth, so a node's followers
// of jobs watched together do not ask together: internal/backoff's spread, as
// the bridge's own retries take it.
const renewJitter = 0.2

// MaxStreamsPerPerson bounds one person's streams of one job on one node: a
// fifth supersedes their oldest rather than being refused, since the newest is
// the panel they look at, and four is past the tabs one person watches a seat
// from.
const MaxStreamsPerPerson = 4

// errWatchSpec is a watch naming no person, or a name past
// [MaxWatcherNameBytes], which [Followers.Admit] refuses: a renewal naming
// either is refused whole, and every stream of the job on the node would be
// shown a silent holder.
var errWatchSpec = fmt.Errorf("screen: a watch names the person watching and the name they are shown under, "+
	"at most %d bytes: WatchSpec.Person and WatchSpec.Name", MaxWatcherNameBytes)

// ErrFollowersClosed is a watch started on a node's followers once they
// closed, [Followers.Watch]'s one error: the node is draining.
var ErrFollowersClosed = errors.New("screen: this node's followers have closed: it is draining, and a watch " +
	"opened again reaches another node")

// WatchSpec is one person's stream of a seat's browser: the run's record as
// the API's decision read it and whether it found one, the launch watched,
// and the person: their session, their id, the name they are shown under, and
// whether a take of theirs is admitted, which the API decided on that record,
// until [Stream.SetTakeAdmitted] says again.
type WatchSpec struct {
	Run          sandbox.PendingRun
	Found        bool
	LaunchID     uuid.UUID
	Session      uuid.UUID
	Person       uuid.UUID
	Name         string
	TakeAdmitted bool
}

// Unwatchable is a launch its record gives nothing to stream, refused before
// any stream starts by the judge every end follows: not_running, with the
// record's status, sandbox.StatusReplaced or [StatusEnded], or a browser none,
// withheld or below the floor, with the record's browser and the floor.
type Unwatchable struct {
	Outcome ViewOutcome
	Status  string
	Browser *Browser
	Floor   int
}

func (u *Unwatchable) Error() string {
	if u.Outcome == OutcomeNotRunning {
		return fmt.Sprintf("screen: the run's record does not run the launch (%s)",
			cmp.Or(u.Status, "no record"))
	}
	return fmt.Sprintf("screen: the run's record gives the launch no browser to watch: %s", u.Outcome)
}

// Ended is how a node's follower ended a stream, which [Stream.Take] answers
// from then on: the record's not_running or no_browser; superseded by the
// person's newer stream; draining as the node's followers closed; failed where
// the follower could not listen; or closed, its reader's own end.
type Ended struct {
	Reason types.WatchEnd
	// Unwatchable is, for an end the run's record decided (not_running and
	// no_browser), the refusal a watch of the launch meets now before any
	// stream ([Followers.Admit]): its outcome, the record's status, its
	// browser and the floor, the judge's one verdict, so the end reads as
	// that refusal would. Nil for every other end.
	Unwatchable *Unwatchable
}

func (e *Ended) Error() string {
	if e.Unwatchable != nil {
		return fmt.Sprintf("screen: the stream ended %s: %v", e.Reason, e.Unwatchable)
	}
	return fmt.Sprintf("screen: the stream ended %s", e.Reason)
}

// unwatchable is the refusal v is to a watch of a launch the record gives
// nothing to stream: its outcome, the record's status, its browser and the
// floor.
func (v verdict) unwatchable() *Unwatchable {
	return &Unwatchable{Outcome: v.outcome, Status: v.status, Browser: v.browser, Floor: browser.MinChromiumMajor}
}

// Record is what a stream hands its reader at once: its newest view, or its
// newest frame with the JPEG, which every stream of the job shares and none
// may change.
type Record struct {
	View  *StreamView
	Frame *browser.FrameMeta
	JPEG  []byte
}

// StreamView is a seat's browser's state as a person watching it is shown it:
// its [Status], as a read tells it ([tell]) and marked for them; the page as
// the box last reported it, whatever tells the outcome: its tabs, the dialogs
// its pages have open, and the boot and rev its state was numbered under; and
// the file chooser a page opened and the popup select one offers while a
// person holds the browser, told with the hub's account alone, since a box
// lists either only while a hold lives. Only a stream carries it, a watch
// being audited.
type StreamView struct {
	Status
	Tabs        []browser.Tab        `json:"tabs"`
	Dialogs     []browser.Dialog     `json:"dialogs"`
	FileChooser *browser.FileChooser `json:"file_chooser"`
	Select      *browser.Select      `json:"select"`
	Boot        string               `json:"boot"`
	Rev         int64                `json:"rev"`
}

// Followers follows the watched jobs of one viewer's node (the package doc's
// "A viewer's node follows each job once"): a follower a job, whatever
// streams of it the node serves, each a goroutine its followers count until
// [Followers.Close]. Safe for concurrent use.
type Followers struct {
	asker   *asker
	broker  FleetBroker
	records sandbox.PendingReader
	wires   *Wires
	// life is every follower's lifetime, ended by Close.
	life context.Context
	end  context.CancelFunc

	mu      sync.Mutex
	closed  bool
	jobs    map[uuid.UUID]*follower
	running sync.WaitGroup

	// order is the number the node's last watch or unwatch was decided under
	// ([Followers.draw]), and pace spaces the node's asks of each launch's
	// holder.
	order atomic.Int64
	pace  pacer
}

// NewFollowers builds a node's followers, refusing options that lack what they
// ask and follow with. Their followers run on ctx's values, never its
// cancellation: [Followers.Close] ends them.
func NewFollowers(ctx context.Context, o FleetOptions) (*Followers, error) {
	a, err := newAsker(o)
	if err != nil {
		return nil, err
	}
	if o.Records == nil {
		return nil, errFleetOptions
	}
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	f := &Followers{asker: a, broker: o.Broker, records: o.Records, wires: o.Wires, life: life, end: end,
		jobs: map[uuid.UUID]*follower{}}
	f.order.Store(time.Now().UnixNano())
	return f, nil
}

// draw is the number a watch or an unwatch the node decides now goes under,
// ordering its watches and unwatches at the hub ([Hub.Watch]): one above the
// last, counted from the wall clock's nanoseconds as the followers started, so
// the node's next process numbers past this one's unless its clock went back
// further than the restart took.
func (f *Followers) draw() int64 { return f.order.Add(1) }

// Admission is a watch [Followers.Admit] judged, the one value
// [Followers.Watch] starts a stream from: a watch is judged, then recorded,
// then started, and only Admit makes one, so the type holds that order.
type Admission struct {
	spec    WatchSpec
	verdict verdict
	// judged is set by Admit alone: the zero Admission was judged by nobody.
	judged bool
}

// Admit judges spec, the one judge of a watch, reading nothing and starting
// nothing: a spec naming no person, or a name past [MaxWatcherNameBytes], is
// refused first; then an *[Unwatchable] where the record the API's decision
// read gives nothing to stream, judged as every end of the stream is
// ([judge]); otherwise the [Admission] Watch starts the stream from.
func (f *Followers) Admit(spec WatchSpec) (Admission, error) {
	if spec.Person == uuid.Nil || len(spec.Name) > MaxWatcherNameBytes {
		return Admission{}, errWatchSpec
	}
	v := judge(spec.Run, spec.Found, spec.LaunchID)
	switch v.outcome {
	case OutcomeNotRunning, OutcomeNoBrowser, OutcomeWithheld, OutcomeLiveViewUnavailable:
		return Admission{}, v.unwatchable()
	}
	return Admission{spec: spec, verdict: v, judged: true}, nil
}

// Watch opens the stream a, an [Admission], admits, fed by its job's follower
// on this node, built for its first stream; a person's stream past
// [MaxStreamsPerPerson] of the job here ends their oldest superseded. Its one
// error is [ErrFollowersClosed]. An Admission Admit did not make, the zero
// one, was judged by nobody, and Watch panics on it as its caller's fault.
func (f *Followers) Watch(ctx context.Context, a Admission) (*Stream, error) {
	if !a.judged {
		panic("screen: Followers.Watch was handed an Admission Followers.Admit did not make; admit the watch first")
	}
	spec := a.spec
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, ErrFollowersClosed
	}
	s := &Stream{person: spec.Person, name: spec.Name, session: spec.Session, ready: make(chan struct{}, 1),
		admitted: spec.TakeAdmitted}
	if j := f.jobs[spec.LaunchID]; j != nil {
		s.job = j
		j.join(ctx, s)
		return s, nil
	}
	// A JOB'S FIRST STREAM joins its follower before the follower starts, so
	// its first renewal already names the stream's person.
	life, stop := context.WithCancel(f.life)
	j := &follower{f: f, launch: spec.LaunchID, turnID: spec.Run.TurnID, subject: topics.BrowserLive(spec.LaunchID),
		wake: make(chan struct{}, 1), left: make(chan struct{}, 1), stop: stop, run: spec.Run, found: spec.Found,
		verdict: a.verdict}
	f.jobs[spec.LaunchID] = j
	s.job = j
	j.join(ctx, s)
	f.running.Add(1)
	//nolint:contextcheck // the follower runs on its followers' lifetime, never this request's: it feeds every stream of the job until the last leaves or they close
	go j.follow(life)
	log.DebugContext(ctx, "executor_browser_followed", "turn_id", spec.Run.TurnID,
		"launch_id", spec.LaunchID.String())
	return s, nil
}

// Close drains the node's followers: every stream ends draining, each follower
// unwatches its job where it held a lease, its turn on the node's pace
// allowing ([pacer]), and stops listening, and Close waits for them. Safe to
// call more than once.
func (f *Followers) Close(ctx context.Context) {
	f.mu.Lock()
	f.closed = true
	jobs := f.jobs
	f.jobs = map[uuid.UUID]*follower{}
	for _, j := range jobs {
		j.endLocked(&Ended{Reason: types.WatchDraining})
	}
	f.mu.Unlock()
	f.running.Wait()
	f.end()
	if len(jobs) > 0 {
		log.InfoContext(ctx, "executor_browser_followers_closed", "jobs", len(jobs))
	}
}

// forget takes j off its followers' jobs and ends its streams with end: the
// record ended them, or it could not listen.
func (f *Followers) forget(j *follower, end *Ended) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jobs[j.launch] == j {
		delete(f.jobs, j.launch)
	}
	j.endLocked(end)
}

// leave takes s off its job; its last stream leaving has the follower unwatch,
// its turn allowing, and go, staying the job's follower until it has, so a
// stream of the job opened meanwhile rejoins it ([Followers.depart]).
func (f *Followers) leave(s *Stream) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j := s.job
	j.mu.Lock()
	defer j.mu.Unlock()
	if i := slices.Index(j.streams, s); i >= 0 {
		j.streams = slices.Delete(j.streams, i, i+1)
	}
	if len(j.streams) == 0 && !j.gone && !j.leaving {
		j.leaving = true
		select {
		case j.left <- struct{}{}:
		default:
		}
	}
}

// depart takes j, whose last stream left and which has unwatched, off its
// followers' jobs, true; or keeps it, false, where a stream joined it
// meanwhile, its follower going on, or where its unwatch was called off and
// it is to unwatch again. One a drain ended goes whatever it still watches,
// its unwatch asked as it ends ([follower.follow]).
func (f *Followers) depart(j *follower) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.gone && (len(j.streams) > 0 || j.watching) {
		j.leaving = len(j.streams) == 0
		return false
	}
	j.gone = true
	if f.jobs[j.launch] == j {
		delete(f.jobs, j.launch)
	}
	j.stop()
	return true
}

// Stream is one person's stream of a seat's browser on a viewer's node, fed by
// its job's follower: one slot for the newest view and one for the newest
// frame, each replacing one not yet taken, so a reader that lags is handed the
// newest, never a backlog. Its reader waits on [Stream.Ready] and takes with
// [Stream.Take]; [Stream.Close] ends it. Safe for concurrent use.
type Stream struct {
	job     *follower
	person  uuid.UUID
	name    string
	session uuid.UUID
	ready   chan struct{}
	// admitted is whether a take of the person's is admitted, as the API last
	// decided it, under the job's lock, which every view is told under.
	admitted bool

	mu    sync.Mutex
	view  *StreamView
	frame *frame
	ended error
}

// Ready says the stream has something for [Stream.Take]: a view, a frame, or
// its end. One signal covers everything since the last.
func (s *Stream) Ready() <-chan struct{} { return s.ready }

// Take hands over what the stream holds: its newest view first, then its
// newest frame, true for either and false for neither; and from its end on,
// the end (an *[Ended]), whatever it still held.
func (s *Stream) Take() (Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.ended != nil:
		return Record{}, false, s.ended
	case s.view != nil:
		v := s.view
		s.view = nil
		return Record{View: v}, true, nil
	case s.frame != nil:
		f := s.frame
		s.frame = nil
		meta := f.Meta
		return Record{Frame: &meta, JPEG: f.JPEG}, true, nil
	}
	return Record{}, false, nil
}

// SetTakeAdmitted says again whether a take of the stream's person is
// admitted, as the API decides whenever their hold is decided, and hands the
// stream the newest view told so where that moves its may_control, which is
// only beside a browser a take can hold ([Status.Takable]): a value it was
// told already hands nothing, and an ended stream takes nothing.
func (s *Stream) SetTakeAdmitted(admitted bool) {
	j := s.job
	j.mu.Lock()
	defer j.mu.Unlock()
	if s.admitted == admitted {
		return
	}
	s.admitted = admitted
	if shown, ok := j.shownLocked(); ok {
		if v := j.viewFor(shown, s); v.Takable() {
			s.hand(v, nil)
		}
	}
}

// Close ends the stream, its reader gone: its job's last stream to close has
// the job unwatched once its node's pace allows ([pacer]). Safe to call more
// than once.
func (s *Stream) Close() {
	s.end(&Ended{Reason: types.WatchClosed})
	s.job.f.leave(s)
}

// hand gives the stream a view, a frame or both, each replacing one not yet
// taken, a frame's batches going with it ([frame.after]), and signals its
// reader; nothing once it ended.
func (s *Stream) hand(v *StreamView, f *frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended != nil {
		return
	}
	if v != nil {
		s.view = v
	}
	if f != nil {
		s.frame = f.after(s.frame)
	}
	s.signal()
}

// end ends the stream with e, keeping the first end, and signals its reader.
func (s *Stream) end(e *Ended) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended == nil {
		s.ended = e
		s.view, s.frame = nil, nil
		s.signal()
	}
}

// signal wakes the stream's reader, never waiting; under s.mu.
func (s *Stream) signal() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// follower follows one watched job for every stream of it on its node: one
// subscription to the job's live subject and one renewal at a time.
type follower struct {
	f       *Followers
	launch  uuid.UUID
	turnID  string
	subject string
	// wake brings the next renewal forward: a hub's `closed`, another hub's
	// message, a gap. left has the follower unwatch: its last stream left.
	wake, left chan struct{}
	stop       context.CancelFunc

	mu sync.Mutex
	// gone is a follower that has ended, and leaving one whose last stream
	// left, which unwatches and goes unless a stream joins it meanwhile;
	// unwatching calls its unwatch off, waiting its turn or asked, for a
	// stream that does.
	gone, leaving bool
	unwatching    context.CancelFunc
	streams       []*Stream
	// run is the record last found, whose run and seat an unwatch is asked by
	// once a collection has removed it; found is whether the last read found
	// one; verdict is the judge's of what it read.
	run     sandbox.PendingRun
	found   bool
	verdict verdict
	// said is the holder's word as last heard since the record last left the
	// outcome to it, none before any; watching is whether a watch went out
	// since the last unwatch, answered or not, so the hub may hold the node's
	// lease, and asking whether a watch is asked and its reply not yet taken.
	said             word
	watching, asking bool
	// hub is the hub the newest reply named, heard the highest number heard
	// of it, view and frame the newest of each taken, with their numbers, and
	// handed the frame the streams were last handed.
	hub            string
	heard          int64
	view           *View
	viewN, frameN  int64
	frame, handed  *frame
	waiting        waiting
	shown          shownState
	shownSomething bool
}

// waiting is the newest message of each kind of a hub no reply has named yet,
// kept until one does, and whether any was heard while an ask was out.
type waiting struct {
	hub         string
	view, frame *liveMessage
	duringAsk   bool
}

// shownState is what a stream's view shows, before it is personalised: what
// the record and the holder tell ([tell]), and the page as the box last
// reported it, the hub's newest view's, whatever tells the outcome.
type shownState struct {
	told
	page *View
}

// same reports whether a and b show a person the same.
func (a shownState) same(b shownState) bool {
	switch {
	case a.outcome != b.outcome, a.node != b.node, a.status != b.status,
		(a.browser == nil) != (b.browser == nil), (a.hub == nil) != (b.hub == nil),
		(a.page == nil) != (b.page == nil):
		return false
	case a.browser != nil && *a.browser != *b.browser, a.hub != nil && !sameView(*a.hub, *b.hub):
		return false
	}
	return a.page == nil || samePage(*a.page, *b.page)
}

// join adds s to the job, superseding the person's oldest stream past
// [MaxStreamsPerPerson], and hands it what the job's streams show now, its view
// and the frame in one hand, so its reader takes the view first; there is no
// frame before a view was shown, frames coming only of a hub whose reply
// showed its word. A follower leaving is kept, its unwatch called off where it
// waits its turn or is out.
func (j *follower) join(ctx context.Context, s *Stream) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.leaving {
		j.leaving = false
		if j.unwatching != nil {
			j.unwatching()
		}
	}
	mine := 0
	for _, other := range j.streams {
		if other.person == s.person {
			mine++
		}
	}
	if mine >= MaxStreamsPerPerson {
		for i, other := range j.streams {
			if other.person == s.person {
				other.end(&Ended{Reason: types.WatchSuperseded})
				j.streams = slices.Delete(j.streams, i, i+1)
				log.DebugContext(ctx, "executor_browser_stream_superseded", "launch_id", j.launch.String(),
					"session", other.session.String(), "by", s.session.String())
				break
			}
		}
	}
	j.streams = append(j.streams, s)
	if shown, ok := j.shownLocked(); ok {
		s.hand(j.viewFor(shown, s), j.frame)
	}
}

// endLocked ends every stream of the job with end and stops its follower;
// under its followers' lock.
func (j *follower) endLocked(end *Ended) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, s := range j.streams {
		s.end(end)
	}
	j.streams, j.gone = nil, true
	j.stop()
}

// follow is the follower's life: it listens to the job's live subject first,
// then renews, at once and then at its pace, until its last stream leaves or
// its followers close, when it unwatches the job where it held a lease, each
// ask waiting its turn on the node's pace ([pacer]); a renewal whose people
// all left while it waited hands its turn to that unwatch, asked at once. A
// stream that joins before the unwatch's ask began, while a renewal is out or
// the unwatch waits its turn, leaves the renewals as they stood; one that
// joins once it began has the follower renew at once, its turn allowing,
// since the unwatch may have landed.
func (j *follower) follow(ctx context.Context) {
	defer j.f.running.Done()
	unlisten, err := j.f.broker.Listen(ctx, j.subject, j.hear)
	if err != nil {
		log.ErrorContext(ctx, "executor_browser_follow_failed", "turn_id", j.turnID, "launch_id", j.launch.String(),
			"error", err.Error(), "detail", "the job's screen cannot be heard on this node, so its streams end "+
				"failed and are opened again")
		j.f.forget(j, &Ended{Reason: types.WatchFailed})
		return
	}
	defer func() {
		if err := unlisten(context.WithoutCancel(ctx)); err != nil {
			log.WarnContext(ctx, "executor_browser_follow_not_withdrawn", "launch_id", j.launch.String(),
				"error", err.Error())
		}
	}()
	// EVERY END UNWATCHES where a watch went out since the last unwatch, a
	// drain's included: a stream that joined the follower as it unwatched,
	// calling the unwatch off or coming before it was decided, may end with
	// the drain, and the follower then goes still watching. One that departed
	// having unwatched asks nothing.
	defer j.unwatch(ctx, false)
	attempt := 0
	// began is when the last renewal began, and next when the next is due,
	// the zero time being at once.
	var began, next time.Time
	for {
		if j.departing() {
			if j.unwatch(ctx, true) {
				attempt, next = 0, time.Time{}
			}
			if j.f.depart(j) {
				return
			}
			continue
		}
		if !time.Now().Before(next) {
			began = time.Now()
			soon, over := j.renew(ctx)
			if over {
				return
			}
			if soon {
				attempt++
			} else {
				attempt = 0
			}
			next = began.Add(renewalWait(soon, attempt))
		}
		var woken, alive bool
		next, woken, alive = j.await(ctx, began, next)
		if !alive {
			return
		}
		if woken {
			attempt = 0
		}
	}
}

// renewalWait is how long after a renewal began the next is due: renewEvery
// after a reply that took a lease, else (soon) the attempt'th step of the
// floor's doubling; each spread by renewJitter, and never below renewFloor,
// which the floor's own step, spread, would fall a fifth below.
func renewalWait(soon bool, attempt int) time.Duration {
	wait := renewEvery
	if soon {
		wait = backoff.Doubling(attempt, renewFloor, renewEvery)
	}
	return max(renewFloor, backoff.Jitter(wait, renewJitter))
}

// departing reports whether the follower's last stream left.
func (j *follower) departing() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.departingLocked()
}

// departingLocked is [follower.departing] under j.mu.
func (j *follower) departingLocked() bool { return j.leaving && len(j.streams) == 0 }

// await waits until due, or for its last stream to leave, unless a stream
// joined it since; a wake brings the renewal due forward to no sooner than
// [renewFloor] after began. It answers when the renewal is due as it then
// stands, whether a wake came, and false for alive where ctx ended first.
func (j *follower) await(ctx context.Context, began, due time.Time) (next time.Time, woken, alive bool) {
	next = due
	timer := time.NewTimer(time.Until(next))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return next, woken, false
		case <-j.left:
			// A STREAM THAT JOINED BEFORE THE FOLLOWER ACTED on its last
			// stream's leaving keeps the lease as it stands, its person
			// named at the next renewal: it asks the holder nothing sooner.
			if j.departing() {
				return next, woken, true
			}
		case <-timer.C:
			return next, woken, true
		case <-j.wake:
			woken = true
			if soonest := began.Add(renewFloor); soonest.Before(next) {
				next = soonest
				timer.Reset(time.Until(next))
			}
		}
	}
}

// pacer is a node's pace for asking each launch's holder: its followers'
// watches and unwatches of one launch at least [renewFloor] apart, across
// successive followers of it as within one. It bounds asks, not turns, so a
// turn no ask began in goes back ([pacer.handBack]). Its zero value paces.
// Safe for concurrent use.
type pacer struct {
	mu sync.Mutex
	// began is, by launch, when the node's last ask of its holder began. An
	// entry goes once renewFloor old, at the node's next ask of any launch, so
	// it holds only the launches asked within a second of the last ask.
	began map[uuid.UUID]time.Time
}

// wait waits until renewFloor has passed since the node's last ask of
// launch's holder began, then counts an ask beginning now, its turn, true; or
// false, counting none, where ctx ended first. An ask waiting its turn is
// delayed, never dropped: only its own ctx ends the wait.
func (p *pacer) wait(ctx context.Context, launch uuid.UUID) (turn time.Time, ok bool) {
	for {
		p.mu.Lock()
		now := time.Now()
		for l, at := range p.began {
			if !now.Before(at.Add(renewFloor)) {
				delete(p.began, l)
			}
		}
		last, waits := p.began[launch]
		if !waits {
			if p.began == nil {
				p.began = map[uuid.UUID]time.Time{}
			}
			p.began[launch] = now
			p.mu.Unlock()
			return now, true
		}
		p.mu.Unlock()
		due := time.NewTimer(last.Add(renewFloor).Sub(now))
		select {
		case <-ctx.Done():
			due.Stop()
			return time.Time{}, false
		case <-due.C:
		}
	}
}

// handBack gives back launch's turn, counted at turn, where no ask began in
// it: the node's next ask of launch goes at once, which keeps the bound, the
// ask before it having begun a floor or more before turn. A turn another ask
// counted since stays, so a hand-back late past the floor frees nothing.
func (p *pacer) handBack(launch uuid.UUID, turn time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if at, ok := p.began[launch]; ok && at.Equal(turn) {
		delete(p.began, launch)
	}
}

// poke brings the next renewal forward, never waiting.
func (j *follower) poke() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

// renew reads the job's record and judges it ([follower.judged]), and where it
// runs the launch with a browser that relays its screen asks the holder to
// watch once the node's pace allows ([pacer]), naming the node's people as
// they then stand. A watch names at least one person, since one naming nobody
// would have the box capture for nobody: one whose people all left while it
// waited its turn asks nothing and hands the turn back, for the unwatch the
// follower then owes. A holder serving no screen for the job is believed only
// where the record, read again, still leaves the outcome to it. over is true
// where the record ended every stream; soon where the next renewal comes at
// the floor's pace: a launch still starting, a reply that took no lease, or a
// turn handed back, so a stream joining meanwhile is named within the floor.
func (j *follower) renew(ctx context.Context) (soon, over bool) {
	run, v, over := j.judged(ctx)
	if over || ctx.Err() != nil {
		return false, over
	}
	if !v.relays {
		// NOTHING TO ASK: a launch still starting, asked again at the floor's
		// pace, or a box the record keeps, a collection's claim or a park,
		// re-read at the renewal's.
		return v.outcome == OutcomeLaunching, false
	}
	turn, ok := j.f.pace.wait(ctx, j.launch)
	if !ok {
		return false, false
	}
	j.mu.Lock()
	if len(j.streams) == 0 {
		// NOBODY LEFT TO NAME, the job's streams gone while this waited its
		// turn: nothing is asked or numbered, and the turn goes back, so the
		// unwatch the follower owes, where it watched, takes it at once.
		j.mu.Unlock()
		j.f.pace.handBack(j.launch, turn)
		return true, false
	}
	// THE WATCH IS NUMBERED AS IT GOES OUT, past any unwatch of the launch
	// this node decided while it waited its turn, which it then overtakes.
	q := ask{mode: modeWatch, order: j.f.draw(), after: after{Hub: j.hub, FrameN: j.frameN, ViewN: j.viewN}}
	q.watchers, q.more = j.watchersLocked()
	j.watching, j.asking, j.waiting.duringAsk = true, true, false
	j.mu.Unlock()
	h, err := j.f.asker.ask(ctx, run, j.launch, q)
	if ctx.Err() != nil {
		return false, false
	}
	if err != nil {
		log.ErrorContext(ctx, "executor_browser_follow_unasked", "turn_id", j.turnID, "error", err.Error())
	}
	if h.servesNoScreen() {
		// THE RECORD, READ AGAIN, BEFORE THE HOLDER'S NO SCREEN: a stop's or a
		// loss's ending is decided, and a collection's claim made, before the
		// job's opening closes, so a renewal that read the record before and
		// asked after shows what the record says by then: the stream's end, the
		// claim's box_paused, or, for a claim already handed back, which runs
		// the job again, helper_silent (the package doc's "A viewer's node
		// follows each job once").
		if _, _, ended := j.judged(ctx); ended || ctx.Err() != nil {
			return false, ended
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.asking = false
	soon = j.tookLocked(h)
	j.pushLocked()
	return soon, false
}

// judged reads the job's record and judges it: where it judges the launch
// not_running, or gives it no browser to watch, every stream ends and over is
// true; otherwise its verdict is what the streams are shown, and one leaving
// to the holder what the record had decided forgets the holder's word heard
// before. An unreadable record ends nothing: the last one read stands, and is
// the one answered. Where ctx ends first, nothing is judged.
func (j *follower) judged(ctx context.Context) (_ sandbox.PendingRun, _ verdict, over bool) {
	run, found, err := j.f.records.Get(ctx, j.turnID)
	if ctx.Err() != nil {
		return sandbox.PendingRun{}, verdict{}, false
	}
	j.mu.Lock()
	if err != nil {
		log.WarnContext(ctx, "executor_browser_record_unread", "turn_id", j.turnID, "launch_id", j.launch.String(),
			"error", err.Error(), "detail", "the run's record could not be read, so the stream shows what the "+
				"last one read said and ends nothing")
		run, found = j.run, j.found
	}
	j.found = found
	if found {
		j.run = run
	}
	v := judge(run, found, j.launch)
	var end *Ended
	switch v.outcome {
	case OutcomeNotRunning:
		end = &Ended{Reason: types.WatchNotRunning, Unwatchable: v.unwatchable()}
	case OutcomeNoBrowser, OutcomeWithheld, OutcomeLiveViewUnavailable:
		end = &Ended{Reason: types.WatchNoBrowser, Unwatchable: v.unwatchable()}
	}
	if end != nil {
		j.mu.Unlock()
		j.f.forget(j, end)
		return run, v, true
	}
	if j.verdict.outcome != "" && v.outcome == "" {
		// THE HOLDER'S WORD FROM BEFORE THE RECORD DECIDED is older than what
		// the streams were shown since, so a record leaving the outcome to the
		// holder again, a claim handed back before its pause, has them keep
		// what they were shown until the holder is heard again.
		j.said = word{}
	}
	j.verdict = v
	j.pushLocked()
	j.mu.Unlock()
	return run, v, false
}

// watchersLocked is the distinct people of the job's streams, sorted by name,
// at most [MaxNodeWatchers] of them under the name their newest stream gave,
// and how many more; under j.mu.
func (j *follower) watchersLocked() ([]Watcher, int) {
	named := map[uuid.UUID]string{}
	for _, s := range j.streams {
		named[s.person] = s.name
	}
	people := make([]Watcher, 0, len(named))
	for person, name := range named {
		people = append(people, Watcher{Person: person, Name: name})
	}
	slices.SortFunc(people, func(a, b Watcher) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Person.String(), b.Person.String()))
	})
	if over := len(people) - MaxNodeWatchers; over > 0 {
		return people[:MaxNodeWatchers], over
	}
	return people, 0
}

// tookLocked takes what asking the holder came to: its word, and from a hub's
// ready or helper_silent the hub it names, with its word, view and frame as of
// the reply's number where no newer of each was taken, then the newest of
// each kind heard of that hub before the reply, where newer. A busy holder
// renewed the lease, and an overtaken ask changed nothing: neither changes
// what a stream shows. True where the next renewal comes at the floor's pace:
// a reply that took no lease, or carried nothing asked for; under j.mu.
func (j *follower) tookLocked(h heard) bool {
	rep := h.Reply
	if h.Answered && (rep.Answer == answerBusy || rep.Answer == answerOvertaken) {
		return true
	}
	if !h.Answered || (rep.Answer != answerReady && rep.Answer != answerHelperSilent) {
		j.said = h.word()
		return true
	}
	if rep.Hub != j.hub {
		j.hub, j.heard, j.view, j.viewN, j.frame, j.frameN = rep.Hub, 0, nil, 0, nil, 0
	}
	j.heard = max(j.heard, rep.N)
	// THE REPLY STATES WHAT THE HUB HELD AS OF ITS NUMBER, carried or not, so
	// nothing numbered at or below it is newer: a broadcast the follower took
	// after the reply was made stands, and a copy of an earlier message heard
	// after it shows nothing.
	if rep.N >= j.viewN {
		j.said = h.word()
		if rep.View != nil {
			j.view = rep.View
		}
		j.viewN = rep.N
	}
	if rep.N >= j.frameN {
		if rep.Frame != nil {
			j.takeFrameLocked(rep.Frame, rep.N)
		}
		j.frameN = rep.N
	}
	w := j.waiting
	j.waiting = waiting{}
	switch w.hub {
	case "":
	case rep.Hub:
		for _, m := range []*liveMessage{w.view, w.frame} {
			if m != nil {
				j.takeLocked(*m)
			}
		}
		// AN OLDER FRAME HEARD BEFORE THE REPLY was never handed, so the
		// reply's own, newer and not handed yet, is the first to show its
		// batches.
		if older := w.frame; older != nil && older.Frame != nil && older.N <= j.frameN && j.frame != nil &&
			j.frame != j.handed {
			j.frame = j.frame.after(older.Frame)
		}
	default:
		// ANOTHER HUB, which the reply did not name, is dropped: one heard
		// before the ask is not the holder's now, and one heard while it was
		// out may be newer than the reply, so the holder is asked again.
		if w.duringAsk {
			j.poke()
		}
	}
	return false
}

// hear is the job's live subject's listener: a message the fleet sealed for
// this job, of the hub the newest reply named, is taken where newer than what
// was taken of its kind; another hub's is kept until a reply names it, a newer
// frame listing the batches of the one it replaced, and brings the next
// renewal forward unless an ask is out, whose reply may name it, as a hub's
// `closed` and a gap in the numbers do. Every message refused is logged and
// shows nothing.
func (j *follower) hear(_ string, payload []byte) {
	m, disposition, err := j.f.wires.frames.Open(payload, time.Now())
	switch {
	case err == nil && m.V != FleetWireVersion:
		// A MESSAGE OF ANOTHER VERSION is not read as this build's shape: its
		// holder is of another build, which the renewal's answer says.
		log.Debug("executor_browser_message_refused", "launch_id", j.launch.String(),
			"detail", fmt.Sprintf("v is %d, and this build reads %d", m.V, FleetWireVersion))
		return
	case disposition == signedask.Tampered:
		log.Error("executor_browser_message_refused", "launch_id", j.launch.String(),
			"disposition", string(disposition), "detail", err.Error())
		return
	case disposition == signedask.Stale:
		// A COPY OF A MESSAGE past its validity and the allowance, or one
		// delayed that long: what keeps a copy harmless refused it anyway.
		log.Debug("executor_browser_message_refused", "launch_id", j.launch.String(),
			"disposition", string(disposition), "detail", err.Error())
		return
	case err != nil:
		log.Warn("executor_browser_message_refused", "launch_id", j.launch.String(),
			"disposition", string(disposition), "detail", err.Error())
		return
	case m.LaunchID != j.launch:
		log.Warn("executor_browser_message_refused", "launch_id", j.launch.String(),
			"detail", "the message, sealed for launch "+m.LaunchID.String()+", came on this job's subject")
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.gone {
		return
	}
	if m.Hub != j.hub {
		if j.waiting.hub != m.Hub {
			j.waiting = waiting{hub: m.Hub}
		}
		j.waiting.duringAsk = j.waiting.duringAsk || j.asking
		switch {
		case m.Kind == liveView && (j.waiting.view == nil || m.N > j.waiting.view.N):
			j.waiting.view = &m
		case m.Kind == liveFrame && (j.waiting.frame == nil || m.N > j.waiting.frame.N):
			if j.waiting.frame != nil && m.Frame != nil {
				m.Frame = m.Frame.after(j.waiting.frame.Frame)
			}
			j.waiting.frame = &m
		}
		if !j.asking {
			j.poke()
		}
		return
	}
	if m.N > j.heard+1 || m.Kind == liveClosed {
		j.poke()
	}
	j.takeLocked(m)
	j.pushLocked()
}

// takeLocked takes m, a message of the hub followed, where it is newer than
// what was taken of its kind; under j.mu.
func (j *follower) takeLocked(m liveMessage) {
	j.heard = max(j.heard, m.N)
	switch {
	case m.Kind == liveView && m.View != nil && m.N > j.viewN:
		j.view, j.viewN = m.View, m.N
		j.said = word{outcome: m.View.Outcome, own: true}
	case m.Kind == liveFrame && m.Frame != nil && m.N > j.frameN:
		j.takeFrameLocked(m.Frame, m.N)
	}
}

// takeFrameLocked takes f, numbered n, for [follower.pushLocked] to hand every
// stream, unless it is the frame already taken, sent again; where it replaces
// one not handed, as a reply's own replaced by a newer one heard before the
// reply, it lists that one's batches too ([frame.after]); under j.mu.
func (j *follower) takeFrameLocked(f *frame, n int64) {
	j.frameN = n
	if j.frame != nil && j.frame.Meta.Boot == f.Meta.Boot && j.frame.Meta.Seq == f.Meta.Seq {
		return
	}
	if j.frame != j.handed {
		f = f.after(j.frame)
	}
	j.frame = f
}

// shownLocked is what the job's streams show now: what the record's verdict
// and the holder's word tell ([tell]), with the page as the box last reported
// it, else what they were last shown, kept while the holder is unheard since
// the record left it the outcome ([follower.judged]); false where they were
// shown nothing; under j.mu.
func (j *follower) shownLocked() (shownState, bool) {
	t := tell(j.verdict, j.said, j.view)
	if t.outcome == "" {
		return j.shown, j.shownSomething
	}
	return shownState{told: t, page: j.view}, true
}

// pushLocked hands every stream, in one hand, its view where what the job
// shows changed and the frame taken since the streams were last handed one,
// which the stream gives its reader view first ([Stream.Take]): handed apart,
// a reply's frame could be taken before its view; under j.mu.
func (j *follower) pushLocked() {
	shown, ok := j.shownLocked()
	changed := ok && (!j.shownSomething || !shown.same(j.shown))
	var f *frame
	if j.frame != j.handed {
		f, j.handed = j.frame, j.frame
	}
	if !changed && f == nil {
		return
	}
	if changed {
		j.shown, j.shownSomething = shown, true
	}
	for _, s := range j.streams {
		var v *StreamView
		if changed {
			v = j.viewFor(shown, s)
		}
		s.hand(v, f)
	}
}

// viewFor is what shown is to s's person: what it tells, marked for them as a
// read's answer is ([told.statusFor]), whether they may take the browser
// among it, the page as the box last reported it, and the file chooser and
// the select where it tells the hub's account ([StreamView]); under j.mu.
func (j *follower) viewFor(shown shownState, s *Stream) *StreamView {
	v := &StreamView{Status: shown.statusFor(j.turnID, j.launch, s.person, s.admitted), Tabs: []browser.Tab{},
		Dialogs: []browser.Dialog{}}
	if p := shown.page; p != nil {
		if p.Tabs != nil {
			v.Tabs = p.Tabs
		}
		if p.Dialogs != nil {
			v.Dialogs = p.Dialogs
		}
		v.Boot, v.Rev = p.Boot, p.Rev
	}
	if h := shown.hub; h != nil {
		v.FileChooser, v.Select = h.FileChooser, h.Select
	}
	return v
}

// unwatch tells the holder the node no longer watches, where a watch went out
// since the last unwatch, answered or not, since the hub may hold the node's
// lease from it or from an earlier one, under the number drawn as it decides:
// once the node's pace allows ([pacer]), within an ask's budget, on ctx's
// values but never its cancellation, since the follower is ending, and called
// off only by a stream joining the follower meanwhile ([follower.join]), which
// leaves it to be asked again should that stream leave too, or end as the
// node drains. leaving decides it only while the follower's last stream is
// still gone. asked is whether its ask began, so that it may have reached the
// holder.
func (j *follower) unwatch(ctx context.Context, leaving bool) (asked bool) {
	j.mu.Lock()
	if !j.watching || (leaving && !j.departingLocked()) {
		j.mu.Unlock()
		return false
	}
	run := j.run
	q := ask{mode: modeUnwatch, order: j.f.draw()}
	askCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	j.watching, j.unwatching = false, cancel
	j.mu.Unlock()
	var err error
	if _, asked = j.f.pace.wait(askCtx, j.launch); asked {
		_, err = j.f.asker.ask(askCtx, run, j.launch, q)
	}
	j.mu.Lock()
	j.unwatching = nil
	// CALLED OFF BY A STREAM JOINING, it may not have reached the holder, so
	// the hub may still hold the node's lease.
	j.watching = j.watching || askCtx.Err() != nil
	j.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) {
		log.WarnContext(ctx, "executor_browser_follow_unasked", "turn_id", j.turnID, "error", err.Error())
	}
	return asked
}
