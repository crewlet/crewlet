package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

const (
	settledPull = "https://code.example.com/acme/web/pull/12"

	// theHost is the connection of the company's code host that [stubPulls] stands in for.
	theHost = "code"
)

// changeNode is a running node of a company with a code host and two tasks held by
// ceo, each waiting on settledPull.
func changeNode(t *testing.T) (*Engine, []string) {
	t.Helper()
	e, _ := aRunningNodeOf(t, nativeCleanupCompany)
	stubPulls(e, nil)
	writer := e.native.Load().writer
	at := time.Now().UTC()
	key := fmt.Sprintf("C%05d", seededProjects.Add(1))
	mustApply(t, e, "the project", func() (worklet.WriteResult, error) {
		return writer.WriteDocument(t.Context(), statelog.NewOpID(at, "project"),
			worklet.ProjectSubject(key), "", worklet.Project{V: worklet.DocumentVersion, Key: key,
				Name: "Changes " + key, CreatedAt: at, UpdatedAt: at}, worklet.ChangeProjectCreated, nil)
	})
	var ids []string
	for i := range 2 {
		id := fmt.Sprintf("%s-t%d", key, i)
		mustApply(t, e, "task "+id, func() (worklet.WriteResult, error) {
			return writer.CreateTask(t.Context(), statelog.NewOpID(at, "create"), worklet.Task{
				V: worklet.DocumentVersion, ID: id, Project: key, Type: "task", Title: "ship it",
				Assignee: "ceo", Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted,
				Priority: worklet.PriorityNormal, CreatedAt: at, UpdatedAt: at,
			}, nil)
		})
		if _, err := writer.Depend(t.Context(), statelog.NewOpID(at, "depend"), worklet.DependencyChange{
			Task: id, Project: key, WaitingOnAdd: []string{settledPull}}, nil); err != nil {
			t.Fatalf("wait %s on the pull request: %v", id, err)
		}
		ids = append(ids, id)
	}
	return e, ids
}

// settledOn is how each task records settledPull, and whether it reads blocked.
func settledOn(t *testing.T, e *Engine, ids []string) ([]worklet.ChangeSettlement, []bool) {
	t.Helper()
	var states []worklet.ChangeSettlement
	var blocked []bool
	for _, id := range ids {
		got, err := e.native.Load().trackerReader.Task(t.Context(), id, worklet.DetailWants{},
			statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)})
		if err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		states, blocked = append(states, got.Task.Changes[settledPull]), append(blocked, got.Blocked)
	}
	return states, blocked
}

