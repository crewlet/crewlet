package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	queuememory "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// renewingFleet is the nodes of a case: what they share, and how far the fleet's time is past the case's.
type renewingFleet struct {
	records *coordmem.Fleet
	leases  *coordmem.Backend
	later   atomic.Int64
}

func newRenewingFleet() *renewingFleet {
	return &renewingFleet{records: coordmem.NewFleet(), leases: coordmem.New()}
}

// passes has the fleet's time go on by d at once.
func (f *renewingFleet) passes(d time.Duration) { f.later.Add(int64(d)) }

// fileWith is the file of a node that has the keys called so, the first of them active.
func fileWith(names ...string) *config.Bootstrap {
	b := config.DefaultBootstrap()
	b.Secrets.ActiveKeyID = names[0]
	for _, name := range names {
		key := sha256.Sum256([]byte("the key " + name))
		b.Secrets.Keys = append(b.Secrets.Keys, config.SecretKey{ID: name, Material: secrets.EncodeKey(key[:])})
	}
	return &b
}

// underway has each row of a node's status arrive half a second after it was written, as from another machine.
type underway struct{ *coordmem.Fleet }

func (u underway) PutNodeStatusRow(ctx context.Context, row coord.NodeStatusRow) error {
	sleep(ctx, time.Second/2)
	return u.Fleet.PutNodeStatusRow(ctx, row)
}

