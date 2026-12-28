package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// changeHost is Gitlet as a collection asks it about a run's branches: live
// changes by branch, an open that lands one (numbered from 7) unless its branch
// heads one, and a read by object id answering one commit's subject, every
// question recorded. Set to answer opens together, it holds each until that
// many are asked at once ([changeHost.meet]). Given push rows, it answers the
// push record's read with them, one page at firstPageAt; given a refusal, it
// answers every open with it, landing nothing.
type changeHost struct {
	mu       sync.Mutex
	heads    map[pushKey]gitlet.BranchChange
	next     int64
	subject  string
	pushes   []gitlet.PushRow
	refused  error
	reads    []gitlet.ReadQuery
	writes   []gitlet.ChangeProposal
	gits     []gitlet.GitQuery
	together int
	arrived  int
	met      chan struct{}
}

func newChangeHost() *changeHost {
	return &changeHost{heads: map[pushKey]gitlet.BranchChange{}, next: 7, subject: "Retry the upload once"}
}

func (h *changeHost) Read(_ context.Context, q gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads = append(h.reads, q)
	switch {
	case q.Kind == gitlet.ReadRunPushes && q.RunPushes != nil:
		return gitlet.ReadAnswer{Pushes: h.pushes, Position: firstPageAt, Level: q.Fresh.Level}, nil
	case q.Kind != gitlet.ReadBranchChanges || q.BranchChanges == nil:
		return gitlet.ReadAnswer{}, fmt.Errorf("%w: a collection read kind %s", gitlet.ErrInvalid, q.Kind)
	}
	out := gitlet.ReadAnswer{Position: firstPageAt, Level: q.Fresh.Level}
	for _, repo := range q.BranchChanges.Repos {
		for _, ref := range repo.Refs {
			if bc, ok := h.heads[pushKey{repo: repo.RepoID, ref: ref}]; ok {
				bc.RepoID = repo.RepoID
				out.BranchChanges = append(out.BranchChanges, bc)
			}
		}
	}
	return out, nil
}

// pushRecordAt is where the cases' push records were read: their one barrier,
// which every read of the run's changes is floored at.
var pushRecordAt = statelog.Position{Stream: topics.CodeLogStream, Generation: 1, Seq: 85}

// recordOf is pushed as a push record read at pushRecordAt.
func recordOf(pushed []sandbox.PushedRef) sandbox.PushRecord {
	return sandbox.PushRecord{Refs: pushed, At: pushRecordAt.String()}
}

// atTheRecord reports whether q was read at session floored at the push
// record's position — no barrier of its own.
func atTheRecord(q gitlet.ReadQuery) bool {
	return q.Fresh.Level == statelog.ReadSession && q.Fresh.Floor(topics.CodeLogStream) == pushRecordAt
}

