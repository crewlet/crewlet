package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// gitletHostCompany is [nativeCleanupCompany] hosting its repositories in the
// engine.
const gitletHostCompany = nativeCleanupCompany + `code:
  backend: gitlet
`

// gitletHostAlone is a company that keeps nothing but its repositories here: a
// state log run on `code.backend: gitlet` alone.
const gitletHostAlone = `
name: Nimbus
tracker:
  backend: none
knowledge:
  backend: none
code:
  backend: gitlet
roles:
  - name: SWE
    handle: swe
`

// staleRepos is Gitlet's repository listing at the cheapest level —
// what proves a node serves the code half at all.
var staleRepos = gitlet.ReadQuery{Asker: gitlet.Principal{Kind: gitlet.PrincipalOperator, OperatorID: "op-1", Seat: "ceo"}, Kind: gitlet.ReadRepos, Fresh: statelog.Freshness{Level: statelog.ReadStale}}

// servesCodeReads waits until e's code half answers a listing through its own
// router, and answers it: a node's copy serves only once it has drained its
// log, which a test must not race.
func servesCodeReads(t *testing.T, e *Engine) gitlet.ReadAnswer {
	t.Helper()
	var answer gitlet.ReadAnswer
	waitUntil(t, 20*time.Second, "Gitlet to answer a listing", func() bool {
		var err error
		answer, err = e.router.Code().Read(t.Context(), staleRepos)
		return err == nil
	})
	return answer
}

// A COMPANY THAT SETS code.backend: gitlet IS SERVED GITLET ON EVERY DATA NODE,
// and one that does not is told this node runs none.
//
// The runtime builds the committer and the lifecycle store only where the
// company hosts code, and the router serves code from exactly those. Without
// code.backend: gitlet the code log's reader still runs (it answers the object
// store), but a listing is refused as unserved (no native backend), never
// answered as a company with no repositories.
func TestACompanyOnGitletServesItsOperations(t *testing.T) {
	t.Parallel()
	t.Run("hosting code", func(t *testing.T) {
		t.Parallel()
		e := newSandboxNode(t, parseCompany(t, gitletHostCompany))
		n := e.native.Load()
		if n == nil || n.committer == nil || n.codeStore == nil {
			t.Fatalf("a company hosting code built no committer or lifecycle store on its "+
				"data node: %+v", n)
		}
		if _, ok := OperatorCode(e); !ok {
			t.Fatal("OperatorCode answered false on a data node built with code.backend: gitlet")
		}
		answer := servesCodeReads(t, e)
		if len(answer.Repos) != 0 {
			t.Errorf("a company that declared no repository lists %+v", answer.Repos)
		}
		if answer.Position.Stream != (gitlet.Domain{}).Stream().Name {
			t.Errorf("the listing answered at %v, want a position on the code log", answer.Position)
		}
	})
	t.Run("hosting none", func(t *testing.T) {
		t.Parallel()
		e := newSandboxNode(t, parseCompany(t, nativeCleanupCompany))
		n := e.native.Load()
		if n == nil || n.codeReader == nil {
			t.Fatal("the premise: the code log's reader runs in every register")
		}
		if n.committer != nil || n.codeStore != nil {
			t.Error("a company hosting no code built a committer or a lifecycle store")
		}
		if _, ok := OperatorCode(e); ok {
			t.Error("OperatorCode answered true for a company that hosts no code")
		}
		_, err := e.router.Code().Read(t.Context(), staleRepos)
		var unserved *estate.ErrUnserved
		if !errors.As(err, &unserved) || !strings.Contains(unserved.Detail, "no native backend for code.read") {
			t.Errorf("a listing on a company hosting no code answered %v, want it unserved "+
				"as a node with no code half", err)
		}
	})
}

