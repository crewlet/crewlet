package memsync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// consumerCleanupTimeout bounds deleting one of a hydration's consumers
// ([Syncer.deleteConsumer]), beside its request's crossing at the floor across
// a link. Five seconds, the client's request term, and no longer because this
// runs inside seat acquisition. Asked once: a lost deletion costs nothing,
// since the server reaps an idle consumer itself ([Syncer.reapAfter]).
const consumerCleanupTimeout = 5 * time.Second

// boundaryReadTimeout bounds the read of where a seat's own writes begin
// ([Syncer.recordBoundary]). It reads one row of this node's own store (node
// migration 0041's change sequence) and crosses no link, so a flat bound fits;
// moving it across a link needs a bound that follows the link's pace, as
// [Syncer.barrier]'s does. Bounded because it runs inside seat acquisition on a
// context with no deadline. Five seconds is the store's default lock wait
// (store.Options.BusyTimeout): a read still waiting then is a store in
// trouble, and the seat is refused until the next sweep.
const boundaryReadTimeout = 5 * time.Second

// exportPageBytes is how many bytes of carried values one read of a table
// holds before publishing them, always at least one row ([exportPage]).
//
// Bytes, not rows: one row can hold up to the transport's 8 MiB, and a drain
// flushes every held seat at once (seat.Host.ReleaseAll), each holding a page
// and the encoded bodies of the rows it has out, a page again and a third more
// for a vector's base64: about 117 MiB at fifty seats. It bounds memory and
// what a publish has out, since no row of the next page is sent before the
// page's last is answered ([Syncer.publishPage]). A mebibyte is about a
// hundred rows of 1 536-dimension vectors, so a page's one index seek is under
// a percent of what it feeds; less pays a seek every few rows, more only
// raises the drain's peak. A judgement, not a measurement.
const exportPageBytes = 1 << 20

// rowsInFlight is how many rows a publish has sent and not yet had answered
// ([Syncer.publishPage]). One at a time, a publish carried a row a broker round
// trip whatever the link's rate: a flush's five seconds about fifty rows at
// 100 ms (crewlet/crewlet#1041). 64 carries some 3,000 there, past the hundreds
// a vector fill stamps again, and is what the heartbeat sends at once on the
// same connection (seat's renewConcurrency). What is out is never more than a
// page ([exportPageBytes]), and across a link no more than its one window
// ([Config.Window]), which 64 rows of 2 KiB fill, so a request behind them
// keeps its term. A member's drain, every seat at once, has 3,200 rows and
// some 67 MiB out at fifty seats, inside the memory stream's ingest queue
// (nats-server's default 100,000 messages and 128 MiB; package doc).
const rowsInFlight = 64

// AgentIDFor derives a seat's stable id from its handle (ADR-0013), or "" where
// there is none to derive. An empty id is no address on the changelog (the
// broker refuses an empty seat token), so [Syncer.PublishOwn],
// [Syncer.PublishBacklog] and [Syncer.Hydrate] do nothing for it and record no
// boundary. Injected because the derivation belongs to the organization model
// and this package needs only this one function of it.
type AgentIDFor func(handle string) string

// Syncer carries a seat's memory between the nodes that run it.
type Syncer struct {
	db      *store.DB
	js      jetstream.JetStream
	agentID AgentIDFor

	// marks is the per-seat, per-table, per-range watermark: the watermark
	// column's value (a change sequence never handed out twice, so a later row
	// is above it) of the range's last row the changelog acknowledged. OWN is
	// rows stamped above the holding's boundary ([seatHolding]),
	// [Syncer.PublishOwn]'s; BACKLOG those at or below it,
	// [Syncer.PublishBacklog]'s. Each has its own mark, moved past each
	// acknowledged row, so a cut publish keeps what it carried.
	//
	// In memory only, deliberately: no state to keep correct, at the cost of a
	// republish after a restart or a release ([Syncer.Forget]), which the
	// stream collapses onto the same subjects. A mark moves only under the
	// holding its call began in, so an ended holding skips no rows of the next.
	mu    sync.Mutex
	marks map[markKey]int64

	// holdings is this node's holding of each seat it may publish
	// ([seatHolding]): live once its hydration here completes
	// ([Syncer.recordBoundary]), releasing once its release begins
	// ([Syncer.Releasing]), gone once the release forgets it ([Syncer.Forget]).
	// A seat with none is published by nobody here. Under mu, in memory, as
	// marks are.
	holdings map[string]*seatHolding

	// inFlight is how many rows a publish has out at once: [rowsInFlight],
	// and 1 in a case that steps through a publish a row at a time.
	inFlight int

	// beforePage, a test's seam unset in production, is called with a range and
	// a table before each page's start is read: the window between
	// one page's last mark and the next page's read.
	beforePage func(of markRange, table string)

	// beforeBoundary, a test's seam unset in production, is called just before
	// a hydration reads its boundary ([Syncer.recordBoundary]).
	beforeBoundary func()

	// said, a test's seam unset in production, receives each line
	// [Syncer.info] logs.
	said func(msg string, args ...any)

	// timing is the provisioning timing of the broker this node reaches
	// ([Config.Clustered]): the cadences a hydration's requests are asked again
	// at.
	timing jsprovision.Timing

	// pace is how long a mebibyte takes to cross this node's link at the
	// promised floor ([objstore.MiBPace]), and 0 in a member's own process
	// ([Config.AcrossLink]): each hydration request's term for its bytes.
	pace time.Duration

	// window is the ONE window of the link this node's connection crosses
	// ([Config.Window]), which every replay pull takes from before it is
	// asked and which bounds what it carries ([Syncer.pullBound]), and every
	// published row before it is sent ([Syncer.sendRow]); nil in a member's
	// own process.
	window *jsapi.Window

	// link is the meter of the link this node's connection crosses
	// ([Config.Link]), and nil where it crosses none or nobody meters it.
	link Link

	// copies, a test's seam nil in production, is where a hydration's replays
	// make their consumers ([Syncer.replays]); nil means the changelog's own
	// ([changelogCopies]).
	copies copies

	// leftOut, a test's seam unset in production, receives what a hydration did
	// not carry each time its memory_rows_not_carried line says so
	// ([Syncer.settleNotCarried]).
	leftOut func(notCarried)
}

