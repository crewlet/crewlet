package gitletcluster_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/rendezvous"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Not t.Parallel(): two three-member clusters at once on one runner is the
// contention internal/solo exists to remove.

// TestGitletPassesTheFleetSuiteOnTheBroker runs the multi-node cases no
// object store can change (gitlettest.MemberFleetCases) with the broker's own
// store: one bucket, reached by each member through its own broker client, as
// a fleet's data nodes reach it. The store half runs on a cluster of its own
// (TestTheCodeHostPassesTheStoreCasesOnTheBroker), so the two halves are two
// tests a runner may be dealt apart rather than one chain of waits.
func TestGitletPassesTheFleetSuiteOnTheBroker(t *testing.T) {
	gitlettest.RunFleet(t, gitlettest.MemberFleetCases,
		func(t *testing.T) gitlettest.Cluster { return startCluster(t, "nats") })
}

// TestTheCodeHostPassesTheStoreCasesOnTheBroker runs the multi-node cases
// whose claim the object store can change (gitlettest.StoreFleetCases) with
// the broker's own store.
func TestTheCodeHostPassesTheStoreCasesOnTheBroker(t *testing.T) {
	gitlettest.RunFleet(t, gitlettest.StoreFleetCases,
		func(t *testing.T) gitlettest.Cluster { return startCluster(t, "nats") })
}

// TestTheCodeHostPassesTheFleetSuiteOnS3 runs the same store cases on an
// in-process S3 bucket, the production store, whose puts go in parts and
// reads in ranges. The member cases are the broker run's alone
// (gitlettest.FleetCases says why).
func TestTheCodeHostPassesTheFleetSuiteOnS3(t *testing.T) {
	gitlettest.RunFleet(t, gitlettest.StoreFleetCases,
		func(t *testing.T) gitlettest.Cluster { return startCluster(t, "s3") })
}

// EVERY PUSH OF A REPOSITORY IS APPENDED BY ITS COMMITTER, WHICHEVER MEMBER
// RECEIVED IT: for each of sixteen repositories a push through every member,
// and only the repository's committer (the first of its rendezvous order over
// the running members) appends. A router asking its own member first would
// have three committers contend at the broker. A COMPACTION, keyed by the same
// repository id, asked through every member at once is appended once, by the
// committer alone (ADR-0090).
func TestEveryMemberRoutesARepositoryToOneCommitter(t *testing.T) {
	const repos = 16
	c := startCluster(t, "nats")
	declared := make([]gitlet.Declared, repos)
	for i := range declared {
		declared[i] = gitlet.Declared{Name: fmt.Sprintf("route-%02d", i), Settings: gitlettest.Settings()}
	}
	c.Declare(t, declared...)
	if err := c.Settle(t.Context()); err != nil {
		t.Fatalf("settle the fleet: %v", err)
	}
	p := gitlettest.NewPerson(t, c, "ceo")
	work := p.Init()
	p.Commit(work, map[string]string{"README.md": "base\n"}, "base")
	members := c.DataNodes()
	for _, d := range declared {
		rows, err := c.Rows(t.Context(), d.Name, gitlettest.Linearizable)
		if err != nil {
			t.Fatalf("the rows of %s: %v", d.Name, err)
		}
		committer := c.Committer(rows.Repo.ID)
		before := map[string]int{}
		for _, m := range members {
			before[m] = c.Appends(m)
		}
		results := make([]gitlettest.Pushed, len(members))
		var wg sync.WaitGroup
		for i, m := range members {
			url := urlOf(t, c, m, d.Name)
			wg.Go(func() { results[i] = p.Push(t.Context(), work, url, fmt.Sprintf("main:refs/heads/via-%s", m)) })
		}
		wg.Wait()
		for i, res := range results {
			if res.Err != nil {
				t.Errorf("%s: the push through %s: %s", d.Name, members[i], res)
			}
		}
		for _, m := range members {
			grew := c.Appends(m) - before[m]
			switch {
			case m == committer && grew == 0:
				t.Errorf("%s: its committer %s appended none of the pushes received by %v", d.Name, m, members)
			case m != committer && grew != 0:
				t.Errorf("%s: %s appended %d records, and the repository's committer is %s", d.Name, m, grew,
					committer)
			}
		}
	}
	compactionMeetsTheCommitter(t, c, p)
}

