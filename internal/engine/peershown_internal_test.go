package engine

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// shownTable is a driver wrapper that counts the statements on the table that keeps what peers' rows showed, reads and writes apart,
// and refuses the writes while refuses.
type shownTable struct {
	reads, writes atomic.Int64
	refuses       atomic.Bool
}

func (c *shownTable) wrap(d driver.Driver) driver.Driver { return shownDriver{d, c} }

// statement is q's turn, with the error it is refused with.
func (c *shownTable) statement(q string) error {
	switch q = strings.TrimSpace(q); {
	case !strings.Contains(q, "statelog_peer_shown"):
	case strings.HasPrefix(q, "SELECT"):
		c.reads.Add(1)
	case c.refuses.Load():
		return errors.New("the disk is full")
	default:
		c.writes.Add(1)
	}
	return nil
}

type shownDriver struct {
	inner driver.Driver
	count *shownTable
}

func (d shownDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &shownConn{Conn: conn, count: d.count}, nil
}

// shownConn forwards every optional interface the store's connections carry, as storetest's wrappers do.
type shownConn struct {
	driver.Conn
	count *shownTable
}

func (c *shownConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	ex, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if err := c.count.statement(q); err != nil {
		return nil, err
	}
	return ex.ExecContext(ctx, q, args)
}

func (c *shownConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	qr, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if err := c.count.statement(q); err != nil {
		return nil, err
	}
	return qr.QueryContext(ctx, q, args)
}

func (c *shownConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	if err := c.count.statement(q); err != nil {
		return nil, err
	}
	pc, ok := c.Conn.(driver.ConnPrepareContext)
	if !ok {
		return c.Conn.Prepare(q)
	}
	return pc.PrepareContext(ctx, q)
}

func (c *shownConn) IsValid() bool {
	v, ok := c.Conn.(driver.Validator)
	return !ok || v.IsValid()
}

func (c *shownConn) RetireSwitch() func() {
	r, ok := c.Conn.(interface{ RetireSwitch() func() })
	if !ok {
		return func() {}
	}
	return r.RetireSwitch()
}

func (c *shownConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	bt, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		//nolint:staticcheck // SA1019: the fallback database/sql itself uses.
		return c.Conn.Begin()
	}
	return bt.BeginTx(ctx, opts)
}

// rowRefusal is one of those that rest on a peer's row, and how that row shows it.
type rowRefusal struct {
	name  string
	ahead func(at *coord.DomainPosition)
	is    error
	of    func(r *statelog.Runner) error
}

var rowRefusals = []rowRefusal{
	// A record that the log lost is one of some time ago.
	{"past the log's end", func(at *coord.DomainPosition) {
		at.Seq += 10
		at.AppliedThrough, at.CheckpointStoredAt = at.Seq, at.CheckpointStoredAt.Add(-time.Hour)
	}, statelog.ErrLogTruncated, (*statelog.Runner).Truncated},
	{"in a later generation", func(at *coord.DomainPosition) { at.Generation++ }, statelog.ErrGenerationPassed,
		(*statelog.Runner).StreamIdentity},
	// What the peer says itself is all there is, where the log no longer holds the record that its rows end at.
	{"saying that the log diverged", func(at *coord.DomainPosition) { at.LogDiverged = true }, statelog.ErrLogTruncated,
		(*statelog.Runner).Truncated},
}

// besidePeer is a node with a peer whose row shows what a case says.
type besidePeer struct {
	*rejoinNode
	t        *testing.T
	refusal  rowRefusal
	table    *shownTable
	register *awayRegister
	e        *Engine
	level    coord.DomainPosition
}

func startsBesideAPeer(t *testing.T, r rowRefusal) *besidePeer {
	t.Helper()
	p := &besidePeer{t: t, refusal: r, table: &shownTable{}}
	p.rejoinNode = openRejoinNodeOver(t, p.table.wrap)
	p.register = &awayRegister{sharedFleet: p.back.Fleet}
	p.back.Fleet = p.register // before the start: the node's own loops read the field from then on
	p.starts()
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, p.e))
	row, _, err := p.back.Fleet.PositionsOf(t.Context(), p.e.id)
	if err != nil {
		t.Fatal(err)
	}
	p.level = row.Domains[worklet.Domain{}.Name()]
	return p
}

// starts has the node start, again where it ran, and beat once.
func (p *besidePeer) starts() {
	p.t.Helper()
	if p.e != nil {
		p.e.Stop(context.Background())
	}
	p.e = p.start(p.t)
	quietHeartbeat(p.e.core.Load().log)
	p.beats()
}

func (p *besidePeer) beats() { p.e.core.Load().log.publishPositions(p.t.Context()) }

// beatless runs f with none of the node's own heartbeats under way, one of which would read what f writes only for a while.
func (p *besidePeer) beatless(f func()) {
	s := p.e.core.Load().log
	s.publishing.Lock()
	defer s.publishing.Unlock()
	f()
}

// says writes node's row on the tracker's log, ahead or level, and answers when it says so.
func (p *besidePeer) says(node string, ahead bool) time.Time {
	p.t.Helper()
	return p.saysAt(node, ahead, time.Now().UTC())
}

// saysAt is says, with when.
func (p *besidePeer) saysAt(node string, ahead bool, when time.Time) time.Time {
	p.t.Helper()
	at := p.level
	if ahead {
		p.refusal.ahead(&at)
	}
	row := coord.NodePositions{NodeID: node, At: when, Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): at}}
	if err := p.back.Fleet.PutPositions(p.t.Context(), row); err != nil {
		p.t.Fatal(err)
	}
	return row.At
}

