package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// headLog is ONE executor log as these cases play it: the head a dispatch
// reads, the rows launches restore from and record on, and every object's
// archive. It keeps only the domain rules these cases turn on — the head is the
// ended turn that read the conversation last, a turn's first landed record
// keeps its read, a begin holds its base where the base's row still names the
// session the read saw, a live row with no capture holds its base against an
// end's absorption, and only a turn that landed a capture absorbs what its read
// handed out — which the domain's own suite holds on the real log
// (internal/executordomain's TestAConversationsHeadIsTheTurnThatReadItLast and
// TestNoReleaseTakesAHeldBase).
type headLog struct {
	mu       sync.Mutex
	rows     map[string]executordomain.Session
	tombs    map[string]bool
	archives map[string][]byte
	seq      uint64

	// holdNothing answers every begin unheld and records no base on its row,
	// as a log does where the base moved before the begin landed.
	holdNothing bool

	// headErr, where set, answers every head read in place of the head: a log
	// the estate router could not reach, or a copy the read ladder refused.
	headErr error

	heads  int
	asked  []executordomain.HeadSight // what each next turn's read was to see
	begins []executordomain.NewBegin
}

var (
	_ headReader             = (*headLog)(nil)
	_ executorLogWrites      = (*headLog)(nil)
	_ sandbox.SessionRestore = headRestore{}
)

// headRestore is the sandbox's restore over the headLog, read as the engine's
// own restore reads the router's: at the level a relaunch reads, made the
// sandbox's view of the row ([restoreRow]).
type headRestore struct{ *headLog }

func (r headRestore) Session(ctx context.Context, handle, turn string) (executorkeep.TurnRow, error) {
	return restoreRow(r.headLog.Session(ctx, handle, turn, executordomain.RelaunchRead()))
}

func (r headRestore) CopiedSession(ctx context.Context, handle, turn string) (executorkeep.TurnRow, error) {
	return restoreRow(r.headLog.Session(ctx, handle, turn, executordomain.LookRead()))
}

func newHeadLog() *headLog {
	return &headLog{rows: map[string]executordomain.Session{}, tombs: map[string]bool{},
		archives: map[string][]byte{}}
}

func (l *headLog) nextLocked() statelog.Position {
	l.seq++
	return statelog.Position{Stream: executordomain.Domain{}.Stream().Name, Seq: l.seq}
}

// endedTurn seeds an ended turn of seat swe's conversation `chat:D1` whose row
// names a session sessionID holding body, whose last request carried
// contextTokens, its reviewer's account of it landed.
func (l *headLog) endedTurn(turn, sessionID, body string, contextTokens int64) executordomain.Session {
	return l.endedOn("chat:D1", turn, sessionID, body, contextTokens)
}

// endedOn is [headLog.endedTurn] of seat swe's conversation conversation.
func (l *headLog) endedOn(conversation, turn, sessionID, body string,
	contextTokens int64) executordomain.Session {

	l.mu.Lock()
	defer l.mu.Unlock()
	key := objstore.KeyAt(time.Now())
	row := executordomain.Session{Handle: "swe", Turn: turn, ConversationKey: conversation, WorkKey: "wk-" + turn,
		Harness: "claude-code", HarnessVersion: "2.1.310", SessionID: sessionID,
		Object:     objstore.Object{Key: key, Hash: objstore.Hash(strings.Repeat("b", 64)), Size: int64(len(body))},
		ContentKey: "k1", ArchiveFormat: sandbox.FakeArchiveFormat, LaunchSeq: 1, CaptureSeq: 1,
		Home: "/boxes/" + turn + "/home", ContextTokens: contextTokens,
		AskExcerpt: "what " + turn + " was asked",
		Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, Delivered: true,
			DeliveredTo: "slack", CompletedWork: "what " + turn + " landed"}}
	row.EndedAt, row.EndedAtPosition = time.Now().UTC(), l.nextLocked()
	l.rows[turn], l.tombs[turn] = row, true
	l.archives[key.String()] = []byte(body)
	return row
}

// endingOnly seeds an ended turn of the conversation that kept no session, its
// reviewer's account of what landed being account.
func (l *headLog) endingOnly(turn, account string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	row := executordomain.Session{Handle: "swe", Turn: turn, ConversationKey: "chat:D1", WorkKey: "wk-" + turn,
		Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted, CompletedWork: account}}
	row.EndedAt, row.EndedAtPosition = time.Now().UTC(), l.nextLocked()
	l.rows[turn], l.tombs[turn] = row, true
}

func (l *headLog) Head(_ context.Context, handle, conversationKey string,
	fresh statelog.Freshness) (executordomain.Head, error) {

	l.mu.Lock()
	defer l.mu.Unlock()
	return l.headLocked(handle, conversationKey, fresh, func(executordomain.Session) bool { return true })
}

// SeenHead is Head of the turns that seen shows, by the rule the domain's statements hold.
func (l *headLog) SeenHead(_ context.Context, handle, conversationKey string, seen executordomain.HeadSight,
	fresh statelog.Freshness) (executordomain.Head, error) {

	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked = append(l.asked, seen)
	return l.headLocked(handle, conversationKey, fresh, func(row executordomain.Session) bool {
		return seen.Emails.Shows(row.Turn, row.Emails) || row.Emails == executorkeep.EmailWritten && seen.WorksFor.Name != "" &&
			row.WorkedFor != nil && *row.WorkedFor == seen.WorksFor
	})
}

func (l *headLog) headLocked(handle, conversationKey string, fresh statelog.Freshness,
	shown func(executordomain.Session) bool) (executordomain.Head, error) {

	l.heads++
	if l.headErr != nil {
		return executordomain.Head{}, l.headErr
	}
	if fresh.Level != statelog.ReadLinearizable {
		return executordomain.Head{}, errors.New("a head read below the level another node's end is seen at")
	}
	var ended []executordomain.Session
	for _, row := range l.rows {
		if row.Handle == handle && row.ConversationKey == conversationKey && row.Ended() && shown(row) {
			ended = append(ended, row)
		}
	}
	slices.SortFunc(ended, func(a, b executordomain.Session) int {
		return cmp.Compare(a.EndedAtPosition.Seq, b.EndedAtPosition.Seq)
	})
	var out executordomain.Head
	// THE HEAD IS THE TURN THAT READ THE CONVERSATION LAST, the newest end
	// among turns that read alike, as the domain's head statement orders it.
	head := -1
	for i, row := range ended {
		if row.HasObject() && (head < 0 || lineAfter(row, ended[head])) {
			head = i
		}
	}
	if head >= 0 {
		chosen := ended[head]
		out.Session = &chosen
		ended = slices.Delete(ended, head, head+1)
	}
	if len(ended) > executordomain.MaxEndings {
		out.EndingsOmitted = len(ended) - executordomain.MaxEndings
		ended = ended[len(ended)-executordomain.MaxEndings:]
	}
	out.Endings = ended
	for i := len(ended) - 1; i >= 0 && len(out.Siblings) < executordomain.MaxSiblings; i-- {
		if ended[i].HasObject() {
			out.Siblings = append(out.Siblings, ended[i])
		}
	}
	slices.Reverse(out.Siblings)
	out.Position = statelog.Position{Stream: executordomain.Domain{}.Stream().Name, Seq: l.seq}
	return out, nil
}

// lineAfter reports whether a comes after b in their conversation's line: it
// read the conversation later, or at the same position and ended later.
func lineAfter(a, b executordomain.Session) bool {
	if ra, rb := a.ReadThrough.Packed(), b.ReadThrough.Packed(); ra != rb {
		return ra > rb
	}
	return a.EndedAtPosition.Packed() > b.EndedAtPosition.Packed()
}