// engine is a node called name with that file, which has read the fleet's keys. It does what roles say, or all that a node may.
func (f *renewingFleet) engine(t *testing.T, name string, file *config.Bootstrap, roles ...placement.NodeRole) *Engine {
	t.Helper()
	ring, err := keysIn(file)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := fleetkeys.Open(t.Context(), fleetkeys.Config{Records: f.records, File: ring, Node: name,
		New: func(context.Context) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(keys.Sealing())
	if err != nil {
		t.Fatal(err)
	}
	does := placement.DefaultRoles()
	if len(roles) > 0 {
		does = placement.Roles(roles...)
	}
	return &Engine{id: name, cipher: cipher, profile: placement.NodeProfile{ID: name, Roles: does},
		backends: &Backends{Queue: startedQueue(t, queuememory.NewBroker()), Fleet: f.records, Coord: f.leases, Keys: keys},
		clock:    func() time.Time { return time.Now().Add(time.Duration(f.later.Load())) }}
}

// rests is a node as engine has one that was drained: it goes by the fleet's keys, holds no presence, and says on the record of the nodes away
// which of them it has, until the case is over.
func (f *renewingFleet) rests(t *testing.T, name string, file *config.Bootstrap) *Engine {
	t.Helper()
	e := f.engine(t, name, file)
	e.orders = newNodeOrders()
	e.followKeys(t.Context())
	t.Cleanup(e.stopFollowingKeys)
	e.away = newAwayKept(name, testBoot(name), f.records, e.FleetTime, awayTTL, func() int { return 0 }, func() bool { return false })
	e.away.keys = e.keysStatus
	e.away.put(coord.NodeAway{Node: name, Boot: testBoot(name), Reason: coord.AwayDrain, State: coord.AwayDrained, Since: time.Now().UTC()})
	e.away.start(t.Context())
	t.Cleanup(e.away.halt)
	e.orders.started.say()
	return e
}

// runs is a node as engine has one that works with the fleet: it goes by the fleet's keys, and says that it runs and which of them it has, until
// the case is over or it is stopped.
func (f *renewingFleet) runs(t *testing.T, name string, file *config.Bootstrap, roles ...placement.NodeRole) (e *Engine, stop func()) {
	t.Helper()
	e = f.engine(t, name, file, roles...)
	present := func(ctx context.Context) (epoch int64, err error) {
		return saysOfItself(ctx, f.records, f.leases, e.profile, coord.NodeStatusRecord{})
	}
	epoch, err := present(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	e.statusRecords.writer = newStatusRecordWriter(underway{f.records}, name, func() (int64, bool) { return epoch, true },
		func(context.Context) coord.NodeStatusRecord { return coord.NodeStatusRecord{Keys: e.keysStatus()} }, 15*time.Second, time.Now)
	says := startRunning(t.Context(), e.statusRecords.writer.run)
	e.followKeys(t.Context())
	alive := startLoop(t.Context(), sleep, func(ctx context.Context) time.Duration {
		if _, err := present(ctx); err != nil && ctx.Err() == nil {
			t.Errorf("%s says that it runs: %v", name, err)
		}
		return 10 * time.Second
	})
	stop = func() {
		alive.stop()
		e.stopFollowingKeys()
		says.stop()
		ctx, at := context.WithoutCancel(t.Context()), coord.NodeResource(name)
		if held, err := f.leases.Get(ctx, at); err != nil {
			t.Error(err)
		} else if held != nil && held.Owner == testBoot(name) {
			if _, err := f.leases.Release(ctx, at, held.Owner, held.Epoch); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(stop)
	return e, stop
}

// renews has e take its part in the renewal from now on, as amend changes it. What is sealed moves by reseal.
func (f *renewingFleet) renews(t *testing.T, e *Engine, reseal func(context.Context) (resealed, error), amend ...func(*keysRenewal)) {
	t.Helper()
	d, owner := e.keysRenewalHere(), testBoot(e.id)
	d.claim = schedule.ClaimNamedDuty(f.leases, fleetKeysDutyName, owner, e.id, fleetKeysDutyTTL)
	d.giveBack, d.reseal = releaseDuty(f.leases, fleetKeysDutyName, owner), reseal
	for _, change := range amend {
		change(d)
	}
	e.keysRenewal = d
	d.start(t.Context())
	t.Cleanup(e.stopKeysRenewal)
}

func movesNothing(context.Context) (resealed, error) { return resealed{}, nil }

// onRecord is what those nodes put on record of the fleet's key.
func onRecord(t *testing.T, nodes ...*Engine) (out []types.FleetKeyActed) {
	t.Helper()
	for _, e := range nodes {
		said, ok := e.backends.Queue.(*queuememory.Queue)
		if !ok {
			t.Fatalf("%s publishes to %T", e.id, e.backends.Queue)
		}
		for _, ev := range said.History() {
			if is, ok := ev.Data.(*types.FleetKeyActed); ok {
				out = append(out, *is)
			}
		}
	}
	return out
}

// cameByItself is the record of a key that came into use, whoever asked for it.
func cameByItself(key string) types.FleetKeyActed {
	return types.NewFleetKeyActed(types.FleetKeyActed{ActorName: "Crewlet", ActorKind: string(iam.ActorSystem), Action: types.FleetKeyUse, KeyID: key,
		Outcome: types.AuditApplied})
}

// raises is what e has of the renewal for the alarm.
func raises(e *Engine) (past time.Duration, waitsFor string) {
	var out statelog.Reading
	e.keysReading(&out)
	return out.KeyWaitsFor, out.KeyWaits
}

// THE KEY IN USE IS RENEWED BY ITSELF ONCE IT HAS BEEN FOR NINETY DAYS, by the node that holds the duty, and every node that runs seals under the
// new one from then on. What was sealed before moves to it. That it came into use is on record once.
//
// Mutations: renew it sooner, or not at all; whoever holds the duty; leave what was sealed under the old one; put it on record nowhere.
func TestTheFleetsKeysAreRenewedByThemselves(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, file := newRenewingFleet(), fileWith("k1")
		a, _ := f.runs(t, "node-a", file)
		b, _ := f.runs(t, "node-b", file)
		c, _ := f.runs(t, "node-c", file, placement.RoleSeats)
		kept := func(e *Engine) *fleetsecrets.Store { return fleetsecrets.New(f.records, e.cipher) }
		if err := kept(c).Set(t.Context(), "API_KEY", "xyz", secrets.Author{Name: "ada", Kind: "operator"}, secrets.SourceCLI, time.Now()); err != nil {
			t.Fatal(err)
		}
		moves := func(e *Engine) func(context.Context) (resealed, error) {
			return func(ctx context.Context) (did resealed, err error) {
				did.secrets, err = kept(e).Rekey(ctx)
				return did, err
			}
		}
		f.renews(t, a, moves(a)) // It has the duty from now on, and looks every thirty seconds.
		time.Sleep(20 * time.Second)
		f.renews(t, b, moves(b)) // This one looks ten seconds before it each time.
		time.Sleep(585 * time.Second)

		first := a.cipher.ActiveKeyID()
		f.passes(fleetkeys.Every - 20*time.Minute)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if is := a.cipher.ActiveKeyID(); is != first {
			t.Fatalf("minutes before its ninety days are over it is renewed: %s came after %s", is, first)
		}
		f.passes(20 * time.Minute)
		time.Sleep(fleetKeysLook + 20*time.Second)
		synctest.Wait()
		is := a.backends.Keys.Stands().InUse
		if is.ID == first || is.By != "node-a" {
			t.Fatalf("then %s is in use, which %s made, want another one than %s, by node-a, which has the duty", is.ID, is.By, first)
		}
		for _, e := range []*Engine{a, b, c} {
			if under := e.cipher.ActiveKeyID(); under != is.ID {
				t.Errorf("%s seals under %s, want %s", e.id, under, is.ID)
			}
		}
		if rows, err := kept(c).List(t.Context()); err != nil || len(rows) != 1 || rows[0].KeyID != is.ID {
			t.Errorf("what was sealed before = (%+v, %v), want it under %s", rows, err, is.ID)
		}
		if past, waitsFor := raises(a); past != 0 || waitsFor != "" {
			t.Errorf("once that is over it raises %s after %s", waitsFor, past)
		}
		if said := onRecord(t, a, b, c); !slices.Equal(said, []types.FleetKeyActed{cameByItself(is.ID)}) {
			t.Errorf("on record is %+v, want that %s came into use", said, is.ID)
		}
	})
}

// A RENEWAL GOES ON AS SOON AS EACH NODE HAS SAID THAT IT HAS THE NEXT KEY, whoever asked for it: each says so once it has read the key, and the one with
// the duty looks at once then, and every second from there on.
//
// Mutations: say it with the next beat; look only when it is time to; look no more often while it waits for them.
func TestARenewalGoesOnOnceEachNodeHasTheKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, file := newRenewingFleet(), fileWith("k1")
		a, _ := f.runs(t, "node-a", file)
		b, _ := f.runs(t, "node-b", file)
		f.renews(t, a, movesNothing)
		time.Sleep(91 * time.Second) // It looks at 90 and at 120, and each node's next beat is at 105.
		first := a.cipher.ActiveKeyID()
		did, err := b.backends.Keys.Renew(t.Context(), b.FleetTime(), fleetkeys.Anew, b.keysSaid)
		if err != nil || len(did.Waits) == 0 {
			t.Fatalf("somebody asks for another key = (%+v, %v), want it to wait for a node that hasn't heard of it", did, err)
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if is := b.cipher.ActiveKeyID(); is == first {
			t.Error("the next key isn't in use yet three seconds after it was made")
		}
	})
}

// A NODE WHOSE FILE CAN'T OPEN THE NEXT KEY HOLDS THE RENEWAL UP: all go on under the key in use, and an alarm has the node and what its file
// needs, for as long as it is waited for. The renewal goes on by itself once the node has that, or runs no more. After a minute nobody looks
// every second any longer. A node that another has the duty beside raises nothing.
//
// Mutations: raise nothing; leave out what it needs; go on raising it once it is over, or another has the duty; look every second for as long as it waits.
func TestARenewalWaitsForANodeWithoutTheKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		then    func(t *testing.T, f *renewingFleet, stops func())
		renewed bool
	}{
		"that gets it": {renewed: true, then: func(t *testing.T, f *renewingFleet, stops func()) {
			t.Helper()
			stops()
			f.runs(t, "node-c", fileWith("k2", "k1"))
		}},
		"that is stopped": {renewed: true, then: func(_ *testing.T, _ *renewingFleet, stops func()) { stops() }},
		"until another has the duty": {then: func(t *testing.T, f *renewingFleet, _ func()) {
			t.Helper()
			gave, err := releaseDuty(f.leases, fleetKeysDutyName, testBoot("node-a"))(t.Context())
			took, unsaid := schedule.ClaimNamedDuty(f.leases, fleetKeysDutyName, testBoot("node-z"), "node-z", fleetKeysDutyTTL)(t.Context())
			if !gave || !took || err != nil || unsaid != nil {
				t.Fatalf("node-a gives the duty back = (%v, %v), and node-z takes it = (%v, %v)", gave, err, took, unsaid)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newRenewingFleet()
				_, stops := f.runs(t, "node-a", fileWith("k2", "k1"))
				c, stopsC := f.runs(t, "node-c", fileWith("k1"))
				stops()
				a, _ := f.runs(t, "node-a", fileWith("k2")) // The key in its file was changed, but for node-c's.
				first := a.cipher.ActiveKeyID()
				var asked atomic.Int64
				f.renews(t, a, movesNothing, func(d *keysRenewal) {
					others := d.others
					d.others = func(ctx context.Context) ([]fleetkeys.Said, error) {
						asked.Add(1)
						return others(ctx)
					}
				})
				synctest.Wait()
				f.passes(fleetkeys.Every)
				time.Sleep(time.Hour)
				synctest.Wait()
				const want = `node-c needs the key called "k2" in its secrets.keys, as the other nodes have it`
				if past, waitsFor := raises(a); past < 58*time.Minute || past > time.Hour || waitsFor != want {
					t.Errorf("an hour later it raises %q after %s, want %q", waitsFor, past, want)
				}
				if is := a.cipher.ActiveKeyID(); is != first || c.cipher.ActiveKeyID() != first {
					t.Fatalf("node-a seals under %s and node-c under %s, want %s until node-c has the next one", is, c.cipher.ActiveKeyID(), first)
				}
				if n := asked.Load(); n < 100 || n > 200 {
					t.Errorf("in that hour it asked the others %d times, want it to every second of a minute and every thirty from then on", n)
				}
				tc.then(t, f, stopsC)
				time.Sleep(2 * fleetKeysLook)
				synctest.Wait()
				if renewed := a.cipher.ActiveKeyID() != first; renewed != tc.renewed {
					t.Errorf("a minute after that another key is in use: %v, want %v", renewed, tc.renewed)
				}
				if past, waitsFor := raises(a); past != 0 || waitsFor != "" {
					t.Errorf("it still raises %q after %s", waitsFor, past)
				}
			})
		})
	}
}