// readsOn has level be past what the node's row said at its start: a machine new to the log has read what evicted the old one.
func (p *besidePeer) readsOn() {
	p.t.Helper()
	was := p.level.Seq
	waitUntil(p.t, 60*time.Second, "the node to read the eviction", func() bool {
		p.beats()
		row, _, err := p.back.Fleet.PositionsOf(p.t.Context(), p.e.id)
		p.level = row.Domains[worklet.Domain{}.Name()]
		return err == nil && p.level.Seq > was
	})
}

// refuses holds the node to refusing the log or not, and answers with what words.
func (p *besidePeer) refuses(when string, want bool) string {
	p.t.Helper()
	err := p.refusal.of(p.e.core.Load().log.Domain(worklet.Domain{}.Name()).runner)
	if errors.Is(err, p.refusal.is) != want || !want && err != nil {
		p.t.Fatalf("%s the log's refusal is %v, want one: %v", when, err, want)
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// keeps holds the node's own database to what it keeps of peers.
func (p *besidePeer) keeps(when string, peers ...string) {
	p.t.Helper()
	kept, err := statelog.PeersShown(p.t.Context(), p.e.core.Load().log.db)
	var got []string
	for _, k := range kept {
		got = append(got, k.Peer)
	}
	if err != nil || strings.Join(got, " ") != strings.Join(peers, " ") {
		p.t.Fatalf("%s the node keeps what the rows of %v showed (%v), want %v", when, got, err, peers)
	}
}

// eachRefusal runs f for every one.
func eachRefusal(t *testing.T, f func(t *testing.T, p *besidePeer)) {
	t.Helper()
	for _, r := range rowRefusals {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			f(t, startsBesideAPeer(t, r))
		})
	}
}

// A REFUSAL OUTLIVES A RESTART BESIDE THE ROW IT RESTS ON, unreadable by then, and says that it goes by what that row said, and
// when. It ends once the row says otherwise, with which nothing of it is kept, or once its node is evicted.
//
// Mutations: keep nothing, or not that the peer says the log diverged; don't read it at a start; keep it once the row says
// otherwise; leave out of the refusal what it goes by.
func TestARefusalOverAPeersRowOutlivesARestartBesideItUnreadable(t *testing.T) {
	t.Parallel()
	eachRefusal(t, func(t *testing.T, p *besidePeer) {
		at := p.says("node-x", true)
		p.beats()
		if words := p.refuses("beside the row", true); strings.Contains(words, "can't be read now") {
			t.Errorf("beside a row that reads the refusal says %q", words)
		}
		p.keeps("beside the row", "node-x")
		unreadRow(t, p.back, "node-x", true)
		for _, when := range []string{"started again beside that row unreadable,", "and once more,"} {
			p.starts()
			words, by := p.refuses(when, true), "node-x's row in the positions register said at "+at.Format(time.RFC3339)
			if !strings.Contains(words, by) || !strings.Contains(words, "can't be read now") {
				t.Errorf("%s the refusal says %q, want %q in it", when, words, by)
			}
			p.keeps(when, "node-x")
		}
		p.says("node-x", false)
		p.beats()
		p.refuses("once the row says otherwise", false)
		p.keeps("once the row says otherwise")

		p.says("node-x", true)
		p.beats()
		unreadRow(t, p.back, "node-x", true)
		p.starts()
		evictsX(t, p.e)
		p.beats()
		p.keeps("with its node evicted, beside its row unreadable", "node-x")
		p.starts()
		if err := p.refusal.of(p.e.core.Load().log.Domain(worklet.Domain{}.Name()).runner); errors.Is(err, statelog.ErrLogTruncated) {
			t.Errorf("started again after the eviction the node still refuses its writes: %v", err)
		}
	})
}

// THE DAMAGE OF THE PEER THAT A REFUSAL RESTS ON DECIDES NOTHING: its row names no place from then on, and what its node had read stays
// read. So it does over a restart, beside that row, and beside it unreadable. It says nobody should re-anchor there.
//
// Mutations: judge the peer, or the last word of a row that can't be read, by the zeros that such a row has for a place; keep them as one.
func TestADamagedPeerTakesNoRefusalBack(t *testing.T) {
	t.Parallel()
	eachRefusal(t, func(t *testing.T, p *besidePeer) {
		p.says("node-x", true)
		p.beats()
		p.refuses("beside the row", true)
		at := p.level
		p.refusal.ahead(&at)
		if err := p.back.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-x", At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): {Unplaced: true, LogDiverged: at.LogDiverged,
				Stood: coord.StoodIn{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation, Seq: at.Seq,
					StoredAt: at.CheckpointStoredAt}}}}); err != nil {
			t.Fatal(err)
		}
		holds := func(when string) {
			t.Helper()
			words := p.refuses(when, true)
			if errors.Is(p.refusal.is, statelog.ErrLogTruncated) && (!strings.Contains(words, "can't say where its rows are") ||
				!strings.Contains(words, "never on that peer")) {
				t.Errorf("%s the refusal says %q, want what is wrong with node-x, and that nobody re-anchors there", when, words)
			}
			p.keeps(when, "node-x")
		}
		p.beats()
		holds("once node-x can't say where its rows are,")
		p.starts()
		holds("started again beside that row,")
		unreadRow(t, p.back, "node-x", true)
		p.beats()
		holds("with that row unreadable too,")
		p.starts()
		holds("started again beside it,")
		p.says("node-x", false)
		p.beats()
		p.refuses("once node-x has its rows again", false)
		p.keeps("once node-x has its rows again")
	})
}