func (l *headLog) Begin(_ context.Context, _ executordomain.Call,
	n executordomain.NewBegin) (executordomain.BeginResult, error) {

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tombs[n.Turn] {
		return executordomain.BeginResult{}, fmt.Errorf("%w: %s", executordomain.ErrTurnEnded, n.Turn)
	}
	l.begins = append(l.begins, n)
	row, found := l.rows[n.Turn]
	if !found {
		row = executordomain.Session{Handle: n.Handle, Turn: n.Turn, ConversationKey: n.ConversationKey,
			WorkKey: n.WorkKey}
	}
	if row.ReadThrough.Seq == 0 {
		row.ReadThrough, row.Absorbs = n.ReadThrough, slices.Clone(n.Absorbs)
		if base, ok := l.rows[n.BaseTurn]; ok && !l.holdNothing && n.BaseTurn != "" && base.Ended() &&
			base.Object.Key == n.BaseObject.Key && base.Object.Hash == n.BaseObject.Hash {
			row.BaseTurn = n.BaseTurn
		}
	}
	l.rows[n.Turn] = row
	held := n.BaseTurn != "" && row.BaseTurn == n.BaseTurn && row.LaunchSeq == 0
	return executordomain.BeginResult{Result: statelog.Result{Outcome: statelog.OutcomeApplied}, Held: held}, nil
}

func (l *headLog) Capture(_ context.Context, _ executordomain.Call,
	n executordomain.NewCapture) (executordomain.CaptureResult, error) {

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tombs[n.Turn] {
		return executordomain.CaptureResult{}, fmt.Errorf("%w: %s", executordomain.ErrTurnEnded, n.Turn)
	}
	row, found := l.rows[n.Turn]
	if !found {
		row = executordomain.Session{Handle: n.Handle, Turn: n.Turn, ConversationKey: n.ConversationKey,
			WorkKey: n.WorkKey}
	}
	if row.ReadThrough.Seq == 0 && n.ReadThrough.Seq > 0 {
		row.ReadThrough, row.Absorbs = n.ReadThrough, slices.Clone(n.Absorbs)
	}
	row.Harness, row.SessionID, row.Object = n.Harness, n.SessionID, n.Object
	row.ArchiveFormat, row.LaunchSeq, row.CaptureSeq = n.ArchiveFormat, n.LaunchSeq, n.CaptureSeq
	l.rows[n.Turn] = row
	return executordomain.CaptureResult{Result: statelog.Result{Outcome: statelog.OutcomeApplied},
		Recorded: true}, nil
}

func (l *headLog) End(_ context.Context, _ executordomain.Call,
	n executordomain.NewEnd) (statelog.Result, error) {

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tombs[n.Turn] {
		return statelog.Result{}, fmt.Errorf("%w: %s", executordomain.ErrTurnEnded, n.Turn)
	}
	row, found := l.rows[n.Turn]
	if !found {
		row = executordomain.Session{Handle: n.Handle, Turn: n.Turn, ConversationKey: n.ConversationKey,
			WorkKey: n.WorkKey}
	}
	ending := n.Ending
	row.Ending, row.EndedAt, row.EndedAtPosition = &ending, time.Now().UTC(), l.nextLocked()
	l.rows[n.Turn], l.tombs[n.Turn] = row, true
	if row.LaunchSeq > 0 {
		for _, turn := range row.Absorbs {
			if absorbed, ok := l.rows[turn]; ok && absorbed.Ended() && !l.heldLocked(turn) {
				delete(l.rows, turn)
			}
		}
	}
	return statelog.Result{Outcome: statelog.OutcomeApplied}, nil
}

func (l *headLog) heldLocked(turn string) bool {
	for _, row := range l.rows {
		if row.BaseTurn == turn && !row.Ended() && row.LaunchSeq == 0 {
			return true
		}
	}
	return false
}

func (l *headLog) Session(_ context.Context, handle, turn string,
	fresh statelog.Freshness) (executordomain.Session, error) {

	l.mu.Lock()
	defer l.mu.Unlock()
	if fresh.Level != statelog.ReadLinearizable {
		return executordomain.Session{}, errors.New("a row read below the level another node's record is seen at")
	}
	row, ok := l.rows[turn]
	if !ok || row.Handle != handle {
		return executordomain.Session{}, executordomain.ErrNotFound
	}
	return row, nil
}

func (l *headLog) Open(_ context.Context, row executorkeep.TurnRow) (io.ReadCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	body, ok := l.archives[row.Object.Key.String()]
	if !ok {
		return nil, executordomain.ErrUnreadable
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

// headReads is how many times a head was read off the log.
func (l *headLog) headReads() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.heads
}

// begun is every begin recorded for turn.
func (l *headLog) begun(turn string) []executordomain.NewBegin {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []executordomain.NewBegin
	for _, n := range l.begins {
		if n.Turn == turn {
			out = append(out, n)
		}
	}
	return out
}

// row is turn's row, and whether the log holds one.
func (l *headLog) row(turn string) (executordomain.Session, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	row, ok := l.rows[turn]
	return row, ok
}

// forget drops the archive of turn's object, as a store that no longer holds it.
func (l *headLog) forget(turn string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.archives, l.rows[turn].Object.Key.String())
}

// conversingKeep is a node's keep as these cases need it: sessions kept, every
// turn's operations minted at one instant, and no session ever taken, since no
// case here collects a run.
type conversingKeep struct{}

func (conversingKeep) Policy(context.Context) (sandbox.SessionPolicy, error) {
	return sandbox.SessionPolicy{Keep: true, SeatBudget: 64 << 20}, nil
}

func (conversingKeep) Keeps() bool { return true }

func (conversingKeep) SaveInterval() time.Duration { return 10 * time.Minute }

func (conversingKeep) SealHanded(turnID string, handed []byte) (string, error) {
	return turnID + "|" + string(handed), nil
}

func (conversingKeep) OpenHanded(turnID, sealed string) ([]byte, error) {
	body, ok := strings.CutPrefix(sealed, turnID+"|")
	if !ok {
		return nil, errors.New("sealed for another turn")
	}
	return []byte(body), nil
}

func (k conversingKeep) SealBoxHanded(box string, handed []byte) (string, error) {
	return k.SealHanded("box/"+box, handed)
}

func (k conversingKeep) OpenBoxHanded(box, sealed string) ([]byte, error) {
	return k.OpenHanded("box/"+box, sealed)
}

func (conversingKeep) MintedAt(context.Context, string, string, time.Time) (time.Time, error) {
	return time.Date(2026, 8, 23, 11, 0, 0, 0, time.UTC), nil
}

func (conversingKeep) Seal(string, string, io.Reader, io.Writer) (executorkeep.SealedSpool, error) {
	return executorkeep.SealedSpool{}, errors.New("no case here keeps a session")
}

func (conversingKeep) Upload(context.Context, executorkeep.SealedSpool,
	io.Reader) (executorkeep.SealedObject, error) {
	return executorkeep.SealedObject{}, errors.New("no case here keeps a session")
}

func (conversingKeep) SealMedia(string, io.Reader, io.Writer) (executorkeep.MediaSpool, error) {
	return executorkeep.MediaSpool{}, errors.New("no case here keeps a session")
}

func (conversingKeep) UploadMedia(context.Context, executorkeep.MediaSpool,
	io.Reader) (executorkeep.MediaObject, error) {
	return executorkeep.MediaObject{}, errors.New("no case here keeps a session")
}

func (conversingKeep) PutSummary(context.Context, string, string, io.Reader) (executorkeep.SealedObject, error) {
	return executorkeep.SealedObject{}, errors.New("no case here keeps a summary")
}

func (conversingKeep) CopySummary(context.Context, string, string, objstore.Object) (executorkeep.SealedObject,
	error) {
	return executorkeep.SealedObject{}, errors.New("no case here keeps a summary")
}

// conversingLaunch is a seat whose turns serve conversation `chat:D1` (unless
// a case serves another) on an engine whose dispatch reads its head off one
// log, whose launches record on it and continue sessions from it, and the
// double's runner every launch starts its job on.
type conversingLaunch struct {
	e    *Engine
	c    *Company
	seat *org.Role
	log  *headLog
	jobs *sandbox.FakeRunner
	ctx  context.Context
	key  string
}

