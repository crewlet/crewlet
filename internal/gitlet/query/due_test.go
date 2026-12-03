package query_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/gitlet/query"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// cutPool is a query.Pool whose processes of command wait until their context
// ends (a lane busy past it, or a run outlasting it), then end as gitproc ends
// a run its caller ended, the cause wrapped and noted in ended, where set. One
// entering makes the read's answer due, where due is set. Every other process
// runs on the pool beneath.
type cutPool struct {
	query.Pool
	command string
	ended   *endings
	due     context.CancelCauseFunc
}

func (p cutPool) Run(ctx context.Context, c gitproc.Cmd) (gitproc.Result, error) {
	if c.Args[0] != p.command {
		return p.Pool.Run(ctx, c)
	}
	if p.due != nil {
		p.due(gitlet.ErrAnswerDue)
	}
	<-ctx.Done()
	p.ended.note(ctx)
	return gitproc.Result{Exit: -1}, fmt.Errorf("gitproc: git %s was ended by its caller: %w", c.Args[0],
		context.Cause(ctx))
}

// dueAfter is a query.Pool that runs every process on the pool beneath, and
// makes the read's answer due once a process of command has returned.
type dueAfter struct {
	query.Pool
	command string
	due     context.CancelCauseFunc
}

func (p dueAfter) Run(ctx context.Context, c gitproc.Cmd) (gitproc.Result, error) {
	res, err := p.Pool.Run(ctx, c)
	if c.Args[0] == p.command {
		p.due(gitlet.ErrAnswerDue)
	}
	return res, err
}

// endings is what ended each wait a case held until its context ended: the
// held wait's own record of its end, which no clock is read for.
type endings struct {
	mu     sync.Mutex
	causes []error
}

// note keeps what ended ctx; a nil endings keeps nothing.
func (e *endings) note(ctx context.Context) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.causes = append(e.causes, context.Cause(ctx))
}

// fellDue is nil where a held wait was ended, and every one by its read's
// answer falling due (gitlet.ErrAnswerDue), and says what ended one otherwise.
func (e *endings) fellDue() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.causes) == 0 {
		return errors.New("no held wait was ended")
	}
	for _, cause := range e.causes {
		if !errors.Is(cause, gitlet.ErrAnswerDue) {
			return fmt.Errorf("a held wait was ended by %w", cause)
		}
	}
	return nil
}