// A REFUSAL NAMES NO INSTANT AT WHICH THE ROW DIDN'T SAY SO, and over a restart it names the newest the node read, if it ran as the
// row went bad. A beat that finds the row saying the same writes nothing.
//
// Mutations: never write the instant again; write it with every beat.
func TestARefusalSaysWhenTheRowItRestsOnSaidSo(t *testing.T) {
	t.Parallel()
	eachRefusal(t, func(t *testing.T, p *besidePeer) {
		first := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
		last := first.Add(time.Hour)
		names := func(when string, at time.Time) {
			t.Helper()
			if words := p.refuses(when, true); !strings.Contains(words, "in the positions register said at "+at.Format(time.RFC3339)+";") {
				t.Errorf("%s the refusal says %q, want it to name %s", when, words, at.Format(time.RFC3339))
			}
		}
		saysTwice := func() {
			t.Helper()
			for _, at := range []time.Time{first, last} {
				p.saysAt("node-x", true, at)
				p.beats()
			}
			kept, err := statelog.PeersShown(t.Context(), p.e.core.Load().log.db)
			if err != nil || len(kept) != 1 || !kept[0].Said.Equal(first) {
				t.Fatalf("once the row said the same again the node keeps %+v (%v), want what it kept at %s", kept, err, first)
			}
		}
		saysTwice()
		unreadRow(t, p.back, "node-x", true)
		p.beats()
		names("as the row goes bad", last)
		p.starts()
		names("started again", last)

		p.says("node-x", false)
		p.beats()
		p.keeps("once the row says otherwise")
		saysTwice()
		p.e.Stop(context.Background())
		unreadRow(t, p.back, "node-x", true)
		p.starts()
		names("started once the row went bad while it was down", first)
	})
}

// AN EVICTION THAT A PEER'S ROW SPOKE AGAINST ISN'T TAKEN FOR ONE THAT STANDS once that row goes bad: the node goes on refusing the
// generation the peer went into after it, over a restart too, and says what evicting it again gives up. A new eviction ends it, also
// where that row says the same once it reads again, until it says more. One that reads again and is level leaves nothing behind.
//
// Mutations: ask the log alone beside such a row; keep which eviction it was in memory alone, or not at all; drop what is kept while
// that is remembered; say nothing of what a new eviction gives up, or name nothing in it; remember it once the row is gone.
func TestAnEvictedPeerThatWentOnStaysAheadOnceItsRowCantBeRead(t *testing.T) {
	t.Parallel()
	p := startsBesideAPeer(t, rowRefusals[1])
	remembered := func() bool {
		return !p.e.core.Load().log.against.Eviction(worklet.Domain{}.Stream().Name, "node-x").IsZero()
	}
	p.says("node-x", false)
	p.beats()
	evictsX(t, p.e)
	p.beats()
	p.refuses("beside a level peer that is evicted", false)

	said := p.says("node-x", true)
	p.beats()
	p.refuses("once the peer went on", true)
	p.keeps("once the peer went on", "node-x")
	unreadRow(t, p.back, "node-x", true)
	const gives = "node-x had gone on into generation 1 after it was evicted, so evicting it again gives up what it wrote there"
	for _, when := range []string{"as its row goes bad", "started again", "and once more"} {
		if words := p.refuses(when, true); when != "as its row goes bad" && !strings.Contains(words, gives) {
			t.Errorf("%s the refusal says %q, want %q in it", when, words, gives)
		}
		p.beats()
		if words := p.refuses(when+", a beat later", true); !strings.Contains(words, gives) || strings.Contains(words, "only nodes the fleet has evicted") {
			t.Errorf("%s the refusal says %q a beat later, want %q in it", when, words, gives)
		}
		p.keeps(when, "node-x")
		p.starts()
	}

	res, err := p.e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "evict-x-again"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evicting node-x again = %+v (%v), want every log to hold it", res, err)
	}
	for _, d := range res.Domains {
		if d.Domain != (worklet.Domain{}).Name() {
			if d.WentOn != nil {
				t.Errorf("evicting it again says of %s that it went on there: %+v", d.Domain, d.WentOn)
			}
		} else if d.WentOn == nil || d.WentOn.At.Generation != 1 || !d.WentOn.Said.Equal(statelog.AppliedInstant(said)) && !d.WentOn.Said.Equal(said) {
			t.Errorf("evicting it again gives up %+v on the tracker's log, want what it wrote in generation 1 by its row of %s", d.WentOn, said)
		}
	}
	p.beats()
	if words := p.refuses("evicted again", true); !strings.Contains(words, "only nodes the fleet has evicted") {
		t.Errorf("evicted again the refusal says %q, want that only evicted nodes hold that generation", words)
	}
	p.keeps("evicted again, beside its row unreadable", "node-x")
	p.starts()
	p.refuses("evicted again and started", false)
	p.says("node-x", true)
	p.beats()
	p.refuses("once its row reads again and says what it last said, which that eviction names", false)

	p.readsOn()                 // or its row would say the same once more
	p.table.refuses.Store(true) // so that nothing it keeps ends the memory
	p.says("node-x", true)
	p.beats()
	p.refuses("once it went on after that one too", true)
	unreadRow(t, p.back, "node-x", true)
	p.beats()
	p.says("node-x", false)
	p.beats()
	p.refuses("once its row reads again and is level", false)
	p.table.refuses.Store(false)
	p.beats()
	p.keeps("once its row reads again and is level")
	if remembered() {
		t.Error("once its row reads again and is level the node remembers that it spoke against its eviction")
	}

	p.says("node-x", true)
	p.beats()
	unreadRow(t, p.back, "node-x", true)
	p.beats()
	if !remembered() {
		t.Fatal("the premise: beside its row unreadable the node remembers that it spoke against its eviction")
	}
	if err := rowsBucket(t, p.back).Purge(t.Context(), coord.PositionKey("node-x")); err != nil {
		t.Fatal(err)
	}
	p.beats()
	p.keeps("once its row is gone")
	if remembered() {
		t.Error("once its row is gone the node remembers that it spoke against its eviction")
	}
}