func (h *changeHost) Change(ctx context.Context, p gitlet.ChangeProposal) (gitlet.ChangeResult, error) {
	if err := h.meet(ctx); err != nil {
		return gitlet.ChangeResult{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.writes = append(h.writes, p)
	if h.refused != nil {
		return gitlet.ChangeResult{}, h.refused
	}
	o := p.Open
	key := pushKey{repo: o.RepoID, ref: o.SourceRef}
	if live, ok := h.heads[key]; ok {
		return gitlet.ChangeResult{Refusal: gitlet.ChangeRefusalChangeExists,
			Detail: fmt.Sprintf("%s already heads change %d", o.SourceRef, live.Number)}, nil
	}
	h.heads[key] = gitlet.BranchChange{Ref: o.SourceRef, ChangeID: o.ChangeID, Number: h.next}
	h.next++
	return gitlet.ChangeResult{Outcome: statelog.OutcomeApplied, ChangeID: o.ChangeID, Number: h.next - 1,
		Version: 1, Position: firstPageAt}, nil
}

func (h *changeHost) GitRead(_ context.Context, q gitlet.GitQuery) (gitlet.GitAnswer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gits = append(h.gits, q)
	return gitlet.GitAnswer{Kind: q.Kind, RepoID: q.RepoID, Log: &gitlet.LogAnswer{
		Commits: []gitlet.LogCommit{{OID: q.Log.Rev, Subject: h.subject}}}}, nil
}

// meet holds an open, where the host is set to answer opens together, until
// that many have arrived — or ctx ends, answered as the write's failure.
func (h *changeHost) meet(ctx context.Context) error {
	h.mu.Lock()
	if h.together == 0 {
		h.mu.Unlock()
		return nil
	}
	if h.arrived++; h.arrived == h.together {
		close(h.met)
	}
	met := h.met
	h.mu.Unlock()
	select {
	case <-met:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// asked is what the host was asked, copied under its lock.
func (h *changeHost) asked() ([]gitlet.ReadQuery, []gitlet.ChangeProposal, []gitlet.GitQuery) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reads), slices.Clone(h.writes), slices.Clone(h.gits)
}

// openingRun is pushedRun asking to open a change from web's branch into
// main, charged to a native task, its launch begun at an instant of its own.
func openingRun() sandbox.PendingRun {
	run := pushedRun()
	run.Repos[0].Open = &sandbox.OpenChange{Target: "refs/heads/main"}
	run.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: "0190d8f0-5555-7000-8000-0123456789ab",
		Key: "ENG-42", Project: "ENG"}
	run.Launch.StartedAt = time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	return run
}

// A RUN OPENS ITS CHANGE ONCE, AT ITS COLLECTION (M4-decisions D33): as the
// seat it ran for, from its branch into the launch's target, titled by the
// delivered commit's subject, carrying its work item, turn and run, decided at
// or past the read that found the branch heading none, under a step of the
// launch's own operation — so a collection asked again opens nothing twice and
// names the change as its own — and the ref it opened from names it. A
// collection not asked to open opens nothing; a run that pushed nothing is told so.
//
// Mutation: mint the open's operation at the collection (a fresh id each
// time) — the second collection names the first's change as not this run's, red.
func TestARunOpensItsChangeOnceAtCollect(t *testing.T) {
	t.Parallel()
	run := openingRun()
	branch := "refs/heads/seats/swe/ENG-42"
	pushed := []sandbox.PushedRef{{Repo: "web", Ref: branch, Old: gitlet.ZeroOID, New: oidOf("1"), Pushes: 2}}
	host := newChangeHost()

	named, opened, err := readerOf(host).Changes(t.Context(), run, recordOf(pushed), true)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	want := []sandbox.OpenedChange{{Repo: "web", Branch: "seats/swe/ENG-42", Change: "web!7", Opened: true}}
	if !reflect.DeepEqual(opened, want) {
		t.Fatalf("what became of the run's ask: %+v, want %+v", opened, want)
	}
	if len(named) != 1 || named[0].Change != "web!7" {
		t.Fatalf("the ref the change was opened from is %+v, want it naming web!7", named)
	}
	reads, writes, gits := host.asked()
	if len(reads) != 1 || !atTheRecord(reads[0]) {
		t.Fatalf("the collection read %+v, want one read of web's branches at session at its push record's %s",
			reads, pushRecordAt)
	}
	if len(gits) != 1 || gits[0].Log == nil || gits[0].Log.Rev != oidOf("1") || gits[0].Asker.Seat != "swe" {
		t.Fatalf("the collection titled the change by %+v, want one read of the delivered commit as swe", gits)
	}
	op := openOpID(run, runWebID)
	wantOpen := gitlet.ChangeProposal{OpID: op, Asker: gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "swe"},
		Seen: firstPageAt, WrittenFor: types.ForTurn(nil),
		Open: &gitlet.ChangeOpen{RepoID: runWebID, ChangeID: gitlet.OpenChangeID(op),
			SourceRef: branch, TargetRef: "refs/heads/main", Title: "Retry the upload once",
			WorkItem: run.WorkItem, TurnID: "t1", RunID: runLaunch}}
	if len(writes) != 1 || !reflect.DeepEqual(writes[0], wantOpen) {
		t.Fatalf("the collection asked %+v, want ONE open %+v", writes, wantOpen)
	}
	if err := statelog.CheckCallerOpID(op); err != nil {
		t.Fatalf("the open's operation %q is no operation id the engine accepts: %v", op, err)
	}

	// THE SAME COLLECTION ASKED AGAIN, on this node or another, opens
	// nothing twice: the branch heads the change this launch opened.
	_, again, err := readerOf(host).Changes(t.Context(), run, recordOf(pushed), true)
	if err != nil || !reflect.DeepEqual(again, want) {
		t.Fatalf("the collection asked again: %+v, %v; want %+v", again, err, want)
	}
	if _, writes, _ := host.asked(); len(writes) != 1 {
		t.Fatalf("the collection asked again wrote %d opens, want the first alone", len(writes))
	}

	// ANOTHER LAUNCH of the turn's run is another operation: it names the
	// change the first opened as one its branch already headed.
	relaunched := run
	relaunched.LaunchID = "0190d8f0-0000-7000-8000-0000000000f2"
	if _, other, err := readerOf(host).Changes(t.Context(), relaunched, recordOf(pushed), true); err != nil ||
		len(other) != 1 || other[0].Opened || other[0].Change != "web!7" {
		t.Fatalf("a relaunch's collection: %+v, %v; want web!7 named as the branch's, not opened", other, err)
	}

	// NOT ASKED TO OPEN — a run that did not finish — it opens nothing.
	quiet := newChangeHost()
	if _, none, err := readerOf(quiet).Changes(t.Context(), run, recordOf(pushed), false); err != nil || none != nil {
		t.Fatalf("a collection not asked to open answered %+v, %v", none, err)
	}
	if _, writes, _ := quiet.asked(); len(writes) != 0 {
		t.Fatalf("a collection not asked to open wrote %+v", writes)
	}

	// A RUN THAT PUSHED NOTHING TO ITS BRANCH proposes nothing.
	idle := newChangeHost()
	_, unopened, err := readerOf(idle).Changes(t.Context(), run, recordOf(nil), true)
	if err != nil || len(unopened) != 1 || unopened[0].Change != "" ||
		!strings.Contains(unopened[0].Unopened, "pushed nothing") {
		t.Fatalf("a run that pushed nothing: %+v, %v; want it told no change was opened", unopened, err)
	}
	if _, writes, _ := idle.asked(); len(writes) != 0 {
		t.Fatalf("a run that pushed nothing asked to open %+v", writes)
	}
}