// A NODE THAT CAN'T OPEN THE KEY IN USE MOVES NOTHING, since all of it would go under an older one. Where no other can do it, it keeps the duty, and once that key is
// to be renewed it raises what its own file needs.
//
// Mutations: move what is sealed to the key that the node seals under; raise it before the key is due; leave out for how long it has been.
func TestANodeThatCantOpenTheKeyInUseMovesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newRenewingFleet()
		a, _ := f.runs(t, "node-a", fileWith("k1"))
		comesIntoUse(t, f.records, fileWith("k2"), "0b0b0b0b0b0b", 2)
		synctest.Wait()
		passes := 0
		f.renews(t, a, func(context.Context) (resealed, error) {
			passes++
			return resealed{}, nil
		})
		time.Sleep(time.Hour)
		synctest.Wait()
		if past, waitsFor := raises(a); past != 0 || waitsFor != "" {
			t.Errorf("while the key in use isn't due yet it raises %q after %s", waitsFor, past)
		}
		f.passes(fleetkeys.Every)
		time.Sleep(time.Hour)
		synctest.Wait()
		const want = `node-a needs the key called "k2" in its secrets.keys, as the other nodes have it`
		if past, waitsFor := raises(a); past < 119*time.Minute || past > 2*time.Hour || waitsFor != want {
			t.Errorf("two hours past its time it raises %q after %s, want %q", waitsFor, past, want)
		}
		if passes != 0 {
			t.Errorf("it moved what is sealed %d times, though it seals under %s", passes, a.cipher.ActiveKeyID())
		}
	})
}