// WHAT IS KEPT REFUSES NOTHING BY ITSELF: a row that reads counts alone. One that is gone, as after a restore of the register,
// takes what was kept of it along, so a row under that name that can't be read later is judged by nothing that the one before
// had said.
//
// Mutations: go by what is kept where the row reads; go by it where there is none; keep it once the row is gone.
func TestWhatIsKeptOfAPeersRowRefusesNothingByItself(t *testing.T) {
	t.Parallel()
	eachRefusal(t, func(t *testing.T, p *besidePeer) {
		p.says("node-x", true)
		p.beats()
		p.refuses("beside the row", true)
		p.e.Stop(context.Background())
		p.e = nil
		if err := rowsBucket(t, p.back).Purge(t.Context(), coord.PositionKey("node-x")); err != nil {
			t.Fatal(err)
		}
		p.starts()
		p.refuses("started again with the row gone", false)
		p.keeps("with the row gone")
		unreadRow(t, p.back, "node-x", true)
		p.starts()
		p.refuses("started again with a row that can't be read in its place", false)

		p.says("node-x", true)
		p.beats()
		p.refuses("once that row reads and is ahead", true)
		p.keeps("once that row reads and is ahead", "node-x")
		p.e.Stop(context.Background())
		p.e = nil
		p.says("node-x", false)
		p.starts()
		p.refuses("started again beside a row that reads and says otherwise", false)
		p.keeps("beside that row")
	})
}

// A READMISSION OUTDATES WHAT THIS NODE LAST READ OF THAT NODE'S ROW: another machine may have the id by then, and what the old one's
// row said refuses nothing beside the new one's row that can't be read. Whether this node remembers that word or keeps it, over a
// restart too.
//
// Mutations: go by the old word all the same; look for a readmission at a start alone, or with the beats alone; go by it in memory alone.
func TestAReadmissionOutdatesWhatARowSaidBeforeIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ bad, down bool }{
		"kept as the old row went bad, and it runs":         {bad: true},
		"kept as the old row went bad, and it starts":       {bad: true, down: true},
		"remembered of a row that read until the new one's": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachRefusal(t, func(t *testing.T, p *besidePeer) {
				p.says("node-x", true)
				p.beats()
				p.refuses("beside the old machine's row", true)
				if c.bad {
					unreadRow(t, p.back, "node-x", true)
					p.beats()
				}
				evictsX(t, p.e)
				p.starts()
				p.refuses("started once that machine is evicted", false)

				p.readsOn()
				p.beatless(func() {
					p.says("node-x", false)
					readmitsX(t, p.e)
					unreadRow(t, p.back, "node-x", true)
				})
				if c.down {
					// The start itself, before a beat looks too: it needs nobody's snapshot.
					on := p.e.core.Load().log
					if need, err := on.replayable(t.Context(), on.openLogs()); err != nil || len(need.passed) > 0 {
						t.Fatalf("a start beside the new machine's row takes %v for re-anchored by the old one (%v)", need.passed, err)
					}
					p.starts()
				} else {
					p.beats()
				}
				p.refuses("beside the new machine's row, which it never read", false)
				p.starts()
				p.refuses("and once more started", false)
				p.says("node-x", false)
				p.beats()
				p.keeps("once that row reads again")
			})
		})
	}
}

// awayRegister doesn't answer for node-x alone while it is away, and lists nobody's rows while it is unlisted.
type awayRegister struct {
	sharedFleet
	away, unlisted atomic.Bool
	leaves         atomic.Pointer[context.CancelFunc] // whoever asks for node-x's row goes away meanwhile
}

func (r *awayRegister) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	if r.unlisted.Load() {
		return nil, nil, errors.New("the register can't be listed")
	}
	return r.sharedFleet.ReadablePositions(ctx)
}

func (r *awayRegister) PositionsOf(ctx context.Context, node string) (coord.NodePositions, bool, error) {
	if leave := r.leaves.Load(); node == "node-x" && leave != nil {
		(*leave)()
		if err := ctx.Err(); err != nil { // and not the node's own beat
			return coord.NodePositions{}, false, err
		}
	}
	if node == "node-x" && r.away.Load() {
		return coord.NodePositions{}, false, errors.New("the register doesn't answer")
	}
	return r.sharedFleet.PositionsOf(ctx, node)
}