// settleRecords is how many settle records the tracker holds.
func settleRecords(t *testing.T, e *Engine) int {
	t.Helper()
	var n int
	if err := e.backends.Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM tracker_history WHERE kind = 'change_settled'`).Scan(&n)
	}); err != nil {
		t.Fatalf("count the settle records: %v", err)
	}
	return n
}

// A MERGE THE WEBHOOK DELIVERS SETTLES EVERY TASK WAITING ON IT, once however
// many apps' copies arrive, under the host's own spelling of the repository.
func TestAMergeTheWebhookDeliversSettlesTheTasksWaitingOnIt(t *testing.T) {
	t.Parallel()
	e, ids := changeNode(t)
	if _, blocked := settledOn(t, e, ids); !blocked[0] || !blocked[1] {
		t.Fatalf("tasks waiting on an open pull request read unblocked: %v", blocked)
	}
	merged := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	delivery := saysSettled(t, codehost.Settled{Address: "https://code.example.com/Acme/Web/pull/12",
		State: codehost.Merged, At: merged})
	for range 2 {
		e.observeInbound(context.Background(), theHost, delivery)
	}
	states, blocked := settledOn(t, e, ids)
	for i := range ids {
		if blocked[i] || states[i].State != worklet.ChangeMerged || states[i].Source != worklet.SettledByWebhook ||
			states[i].Host != theHost || !states[i].At.Equal(merged) {
			t.Errorf("%s after the merge: blocked %v, recorded %+v; want unblocked, merged by the webhook at the host",
				ids[i], blocked[i], states[i])
		}
	}
	if n := settleRecords(t, e); n != len(ids) {
		t.Errorf("%d settle records for %d tasks, want one each however many copies arrived", n, len(ids))
	}
}

// THE POLL SETTLES WHAT NO DELIVERY DID, once the change is past the webhook's
// grace, and leaves a change settled more recently to its webhook.
func TestThePollSettlesWhatNoDeliveryDid(t *testing.T) {
	t.Parallel()
	e, ids := changeNode(t)
	closed := time.Now().UTC().Add(-time.Minute)
	stubPulls(e, map[string]pullRead{settledPull: closedPull(closed)})
	if pending, err := e.openChangesPending(t.Context()); err != nil || !pending {
		t.Fatalf("the poll's gate answered %v (%v) with two tasks waiting", pending, err)
	}
	if n, err := e.pollChanges(t.Context(), time.Now(), time.Time{}); err != nil || n != 0 {
		t.Fatalf("a pass inside the webhook's grace settled %d (%v), want none", n, err)
	}
	n, err := e.pollChanges(t.Context(), closed.Add(changePollGrace+time.Minute), time.Time{})
	if err != nil || n != int64(len(ids)) {
		t.Fatalf("a pass past the grace settled %d (%v), want %d", n, err, len(ids))
	}
	states, blocked := settledOn(t, e, ids)
	for i := range ids {
		if blocked[i] || states[i].State != worklet.ChangeClosed || states[i].Source != worklet.SettledByPoll ||
			states[i].Host != theHost {
			t.Errorf("%s after the poll: blocked %v, recorded %+v; want unblocked, closed by the poll at the host",
				ids[i], blocked[i], states[i])
		}
	}
	if pending, err := e.openChangesPending(t.Context()); err != nil || pending {
		t.Errorf("the poll's gate answered %v (%v) with nothing left open, want no pass", pending, err)
	}
}

// waitAlsoOn makes task id of the node's project wait on ref too, written as
// the engine (a wait no tool would accept included).
func waitAlsoOn(t *testing.T, e *Engine, id, ref string) {
	t.Helper()
	project, _, _ := strings.Cut(id, "-")
	if _, err := e.native.Load().writer.Depend(t.Context(), statelog.NewOpID(time.Now(), "depend"),
		worklet.DependencyChange{Task: id, Project: project, WaitingOnAdd: []string{ref}}, nil); err != nil {
		t.Fatalf("wait %s on %s: %v", id, ref, err)
	}
}

// pullRead is one pull request as the stubbed host answers it.
type pullRead struct {
	f   codehost.Facts
	err error
}

// stubHost is a code host of the company's at web, at connection, whose code is under
// acme and whose pull requests answer as reads has them by their page, any other as not
// found. Nothing else of it is asked for here.
type stubHost struct {
	codehost.Service
	web, connection string
	reads           map[string]pullRead
}

// stubAt is a stubHost at web.
func stubAt(web, connection string, reads map[string]pullRead) *stubHost {
	return &stubHost{web: web, connection: connection, reads: reads}
}

func (s *stubHost) Host() codehost.Host {
	return codehost.Host{Connection: s.connection, Title: "Code", Noun: "pull request", Tells: true}
}

func (*stubHost) Owners() []string { return []string{"acme"} }

func (*stubHost) Agent(string) (string, bool) { return "", false }

func (s *stubHost) Repository(string) (codehost.Repository, bool) {
	return codehost.Repository{}, false
}

func (s *stubHost) Change(address string) (codehost.Change, bool) {
	path, here := strings.CutPrefix(address, s.web+"/")
	parts := strings.Split(path, "/")
	if !here || len(parts) < 4 || parts[2] != "pull" {
		return codehost.Change{}, false
	}
	number, err := strconv.Atoi(parts[3])
	return s.ChangeOf(codehost.Repository{Host: s.Host(), Path: parts[0] + "/" + parts[1]}, number), err == nil
}

func (s *stubHost) ChangeOf(r codehost.Repository, number int) codehost.Change {
	return codehost.Change{Repository: r, Number: number, Name: fmt.Sprintf("%s#%d", r.Path, number),
		Address: fmt.Sprintf("%s/%s/pull/%d", s.web, r.Path, number)}
}

func (*stubHost) Settled(w types.RawWebhook) (codehost.Settled, bool) {
	var said codehost.Settled
	return said, json.Unmarshal(w.BodyRaw, &said) == nil
}

// saysSettled is a delivery of a [stubHost]'s that says so.
func saysSettled(t *testing.T, said codehost.Settled) types.RawWebhook {
	t.Helper()
	body, err := json.Marshal(said)
	if err != nil {
		t.Fatal(err)
	}
	return types.RawWebhook{BodyRaw: body}
}

func (s *stubHost) Read(_ context.Context, _ string, change codehost.Change, _ codehost.Want) (codehost.Facts, error) {
	read, ok := s.reads[change.Ref()]
	if !ok {
		return codehost.Facts{}, errNotShown
	}
	return read.f, read.err
}

// errNotShown is a host that does not show what is asked.
var errNotShown = errors.New("code: 404: not found")

// stubPulls stands each pull request's read in for the host's, with no merge
// asked.
func stubPulls(e *Engine, reads map[string]pullRead) {
	e.codeHosts.Wire(stubAt("https://code.example.com", theHost, reads))
	e.changePoll.mu.Lock()
	defer e.changePoll.mu.Unlock()
	if e.changePoll.asked == nil {
		e.changePoll.asked = func(context.Context) (map[string]bool, error) { return map[string]bool{}, nil }
	}
}

// closedPull is a pull request that was closed then.
func closedPull(at time.Time) pullRead {
	return pullRead{f: codehost.Facts{State: codehost.Closed, At: at}}
}

// A PULL REQUEST OUTSIDE THE COMPANY'S OWNERS IS REFUSED, NEVER READ AND NEVER
// SETTLED: the company's credentials are for its own code.
func TestAPullRequestOutsideTheCompanysOwnersIsNeitherAcceptedNorRead(t *testing.T) {
	t.Parallel()
	e, ids := changeNode(t)
	const foreign = "https://code.example.com/other/lib/pull/3"
	if ref, refused := e.CodeHosts().ChangeRef("https://code.example.com/Acme/Web/pull/12/files"); ref != settledPull || refused != "" {
		t.Errorf("the company's own pull request reads as (%q, %q), want %s", ref, refused, settledPull)
	}
	if ref, refused := e.CodeHosts().ChangeRef(foreign); ref != "" ||
		!strings.Contains(refused, `a pull request under other, which the company's Code does not cover`) {
		t.Errorf("another owner's pull request reads as (%q, %q), want it refused", ref, refused)
	}
	waitAlsoOn(t, e, ids[0], foreign)
	closed := time.Now().UTC().Add(-time.Hour)
	stubPulls(e, map[string]pullRead{foreign: closedPull(closed)})
	if _, err := e.pollChanges(t.Context(), time.Now(), time.Time{}); err != nil {
		t.Fatalf("poll: %v", err)
	}
	e.observeInbound(t.Context(), theHost, saysSettled(t, codehost.Settled{Address: foreign, State: codehost.Closed, At: closed}))
	got, err := e.native.Load().trackerReader.Task(t.Context(), ids[0], worklet.DetailWants{},
		statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)})
	if err != nil {
		t.Fatal(err)
	}
	if _, settled := got.Task.Changes[foreign]; settled {
		t.Errorf("another owner's pull request was settled on %s: %+v", ids[0], got.Task.Changes)
	}
}

