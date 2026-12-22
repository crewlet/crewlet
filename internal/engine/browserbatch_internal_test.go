package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// A PERSON'S INPUT CROSSES TO THE SEAT'S HOLDER AND SURVIVES A SEAT MOVE.
// Node A asks as the route serving the person does; node B launched the job
// and holds the seat; its box is played below over the job's routes. A batch
// is applied; what became of one the box leaves unanswered is unknown, and its
// retry is answered from the job's record, handed to the box once. A second
// take's seq 1 is its own, though the job keeps the first's records. The seat
// then moves to node C mid-hold, a batch the box applied caught on the way:
// the lease is left to C, whose hub restates the epoch, the retry is answered
// from the box's record, and the next batch is applied.
//
// Mutations, each red: end the lease when the seat moves on with its box;
// key the job's records by seq alone.
func TestAPersonsInputCrossesToTheSeatsHolderAndSurvivesASeatMove(t *testing.T) {
	t.Parallel()
	var leases *coordmemory.Backend
	job := launchScreened(t, true, ensureReady(browser.ExpectedChromiumVersion, "expected"),
		func(e *Engine) { leases = armScreenedNode(t, e) })
	b := job.engine
	row := holdScreenedSeat(t, job, leases)
	seat, launch := uuid.MustParse(row.AgentID), uuid.MustParse(job.launch)
	a := askingNode(t, job, leases)
	jane := coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
		Take: uuid.New()}
	first := takenBy(t, leases, launch, seat, jane)
	onB, _ := b.bridge.ScreenOf(seat, row.TurnID, job.launch)
	if onB == nil {
		t.Fatal("node B's bridge holds no browser of the job")
	}
	heldAt(t, onB, first)
	box := boxFor(t, job)
	box.poll()
	box.checkIn()
	box.holding(first)

	asked := askedAside(t, a, row, jane, first, clicks(1, 1))
	box.play(box.handedAt(first, 1), true)
	if h := heardOf(t, asked); h.Result != control.InputApplied || h.Played.Applied != 1 ||
		h.Holder != b.incarnation {
		t.Fatalf("the first batch was heard %+v, want it applied by %s", h, b.incarnation)
	}
	if h := inputAsked(t, a, row, jane, first, clicks(2, 2)); !outcomeUnknown(h, b) {
		t.Fatalf("a batch the box left unanswered was heard %+v, want its outcome unknown", h)
	}
	box.play(box.handedAt(first, 2), true)
	if h := inputAsked(t, a, row, jane, first, clicks(2, 2)); h.Result != control.InputApplied ||
		h.Played.Applied != 2 {
		t.Errorf("the pending batch's retry was heard %+v, want the box's outcome, both applied", h)
	}
	if answer, err := onB.Answer(box.query()); err != nil || len(answer.Commands) != 0 {
		t.Errorf("past the retry the hub hands the box %+v (%v), want nothing again", answer.Commands, err)
	}

	// A SECOND TAKE, while the job keeps the first's records: the box reports
	// none, so the first's trace waits for it.
	if _, _, err := leases.EndBrowserControl(t.Context(), launch, jane, first, coord.ControlReleased); err != nil {
		t.Fatal(err)
	}
	again := jane
	again.Take = uuid.New()
	second := takenBy(t, leases, launch, seat, again)
	heldAt(t, onB, second)
	box.holding(second)
	asked = askedAside(t, a, row, again, second, clicks(1, 3))
	box.play(box.handedAt(second, 1), true)
	if h := heardOf(t, asked); h.Result != control.InputApplied || h.Played.Applied != 3 {
		t.Fatalf("the second take's first batch was heard %+v, want its own three applied", h)
	}

	typing := browser.Batch{Seq: 2, Boot: actingBoot, Events: []browser.Event{{Kind: browser.EventText,
		Text: "Grüße, Jane", Source: browser.SourceTyped}}}
	asked = askedAside(t, a, row, again, second, typing)
	caught := box.play(box.handedAt(second, 2), false)
	if h := heardOf(t, asked); !outcomeUnknown(h, b) {
		t.Fatalf("a batch whose outcome the box never posted was heard %+v, want its outcome unknown", h)
	}
	c := seatMoved(t, job, row, leases)
	onC, _ := c.bridge.ScreenOf(seat, row.TurnID, job.launch)
	if onC == nil {
		t.Fatal("node C's bridge holds no browser of the job")
	}
	heldAt(t, onC, second)
	if told := box.poll(); told.Hold == nil || told.Hold.Epoch != second {
		t.Fatalf("node C's hub states the hold %+v to the box, want the second take's", told.Hold)
	}
	box.checkIn()
	box.holding(second)
	asked = askedAside(t, a, row, again, second, typing)
	if o := box.play(box.handedAt(second, 2), true); o != caught {
		t.Errorf("the caught batch was answered %+v, want the box's record %+v", o, caught)
	}
	if h := heardOf(t, asked); h.Result != control.InputApplied || h.Holder != c.incarnation ||
		h.Played.Applied != 1 {
		t.Errorf("the caught batch's retry was heard %+v, want the box's record through %s", h, c.incarnation)
	}
	asked = askedAside(t, a, row, again, second, clicks(3, 1))
	box.play(box.handedAt(second, 3), true)
	if h := heardOf(t, asked); h.Result != control.InputApplied || h.Holder != c.incarnation {
		t.Errorf("the batch after the move was heard %+v, want it applied by %s", h, c.incarnation)
	}
	record, found, err := leases.BrowserControl(t.Context(), launch)
	if live, ok := record.Held(); err != nil || !found || !ok || live.Epoch != second {
		t.Errorf("past the move the store holds %+v (%v), want the second take live", record, err)
	}
	for key, n := range box.played {
		if n != 1 {
			t.Errorf("the box applied the batch at %+v %d times, want once", key, n)
		}
	}
	if len(box.played) != 5 {
		t.Errorf("the box applied %d batches, want 5", len(box.played))
	}
}