// THE SAME MACHINE READMITTED STANDS WHERE IT DID, and what a row said after the readmission counts as ever: neither is taken back by the
// row's going bad. Nor by a restart that left this node without a word of that row's: the log says where the readmission found it.
//
// Mutations: drop the old word at a readmission; let one outdate what was read after it, or that the row said the log diverged; go
// by one that doesn't say where the node stood; ask the logs only of a row that this node knows.
func TestAReadmissionTakesNothingBackThatStillHolds(t *testing.T) {
	t.Parallel()
	for _, r := range rowRefusals {
		if errors.Is(r.is, statelog.ErrGenerationPassed) {
			continue // the gate readmits nobody that stands in a later one
		}
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			p := startsBesideAPeer(t, r)
			p.says("node-x", true)
			p.beats()
			evictsX(t, p.e)
			p.starts()
			p.refuses("started once it is evicted", false)
			readmitsX(t, p.e)
			unreadRow(t, p.back, "node-x", true)
			for _, when := range []string{"readmitted as it was", "and started again"} {
				p.beats()
				p.refuses(when, true)
				p.starts()
			}
		})
	}
	t.Run("this node forgot the row while its node was evicted", func(t *testing.T) {
		t.Parallel()
		p := startsBesideAPeer(t, rowRefusals[0])
		p.says("node-x", true)
		p.beats()
		p.refuses("beside its row", true)
		evictsX(t, p.e)
		p.beats()
		p.refuses("once it is evicted", false)
		p.keeps("once it is evicted")
		p.beatless(func() {
			readmitsX(t, p.e)
			unreadRow(t, p.back, "node-x", true)
		})
		for _, when := range []string{"started beside a row it knows nothing of", "and once more"} {
			p.starts()
			p.refuses(when, true)
			p.keeps(when, "node-x")
		}
	})
	// Right below the log's first record, where the gate still takes it back, nothing but its row shows that it had read another one.
	t.Run("this node forgot that the row said the log diverged", func(t *testing.T) {
		t.Parallel()
		p := startsBesideAPeer(t, rowRefusal{"saying that the log diverged where the log begins", func(at *coord.DomainPosition) {
			at.LogDiverged, at.CheckpointStoredAt = true, at.CheckpointStoredAt.Add(-time.Hour)
		}, statelog.ErrLogTruncated, (*statelog.Runner).Truncated})
		tracker := p.e.core.Load().log.Domain(worklet.Domain{}.Name())
		readsOne(t, tracker)
		p.beats()
		row, _, err := p.back.Fleet.PositionsOf(t.Context(), p.e.id)
		if err != nil {
			t.Fatal(err)
		}
		p.level = row.Domains[worklet.Domain{}.Name()]
		readsOne(t, tracker)
		if err := tracker.log.Purge(t.Context(), p.level.Seq+1); err != nil {
			t.Fatal(err)
		}
		p.says("node-x", true)
		p.beats()
		p.refuses("beside its row", true)
		evictsX(t, p.e)
		p.beats()
		p.refuses("once it is evicted", false)
		p.keeps("once it is evicted")
		p.beatless(func() {
			readmitsX(t, p.e)
			unreadRow(t, p.back, "node-x", true)
		})
		for _, when := range []string{"started beside a row it knows nothing of", "and once more"} {
			p.starts()
			p.refuses(when, true)
		}
	})
	// Its rows stay where they were as the log diverges, so by its place the older word is as good as the later one.
	t.Run("this node had read the row before the log diverged", func(t *testing.T) {
		t.Parallel()
		p := startsBesideAPeer(t, rowRefusals[slices.IndexFunc(rowRefusals, func(r rowRefusal) bool { return r.name == "saying that the log diverged" })])
		p.says("node-x", false)
		p.beats()
		p.refuses("beside its row as it was", false)
		p.beatless(func() {
			p.says("node-x", true)
			evictsX(t, p.e)
			readmitsX(t, p.e)
			unreadRow(t, p.back, "node-x", true)
		})
		for _, when := range []string{"by what the readmission found", "and started again"} {
			p.beats()
			p.refuses(when, true)
			p.starts()
		}
	})
	t.Run("the register was away at the readmission", func(t *testing.T) {
		t.Parallel()
		p := startsBesideAPeer(t, rowRefusals[0])
		p.says("node-x", true)
		p.beats()
		evictsX(t, p.e)
		p.starts()
		p.refuses("started once it is evicted", false)
		p.readsOn()
		p.beatless(func() {
			p.says("node-x", false)
			p.register.away.Store(true)
			readmitsX(t, p.e)
			p.register.away.Store(false)
			unreadRow(t, p.back, "node-x", true)
		})
		for _, when := range []string{"by a readmission that doesn't say where it stood", "and started again"} {
			p.beats()
			p.refuses(when, true)
			p.starts()
		}
	})
	// What it did since is later than the readmission, which places nothing then: a record it read, or the generation it opened,
	// though its rows end where they did.
	for name, since := range map[string]struct {
		refusal rowRefusal
		at      func(at *coord.DomainPosition, end uint64)
	}{
		"it read on after it": {rowRefusals[0], func(at *coord.DomainPosition, end uint64) {
			at.Seq, at.CheckpointStoredAt = end+10, time.Now().UTC().Add(time.Second)
		}},
		"it re-anchored the log after it": {rowRefusals[1], func(at *coord.DomainPosition, end uint64) {
			at.Generation, at.OpenerSeq, at.OpenerStoredAt = at.Generation+1, end+1, time.Now().UTC().Add(time.Second)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := startsBesideAPeer(t, since.refusal)
			p.says("node-x", false)
			p.beats()
			evictsX(t, p.e)
			readmitsX(t, p.e)
			stats, err := p.e.core.Load().log.Domain(worklet.Domain{}.Name()).log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			at := p.level
			since.at(&at, stats.LastSeq)
			row := coord.NodePositions{NodeID: "node-x", At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): at}}
			if err := p.back.Fleet.PutPositions(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			p.beats()
			p.refuses("beside the row that says so", true)
			unreadRow(t, p.back, "node-x", true)
			for _, when := range []string{"as that row goes bad", "and started again", "and once more"} {
				p.beats()
				p.refuses(when, true)
				p.starts()
			}
		})
	}
}

// EVERY LOG'S READMISSION SAYS WHAT THE ROW DID, and says nothing where nobody could read the row then, which is no no.
//
// Mutations: have one log's writer leave it out, or take it for an eviction's; say of a row that isn't there that it asks nothing.
func TestEveryLogsReadmissionSaysWhatTheRowSaid(t *testing.T) {
	t.Parallel()
	p := startsBesideAPeer(t, rowRefusals[0])
	own, _, err := p.back.Fleet.PositionsOf(t.Context(), p.e.id)
	if err != nil {
		t.Fatal(err)
	}
	row := coord.NodePositions{NodeID: "node-x", At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{}}
	for name, at := range own.Domains {
		at.Asks = new(false)
		at.Stood = coord.StoodIn{StreamCreatedAt: at.StreamCreatedAt.Truncate(time.Microsecond).UTC(), Generation: at.Generation,
			Seq: at.Seq + 5, StoredAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)}
		row.Domains[name] = at
	}
	if err := p.back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	s := p.e.core.Load().log
	says := func(when string, whole bool) {
		t.Helper()
		logs := s.openLogs()
		for _, domain := range registeredDomains() {
			from, held := logs[domain.Name()]
			if !domain.ClaimsIdentity() {
				continue
			}
			if !held {
				t.Fatalf("the premise: %s's log, which keeps evictions, doesn't run here", domain.Name())
			}
			if at, err := s.lastStandsOn(domain)(t.Context(), "node-nobody"); err != nil || at != (statelog.PeerStands{}) {
				t.Errorf("of a node without a row the record on %s's log would say %+v (%v), want nothing", domain.Name(), at, err)
			}
			verifier, err := s.verifierFor(domain)
			if err != nil {
				t.Fatal(err)
			}
			back, err := statelog.ReadmittedOn(t.Context(), domain, domain.Stream(), statelog.StandingOf(from, verifier), "node-x")
			if err != nil || back == nil || back.Whole != whole {
				t.Errorf("%s the record on %s's log says %+v (%v), want what the row said: %v", when, domain.Name(), back, err, whole)
				continue
			}
			want := row.Domains[domain.Name()]
			if whole && (back.At.Stood != want.Stood || back.At.Asks == nil || *back.At.Asks || back.At.LogDiverged) {
				t.Errorf("%s the record on %s's log says %+v, want %+v", when, domain.Name(), back.At, want)
			}
		}
	}
	evictsX(t, p.e)
	readmitsX(t, p.e)
	says("beside the row", true)
	evictsX(t, p.e)
	p.register.away.Store(true)
	readmitsX(t, p.e)
	p.register.away.Store(false)
	says("with the register away", false)
}