// WHAT IS SEALED UNDER AN OLDER KEY MOVES AS SOON AS ANOTHER IS IN USE, once more each day, for what a node sealed before it had heard of that, and
// sooner after a pass that failed, or of which nobody could confirm a record: a minute later, then twice as long each time, up to an hour. A node that isn't to
// see to it any longer moves nothing, and once it is again, it begins anew: another one's pass may have been cut off.
//
// Mutations: wait before the first pass; never look for more; at once after one that failed, or a day later; take one that nobody could confirm for done; double
// without an end; count the failures of the key before; go on once it isn't this node's; go by its own last pass when it is again.
func TestWhatIsSealedMovesToTheKeyInUse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var (
			mu    sync.Mutex // guards what follows
			at    []time.Duration
			did   resealed
			fails error
			began = time.Now()
		)
		d := &keysRenewal{moves: newWakeful()}
		d.reseal = func(context.Context) (resealed, error) {
			mu.Lock()
			defer mu.Unlock()
			at = append(at, time.Since(began))
			return did, fails
		}
		passes := func(moved resealed, err error) {
			mu.Lock()
			defer mu.Unlock()
			did, fails = moved, err
		}
		d.moves.loop = startLoop(t.Context(), d.moves.wait, d.move)
		t.Cleanup(d.moves.stop)
		in := func(past time.Duration, what string, want ...time.Duration) {
			t.Helper()
			time.Sleep(past)
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(at, want) {
				t.Errorf("%s: it moves what is sealed after %v, want %v", what, at, want)
			}
			at, began = nil, time.Now()
		}
		minutes := func(n ...int) (out []time.Duration) {
			for _, m := range n {
				out = append(out, time.Duration(m)*time.Minute)
			}
			return out
		}
		in(72*time.Hour, "there is no key to move it to yet")
		d.movesTo("one")
		in(49*time.Hour, "a key is in use", 0, 24*time.Hour, 48*time.Hour)
		d.movesTo("one")
		in(time.Hour, "that one still is")
		d.movesTo("two")
		in(time.Hour, "another one is", 0)
		passes(resealed{}, errors.New("a value that nothing opens"))
		d.movesTo("three")
		in(5*time.Hour, "each pass fails", minutes(0, 1, 3, 7, 15, 31, 63, 123, 183, 243)...)
		d.movesTo("four")
		in(2*time.Minute, "another key is in use while they do", minutes(0, 1)...)
		passes(resealed{}, nil)
		in(24*time.Hour, "they don't any more", time.Minute)
		in(24*time.Hour, "a day after that", time.Minute)
		d.movesTo("")
		in(time.Hour, "another node sees to it")
		passes(resealed{access: accessdomain.ResealReport{Unknown: 1}}, nil)
		d.movesTo("four")
		in(2*time.Minute, "it is this node's again, and nobody confirms what it moves", minutes(0, 1)...)
	})
}