// A RUN'S OPEN IS HELD TO WHOEVER WOKE ITS TURN (M4-decisions D30, U40 (a)):
// a run whose turn a colleague seat woke (sandbox.PendingRun.CodeCeiling, which
// every push of the run is held to) asks its open under that colleague as the
// ceiling, as the turn's code_open_change would, so the committer judges it
// from its own chart, never the launch's resolution. A run no colleague bounds
// asks it for its seat alone.
//
// Mutation: leave the ceiling off the open (openOne) — the colleague's run
// asks its open as the seat alone, red.
func TestARunsOpenIsHeldToWhoeverWokeItsTurn(t *testing.T) {
	t.Parallel()
	branch := "refs/heads/seats/swe/ENG-42"
	pushed := []sandbox.PushedRef{{Repo: "web", Ref: branch, Old: gitlet.ZeroOID, New: oidOf("1"), Pushes: 1}}
	for _, tc := range []struct {
		name, colleague string
		want            *gitlet.WriteCeiling
	}{
		{"a meet's call", "designer", &gitlet.WriteCeiling{Kind: gitlet.WriteCeilingSeat, Seat: "designer"}},
		{"nobody's ask", "", nil},
	} {
		run := openingRun()
		run.CodeCeiling = tc.colleague
		host := newChangeHost()
		if _, opened, err := readerOf(host).Changes(t.Context(), run, recordOf(pushed), true); err != nil ||
			len(opened) != 1 || !opened[0].Opened {
			t.Fatalf("%s: the collection answered %+v, %v; want its change opened", tc.name, opened, err)
		}
		_, writes, _ := host.asked()
		if len(writes) != 1 {
			t.Fatalf("%s: the collection asked %+v, want one open", tc.name, writes)
		}
		if got := writes[0].Ceiling; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the open was asked for %+v, want %+v", tc.name, got, tc.want)
		}
		if got := writes[0].Asker; got != (gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "swe"}) {
			t.Errorf("%s: the open was asked by %+v, want the run's seat", tc.name, got)
		}
	}
}

