package host_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/statelog"
)

// checksHeld is an estate that holds every check of a copy at its read of the
// rows, by repository, so a case has a check stand under way for as long as it
// looks. The zero value holds none.
type checksHeld struct {
	mu   sync.Mutex
	held map[string]*heldCheck
}

// heldCheck is one repository's held check: reached is closed once one arrives,
// and release lets it, and every later one, go.
type heldCheck struct {
	reached, release chan struct{}
	arrive, letGo    sync.Once
}

func (c *heldCheck) free() { c.letGo.Do(func() { close(c.release) }) }

// hold holds the next check of repoID.
func (h *checksHeld) hold(repoID string) *heldCheck {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]*heldCheck{}
	}
	c := &heldCheck{reached: make(chan struct{}), release: make(chan struct{})}
	h.held[repoID] = c
	return c
}

// state is a recording's RepoState over h: a check brings its copy to the log's
// head, which is the read held.
func (h *checksHeld) state(ctx context.Context, inner host.Estate, q gitlet.StateQuery) (gitlet.RepoSnapshot, error) {
	h.mu.Lock()
	c := h.held[q.RepoID]
	h.mu.Unlock()
	if c != nil && q.Fresh.Level == statelog.ReadLinearizable {
		c.arrive.Do(func() { close(c.reached) })
		select {
		case <-c.release:
		case <-ctx.Done():
			return gitlet.RepoSnapshot{}, ctx.Err()
		}
	}
	return inner.RepoState(ctx, q)
}

// await waits for ch, failing t with what never happened.
func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatalf("%s", what)
	}
}

// repairs is a node holding damaged copies, as each case here starts from.
type repairs struct {
	t      *testing.T
	c      *gitlettest.Case
	node   gitlettest.Node
	host   *host.Server
	checks *checksHeld
	log    *logs
	ids    []string // of the names, in their order
}

// newRepairs is a node of o holding a copy of each of names, every one known
// damaged and none being repaired: a byte of its pack gone bad, found by a check
// that was asked to repair nothing.
func newRepairs(t *testing.T, o gitlettest.SoloOptions, names ...string) *repairs {
	t.Helper()
	r := &repairs{t: t, checks: &checksHeld{}, log: &logs{}}
	o.WrapEstate = func(estate host.Estate) host.Estate {
		return (&recording{state: r.checks.state}).wrap(estate)
	}
	o.Logger = r.log.logger()
	r.c = newCase(t, o, gitlettest.Settings())
	r.node = r.c.Fleet.Nodes()[0]
	r.host = r.node.Host()
	p := gitlettest.NewPerson(t, r.c.Fleet, "ceo")
	for _, name := range names {
		if name != gitlettest.RepoName {
			r.c.Fleet.Declare(t, gitlet.Declared{Name: name, Settings: gitlettest.Settings()})
		}
		r.push(p, r.node, name, "main")
		rows, err := r.c.Fleet.Rows(r.c.Ctx, name, gitlettest.Linearizable)
		if err != nil {
			t.Fatal(err)
		}
		r.ids = append(r.ids, rows.Repo.ID)
		packs, err := filepath.Glob(filepath.Join(r.node.CacheDir(), "repos", rows.Repo.ID+".*", "objects", "pack",
			"pack-*.pack"))
		if err != nil || len(packs) != 1 {
			t.Fatalf("the node's copy of %s holds packs %v (%v), want one", name, packs, err)
		}
		damagePack(t, packs[0])
		if v := verified(t, r.host, name, false); len(v.Report.Problems) == 0 {
			t.Fatalf("a check of the damaged copy of %s ended %+v, want its problem", name, v)
		}
	}
	return r
}