// NOTHING A PERSON TYPES REACHES A LOG OR AN EVENT. Batches marked in typed,
// pasted and composed text, a key, a prompt's answer, an option's value and
// a copy's outcome cross from node A to node B's hub, the box's polls and its
// outcomes, one outcome refused; then the hold ends and is traced. With every
// line logged at debug, none, no event published and no refusal holds a
// marker, while the box was handed each and the person their copy. Past the
// route; browserapi's TestNothingAPersonTypesReachesTheRoutesLog holds it.
//
// Not parallel: it captures the process's logger. Mutations, each red: log
// the commands a poll is answered in the hub; log a played batch's events on
// the holder; log the box's outcome in the job.
func TestNothingAPersonTypesReachesALogOrAnEvent(t *testing.T) {
	logs := &engineLogs{}
	logging.Configure(slog.LevelDebug, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	var leases *coordmemory.Backend
	job := launchScreened(t, true, ensureReady(browser.ExpectedChromiumVersion, "expected"),
		func(e *Engine) { leases = armScreenedNode(t, e) })
	b := job.engine
	row := holdScreenedSeat(t, job, leases)
	seat, launch := uuid.MustParse(row.AgentID), uuid.MustParse(job.launch)
	a := askingNode(t, job, leases)
	var mu sync.Mutex
	var published []string
	traced := make(chan struct{}, 1)
	listen := func(ctx context.Context, topic string, ev *events.Event) {
		raw, _ := json.Marshal(ev)
		mu.Lock()
		published = append(published, string(raw))
		mu.Unlock()
		if ev.Type == (types.AgentTurnBrowserHeld{}).EventType() {
			select {
			case traced <- struct{}{}:
			default:
			}
		}
	}
	for _, q := range []queue.EventQueue{b.backends.Queue, a.backends.Queue} {
		q.(*memory.Queue).AddPublishListener(listen)
	}

	mark := func(what string) string { return "MARK3R-" + what + "-" + uuid.NewString()[:8] }
	marks := []string{mark("typed"), mark("pasted"), mark("composed"), mark("answer"), mark("value"),
		mark("copied"), string(browser.CodeKeyQ)}
	jane := coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
		Take: uuid.New()}
	epoch := takenBy(t, leases, launch, seat, jane)
	onB, _ := b.bridge.ScreenOf(seat, row.TurnID, job.launch)
	if onB == nil {
		t.Fatal("node B's bridge holds no browser of the job")
	}
	heldAt(t, onB, epoch)
	box := boxFor(t, job)
	box.copied = marks[5]
	box.poll()
	box.checkIn()
	box.holding(epoch)
	text := func(words string, source browser.TextSource) browser.Event {
		return browser.Event{Kind: browser.EventText, Text: words, Source: source}
	}
	// Three batches, within the job's burst, so none waits on its bucket.
	batches := [][]browser.Event{
		{text(marks[0], browser.SourceTyped), text(marks[1], browser.SourcePaste),
			text(marks[2], browser.SourceIME), {Kind: browser.EventKey, Action: string(browser.KeyPress),
				Code: browser.CodeKeyQ, Modifiers: []browser.Modifier{browser.ModifierControl}}},
		{{Kind: browser.EventDialog, Dialog: "d1", Action: string(browser.DialogAccept), Text: marks[3]},
			{Kind: browser.EventSelect, Select: "s1", Value: marks[4]}},
		{{Kind: browser.EventCopy}},
	}
	var answers []string
	for i, sent := range batches {
		batch := browser.Batch{Seq: int64(i + 1), Boot: actingBoot, Events: sent}
		asked := askedAside(t, a, row, jane, epoch, batch)
		handed := box.handedAt(epoch, batch.Seq)
		if !reflect.DeepEqual(handed.Events, sent) {
			t.Errorf("the box was handed %+v, want the person's events as they sent them", handed.Events)
		}
		if i == len(batches)-1 {
			past := browser.Outcome{V: browser.WireVersion, T: browser.OutcomeBatch, Epoch: epoch, Seq: batch.Seq,
				Result: browser.BatchApplied, Applied: 1,
				Copied: strings.Repeat(marks[5], browser.MaxTextChars/len(marks[5])+1)}
			status, refusal := box.send("outcome", past)
			if status != http.StatusBadRequest {
				t.Errorf("a copy past its bound was answered %d %s, want 400", status, refusal)
			}
			answers = append(answers, refusal)
		}
		box.play(handed, true)
		h := heardOf(t, asked)
		if h.Result != control.InputApplied {
			t.Errorf("batch %d was heard %+v, want it applied", batch.Seq, h)
		}
		answers = append(answers, h.Why)
		if i == len(batches)-1 && h.Played.Copied != marks[5] {
			t.Errorf("the copy was heard %q, want what the box read", h.Played.Copied)
		}
	}

	if _, _, err := leases.EndBrowserControl(t.Context(), launch, jane, epoch, coord.ControlReleased); err != nil {
		t.Fatal(err)
	}
	box.endedAt(epoch)
	box.post("outcome", browser.HoldReport{V: browser.WireVersion, T: browser.OutcomeHoldReport, Epoch: epoch,
		ID: "00000000000000e2", Origins: []string{}, TabsOpened: []browser.ReportedTab{},
		TabsClosed: []browser.ReportedTab{}, Hubs: 1})
	within, cancel := context.WithTimeout(t.Context(), viewedWithin)
	defer cancel()
	select {
	case <-traced:
	case <-within.Done():
		t.Fatalf("the hold was not traced within %s of its report", viewedWithin)
	}
	logs.mu.Lock()
	written := logs.buf.String()
	logs.mu.Unlock()
	if !strings.Contains(written, `"msg":"executor_browser_input_played"`) {
		t.Fatal("no line said a batch was played, so the capture saw nothing at debug")
	}
	mu.Lock()
	said := slices.Concat([]string{written}, published, answers)
	mu.Unlock()
	for _, m := range marks {
		for _, s := range said {
			if strings.Contains(s, m) {
				t.Errorf("the person's %q was written: %s", m, s)
			}
		}
	}
}