// newConversingLaunch is the seat's engine, its day capped at ceiling (zero
// caps nothing) with spent already counted, its coordinator as each of with sets
// it further.
func newConversingLaunch(t *testing.T, ceiling, spent int,
	with ...func(*sandbox.CoordinatorOptions)) conversingLaunch {

	t.Helper()
	c, seat := executorCompany(t)
	if ceiling > 0 {
		seat.TokenBudget = org.TokenCeilings{period.Day: ceiling}
	}
	jobs := sandbox.NewFakeRunner("claude-code")
	jobs.Carries = true
	providers := map[sandbox.Placement]sandbox.Provider{}
	for _, p := range sandbox.Placements {
		providers[p] = sandbox.NewFakeProvider()
	}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: providers, DefaultPlacement: sandbox.Direct,
		Runners: map[string]sandbox.Runner{"claude-code": jobs},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
	})
	_ = bridge.Handler()
	q := memory.New()
	fleet := coordmemory.NewFleet()
	pending := sandbox.NewCoordStore(fleet, unmeasuredFleet)
	heads := newHeadLog()
	e := &Engine{backends: &Backends{Queue: q, Fleet: fleet}, bridge: bridge}
	opts := sandbox.CoordinatorOptions{
		Fleet:   sandboxtest.Fleet(nil),
		Answers: testAnswers(), Leads: testLeads(), Audience: noAudience{}, Pushes: noPushes{},
		Queue: q, Pending: pending, Manager: manager, Resume: &resumer{engine: e},
		Restore: headRestore{heads}, Sessions: executorRecordsOf(heads, nil), Keep: conversingKeep{},
	}
	for _, set := range with {
		set(&opts)
	}
	coordinator, err := sandbox.NewCoordinator(opts)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	e.useSandbox(pending, coordinator)
	e.executorHeads = heads
	c.catalogue = manager
	e.epoch.current.Store(c)
	ctx := t.Context()
	if spent > 0 {
		id, ok := c.Org.AgentIDFor(seat)
		if !ok {
			t.Fatal("the seat has no agent id")
		}
		if _, err := fleet.PostCharge(ctx, coord.AgentScope(id.String()), spent,
			windowsAt(time.Now(), c.Config.Location())); err != nil {
			t.Fatalf("PostCharge: %v", err)
		}
	}
	return conversingLaunch{e: e, c: c, seat: seat, log: heads, jobs: jobs, ctx: ctx, key: "chat:D1"}
}

// read is what turnID's dispatch reads of the conversation it serves.
func (k conversingLaunch) read(turnID string) *conversationRead {
	return k.readFor(&turnctx.Turn{RunID: turnID, Seat: k.seat, Org: k.c.Org, ConversationKey: k.key})
}

// readFor is what turn's dispatch reads of the conversation it serves.
func (k conversingLaunch) readFor(turn *turnctx.Turn) *conversationRead {
	return k.e.readConversation(k.ctx, k.c, Request{Handle: turn.Handle(), RunID: turn.RunID,
		ConversationKey: turn.ConversationKey}, turn, provenance.NewBoundary())
}

// launcher is turnID's launcher: a dispatched segment's, handed what its
// dispatch read, or a resumed segment's, handed nil.
func (k conversingLaunch) launcher(turnID string, read *conversationRead) *agentLauncher {
	l := launcherOn(k.e, k.c, k.seat, turnID)
	l.turn.ConversationKey, l.turn.WorkKey = k.key, "wk-"+turnID
	l.conversation = read
	return l
}

// freshBrief is the brief a turn's runner writes for a run of its own: how the
// conversation's earlier turns ended, then the task.
func freshBrief(endings string) string {
	return strings.TrimSpace(endings + "\n\n## Task\nfix the failing test")
}

// launch launches l's run continuing what basis names, with the turn's fresh
// brief — the endings in it — and the lead before it where basis names the
// conversation's session, answering how the launch decided.
func (k conversingLaunch) launch(t *testing.T, l *agentLauncher, basis runner.SessionBasis,
	endings string) ([]runner.SessionDecision, error) {
	t.Helper()
	req := launchRequest(l, nil)
	req.Brief = freshBrief(endings)
	if basis.ContinuesBase() {
		req.Session = &runner.SessionContinuation{Basis: basis,
			Replaced: "## A new turn of this conversation begins here\n\n" + req.Brief}
		if base := basis.Base; base.BoxLost || base.Sealed != nil {
			req.Session.Unreachable = "## Its last box could not be reached\n\n" + req.Brief
		}
		if basis.Base.Sealed != nil {
			req.Session.Restored = "## Its last box moved here\n\n" + req.Brief
		}
	}
	var decided []runner.SessionDecision
	req.Decided = func(d runner.SessionDecision) { decided = append(decided, d) }
	_, err := l.LaunchExecutor(k.ctx, req)
	return decided, err
}

// lastStarted is the job the newest launch started.
func (k conversingLaunch) lastStarted(t *testing.T) sandbox.RunRequest {
	t.Helper()
	started := k.jobs.Started()
	if len(started) == 0 {
		t.Fatal("no job was started")
	}
	return started[len(started)-1]
}

// A TURN READS ITS CONVERSATION ONCE, at its dispatch. Its first launch
// continues from that read, and every later launch (a relaunch on a resumed
// segment) from what the first one froze: none reads the head again, so a
// sibling that ended meanwhile never moves the turn's base or its account.
//
// Mutation: read the head in the probe, the launch or a relaunch, and the count
// goes past one.
func TestATurnReadsItsConversationOnce(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	k.log.endedTurn("b1", "s-b1", "B1's transcript", 42000)
	read := k.read("t2")
	if read.why != "" || read.frozen() == nil || read.frozen().Session == nil || read.frozen().Session.Turn != "b1" {
		t.Fatalf("the dispatch read %+v, want the conversation's head b1", read)
	}
	first := k.launcher("t2", read)
	if _, err := k.launch(t, first, first.ProbeSession(k.ctx), read.endingsBlock()); err != nil {
		t.Fatalf("the first launch: %v", err)
	}
	relaunch := k.launcher("t2", nil)
	if _, err := k.launch(t, relaunch, relaunch.ProbeSession(k.ctx), read.endingsBlock()); err != nil {
		t.Fatalf("the relaunch: %v", err)
	}
	if heads := k.log.headReads(); heads != 1 {
		t.Fatalf("the turn read its conversation's head %d times across its dispatch, its first launch and a "+
			"relaunch, want once", heads)
	}
}

// A TURN AFTER ITS CONVERSATION'S SESSION WAS SPENT STARTS ITS OWN, SAYING HOW
// IT WAS SPENT, as the end that retired it named it: its verdict's loss and its
// brief name that loss alone, never both a retirement could have, nor the
// spending turn's unkept capture's (here another loss, of another capture).
//
// Mutation: read the loss off the turn's unkept capture or guess one in turnLoss,
// word the detail with either loss, or drop spentAccount, and a case goes red.
func TestATurnAfterASessionWasSpentStartsItsOwnSayingHow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ spent, other executorkeep.Loss }{
		{executorkeep.LossContextExhausted, executorkeep.LossRequestRefused},
		{executorkeep.LossRequestRefused, executorkeep.LossContextExhausted},
	} {
		t.Run(string(c.spent), func(t *testing.T) {
			t.Parallel()
			k := newConversingLaunch(t, 0, 0)
			const account = "what it ran out on was asked"
			row := k.log.endedTurn("b1", "s-b1", "B1's transcript", 42000)
			row.Object, row.RetiredBy, row.RetiredLoss = objstore.Object{}, "b1", c.spent
			row.AskExcerpt = account
			row.Ending.SpentSessions = []executorkeep.SpentSession{{Session: "s-b1", Loss: c.spent}}
			row.Ending.Unkept = &executorkeep.Unkept{LaunchSeq: row.LaunchSeq + 1, CaptureSeq: 1,
				Loss: executorkeep.LossStoreRefused, Reason: "the object store refused a fresh session"}
			k.log.mu.Lock()
			k.log.rows["b1"] = row
			k.log.mu.Unlock()

			read := k.read("t2")
			if read.frozen() != nil && read.frozen().Session != nil {
				t.Fatalf("the dispatch froze %+v, want no session", read.frozen().Session)
			}
			basis := k.launcher("t2", read).ProbeSession(k.ctx)
			if n := basis.NotContinued; basis.Continues() || basis.ContinuesBase() || n == nil ||
				n.Loss != c.spent || n.Instead != executorkeep.InsteadFresh || n.LostTurn != "b1" ||
				!strings.Contains(n.Detail, "s-b1") || !strings.Contains(n.Detail, c.spent.Words()) ||
				strings.Contains(n.Detail, c.other.Words()) {
				t.Fatalf("the first launch is answered %+v, want no session, saying s-b1 was spent by %s alone",
					basis, c.spent)
			}
			endings := read.endingsBlock()
			if !strings.Contains(endings, c.spent.Words()) || strings.Contains(endings, c.other.Words()) ||
				!strings.Contains(endings, "is retired") || !strings.Contains(endings, account) {
				t.Fatalf("the brief tells %q, want what the turn was asked and that its session was spent by %s "+
					"alone", endings, c.spent)
			}
		})
	}
}