// push pushes a commit of its own to branch of the repository name through n.
func (r *repairs) push(p *gitlettest.Person, n gitlettest.Node, name, branch string) {
	r.t.Helper()
	work := p.Init()
	p.Commit(work, map[string]string{branch + ".md": name + "\n"}, "one")
	if res := p.Push(r.c.Ctx, work, n.URL()+"/git/"+name, "main:refs/heads/"+branch); res.Err != nil {
		r.t.Fatalf("push %s of %s: %s", branch, name, res)
	}
}

// ended stops the host, which returns once nothing it began still runs, and
// holds how many repairs of each repository it began, however they ended, and
// that it began no other.
func (r *repairs) ended(want map[string]int) {
	r.t.Helper()
	r.host.Stop(r.c.Ctx)
	began := func(of ...string) int {
		of = append(of, `"repair":true`)
		return r.log.count("code_verify_finished", of...) + r.log.count("code_verify_failed", of...)
	}
	said := strings.Join(r.log.lines("code_verify_finished"), "\n")
	all := 0
	for name, n := range want {
		all += n
		if got := began(`"repo":"` + name + `"`); got != n {
			r.t.Errorf("%s was repaired %d times, want %d:\n%s", name, got, n, said)
		}
	}
	if got := began(); got != all {
		r.t.Errorf("the node began %d repairs, want %d:\n%s", got, all, said)
	}
}

// verified is a check of name on h, made again while the node has no place for
// it, once it has ended.
func verified(t *testing.T, h *host.Server, name string, repair bool) host.Verification {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		v, err := h.StartVerify(t.Context(), name, repair, statelog.Position{})
		if err == nil {
			return awaitVerify(t, h, name, v.ID)
		}
		//fixedwait:measure a poll's own deadline, whose firing only fails the case
		if !errors.Is(err, gitproc.ErrBusy) || time.Now().After(deadline) {
			t.Fatalf("a check of %s did not start: %v", name, err)
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
}

// awaitWhole waits until the node knows of no damaged copy.
func awaitWhole(t *testing.T, n gitlettest.Node) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for len(n.Cache().DamagedCopies()) > 0 {
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
			t.Fatalf("a minute after its repair was asked, %+v still stand damaged", n.Cache().DamagedCopies())
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
}

// EVERY COPY A NODE KNOWS IS DAMAGED IS REPAIRED BY ONE ASKING, ONE AFTER
// ANOTHER, AND THE ASKING WAITS FOR NONE OF THEM. It is answered while the first
// repair stands held, naming every copy with why it stood damaged and that it is
// being repaired; the second has begun nothing until the first has ended. Asked
// again meanwhile, it answers the same and begins no second repair of any. The
// alarm's reading counts them for as long as they stand damaged, and nothing
// once they do not.
//
// Mutation: wait for the repairs before answering, and the asking never ends;
// repair them side by side, and the second's check arrives while the first is
// held; name a copy unrepaired while it waits, and both answers go red.
func TestOneAskingRepairsEveryDamagedCopyOneAfterAnother(t *testing.T) {
	r := newRepairs(t, gitlettest.SoloOptions{MaxProcesses: 8}, gitlettest.RepoName, "second")
	node, h := r.node, r.host
	first, second := r.checks.hold(r.ids[0]), r.checks.hold(r.ids[1])
	want := []cache.DamagedCopy{
		{Repo: r.ids[0], Name: gitlettest.RepoName, Why: cache.UnrepairedChecked, Repairing: true},
		{Repo: r.ids[1], Name: "second", Why: cache.UnrepairedChecked, Repairing: true}}
	for i := range 2 {
		got, err := h.RepairDamaged()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("asking %d answered %+v, %v; want %+v", i, got, err, want)
		}
		await(t, first.reached, "the first repair never began")
	}
	var reading statelog.Reading
	h.AlarmReading(&reading)
	if reading.CodeCopiesDamaged != 2 || strings.Count(reading.CodeCopiesDamagedSaid, "being repaired now") != 2 {
		t.Errorf("the alarm reads %d damaged copies as %q, want both, being repaired",
			reading.CodeCopiesDamaged, reading.CodeCopiesDamagedSaid)
	}
	select {
	case <-second.reached:
		t.Error("the second repair began while the first was still at its check")
	default:
	}
	first.free()
	await(t, second.reached, "the second repair never began once the first had ended")
	if _, damaged := node.Cache().DamagedCopy(r.ids[0]); damaged {
		t.Error("the second repair began and the first copy still stands damaged")
	}
	second.free()
	awaitWhole(t, node)
	reading = statelog.Reading{}
	h.AlarmReading(&reading)
	if reading.CodeCopiesDamaged != 0 || reading.CodeCopiesDamagedSaid != "" {
		t.Errorf("the alarm reads %d damaged copies as %q on a node holding none",
			reading.CodeCopiesDamaged, reading.CodeCopiesDamagedSaid)
	}
	if got, err := h.RepairDamaged(); err != nil || len(got) != 0 {
		t.Errorf("a node with no damaged copy answered %+v, %v; want none", got, err)
	}
	r.ended(map[string]int{gitlettest.RepoName: 1, "second": 1})
}