// New builds a syncer, or returns nil when this node cannot carry memory: a
// working-looking syncer with no broker would let a caller believe its seats'
// memory travelled.
//
// It takes a JetStream client, which decides the domain or account the broker
// is addressed in (internal/jsapi). Build it over the coordination connection,
// never the queue's (ADR-0001): a replay's ordered consumer would sit on the
// read loop every mailbox consumes through. It is the same on every topology
// because no answer but a pull's carries a row, and a pull is bounded by the
// connection's own limit ([Syncer.pullBytes]); the topology changes only each
// request's term and a pull's window across a link ([Config]). A link meter
// handed to a node in its broker's own process is refused.
func New(db *store.DB, js jetstream.JetStream, agentID AgentIDFor, cfg Config) (*Syncer, error) {
	if db == nil || js == nil || agentID == nil {
		return nil, nil
	}
	s := &Syncer{db: db, js: js, agentID: agentID, marks: map[markKey]int64{},
		holdings: map[string]*seatHolding{}, timing: jsprovision.Clustered(cfg.Clustered).Timing(),
		inFlight: rowsInFlight}
	switch {
	case cfg.AcrossLink && cfg.Window == nil:
		return nil, errors.New("memsync: a node whose connection reaches the memory changelog " +
			"across a link pulls inside its link's one window, and none was handed it " +
			"(Config.AcrossLink is set without Config.Window)")
	case cfg.AcrossLink:
		s.pace, s.window, s.link = objstore.MiBPace, cfg.Window, cfg.Link
	case cfg.Link != nil || cfg.Window != nil:
		return nil, errors.New("memsync: a node whose connection reaches the memory changelog " +
			"in its own process crosses no link, so it has none to meter or window " +
			"(Config.Link or Config.Window is set without Config.AcrossLink)")
	}
	return s, nil
}

// Window is the link's window every replay pull takes from ([Config.Window]),
// or nil where [Config.AcrossLink] said the connection crosses none and a pull
// carries the connection's own bound ([Syncer.pullBytes]). The engine's test
// of its wiring reads it here.
func (s *Syncer) Window() *jsapi.Window { return s.window }

// info logs one of a hydration's lines at info, and hands it to the said seam
// where a case set one.
func (s *Syncer) info(ctx context.Context, msg string, args ...any) {
	log.InfoContext(ctx, msg, args...)
	if s.said != nil {
		s.said(msg, args...)
	}
}

// holding is who this node's holding of a seat lets publish its memory: the
// memory sync cycle while live, the release's flush while releasing, never both
// (the flush starts once the rows the cycle had out are answered,
// [Syncer.awaitLanded]), and neither before the hydration here completes or
// after the release forgets it. The changelog is last writer wins per row, so
// it is safe only with one publisher of a seat at a time (package doc, "How it
// is fixed").
type holding string

const (
	// live is a seat whose hydration here completed and whose release has
	// not begun: the memory sync cycle carries it ([Syncer.PublishOwn],
	// [Syncer.PublishBacklog]).
	live holding = "live"

	// releasing is a seat whose release has begun ([Syncer.Releasing]): the
	// release's flush carries it ([Syncer.FlushOwn], [Syncer.FlushBacklog]),
	// and a cycle partway through it sends no more rows.
	releasing holding = "releasing"
)

// seatHolding is one holding of a seat on this node, from the hydration that
// completed it to the release that forgot it, and where its writes begin.
// Compared by address: a publish carries a row or moves a mark only while the
// holding it began under is still the seat's, so no call goes on under the
// next holding or its boundary.
type seatHolding struct {
	// state is which caller the holding lets publish the seat, under
	// [Syncer.mu].
	state holding

	// boundary is where the holding's own writes begin: this node's change
	// sequence as the hydration completed ([Syncer.recordBoundary]). Fixed for
	// the holding's life.
	boundary int64

	// flying is the rows the cycle's calls have sent and not yet had answered
	// and marked, and landed, made as the release begins, is closed once none
	// is: both under [Syncer.mu] ([Syncer.awaitLanded]).
	flying int
	landed chan struct{}

	// released is closed as the release begins, waking a cycle's row waiting
	// for the link's window ([Syncer.takeWindow]).
	released chan struct{}
}

// newHolding is a live holding whose own writes begin above boundary.
func newHolding(boundary int64) *seatHolding {
	return &seatHolding{state: live, boundary: boundary, released: make(chan struct{})}
}

// ErrNotHeld is what a publish answers when this node's holding of the seat
// does not let that call carry it ([holding]): at once when the call begins,
// or at the next row it would send when the holding changes under it. To a
// cycle it is nothing to report; a release flushes only a holding
// [Syncer.Releasing] turned, so to a flush it is a holding that ended under it.
// errors.Is-comparable.
var ErrNotHeld = errors.New("memsync: this node's holding of the seat does not let this " +
	"call publish it")