// A READ WHOSE ANSWER FALLS DUE SAYS SO WHILE ITS ASKER LISTENS. Its context
// ends with gitlet.AnswerBy's cause, gitlet.ErrAnswerDue, on the held wait's own
// signal (TestAReadIsServedUntilItsAnswerIsDue holds AnswerBy's instant), and
// each wait held past it (its copy's sync, its share unit, a check of what it
// names, its own git) answers ErrGitUnready naming the wait: a busy node, not a
// gone one. Its own git ended so is NEVER too large: it had less than its
// budget. A caller that goes away gets its own ending. Each wait is seen ended
// by the due instant (endings; the share's unready count, which skips a take its
// caller ended), never its own bound (the sync's minute, gitlet.GitShareWait).
//
// Mutations, each its row red: answer the due instant's end with the context's
// error, or own git's run as too large; a sync or take waited to its own bound.
func TestAReadWhoseAnswerFallsDueSaysSoWhileItsAskerListens(t *testing.T) {
	t.Parallel()
	x := newFixture(t, gitlettest.SoloOptions{}, gitlettest.Settings())
	x.f.Declare(t, gitlet.Declared{Name: "beta", Settings: gitlettest.Settings()})
	head := x.commit(map[string]string{"f": "1\n"}, "one")
	x.push("beta", "main")
	warm, cold := x.repo(gitlettest.RepoName), x.repo("beta")
	node := x.f.Nodes()[0]

	// A SHARE OF ONE UNIT, HELD: a take waits gitlet.GitShareWait, and counts
	// unready if it runs out.
	takes, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	held := gitlet.NewGitShare(node.ID(), 2, takes)
	unit, err := held.Take(t.Context(), gitlet.SeatWorkRead)
	if err != nil {
		t.Fatal(err)
	}
	defer unit()
	shareWaitedOut := func() error {
		for _, s := range takes.Read() {
			if s.Name == metrics.CodeSeatworkWaits && s.Attrs["outcome"] == "unready" && s.Count > 0 {
				return fmt.Errorf("a take was ended by the share's own wait (%d of them)", s.Count)
			}
		}
		return nil
	}

	syncs, checks, runs := &endings{}, &endings{}, &endings{}
	for name, tc := range map[string]struct {
		// o is the read's options, handed what makes its answer due: the
		// held wait's entry, or for the share the check that comes before it.
		o     func(due context.CancelCauseFunc) query.Options
		repo  string
		want  gitlet.UnreadyReason
		ended func() error
	}{
		"its copy's sync": {func(due context.CancelCauseFunc) query.Options {
			return query.Options{Cache: &holdingCache{Cache: node.Cache(), repo: cold, entered: make(chan struct{}),
				released: make(chan struct{}), ended: syncs, due: due}}
		}, cold, gitlet.UnreadySyncing, syncs.fellDue},
		"its unit of the share": {func(due context.CancelCauseFunc) query.Options {
			return query.Options{Share: held, Git: dueAfter{Pool: node.Pool(), command: "cat-file", due: due}}
		}, warm, gitlet.UnreadyShare, shareWaitedOut},
		"a check of what it names": {func(due context.CancelCauseFunc) query.Options {
			return query.Options{Git: cutPool{Pool: node.Pool(), command: "cat-file", ended: checks, due: due}}
		}, warm, gitlet.UnreadyShare, checks.fellDue},
		"its own git, run or waiting": {func(due context.CancelCauseFunc) query.Options {
			return query.Options{Git: cutPool{Pool: node.Pool(), command: "ls-tree", ended: runs, due: due}}
		}, warm, gitlet.UnreadyShare, runs.fellDue},
	} {
		ctx, due := context.WithCancelCause(t.Context())
		s := x.server(0, tc.o(due))
		query.SetSyncWait(s, time.Minute)
		_, err := s.Read(ctx, treeQ(tc.repo, gitlet.TreeQuery{Rev: head}))
		due(nil)
		switch ended := tc.ended(); {
		case errors.Is(err, gitlet.ErrSliceTooLarge):
			t.Errorf("%s: a read the answer's due instant ended there = %v, want it unready: it had less than "+
				"its budget, and a node with the time would answer it", name, err)
		case !unready(err, tc.want):
			t.Errorf("%s: a read the answer's due instant ended there = %v, want ErrGitUnready{%s}", name, err,
				tc.want)
		case ended != nil:
			t.Errorf("%s: %v, where the answer's due instant was to end it, a margin before its asker's "+
				"deadline: nobody heard the answer", name, ended)
		}
	}

	// A CALLER THAT GOES AWAY is answered its own ending, not unready: it
	// leaves once the read is held on its sync.
	hold := &holdingCache{Cache: node.Cache(), repo: cold, entered: make(chan struct{}),
		released: make(chan struct{})}
	s := x.server(0, query.Options{Cache: hold})
	query.SetSyncWait(s, time.Minute)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	go func() {
		<-hold.entered
		leave()
	}()
	if _, err := s.Read(ctx, treeQ(cold, gitlet.TreeQuery{Rev: head})); !errors.Is(err, context.Canceled) {
		t.Errorf("a read whose caller went away = %v, want the caller's own ending", err)
	}
}

// budgetPool is a query.Pool recording each process's deadline by git
// command and running it on the pool beneath, reporting a command in took as
// taking that long and answering ends as gitproc answers a run killed at its
// deadline.
type budgetPool struct {
	query.Pool
	took map[string]time.Duration
	ends string

	mu    sync.Mutex
	given map[string][]time.Duration
}

func (p *budgetPool) Run(ctx context.Context, c gitproc.Cmd) (gitproc.Result, error) {
	command := c.Args[0]
	p.mu.Lock()
	if p.given == nil {
		p.given = map[string][]time.Duration{}
	}
	p.given[command] = append(p.given[command], c.Deadline)
	p.mu.Unlock()
	if command == p.ends {
		return gitproc.Result{Exit: -1, Took: c.Deadline}, fmt.Errorf("gitproc: git %s ran past its %v deadline "+
			"and was killed: %w", command, c.Deadline, gitproc.ErrDeadline)
	}
	res, err := p.Pool.Run(ctx, c)
	if took, ok := p.took[command]; ok {
		res.Took = took
	}
	return res, err
}

// deadlines is every deadline command's processes were given, in order.
func (p *budgetPool) deadlines(command string) []time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.given[command])
}

