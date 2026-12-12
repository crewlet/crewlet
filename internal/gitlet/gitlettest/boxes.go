package gitlettest

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/statelog"
)

// CODING BOXES ON A FLEET: every Gitlet node admits a box by the fleet's ONE
// run store (FixtureRuns), as a deployment's nodes share one, and verifies its
// token under the fleet's keyring, which holds a RETIRED key beside the active
// one (boxKeyring): runtoken verifies by any key the ring holds, so every box
// case also runs across a rotation in flight.

// boxKeyring is the fleet's run-token keyring: active k2 and the k1 it
// replaced, still held.
var boxKeyring = runtoken.Material{ActiveID: "k2", Keys: []runtoken.KeyMaterial{
	{ID: "k1", Material: "the gitlettest fleet's retired run-token key"},
	{ID: "k2", Material: "the gitlettest fleet's active run-token key"},
}}

// NewBoxTokens is a box token signer over the fleet's keyring, as each Gitlet
// node builds its own.
func NewBoxTokens(t testing.TB) *host.BoxTokens {
	t.Helper()
	tokens, err := host.NewBoxTokens(boxKeyring, fleettime.New(nil, nil))
	if err != nil {
		t.Fatalf("gitlettest: box tokens over the fleet's keyring: %v", err)
	}
	return tokens
}

// NewCheckTokens is a check's box's token signer over the fleet's keyring, as
// each Gitlet node builds its own: a check token one mints, every node verifies.
func NewCheckTokens(t testing.TB) *host.CheckTokens {
	t.Helper()
	tokens, err := host.NewCheckTokens(boxKeyring, fleettime.New(nil, nil))
	if err != nil {
		t.Fatalf("gitlettest: check tokens over the fleet's keyring: %v", err)
	}
	return tokens
}

// FixtureRuns is the fleet's executors' rows, in memory: the [host.Runs]
// every Gitlet node of a fleet admits a box by. A case launches, ends,
// relaunches and removes runs, stops seats and makes the store fail, and reads
// back every floor raise (Raises) and seat-branch hold (Holds, Held) asked.
type FixtureRuns struct {
	tokens *host.BoxTokens

	mu   sync.Mutex
	runs map[string]*host.BoxRun // by turn id
	// stops is who stopped each stopped seat's running work.
	stops map[string]string
	// pausesUnread answers Stopped as a node that has not read the pauses.
	pausesUnread bool
	// failing is the store unreachable: every call answers it.
	failing error
	raises  []Raise
	onRaise func(Raise) error
	// holds is every Hold asked, in order; onHold is OnHold's hook.
	holds  []HoldCall
	onHold func(HoldCall) error
	// reads counts Run's calls: a request refused before its run is read
	// costs the store nothing.
	reads int
}

// HoldCall is one hold a host asked of the run store: the run it named and
// the keys.
type HoldCall struct {
	Ref  host.BoxRunRef
	Keys []string
}

// Raise is one floor raise a host asked of the run store.
type Raise struct {
	Ref host.BoxRunRef
	Pos statelog.Position
}

// NewFixtureRuns is an empty run store whose tokens are signed by tokens.
func NewFixtureRuns(tokens *host.BoxTokens) *FixtureRuns {
	return &FixtureRuns{tokens: tokens, runs: map[string]*host.BoxRun{}, stops: map[string]string{}}
}

var _ host.Runs = (*FixtureRuns)(nil)

// Launch is a RUNNING run of seat given grants, with a fresh turn id and
// launch id and provenance as a launch stamps it, at floor: the position its
// launch read the repositories at (a launch always reads one).
func (r *FixtureRuns) Launch(seat string, floor statelog.Position, grants ...host.BoxGrant) host.BoxRunRef {
	ref := host.BoxRunRef{TurnID: uuid.Must(uuid.NewV7()).String(), LaunchID: uuid.NewString()}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs[ref.TurnID] = &host.BoxRun{Ref: ref, Live: true, Status: "running", Seat: seat,
		Repos: append([]host.BoxGrant(nil), grants...), Floor: floor,
		Provenance: gitlet.RunProvenance{TurnID: ref.TurnID, RunID: ref.LaunchID, WorkBackend: "native",
			WorkKey: "ENG-1", Model: "fixture-model", Harness: "claude-code"}}
	return ref
}

// Token is ref's git credential, as the launch hands it to the box, failing t
// where none is minted.
func (r *FixtureRuns) Token(t testing.TB, ref host.BoxRunRef) string {
	t.Helper()
	token, err := r.tokens.Mint(ref)
	if err != nil {
		t.Fatalf("minting launch %s's credential: %v", ref.LaunchID, err)
	}
	return token
}

// End ends ref's run: its job left its box and its collection is reading
// what it pushed (status resumed).
func (r *FixtureRuns) End(ref host.BoxRunRef) {
	r.edit(ref, func(run *host.BoxRun) { run.Live, run.Status = false, "resumed" })
}