// compactionMeetsTheCommitter is TestEveryMemberRoutesARepositoryToOneCommitter's
// compaction: a repository of two pushes' packs, merged into one bundle stored
// as a compaction's output, proposed through every member at once under one
// compaction id — appended once, by the repository's committer alone.
func compactionMeetsTheCommitter(t *testing.T, c *cluster, p *gitlettest.Person) {
	t.Helper()
	const name = "route-compaction"
	c.Declare(t, gitlet.Declared{Name: name, Settings: gitlettest.Settings()})
	members := c.DataNodes()
	work := p.Init()
	var head string
	for i := range 2 {
		head = p.Commit(work, map[string]string{"README.md": fmt.Sprintf("compaction %d\n", i)}, "compaction")
		if res := p.Push(t.Context(), work, urlOf(t, c, members[0], name), "HEAD:refs/heads/main"); res.Err != nil {
			t.Fatalf("the push to %s: %s", name, res)
		}
	}
	rows, err := c.Rows(t.Context(), name, gitlettest.Linearizable)
	if err != nil {
		t.Fatalf("the rows of %s: %v", name, err)
	}
	if len(rows.Packs) != 2 {
		t.Fatalf("%s holds %d packs after two pushes, want two", name, len(rows.Packs))
	}
	retire := []string{rows.Packs[0].PackID, rows.Packs[1].PackID}
	slices.Sort(retire)
	dir := gittest.Empty(t)
	checksum := gittest.Pack(t, p.Git(), dir, work, head)
	path := filepath.Join(dir, "objects", "pack", "pack-"+checksum+".pack")
	id := statelog.NewOpID(time.Now(), "")
	out, err := gitlet.LayBundle(gitlet.DeriveOutputPackID(id, 0), path, checksum)
	if err != nil {
		t.Fatal(err)
	}
	objects, err := objstore.NewStore(c.Objects())
	if err != nil {
		t.Fatal(err)
	}
	if err := gitlet.StoreBundle(t.Context(), objects, path, out, nil); err != nil {
		t.Fatal(err)
	}
	proposal := gitlet.CompactionProposal{Compaction: gitlet.Compaction{RepoID: rows.Repo.ID, CompactionID: id,
		Node: members[0], Seen: rows.Position, Retire: retire, Add: []gitlet.PackRef{*out}}}
	committer := c.Committer(rows.Repo.ID)
	before := map[string]int{}
	for _, m := range members {
		before[m] = c.Appends(m)
	}
	results := make([]gitlet.CompactResult, len(members))
	errs := make([]error, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() { results[i], errs[i] = c.member(t, m).router.Load().Code().Compact(t.Context(), proposal) })
	}
	wg.Wait()
	for i, res := range results {
		if errs[i] != nil || res.Outcome != statelog.OutcomeApplied {
			t.Errorf("the compaction asked through %s: %+v, %v; want applied, every ask collapsed onto one record",
				members[i], res, errs[i])
		}
	}
	for _, m := range members {
		grew := c.Appends(m) - before[m]
		switch {
		case m == committer && grew != 1:
			t.Errorf("the committer %s appended %d records for one compaction asked through every member, want one",
				m, grew)
		case m != committer && grew != 0:
			t.Errorf("%s appended %d records of a compaction, and the repository's committer is %s", m, grew,
				committer)
		}
	}
}

// TWO NODES QUEUE ONE CHECK: two members queueing the same attempt at once,
// each under its own operation id, meet at the repository's committer, whose
// checks writer decides them in turn: the first appends, the second is
// answered from the attempt's row, and the fleet holds ONE queued row,
// appended once.
//
// Mutation: answer the attempt queued already by appending again, and the
// committer appends twice for one attempt — red.
func TestTwoNodesQueueOneCheck(t *testing.T) {
	const name = "checks-one-row"
	c := startCluster(t, "nats")
	c.Declare(t, gitlet.Declared{Name: name, Settings: gitlettest.Settings()})
	if err := c.Settle(t.Context()); err != nil {
		t.Fatalf("settle the fleet: %v", err)
	}
	rows, err := c.Rows(t.Context(), name, gitlettest.Linearizable)
	if err != nil {
		t.Fatalf("the rows of %s: %v", name, err)
	}
	repo := rows.Repo.ID
	members := c.DataNodes()
	committer := c.Committer(repo)
	before := map[string]int{}
	for _, m := range members {
		before[m] = c.Appends(m)
	}
	key := gitlet.CheckKey{RepoID: repo, OID: "1111111111111111111111111111111111111111", Target: "refs/heads/main", Name: "unit", Attempt: 1}
	askers := members[:2]
	results := make([]gitlet.ChecksResult, len(askers))
	errs := make([]error, len(askers))
	var wg sync.WaitGroup
	for i, m := range askers {
		req := gitlet.ChecksRequest{OpID: statelog.NewOpID(time.Now(), "code_check_dispatch"),
			Queued: &gitlet.CheckQueued{CheckKey: key, Purpose: gitlet.PurposeTip,
				Def:    &gitlet.CheckDef{Name: "unit", Run: "make test", TimeoutSeconds: 600},
				Reason: gitlet.QueueDispatch, QueuedAt: time.Now().UTC()}}
		wg.Go(func() { results[i], errs[i] = c.member(t, m).router.Load().Code().Checks(t.Context(), req) })
	}
	wg.Wait()
	unchanged := 0
	for i, res := range results {
		if errs[i] != nil || res.Outcome != statelog.OutcomeApplied || res.Row == nil ||
			res.Row.State != gitlet.CheckStateQueued {
			t.Fatalf("the dispatch asked through %s answered (%+v, %v), want applied with the queued row",
				askers[i], res, errs[i])
		}
		if res.Unchanged {
			unchanged++
		}
	}
	if unchanged != 1 {
		t.Errorf("%d of the two dispatches were answered from the row, want the second of them", unchanged)
	}
	for _, m := range members {
		grew := c.Appends(m) - before[m]
		switch {
		case m == committer && grew != 1:
			t.Errorf("the committer %s appended %d records for one attempt queued twice, want one", m, grew)
		case m != committer && grew != 0:
			t.Errorf("%s appended %d records of a check, and the repository's committer is %s", m, grew,
				committer)
		}
	}
	read, err := c.member(t, members[len(members)-1]).router.Load().Code().Read(t.Context(), gitlet.ReadQuery{
		Kind: gitlet.ReadChecks, Repo: name, Checks: &gitlet.CheckQuery{OID: key.OID}, Fresh: gitlettest.Linearizable,
		Asker: gitlet.Principal{Kind: gitlet.PrincipalOperator, OperatorID: "pat:ceo", Seat: "ceo"}})
	if err != nil {
		t.Fatalf("read the commit's checks: %v", err)
	}
	if len(read.Checks) != 1 || read.Checks[0].CheckKey != key || read.Checks[0].State != gitlet.CheckStateQueued {
		t.Fatalf("the fleet holds %+v for the attempt, want one queued row", read.Checks)
	}
}