// A RUN'S OPEN IS MADE FOR WHOM ITS TURN WORKS FOR (ADR-0109): the open is the
// launching turn's write made late, so it carries the row's
// sandbox.PendingRun.CodeWorkingFor (a colleague's seat, a person's, a
// credential with its apps), and nobody, stated, where the run works for its
// seat or its row predates the field. A credential's is asked under the
// ceiling of nobody, as the turn's own code writes for it are: it pushes
// nowhere itself, so its run opens only the seat's own work.
//
// Mutations: the open stating nobody whatever the row carries — every row but
// nobody's, red; a credential's open under no ceiling — its row, red.
func TestARunsOpenIsMadeForWhomItsTurnWorksFor(t *testing.T) {
	t.Parallel()
	branch := "refs/heads/seats/swe/ENG-42"
	pushed := []sandbox.PushedRef{{Repo: "web", Ref: branch, Old: gitlet.ZeroOID, New: oidOf("1"), Pushes: 1}}
	for _, tc := range []struct {
		name    string
		ceiling string
		carrier *types.WorkingFor
		asked   *gitlet.WriteCeiling
	}{
		{"a meet's call", "designer", &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "designer"},
			&gitlet.WriteCeiling{Kind: gitlet.WriteCeilingSeat, Seat: "designer"}},
		{"a person's ask", "", &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder"}, nil},
		{"a credential's write", "", &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci",
			Apps: []iam.Grant{iam.GrantWorklet, iam.GrantGitlet}}, &gitlet.WriteCeiling{Kind: gitlet.WriteCeilingNobody}},
		{"nobody's ask, or a row from before the carrier", "", nil, nil},
	} {
		run := openingRun()
		run.CodeCeiling, run.CodeWorkingFor = tc.ceiling, tc.carrier
		host := newChangeHost()
		if _, opened, err := readerOf(host).Changes(t.Context(), run, recordOf(pushed), true); err != nil ||
			len(opened) != 1 || !opened[0].Opened {
			t.Fatalf("%s: the collection answered %+v, %v; want its change opened", tc.name, opened, err)
		}
		_, writes, _ := host.asked()
		if len(writes) != 1 {
			t.Fatalf("%s: the collection asked %+v, want one open", tc.name, writes)
		}
		if got := writes[0].WrittenFor; !got.Stated() || !reflect.DeepEqual(got.Carrier(), tc.carrier) {
			t.Errorf("%s: the open was made for %+v (stated %v), want %+v", tc.name, got.Carrier(), got.Stated(),
				tc.carrier)
		}
		if got := writes[0].Ceiling; !reflect.DeepEqual(got, tc.asked) {
			t.Errorf("%s: the open was asked under %+v, want %+v", tc.name, got, tc.asked)
		}
	}
}

// refusedUnread is the open as every committer of the repository refused it
// mid-roll: each runs an older build, which does not declare whom a write is
// made for, so each ran nothing, and the walk found no node to run it.
func refusedUnread() error {
	return &estate.ErrUnknownKeys{Op: "code.change", Keys: []string{"args.written_for"},
		Nodes: []string{"node-b", "node-c"}, Unserved: &estate.ErrUnserved{
			Detail: "node-b: its build does not declare args.written_for, so it ran nothing; node-c: its " +
				"build does not declare args.written_for, so it ran nothing"}}
}

// refusedUnserved is the open as every committer of the repository answered
// that it could not take it — its copy of the code log out of service, or
// behind — so each ran nothing, and the walk found no node to run it, for a
// reason that names no build.
func refusedUnserved() error {
	return &estate.ErrUnserved{Detail: "node-b: its copy of code is out of service; node-c: its copy of code " +
		"is behind"}
}

// refusedInvalid is the open as the repository's committer refused it as no
// proposal it can decide, on its own chart, which has moved since the run's
// checkout: the person's seat the open is made for is one it no longer places.
func refusedInvalid() error {
	return fmt.Errorf("%w: written_for: this node's chart does not place seat pat, so a write made for it is "+
		"held as a colleague's, which carries that seat's ceiling, and this one carries none",
		gitlet.ErrInvalidProposal)
}

// unreadReport is what a run's report says of an open no node could read,
// after the repository and the branch it names; unservedReport of one no
// committer could take for any other reason; and invalidReport of one the
// committer refused as no proposal it can decide (refusedInvalid).
const (
	unreadReport = "the node that answered runs a build that cannot read the request, so nothing of the " +
		"open ran; the commits the run pushed are kept, and the change is the seat's to open again with " +
		"code_open_change, which a node of this build answers"
	unservedReport = "no Gitlet node could take it, so nothing of the open ran; the commits the run pushed are " +
		"kept, and the change is the seat's to open again with code_open_change"
	invalidReport = "Gitlet refused it as no proposal it can decide (written_for: this node's chart does not " +
		"place seat pat, so a write made for it is held as a colleague's, which carries that seat's ceiling, " +
		"and this one carries none), so nothing of the open ran; the commits the run pushed are kept"
)

// reportSpy resumes a collected run as a turn would, keeping the report each
// resume handed it.
type reportSpy struct {
	mu      sync.Mutex
	reports []string
}