// A ROW IS KEPT WHOLE AS IT GOES BAD, though nothing is refused over it: a log may lose what it alone names after the next start.
// Once, not with every beat, and until it reads again or is gone.
//
// Mutations: keep only what a refusal rests on; leave out the furthest that the peer ever read; write it on every beat; drop it
// while the row can't be read; keep it once the row is gone.
func TestARowThatRefusedNothingIsKeptWholeAsItGoesBad(t *testing.T) {
	t.Parallel()
	p := startsBesideAPeer(t, rowRefusals[0])
	at := time.Now().UTC().Truncate(time.Second)
	level := p.level // to the microsecond, as the database keeps an instant
	level.StreamCreatedAt = level.StreamCreatedAt.Truncate(time.Microsecond)
	level.CheckpointStoredAt = level.CheckpointStoredAt.Truncate(time.Microsecond)
	tracker, pages := level, level
	tracker.Stood = coord.StoodIn{StreamCreatedAt: at.Add(-time.Hour), Generation: 3, Seq: 7, StoredAt: at.Add(-time.Minute)}
	tracker.Asks, pages.Asks, pages.Seq = new(true), nil, 0
	row := coord.NodePositions{NodeID: "node-x", At: at, Domains: map[string]coord.DomainPosition{
		worklet.Domain{}.Name(): tracker, doclet.Domain{}.Name(): pages}}
	if err := p.back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	p.beats()
	p.keeps("beside the row, which refuses nothing")
	unreadRow(t, p.back, "node-x", true)
	p.beats()
	written := p.table.writes.Load()
	for _, when := range []string{"as the row goes bad", "started again", "and once more"} {
		kept, err := statelog.PeersShown(t.Context(), p.e.core.Load().log.db)
		if err != nil || len(kept) != len(row.Domains) {
			t.Fatalf("%s the node keeps %+v (%v), want one of each of its %d logs", when, kept, err, len(row.Domains))
		}
		for _, k := range kept {
			want := pages
			if k.Stream == (worklet.Domain{}).Stream().Name {
				want = tracker
			}
			if !k.Same(statelog.ShownBy(k.Stream, "node-x", want, at)) || !k.Said.Equal(at) {
				t.Errorf("%s the node keeps %+v, want %+v as of %s", when, k, want, at)
			}
		}
		for range 3 {
			p.beats()
		}
		if now := p.table.writes.Load(); now != written {
			t.Errorf("%s three beats wrote it %d times more", when, now-written)
		}
		p.starts()
	}
	p.says("node-x", false)
	p.beats()
	p.keeps("once the row reads again")

	unreadRow(t, p.back, "node-x", true)
	p.beats()
	p.keeps("as it goes bad once more", "node-x")
	if err := rowsBucket(t, p.back).Purge(t.Context(), coord.PositionKey("node-x")); err != nil {
		t.Fatal(err)
	}
	p.beats()
	p.keeps("once the row is gone")
}

// OF TWO PEERS THE REFUSAL NAMES ONE AND RESTS ON BOTH, so evicting that one doesn't lose what the other showed.
//
// Mutation: keep what the one it names showed.
func TestARefusalOverTwoPeersKeepsWhatBothShowed(t *testing.T) {
	t.Parallel()
	eachRefusal(t, func(t *testing.T, p *besidePeer) {
		p.says("node-x", true)
		p.says("node-y", true)
		p.beats()
		p.keeps("beside both rows", "node-x", "node-y")
		evictsX(t, p.e)
		p.beats()
		p.keeps("with the first evicted", "node-y")
		unreadRow(t, p.back, "node-y", true)
		p.starts()
		p.refuses("started again beside the second's row unreadable", true)
	})
}

// A REFUSAL IS NEVER CONDITIONAL ON WHAT THE DATABASE TAKES: where that can't be written the node refuses all the same, and writes it
// at the next beat that can.
//
// Mutations: refuse only once it is written; go by what is written alone while the row can't be read.
func TestANodeRefusesThoughItCantKeepWhatThatRestsOn(t *testing.T) {
	t.Parallel()
	eachRefusal(t, func(t *testing.T, p *besidePeer) {
		p.table.refuses.Store(true)
		p.says("node-x", true)
		p.beats()
		p.refuses("with nothing written", true)
		p.keeps("with nothing written")
		unreadRow(t, p.back, "node-x", true)
		for range 3 {
			p.beats()
			p.refuses("with nothing written, beside that row unreadable,", true)
		}
		p.says("node-x", true)
		p.table.refuses.Store(false)
		p.beats()
		p.refuses("a beat later", true)
		p.keeps("a beat later", "node-x")
		written := p.table.writes.Load()
		for range 10 {
			p.beats()
		}
		if now := p.table.writes.Load(); now != written {
			t.Errorf("ten beats beside the same row write it %d more times, want none", now-written)
		}
	})
}