// Relaunch launches ref's turn again under a fresh launch id, which no token
// of the first job matches.
func (r *FixtureRuns) Relaunch(ref host.BoxRunRef) host.BoxRunRef {
	next := host.BoxRunRef{TurnID: ref.TurnID, LaunchID: uuid.NewString()}
	r.edit(ref, func(run *host.BoxRun) { run.Ref, run.Provenance.RunID = next, next.LaunchID })
	return next
}

// Remove deletes ref's row: a run that ended and was collected.
func (r *FixtureRuns) Remove(ref host.BoxRunRef) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.runs, ref.TurnID)
}

// WorkFor has ref's run work for seat, the colleague whose ask woke its turn:
// the box is held to that seat's grant beside its own (host.BoxRun.Ceiling)
// and pushes for it (host.BoxRun.WorkingFor), as a run's checkout writes both.
// "" is a run no colleague bounds, working for its own seat.
func (r *FixtureRuns) WorkFor(ref host.BoxRunRef, seat string) {
	r.edit(ref, func(run *host.BoxRun) {
		run.Ceiling, run.WorkingFor = seat, nil
		if seat != "" {
			run.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat}
		}
	})
}

// MadeFor has ref's run's pushes made for w (host.BoxRun.WorkingFor): a
// person's seat, which bounds nothing, or a credential acting as no seat. The
// colleague's ceiling is left as it is.
func (r *FixtureRuns) MadeFor(ref host.BoxRunRef, w *types.WorkingFor) {
	r.edit(ref, func(run *host.BoxRun) { run.WorkingFor = w.Clone() })
}

// SetProvenance replaces ref's run's provenance — a work item with a key a
// vendor wrote, say — keeping its two ids.
func (r *FixtureRuns) SetProvenance(ref host.BoxRunRef, p gitlet.RunProvenance) {
	r.edit(ref, func(run *host.BoxRun) {
		p.TurnID, p.RunID = run.Provenance.TurnID, run.Provenance.RunID
		run.Provenance = p
	})
}

// Stop pauses seat with stop_running, by who.
func (r *FixtureRuns) Stop(seat, by string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stops[seat] = by
}

// Resume lifts seat's stop.
func (r *FixtureRuns) Resume(seat string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.stops, seat)
}

// PausesUnread has Stopped answer as a node that has not yet read the
// pauses (true), or as one that has (false).
func (r *FixtureRuns) PausesUnread(unread bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pausesUnread = unread
}

// Fail makes the store unreachable (err), or reachable again (nil).
func (r *FixtureRuns) Fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failing = err
}

// OnRaise is told every floor raise before it is written, so a case sees WHEN
// a host raises against what it writes, and fails each raise it errors on.
func (r *FixtureRuns) OnRaise(fn func(Raise) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onRaise = fn
}

// Raises is every floor raise the fleet's hosts asked, in order.
func (r *FixtureRuns) Raises() []Raise {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Raise(nil), r.raises...)
}

// Floor is ref's run's floor as its row holds it.
func (r *FixtureRuns) Floor(ref host.BoxRunRef) statelog.Position {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.runs[ref.TurnID]; ok {
		return run.Floor
	}
	return statelog.Position{}
}

// edit changes ref's row under the lock, when it is there.
func (r *FixtureRuns) edit(ref host.BoxRunRef, fn func(*host.BoxRun)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.runs[ref.TurnID]; ok {
		fn(run)
	}
}

// Reads is how many times a host has read a run's row.
func (r *FixtureRuns) Reads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

// Run is the row of turnID's run, as it stands (host.Runs).
func (r *FixtureRuns) Run(_ context.Context, turnID string) (host.BoxRun, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	if r.failing != nil {
		return host.BoxRun{}, false, r.failing
	}
	run, ok := r.runs[turnID]
	if !ok {
		return host.BoxRun{}, false, nil
	}
	out := *run
	out.Repos = append([]host.BoxGrant(nil), run.Repos...)
	out.Holds = maps.Clone(run.Holds)
	out.WorkingFor = run.WorkingFor.Clone()
	return out, true, nil
}