// A PASS THAT TAKES LONG HOLDS NO RENEWAL UP and keeps the duty where it is. A key that comes into use meanwhile has a pass of its own right after it.
//
// Mutations: look and move in one loop; miss the key that came into use in the middle of a pass.
func TestALongPassHoldsNoRenewalUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, file := newRenewingFleet(), fileWith("k1")
		a, _ := f.runs(t, "node-a", file)
		b, _ := f.runs(t, "node-b", file)
		var began atomic.Int32
		f.renews(t, a, func(ctx context.Context) (resealed, error) {
			began.Add(1)
			sleep(ctx, 10*time.Minute)
			return resealed{}, nil
		})
		synctest.Wait()
		f.renews(t, b, func(context.Context) (resealed, error) {
			t.Error("node-b moves what is sealed, though node-a has the duty")
			return resealed{}, nil
		})
		first := a.cipher.ActiveKeyID()
		f.passes(fleetkeys.Every)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if is, n := a.cipher.ActiveKeyID(), began.Load(); is == first || n != 1 {
			t.Errorf("while the first pass goes on another key is in use: %v; it began %d passes, want 1", is != first, n)
		}
		time.Sleep(6 * time.Minute)
		synctest.Wait()
		if n := began.Load(); n != 2 {
			t.Errorf("once that is over it began %d passes, want one for the key that came into use", n)
		}
	})
}