// A TURN WHOSE END NAMED NO LOSS IS STILL SAID TO HAVE LOST ONE, in a verdict
// the next turn's own end can carry: an empty loss would read as nothing lost,
// or refuse the end that names it and leave that turn open too. Both where the
// turn kept an older capture and where it kept none.
//
// Mutation: read the unkept capture's loss as its end wrote it, and both go red.
func TestATurnWhoseEndNamedNoLossIsStillSaidToHaveLostOne(t *testing.T) {
	t.Parallel()
	for name, kept := range map[string]bool{"an older capture kept": true, "none kept": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newConversingLaunch(t, 0, 0)
			row := k.log.endedTurn("b1", "s-b1", "B1's transcript", 42000)
			if !kept {
				row.Object = objstore.Object{}
			}
			row.Ending.WentOn = true
			row.Ending.Unkept = &executorkeep.Unkept{LaunchSeq: row.LaunchSeq + 1, CaptureSeq: 1}
			k.log.mu.Lock()
			k.log.rows["b1"] = row
			k.log.mu.Unlock()
			n := k.launcher("t2", k.read("t2")).ProbeSession(k.ctx).NotContinued
			if n == nil || n.Loss != executorkeep.LossUnstated || n.LostTurn != "b1" {
				t.Fatalf("the next turn is told %+v, want b1's session lost for %s", n, executorkeep.LossUnstated)
			}
			end := executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
				NotContinued: []executorkeep.NotContinued{*n}}
			if _, left := end.Held(); len(left) != 0 {
				t.Errorf("the next turn's end carrying it leaves out %v", left)
			}
		})
	}
}

// THE NEXT TURN SAYS WHICH OLDER SESSION IT CONTINUED, AND WHY. Turn n-1 kept
// its session; turn n, which read the conversation after it, lost its own,
// past the bound. The next turn continues n-1's, the head, and says it did not
// continue n's, for too_large, continuing n-1's older one instead; with no
// head left, it says the same of a fresh session. Before, it handed out the
// head and said nothing: the run carried on as if n had never worked.
//
// Mutation: drop the conversation's loss from the basis, or read the head's
// turn as the lost one, and a case goes red.
func TestTheNextTurnSaysWhichOlderSessionItContinuedAndWhy(t *testing.T) {
	t.Parallel()
	loseSession := func(l *headLog, turn string) {
		row := l.endedTurn(turn, "s-"+turn, turn+"'s transcript", 42000)
		row.Object = objstore.Object{}
		row.Ending.Unkept = &executorkeep.Unkept{Loss: executorkeep.LossTooLarge, LaunchSeq: 1, CaptureSeq: 2,
			Reason: "the session is past its bound"}
		row.Ending.WentOn = true
		l.mu.Lock()
		l.rows[turn] = row
		l.mu.Unlock()
	}
	k := newConversingLaunch(t, 0, 0)
	k.log.endedTurn("n-1", "s-n-1", "n-1's transcript", 42000)
	loseSession(k.log, "n")
	basis := k.launcher("t2", k.read("t2")).ProbeSession(k.ctx)
	want := executorkeep.NotContinued{Loss: executorkeep.LossTooLarge, Instead: executorkeep.InsteadOlder,
		LostTurn: "n", OlderTurn: "n-1", Detail: "the session is past its bound"}
	if n := basis.NotContinued; !basis.ContinuesBase() || n == nil || *n != want {
		t.Errorf("the next turn is answered %+v (%+v), want n-1's session continued, saying n's was lost", basis,
			basis.NotContinued)
	}

	alone := newConversingLaunch(t, 0, 0)
	loseSession(alone.log, "n")
	basis = alone.launcher("t2", alone.read("t2")).ProbeSession(alone.ctx)
	want.Instead, want.OlderTurn = executorkeep.InsteadFresh, ""
	if n := basis.NotContinued; basis.ContinuesBase() || n == nil || *n != want {
		t.Errorf("the next turn with no head is answered %+v (%+v), want a fresh session, saying n's was lost",
			basis, basis.NotContinued)
	}
}

// THE NEXT TURN SAYS IT CONTINUES THE HEAD'S OLDER CAPTURE where the head kept
// a save and its final take was not kept: the common shape of a session past the
// bound, whose earlier saves fit and whose take after a large read does not. The
// head's row names the save, its end the take, newer, not kept for too_large;
// the next turn continues the save and says it did not continue the head's
// newest, a fault, so the launch's session_carry event is bad. Before, it said
// nothing, and the event was good.
//
// Mutation: skip the head in conversationLoss, and this goes red.
func TestTheNextTurnSaysItContinuesTheHeadsOlderCapture(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	row := k.log.endedTurn("n", "s-n", "n's save", 42000)
	row.Ending.WentOn = true
	row.Ending.Unkept = &executorkeep.Unkept{Loss: executorkeep.LossTooLarge, LaunchSeq: row.LaunchSeq,
		CaptureSeq: row.CaptureSeq + 1, Reason: "the session is past its bound"}
	k.log.mu.Lock()
	k.log.rows["n"] = row
	k.log.mu.Unlock()

	basis := k.launcher("t2", k.read("t2")).ProbeSession(k.ctx)
	n := basis.NotContinued
	if !basis.ContinuesBase() || basis.Base.Turn != "n" || n == nil || n.Loss != executorkeep.LossTooLarge ||
		n.Instead != executorkeep.InsteadOlder || n.LostTurn != "n" || n.OlderTurn != "n" ||
		!strings.Contains(n.Detail, "launch 1, capture 2") || !strings.Contains(n.Detail, "past its bound") {
		t.Fatalf("the next turn is answered %+v (%+v), want n's save continued, saying n's newest capture "+
			"was lost for too_large", basis, n)
	}
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	sessionMeter{metrics: rec, objectives: objectives.NewMeter(rec, nil)}.SessionCarried(n, sandbox.HandoverNone)
	var bad uint64
	for _, s := range rec.Read() {
		if s.Name == metrics.ObjectivesEvents && s.Attrs["objective"] == string(objectives.SessionCarry) &&
			s.Attrs["outcome"] == objectives.OutcomeBad {
			bad += s.Total
		}
	}
	if bad != 1 {
		t.Errorf("the launch is %d bad session_carry events, want 1", bad)
	}
}