// A FLEET THAT REFUSES NOTHING PAYS ONE READ A START: nothing is written in a hundred beats beside a level peer.
//
// Mutations: keep every row; read the table on a beat.
func TestAHealthyFleetKeepsNothingOfItsPeersRows(t *testing.T) {
	t.Parallel()
	p := startsBesideAPeer(t, rowRefusals[0])
	p.says("node-x", false)
	before := p.table.reads.Load()
	p.starts()
	for range 100 {
		p.beats()
	}
	if reads, writes := p.table.reads.Load()-before, p.table.writes.Load(); reads != 1 || writes != 0 {
		t.Errorf("a start and a hundred beats read what is kept %d times and write it %d times, want once and never", reads, writes)
	}
	p.refuses("beside a level peer", false)
}

// readsTo writes node-x's row on the tracker's log at at, as a node that read it to there does, asking what becomes of more as asks says.
func (p *besidePeer) readsTo(at coord.DomainPosition, asks *bool) {
	p.t.Helper()
	at.Asks = asks
	at.Stood = coord.StoodIn{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation, Seq: at.Seq, StoredAt: at.CheckpointStoredAt}
	row := coord.NodePositions{NodeID: "node-x", At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): at}}
	if err := p.back.Fleet.PutPositions(p.t.Context(), row); err != nil {
		p.t.Fatal(err)
	}
	p.beats()
}

// A NODE'S REMOVAL SAYS THAT NOBODY TAKES IT ON where the one node left refuses a log over what the node that goes did to it: to whoever
// asks for it, and on its record, where the alarm finds it. Before that nothing said so, and it waited for good.
//
// Mutations: leave it out of the answer; write nothing on the record.
func TestARemovalBesideTheOneNodeThatRefusesALogSaysSo(t *testing.T) {
	t.Parallel()
	p := startsBesideAPeer(t, rowRefusals[slices.IndexFunc(rowRefusals, func(r rowRefusal) bool { return errors.Is(r.is, statelog.ErrGenerationPassed) })])
	evictsX(t, p.e)
	p.says("node-x", true)
	p.beats()
	p.refuses("beside its row", true)
	waitUntil(t, time.Minute, "this node to leave the removal to another", func() bool { return p.e.declinesRemovals(t.Context()).key != "" })
	leaves := p.e.id + " leaves it to another one, since its copy of the " + worklet.Domain{}.Name() + " log is out of service, and `crewlet retention " +
		"status` there says what to do"
	said, err := p.removesX(NodeRemovalAsk{WithoutCopies: true})
	if err != nil || !slices.Contains(said.Warnings, "Nobody sees to it yet: "+leaves+".") {
		t.Fatalf("whoever asks for it is told %q (%v)", said.Warnings, err)
	}
	d := &nodeRemovalsDuty{node: p.e.id, records: p.back.Fleet, hands: removalByEngine{p.e}, clock: clockHere, declines: p.e.declinesRemovals,
		holder: p.e.dutyHolder(nodeRemovalsDutyName), free: seenFree{span: nodeRemovalsDutyTTL}}
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if is := removalOf(t, p.back.Fleet, "node-x"); is.Waits != "nobody has taken it on: "+leaves {
		t.Errorf("its record says %q", is.Waits)
	}
}

// removesX asks for node-x's removal, and has what comes of it.
func (p *besidePeer) removesX(ask NodeRemovalAsk) (NodeRemovalSaid, error) {
	ask.Node, ask.By = "node-x", ada
	return p.e.NodeRemovals().Remove(p.t.Context(), ask)
}