// A NODE THAT CAN'T OPEN THE KEY IN USE LEAVES THE RENEWAL TO ONE THAT CAN AND MAY HOLD THE DUTY. Where there is none, or nobody can tell, it stays with this one,
// which raises what is missing.
//
// Mutations: keep it; leave it to one without the company's data, to one that runs no duties, to one that says nothing or can't open it either; never to a drained
// one; leave it though this node opens that key, or while nobody can tell.
func TestWhomANodeLeavesTheRenewalTo(t *testing.T) {
	t.Parallel()
	type beside = func(*testing.T, *renewingFleet)
	runs := func(file *config.Bootstrap, roles ...placement.NodeRole) beside {
		return func(t *testing.T, f *renewingFleet) {
			t.Helper()
			f.runs(t, "node-b", file, roles...)
		}
	}
	one, both, changed := fileWith("k1"), fileWith("k2", "k1"), fileWith("k2") // Before the file's key is changed, meanwhile and after it.
	for name, tc := range map[string]struct {
		others beside
		opens  bool   // this node opens the key in use itself
		silent string // the question that nobody answers
		leaves bool
	}{
		"no other runs":    {others: func(*testing.T, *renewingFleet) {}},
		"another opens it": {others: runs(changed), leaves: true},
		"this one does":    {others: runs(changed), opens: true},
		"a drained one opens it": {leaves: true, others: func(t *testing.T, f *renewingFleet) {
			t.Helper()
			n := isAway("node-b", coord.AwayDrained)
			n.Keys, n.Roles = &coord.KeysStatus{Newest: "0b0b0b0b0b0b"}, "data,workers"
			writesAway(t.Context(), t, f.records, n)
		}},
		"one without the company's data": {others: runs(changed, placement.RoleSeats, placement.RoleWorkers)},
		"one that runs no duties":        {others: runs(changed, placement.RoleSeats, placement.RoleData)},
		"one that can't either":          {others: runs(one)},
		"one that says nothing": {others: func(t *testing.T, f *renewingFleet) {
			t.Helper()
			if _, err := saysOfItself(t.Context(), f.records, f.leases, placement.NodeProfile{ID: "node-b"}, coord.NodeStatusRecord{}); err != nil {
				t.Fatal(err)
			}
		}},
		"nobody can tell": {others: runs(changed), silent: "who takes no work"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, file := newRenewingFleet(), one
				if tc.opens {
					file = both
				}
				a, _ := f.runs(t, "node-a", file)
				_, stops := f.runs(t, "node-z", both) // It seals the first key for a file that was changed.
				stops()
				tc.others(t, f)
				comesIntoUse(t, f.records, changed, "0b0b0b0b0b0b", 2)
				time.Sleep(15 * time.Second) // Each has said what it has of that.
				synctest.Wait()
				if shut := slices.Contains(a.backends.Keys.Says().Shut, "0b0b0b0b0b0b"); shut == tc.opens {
					t.Fatalf("node-a can't open the key in use: %v, want %v", shut, !tc.opens)
				}
				a.backends.Fleet = silentTo{f.records, tc.silent}
				ctx, over := context.WithTimeout(t.Context(), time.Second)
				defer over()
				got := a.declinesKeys(ctx)
				if leaves := got.key != ""; leaves != tc.leaves {
					t.Fatalf("it leaves the renewal to another: %v (%s), want %v", leaves, got.detail, tc.leaves)
				}
				if tc.leaves && (!strings.Contains(got.detail, "0b0b0b0b0b0b") || !strings.Contains(got.detail, "node-b can")) {
					t.Errorf("it says that %s", got.detail)
				}
			})
		})
	}
}

// THE LOG HAS WHOM A RENEWAL WAITS FOR ONCE, after a minute: each node takes a moment, and a line at every look would bury the rest.
//
// Mutations: log it at once, or at every look; never what it waits for next.
func TestARenewalThatWaitsIsLoggedOnce(t *testing.T) { // not parallel: it reads the log
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		f := newRenewingFleet()
		a, _ := f.runs(t, "node-a", fileWith("k1"))
		d := a.keysRenewalHere()
		logged := func() (what []any) {
			for _, line := range logs.records(t) {
				if line["msg"] == "fleet_key_waits" {
					what = append(what, line["waits_for"])
				}
			}
			return what
		}
		waits := func(node string, past time.Duration, want ...any) {
			t.Helper()
			d.waitsFor(t.Context(), []fleetkeys.Waiting{{Node: node}})
			if got := logged(); !slices.Equal(got, want) {
				t.Errorf("after %s of waiting for %s the log has %v, want %v", past, node, got, want)
			}
		}
		const b, c = "node-b hasn't said yet that it has the next key", "node-c hasn't said yet that it has the next key"
		waits("node-b", 0)
		time.Sleep(fleetKeysQuiet - time.Second)
		waits("node-b", fleetKeysQuiet-time.Second)
		time.Sleep(time.Second)
		waits("node-b", fleetKeysQuiet, b)
		time.Sleep(time.Hour)
		waits("node-b", time.Hour, b)
		waits("node-c", 0, b)
		time.Sleep(fleetKeysQuiet)
		waits("node-c", fleetKeysQuiet, b, c)
	})
}