func (s *reportSpy) Resume(_ context.Context, req sandbox.ResumeRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reports = append(s.reports, req.Answer)
	return nil
}

func (s *reportSpy) resumed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reports)
}

// collectFinished launches run, finishes its job having succeeded and
// collects it through a coordinator reading Gitlet through host as this
// engine's collection does ([runPushes]), answering every report the run's
// turn was resumed with.
func collectFinished(t *testing.T, host pushReader, run sandbox.PendingRun) []string {
	t.Helper()
	ctx := t.Context()
	store := sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet)
	provider, runner := sandbox.NewFakeProvider(), sandbox.NewFakeRunner("claude-code")
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider},
		Runners:   map[string]sandbox.Runner{"claude-code": runner},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	spy := &reportSpy{}
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet:  sandboxtest.Fleet(nil),
		Pushes: readerOf(host), Answers: testAnswers(), Audience: noAudience{},
		Queue: discardQueue{}, Pending: store, Manager: manager, Resume: spy,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(coordinator.Stop)
	box, err := provider.Create(ctx, sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	launched, err := store.BeginLaunch(ctx, run, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := store.AttachSandbox(ctx, run.TurnID, sandbox.BoxRef{SandboxID: box.ID(), CommandID: "cmd-1",
		Harness: "claude-code"}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	if suspended, err := store.MarkSuspended(ctx, run.TurnID, sandbox.Suspension{Launch: sandboxtest.JobOf(t, store, run.TurnID),
		State: json.RawMessage(
			`{"version":4,"iteration":1}`)}); err != nil || !suspended {
		t.Fatalf("MarkSuspended = %v, %v", suspended, err)
	}
	runner.Finish(sandbox.Result{Success: true, Text: "fixed the flake"})
	done := types.ExecutorFinished{TurnID: run.TurnID, LaunchID: launched.LaunchID, AgentHandle: run.AgentHandle,
		Agent: run.AgentID, RoleName: run.Role, SandboxID: box.ID(), Harness: "claude-code"}
	if err := coordinator.OnCompleted(ctx, done, events.New(done, events.TraceContext{})); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	return spy.resumed()
}

// A RUN'S OPEN THAT RAN NOWHERE COMES BACK NOT OPENED, ASKED ONCE, its report
// naming why (ADR-0109's roll windows): the walk found no committer to run it,
// none gone silent — mid-roll every committer's build refused it unread, or at
// any time each could not take it. The collection holds the run's seat, so it
// does not wait: the turn resumes at once, its report saying the change was not
// opened and why, nothing ran, the commits are kept and the seat may open it
// again with code_open_change — never that whether it opened is unknown, which
// sends the seat looking for a change no node made.
//
// Mutations: give either walk the unknown outcome's words (ranNowhere false)
// — its row's report says unknown, red; ask the open again where either walk
// ran nowhere — its row's two opens, red.
func TestARunsOpenThatRanNowhereComesBackNotOpenedAskedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refused error
		report  string
	}{
		{"no committer's build could read it", refusedUnread(), unreadReport},
		{"no committer could take it", refusedUnserved(), unservedReport},
	} {
		run := openingRun()
		run.Harness, run.AgentID, run.Role, run.CodeFloor = "claude-code", chargeAgent, "SWE", runLaunchAt.String()
		run.CodeWorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder"}
		host := newChangeHost()
		host.pushes = []gitlet.PushRow{
			pushRow("p1", runWebID, cmdOK("refs/heads/seats/swe/ENG-42", gitlet.ZeroOID, oidOf("1")))}
		host.refused = tc.refused

		reports := collectFinished(t, host, run)
		if len(reports) != 1 {
			t.Fatalf("%s: the run's turn was resumed %d times, want once, at its collection", tc.name, len(reports))
		}
		want := "Changes on Gitlet (opened at the run's collection):\n" +
			"- web: no change opened from seats/swe/ENG-42 — " + tc.report
		if !strings.Contains(reports[0], want) || strings.Contains(reports[0], "whether it opened is unknown") {
			t.Errorf("%s: the resumed turn's report reads:\n%s\nwant it to say of its open:\n%s", tc.name, reports[0],
				want)
		}
		_, writes, _ := host.asked()
		if len(writes) != 1 {
			t.Fatalf("%s: the collection asked %d opens, want the one that ran nowhere, asked once", tc.name,
				len(writes))
		}
		if got := writes[0].WrittenFor; !got.Stated() || !reflect.DeepEqual(got.Carrier(), run.CodeWorkingFor) {
			t.Errorf("%s: the open was made for %+v, want whom its turn works for", tc.name, got.Carrier())
		}
	}
}

