package engine

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/search"
)

// A FAILED BOOT MUST LEAVE NOTHING RUNNING: [Engine.startNative]'s unwind rule
// one frame up, in [New]. An engine discarded with its runtime up can never be
// stopped, and its loops run on against a store the failure path closed.
// Observed the instant [New] returns, never by a wait, because both halves of
// the unwind are synchronous:
//
//   - every answerer the native start registered is WITHDRAWN, the first step
//     of [native.shutdown], so the native half was stopped, not abandoned;
//   - this node's ADMISSION is gone, so the unwind was the whole teardown: an
//     admission left behind tells a coordinator this process may be publishing.

// errRefusedAnswerer is what fails the boots here: [servedQueue] refuses the
// first answerer a boot registers after the native start
// ([Engine.armCodeHolds]). One registration rather than a broken broker, so the
// runtime is fully up and healthy when the boot dies.
var errRefusedAnswerer = errors.New("this case refuses the running turns' answerer")

// servedQueue is the real broker, refusing [topics.CodeHolds] and counting per
// subject the answerer registrations it hands out and the withdrawals that
// follow.
//
// THE REGISTRATION IS THE OBSERVATION, better than a goroutine count: it is a
// claim a peer relies on, and a search answerer left by a failed boot has a
// peer's search silently return a sixty-fourth of the corpus as complete. PER
// SUBJECT, because a node registers several (search, fleet history via
// internal/eventfan, the steer desk, the estate server), and one total would
// let one leak while another was withdrawn twice.
type servedQueue struct {
	*jetstream.Queue

	mu        sync.Mutex
	served    map[string]int
	withdrawn map[string]int
}

// Serve registers for real and wraps the withdrawal so it is counted.
func (q *servedQueue) Serve(ctx context.Context, subject string, answers int,
	fn queue.AnswerFunc) (queue.Unsubscribe, error) {

	if subject == topics.CodeHolds {
		return nil, errRefusedAnswerer
	}
	stop, err := q.Queue.Serve(ctx, subject, answers, fn)
	if err != nil {
		return nil, err
	}
	q.count(q.served, subject)
	return func(ctx context.Context) error {
		q.count(q.withdrawn, subject)
		return stop(ctx)
	}, nil
}

// count adds one to a subject's tally.
func (q *servedQueue) count(tally map[string]int, subject string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	tally[subject]++
}

// tallies copies both tallies.
func (q *servedQueue) tallies() (served, withdrawn map[string]int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return maps.Clone(q.served), maps.Clone(q.withdrawn)
}

func TestAFailedBootStopsEverythingItAlreadyStarted(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	real, ok := back.Queue.(*jetstream.Queue)
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend this case needs",
			back.Queue)
	}
	watched := &servedQueue{Queue: real, served: map[string]int{},
		withdrawn: map[string]int{}}
	// BORROWED backends: the failure path leaves them open for the
	// assertions, as an embedded caller's are, where leaked loops outlive
	// the failed boot by the life of the process.
	borrowed := *back
	borrowed.Queue = watched

	if _, err := New(t.Context(), Options{
		Bootstrap: &b, Company: cfg, Backends: &borrowed,
	}); !errors.Is(err, errRefusedAnswerer) {
		t.Fatalf("New = %v, want the refused answerer's error: this case needs a boot "+
			"that fails AFTER the native start", err)
	}

	served, withdrawn := watched.tallies()
	if got := served[search.SliceSubject]; got != 1 {
		t.Fatalf("this node registered %d search answerers, want 1 — the boot "+
			"failed before the native half was up, so this case is no "+
			"longer testing what it says", got)
	}
	// AND THE ESTATE SERVER, registered before the native start: a failed
	// data node must not stay on the stateless nodes' list of who to ask.
	// Asserted registered, so the withdrawal loop below judges it.
	nodeID, err := config.ResolveNodeID(&b, nil)
	if err != nil {
		t.Fatalf("resolve the node id: %v", err)
	}
	// BOTH OF ITS LANES: a node left answering proposals for repositories
	// it commits for would decide pushes from a runtime being torn down.
	for _, subject := range []string{estate.Subject(nodeID), estate.ProposalSubject(nodeID)} {
		if got := served[subject]; got != 1 {
			t.Fatalf("this node registered the estate server's %s %d time(s), "+
				"want 1 — a data node registers both of its lanes before the "+
				"native start, so this case expects exactly one each", subject, got)
		}
	}
	// THE HISTORY ANSWERER TOO, armed before the native start on every
	// node: asserted registered, so its withdrawal is judged.
	if got := served[topics.ObserveRead]; got != 1 {
		t.Fatalf("this node registered %d history answerers, want 1 — the "+
			"history answerer is armed before the native start, so this case "+
			"expects exactly one", got)
	}
	for subject, n := range served {
		if withdrawn[subject] != n {
			t.Errorf("the boot failed and its %s answerer was registered %d "+
				"time(s) and withdrawn %d: this node is still answering its "+
				"peers for a runtime — the apply loops, the position heartbeat, "+
				"the donor, the indexer — still running against a store the "+
				"caller is free to close", subject, n, withdrawn[subject])
		}
	}

	admissions, err := back.Fleet.Admissions(context.Background())
	if err != nil {
		t.Fatalf("read the admissions: %v", err)
	}
	if len(admissions) != 0 {
		t.Errorf("the boot failed and %d admission(s) are still recorded, want "+
			"none: this node told the fleet it was about to publish and never "+
			"took it back, so whoever moves the company's files has to take a process "+
			"that is not running for a possible publisher", len(admissions))
	}
}

