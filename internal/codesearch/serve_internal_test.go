package codesearch

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/codeindex"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// twoClocks is how far two nodes' clocks may stand apart while neither raises
// clock_skew, each objstore.AssumedClockSkew off the fleet's: the allowance a
// channel must give them, held here apart from the channel's own constant.
const twoClocks = 2 * objstore.AssumedClockSkew

// servedUntil is a node's reads that answer at once, keeping each read's
// context's deadline: the instant the node serves the read until.
type servedUntil struct {
	mu        sync.Mutex
	deadlines []time.Time
}

func (r *servedUntil) Read(ctx context.Context, q gitlet.GitQuery) (gitlet.GitAnswer, error) {
	d, _ := ctx.Deadline()
	r.mu.Lock()
	r.deadlines = append(r.deadlines, d)
	r.mu.Unlock()
	return gitlet.GitAnswer{Kind: q.Kind, RepoID: q.RepoID, Search: &gitlet.SearchAnswer{}}, nil
}

// A NODE AHEAD OF ITS ASKER READS FOR ITS ASKER'S WHOLE WAIT: its reads are
// served until a reply's margin before the wait the request carries ends,
// counted from the request's arrival, whether its clock stands three seconds
// ahead of the asker's or ahead by more than the round less the margin. A
// request carrying no wait reads nothing and is answered with nothing: an
// older unreleased build's asker gets no compatibility.
//
// Mutations: serve every request until its deadline on the node's clock, and
// the reads of a node ahead are cut short by its lead, red; serve one
// carrying no wait to its deadline, red.
//
// In a synctest bubble, so the instant is exact arithmetic.
func TestANodeAheadOfItsAskerReadsForItsAskersWholeWait(t *testing.T) {
	t.Parallel()
	ring := recordseal.OneKey("k1", "the code search suite's fleet key material")
	for name, tc := range map[string]struct {
		ahead   time.Duration
		carries bool
		served  time.Duration // from arrival
	}{
		"three seconds ahead": {ahead: 3 * time.Second, carries: true,
			served: RoundBudget - gitlet.ReplyMargin},
		"ahead by more than the round less the margin": {ahead: RoundBudget - gitlet.ReplyMargin + 500*time.Millisecond,
			carries: true, served: RoundBudget - gitlet.ReplyMargin},
		"carrying no wait": {ahead: 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				wire, err := NewWire(ring)
				if err != nil {
					t.Fatal(err)
				}
				reads := &servedUntil{}
				srv, err := NewServer(wire, "git-a", reads, 4, queue.NewAnswerBudget(nil), signedasktest.Uncounted)
				if err != nil {
					t.Fatal(err)
				}
				srv.now = func() time.Time { return time.Now().Add(tc.ahead) }
				arrived := time.Now()
				req := Request{Version: Protocol, ID: signedask.NewID(), Deadline: arrived.Add(RoundBudget),
					Asker:  gitlet.Principal{Kind: gitlet.PrincipalOperator, OperatorID: "token:ceo", Seat: "ceo"},
					Search: gitlet.SearchQuery{Text: "needle", Mode: codeindex.ModeLiteral},
					Assign: map[string][]Assigned{"git-a": {{RepoID: "id-a", Name: "a", Home: true}}}}
				if tc.carries {
					req.BudgetMS = signedask.WaitMS(RoundBudget)
				}
				sealed, err := wire.SealRequest(req)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := srv.Answer(t.Context(), sealed)
				reads.mu.Lock()
				got := reads.deadlines
				reads.mu.Unlock()
				if !tc.carries {
					if raw != nil || err == nil || len(got) > 0 {
						t.Fatalf("a request carrying no wait was answered %d bytes (%v) and read %d repositories, "+
							"want nothing answered or read", len(raw), err, len(got))
					}
					return
				}
				if err != nil {
					t.Fatalf("a node %v ahead of its asker answered nothing: %v", tc.ahead, err)
				}
				if want := arrived.Add(tc.served); len(got) != 1 || !got[0].Equal(want) {
					t.Errorf("the node's read was served until %v, want %v: %v after the request arrived", got,
						arrived.Add(tc.served), tc.served)
				}
			})
		})
	}
}