// A REPAIR ASKED FOR NEVER REPEATS WHAT SOMEBODY ELSE DOES. An operator's own
// repair of a copy is the one waited for; a check of it that repairs nothing is
// waited out, since the node runs one a repository, and the repair begins after
// it; and a copy somebody had repaired by the time its turn came is left alone.
//
// Mutation: begin a repair of a copy that no longer stands damaged, and the last
// case counts two; give up on a copy another check holds, and the second never
// ends whole.
func TestARepairNeverRepeatsWhatAnotherIsDoing(t *testing.T) {
	t.Run("an operator's repair is running", func(t *testing.T) {
		r := newRepairs(t, gitlettest.SoloOptions{MaxProcesses: 8}, gitlettest.RepoName)
		check := r.checks.hold(r.ids[0])
		if _, err := r.host.StartVerify(r.c.Ctx, gitlettest.RepoName, true, statelog.Position{}); err != nil {
			t.Fatal(err)
		}
		await(t, check.reached, "the operator's repair never reached its check")
		if d := r.node.Cache().DamagedCopies(); len(d) != 1 || d[0].Repairing {
			t.Fatalf("the cache itself says %+v, want one damaged copy it builds nothing for", d)
		}
		var reading statelog.Reading
		r.host.AlarmReading(&reading)
		if !strings.Contains(reading.CodeCopiesDamagedSaid, "being repaired now") {
			t.Errorf("the alarm says %q of a copy an operator is having repaired", reading.CodeCopiesDamagedSaid)
		}
		r.ask()
		check.free()
		awaitWhole(t, r.node)
		r.ended(map[string]int{gitlettest.RepoName: 1})
	})
	t.Run("a check that repairs nothing is running", func(t *testing.T) {
		r := newRepairs(t, gitlettest.SoloOptions{MaxProcesses: 8}, gitlettest.RepoName)
		check := r.checks.hold(r.ids[0])
		if _, err := r.host.StartVerify(r.c.Ctx, gitlettest.RepoName, false, statelog.Position{}); err != nil {
			t.Fatal(err)
		}
		await(t, check.reached, "the check never reached its rows")
		r.ask()
		check.free()
		awaitWhole(t, r.node)
		r.ended(map[string]int{gitlettest.RepoName: 1})
	})
	t.Run("a copy was repaired before its turn", func(t *testing.T) {
		r := newRepairs(t, gitlettest.SoloOptions{MaxProcesses: 8}, gitlettest.RepoName, "second", "third")
		first, third := r.checks.hold(r.ids[0]), r.checks.hold(r.ids[2])
		r.ask()
		await(t, first.reached, "the first repair never began")
		if v := verified(t, r.host, "second", true); v.State != host.VerifyDone || !v.Report.Rebuilt {
			t.Fatalf("the operator's repair of the second ended %+v, want it built again", v)
		}
		first.free()
		await(t, third.reached, "the third repair never began, so the second's turn never passed")
		third.free()
		awaitWhole(t, r.node)
		r.ended(map[string]int{gitlettest.RepoName: 1, "second": 1, "third": 1})
	})
}