// THE FROZEN BASE OUTLIVES A SIBLING'S END, as the engine wires it. t2's
// dispatch read b1, the head; its first launch continued b1 and its begin holds
// it. Sibling t3, which read b1 too, captured and ended, so t3 is the head now
// while b1 stays, held by t2. A relaunch of t2 from a resumed segment, which
// reads no conversation, is answered b1, never t3, carried to the sandbox as
// the conversation's session and continued in a box of its own.
//
// Mutation: answer a relaunch from a head read now, freeze nothing on the
// record, or carry the base as a kept capture, and a check goes red.
func TestTheFrozenBaseOutlivesASiblingsEnd(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	b1 := k.log.endedTurn("b1", "s-b1", "B1's transcript", 42000)
	read := k.read("t2")
	first := k.launcher("t2", read)
	basis := first.ProbeSession(k.ctx)
	if !basis.ContinuesBase() || basis.Base.Turn != "b1" || basis.SessionID != "s-b1" ||
		basis.Base.ContextTokens != 42000 {
		t.Fatalf("the first launch is answered %+v, want b1, as the dispatch read it", basis)
	}
	if _, err := k.launch(t, first, basis, read.endingsBlock()); err != nil {
		t.Fatalf("the first launch: %v", err)
	}
	if begins := k.log.begun("t2"); len(begins) != 1 || begins[0].BaseTurn != "b1" {
		t.Fatalf("the first launch recorded begins %+v, want one holding b1", begins)
	}

	// THE SIBLING, which read b1 too, captures and ends.
	if _, err := k.log.Capture(k.ctx, executordomain.Call{}, executordomain.NewCapture{Handle: "swe",
		Turn: "t3", ConversationKey: "chat:D1", WorkKey: "wk-t3", Harness: "claude-code", SessionID: "s-t3",
		Object: objstore.Object{Key: objstore.KeyAt(time.Now()), Hash: objstore.Hash(strings.Repeat("d", 64)),
			Size: 3},
		ArchiveFormat: sandbox.FakeArchiveFormat, LaunchSeq: 1, CaptureSeq: 1,
		ReadThrough: statelog.Unpack(executordomain.Domain{}.Stream().Name, read.frozen().ReadThrough),
		Absorbs:     []string{"b1"}}); err != nil {
		t.Fatalf("t3's capture: %v", err)
	}
	if _, err := k.log.End(k.ctx, executordomain.Call{}, executordomain.NewEnd{Handle: "swe", Turn: "t3",
		ConversationKey: "chat:D1", WorkKey: "wk-t3",
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
		t.Fatalf("t3's end: %v", err)
	}
	if row, ok := k.log.row("b1"); !ok || row.Object.Key != b1.Object.Key {
		t.Fatalf("t3's end took b1, which t2 holds: %+v (%v)", row, ok)
	}

	relaunch := k.launcher("t2", nil)
	again := relaunch.ProbeSession(k.ctx)
	if !again.ContinuesBase() || again.Base.Turn != "b1" || again.SessionID != "s-b1" {
		t.Fatalf("the relaunch is answered %+v, want b1, the base the turn froze", again)
	}
	decided, err := k.launch(t, relaunch, again, read.endingsBlock())
	if err != nil {
		t.Fatalf("the relaunch: %v", err)
	}
	last := k.lastStarted(t)
	if last.Resume != "s-b1" || len(decided) != 1 || !decided[0].Base || !decided[0].NewBox {
		t.Fatalf("the relaunch started session %q, deciding %+v; want b1's, in a box of its own", last.Resume,
			decided)
	}
	if carried := k.jobs.Carried(); len(carried) != 2 || string(carried[1].Body) != "B1's transcript" {
		t.Fatalf("the relaunch's box was handed %+v, want b1's archive", carried)
	}
	if heads := k.log.headReads(); heads != 1 {
		t.Errorf("the turn read its conversation's head %d times, want once", heads)
	}
}

// A SCHEDULED FIRE CONTINUES THE PREVIOUS FIRE'S SESSION. Every fire carries
// its schedule's conversation, stamped as the scheduler stamps it, so its
// dispatch reads the head the last fire left on its seat and is told how the
// earlier fires ended in the schedule's words; its first launch continues that
// session in a box of its own and holds it; once it captures and ends, its end
// absorbs the last fire's row, so the next fire continues this one. Another
// seat running the same schedule (a unit's, fanned out) has its own
// conversation: its read finds none of this seat's fires.
//
// Mutation: stamp a fire with no conversation, read any key but the fire's or
// any seat's but the turn's own, or tell a schedule's earlier fires in a
// conversation's words, and a check goes red.
func TestAScheduledFireContinuesThePreviousFiresSession(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	agent, ok := k.c.Org.AgentIDFor(k.seat)
	if !ok {
		t.Fatal("the seat has no agent id")
	}
	fire := events.New(types.TaskAssigned{TaskID: "role:swe:health-check:20261030T1800:swe",
		Agent: agent.String(), RoleName: "SWE", Description: "check the services", Schedule: "health-check",
		ScopeType: types.ScheduleScopeRole, ScopeID: agent.String(), ScheduledAt: time.Now().UTC()},
		events.NewTrace())
	stamped := schedule.FirePartition(schedule.Entry{Scope: types.ScheduleScopeRole, ScopeID: agent.String(),
		Schedule: org.Schedule{Name: "health-check"}})
	notify.Stamp(fire, stamped, stamped)
	k.key = conversationIdentityOf([]*events.Event{fire})
	if k.key != stamped || !notify.Scheduled(k.key) {
		t.Fatalf("the dispatcher reads the fire's conversation as %q, want its schedule's %q", k.key, stamped)
	}
	k.log.endedOn(k.key, "f1", "s-f1", "F1's transcript", 42000)

	read := k.read("f2")
	if read.why != "" || read.frozen() == nil || read.frozen().Session == nil || read.frozen().Session.Turn != "f1" {
		t.Fatalf("the fire's dispatch read %+v, want the last fire's session, f1", read)
	}
	endings := read.endingsBlock()
	if !strings.HasPrefix(endings, "## How this schedule's earlier fires ended") ||
		!strings.Contains(endings, "### Fire f1") {
		t.Fatalf("the fire is told %q, want the schedule's earlier fires in its words", endings)
	}
	l := k.launcher("f2", read)
	basis := l.ProbeSession(k.ctx)
	if !basis.ContinuesBase() || basis.Base.Turn != "f1" || basis.SessionID != "s-f1" {
		t.Fatalf("the fire's first launch is answered %+v, want f1's session", basis)
	}
	decided, err := k.launch(t, l, basis, endings)
	if err != nil {
		t.Fatalf("the fire's first launch: %v", err)
	}
	if last := k.lastStarted(t); last.Resume != "s-f1" || len(decided) != 1 || !decided[0].Base ||
		!decided[0].NewBox {
		t.Fatalf("the fire started session %q, deciding %+v; want f1's, in a box of its own", last.Resume, decided)
	}
	if begins := k.log.begun("f2"); len(begins) != 1 || begins[0].BaseTurn != "f1" ||
		begins[0].ConversationKey != k.key {
		t.Fatalf("the fire's first launch recorded begins %+v, want one on the schedule holding f1", begins)
	}

	// THE FIRE CAPTURES AND ENDS: what it was handed goes, and it is the head.
	if _, err := k.log.Capture(k.ctx, executordomain.Call{}, executordomain.NewCapture{Handle: "swe",
		Turn: "f2", ConversationKey: k.key, WorkKey: "wk-f2", Harness: "claude-code", SessionID: "s-f2",
		Object: objstore.Object{Key: objstore.KeyAt(time.Now()), Hash: objstore.Hash(strings.Repeat("f", 64)),
			Size: 3},
		ArchiveFormat: sandbox.FakeArchiveFormat, LaunchSeq: 1, CaptureSeq: 1}); err != nil {
		t.Fatalf("f2's capture: %v", err)
	}
	if _, err := k.log.End(k.ctx, executordomain.Call{}, executordomain.NewEnd{Handle: "swe", Turn: "f2",
		ConversationKey: k.key, WorkKey: "wk-f2",
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
		t.Fatalf("f2's end: %v", err)
	}
	if row, ok := k.log.row("f1"); ok {
		t.Errorf("the fire's end left the last fire's row %+v, which it continued", row)
	}
	if after := k.read("f3"); after.frozen() == nil || after.frozen().Session == nil ||
		after.frozen().Session.Turn != "f2" {
		t.Errorf("the next fire's dispatch read %+v, want f2's session", after)
	}

	other := k.e.readConversation(k.ctx, k.c, Request{Handle: "qa", RunID: "g1", ConversationKey: k.key},
		&turnctx.Turn{RunID: "g1", Seat: k.seat, Org: k.c.Org, ConversationKey: k.key}, provenance.NewBoundary())
	if other.why != "" || other.lost != nil || (other.frozen() != nil && other.frozen().Session != nil) ||
		other.endingsBlock() != "" {
		t.Errorf("another seat running the schedule read %+v, want none of this seat's fires", other)
	}
}

// THE NEXT FIRE CONTINUES THE SCHEDULE'S LINE, NOT THE FIRE THAT ENDED LAST.
// f10 read the head, f09, and parked on a person's question; f11 read f09
// beside it, continued it and ended; f12 read after that end, continued f11
// and ended; f10, answered, ended last. The next fire reads f12, newest in the
// line: its first launch is answered f12's session, and its brief tells in the
// schedule's words how f10 ended, f10's session offered beside the head and
// both handed out for its end to absorb. headLog orders its head as the
// domain's head statement does, which internal/executordomain's
// TestAFireThatEndsAfterTheFiresBesideItIsToldNotContinued holds to this line.
//
// Mutation: order headLog's head by its end alone (lineAfter), and the fire is
// handed f10's session, which saw neither fire beside it.
func TestTheNextFireContinuesTheSchedulesLineNotTheFireThatEndedLast(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	agent, ok := k.c.Org.AgentIDFor(k.seat)
	if !ok {
		t.Fatal("the seat has no agent id")
	}
	k.key = notify.ScheduleConversation(types.ScheduleScopeRole, agent.String(), "health-check")
	k.log.endedOn(k.key, "f09", "s-f09", "F09's transcript", 42000)
	stream := executordomain.Domain{}.Stream().Name
	captureFire := func(turn string, read *conversationRead) {
		t.Helper()
		frozen := read.frozen()
		if frozen == nil {
			t.Fatalf("%s's dispatch read nothing: %q", turn, read.why)
		}
		if _, err := k.log.Capture(k.ctx, executordomain.Call{}, executordomain.NewCapture{Handle: "swe",
			Turn: turn, ConversationKey: k.key, WorkKey: "wk-" + turn, Harness: "claude-code",
			SessionID: "s-" + turn,
			Object: objstore.Object{Key: objstore.KeyAt(time.Now()), Hash: objstore.Hash(strings.Repeat("e", 64)),
				Size: 3},
			ArchiveFormat: sandbox.FakeArchiveFormat, LaunchSeq: 1, CaptureSeq: 1,
			ReadThrough: statelog.Unpack(stream, frozen.ReadThrough), Absorbs: frozen.Absorbs}); err != nil {
			t.Fatalf("%s's capture: %v", turn, err)
		}
	}
	endFire := func(turn string) {
		t.Helper()
		if _, err := k.log.End(k.ctx, executordomain.Call{}, executordomain.NewEnd{Handle: "swe", Turn: turn,
			ConversationKey: k.key, WorkKey: "wk-" + turn,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
			t.Fatalf("%s's end: %v", turn, err)
		}
	}

	// F10 READS F09 AND PARKS; f11 reads it too, beside f10, and ends.
	captureFire("f10", k.read("f10"))
	captureFire("f11", k.read("f11"))
	endFire("f11")
	// F12 READS THE SCHEDULE AFTER F11'S END, continues f11 and ends; f10,
	// answered, ends last of all.
	at12 := k.read("f12")
	if frozen := at12.frozen(); frozen == nil || frozen.Session == nil || frozen.Session.Turn != "f11" {
		t.Fatalf("the premise: f12's dispatch read %+v, want f11's session", frozen)
	}
	captureFire("f12", at12)
	endFire("f12")
	endFire("f10")

	at13 := k.read("f13")
	frozen := at13.frozen()
	if at13.why != "" || frozen == nil || frozen.Session == nil || frozen.Session.Turn != "f12" {
		t.Fatalf("the next fire's dispatch read %+v (%q), want f12's session, the newest in the schedule's "+
			"line, not f10's, which ended last", frozen, at13.why)
	}
	if endings := at13.endingsBlock(); !strings.HasPrefix(endings, "## How this schedule's earlier fires ended") ||
		!strings.Contains(endings, "### Fire f10") {
		t.Errorf("the next fire is told %q, want how f10 ended, in the schedule's words", endings)
	}
	if len(frozen.Siblings) != 1 || frozen.Siblings[0].Turn != "f10" ||
		!slices.Contains(frozen.Absorbs, "f12") || !slices.Contains(frozen.Absorbs, "f10") {
		t.Errorf("the next fire is offered %+v and hands out %v, want f10's session offered beside the head "+
			"and both handed out", frozen.Siblings, frozen.Absorbs)
	}
	basis := k.launcher("f13", at13).ProbeSession(k.ctx)
	if !basis.ContinuesBase() || basis.Base.Turn != "f12" || basis.SessionID != "s-f12" {
		t.Errorf("the next fire's first launch is answered %+v, want f12's session", basis)
	}
}

// EVERY FRESH FALLBACK IS TOLD THE FROZEN ENDINGS. A launch that cannot
// continue the session (a harness that cannot take it up, an object the store
// lost, a session no window can carry, a begin the log did not hold) starts on
// the turn's fresh brief, and a continued run carries that brief for its script
// to hand a session of its own: either way it is told how the earlier turns
// ended, as the dispatch rendered it.
//
// Mutation: hand a fallback any brief but the turn's fresh one, or leave the
// endings out of the brief a continued run carries, and a row goes red.
func TestEveryFreshFallbackIsToldTheFrozenEndings(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		context   int64
		ceiling   int
		spoil     func(k conversingLaunch)
		continues bool
	}{
		"its box cannot take the session up": {context: 42000, spoil: func(k conversingLaunch) {
			k.jobs.CarryWhy = "this box runs Claude Code 2.1.263"
		}},
		"its object is unreadable": {context: 42000, spoil: func(k conversingLaunch) { k.log.forget("b1") }},
		"no window can carry it":   {context: 150000, ceiling: 100000},
		"its begin was not held":   {context: 42000, spoil: func(k conversingLaunch) { k.log.holdNothing = true }},
		"it is continued":          {context: 42000, continues: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newConversingLaunch(t, tc.ceiling, 0)
			k.log.endedTurn("b1", "s-b1", "B1's transcript", tc.context)
			if tc.spoil != nil {
				tc.spoil(k)
			}
			read := k.read("t2")
			endings := read.endingsBlock()
			if !strings.Contains(endings, "### Turn b1") {
				t.Fatalf("the dispatch rendered %q, want b1's ending", endings)
			}
			l := k.launcher("t2", read)
			if _, err := k.launch(t, l, l.ProbeSession(k.ctx), endings); err != nil {
				t.Fatalf("the first launch: %v", err)
			}
			last := k.lastStarted(t)
			switch {
			case tc.continues && (last.Resume != "s-b1" || !strings.Contains(last.FreshBrief, endings)):
				t.Fatalf("a continued run started on %q carrying fresh brief %q, want b1's with the endings",
					last.Resume, last.FreshBrief)
			case !tc.continues && (last.Resume != "" || last.Brief != freshBrief(endings)):
				t.Fatalf("a fallback started on session %q with brief %q, want the turn's fresh brief, its "+
					"endings in it", last.Resume, last.Brief)
			}
		})
	}
}

// A CONVERSATION NO WINDOW CAN CARRY STARTS FRESH; ONE A WINDOW CAN IS
// CONTINUED. A first launch weighs the base's context (as its row recorded it)
// plus the continuing brief against the most room the seat's and the
// company's capped windows can leave it, each ceiling less its own turn's
// spend there: past that no window turning over ever makes room, so the run
// starts its own session on its fresh brief's floor; within it, the session is
// continued.
//
// Mutation: weigh the first launch's floor by anything but the base's context,
// or wait for a floor no window can meet, and a row goes red.
func TestAConversationNoWindowCanCarryStartsFresh(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		context   int64
		continues bool
	}{
		"past the smallest ceiling":   {context: 150000},
		"within the smallest ceiling": {context: 60000, continues: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newConversingLaunch(t, 100000, 0)
			k.log.endedTurn("b1", "s-b1", "B1's transcript", tc.context)
			read := k.read("t2")
			l := k.launcher("t2", read)
			decided, err := k.launch(t, l, l.ProbeSession(k.ctx), read.endingsBlock())
			if err != nil {
				t.Fatalf("the first launch: %v", err)
			}
			last := k.lastStarted(t)
			if continued := last.Resume == "s-b1"; continued != tc.continues || len(decided) != 1 ||
				decided[0].Continues != tc.continues {
				t.Fatalf("the first launch started session %q, deciding %+v; want continuing %v", last.Resume,
					decided, tc.continues)
			}
		})
	}
}