// ONLY AN OPEN THAT RAN NOWHERE SAYS SO, AND WHY, however its answer is wrapped:
// a walk with no committer gone silent names the build that could not read the
// open, or else that no Gitlet node could take it; a committer's refusal as no
// proposal it can decide is as definite, in its own words. Anything that may
// have run says whether it opened is unknown, so the seat looks before opening
// again: a committer never heard from (a refusal after it included), a silent
// walk, an answer this build could not read, a caller's own failure. Each open
// asked once.
//
// Mutations: each misreading [ranNowhere] could make — definite words for an
// open that may have run, a walk or refusal given other words, a refusal read
// as definite behind a silent committer — turns its rows red.
func TestARunsOpenSaysItRanNowhereOnlyWhereTheEstateSaysSo(t *testing.T) {
	t.Parallel()
	branch := "refs/heads/seats/swe/ENG-42"
	pushed := []sandbox.PushedRef{{Repo: "web", Ref: branch, Old: gitlet.ZeroOID, New: oidOf("1"), Pushes: 1}}
	for _, tc := range []struct {
		name   string
		err    error
		report string // what the report says of the open, or "" for the failure's own words
	}{
		{"every committer's build refused it unread", refusedUnread(), unreadReport},
		{"that refusal, wrapped", fmt.Errorf("estate: ask the committer: %w", refusedUnread()), unreadReport},
		{"no committer could take it", refusedUnserved(), unservedReport},
		{"that walk, wrapped", fmt.Errorf("estate: ask the committer: %w", refusedUnserved()), unservedReport},
		{"the committer refused it as no proposal it can decide", refusedInvalid(), invalidReport},
		{"the committer's refusal, wrapped", fmt.Errorf("estate: code.change: %w", refusedInvalid()), invalidReport},
		{"a committer never heard from, whatever refused the open after it", fmt.Errorf(
			"%w (code.change, asked of node-b): %w", estate.ErrOutcomeUnknown, refusedInvalid()), ""},
		{"a committer never heard from", fmt.Errorf("%w (code.change, asked of node-b)", estate.ErrOutcomeUnknown),
			""},
		{"a committer never heard from, whatever else stopped the walk", fmt.Errorf(
			"%w (code.change, asked of node-b): %w", estate.ErrOutcomeUnknown, refusedUnserved()), ""},
		{"a walk in which a committer went silent", &estate.ErrUnknownKeys{Op: "code.change",
			Keys: []string{"args.written_for"}, Nodes: []string{"node-b"}, Unserved: &estate.ErrUnserved{
				NodeSilent: true, Detail: "node-b: its build does not declare args.written_for, so it ran " +
					"nothing; node-c: no answer"}}, ""},
		{"a walk in which a committer went silent and none refused it unread", &estate.ErrUnserved{
			NodeSilent: true, Detail: "node-b: its copy of code is out of service; node-c: no answer"}, ""},
		{"an answer this node's build could not read", &estate.ErrUnknownKeys{Op: "code.change",
			Keys: []string{"result.landed_as"}, Nodes: []string{"node-b"}, Answer: true}, ""},
		{"the caller's own deadline", fmt.Errorf("estate: code.change: %w", context.DeadlineExceeded), ""},
	} {
		host := newChangeHost()
		host.refused = tc.err
		_, opened, err := readerOf(host).Changes(t.Context(), openingRun(), recordOf(pushed), true)
		if err != nil || len(opened) != 1 {
			t.Fatalf("%s: Changes = %+v, %v; want the ask answered", tc.name, opened, err)
		}
		want := tc.report
		if want == "" {
			want = fmt.Sprintf("asking Gitlet to open it failed (%v), so whether it opened is unknown", tc.err)
		}
		if got := opened[0]; got.Opened || got.Change != "" || got.Unopened != want {
			t.Errorf("%s: what became of the ask is %+v, want it unopened saying:\n%s", tc.name, got, want)
		}
		if _, writes, _ := host.asked(); len(writes) != 1 {
			t.Errorf("%s: the collection asked %d opens, want one", tc.name, len(writes))
		}
	}
}