// A RATE LIMIT ENDS A PASS WHERE IT STOOD: the next resumes at the change the
// host refused, so changes past the first batch are still read.
func TestARateLimitedPassResumesWhereItStopped(t *testing.T) {
	t.Parallel()
	e, ids := changeNode(t)
	const thirteen, fourteen = "https://code.example.com/acme/web/pull/13", "https://code.example.com/acme/web/pull/14"
	waitAlsoOn(t, e, ids[0], thirteen)
	waitAlsoOn(t, e, ids[1], fourteen)
	e.changePoll.batch = 2
	done := closedPull(time.Now().UTC().Add(-time.Hour))
	stubPulls(e, map[string]pullRead{settledPull: {f: openPull(headA)},
		thirteen: {err: codehost.ErrWait}, fourteen: done})
	if _, err := e.pollChanges(t.Context(), time.Now(), time.Time{}); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	if e.changePoll.after != settledPull {
		t.Fatalf("a pass the host stopped at %s resumes after %q, want after %s", thirteen,
			e.changePoll.after, settledPull)
	}
	stubPulls(e, map[string]pullRead{settledPull: {f: openPull(headA)},
		thirteen: done, fourteen: done})
	if n, err := e.pollChanges(t.Context(), time.Now(), time.Time{}); err != nil || n != 2 {
		t.Fatalf("the next pass settled %d (%v), want the two past the first batch", n, err)
	}
}