// actingBoot is the boot of the box the cases above play, which the batches
// they send name.
const actingBoot = "00000000000000b3"

// batchKey names a batch of a person's input by its epoch and seq.
type batchKey struct{ epoch, seq int64 }

// actingBox is a seat's box as a person's input reaches it, played in Go
// over the job's browser routes: its relay checking in as playing a hold and
// batches, stating its hold, and polling at its hub, level and cursor; its
// helper applying each batch handed it once and keeping the outcome by epoch
// and seq, as the helper keeps its answers, so a batch handed again is
// answered from that record. copied is what a copy reads.
type actingBox struct {
	t        *testing.T
	client   *http.Client
	endpoint string
	launch   string
	hub      string
	level    int
	cursor   int64
	rev      int64
	copied   string
	handed   map[batchKey]browser.Command
	ended    map[int64]bool
	kept     map[batchKey]browser.Outcome
	played   map[batchKey]int
}

// boxFor is the box of job, polled by nobody yet.
func boxFor(t *testing.T, job screenedLaunch) *actingBox {
	return &actingBox{t: t, client: job.client, endpoint: job.endpoint, launch: job.launch,
		handed: map[batchKey]browser.Command{}, ended: map[int64]bool{}, kept: map[batchKey]browser.Outcome{},
		played: map[batchKey]int{}}
}