// A RUN'S CHANGE IS TITLED WHATEVER ITS BRANCH IS NAMED: a run that delivered
// a commit with no subject asks the open titled by its branch's name, made a
// title as a push's change is (gitlet.DeliveredTitle) — and a branch git accepts
// may hold U+0085, a C1 control character an open refuses in a title as a
// line break — so the ask is never left unopened for a title nobody wrote.
//
// Mutation: title it by the branch's name raw — the open carries U+0085, red.
func TestARunsChangeIsTitledWhateverItsBranchIsNamed(t *testing.T) {
	t.Parallel()
	run := openingRun()
	run.Repos[0].Branch = "seats/swe/a\u0085b"
	branch := "refs/heads/" + run.Repos[0].Branch
	host := newChangeHost()
	host.subject = ""
	pushed := []sandbox.PushedRef{{Repo: "web", Ref: branch, Old: gitlet.ZeroOID, New: oidOf("1"), Pushes: 1}}
	if _, opened, err := readerOf(host).Changes(t.Context(), run, recordOf(pushed), true); err != nil || len(opened) != 1 ||
		!opened[0].Opened {
		t.Fatalf("a run that delivered a commit with no subject to a branch holding U+0085: %+v, %v", opened, err)
	}
	_, writes, _ := host.asked()
	if len(writes) != 1 || writes[0].Open == nil {
		t.Fatalf("the collection asked %+v, want one open", writes)
	}
	if title := writes[0].Open.Title; title != "seats/swe/a b" || gitlet.TitleProblem(title) != "" {
		t.Fatalf("the open is titled %q, want its branch's name made a title, %q", title, "seats/swe/a b")
	}
}

// A RUN'S ASKS ARE OPENED AT ONCE: each ask is its own repository's, under its
// own operation and decided by that repository's committer, so a collection
// asks every open together and waits for its slowest — never for the sum of
// writes that may each wait for their record to apply while the run's seat is
// held — and each ref it delivered names the change opened from it.
//
// Mutation: open the asks one after another — the first open waits for a
// second that never comes until the case's deadline, unopened, red.
func TestARunsAsksAreOpenedAtOnce(t *testing.T) {
	t.Parallel()
	run := openingRun()
	run.Repos[2].Open = &sandbox.OpenChange{Target: "refs/heads/main", Title: "Fix the api"}
	branch := "refs/heads/seats/swe/ENG-42"
	pushed := []sandbox.PushedRef{
		{Repo: "web", Ref: branch, Old: gitlet.ZeroOID, New: oidOf("1"), Pushes: 1},
		{Repo: "api", Ref: branch, Old: gitlet.ZeroOID, New: oidOf("2"), Pushes: 1},
	}
	host := newChangeHost()
	host.together, host.met = 2, make(chan struct{})
	// THE DEADLINE IS ONLY EVER REACHED BY OPENS ASKED ONE AFTER ANOTHER,
	// whose first waits for a second that is not asked until it answers: asked
	// together, both are answered as soon as both have arrived.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	named, opened, err := readerOf(host).Changes(ctx, run, recordOf(pushed), true)
	if err != nil || len(opened) != 2 {
		t.Fatalf("Changes = %+v, %v; want both asks answered", opened, err)
	}
	for i, repo := range []string{"web", "api"} {
		if o := opened[i]; o.Repo != repo || !o.Opened || !strings.HasPrefix(o.Change, repo+"!") ||
			named[i].Change != o.Change {
			t.Errorf("%s's ask: %+v, its ref %+v; want a change of %s opened and its ref naming it", repo, o,
				named[i], repo)
		}
	}
	if _, writes, _ := host.asked(); len(writes) != 2 {
		t.Errorf("the collection asked %d opens, want one a repository", len(writes))
	}
}