// ask has the node repair its damaged copies for the first time, failing the
// case unless it answers every one of them as being repaired, for the reason it
// has stood damaged since newRepairs.
func (r *repairs) ask() {
	r.t.Helper()
	got, err := r.host.RepairDamaged()
	if err != nil || len(got) != len(r.ids) || slices.ContainsFunc(got, func(d cache.DamagedCopy) bool {
		return !d.Repairing || d.Why != cache.UnrepairedChecked
	}) {
		r.t.Fatalf("a node asked to repair its damaged copies answered %+v, %v; want each being repaired, "+
			"left damaged by a check", got, err)
	}
}

// A REPAIR THE NODE HAS NO PLACE FOR IS ASKED AGAIN, NOT DROPPED: every
// maintenance place taken, the copy still stands and is still said to be being
// repaired, and its repair begins once a place is free.
//
// Mutation: leave a copy whose repair was refused busy, and it stands damaged
// for good.
func TestARepairWithNoPlaceFreeIsAskedAgain(t *testing.T) {
	r := newRepairs(t, gitlettest.SoloOptions{MaxProcesses: 4}, gitlettest.RepoName)
	refused, again := make(chan struct{}, 1), make(chan time.Time)
	host.SetRepairAgain(r.host, func() <-chan time.Time {
		select {
		case refused <- struct{}{}:
		default:
		}
		return again
	})
	free := r.takeEveryPlace()
	r.ask()
	await(t, refused, "the repair was not refused with every maintenance place taken")
	var reading statelog.Reading
	r.host.AlarmReading(&reading)
	if reading.CodeCopiesDamaged != 1 || !strings.Contains(reading.CodeCopiesDamagedSaid, "being repaired now") {
		t.Errorf("the alarm reads %d damaged copies as %q while a repair waits for a place, want one, being repaired",
			reading.CodeCopiesDamaged, reading.CodeCopiesDamagedSaid)
	}
	free()
	close(again)
	awaitWhole(t, r.node)
	r.ended(map[string]int{gitlettest.RepoName: 1})
}