// A GITLET NODE'S PRESENCE ROW ADVERTISES ITS CACHE'S BACKGROUND BUDGET
// (Cache.BackgroundBudget) from its first beat, beside the status rather than
// in it, so a beat whose status read overran drops nothing a Gitlet node
// places maintenance by. A node without the gitlet role holds no cache and
// writes no such key.
//
// Mutations, each red: leave the GitBackground hook unset; fill it from the
// node's memory rather than its cache's budget; hand every node the hook.
func TestThePresenceAdvertisesTheCacheBudget(t *testing.T) {
	t.Parallel()
	const memory = int64(16) << 30
	t.Run("a Gitlet node", func(t *testing.T) {
		t.Parallel()
		e := bootSizedCodeNode(t, nil, memory)
		n := e.native.Load()
		if n == nil || n.gitCache == nil {
			t.Fatal("the premise: a node with every role, for a company hosting code, built no git cache")
		}
		budget := n.gitCache.BackgroundBudget()
		if budget <= 0 || budget >= memory {
			t.Fatalf("the premise: a %d-byte node's cache gives its background work %d bytes, want a part of "+
				"its memory", memory, budget)
		}
		row := presenceRow(t, e)
		if got, says := coord.GitBackgroundFromMeta(row.Meta); !says || got != budget {
			t.Errorf("the presence row advertises %d bytes of background budget (says %v), want the cache's "+
				"own %d", got, says, budget)
		}
		if status, ok := row.Meta[coord.StatusKey].(map[string]any); ok {
			if _, inside := status[coord.GitBackgroundKey]; inside {
				t.Error("the status carries the git budget too: a beat whose status overran would drop it")
			}
		}
	})
	t.Run("a node without the gitlet role", func(t *testing.T) {
		t.Parallel()
		e := bootSizedCodeNode(t, []string{"data", "ingress", "seats", "workers"}, memory)
		if n := e.native.Load(); n == nil || n.gitCache != nil {
			t.Fatalf("the premise: a node without the gitlet role holds no git cache (runtime %+v)", n)
		}
		if got, says := coord.GitBackgroundFromMeta(presenceRow(t, e).Meta); says {
			t.Errorf("a node without the gitlet role advertises %d bytes of background budget, want no key", got)
		}
	})
}

// THE EXECUTOR'S POOLS A NODE KEEPS BESIDE GITLET FOLLOW ITS ROLES: one
// running seats hosts their boxes, collecting at its turns (node.max_concurrent)
// and reading them for its peers at boxReadsHeld; one serving ingress answers
// people's transcript reads, with seats or without.
//
// Mutations, each red: hosting boxes whatever the roles, or on ingress rather
// than seats; reading for people on seats rather than ingress; the default
// turns whatever node.max_concurrent says.
func TestTheExecutorsPoolsANodeKeepsFollowItsRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		roles         []string
		maxConcurrent int
		want          executor.NodeWork
	}{
		{[]string{"seats", "gitlet"}, 0, executor.NodeWork{Boxes: true, Turns: node.DefaultMaxConcurrent,
			PeerReads: boxReadsHeld, ObjectBuffers: natsobj.BufferBytes}},
		{[]string{"data", "ingress", "gitlet"}, 0,
			executor.NodeWork{PersonReads: true, ObjectBuffers: natsobj.BufferBytes}},
		{[]string{"data", "seats", "ingress", "gitlet"}, 7, executor.NodeWork{Boxes: true, Turns: 7,
			PeerReads: boxReadsHeld, PersonReads: true, ObjectBuffers: natsobj.BufferBytes}},
		{[]string{"gitlet"}, 7, executor.NodeWork{ObjectBuffers: natsobj.BufferBytes}},
	} {
		boot := &config.Bootstrap{}
		boot.Node.Roles, boot.Node.MaxConcurrent = tc.roles, tc.maxConcurrent
		if got := gitWork(boot.Profile("node-a"), boot); got != tc.want {
			t.Errorf("roles %v, node.max_concurrent %d: the node runs %+v of the executor's pools, want %+v",
				tc.roles, tc.maxConcurrent, got, tc.want)
		}
	}
}