// A GITLET NODE ADMITS A SEARCH UNTIL ITS DEADLINE PLUS THE CHANNEL'S
// ALLOWANCE FOR TWO CLOCKS, by its own clock: a node whose clock stands ahead
// of its asker's by up to twice objstore.AssumedClockSkew still reads, and one
// further ahead reads nothing.
//
// Mutation: build the wire with no allowance, red.
func TestASearchIsAdmittedUntilItsDeadlinePlusTheChannelsAllowance(t *testing.T) {
	t.Parallel()
	ring := recordseal.OneKey("k1", "the code search suite's fleet key material")
	for name, tc := range map[string]struct {
		past  time.Duration // the node's clock, past the request's deadline
		reads bool
	}{
		"a nanosecond inside the allowance": {past: twoClocks - time.Nanosecond, reads: true},
		"at the allowance":                  {past: twoClocks},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wire, err := NewWire(ring)
			if err != nil {
				t.Fatal(err)
			}
			reads := &servedUntil{}
			srv, err := NewServer(wire, "git-a", reads, 4, queue.NewAnswerBudget(nil), signedasktest.Uncounted)
			if err != nil {
				t.Fatal(err)
			}
			req := searchOf(map[string][]Assigned{"git-a": {{RepoID: "id-a", Name: "a", Home: true}}})
			srv.now = func() time.Time { return req.Deadline.Add(tc.past) }
			sealed, err := wire.SealRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := srv.Answer(t.Context(), sealed)
			reads.mu.Lock()
			read := len(reads.deadlines)
			reads.mu.Unlock()
			switch {
			case tc.reads && (err != nil || raw == nil || read != 1):
				t.Fatalf("a search %v past its deadline by the node's clock answered (%d bytes, %v) and "+
					"read %d repositories, want it admitted and read", tc.past, len(raw), err, read)
			case !tc.reads && (raw != nil || read != 0 || err == nil || !strings.Contains(err.Error(), "had passed")):
				t.Fatalf("a search %v past its deadline by the node's clock answered (%d bytes, %v) and "+
					"read %d repositories, want it refused as past its deadline", tc.past, len(raw), err, read)
			}
		})
	}
}

// A GITLET NODE A SEARCH DOES NOT ASSIGN KEEPS NO ID OF IT: the scatter
// reaches every Gitlet node, and only the nodes it assigns a repository take
// it, so the others hold nothing for its window and read nothing.
//
// Mutation: admit a request whatever it assigns, red.
func TestAGitletNodeASearchDoesNotAssignKeepsNoID(t *testing.T) {
	t.Parallel()
	wire, err := NewWire(recordseal.OneKey("k1", "the code search suite's fleet key material"))
	if err != nil {
		t.Fatal(err)
	}
	held := &signedasktest.Held{}
	reads := &servedUntil{}
	srv, err := NewServer(wire, "git-b", reads, 4, queue.NewAnswerBudget(nil), held.Meter)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := wire.SealRequest(searchOf(map[string][]Assigned{"git-a": {{RepoID: "id-a", Name: "a", Home: true}}}))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := srv.Answer(t.Context(), sealed)
	if raw != nil || !errors.Is(err, errNotAsked) {
		t.Fatalf("a search assigning git-b nothing was answered (%d bytes, %v) there, want errNotAsked", len(raw), err)
	}
	if taken := held.Taken(Channel); taken != 0 || len(reads.deadlines) != 0 {
		t.Fatalf("git-b, assigned nothing, took %d ids and read %d repositories, want none", taken, len(reads.deadlines))
	}
}

// searchOf is a bound search carrying its wait, assigned as assign says.
func searchOf(assign map[string][]Assigned) Request {
	return Request{Version: Protocol, ID: signedask.NewID(), Deadline: time.Now().Add(RoundBudget),
		BudgetMS: signedask.WaitMS(RoundBudget),
		Asker:    gitlet.Principal{Kind: gitlet.PrincipalOperator, OperatorID: "token:ceo", Seat: "ceo"},
		Search:   gitlet.SearchQuery{Text: "needle", Mode: codeindex.ModeLiteral},
		Assign:   assign}
}