// takeEveryPlace holds every one of the node's maintenance places until what it
// answers is called. The maintainer may hold one yet, and gives it back.
func (r *repairs) takeEveryPlace() (free func()) {
	r.t.Helper()
	slots := r.node.Pool().Slots(gitproc.ClassMaintenance)
	var held []*gitproc.Reserved
	letGo := sync.OnceFunc(func() {
		for _, h := range held {
			h.Release()
		}
	})
	r.t.Cleanup(letGo)
	deadline := time.Now().Add(time.Minute)
	for len(held) < slots {
		place, err := r.node.Pool().Reserve()
		if err == nil {
			held = append(held, place)
			continue
		}
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
			r.t.Fatalf("a minute on, %d of the node's %d maintenance places are held: %v", len(held), slots, err)
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
	return letGo
}

// A COPY THE NODE CANNOT CHECK STAYS DAMAGED, SAYS SO, AND HOLDS UP NO OTHER: on
// a node with the memory to check five objects, the repository that a second push
// brought to six is refused, its reason becomes that one, and the copy after it,
// of three, is repaired.
//
// Mutation: end the repairs at the first refusal, and the second copy stands
// damaged for good.
func TestACopyTheNodeCannotCheckHoldsUpNoOther(t *testing.T) {
	const transfers, perObject = 2, cache.FsckBytesPerObject + gitproc.TransferBytesPerObject
	r := newRepairs(t, gitlettest.SoloOptions{Shape: gitlettest.Shape{GitletNodes: 2, MaxTransfers: transfers},
		MaxProcesses: 8, Memory: transfers*gitproc.TransferMemory + 5*perObject}, gitlettest.RepoName, "second")
	// Through the other node, since this one's copy is damaged.
	r.push(gitlettest.NewPerson(t, r.c.Fleet, "ceo"), r.c.Fleet.Nodes()[1], gitlettest.RepoName, "grown")
	s, err := r.node.Cache().Sync(r.c.Ctx, r.ids[0], gitlettest.Linearizable)
	if err != nil {
		t.Fatalf("bring the first copy to the push that outgrew the node: %v", err)
	}
	s.Release()

	r.ask()
	deadline := time.Now().Add(time.Minute)
	for {
		left := r.node.Cache().DamagedCopies()
		if len(left) == 1 && left[0].Repo == r.ids[0] && left[0].Why == cache.UnrepairedNoMemory {
			break
		}
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
			t.Fatalf("a minute after its repair was asked the node knows %+v damaged, want the first alone, "+
				"for want of memory", left)
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
	r.ended(map[string]int{gitlettest.RepoName: 0, "second": 1})
	if n := r.log.count("code_copy_repair_refused", `"repo":"`+gitlettest.RepoName+`"`); n != 1 {
		t.Errorf("the refused repair was logged %d times, want once", n)
	}
}

// A STOPPED HOST REPAIRS NOTHING MORE, AND ITS STOP WAITS FOR NO REPAIR: one at
// its check is cut short, one waiting for a place stops waiting, the copies
// behind it are not come to, and asking again is refused.
//
// Mutation: wait for a place without the host's stop, and the second case's stop
// never returns.
func TestAStopEndsTheRepairsTakenUp(t *testing.T) {
	for name, waiting := range map[string]bool{"at its check": false, "waiting for a place": true} {
		t.Run(name, func(t *testing.T) {
			r := newRepairs(t, gitlettest.SoloOptions{MaxProcesses: 4}, gitlettest.RepoName, "second")
			reached := r.checks.hold(r.ids[0]).reached
			if waiting {
				refused := make(chan struct{})
				host.SetRepairAgain(r.host, func() <-chan time.Time {
					close(refused)
					return nil
				})
				reached = refused
				defer r.takeEveryPlace()()
			}
			r.ask()
			await(t, reached, "the first repair never got under way")
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				r.host.Stop(r.c.Ctx)
			}()
			await(t, stopped, "the host's stop never returned beside a repair")
			if got, err := r.host.RepairDamaged(); !errors.Is(err, host.ErrStopping) || got != nil {
				t.Errorf("a stopped host answered %+v, %v; want host.ErrStopping", got, err)
			}
			began := 1
			if waiting {
				began = 0
			}
			r.ended(map[string]int{gitlettest.RepoName: began, "second": 0})
		})
	}
}

// AN ALARM NAMES THREE DAMAGED COPIES AND COUNTS THE REST, each with why it was
// not repaired, so one cause behind them all is read at a glance and a node
// whose whole disk went writes no page of names.
//
// Mutation: name every copy, or count the rest one short, and the second line
// goes red.
func TestAnAlarmNamesThreeDamagedCopiesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	all := []cache.DamagedCopy{{Name: "a", Why: cache.UnrepairedStoreUnread}, {Name: "b", Why: cache.UnrepairedPackMissing},
		{Name: "c", Why: cache.UnrepairedStoreUnread, Repairing: true}, {Name: "d", Why: cache.UnrepairedFailed},
		{Name: "e", Why: cache.UnrepairedFailed}}
	three := "a (the object store could not be read), b (the object store no longer holds a pack it needs), " +
		"c (the object store could not be read; being repaired now)"
	for n, want := range map[int]string{0: "", 3: three, 5: three + ", and 2 more"} {
		if got := host.SaidCopies(all[:n]); got != want {
			t.Errorf("%d damaged copies are said as %q, want %q", n, got, want)
		}
	}
}