// AN ENDING LEFT OUT OF THE BRIEF IS NOT ABSORBED. Past the brief's bound it
// tells the newest ended turns whole and counts the rest; the first launch
// freezes, and records as its begin, only the turns told — so the turn's end,
// absorbing what its read handed out, leaves the untold ones for the next
// turn's brief.
//
// Mutation: freeze the whole read rather than the told part of it, and the
// end absorbs turns nobody was told.
func TestAnEndingLeftOutOfTheBriefIsNotAbsorbed(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	account := strings.Repeat("landed a fix. ", 4<<10/14)
	for i := range 8 {
		k.log.endingOnly(fmt.Sprintf("e%d", i), account)
	}
	k.log.endedTurn("b1", "s-b1", "B1's transcript", 42000)
	read := k.read("t2")
	frozen := read.frozen()
	if frozen == nil || !slices.Contains(frozen.Absorbs, "b1") || len(frozen.Absorbs) >= 9 {
		t.Fatalf("the dispatch froze %+v, want the head and only the endings its brief told", frozen)
	}
	if !sameTurns(frozen.Absorbs, read.told) {
		t.Fatalf("the read absorbs %v, want exactly the turns its brief told: %v", frozen.Absorbs, read.told)
	}
	left := slices.DeleteFunc([]string{"e0", "e1", "e2", "e3", "e4", "e5", "e6", "e7"}, func(turn string) bool {
		return slices.Contains(read.told, turn)
	})
	if len(left) == 0 || !strings.Contains(read.endingsBlock(), "are not shown here") {
		t.Fatalf("the brief told every ending (%v), so the case shows nothing", read.told)
	}
	l := k.launcher("t2", read)
	if _, err := k.launch(t, l, l.ProbeSession(k.ctx), read.endingsBlock()); err != nil {
		t.Fatalf("the first launch: %v", err)
	}
	if begins := k.log.begun("t2"); len(begins) != 1 || !sameTurns(begins[0].Absorbs, read.told) {
		t.Fatalf("the begin recorded %+v, want the told turns alone", begins)
	}
	// THE TURN CAPTURES AND ENDS: what it was told goes, what it was not stays.
	if _, err := k.log.Capture(k.ctx, executordomain.Call{}, executordomain.NewCapture{Handle: "swe",
		Turn: "t2", ConversationKey: "chat:D1", WorkKey: "wk-t2", Harness: "claude-code", SessionID: "s-t2",
		Object: objstore.Object{Key: objstore.KeyAt(time.Now()), Hash: objstore.Hash(strings.Repeat("e", 64)),
			Size: 3},
		ArchiveFormat: sandbox.FakeArchiveFormat, LaunchSeq: 1, CaptureSeq: 1}); err != nil {
		t.Fatalf("t2's capture: %v", err)
	}
	if _, err := k.log.End(k.ctx, executordomain.Call{}, executordomain.NewEnd{Handle: "swe", Turn: "t2",
		ConversationKey: "chat:D1", WorkKey: "wk-t2",
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
		t.Fatalf("t2's end: %v", err)
	}
	for _, turn := range left {
		if _, ok := k.log.row(turn); !ok {
			t.Errorf("t2's end absorbed %s, which its brief never told", turn)
		}
	}
	for _, turn := range read.told {
		if _, ok := k.log.row(turn); ok {
			t.Errorf("t2's end left %s, which its brief told", turn)
		}
	}
}

// sameTurns reports whether a and b name the same turns, in whatever order.
func sameTurns(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// THE SWITCH OFF CARRIES NOTHING BETWEEN TURNS, and still records every end.
// With `turn_engine.conversation_session.enabled: false` no head is read and no
// account rendered; the first launch freezes no read, records no begin and
// continues no session — yet the turn's end, its account rather than its
// session, is still recorded on the executor log: here by the frame ending a
// turn refused at the delegation cap and by the one ending a turn whose first
// launch was abandoned after its run was recorded.
//
// Mutation: read the head with the switch off, or gate a turn's end in its
// frame on the switch, and a check goes red.
func TestTheSwitchOffCarriesNothingBetweenTurns(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	k.c.Config.TurnEngine.ConversationSession.Enabled = org.Off()
	k.log.endedTurn("b1", "s-b1", "B1's transcript", 42000)
	read := k.read("t2")
	if read.why != sandbox.NoKeptSession || read.endingsBlock() != "" || read.frozen() != nil ||
		k.log.headReads() != 0 {
		t.Fatalf("with the switch off the dispatch read %+v (%d head reads), want nothing, said",
			read, k.log.headReads())
	}
	l := k.launcher("t2", read)
	if basis := l.ProbeSession(k.ctx); basis.ContinuesBase() || basis.Continues() {
		t.Fatalf("with the switch off the first launch is answered %+v, want no session", basis)
	}
	if _, err := k.launch(t, l, runner.SessionBasis{}, ""); err != nil {
		t.Fatalf("the first launch: %v", err)
	}
	pending := k.e.sandbox.Load().pending
	if run, _, err := pending.Get(k.ctx, "t2"); err != nil || run.Base != nil {
		t.Fatalf("the record froze %+v (%v), want no read", run.Base, err)
	}
	if begins := k.log.begun("t2"); len(begins) != 0 || k.lastStarted(t).Resume != "" {
		t.Fatalf("with the switch off the launch recorded begins %+v and continued %q", begins,
			k.lastStarted(t).Resume)
	}

	capped, cappedLog := loggingEngine(t)
	capped.Company().Config.TurnEngine.ConversationSession.Enabled = org.Off()
	rigRuns(t, capped, halfwayPlay)
	res, err := capped.runTurn(k.ctx, Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(), Depth: 2,
		ConversationKey: "chat:D1", Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})
	if err != nil || res.Suspended || res.Breach == nil || res.Breach.Kind != types.GuardDepthCap {
		t.Fatalf("runTurn = %+v, %v; want the turn refused at the delegation cap", res, err)
	}
	if ends := awaitEnds(t, cappedLog, "run-1", 1); len(ends) != 1 || ends[0].ConversationKey != "chat:D1" ||
		ends[0].Ending.Outcome != executorkeep.OutcomeFailed {
		t.Fatalf("with the switch off a turn refused at the delegation cap ended %+v, want its one end, failed",
			ends)
	}

	abandoned, abandonedLog := loggingEngine(t)
	abandoned.Company().Config.TurnEngine.ConversationSession.Enabled = org.Off()
	rig := rigRuns(t, abandoned, halfwayPlay)
	rig.runners["claude-code"].StartErr = errors.New("the box refused to start its job")
	if _, err := abandoned.runTurn(k.ctx, Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		ConversationKey: "chat:D1", Events: []*events.Event{taskWake("task-9", "ENG-9")},
	}); err == nil {
		t.Fatal("a turn whose job would not start ran")
	}
	if ends := awaitEnds(t, abandonedLog, "run-1", 1); len(ends) != 1 ||
		ends[0].Ending.Outcome != executorkeep.OutcomeFailed {
		t.Fatalf("with the switch off a turn whose first launch was abandoned ended %+v, want its one end, "+
			"failed", ends)
	}
}

