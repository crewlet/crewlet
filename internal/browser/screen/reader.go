package screen

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// StatusVersion is the shape of a seat's browser's state as a client reads it
// ([Status]), apart from what nodes send each other ([FleetWireVersion]) and
// from the box's wire.
const StatusVersion = 1

// Status is a seat's browser's state as a person reading its run is told it:
// the outcome, decided where it is known, the run's record's account of the
// launch and its browser, and the holder's of the box, every flag and number
// sent. Never a word of the page: no tab, title or address, and no boot or
// rev (the package doc's "The query carries no page words").
type Status struct {
	V        int         `json:"v"`
	TurnID   string      `json:"turn_id"`
	LaunchID uuid.UUID   `json:"launch_id"`
	Outcome  ViewOutcome `json:"outcome"`
	// RecordStatus is the record's status where the outcome is not_running,
	// sandbox.StatusReplaced for one naming another launch, [StatusEnded] for
	// one whose ending is decided, and "" with no record or for any other
	// outcome.
	RecordStatus string `json:"status"`
	// Node is the node of a holder that did not answer, for owner_silent;
	// "" for any other outcome, and for a seat nothing holds or whose lease
	// could not be read, where no holder was asked.
	Node string `json:"node"`
	// Floor is the Chromium major a box's screen is shown at or above
	// (browser.MinChromiumMajor).
	Floor int `json:"floor"`
	// Browser is the launch's browser as its record has it, nil where the
	// record names none of this launch's.
	Browser *Browser `json:"browser"`
	// Running, Checkin, RelaySeen and the watchers are the hub's account of
	// the box, told beside its own ready or helper_silent alone ([tell]):
	// what the browser is doing, whether the job's connection holds it, when
	// the relay was last heard (null before the hub hears it, as a check-in
	// is null before the first), and who watches, at most MaxViewWatchers of
	// them and a count of the rest.
	Running      browser.RunState `json:"running"`
	Checkin      *Checkin         `json:"checkin"`
	RelaySeen    *time.Time       `json:"relay_seen"`
	Watchers     []StatusWatcher  `json:"watchers"`
	WatchersMore int              `json:"watchers_more"`
	// Control is a person's control of the browser, of the hub's account,
	// where the holder serves it and the box plays a hold: who holds it, by
	// their seat's handle, and whether that is the person asking; null
	// otherwise. ControlServed, which no client is told, is that account's
	// word on whether the holder serves control at all, and false wherever
	// the account is not told.
	Control       *StatusControl `json:"control"`
	ControlServed bool           `json:"-"`
	// MayControl is whether the person asking may take the browser: a take of
	// theirs admitted, which the API decides (internal/api/browserapi), beside
	// a browser a take can hold ([Status.Takable]), so false wherever its
	// admission or this view would refuse a take. Who holds it is the store's
	// to answer, and whether a node draining for a shutdown takes it the node's.
	MayControl bool `json:"may_control"`
}

// Takable reports whether st tells a browser a take can hold: ready, with the
// hub's account of who controls it, which it gives only where the holder
// serves control and the box's check-in names the hold among what it plays.
// A take refuses any other (internal/api/browserapi), so nobody is offered
// the browser beside one ([told.statusFor]).
func (st Status) Takable() bool { return st.Outcome == OutcomeReady && st.Control != nil }

// StatusControl is a person's control of a seat's browser as somebody reading
// its run is told it: the phase, and of a live tenure its epoch, the holder's
// seat handle, whether they are the person asking, and since when, the
// store's instant, null with nobody holding it. Never the holder's id.
type StatusControl struct {
	Phase  control.Phase `json:"phase"`
	Epoch  int64         `json:"epoch"`
	Holder string        `json:"holder" untrusted:"name"`
	You    bool          `json:"you"`
	Since  *time.Time    `json:"since"`
}

// StatusWatcher is a person watching a seat's browser as somebody else is
// shown them: their name, and whether they are the person asking. Never
// their id.
type StatusWatcher struct {
	Name string `json:"name"`
	You  bool   `json:"you"`
}