// send posts v to the job's browser route verb, answering the status and the
// body.
func (b *actingBox) send(verb string, v any) (int, string) {
	b.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		b.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(b.t.Context(), http.MethodPost,
		mcpbridge.BrowserURL(b.endpoint)+"/"+verb, bytes.NewReader(raw))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatalf("post the box's %s: %v", verb, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

// post posts v to verb, failing the case unless the hub takes it.
func (b *actingBox) post(verb string, v any) {
	b.t.Helper()
	if status, body := b.send(verb, v); status != http.StatusNoContent {
		b.t.Fatalf("the box's %s was answered %d %s", verb, status, body)
	}
}

// checkIn posts the box's check-in: its helper answering, playing a hold and
// batches.
func (b *actingBox) checkIn() {
	b.t.Helper()
	b.post("checkin", browser.Checkin{V: browser.WireVersion, Job: b.launch, Connected: true, SinceMS: 1,
		Supervisor: browser.SupervisorAnswering, Plays: browser.Plays()})
}

// holding posts the box's state, holding the job's browser at epoch.
func (b *actingBox) holding(epoch int64) {
	b.t.Helper()
	b.rev++
	b.post("state", browser.State{V: browser.WireVersion, Boot: actingBoot, Rev: b.rev,
		Running: browser.RunStateRunning, Tabs: []browser.Tab{{ID: "t1", Title: "a page",
			URL: "https://example.com/", Front: true}},
		Hold: &browser.StateHold{Job: b.launch, Epoch: epoch, Phase: browser.HoldHeld}})
}

// query is the box's next poll: at its hub, level and cursor.
func (b *actingBox) query() browser.PollQuery {
	return browser.PollQuery{Hub: b.hub, Level: b.level, After: b.cursor, NamesAfter: true}
}

// poll is the box's next poll's answer, held until it moves where nothing
// waits past the cursor at the hub it names; each batch and end it hands is
// kept until the case takes it.
func (b *actingBox) poll() browser.PollAnswer {
	b.t.Helper()
	answer := pollScreen(b.t, b.client, b.endpoint, b.query())
	b.hub, b.level, b.cursor = answer.Hub, answer.Level, answer.Cursor
	for _, c := range answer.Commands {
		switch c.Kind {
		case browser.CommandBatch:
			b.handed[batchKey{c.Epoch, c.Batch}] = c
		case browser.CommandEnded:
			b.ended[c.Epoch] = true
		}
	}
	return answer
}

// handedAt is the batch at epoch and seq a poll handed the box, polling for
// it within viewedWithin; a batch handed again is taken again.
func (b *actingBox) handedAt(epoch, seq int64) browser.Command {
	b.t.Helper()
	within, cancel := context.WithTimeout(b.t.Context(), viewedWithin)
	defer cancel()
	for {
		if c, ok := b.handed[batchKey{epoch, seq}]; ok {
			delete(b.handed, batchKey{epoch, seq})
			return c
		}
		if within.Err() != nil {
			b.t.Fatalf("no poll handed the box the batch at epoch %d, seq %d within %s", epoch, seq, viewedWithin)
		}
		b.poll()
	}
}

// endedAt polls until a poll hands the box the end of the hold at epoch,
// within viewedWithin.
func (b *actingBox) endedAt(epoch int64) {
	b.t.Helper()
	within, cancel := context.WithTimeout(b.t.Context(), viewedWithin)
	defer cancel()
	for !b.ended[epoch] {
		if within.Err() != nil {
			b.t.Fatalf("no poll handed the box the end of the hold at epoch %d within %s", epoch, viewedWithin)
		}
		b.poll()
	}
}

// play is the box's helper answering c: from its record where it answered
// c's epoch and seq before, else applying each of its events and keeping the
// outcome, what a copy read among it; posted to the job's hub where post.
func (b *actingBox) play(c browser.Command, post bool) browser.Outcome {
	b.t.Helper()
	key := batchKey{c.Epoch, c.Batch}
	o, ok := b.kept[key]
	if !ok {
		b.played[key]++
		o = browser.Outcome{V: browser.WireVersion, T: browser.OutcomeBatch, Epoch: c.Epoch, Seq: c.Batch,
			Result: browser.BatchApplied, Applied: len(c.Events)}
		if slices.ContainsFunc(c.Events, func(e browser.Event) bool { return e.Kind == browser.EventCopy }) {
			o.Copied = b.copied
		}
		b.kept[key] = o
	}
	if post {
		b.post("outcome", o)
	}
	return o
}

// clicks is the batch seq of n left clicks on the box's first frame.
func clicks(seq int64, n int) browser.Batch {
	x, y := 400.0, 300.0
	events := make([]browser.Event, n)
	for i := range events {
		events[i] = browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseClick), X: &x, Y: &y,
			Button: browser.ButtonLeft, Clicks: 1, Frame: &browser.FrameRef{Boot: actingBoot, Seq: 1}}
	}
	return browser.Batch{Seq: seq, Boot: actingBoot, Events: events}
}