// RaiseFloor raises ref's run's floor to pos while ref's launch is the row's
// and the run is live (host.Runs), recording the call.
func (r *FixtureRuns) RaiseFloor(_ context.Context, ref host.BoxRunRef, pos statelog.Position) error {
	r.mu.Lock()
	hook := r.onRaise
	failing := r.failing
	r.mu.Unlock()
	if hook != nil {
		if err := hook(Raise{Ref: ref, Pos: pos}); err != nil {
			return err
		}
	}
	if failing != nil {
		return failing
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.raises = append(r.raises, Raise{Ref: ref, Pos: pos})
	run, ok := r.runs[ref.TurnID]
	if !ok || !run.Live || run.Ref.LaunchID != ref.LaunchID {
		return nil
	}
	if run.Floor.IsZero() {
		run.Floor = pos
		return nil
	}
	if before, err := run.Floor.Before(pos); err == nil && before {
		run.Floor = pos
	}
	return nil
}

// OnHold is told every hold before it is written, so a case sees WHEN a host
// holds against what its push has done by then, and fails each hold it errors
// on (sandbox.ErrCodeHoldsFull for a row at its bound).
func (r *FixtureRuns) OnHold(fn func(HoldCall) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onHold = fn
}

// Holds is every hold the fleet's hosts asked, in order.
func (r *FixtureRuns) Holds() []HoldCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]HoldCall, len(r.holds))
	for i, h := range r.holds {
		out[i] = HoldCall{Ref: h.Ref, Keys: slices.Clone(h.Keys)}
	}
	return out
}

// Held is ref's run's holds as its row holds them.
func (r *FixtureRuns) Held(ref host.BoxRunRef) map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run, ok := r.runs[ref.TurnID]; ok {
		return maps.Clone(run.Holds)
	}
	return nil
}

// Hold joins keys to ref's run's holds (host.Runs), recording the call. Holds
// are the turn's, whichever launch asked; a row gone or whose job left its box
// holds nothing new and answers nil, as the run store does once a row's ending
// is decided.
func (r *FixtureRuns) Hold(_ context.Context, ref host.BoxRunRef, keys []string) error {
	call := HoldCall{Ref: ref, Keys: slices.Clone(keys)}
	r.mu.Lock()
	hook, failing := r.onHold, r.failing
	r.mu.Unlock()
	if hook != nil {
		if err := hook(call); err != nil {
			return err
		}
	}
	if failing != nil {
		return failing
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holds = append(r.holds, call)
	run, ok := r.runs[ref.TurnID]
	if !ok || !run.Live {
		return nil
	}
	if run.Holds == nil {
		run.Holds = map[string]bool{}
	}
	for _, key := range keys {
		run.Holds[key] = true
	}
	return nil
}

// Stopped is who stopped seat (host.Runs).
func (r *FixtureRuns) Stopped(_ context.Context, seat string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.failing != nil:
		return "", r.failing
	case r.pausesUnread:
		return "", fmt.Errorf("gitlettest: this node has not yet read which seats are paused")
	}
	return r.stops[seat], nil
}

// BoxUser is the Basic user name a box presents (host.BoxUser).
const BoxUser = host.BoxUser

// NewBox is a coding box's git for ref's run on f: a client whose credential
// helper answers a node's challenge as host.BoxUser with the run's token, on
// the git the fleet's persons run (Fleet.ClientGit).
func NewBox(t testing.TB, f Fleet, ref host.BoxRunRef) *Person {
	t.Helper()
	return clientWith(t, f.ClientGit(), BoxUser, f.Runs().Token(t, ref))
}

// NewCheckBox is a check's box's git presenting token, its check's: a client
// whose credential helper answers a node's challenge as gitlet.CheckUser, on
// the git the fleet's persons run (Fleet.ClientGit).
func NewCheckBox(t testing.TB, f Fleet, token string) *Person {
	t.Helper()
	return clientWith(t, f.ClientGit(), gitlet.CheckUser, token)
}

// BoxURL is repo's URL under /box/git/ through n.
func BoxURL(n Node, repo string) string { return n.URL() + "/box/git/" + repo }

// BoxURL is RepoName's box URL through the i-th Gitlet node.
func (c *Case) BoxURL(i int) string { return BoxURL(c.Fleet.Nodes()[i], RepoName) }

// LaunchBox launches a run of seat given RepoName at access, its floor the
// repository's position now, and answers the run and its box's git.
func (c *Case) LaunchBox(seat string, access gitlet.Access) (host.BoxRunRef, *Person) {
	c.T.Helper()
	rows := c.Rows()
	ref := c.Fleet.Runs().Launch(seat, rows.Position, host.BoxGrant{RepoID: rows.Repo.ID, Name: RepoName,
		Access: access, Branch: gitlet.SeatNamespace(seat) + "work"})
	return ref, NewBox(c.T, c.Fleet, ref)
}

// SplitURL is a URL whose git requests a proxy splits as a balancer may: the
// advertisement (info/refs) to adverts and the RPC after it to rpcs. base is
// the repository's path below each node's URL.
func SplitURL(t testing.TB, adverts, rpcs Node, base string) string {
	t.Helper()
	proxy := func(n Node) *httputil.ReverseProxy {
		target, err := url.Parse(n.URL())
		if err != nil {
			t.Fatalf("gitlettest: %s's URL: %v", n.ID(), err)
		}
		p := httputil.NewSingleHostReverseProxy(target)
		p.Transport = n.Client().Transport
		return p
	}
	a, b := proxy(adverts), proxy(rpcs)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/info/refs") {
			a.ServeHTTP(w, r)
			return
		}
		b.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + base
}