// markRange is one of the two ranges a seat's rows of a table fall
// in about its boundary: each is carried by a call of its own and marked
// apart.
type markRange string

const (
	// ownRange is the rows stamped above the seat's boundary: what its
	// holding here has written, [Syncer.PublishOwn]'s.
	ownRange markRange = "own"

	// backlogRange is the rows stamped at or below it: what this node held
	// for the seat when its hydration here completed,
	// [Syncer.PublishBacklog]'s.
	backlogRange markRange = "backlog"
)

// markKey names one mark: a seat's, of one table, over one range. A struct
// rather than a joined string, so a seat's marks are found by its handle,
// never by a prefix match.
type markKey struct {
	handle string
	table  string
	of     markRange
}

// seat resolves a handle into both spellings the schema uses.
func (s *Syncer) seat(handle string) seatRef {
	return seatRef{Handle: handle, AgentID: s.agentID(handle)}
}

// Carried is what one publish of a seat got the changelog to acknowledge: its
// own pass's ([Syncer.PublishOwn]) or its backlog's ([Syncer.PublishBacklog]),
// which the caller tells apart by the call it made.
type Carried struct {
	// Rows is every row acknowledged before the first that was not, in the
	// order sent, each of which moved a mark of the call's range: no later
	// publish of that range sends it again, until it changes or a restart or
	// a release zeroes the marks. A row acknowledged after one that failed
	// moved none and is not counted.
	Rows int

	// StoppedIn is the table a publish that did not reach its end stopped
	// in, which keeps what the publish carried of it.
	StoppedIn string
}

// PublishOwn is the seat's OWN PASS, which the engine's memory sync cycle gives
// every held seat ahead of the turn their backlogs share (a release calls
// [Syncer.FlushOwn]): what this node's holding wrote or changed, stamped above
// its boundary. It answers [ErrNotHeld] and reads nothing unless the holding
// is live, and checks again before each row it sends ([Syncer.stillHolds]).
// Each table ([tables]) goes a page at a time ([exportPage]) above the larger
// of the boundary and its own mark, read again each page since another call of
// the range may have moved it; a page's rows go out [rowsInFlight] at a time,
// and the mark moves past each acknowledged in order, so a cut publish keeps
// what it carried ([Syncer.publishPage]). It returns at the first error, with
// what was acknowledged.
func (s *Syncer) PublishOwn(ctx context.Context, handle string) (Carried, error) {
	return s.publish(ctx, handle, live, ownRange)
}

// PublishBacklog carries the seat's BACKLOG, its rows at or below the boundary
// (what this node held as its hydration here completed; package doc, "How it
// is fixed"), and says what the changelog acknowledged. The memory sync cycle
// calls it after the held seats' own passes; a release calls
// [Syncer.FlushBacklog]. Live holdings only, checked as [Syncer.PublishOwn]'s
// are. Each table ([tables]) goes a page at a time
// ([exportBacklogPage]) above its backlog mark, up to the boundary. A table
// read to the boundary, every row acknowledged, has its mark set there and is
// never read again: every row at or below it had committed when the boundary
// was read. That move counts nothing in [Carried.Rows]. It returns at the
// first error, with what was acknowledged.
func (s *Syncer) PublishBacklog(ctx context.Context, handle string) (Carried, error) {
	return s.publish(ctx, handle, live, backlogRange)
}

// Releasing turns the seat's live holding here to releasing, and says whether
// there was one: from now on its memory is the release's flush's to carry
// ([Syncer.FlushOwn], [Syncer.FlushBacklog]), and a cycle sends no more rows.
// The release flushes only on true, so a seat whose hydration here failed or
// never ran flushes nothing, rather than put this node's possibly older
// onboarding marker over the changelog's. A taking that
// fails after its hydration completed is live, and flushes back the
// changelog's own copies, which puts nothing older over them.
//
// The answer, not the flush's [ErrNotHeld], decides the flush: a release that
// forgot to turn the holding would otherwise lose the seat's last writes
// without a line.
func (s *Syncer) Releasing(handle string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.holdings[handle]
	if held == nil || held.state != live {
		return false
	}
	held.state = releasing
	close(held.released)
	held.landed = make(chan struct{})
	if held.flying == 0 {
		close(held.landed)
	}
	return true
}

// FlushOwn is [Syncer.PublishOwn] for the release's last turn, from the marks
// the cycles left, carried only while the holding is releasing
// ([Syncer.Releasing]); otherwise it answers [ErrNotHeld] and reads nothing.
// It starts once every row the cycle had out is answered ([Syncer.awaitLanded]),
// and answers ctx's cause, carrying nothing, if ctx ends first.
func (s *Syncer) FlushOwn(ctx context.Context, handle string) (Carried, error) {
	return s.publish(ctx, handle, releasing, ownRange)
}

// FlushBacklog is [Syncer.PublishBacklog] for the release's last turn, after
// [Syncer.FlushOwn]: the same backlog, carried only while the seat's holding
// here is releasing.
func (s *Syncer) FlushBacklog(ctx context.Context, handle string) (Carried, error) {
	return s.publish(ctx, handle, releasing, backlogRange)
}