// A HOST THAT ASKS TO WAIT HOLDS UP NO OTHER: the rest of its changes are left for the
// next pass, which starts at the first of them, and another host's are settled in this.
//
// Mutation: end the pass at the first host that asks to wait, and the other host's merge
// is settled only once the first one's limit is over.
func TestAHostThatAsksToWaitHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	e, ids := changeNode(t)
	const first, elsewhere, second = "https://forge.example.com/acme/web/pull/1",
		"https://forge.example.net/acme/web/pull/1", "https://forge.example.com/acme/web/pull/2"
	waitAlsoOn(t, e, ids[0], first)
	waitAlsoOn(t, e, ids[0], elsewhere)
	waitAlsoOn(t, e, ids[1], second)
	stubPulls(e, map[string]pullRead{settledPull: {f: openPull(headA)}})
	done := closedPull(time.Now().UTC().Add(-time.Hour))
	e.codeHosts.Wire(stubAt("https://forge.example.com", "busy", map[string]pullRead{
		first: {err: codehost.ErrWait}, second: done}))
	e.codeHosts.Wire(stubAt("https://forge.example.net", "idle", map[string]pullRead{elsewhere: done}))
	n, err := e.pollChanges(t.Context(), time.Now(), time.Time{})
	if err != nil || n != 1 || e.changePoll.after != settledPull {
		t.Errorf("the pass settled %d (%v) and resumes after %q, want the other host's one and the first change again",
			n, err, e.changePoll.after)
	}
}

// A PULL REQUEST THE HOST WILL NOT SHOW WAITS OUT A GROWING BACK-OFF, and is
// read again once it is over.
func TestAnUnreadablePullRequestBacksOff(t *testing.T) {
	t.Parallel()
	e, _ := changeNode(t)
	closed := time.Now().UTC().Add(-time.Hour)
	stubPulls(e, map[string]pullRead{settledPull: {err: errNotShown}})
	now := time.Now()
	if _, err := e.pollChanges(t.Context(), now, time.Time{}); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if held := e.changePoll.unreadable[settledPull]; held.wait != unreadableFirst {
		t.Fatalf("an unreadable pull request waits %v, want %v", held.wait, unreadableFirst)
	}
	stubPulls(e, map[string]pullRead{settledPull: closedPull(closed)})
	if n, _ := e.pollChanges(t.Context(), now.Add(30*time.Minute), time.Time{}); n != 0 {
		t.Errorf("a pass inside the back-off settled %d, want it not read", n)
	}
	if n, _ := e.pollChanges(t.Context(), now.Add(2*time.Hour), time.Time{}); n != 2 {
		t.Errorf("a pass after the back-off settled %d, want both waiting tasks", n)
	}
	if _, held := e.changePoll.unreadable[settledPull]; held {
		t.Error("a pull request read again is still held as unreadable")
	}
}