// ONLY A BOOT THAT FAILS LEAVES ITS NODE OWED BACK. What runs a node may stop it before its engine
// is there to be told, though it was told to restart: nobody is to wait for that one.
//
// Mutation: say nothing of the stop in New's failure path, or say it of every boot that fails.
func TestABootThatIsStoppedOwesNoReturn(t *testing.T) {
	t.Parallel()
	for name, stopped := range map[string]bool{"it fails": false, "it is stopped": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
			SeedStore(t, &b)
			cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
			if err != nil {
				t.Fatalf("parse the company: %v", err)
			}
			back, err := OpenBackends(t.Context(), &b, nil)
			if err != nil {
				t.Fatalf("OpenBackends: %v", err)
			}
			t.Cleanup(func() { back.Close(context.Background()) })
			nodeID, err := config.ResolveNodeID(&b, nil)
			if err != nil {
				t.Fatalf("resolve the node id: %v", err)
			}
			told := ordered(nodeID, "0", coord.AwayRestart)
			told.State, told.Until = coord.AwayGone, clockHere().DeadlineIn(returnWithin)
			if _, landed, err := back.Fleet.SetNodesAway(t.Context(), coord.NodesAway{Nodes: []coord.NodeAway{told}}); err != nil || !landed {
				t.Fatal(landed, err)
			}

			real, ok := back.Queue.(*jetstream.Queue)
			if !ok {
				t.Fatalf("the stream is %T, not the JetStream backend this case needs", back.Queue)
			}
			borrowed := *back
			borrowed.Queue = &servedQueue{Queue: real, served: map[string]int{}, withdrawn: map[string]int{}}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			opts := Options{Bootstrap: &b, Company: cfg, Backends: &borrowed}
			if stopped {
				opts.Recovered = stop // once the node has said that it starts, and long before it has
			}
			if _, err := New(ctx, opts); err == nil || errors.Is(err, errRefusedAnswerer) == stopped {
				t.Fatalf("New = %v, want a boot that ends once it has told the fleet of itself", err)
			}

			away, err := back.Fleet.NodesAway(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			entry, on := away.Of(nodeID)
			switch {
			case stopped && on:
				t.Errorf("a node that was stopped as it started is on the record: %+v", entry)
			case !stopped && (!on || entry.State != coord.AwayGone || entry.By != "ada" || !entry.Until.Equal(told.Until)):
				t.Errorf("the record says %+v (on it: %t), want ada's restart, owed by when it was", entry, on)
			}
		})
	}
}

// A FAILED BOOT WITHDRAWS GITLET'S OWN ANSWERERS TOO, the fleet's code status
// (codestatus.go) and its repairs (coderepair.go): they register beside Gitlet
// inside the native start, so a boot dying after it must not leave the node
// answering for a host its unwind stopped. The same company hosting code, on an
// every-role node.
//
// Mutation: withdraw either from nothing in native.stopGitletHost, and it is
// left registered.
func TestAFailedBootWithdrawsItsGitletAnswerers(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	brokertest.GitletCacheIn(&b.Gitlet)
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany + "code:\n  backend: gitlet\n"))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	RequireNodeGit(t, &b, cfg)
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	real, ok := back.Queue.(*jetstream.Queue)
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend this case needs", back.Queue)
	}
	watched := &servedQueue{Queue: real, served: map[string]int{}, withdrawn: map[string]int{}}
	borrowed := *back
	borrowed.Queue = watched

	if _, err := New(brokertest.GitletMemoryIn(t.Context()), Options{Bootstrap: &b, Company: cfg, Backends: &borrowed}); !errors.Is(err, errRefusedAnswerer) {
		t.Fatalf("New = %v, want the refused answerer's error: this case needs a boot that fails "+
			"AFTER the native start built Gitlet", err)
	}
	served, withdrawn := watched.tallies()
	for _, topic := range []string{topics.CodeStatus, topics.CodeRepair} {
		if served[topic] != 1 || withdrawn[topic] != 1 {
			t.Errorf("the boot failed after building Gitlet, and its answerer of %s was registered %d "+
				"time(s) and withdrawn %d, want once each", topic, served[topic], withdrawn[topic])
		}
	}
}

// THE EARLIEST FAILURE REACHES THE TEARDOWN WITH NOTHING STARTED AT ALL: a
// keyring that will not open is refused before the admission handshake, the
// native start and [node.New], so every field the teardown reaches for is
// zero, and a dereference would bury the configuration error under a
// nil-pointer panic. The zero engine is that state, checking [Engine.teardown]'s
// claim to be nil-safe and never-started-safe throughout.
func TestTheTeardownIsSafeOnAnEngineThatStartedNothing(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.teardown(t.Context())
}