// publish carries one range of a seat's memory, the tables in the registry's
// order, under the seat's holding in state under, and says what the changelog
// acknowledged of it: the body of [Syncer.PublishOwn], [Syncer.PublishBacklog],
// [Syncer.FlushOwn] and [Syncer.FlushBacklog].
func (s *Syncer) publish(ctx context.Context, handle string, under holding,
	of markRange) (Carried, error) {

	var carried Carried
	if s == nil {
		return carried, nil
	}
	ref := s.seat(handle)
	if ref.AgentID == "" {
		return carried, nil
	}
	// The holding is read once, with its boundary: every row is carried under
	// it or not at all, so one boundary divides all the call's rows.
	held := s.holdingIn(handle, under)
	if held == nil {
		return carried, ErrNotHeld
	}
	if under == releasing {
		if err := s.awaitLanded(ctx, handle, held); err != nil {
			return carried, err
		}
	}
	for _, spec := range tables {
		if err := s.publishPages(ctx, handle, ref, spec, held, under, of, &carried); err != nil {
			carried.StoppedIn = spec.name
			return carried, err
		}
	}
	if carried.Rows > 0 {
		log.DebugContext(ctx, "memory_published", "seat", handle, "range", of,
			"under", under, "rows", carried.Rows)
	}
	return carried, nil
}

// publishPages carries a table's rows in one range a page at a time
// ([Syncer.publishPage]), while held is the seat's holding in state under: own
// above the larger of mark and boundary, backlog above the mark up to the
// boundary, where reaching it ends the range.
func (s *Syncer) publishPages(ctx context.Context, handle string, ref seatRef, spec table,
	held *seatHolding, under holding, of markRange, carried *Carried) error {

	boundary := held.boundary
	if of == backlogRange && s.mark(handle, spec.name, of) >= boundary {
		// The backlog is carried to the boundary already, or there is none.
		return nil
	}
	for {
		if s.beforePage != nil {
			s.beforePage(of, spec.name)
		}
		// The mark, read again each page rather than a cursor of the call's
		// own, so it also skips what another call of the range carried.
		after := s.mark(handle, spec.name, of)
		var page []exported
		var more bool
		var err error
		if of == ownRange {
			page, more, err = exportPage(ctx, s.db.SQL(), spec, ref, max(after, boundary))
		} else {
			page, more, err = exportBacklogPage(ctx, s.db.SQL(), spec, ref, after, boundary)
		}
		if err != nil {
			return err
		}
		acked, err := s.publishPage(ctx, handle, ref, spec, page, held, under, of)
		carried.Rows += acked
		if err != nil {
			return err
		}
		if !more {
			if of == backlogRange {
				// Read to the boundary, all acknowledged: every row at or
				// below it had committed when it was read, so the range
				// holds nothing more.
				s.setMark(handle, spec.name, of, boundary, held)
			}
			return nil
		}
	}
}

// publishPage carries one page of a table's rows in their order, up to
// [Syncer.inFlight] sent and not yet answered at once, and says how many were
// acknowledged before the first that was not. Answers are taken in the order
// the rows were sent, and the range's mark moves past each acknowledged one,
// never before: moved first, it would skip for the process's life a row whose
// publish failed. A row that fails or goes unanswered ends the page with the
// mark at the row before it, and every row after it is waited for but neither
// marked nor counted, so the next publish sends it again from there. Every
// row it sends is answered before it returns, which ends each row's goroutine.
func (s *Syncer) publishPage(ctx context.Context, handle string, ref seatRef, spec table,
	page []exported, held *seatHolding, under holding, of markRange) (int, error) {

	answers := make([]<-chan error, 0, min(len(page), s.inFlight))
	acked := 0
	// stopped is why no more rows are sent; failed, the first answer that was
	// no acknowledgement, after which none counts.
	var stopped, failed error
	for done := 0; done < len(answers) || (stopped == nil && len(answers) < len(page)); {
		if stopped == nil && len(answers) < len(page) && len(answers)-done < s.inFlight {
			answer, err := s.sendRow(ctx, handle, ref, spec, page[len(answers)].row, held, under)
			if err != nil {
				stopped = err
				continue
			}
			answers = append(answers, answer)
			continue
		}
		switch err := <-answers[done]; {
		case err == nil && failed == nil:
			s.setMark(handle, spec.name, of, page[done].mark, held)
			acked++
		case err != nil && failed == nil:
			failed = err
			stopped = cmp.Or(stopped, err)
		}
		// Marked first, so a flush waiting for this row reads its mark.
		s.answered(held, under)
		done++
	}
	return acked, cmp.Or(failed, stopped)
}