// EVERY NODE COUNTS ITS OBJECT STORE'S BUFFERS, its backend's own figure:
// the s3 backend's part buffers on a node whose files are in a bucket, the
// broker's put buffers and window elsewhere, whatever its roles.
//
// Mutations, each red: count none, count the s3 figure on the broker's
// backend, or the broker's on a bucket.
func TestEveryNodeCountsItsObjectStoresBuffers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		backend config.ObjectBackend
		want    int64
	}{
		{"", natsobj.BufferBytes},
		{config.ObjectBackendNATS, natsobj.BufferBytes},
		{config.ObjectBackendS3, s3obj.BufferBytes},
	} {
		for _, roles := range [][]string{{"gitlet"}, {"data", "ingress"}, {"seats"}} {
			boot := &config.Bootstrap{}
			boot.Node.Roles, boot.Store.Objects.Backend = roles, tc.backend
			if got := gitWork(boot.Profile("node-a"), boot).ObjectBuffers; got != tc.want || got == 0 {
				t.Errorf("roles %v on the %q backend count %d bytes of object buffers, want %d", roles,
					tc.backend, got, tc.want)
			}
		}
	}
}

// A NODE KEEPS THE EXECUTOR'S POOLS IT RUNS BEFORE GITLET'S SHARES: a node
// running seats gives its background work what one without them gives on the
// same memory left once each has kept its own pools, and the node running
// seats its stores' rebuilds, and less than one without seats of its memory.
// The transfer lane is pinned, so no budget moves with it.
//
// Mutation: pass no reserve, and the budget is the whole memory's.
func TestANodeKeepsTheExecutorsPoolsBeforeGitlet(t *testing.T) {
	t.Parallel()
	const memory = int64(16) << 30
	withoutSeats := []string{"data", "gitlet", "ingress", "workers"}
	sized := func(roles []string, memory int64) (budget, pools int64) {
		e := bootSizedCodeNode(t, roles, memory)
		n := e.native.Load()
		if n == nil || n.gitCache == nil {
			t.Fatalf("the premise: a node with roles %v, for a company hosting code, built no git cache", roles)
		}
		boot := testBootstrap(t)
		boot.Node.Roles = roles
		work := gitWork(boot.Profile("node-a"), &boot)
		// At the sets of stage buffers and the readings' budget the node kept.
		if sets := e.stageSets.Load(); sets != nil {
			work.LiveAdvances = sets.n
		}
		work.ReadingBudget = e.readingsBudget.Load()
		return n.gitCache.BackgroundBudget(), work.MemoryPools(memory) * 10 / 9
	}
	seats, seatsPools := sized(nil, memory)
	alone, alonePools := sized(withoutSeats, memory)
	// A node without seats of the memory a node running seats sizes Gitlet
	// by once its own pools and rebuilds are kept: the same budget, had both
	// kept theirs.
	left, _ := sized(withoutSeats, memory-seatsPools-executorkeep.StoreRoomAddressBytes+alonePools)
	if seats != left || alone <= seats || alonePools == 0 || seatsPools <= alonePools {
		t.Errorf("a %d-byte node running seats gives its background work %d, keeping %d; want %d, what a "+
			"node without seats keeping %d gives on the same memory left, and less than its %d",
			memory, seats, seatsPools, left, alonePools, alone)
	}
}