// AN ENGINE RENEWS THE KEYS BY ITSELF, AND ALL THAT THE FLEET SEALED MOVES TO THE NEW ONE, wherever it is kept: the company's secrets, what the identity log has
// of its people, and what the access log has of what was run and decided. A secret that nothing opens any more keeps none of that where it is. Its report raises
// what a renewal waits for.
//
// Mutations: never start it; leave out one of the three; end at the first that fails; have the report ask nothing of it.
func TestAnEngineRenewsTheKeysAndMovesAllThatIsSealed(t *testing.T) {
	t.Parallel()
	e, b := retentionNode(t)
	ctx, first := t.Context(), e.cipher.ActiveKeyID()
	company, ada := fleetsecrets.New(e.backends.Fleet, e.cipher), secrets.Author{Name: "ada", Kind: "operator"}
	if err := company.Set(ctx, "API_KEY", "xyz", ada, secrets.SourceCLI, time.Now()); err != nil {
		t.Fatal(err)
	}
	ring, err := keysIn(fileWith("k9"))
	if err != nil {
		t.Fatal(err)
	}
	lost, err := secrets.NewCipher(ring)
	if err != nil {
		t.Fatal(err)
	}
	if err := fleetsecrets.New(e.backends.Fleet, lost).Set(ctx, "LOST", "xyz", ada, secrets.SourceCLI, time.Now()); err != nil {
		t.Fatal(err)
	}
	join(t, e, iamdomain.Creation{Kind: iam.KindPerson, Email: "ada@example.com", Login: "ada.lovelace", Seat: founderSeat})
	if err := (sshAudit{engine: e}).RecordCommand(ctx, time.Now(), accessdomain.NewCommand{ID: uuid.NewString(), Handle: "sre", Host: "api-1",
		User: "crewlet-ops", Level: accessdomain.LevelOperate, Command: "uptime", Approver: "ops-lead", Decision: accessdomain.DecisionApproved, Ran: true}); err != nil {
		t.Fatal(err)
	}
	var saw string
	defer func() {
		if t.Failed() {
			t.Logf("the first key is %s, the one in use %s, and %s", first, e.cipher.ActiveKeyID(), saw)
		}
	}()
	allUnder := func(key string) bool {
		t.Helper()
		rows, err := company.List(ctx)
		people, unread := e.IdentityKeyring().SealedKeys(ctx)
		access, unsaid := e.AccessKeyring().SealedKeys(ctx)
		if err := errors.Join(err, unread, unsaid); err != nil {
			t.Fatal(err)
		}
		saw = fmt.Sprintf("the company's secrets are %+v, people's values %v, what was run %v", rows, people.People, access.Values)
		others := slices.DeleteFunc(rows, func(r secrets.Record) bool { return r.KeyID == key })
		return len(others) == 1 && others[0].Name == "LOST" && people.People[key] > 0 && people.Outside(key) == 0 &&
			access.Values[key] > 0 && access.Outside(key) == 0
	}
	waitUntil(t, 20*time.Second, "all three to be under the first key", func() bool { return allUnder(first) })

	const old = "0b0b0b0b0b0b"
	then := fleettime.New(func() time.Time { return time.Now().Add(-fleetkeys.Every - time.Hour) }, nil).Started()
	cameIntoUse(t, e.backends.Fleet, &b, old, 2, then)
	waitUntil(t, time.Minute, "all three to be under one that came after a key of ninety days", func() bool {
		is := e.cipher.ActiveKeyID()
		return is != first && is != old && allUnder(is)
	})
	waitUntil(t, 20*time.Second, "the event log to have that another key came into use", func() bool {
		rows, err := e.backends.Store.Events().List(ctx, store.ListQuery{FloorAt: time.Now(), Type: types.FleetKeyActed{}.EventType(), Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(rows) == 1 && rows[0].Summary == "Crewlet brought another encryption key into use"
	})

	e.stopKeysRenewal() // It would take back what is put in here.
	e.keysWaits.Store(&keysWait{time.Hour, "node-z hasn't said yet that it has the next key"})
	if rep := e.retention.Load().Report(ctx); !alarmed(rep, statelog.KindFleetKeyWaits) {
		t.Errorf("a renewal that has waited for an hour isn't among the alarms of the report: %+v", rep.Alarms)
	}
}