// sendRow sends one row and answers where its answer will come: nil once the
// changelog acknowledged it, or why not. Nothing is sent while held is not the
// seat's holding in state under ([ErrNotHeld]) or once ctx has ended; across a
// link the row first takes its bytes from the link's window ([Config.Window]),
// given back once it is answered.
func (s *Syncer) sendRow(ctx context.Context, handle string, ref seatRef, spec table, row Row,
	held *seatHolding, under holding) (<-chan error, error) {

	if !s.stillHolds(handle, held, under) {
		return nil, ErrNotHeld
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	body, err := encode(row)
	if err != nil {
		return nil, err
	}
	took := 0
	if s.window != nil {
		took = jsapi.RequestBytes(len(body))
		if err = s.takeWindow(ctx, held, under, took); err != nil {
			return nil, fmt.Errorf("memsync: publish a %s row for %s: wait for the link's window: %w",
				spec.name, handle, err)
		}
	}
	// Asked again once the window let it out, which can take as long as the
	// rows ahead of it take to cross.
	if !s.sending(handle, held, under) {
		if took > 0 {
			s.window.Give(took)
		}
		return nil, ErrNotHeld
	}
	answer := make(chan error, 1)
	go func() {
		sent := s.publishRow(ctx, handle, spec, spec.subject(ref.AgentID, row.Values), body)
		if took > 0 {
			s.window.Give(took)
		}
		answer <- sent
	}()
	return answer, nil
}

// takeWindow takes n bytes of the link's window for a row, inside ctx and, for
// a cycle's row, only until the release begins ([ErrNotHeld]): a cycle waiting
// there counts off none of its rows already answered, and the flush waits for
// those ([Syncer.awaitLanded]).
func (s *Syncer) takeWindow(ctx context.Context, held *seatHolding, under holding, n int) error {
	if under != live {
		return s.window.Take(ctx, n)
	}
	taking, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() {
		select {
		case <-held.released:
			stop(ErrNotHeld)
		case <-taking.Done():
		}
	}()
	return s.window.Take(taking, n)
}

// publishRow puts one row's body on its subject and waits for the changelog to
// acknowledge it within the write's own budget at this node's pace
// ([jsapi.Budget]: the request term and the body's crossing for each send the
// client makes), on a context ctx's deadline and cancellation do not reach. The
// call's bound decides only whether a row is sent ([Syncer.sendRow]): a row it
// cut while its bytes still crossed was sent again whole by the next publish,
// and cut again, every row after it waiting (crewlet/crewlet#1075).
func (s *Syncer) publishRow(ctx context.Context, handle string, spec table, subject string,
	body []byte) error {

	budget := jsapi.Budget(s.js, jsapi.Sending(len(body), s.pace))
	send, done := budget.Whole(context.WithoutCancel(ctx))
	defer done()
	if _, err := s.js.Publish(send, subject, body); err != nil {
		return fmt.Errorf("memsync: publish a %s row for %s: %w", spec.name, handle, err)
	}
	return nil
}

// Hydrate brings a seat's memory into this node's store, in seat acquisition
// before the mailbox attaches, and says how many rows its committed pulls
// wrote, a failed hydration's included. A failure refuses the seat: a peer may
// have the memory, and a seat run with amnesia contradicts its own history.
// Tables replay one at a time in the registry's order, each to the seat's
// barrier and then an end barrier, with no deadline but its progress; the
// barriers are its only writes (package doc, "How it is fixed"). A lost lease,
// a drain or a stop cuts it through ctx (docs/concepts/seat-ownership.md,
// "What waits for a long hydration").
//
// It forgets the seat as it begins ([Syncer.Forget]), and as it completes
// records the boundary and begins the live holding ([Syncer.recordBoundary]).
func (s *Syncer) Hydrate(ctx context.Context, handle string) (int, error) {
	if s == nil {
		return 0, nil
	}
	// Nothing here publishes the seat until this hydration completes, and no
	// mark of an earlier holding skips rows of this one's backlog.
	s.Forget(handle)
	ref := s.seat(handle)
	if ref.AgentID == "" {
		// No address on the changelog ([AgentIDFor]): nothing was published,
		// and the broker refuses a replay over an empty seat token.
		return 0, nil
	}
	run := &hydrationRun{handle: handle, start: time.Now()}
	run.slowAt = run.start.Add(objstore.Stall)

	// Contract 1 first, before a row is read: a recreated changelog is EMPTY,
	// and would hydrate every seat to nothing while reporting success.
	if err := s.checkIdentity(ctx); err != nil {
		return 0, err
	}
	// The barrier, after the identity and before any table: the sequence
	// every table's replay reads to.
	barrier, err := s.barrier(ctx, ref.AgentID, handle+"'s barrier", jsapi.Sending(0, s.pace))
	if err != nil {
		return 0, err
	}

	carried := 0
	for _, spec := range tables {
		wrote, err := s.replay(ctx, run, handle, ref, spec, barrier)
		carried += wrote
		if err != nil {
			return carried, err
		}
	}

	// Again after the last table: a recreation after the barrier loses it and
	// the replay waiting for it refuses the seat, but the barrier cannot see
	// one between the first reading and the barrier (which then holds the
	// barrier alone), or one between two tables once its sequences and another
	// hydration's barrier have run past this one's. Either would report success
	// with the rows read before it: the amnesia contract 1 refuses. A
	// recreation after this reading took nothing from the replays.
	if err := s.checkIdentity(ctx); err != nil {
		return carried, err
	}
	// The boundary, once the last step that can fail the hydration has
	// answered and before the steps that fail nothing ([Syncer.recordBoundary]).
	if err := s.recordBoundary(ctx, handle); err != nil {
		return carried, err
	}
	s.settleNotCarried(ctx, handle, ref.AgentID)
	if carried > 0 {
		s.info(ctx, "memory_hydrated", "seat", handle, "rows", carried, "took", time.Since(run.start),
			"pulls", run.pulls, "placements", run.placements)
	}
	return carried, nil
}

// settleNotCarried says in one memory_rows_not_carried line what a hydration
// did not carry: the retired tables the changelog still held the seat's rows
// of, which it purges for every node (purged=false where one failed). A failed count or purge is said
// (memory_retired_rows_not_purged) and tried again by the next hydration.
//
// A retired table is counted, never replayed: its rows are ones nobody bounded,
// and the reply that creates a consumer counts them without delivering one
// ([Syncer.held]). Not to the barrier: a copy behind costs nothing, since only
// a build that still carried the table publishes its rows, and the next
// hydration purges what this one missed. A table only a newer build carries is
// not read at all, and its rows stay on the changelog for that build.
func (s *Syncer) settleNotCarried(ctx context.Context, handle, agentID string) {
	// ONE COUNT OVER EVERY RETIRED TABLE FIRST: a seat holds none once purged,
	// and a count per table would hold a hydration whose counts go unanswered
	// a create budget per table rather than one.
	filters := make([]string, len(retiredTables))
	for i, name := range retiredTables {
		filters[i] = tableFilter(agentID, name)
	}
	if n, err := s.held(ctx, filters...); err != nil || n == 0 {
		if err != nil {
			log.WarnContext(ctx, "memory_retired_rows_not_purged", "seat", handle,
				"table", strings.Join(retiredTables, ","), "error", err.Error(),
				"detail", "the next hydration of the seat tries again")
		}
		return
	}
	said := notCarried{purged: true}
	for _, name := range retiredTables {
		filter := tableFilter(agentID, name)
		n, err := s.held(ctx, filter)
		if err == nil && n == 0 {
			continue
		}
		if err == nil {
			said.retired = append(said.retired, name)
			err = s.purge(ctx, filter)
		}
		if err != nil {
			said.purged = false
			log.WarnContext(ctx, "memory_retired_rows_not_purged", "seat", handle, "table", name,
				"error", err.Error(), "detail", "the next hydration of the seat tries again")
		}
	}
	if len(said.retired) == 0 {
		return
	}
	log.InfoContext(ctx, "memory_rows_not_carried", "seat", handle,
		"retired", strings.Join(said.retired, ","), "purged", said.purged)
	if s.leftOut != nil {
		s.leftOut(said)
	}
}

// notCarried is what one hydration did not carry, as its memory_rows_not_carried
// line says it: the retired tables the changelog held the seat's rows of, and
// whether every count and purge of them went through.
type notCarried struct {
	retired []string
	purged  bool
}

// held is how many rows the changelog holds on filters' subjects, as counted by
// the reply that creates a consumer over them, with no row delivered. Made as a
// replay's consumer is ([Syncer.createConsumer]), deleted as the count ends.
func (s *Syncer) held(ctx context.Context, filters ...string) (int, error) {
	name := nuid.Next()
	said := strings.Join(filters, ", ")
	consumer, err := s.createConsumer(ctx, jetstream.ConsumerConfig{
		Name:              name,
		Description:       countDescription + said,
		FilterSubjects:    filters,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		InactiveThreshold: s.reapAfter(),
	})
	if err != nil {
		return 0, fmt.Errorf("memsync: open a count of %s: %w", said, err)
	}
	defer s.deleteConsumer(ctx, name)
	return int(consumer.CachedInfo().NumPending), nil
}

// countDescription begins every count consumer's description: what tells a
// count from a replay in a listing of the changelog's consumers.
const countDescription = "memsync: a count of "

// purge removes every row on filter's subjects from the changelog, for every
// node. Asked as a consumer's create is ([Syncer.createConsumer]), a metadata
// write's term and the request's crossing per ask under [Syncer.createBudget]:
// a loaded member's purge outlasts the client's five seconds (#2482), and a
// purge of a subject asked twice removes what it removed once.
func (s *Syncer) purge(ctx context.Context, filter string) error {
	ctx, cancel := s.waits(0).Ceiling(ctx, s.createBudget())
	defer cancel()
	err := jsprovision.Ask(ctx, s.timing.AskTerm+jsapi.Sending(apiBytes, s.pace),
		func(ctx context.Context) error {
			stream, err := s.js.Stream(ctx, topics.MemoryStream)
			if err != nil {
				return err
			}
			return stream.Purge(ctx, jetstream.WithPurgeSubject(filter))
		}, nil)
	if err != nil {
		return fmt.Errorf("memsync: purge %s: %w", filter, err)
	}
	return nil
}

// markOf names the mark of a seat's table over one range.
func markOf(handle, table string, of markRange) markKey {
	return markKey{handle: handle, table: table, of: of}
}

// mark reads a watermark.
func (s *Syncer) mark(handle, table string, of markRange) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.marks[markOf(handle, table, of)]
}