// Browser is a launch's browser as its record has it, as a person is shown
// it: ready or withheld, why, and its Chromium. The versions the box printed
// of its other parts (Node.js, the helper, the Playwright pin) stay on the
// record.
type Browser struct {
	State         browser.EnsureVerdict   `json:"state"`
	Reason        browser.EnsureReason    `json:"reason"`
	Cause         browser.EnsureCause     `json:"cause"`
	Chromium      string                  `json:"chromium"`
	ChromiumMajor int                     `json:"chromium_major"`
	Build         browser.ChromiumBuild   `json:"build"`
	Sandbox       browser.ChromiumSandbox `json:"sandbox"`
	Outdated      bool                    `json:"outdated"`
}

// browserOf is b as a person is shown it, nil for none.
func browserOf(b *types.ExecutorBrowser) *Browser {
	if b == nil {
		return nil
	}
	return &Browser{State: b.State, Reason: b.Reason, Cause: b.Cause, Chromium: b.Chromium,
		ChromiumMajor: b.ChromiumMajor, Build: b.Build, Sandbox: b.Sandbox, Outdated: b.Outdated}
}

// readReuse is how long what the node's one ask of a launch heard answers
// every read of it this node makes: a third of [WatchLapse], half the Browser
// row's twenty-second poll, so one reader is still answered afresh at every
// poll, while the node asks a launch's holder at most once each ten seconds,
// whatever its readers do ([Reader.heard]), and once more after each change
// to its control a gesture here stored ([Reader.Forget]); the holder keeps
// each ask's id for the deadline and [ClockAllowance]: 720 ids, about 72 KB,
// a launch and viewer node, and one a change.
const readReuse = WatchLapse / 3

// Reader answers what state a seat's browser is in, for a person reading a
// run, from a viewer's node: from the run's record the API's decision read,
// judged by the one judge ([judge]), and only where the record leaves it to
// the seat's holder, from the holder asked in read mode, which takes no lease
// and carries no frame and no word of the page. Reads of one launch share one
// ask, which no reader's end cuts short, and what it heard for [readReuse],
// or until a gesture here changes the launch's control ([Reader.Forget]).
// Safe for concurrent use.
type Reader struct {
	asker *asker

	mu    sync.Mutex
	reads map[uuid.UUID]*read
}

// read is the one ask of a launch's holder in read mode, shared by every read
// of the launch on the node: done closes once the ask ended, heard or err set,
// at the instant it ended by this node's clock.
type read struct {
	done  chan struct{}
	heard heard
	err   error
	at    time.Time
}

// NewReader builds a node's reader, refusing options that lack what it asks
// with.
func NewReader(o FleetOptions) (*Reader, error) {
	a, err := newAsker(o)
	if err != nil {
		return nil, err
	}
	return &Reader{asker: a, reads: map[uuid.UUID]*read{}}, nil
}

// ViewQuery is one question of a seat's browser's state: the run's record as
// the API's decision read it and whether one was found, the run and launch
// asked about, the person asking, whom the watchers and the control mark, and
// whether a take of theirs is admitted, which the API decides on that record.
type ViewQuery struct {
	Run          sandbox.PendingRun
	Found        bool
	TurnID       string
	LaunchID     uuid.UUID
	Viewer       uuid.UUID
	TakeAdmitted bool
}

// View answers q from its record, reading no store, and asks the seat's holder
// only where the record says the launch runs with a browser that relays its
// screen. An error is ctx ending, or a record naming no seat: a holder that
// does not answer is an outcome, owner_silent.
func (r *Reader) View(ctx context.Context, q ViewQuery) (Status, error) {
	v := judge(q.Run, q.Found, q.LaunchID)
	if v.outcome != "" {
		return tell(v, word{}, nil).statusFor(q.TurnID, q.LaunchID, q.Viewer, q.TakeAdmitted), nil
	}
	h, err := r.heard(ctx, q.Run, q.LaunchID)
	if err != nil {
		return Status{}, err
	}
	return tell(v, h.word(), h.Reply.View).statusFor(q.TurnID, q.LaunchID, q.Viewer, q.TakeAdmitted), nil
}