// A READ'S OWN GIT HAS ONE BUDGET ITS PROCESSES SHARE (gitproc.ReadDeadline):
// each is handed what the ones before left, so a comparison's merge base that
// ran six seconds leaves its count four, and a patch's lookup, though it ends
// its own run, charges the diff-pairs after it. Checks of what the read names
// run first, to their own bounds, charged nothing. A process ended at the
// budget's end is the read too large, naming the narrowing. The due instant
// ends a run through its context (unready), never through a deadline cut to
// it, which would answer it too large. Every read hides the memo (memoless),
// which would answer a repeated page with no git.
//
// Mutations, each red: every process given the whole budget; the checks
// charged; a deadline cut to the asker's attempt; a self-ended lookup free.
func TestAReadsOwnGitHasOneBudgetItsProcessesShare(t *testing.T) {
	t.Parallel()
	x := newFixture(t, gitlettest.SoloOptions{}, gitlettest.Settings())
	first := x.commit(map[string]string{"f": "1\n"}, "one")
	second := x.commit(map[string]string{"f": "2\n"}, "two")
	repo := x.repo(gitlettest.RepoName)
	node := x.f.Nodes()[0]
	unkept := memoless{node.Cache()}

	shared := &budgetPool{Pool: node.Pool(),
		took: map[string]time.Duration{"cat-file": 3 * time.Second, "merge-base": 6 * time.Second}}
	s := x.server(0, query.Options{Git: shared, Cache: unkept})
	if _, err := s.Read(t.Context(), compareQ(repo, first, second)); err != nil {
		t.Fatalf("a comparison = %v", err)
	}
	if got := shared.deadlines("cat-file"); len(got) != 1 || got[0] != gitproc.ReadDeadline {
		t.Errorf("the check of what the comparison names was given %v, want its own whole bound %v", got,
			gitproc.ReadDeadline)
	}
	if got := shared.deadlines("merge-base"); len(got) != 1 || got[0] != gitproc.ReadDeadline {
		t.Errorf("the merge base, the read's own git's first process, was given %v, want the whole budget %v: "+
			"the check before it is charged nothing", got, gitproc.ReadDeadline)
	}
	if got := shared.deadlines("rev-list"); len(got) != 1 || got[0] != gitproc.ReadDeadline-6*time.Second {
		t.Errorf("the count of each side, after a merge base that ran six seconds, was given %v, want the %v "+
			"it left", got, gitproc.ReadDeadline-6*time.Second)
	}
	if got := shared.deadlines("diff-tree"); len(got) != 1 || got[0] <= 0 ||
		got[0] >= gitproc.ReadDeadline-6*time.Second {
		t.Errorf("the stat, after both walks, was given %v, want what the two left of the budget", got)
	}

	// A PATCH'S LOOKUP IS ITS OWN GIT, though it ends its run itself: the
	// diff-pairs after it is given what it left.
	patched := &budgetPool{Pool: node.Pool(), took: map[string]time.Duration{"diff-tree": 4 * time.Second}}
	s = x.server(0, query.Options{Git: patched, Cache: unkept})
	if _, err := s.Read(t.Context(), diffQ(repo, gitlet.DiffQuery{Base: first, Head: second, File: "f"})); err != nil {
		t.Fatalf("a patch = %v", err)
	}
	if got := patched.deadlines("diff-pairs"); len(got) != 1 || got[0] != gitproc.ReadDeadline-4*time.Second {
		t.Errorf("the patch's diff-pairs, after a lookup that ran four seconds, was given %v, want the %v it left",
			got, gitproc.ReadDeadline-4*time.Second)
	}

	spent := &budgetPool{Pool: node.Pool(), ends: "rev-list"}
	_, err := x.server(0, query.Options{Git: spent, Cache: unkept}).Read(t.Context(), compareQ(repo, first, second))
	if !errors.Is(err, gitlet.ErrSliceTooLarge) || !errorHas(err, "compare commits closer together") {
		t.Errorf("a comparison whose count ran out the budget = %v, want it too large, naming the narrowing", err)
	}

	// FIVE SECONDS FROM ITS DUE INSTANT: half the budget, so a deadline cut
	// to it shows, and far more than a warm listing takes.
	listing := &budgetPool{Pool: node.Pool()}
	ctx, cancel := gitlet.AnswerBy(t.Context(), time.Now().Add(gitlet.ReplyMargin+5*time.Second))
	defer cancel()
	s = x.server(0, query.Options{Git: listing, Cache: unkept})
	if _, err := s.Read(ctx, treeQ(repo, gitlet.TreeQuery{Rev: second})); err != nil {
		t.Fatalf("a listing five seconds from its answer's due instant = %v", err)
	}
	if got := listing.deadlines("ls-tree"); len(got) != 1 || got[0] != gitproc.ReadDeadline {
		t.Errorf("a listing five seconds from its answer's due instant was given %v, want the whole budget %v: "+
			"the due instant ends a run through its context, unready, never through a deadline that would "+
			"call it too large", got, gitproc.ReadDeadline)
	}
}

// errorHas reports whether err's sentence holds part.
func errorHas(err error, part string) bool {
	return err != nil && strings.Contains(err.Error(), part)
}