// setMark advances a watermark, never backwards, and only while held is still
// the seat's holding, in either state: a row a cycle had acknowledged as the
// release began is carried, so the flush may skip it.
func (s *Syncer) setMark(handle, table string, of markRange, high int64, held *seatHolding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holdings[handle] != held {
		return
	}
	key := markOf(handle, table, of)
	if high > s.marks[key] {
		s.marks[key] = high
	}
}

// holdingIn is the seat's holding here when it is in state under, and nil
// otherwise: none, or one in the other state.
func (s *Syncer) holdingIn(handle string, under holding) *seatHolding {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held := s.holdings[handle]; held != nil && held.state == under {
		return held
	}
	return nil
}

// stillHolds says held is still the seat's holding here, in state under: asked
// before each row a publish sends.
func (s *Syncer) stillHolds(handle string, held *seatHolding, under holding) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.holdings[handle] == held && held.state == under
}

// sending is [Syncer.stillHolds] as a row is sent, and counts the row a live
// holding's call sends as one the flush waits for ([Syncer.awaitLanded]). Under
// one lock with the release's turn ([Syncer.Releasing]), so a cycle's row is
// either counted before the release begins or never sent.
func (s *Syncer) sending(handle string, held *seatHolding, under holding) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holdings[handle] != held || held.state != under {
		return false
	}
	if under == live {
		held.flying++
	}
	return true
}