// A CONVERSATION THAT CANNOT BE READ IS LESS CONTEXT, NOT A FAILED TURN. A
// failed head read (an unreachable data node, a copy the read ladder refuses)
// fails open: the turn is told nothing of earlier endings, its first launch
// freezes no read, records no begin and continues no session, and it launches
// on its fresh brief, the probe saying why it continued nothing.
//
// Mutation: fail or panic on a head that cannot be read, or freeze a read
// nobody made, and a check goes red.
func TestAnUnreadableConversationIsLessContextNotAFailedTurn(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	k.log.endedTurn("b1", "s-b1", "B1's transcript", 42000)
	k.log.headErr = errors.New("no data node answered the estate router")
	read := k.read("t2")
	if read.endingsBlock() != "" || read.frozen() != nil || !strings.Contains(read.why, "could not be read") ||
		!strings.Contains(read.why, "no data node answered") {
		t.Fatalf("a head read that failed left %+v, want nothing read, saying why", read)
	}
	l := k.launcher("t2", read)
	basis := l.ProbeSession(k.ctx)
	if n := basis.NotContinued; basis.ContinuesBase() || basis.Continues() || n == nil ||
		n.Loss != executorkeep.LossLogRefused || !strings.Contains(n.Detail, "could not be read") {
		t.Fatalf("the first launch is answered %+v, want no session, the failed read its reason", basis)
	}
	if _, err := k.launch(t, l, basis, read.endingsBlock()); err != nil {
		t.Fatalf("a turn whose conversation could not be read did not launch: %v", err)
	}
	pending := k.e.sandbox.Load().pending
	if run, _, err := pending.Get(k.ctx, "t2"); err != nil || run.Base != nil {
		t.Fatalf("the record froze %+v (%v), want no read", run.Base, err)
	}
	last := k.lastStarted(t)
	if begins := k.log.begun("t2"); len(begins) != 0 || last.Resume != "" || last.Brief != freshBrief("") {
		t.Fatalf("the launch recorded begins %+v and started session %q on brief %q, want none, on the "+
			"fresh brief", begins, last.Resume, last.Brief)
	}
}