// bootSizedCodeNode boots a node with roles (nil: every role) for
// [gitletHostAlone], told it has memory bytes rather than the memory of the
// machine running the case (nodememory.Declare), its lanes declared
// (brokertest.GitletCacheIn), each of with applied to its options; it stops
// with t.
func bootSizedCodeNode(t *testing.T, roles []string, memory int64, with ...func(*Options)) *Engine {
	t.Helper()
	e, err := newSizedCodeNode(t, roles, memory, with...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

// newSizedCodeNode is [bootSizedCodeNode] handing New's refusal back.
func newSizedCodeNode(t *testing.T, roles []string, memory int64, with ...func(*Options)) (*Engine, error) {
	t.Helper()
	return newSizedCodeNodeIn(t.Context(), t, roles, memory, with...)
}

// newSizedCodeNodeIn is [newSizedCodeNode] booted under ctx.
func newSizedCodeNodeIn(ctx context.Context, t *testing.T, roles []string, memory int64,
	with ...func(*Options)) (*Engine, error) {
	t.Helper()
	b := testBootstrap(t)
	dir := brokertest.TempDir(t)
	b.Store.Path = filepath.Join(dir, "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(dir, "stream"))
	brokertest.GitletCacheIn(&b.Gitlet)
	b.Node.Roles = roles
	SeedStore(t, &b)
	company := parseCompany(t, gitletHostAlone)
	RequireNodeGit(t, &b, company)
	opts := Options{Bootstrap: &b, Company: company, ActivatedAt: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	for _, w := range with {
		w(&opts)
	}
	e, err := New(nodememory.Declare(ctx, nodememory.Fixed(memory)), opts)
	if err == nil {
		t.Cleanup(func() { e.Stop(context.WithoutCancel(ctx)) })
	}
	return e, err
}

// presenceRow starts e and is its presence lease as every peer reads it off
// the coordination store: the first beat lands inside Start, before the
// seat host's first sweep.
func presenceRow(t *testing.T, e *Engine) coord.Lease {
	t.Helper()
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	lease, err := e.backends.Coord.Get(t.Context(), coord.NodeResource(e.id))
	if err != nil || lease == nil {
		t.Fatalf("read the node's own presence lease: %v (%v)", lease, err)
	}
	return *lease
}

// A NODE IN A MAINTENANCE MODE DECIDES NO PUSH, ITS OWN OR A PEER'S.
//
// The mode promises the node appends nothing, so it holds a committer it never
// hands the estate server ([Engine.writeSide]): a proposal is refused as a node
// that ran nothing, and the router asks the repository's runner-up with the
// same push id. Reads are still answered: the mode stops writes, never the copy.
func TestAMaintenanceModeNodeRefusesAProposal(t *testing.T) {
	t.Parallel()
	e, _ := aNodeOf(t, gitletHostCompany, statelog.ModeMaintenance)
	if n := e.native.Load(); n == nil || n.committer == nil {
		t.Fatal("the premise: the runtime built a committer, which only the gate withholds")
	}
	servesCodeReads(t, e)
	push := gitlet.Proposal{
		PushID: uuid.Must(uuid.NewV7()).String(), RepoID: uuid.NewString(),
		Principal: gitlet.Principal{Kind: gitlet.PrincipalOperator, OperatorID: "op-1", Seat: "ceo"},
		Via:       gitlet.ViaGit, Node: e.id, ReceivedAt: time.Now().UTC(),
		Commands: []gitlet.Command{{Ref: "refs/heads/main", Old: gitlet.ZeroOID,
			New: "0123456789abcdef0123456789abcdef01234567"}},
	}
	if err := push.Validate(); err != nil {
		t.Fatalf("the premise: the proposal is one a committer would decide: %v", err)
	}
	res, err := e.router.Code().Propose(t.Context(), push)
	var unserved *estate.ErrUnserved
	if !errors.As(err, &unserved) || !strings.Contains(unserved.Detail, "publishes nothing") {
		t.Fatalf("a maintenance-mode node answered a proposal (%+v, %v), want it unserved "+
			"as a node that publishes nothing", res, err)
	}
}

// THE CODE LOG'S CENSUS COUNTS ITS GIT CLIENTS, WHATEVER THIS NODE HOSTS.
//
// Git clients' linearizable reads come beyond the seats', so held to the seats'
// term alone a five-seat company's code log fires census_drift at 1 300 git
// reads a day. The census adds the git reads the ceiling the stream HOLDS was
// sized for, never the Tier A figure ([stateLog.specOf]) that nothing applies
// to an existing stream; a pass that could not read that ceiling leaves the
// code log out rather than judge it by the seats' term alone.
//
// The term is the LOG'S, not this node's runtime's: the census is held against
// every node's barriers over the day, so a node built without code.backend:
// gitlet (the host turned off, or turned on but not yet restarted) counts it.
func TestTheCodeLogsCensusCountsItsGitClients(t *testing.T) {
	t.Parallel()
	const (
		ceiling = 1 << 30
		seats   = 5
	)
	week := 7 * 24 * time.Hour
	census := func(holds int64) int {
		return statelog.LinearizableReadsPerSeatDay*seats + collect.PinsPerDay +
			gitlet.GitReadsPerDay(holds, week)
	}
	t.Run("through the report, at the ceiling the stream holds", func(t *testing.T) {
		t.Parallel()
		e, _ := aRunningNodeOf(t, gitletHostCompany)
		s := e.core.Load().log
		running := s.Domain(gitlet.Domain{}.Name())
		// THE LOG IS RESIZED UNDER THE RUNNING NODE, as `crewlet retention
		// set-capacity` does: the stream holds half its spec, which stays.
		holds := running.spec.MaxBytes / 2
		if err := running.log.SetMaxBytes(t.Context(), uint64(holds)); err != nil {
			t.Fatalf("resize the code log: %v", err)
		}
		// PAST TWICE THE HELD CEILING'S CENSUS AND INSIDE TWICE THE SPEC'S:
		// the alarm fires only where the census follows the stream.
		barriers := 2*census(holds) + 1
		if barriers > 2*census(running.spec.MaxBytes) {
			t.Fatalf("the premise: %d barriers a day sit inside twice the spec's census %d",
				barriers, census(running.spec.MaxBytes))
		}
		recorder, err := metrics.New()
		if err != nil {
			t.Fatalf("recorder: %v", err)
		}
		recorder.Add(metrics.StatelogBarriersApplied, uint64(barriers),
			metrics.Attrs{"domain": gitlet.Domain{}.Name(), "stream": running.spec.Name})
		r := onDutysClock(&retention{
			metrics: recorder, state: s, fleet: e.backends.Fleet, nodeID: e.id,
			seats: func() int { return seats }, background: e.backgroundBarriers,
		})
		want := fmt.Sprintf("%d linearizable reads a day against the %d ",
			barriers, census(holds))
		detail, _ := codeLogDrift(r.Report(t.Context()).Alarms)
		if !strings.Contains(detail, want) {
			t.Errorf("census_drift said %q, want it to hold %d barriers a day against the "+
				"%d a stream holding %d bytes was sized for (%q) — the spec's %d bytes are "+
				"not what the stream holds", detail, barriers, census(holds), holds, want,
				running.spec.MaxBytes)
		}
	})
	// THE NODE'S OWN TRIM, ON A RUNTIME THAT HOSTS NO CODE: the fleet's git
	// reads still fill its window, whether the host was turned off before its
	// restart or turned on and it is not yet restarted.
	t.Run("through the report, on a runtime built without Gitlet", func(t *testing.T) {
		t.Parallel()
		recorder, err := metrics.New()
		if err != nil {
			t.Fatalf("recorder: %v", err)
		}
		e, _ := aRunningNodeWith(t, nativeCleanupCompany, Options{Metrics: recorder})
		n := e.native.Load()
		if n == nil || n.built.runsCode() {
			t.Fatal("the premise: the node runs a native runtime built without code.backend: gitlet")
		}
		r := e.retention.Load()
		if r == nil {
			t.Fatal("a node running the state log started no trim")
		}
		running := e.core.Load().log.Domain(gitlet.Domain{}.Name())
		// AT A CEILING THE TEST KNOWS, so the census it expects is a figure
		// rather than whatever this machine's free disk derived.
		const holds = 1 << 30
		if err := running.log.SetMaxBytes(t.Context(), holds); err != nil {
			t.Fatalf("resize the code log: %v", err)
		}
		name := gitlet.Domain{}.Name()
		// THE SEATS' TERM AT THE RATE THE REGISTER DECLARES, as the report
		// counts it: left out, the expected census is short and the control
		// below stays inside twice the report's own.
		reads, declared := readModel(gitlet.Domain{})
		if !declared {
			t.Fatal("the premise: the code domain declares no read model")
		}
		bare := statelog.Census{Reads: reads, Seats: r.seats(), Background: e.backgroundBarriers(name)}
		sized := bare
		sized.Clients = gitlet.GitReadsPerDay(holds, r.cfg.MinAge())
		censusDrift := func() (string, bool) {
			return codeLogDrift(r.Report(t.Context()).Alarms)
		}
		barriers := func(count int) {
			recorder.Add(metrics.StatelogBarriersApplied, uint64(count),
				metrics.Attrs{"domain": name, "stream": running.spec.Name})
		}
		const gitReads = 20_000
		// THE PREMISE: the seats' term and the collector's pins alone fire
		// on these reads, so a quiet census is the git term's doing.
		if gitReads <= statelog.CensusDriftFactor*bare.Expected() {
			t.Fatalf("the premise: %d git reads a day sit inside twice the %d the seats "+
				"and the collector were sized for", gitReads, bare.Expected())
		}
		barriers(gitReads)
		if detail, fired := censusDrift(); fired {
			t.Errorf("census_drift fired on a node whose runtime hosts no code: %s — the "+
				"barriers it counts are the fleet's, and the code log's ceiling was sized "+
				"for its git clients whatever this node hosts", detail)
		}
		// THE CONTROL: past twice the census the log was sized for, it fires,
		// naming that census — so the quiet above is the code log judged with
		// its git term, never the code log left out.
		barriers(2*sized.Expected() + 1 - gitReads)
		want := fmt.Sprintf(" against the %d ", sized.Expected())
		if detail, _ := censusDrift(); !strings.Contains(detail, want) {
			t.Errorf("past twice its census the code log's alarm said %q, want it to "+
				"name the %d its ceiling was sized for (%q)", detail, sized.Expected(), want)
		}
	})
	for name, tc := range map[string]struct {
		holds    uint64
		read     bool
		expected int
		sized    bool
	}{
		"the ceiling the code log's stream holds": {
			holds: ceiling, read: true, expected: census(ceiling), sized: true,
		},
		"a pass that could not read the code log's ceiling": {
			holds: 0, read: false, expected: 0, sized: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recorder, err := metrics.New()
			if err != nil {
				t.Fatalf("recorder: %v", err)
			}
			spec := gitlet.Domain{}.Stream()
			// A SPEC UNLIKE THE CEILING HELD: the census reads the
			// stream's, so this figure must change nothing.
			spec.MaxBytes = 64 << 30
			recorder.Add(metrics.StatelogBarriersApplied, 20_000,
				metrics.Attrs{"domain": gitlet.Domain{}.Name(), "stream": spec.Name})
			e := &Engine{objects: &objectStore{}}
			running := &runningLog{domain: gitlet.Domain{}, spec: spec}
			r := onDutysClock(&retention{
				metrics: recorder,
				state:   runsLogs(&stateLog{}, running),
				seats:   func() int { return seats }, background: e.backgroundBarriers,
			})
			c, counted := r.census([]*runningLog{running})[gitlet.Domain{}.Name()]
			if !counted {
				t.Fatal("the code log has no census half: a log a read appends to is counted")
			}
			expected, sized := c.expectedAt(tc.holds, tc.read, week)
			if sized != tc.sized || expected != tc.expected {
				t.Errorf("the census is sized %v expecting %d a day, want sized %v expecting %d",
					sized, expected, tc.sized, tc.expected)
			}
			if c.reads != 20_000 {
				t.Errorf("the census counted %d barriers on the code log's stream, want 20000",
					c.reads)
			}
			// AND THE LOG'S OWN READING, as the report hands it on: a census
			// the pass could not size is left out, never judged by its seats.
			reading := statelog.Reading{}
			if sized {
				reading.LinearizableReads, reading.LinearizableReadsExpected = c.reads, expected
			}
			fired := false
			for _, alarm := range statelog.Evaluate(reading) {
				fired = fired || alarm.Kind == statelog.KindCensusDrift
			}
			if fired {
				t.Errorf("census_drift fired at 20 000 git reads a day against %d, want quiet",
					expected)
			}
		})
	}
	// NO OTHER LOG declares readers beyond the seats and the engine's own
	// passes.
	for _, d := range registeredDomains() {
		isCode := d.Name() == gitlet.Domain{}.Name()
		if declares := clientBarriers(d.Name()) != nil; declares != isCode {
			t.Errorf("the %s log's census has a client term: %v, want one on the code "+
				"log alone", d.Name(), declares)
		}
	}
}

// codeLogDrift is the code log's own entry under a report's census_drift
// alarm: its detail, and whether the alarm lists the code log at all. The
// alarm is PER LOG ([statelog.AlarmDomain]), so the alarm's own detail is
// whichever log is furthest past its census and names no log.
func codeLogDrift(alarms []statelog.Alarm) (string, bool) {
	for _, alarm := range alarms {
		if alarm.Kind != statelog.KindCensusDrift {
			continue
		}
		for _, d := range alarm.Domains {
			if slices.Contains(d.Domains, (gitlet.Domain{}).Name()) {
				return d.Detail, true
			}
		}
	}
	return "", false
}

// gitletHostLimited is [gitletHostCompany] with every code.limits field set, a
// retention of a year, and merges held to maintainers at least.
const gitletHostLimited = nativeCleanupCompany + `code:
  backend: gitlet
  deleted_retention_days: 365
  merge_by_floor: maintainers
  limits:
    max_push_bytes: 67108864
    max_blob_bytes: 1048576
    repo_max_bytes: 2147483648
    pushes_per_seat_day: 40
`

// A REVISION THAT TURNS GITLET OFF LEAVES THE RUNNING HOST ITS SETTINGS
// — the committer its limits and the retention duty its retention.
//
// That revision must drop `code.limits` and `code.deleted_retention_days`
// (refused without `code.backend: gitlet`), yet a runtime built with the host
// serves it until a restart ([backendSwitches]). Read off that revision, the
// still-running host would fall to the defaults: far looser caps, a writers'
// merge floor, and a week's retention for repositories kept for a year. The
// settings in force are the newest activated revision's that hosted code,
// carried from epoch to epoch; a revision that hosts code again brings its own.
func TestTheCodeSettingsOutliveTheRevisionThatTurnsTheHostOff(t *testing.T) {
	t.Parallel()
	e := newSandboxNode(t, parseCompany(t, gitletHostLimited))
	capped := gitlet.Limits{MaxPushBytes: 64 << 20, MaxBlobBytes: 1 << 20, RepoMaxBytes: 2 << 30,
		PushesPerSeatDay: 40, MergeByFloor: gitlet.MergeByMaintainers}
	year := 365 * 24 * time.Hour
	if got := e.codeLimits(); got != capped {
		t.Fatalf("the premise: a company hosting code with limits is held to %+v, want %+v",
			got, capped)
	}
	if got := e.codeDeletedRetention(); got != year {
		t.Fatalf("the premise: a company keeping deleted repositories a year purges after %v", got)
	}
	applyOK(t, e, nativeCleanupCompany)
	if n := e.native.Load(); n == nil || n.committer == nil || !n.built.runsCode() {
		t.Fatal("the premise: the runtime built with Gitlet keeps its committer " +
			"until a restart")
	}
	if got := e.codeLimits(); got != capped {
		t.Errorf("after a revision turned Gitlet off, the committer it leaves "+
			"running is held to %+v, want the last hosting revision's %+v", got, capped)
	}
	if got := e.codeDeletedRetention(); got != year {
		t.Errorf("after a revision turned Gitlet off, the retention duty it leaves "+
			"running purges after %v, want the last hosting revision's %v", got, year)
	}
	// A LATER REVISION THAT CHANGES SOMETHING ELSE carries them on.
	applyOK(t, e, strings.Replace(nativeCleanupCompany, "name: Acme", "name: Acme Co", 1))
	if got := e.codeLimits(); got != capped {
		t.Errorf("a second revision without Gitlet held the committer to %+v, "+
			"want %+v carried on", got, capped)
	}
	if got := e.codeDeletedRetention(); got != year {
		t.Errorf("a second revision without Gitlet purges after %v, want %v carried on",
			got, year)
	}
	applyOK(t, e, gitletHostCompany)
	if got := e.codeLimits(); got != gitlet.DefaultLimits() {
		t.Errorf("a revision hosting code again with no limits is held to %+v, want the "+
			"defaults %+v", got, gitlet.DefaultLimits())
	}
	if got, want := e.codeDeletedRetention(), (config.Code{}).DeletedRetention(); got != want {
		t.Errorf("a revision hosting code again with no retention purges after %v, want the "+
			"default %v", got, want)
	}
}