// answered counts off a row [Syncer.sending] counted, once its answer is taken
// and its mark moved, and lets the flush start once the release has begun and
// no row of the cycle's is out.
func (s *Syncer) answered(held *seatHolding, under holding) {
	if under != live {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if held.flying--; held.flying == 0 && held.landed != nil {
		close(held.landed)
	}
}

// awaitLanded waits, inside ctx, until every row the cycle sent under the
// seat's holding before its release began is answered and marked, and answers
// ctx's cause if ctx ends first. So no copy a cycle read before the release
// lands after the flush's copy of the same row, and the flush starts past what
// they carried. A row whose answer never came inside its own bound can still
// land later: the broker may take it after the client stopped waiting.
func (s *Syncer) awaitLanded(ctx context.Context, handle string, held *seatHolding) error {
	s.mu.Lock()
	landed := held.landed
	s.mu.Unlock()
	select {
	case <-landed:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("memsync: wait for the rows of %s the memory sync cycle had sent as its "+
			"release began: %w", handle, context.Cause(ctx))
	}
}

// recordBoundary reads where this node's change sequence stands (node
// migration 0041) and, under one lock, begins the seat's live holding with it
// as the boundary, so the cycle carries the seat from then and never before.
// Read once the replays have committed and the identity's re-reading (which
// writes no memory row) has answered: the store is single-writer, so every row
// the seat has here is stamped at or below it and every later write above. Read
// as the hydration began, it would count every row the hydration inserted as
// the seat's own, sent ahead of what it writes. A failed read refuses the seat.
// It is no stream sequence and is never compared with a barrier's. On the
// hydration's own context, bounded by [boundaryReadTimeout], and read before the
// retired tables' count and purge, which fail nothing and so spend none of its
// time.
func (s *Syncer) recordBoundary(ctx context.Context, handle string) error {
	if s.beforeBoundary != nil {
		s.beforeBoundary()
	}
	readCtx, stop := context.WithTimeout(ctx, boundaryReadTimeout)
	defer stop()
	var last int64
	if err := s.db.SQL().QueryRowContext(readCtx,
		"SELECT last FROM memory_change_sequence WHERE singleton = 1").Scan(&last); err != nil {
		return fmt.Errorf("memsync: read where %s's own writes begin on this node: %w", handle, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdings[handle] = newHolding(last)
	return nil
}

// Forget ends a seat's holding here and drops its marks of both ranges and its
// boundary. Called by the release once its flush has returned, and by a
// hydration as it begins, so a holding a release never forgot leaves nothing.
// The next holding's new boundary and zeroed marks make its backlog everything
// this node holds for the seat, carried back after what it writes (package doc,
// "How it is fixed"); old marks would not skip what another node wrote
// meanwhile anyway, since a hydration stamps every row it inserts above them. A
// publish in flight sends no more rows, and those it has out move no mark.
func (s *Syncer) Forget(handle string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.marks {
		if key.handle == handle {
			delete(s.marks, key)
		}
	}
	delete(s.holdings, handle)
}

// The two contracts this package declares.
//
// ReplayCompacted: the changelog keeps one message per subject, so a replay
// from the start is the current picture, not a history. The ephemeral
// consumer, the idempotent upsert and the deletes that do not travel all
// follow from it.
//
// Stream identity ([statelog.IdentityOf]): a compacted stream has no
// checkpoint or generation to answer a recreation with, so the only honest
// answer is to refuse the seat rather than admit it with an empty memory.

// ReplayProtocol is the contract this package's stream is read under, declared
// so a change to the changelog's retention has something to contradict.
func (s *Syncer) ReplayProtocol() statelog.ReplayProtocol { return statelog.ReplayCompacted }

// checkIdentity refuses a hydration from a changelog that is not the one this
// node last saw. Nothing can be repaired: a recreated changelog is empty and
// the rows went with the old stream, so the choice is between admitting the
// seat with no memory, which nothing anywhere would say, and refusing it. An
// unreadable identity refuses too, since unknown is not same; it costs a
// delayed seat on a broker having a bad minute, which the caller retries.
func (s *Syncer) checkIdentity(ctx context.Context) error {
	// Asked as a metadata read is ([jsprovision.ReadWith]): only the leader
	// answers, and a member still believing in a lost leader drops the request
	// silently, where asking again reaches the new one. Every two seconds, for
	// the longest silence the server keeps ([jsprovision.LookupBudget]), each
	// given its reply's crossing at the link's floor. Each request gets its own
	// handle: they can be out together, and the client caches each reply on its
	// handle with no lock.
	timing := s.waits(jsapi.Crossing(apiBytes, s.pace))
	info, err := jsprovision.ReadWith(ctx, timing,
		func(ctx context.Context) (*jetstream.StreamInfo, error) {
			stream, err := s.js.Stream(ctx, topics.MemoryStream)
			if err != nil {
				return nil, err
			}
			return stream.CachedInfo(), nil
		}, nil)
	if err != nil && jsprovision.Unanswered(ctx, err) {
		return fmt.Errorf("memsync: read the memory changelog's identity: nobody answered it in %s: %w — "+
			"a seat is not admitted from a stream this node cannot identify, "+
			"because a recreated one is EMPTY and would hydrate every seat to "+
			"nothing while reporting success", s.heldFor(timing, timing.Lookup), err)
	}
	if err != nil {
		return fmt.Errorf("memsync: read the memory changelog's identity: %w — "+
			"a seat is not admitted from a stream this node cannot identify, "+
			"because a recreated one is EMPTY and would hydrate every seat to "+
			"nothing while reporting success", err)
	}
	// The instant stamped at the stream's creation, which a restored changelog
	// keeps and the broker's own instant does not ([statelog.CreatedAtKey]).
	created, err := statelog.StreamCreatedAt(info)
	if err != nil {
		return fmt.Errorf("memsync: read the memory changelog's identity: %w", err)
	}

	recorded, known, err := statelog.RecordedIdentity(ctx, s.db, topics.MemoryStream)
	if err != nil {
		return err
	}
	switch state := statelog.IdentityOf(recorded, created, known); state {
	case statelog.StreamSame:
		return nil
	case statelog.StreamFirstSight:
		// A fresh node or company: recorded, since refusing would make every
		// first boot an outage.
		if err := statelog.RecordIdentity(ctx, s.db, topics.MemoryStream,
			created, time.Now().UTC()); err != nil {
			return err
		}
		return nil
	case statelog.StreamUnknown:
		return fmt.Errorf("memsync: the memory changelog reports no creation "+
			"instant, so this node cannot tell it from a recreated one: %w",
			statelog.ErrStreamRecreated)
	default:
		log.ErrorContext(ctx, "memory_changelog_recreated",
			"stream", topics.MemoryStream,
			"recorded_created_at", recorded, "stream_created_at", created,
			"detail", "this node refuses to hydrate a seat's memory from a "+
				"changelog it has not seen before: a recreated stream is EMPTY, "+
				"so hydrating would report success and give every seat on this "+
				"node a blank diary. Nothing here can recover what was on the "+
				"old stream; an operator who intends the new one clears this "+
				"node's stream_identity row")
		return fmt.Errorf("memsync: the memory changelog was created at %s and "+
			"this node last saw one created at %s: %w",
			created.Format(time.RFC3339), recorded.Format(time.RFC3339),
			statelog.ErrStreamRecreated)
	}
}

// barrier publishes the seat's barrier, a message of no bytes on its barrier
// subject ([barrierSubject]), which is no table's and takes no row's room
// (topics.MemoryBarrierToken), and returns the sequence the changelog
// acknowledged it at: the leader numbers in acknowledgement order, so every row
// acknowledged before lies below. A hydration publishes one before its first
// table, and each replay one more, its END BARRIER ([Syncer.replay]); what
// names which for a refusal ("eng's barrier"). Publishing twice is safe: the
// subject keeps one message, so a repeated request, or a racing hydration of
// the seat, leaves a later barrier, and a replay ends at any at or past its own.
// arrival, the publish's crossing ([jsapi.Sending]) plus an end barrier's pull
// ([Syncer.endBarrierArrival]), keeps a merely queued one from being re-asked.
func (s *Syncer) barrier(ctx context.Context, agentID, what string, arrival time.Duration) (uint64, error) {
	subject := barrierSubject(agentID)
	// Asked as a metadata read is ([jsprovision.ReadWith]): presumed lost after
	// the read term and arrival, asked again a pause later with every request
	// kept outstanding and the first acknowledgement taken, for the longest
	// silence the server keeps ([jsprovision.LookupBudget]) and arrival. Only
	// the leader takes a publish, and one that no longer leads drops it without
	// a reply (nats-server jetstream_cluster.go, processClusteredInboundMsg;
	// jetstream_batching.go, commitSingleMsg). The client retries only on `no
	// responders`, so [jetstream.ErrNoStreamResponse] is read as that silence.
	timing := s.waits(arrival)
	ack, err := jsprovision.ReadWith(ctx, timing,
		func(ctx context.Context) (*jetstream.PubAck, error) {
			ack, err := s.js.Publish(ctx, subject, nil)
			if errors.Is(err, jetstream.ErrNoStreamResponse) {
				return nil, fmt.Errorf("%w: %w", nats.ErrNoResponders, err)
			}
			return ack, err
		}, nil)
	switch {
	case err == nil:
		return ack.Sequence, nil
	case !unacknowledged(err):
		return 0, fmt.Errorf("memsync: publish %s to %s: %w", what, subject, err)
	}
	// Unanswered for the whole bound. A broker refusing this connection
	// publish permission sends no acknowledgement, only a permissions error on
	// the connection ([Syncer.refusedPublish]); a refusal it does answer, such
	// as a storage limit, was wrapped whole above.
	if refused := s.refusedPublish(subject); refused != nil {
		return 0, fmt.Errorf("memsync: publish %s to %s: the broker refused it (%w): a "+
			"hydration writes the seat's barrier before it reads a row, so this node's "+
			"connection needs publish permission on %s>, as the seat's memory does: %w",
			what, subject, refused, topics.MemoryPrefix, err)
	}
	return 0, fmt.Errorf("memsync: publish %s to %s: no member of the changelog acknowledged it "+
		"in the %s it is asked for: the changelog had no leader that long, or the broker refused "+
		"the publish without an answer, as it refuses a connection without publish permission "+
		"on %s> (jetstream_client_error says so): %w",
		what, subject, s.heldFor(timing, timing.Lookup), topics.MemoryPrefix, err)
}

// unacknowledged reports a publish nobody answered: the hedge's silence, or the
// ceiling's or the caller's deadline.
func unacknowledged(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout) ||
		errors.Is(err, nats.ErrNoResponders)
}

// refusedPublish is the broker's refusal of this node's connection publishing
// to subject, where the connection's last error from the broker is that
// refusal: a permissions violation, which the broker sends the connection
// rather than answering the publish (nats.go's processTransientError keeps it
// as the connection's last error), naming the subject it refused.
func (s *Syncer) refusedPublish(subject string) error {
	conn := s.js.Conn()
	if conn == nil {
		return nil
	}
	last := conn.LastError()
	if !errors.Is(last, nats.ErrPermissionViolation) ||
		!strings.Contains(strings.ToLower(last.Error()), strings.ToLower(`publish to "`+subject+`"`)) {
		return nil
	}
	return last
}