// EVERY MEMBER ROUTES A GIT READ TO ONE HOME (ADR-0089): a read by object id
// through any member's router is answered by the repository's home alone (the
// first of its rendezvous order over the running members; the home's own
// router answers in process); with the home KILLED, by its runner-up,
// whichever survivor asked. A router asking its own member first would warm a
// copy of every repository on every member.
func TestEveryMemberRoutesAGitReadToOneHome(t *testing.T) {
	c := startCluster(t, "nats")
	c.Declare(t, gitlet.Declared{Name: "read-home", Settings: gitlettest.Settings()})
	if err := c.Settle(t.Context()); err != nil {
		t.Fatalf("settle the fleet: %v", err)
	}
	rows, err := c.Rows(t.Context(), "read-home", gitlettest.Linearizable)
	if err != nil {
		t.Fatalf("the rows of read-home: %v", err)
	}
	members := c.DataNodes()
	order := rendezvous.Order(rows.Repo.ID, members)
	home, runnerUp := order[0], order[1]
	p := gitlettest.NewPerson(t, c, "ceo")
	work := p.Init()
	head := p.Commit(work, map[string]string{"README.md": "home\n"}, "home")
	if res := p.Push(t.Context(), work, urlOf(t, c, home, "read-home"), "HEAD:refs/heads/main"); res.Err != nil {
		t.Fatalf("the push through the home %s: %s", home, res)
	}
	q := gitlet.GitQuery{Kind: gitlet.GitTree, RepoID: rows.Repo.ID, Asker: gitlettest.Reader,
		Tree: &gitlet.TreeQuery{Rev: head}}
	answered := func() map[string]int64 {
		out := map[string]int64{}
		for _, m := range members {
			out[m] = c.gitAnswered(t, m)
		}
		return out
	}
	for _, via := range members {
		before := answered()
		if a, err := c.GitReadThrough(t.Context(), via, q); err != nil || a.Tree == nil {
			t.Fatalf("the read through %s = (%+v, %v), want the repository's root listing", via, a.Tree, err)
		}
		after := answered()
		for _, m := range members {
			want := before[m]
			if m == home {
				want++
			}
			if after[m] != want {
				t.Errorf("the read through %s was answered %d times by %s, want it answered by the home %s "+
					"alone", via, after[m]-before[m], m, home)
			}
		}
	}

	c.Kill(t, home)
	defer c.Restart(t, home)
	before := answered()
	deadline := time.Now().Add(time.Minute)
	for served := false; !served; {
		for _, via := range order[1:] {
			if _, err := c.GitReadThrough(t.Context(), via, q); err == nil {
				served = true
				break
			}
		}
		if !served && time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
			t.Fatalf("no read was served within a minute of the home %s's death", home)
		}
		if !served {
			time.Sleep(100 * time.Millisecond) //fixedwait:liveness
		}
	}
	after := answered()
	if after[runnerUp] <= before[runnerUp] || after[order[2]] != before[order[2]] {
		t.Errorf("with the home %s dead, the reads were answered %d times by its runner-up %s and %d times "+
			"by %s, want the runner-up alone", home, after[runnerUp]-before[runnerUp], runnerUp,
			after[order[2]]-before[order[2]], order[2])
	}
}

// urlOf is the repository called name's URL through member node.
func urlOf(t *testing.T, c *cluster, node, name string) string {
	t.Helper()
	for _, n := range c.Nodes() {
		if n.ID() == node {
			return n.URL() + "/git/" + name
		}
	}
	t.Fatalf("member %s serves no git", node)
	return ""
}