// A TURN THAT NEVER LAUNCHED TELLS THE NEXT TURN HOW IT ENDED. A turn refused
// before its first round (at the delegation cap) ends in its own frame with no
// run, and its end is recorded on the executor log under its conversation,
// failed and naming the guard, so the next turn is told. A turn of no
// conversation refused the same way (a scheduled fire) leaves no row: no
// later turn would read it.
//
// Mutation: record an end only for a turn that launched, and the conversation's
// turn ends nowhere; record one for a turn of no conversation too, and that
// turn leaves a row.
func TestATurnThatNeverLaunchedTellsTheNextTurnHowItEnded(t *testing.T) {
	t.Parallel()
	e, spy := loggingEngine(t)
	rigRuns(t, e, halfwayPlay)
	res, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(), Depth: 2,
		ConversationKey: "chat:D1", Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})
	if err != nil || res.Suspended || res.Breach == nil || res.Breach.Kind != types.GuardDepthCap {
		t.Fatalf("runTurn = %+v, %v; want the turn refused at the delegation cap", res, err)
	}
	ends := awaitEnds(t, spy, "run-1", 1)
	if len(ends) != 1 {
		t.Fatalf("recorded %d ends of the turn, want 1", len(ends))
	}
	if end := ends[0]; end.ConversationKey != "chat:D1" || end.Ending.Outcome != executorkeep.OutcomeFailed ||
		!strings.Contains(end.Ending.Failure, string(types.GuardDepthCap)) {
		t.Fatalf("the end is %+v, want the conversation's turn failed at the delegation cap", end)
	}

	keyless, keylessLog := loggingEngine(t)
	rigRuns(t, keyless, halfwayPlay)
	res, err = keyless.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-2", RunID: "run-2", WorkSince: time.Now().UTC(), Depth: 2,
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})
	if err != nil || res.Suspended || res.Breach == nil || res.Breach.Kind != types.GuardDepthCap {
		t.Fatalf("runTurn = %+v, %v; want the turn of no conversation refused at the delegation cap", res, err)
	}
	if ends := awaitEnds(t, keylessLog, "run-2", 0); len(ends) != 0 {
		t.Fatalf("a turn of no conversation refused at the delegation cap recorded ends %+v, want none", ends)
	}
}

// AN ABANDONED FIRST LAUNCH ENDS ITS TURN ON THE LOG. A first launch whose job
// would not start after its run's record was written abandons that record, so
// no run ending owes the turn's end: the frame ending the turn records it
// (failed, saying the launch was abandoned, redacted since the error can quote
// a box), which lifts the begin's hold and tells the next turn how this ended.
//
// Mutation: record an abandoned launch's end only where a stop abandoned it,
// and the turn ends nowhere. (Redacting the launch's own error is
// [TestTheEndCarriesTheTurnsOwnDecisionAndBreach]'s: every path to the log
// redacts the failure again.)
func TestAnAbandonedFirstLaunchEndsItsTurnOnTheLog(t *testing.T) {
	t.Parallel()
	e, spy := loggingEngine(t)
	rig := rigRuns(t, e, halfwayPlay)
	rig.runners["claude-code"].StartErr = errors.New("the box refused to start its job: " + leakedToken)
	if _, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		ConversationKey: "chat:D1", Events: []*events.Event{taskWake("task-9", "ENG-9")},
	}); err == nil {
		t.Fatal("a turn whose job would not start ran")
	}
	ends := awaitEnds(t, spy, "run-1", 1)
	if len(ends) != 1 {
		t.Fatalf("recorded %d ends of the turn, want 1", len(ends))
	}
	failure := ends[0].Ending.Failure
	if ends[0].Ending.Outcome != executorkeep.OutcomeFailed ||
		!strings.Contains(failure, "abandoned after its run was recorded") ||
		strings.Contains(failure, leakedToken) {
		t.Fatalf("the end is %+v, want the turn failed on its abandoned launch, redacted", ends[0].Ending)
	}
}

// AN ENDING TELLS THE NEXT TURN AN UNKEPT CAPTURE ONLY WHERE IT IS NEWER THAN
// THE ROW'S PLACE. The end names the turn's newest capture unkept where the
// run's record says so, and the log decides on the row's own place: a capture
// of that very attempt that the log took before the end (handed on before its
// taker's lease window closed, settled refused by the node that waited on it)
// is the row's own, the session the next turn continues, so the head's account
// must not call it lost. A turn whose older capture the seat's budget released, and so
// names none, tells the unkept one, and why.
//
// Mutation: tell the ending's unkept capture as the row holds it, and the head
// is told its session was not kept.
func TestAnEndingTellsTheNextTurnAnUnkeptCaptureOnlyWhereItIsNewerThanTheRowsPlace(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	unkept := executorkeep.Unkept{Loss: executorkeep.LossStoreRefused, LaunchSeq: 1, CaptureSeq: 2, Reason: "its taker node-a stopped before it was kept"}
	headUnkept, releasedUnkept := unkept, unkept
	head := executordomain.Session{Handle: "swe", Turn: "t-head", ConversationKey: "chat:D1",
		Object: objstore.Object{Key: objstore.KeyAt(at), Size: 1}, LaunchSeq: 1, CaptureSeq: 2,
		CapturedAt: at, EndedAt: at.Add(time.Minute),
		Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeLost, Unkept: &headUnkept}}
	released := executordomain.Session{Handle: "swe", Turn: "t-released", ConversationKey: "chat:D1",
		LaunchSeq: 1, CaptureSeq: 1, CapturedAt: at, EndedAt: at.Add(2 * time.Minute),
		Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeLost, WentOn: true,
			Unkept: &releasedUnkept}}

	if told := turnEndingOf(head).Unkept; told != "" {
		t.Errorf("the head whose own capture its end named unkept is told %q, want nothing", told)
	}
	if told := turnEndingOf(released).Unkept; told != unkept.Reason {
		t.Errorf("the turn whose older capture its budget released is told %q, want %q", told, unkept.Reason)
	}
	const notKept = "Its newest session was not kept"
	if block, _ := conversationEndings(executordomain.Head{Session: &head}, "swe", false,
		provenance.NewBoundary()); strings.Contains(block, notKept) {
		t.Errorf("the next turn is told its head's session was not kept:\n%s", block)
	}
	if block, _ := conversationEndings(executordomain.Head{Endings: []executordomain.Session{released}}, "swe",
		false, provenance.NewBoundary()); !strings.Contains(block, notKept) {
		t.Errorf("the next turn is not told the released turn's newest session was not kept:\n%s", block)
	}
}

// unmeasuredFleet is the fleet's time no beat has measured: this node's own
// clock, which a run store built here judges a row's hold on.
func unmeasuredFleet() fleettime.Clock { return fleettime.New(time.Now, nil) }

// A TURN'S ENDING IS TOLD WITH EVERY SURFACE ITS REPLY WAS OWED ON, as the
// session row holds them.
//
// Mutation: leave DeliveredAlso off the told ending, and this goes red.
func TestATurnsEndingIsToldWithEverySurfaceItOwed(t *testing.T) {
	t.Parallel()
	told := turnEndingOf(executordomain.Session{Turn: "t-1", Ending: &executorkeep.Ending{
		Outcome: executorkeep.OutcomeCompleted, DeliveredTo: "slack", DeliveredAlso: []string{"jira"}}})
	if told.DeliveredTo != "slack" || !slices.Equal(told.DeliveredAlso, []string{"jira"}) {
		t.Errorf("the ending is told owing %q and %v, want slack and jira", told.DeliveredTo, told.DeliveredAlso)
	}
}