// A REMOVAL GIVES NOTHING UP THAT NOBODY NAMED: of a node that went on after its eviction it says what that had read and the log doesn't
// hold, and takes somebody's word for it, whether the node's row reads, went bad, or went bad before this node was started again. Every log
// has that node evicted already, so no new eviction gives it up. Once the word is given and the removal is over beside a row that can't be
// read, the refusal that rested on it ends. What a new eviction gave up is named to nobody again.
//
// Mutations: pass over each log that has the node evicted; name what an eviction gave up that stands; go by what a beat found alone.
func TestARemovalNamesWhatANodeThatWentOnHadRead(t *testing.T) {
	t.Parallel()
	went := func(t *testing.T) *besidePeer {
		t.Helper()
		p := startsBesideAPeer(t, rowRefusals[1])
		p.readsTo(p.level, nil)
		evictsX(t, p.e)
		p.beats()
		p.refuses("beside a level peer that is evicted", false)
		at := p.level
		at.Generation++
		at.Seq += 10
		at.CheckpointStoredAt = at.CheckpointStoredAt.Add(-time.Hour) // a record that the log lost is one of some time ago
		p.readsTo(at, nil)
		p.refuses("once the peer went on", true)
		return p
	}
	named := func(p *besidePeer, when string, want bool) {
		t.Helper()
		loss, what := losesOnceDown(p.t, p.e, "node-x")
		of := fmt.Sprintf("it had read %s up to record %d of generation 1", worklet.Domain{}.Stream().Name, p.level.Seq+10)
		if (loss == coord.LosesCopies) != want || strings.Contains(fmt.Sprint(what), of) != want {
			p.t.Errorf("%s its removal loses %q: %q, want it to name that %s: %v", when, loss, what, of, want)
		}
		if _, err := p.removesX(NodeRemovalAsk{Check: true}); err == nil == want {
			p.t.Errorf("%s its removal without a word for that is answered %v, want a refusal: %v", when, err, want)
		}
	}
	t.Run("given up by the removal", func(t *testing.T) {
		t.Parallel()
		p := went(t)
		named(p, "while its row reads", true)
		p.starts()
		// A START KNOWS NOTHING of a row that reads until its first beat has judged the log, and a removal may be asked for before. TEN TIMES,
		// since whoever else judges the eviction meanwhile remembers it for all.
		for range 10 {
			p.e.core.Load().log.against.Forget(worklet.Domain{}.Stream().Name, "node-x")
			named(p, "started again, before a beat judged its row", true)
		}
		p.beats()
		unreadRow(t, p.back, "node-x", true)
		p.beats()
		named(p, "once its row can't be read", true)
		p.starts()
		named(p, "started again beside that row", true)
		p.refuses("started again beside that row", true)

		if _, err := p.removesX(NodeRemovalAsk{WithoutCopies: true}); err != nil {
			t.Fatalf("the removal with somebody's word for the loss is refused: %v", err)
		}
		// A NODE WHOSE COPY OF A LOG IS OUT OF SERVICE LEAVES THE REMOVAL TO ANOTHER ([Engine.declinesRemovals]), and here there is none. So the
		// test ends it as one that serves does, once this node has seen that its copy is out: before that it may still end it itself.
		waitUntil(t, time.Minute, "this node to leave the removal to another", func() bool {
			return p.e.declinesRemovals(t.Context()).key != ""
		})
		waitUntil(t, time.Minute, "the removal to be over", func() bool {
			is, _, err := p.back.Fleet.NodeRemoval(t.Context(), "node-x")
			if err != nil || is.Step == coord.RemovalOut {
				return err == nil
			}
			is.Step, is.StaysOut = coord.RemovalOut, true
			_, ok, err := p.back.Fleet.SetNodeRemoval(t.Context(), is)
			return err == nil && ok
		})
		p.beats()
		p.refuses("once it is removed", false)
		p.keeps("once it is removed")
	})
	t.Run("given up by a new eviction", func(t *testing.T) {
		t.Parallel()
		p := went(t)
		unreadRow(t, p.back, "node-x", true)
		p.beats()
		evictsX(t, p.e)
		p.beats()
		named(p, "evicted again", false)
	})
}

// WHAT KEEPS A REMOVAL FROM KNOWING WHETHER A NODE WENT ON IS SAID AS IT CHANGES, since the duty looks again within seconds. Nothing is
// said, or taken for passed, where whoever asked went away.
//
// Mutations: say it at every ask; say that somebody went away; say nothing once it is read again.
//
// NOT PARALLEL: it reads the process's log.
func TestAnEvictionThatCannotBeJudgedIsLoggedWhenThatChanges(t *testing.T) {
	p := startsBesideAPeer(t, rowRefusals[1])
	p.readsTo(p.level, nil)
	evictsX(t, p.e)
	p.beats()
	s, err := p.e.stateLogOf()
	if err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	asks := func(ctx context.Context) (said []string) {
		before := len(logs.records(t))
		p.e.standingEvictions(ctx, s, []string{"node-x"})
		for _, r := range logs.records(t)[before:] {
			if msg, _ := r["msg"].(string); strings.HasPrefix(msg, "node_removal_eviction_") {
				said = append(said, msg)
			}
		}
		return said
	}
	leaves := func() []string {
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		p.register.leaves.Store(&leave)
		defer p.register.leaves.Store(nil)
		return asks(ctx)
	}
	got := [][]string{asks(t.Context()), leaves()}
	p.register.away.Store(true)
	got = append(got, asks(t.Context()), asks(t.Context()), leaves(), asks(t.Context()))
	p.register.away.Store(false)
	got = append(got, asks(t.Context()), asks(t.Context()))
	unread, again := []string{"node_removal_eviction_unread"}, []string{"node_removal_eviction_read_again"}
	if want := [][]string{nil, nil, unread, nil, nil, nil, again, nil}; !reflect.DeepEqual(got, want) {
		t.Errorf("eight asks logged %q, want %q", got, want)
	}
}

// THAT A NODE ASKS WHAT BECOMES OF WHAT IT HAD READ OUTLIVES A START BESIDE ITS ROW UNREADABLE, so its removal takes somebody's word
// then as before, also where the node was evicted and readmitted before its row went bad. One whose row said that it doesn't ask, or
// didn't say, is removed without one before that start and after it.
//
// Mutations: keep nothing of it over a start; take a row that doesn't say for one that asks; take every kept row for one that asks; let
// a readmission, which doesn't say, stand for the row there.
func TestANodeThatAskedIsRememberedOverARestart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		asks *bool
		back bool // it was evicted and readmitted before its row went bad
	}{"it asks": {asks: new(true)}, "it doesn't": {asks: new(false)}, "it doesn't say": {}, "it asks, and was readmitted since": {new(true), true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, want := startsBesideAPeer(t, rowRefusals[0]), tc.asks != nil && *tc.asks
			p.readsTo(p.level, tc.asks)
			answers := func(when string) {
				t.Helper()
				loss, what := losesOnceDown(t, p.e, "node-x")
				if (loss == coord.LosesCopies) != want || strings.Contains(fmt.Sprint(what), "it asks what becomes of what it had read of") != want {
					t.Errorf("%s its removal loses %q: %q, want it to say that the node asks: %v", when, loss, what, want)
				}
				if _, err := p.removesX(NodeRemovalAsk{Check: true}); err == nil == want {
					t.Errorf("%s its removal without a word for that is answered %v, want a refusal: %v", when, err, want)
				}
			}
			answers("while its row reads")
			if tc.back {
				evictsX(t, p.e)
				readmitsX(t, p.e)
				p.beats()
				answers("readmitted, while its row reads")
			}
			unreadRow(t, p.back, "node-x", true)
			p.beats()
			answers("once its row can't be read")
			p.starts()
			answers("started again beside that row")
			p.starts()
			answers("and once more")
		})
	}
}