// A DELIVERED REF NAMES ITS CHANGE (M4-decisions D33): every branch a collected
// run pushed is named by the live change it heads, anybody's, in ONE read of
// every repository at session at the push record's position (no second
// barrier); a tag, a deleted branch and a branch heading no change name none,
// and a repository given only to read is never asked. Past one read's branches,
// as few reads as hold them, each at the record's position, name every branch.
//
// Mutations: read linearizable — the read's level, red; read each repository
// on its own — two reads, red; name a deleted branch by the change its name
// heads — red; drop the branches past one read — the last one unnamed, red.
func TestADeliveredRefNamesItsChange(t *testing.T) {
	t.Parallel()
	host := newChangeHost()
	host.heads[pushKey{repo: runWebID, ref: "refs/heads/seats/swe/ENG-42"}] = gitlet.BranchChange{
		Ref: "refs/heads/seats/swe/ENG-42", ChangeID: "0190d8f0-6666-7000-8000-0123456789ab", Number: 42}
	host.heads[pushKey{repo: runAPIID, ref: "refs/heads/fix"}] = gitlet.BranchChange{Ref: "refs/heads/fix",
		ChangeID: "0190d8f0-7777-7000-8000-0123456789ab", Number: 5}
	host.heads[pushKey{repo: runAPIID, ref: "refs/heads/old"}] = gitlet.BranchChange{Ref: "refs/heads/old",
		ChangeID: "0190d8f0-8888-7000-8000-0123456789ab", Number: 6}
	pushed := []sandbox.PushedRef{
		{Repo: "web", Ref: "refs/heads/seats/swe/ENG-42", Old: oidOf("1"), New: oidOf("2"), Pushes: 1},
		{Repo: "web", Ref: "refs/tags/v1", Old: gitlet.ZeroOID, New: oidOf("2"), Pushes: 1},
		{Repo: "api", Ref: "refs/heads/fix", Old: oidOf("3"), New: oidOf("4"), Pushes: 1},
		{Repo: "api", Ref: "refs/heads/old", Old: oidOf("5"), New: gitlet.ZeroOID, Pushes: 1},
		{Repo: "api", Ref: "refs/heads/spike", Old: gitlet.ZeroOID, New: oidOf("6"), Pushes: 1},
	}
	named, opened, err := readerOf(host).Changes(t.Context(), pushedRun(), recordOf(pushed), true)
	if err != nil || opened != nil {
		t.Fatalf("Changes = %+v, %v; want no ask answered", opened, err)
	}
	want := []string{"web!42", "", "api!5", "", ""}
	for i, ref := range named {
		if ref.Change != want[i] {
			t.Errorf("%s %s names change %q, want %q", ref.Repo, ref.Ref, ref.Change, want[i])
		}
	}
	reads, _, _ := host.asked()
	if len(reads) != 1 || !atTheRecord(reads[0]) {
		t.Fatalf("the collection read %+v, want ONE read at session at its push record's %s", reads, pushRecordAt)
	}
	wantRepos := []gitlet.RepoBranches{{RepoID: runWebID, Refs: []string{"refs/heads/seats/swe/ENG-42"}},
		{RepoID: runAPIID, Refs: []string{"refs/heads/fix", "refs/heads/spike"}}}
	if got := reads[0].BranchChanges.Repos; !reflect.DeepEqual(got, wantRepos) {
		t.Errorf("the read named %+v, want each repository's live branches, in the run's order: %+v", got,
			wantRepos)
	}

	// MORE BRANCHES THAN ONE READ ANSWERS: read in two, every branch named.
	many := newChangeHost()
	var lots []sandbox.PushedRef
	for i := range gitlet.MaxRefsPerQuery + 1 {
		lots = append(lots, sandbox.PushedRef{Repo: "web", Ref: fmt.Sprintf("refs/heads/b%d", i),
			Old: gitlet.ZeroOID, New: oidOf("1"), Pushes: 1})
	}
	last := lots[len(lots)-1].Ref
	many.heads[pushKey{repo: runWebID, ref: last}] = gitlet.BranchChange{Ref: last,
		ChangeID: "0190d8f0-9999-7000-8000-0123456789ab", Number: 9}
	named, _, err = readerOf(many).Changes(t.Context(), pushedRun(), recordOf(lots), false)
	if err != nil || named[len(named)-1].Change != "web!9" {
		t.Fatalf("a run that pushed %d branches: its last named %+v, %v; want web!9", len(lots),
			named[len(named)-1], err)
	}
	reads, _, _ = many.asked()
	asked := 0
	for _, q := range reads {
		n := 0
		for _, repo := range q.BranchChanges.Repos {
			n += len(repo.Refs)
		}
		if n > gitlet.MaxRefsPerQuery || !atTheRecord(q) {
			t.Errorf("a read named %d branches at %+v, want at most %d at the push record's position", n,
				q.Fresh, gitlet.MaxRefsPerQuery)
		}
		asked += n
	}
	if len(reads) != 2 || asked != len(lots) {
		t.Errorf("a run that pushed %d branches was read in %d reads naming %d, want two naming every one",
			len(lots), len(reads), asked)
	}
}