// heard is what the holder of run's seat says of launch in read mode: what the
// node's one ask of the launch heard, ended within [readReuse], waited for
// while it is out, or started now for every read of the launch, though never
// by a reader whose context has ended. The ask runs apart from every reader,
// on ctx's values but never its cancellation, so a reader whose context ends
// stops waiting and the ask goes on for the others: the node asks a launch's
// holder at most once each readReuse, whatever its readers do, and once more
// after each [Reader.Forget].
func (r *Reader) heard(ctx context.Context, run sandbox.PendingRun, launch uuid.UUID) (heard, error) {
	if err := ctx.Err(); err != nil {
		return heard{}, err
	}
	r.mu.Lock()
	now := time.Now()
	for id, done := range r.reads {
		if !done.at.IsZero() && now.Sub(done.at) >= readReuse {
			delete(r.reads, id)
		}
	}
	shared := r.reads[launch]
	if shared == nil {
		shared = &read{done: make(chan struct{})}
		r.reads[launch] = shared
		go r.ask(context.WithoutCancel(ctx), shared, run, launch)
	}
	r.mu.Unlock()
	select {
	case <-shared.done:
		return shared.heard, shared.err
	case <-ctx.Done():
		return heard{}, ctx.Err()
	}
}

// ask is shared's one ask, which ends within [askBudget] on its own, since
// nothing cancels ctx: what it heard, or a record naming no seat, answers each
// read that joined it, and every later read of the launch until readReuse has
// passed from its end, unless [Reader.Forget] ended the shared read first.
func (r *Reader) ask(ctx context.Context, shared *read, run sandbox.PendingRun, launch uuid.UUID) {
	h, err := r.asker.ask(ctx, run, launch, ask{mode: modeRead})
	r.mu.Lock()
	defer r.mu.Unlock()
	shared.heard, shared.err, shared.at = h, err, time.Now()
	close(shared.done)
}

// Forget ends the node's shared read of launch, heard or still out, as a
// person's gesture here that stored a change to its control, by this node's
// write or the holder's, is answered (internal/api/browserapi): a read begun
// after asks the holder afresh, answered as the holder's hub then tells the
// control, while a read already waiting on an ask keeps that ask's answer.
// Each costs the holder at most one ask more than [readReuse] allows. A change
// a gesture on another node stored, or one the holder's job made on its own,
// reaches this node's reads within readReuse.
func (r *Reader) Forget(launch uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.reads, launch)
}

// statusFor is t as viewer is told it, a read's answer or a stream's
// ([follower.viewFor]): the hub's account of the box only where t tells one,
// and whether they may take the browser, where a take of theirs is admitted
// and t tells one a take can hold, so a read and a stream offer it alike.
func (t told) statusFor(turnID string, launch, viewer uuid.UUID, admitted bool) Status {
	st := Status{V: StatusVersion, TurnID: turnID, LaunchID: launch, Outcome: t.outcome, RecordStatus: t.status,
		Node: t.node, Floor: browser.MinChromiumMajor, Browser: t.browser, Watchers: []StatusWatcher{}}
	if t.hub != nil {
		st.withView(*t.hub, viewer)
	}
	st.MayControl = admitted && st.Takable()
	return st
}

// withView sets st's account of the box from a holder's view, each watcher
// and the control's holder marked where they are viewer: what differs from
// one reader's to another's is only the mark, so a read's answer is shared
// and its view never changed.
func (st *Status) withView(view View, viewer uuid.UUID) {
	st.Running, st.Checkin, st.WatchersMore = view.Running, view.Checkin, view.WatchersMore
	st.ControlServed, st.Control = view.ControlServed, nil
	if c := view.Control; c != nil {
		st.Control = &StatusControl{Phase: c.Phase, Epoch: c.Epoch, Holder: c.Holder,
			You: c.Owner != uuid.Nil && c.Owner == viewer}
		if !c.Since.IsZero() {
			since := c.Since
			st.Control.Since = &since
		}
	}
	st.RelaySeen = nil
	if !view.RelaySeen.IsZero() {
		seen := view.RelaySeen
		st.RelaySeen = &seen
	}
	st.Watchers = make([]StatusWatcher, 0, len(view.Watchers))
	for _, w := range view.Watchers {
		st.Watchers = append(st.Watchers, StatusWatcher{Name: w.Name, You: w.Person == viewer})
	}
}