// askingNode is node-a, armed as New arms a node on job's broker and leases
// and holding no seat: the node serving a person, which asks the seat's
// holder.
func askingNode(t *testing.T, job screenedLaunch, leases *coordmemory.Backend) *Engine {
	t.Helper()
	broker := job.engine.backends.Queue.(*memory.Queue).Broker().Client()
	if err := broker.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Stop(context.WithoutCancel(t.Context())) })
	a := &Engine{id: "node-a", incarnation: "node-a:" + uuid.NewString(),
		backends: &Backends{Queue: broker, Coord: leases}, screenWires: testScreenWires(), inputWires: testInputWires()}
	if err := a.armBrowserScreens(t.Context()); err != nil {
		t.Fatal(err)
	}
	return a
}

// takenBy is owner's take of the browser of launch, on seat, as the route
// serving the person writes it: its epoch.
func takenBy(t *testing.T, leases *coordmemory.Backend, launch, seat uuid.UUID,
	owner coord.BrowserControlOwner) int64 {

	t.Helper()
	taken, _, err := leases.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: launch,
		Turn: uuid.New(), Seat: seat, Owner: owner, Holder: coord.BrowserControlHolder{Seat: "jane"}},
		coord.BrowserControlTTL)
	if err != nil || taken.Current == nil {
		t.Fatalf("take the job's browser: %v", err)
	}
	return taken.Current.Epoch
}

// inputAsked is what node a heard asking the holder of row's seat to play
// batch under owner's tenure at epoch, as the route serving the person asks.
func inputAsked(t *testing.T, a *Engine, row sandbox.PendingRun, owner coord.BrowserControlOwner, epoch int64,
	batch browser.Batch) control.InputHeard {

	t.Helper()
	heard, err := a.BrowserInputs().Ask(t.Context(), inputOf(row, owner, epoch, batch))
	if err != nil {
		t.Fatalf("ask the seat's holder: %v", err)
	}
	return heard
}

// inputOf is batch as node a asks the holder of row's seat to play it.
func inputOf(row sandbox.PendingRun, owner coord.BrowserControlOwner, epoch int64,
	batch browser.Batch) control.Input {

	return control.Input{Seat: uuid.MustParse(row.AgentID), Turn: row.TurnID, Launch: uuid.MustParse(row.LaunchID),
		Owner: owner, Epoch: epoch, Batch: &batch}
}

// askedInput is what asking a seat's holder came to: what was heard, or the
// error that ended the asking.
type askedInput struct {
	heard control.InputHeard
	err   error
}

// askedAside is [inputAsked] on a goroutine of its own, while the case plays
// the box.
func askedAside(t *testing.T, a *Engine, row sandbox.PendingRun, owner coord.BrowserControlOwner, epoch int64,
	batch browser.Batch) <-chan askedInput {

	asked := make(chan askedInput, 1)
	go func() {
		heard, err := a.BrowserInputs().Ask(t.Context(), inputOf(row, owner, epoch, batch))
		asked <- askedInput{heard, err}
	}()
	return asked
}

// heardOf is what asking came to, within viewedWithin.
func heardOf(t *testing.T, asked <-chan askedInput) control.InputHeard {
	t.Helper()
	within, cancel := context.WithTimeout(t.Context(), viewedWithin)
	defer cancel()
	select {
	case got := <-asked:
		if got.err != nil {
			t.Fatalf("ask the seat's holder: %v", got.err)
		}
		return got.heard
	case <-within.Done():
		t.Fatalf("the seat's holder was not heard within %s", viewedWithin)
		return control.InputHeard{}
	}
}

// outcomeUnknown reports whether h, asked of holder, leaves what became of a
// batch unknown: holder said pending, or nothing in time. A PERSON IS TOLD THE
// SAME OF BOTH (browserapi's answerBatch), and which comes is the machine's
// speed: the holder says pending once most of the asker's budget is spent on
// the box, and its answer has only the rest to arrive in.
func outcomeUnknown(h control.InputHeard, holder *Engine) bool {
	return h.Holder == holder.incarnation && (!h.Answered || h.Result == control.InputPending)
}

// seatMoved hands the seat of row's run from job's node to node-c, as a
// fleet hands a seat on mid-run: the node lets the seat go, its openings
// ending with the box going on, then its lease; node-c, armed as New arms a
// node on the same broker and leases, takes the lease, opens the job again
// ready as the next holder's recovery does, and serves the address the box
// dials. Answers node-c.
func seatMoved(t *testing.T, job screenedLaunch, row sandbox.PendingRun, leases *coordmemory.Backend) *Engine {
	t.Helper()
	seat := uuid.MustParse(row.AgentID)
	resource := coord.SeatResource(seat)
	job.engine.bridge.ReleaseSeat(seat)
	held, err := leases.Get(t.Context(), resource)
	if err != nil || held == nil {
		t.Fatalf("read the seat's lease: %v", err)
	}
	if released, err := leases.Release(t.Context(), resource, held.Owner, held.Epoch); err != nil || !released {
		t.Fatalf("release the seat: %v, %v", released, err)
	}
	q := job.engine.backends.Queue.(*memory.Queue).Broker().Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"),
		BaseURL: job.base})
	job.serve(bridge)
	c := &Engine{id: "node-c", incarnation: "node-c:" + uuid.NewString(),
		backends: &Backends{Queue: q, Coord: leases}, bridge: bridge, screenWires: testScreenWires(),
		inputWires: testInputWires(), answerBudget: queue.NewAnswerBudget(nil), screenLimits: screen.NewLimits(nil),
		screenPublisher: screenPublisherOn(t, q)}
	if err := c.armBrowserScreens(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.stopBrowserScreens(context.WithoutCancel(t.Context()))
		bridge.ReleaseSeat(seat)
		c.stopBrowserControls(context.WithoutCancel(t.Context()))
	})
	if lease, _, err := leases.TryAcquire(t.Context(), resource,
		coord.AcquireOptions{Owner: c.incarnation, TTL: time.Minute}); err != nil || lease == nil {
		t.Fatalf("hold the seat for %s: %v", c.incarnation, err)
	}
	turn := &turnctx.Turn{RunID: row.TurnID, Seat: job.role, Org: job.org}
	s := &mcpbridge.Session{RunID: row.TurnID, Handle: row.AgentHandle, Role: job.role.Name, Launch: row.LaunchID,
		Surface: tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil).ForTurn(turn)}
	opened, err := c.browserHub(s, sandbox.OpenedJob{LaunchID: row.LaunchID, Browser: sandbox.JobBrowserReady})
	if err != nil || opened == nil {
		t.Fatalf("node C's browser of the job: %v", err)
	}
	s.Browser = opened
	if endpoint := bridge.Open(t.Context(), s); endpoint == "" {
		t.Fatal("node C's bridge opened no session of the job")
	}
	bridge.SeatReady(seat)
	return c
}
