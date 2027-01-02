package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// fakeGrowing is a fleet whose node-a sees to a growth: what each server is, and what was done to it.
type fakeGrowing struct {
	mid      *growNote
	cluster  bool
	at       map[string]whereabouts
	ready    []string
	unasked  error
	refuses  map[string]error
	did      []string
	clearing error
}

func (f *fakeGrowing) note() (*growNote, error) { return f.mid, nil }
func (f *fakeGrowing) member() bool             { return f.cluster }

func (f *fakeGrowing) forget() error {
	f.mid = nil
	f.did = append(f.did, "forget")
	return nil
}

func (f *fakeGrowing) where(context.Context, []string) (map[string]whereabouts, error) {
	return f.at, nil
}

func (f *fakeGrowing) waiting(context.Context, coord.FleetGrowth) ([]string, error) {
	return f.ready, f.unasked
}

func (f *fakeGrowing) grow(_ context.Context, node string, _ coord.FleetGrowth) error {
	f.did = append(f.did, "grow "+node)
	return f.refuses[node]
}

func (f *fakeGrowing) clear(n *growNote) error {
	f.did = append(f.did, "clear "+strings.Join(n.Old, " "))
	return f.clearing
}

// did is what was done since the last time that was asked.
func (f *fakeGrowing) since() string {
	said := strings.Join(f.did, ", ")
	f.did = nil
	return said
}

// works is a server whose engine runs and takes work, and finishesWork one that is on its way down. A server that is in neither is down.
func works(node string) whereabouts { return whereabouts{held: &coord.Lease{Owner: node + ":1"}} }

func finishesWork(node string) whereabouts {
	return whereabouts{away: &coord.NodeAway{Node: node, Boot: node + ":1", Reason: coord.AwayRestart, State: coord.AwayDraining}}
}

// seesTo is the duty of node over a company that grows as g, which is written down where it has an id, with the time at now.
func seesTo(t *testing.T, node string, hands *fakeGrowing, g coord.FleetGrowth, now *time.Time) (*growDuty, func() coord.FleetGrowth) {
	t.Helper()
	records := memory.NewFleet()
	clock := func() fleettime.Clock { return fleettime.New(func() time.Time { return *now }, nil) }
	if g.ID != "" {
		g.At, g.Since = now.UTC(), clock().Started()
		if _, taken, err := records.SetFleetGrowth(t.Context(), g); err != nil || !taken {
			t.Fatalf("write the growth down: %v, %v", taken, err)
		}
	}
	d := &growDuty{node: node, records: records, hands: hands, clock: clock, now: func() time.Time { return *now }, down: map[string]time.Time{},
		loop: newWakeful()}
	return d, func() coord.FleetGrowth {
		t.Helper()
		is, _, err := records.FleetGrowth(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
}

// THE ONE SERVER GOES DOWN LAST, AND ONLY ONCE BOTH OTHERS WAIT FOR THE DATA. Until then the record says what is waited for, and each is told
// once that it runs and takes work: one that finishes its own isn't told again, but to hurry, where somebody asked for that since.
//
// Mutations: go with one that waits; tell a server that is on its way down again, or not where it is to hurry; say nothing of what is waited
// for; go on to the move in the same look without writing that down; wait for one that was only drained.
func TestTheServerWithTheDataGoesLast(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	f := &fakeGrowing{at: map[string]whereabouts{"node-b": works("node-b"), "node-c": works("node-c")}}
	d, is := seesTo(t, "node-a", f, aFleetGrowth(coord.FleetGrowthPrepares), &now)
	for _, tc := range []struct {
		name   string
		make   func()
		did    string
		step   coord.FleetGrowthStep
		waits  string
		within time.Duration
	}{
		{"both work", func() {}, "grow node-b, grow node-c", coord.FleetGrowthPrepares, "node-b was told to get ready and node-c was told to get ready", growStep},
		{"one finishes", func() { f.at["node-b"] = finishesWork("node-b") }, "grow node-c", coord.FleetGrowthPrepares,
			"node-b finishes its agents' work and node-c was told to get ready", growStep},
		{"one is down", func() { delete(f.at, "node-b"); f.at["node-c"] = finishesWork("node-c") }, "", coord.FleetGrowthPrepares,
			"node-c finishes its agents' work and node-b gets ready", growStep},
		{"one waits", func() { delete(f.at, "node-c"); f.ready = []string{"node-b"} }, "", coord.FleetGrowthPrepares, "node-c gets ready", growStep},
		{"both wait", func() { f.ready = []string{"node-c", "node-b"} }, "", coord.FleetGrowthMoves, "", growStep},
		{"the last one goes", func() {}, "grow node-a", coord.FleetGrowthMoves, "node-a finishes its agents' work", growStep},
	} {
		tc.make()
		next, err := d.look(t.Context())
		if now := is(); err != nil || next != tc.within || f.since() != tc.did || now.Step != tc.step || now.Waits != tc.waits {
			t.Fatalf("%s: %v, next in %v, %s, waits %q; want %s, waits %q, and done %q", tc.name, err, next, now.Step, now.Waits, tc.step, tc.waits, tc.did)
		}
	}

	drains := finishesWork("node-b")
	drains.away.Reason = coord.AwayDrain
	drained := &fakeGrowing{at: map[string]whereabouts{"node-b": drains, "node-c": finishesWork("node-c")}}
	d, _ = seesTo(t, "node-a", drained, aFleetGrowth(coord.FleetGrowthPrepares), &now)
	if _, err := d.look(t.Context()); err != nil || drained.since() != "grow node-b" {
		t.Errorf("one that was drained, and comes back by nobody's word, isn't told (%v)", err)
	}

	g := aFleetGrowth(coord.FleetGrowthPrepares)
	g.Now = true
	hurried := &fakeGrowing{at: map[string]whereabouts{"node-b": finishesWork("node-b"), "node-c": works("node-c")}}
	d, _ = seesTo(t, "node-a", hurried, g, &now)
	if _, err := d.look(t.Context()); err != nil || hurried.since() != "grow node-b, grow node-c" {
		t.Errorf("one that is to hurry isn't told so (%v)", err)
	}
}

// WHERE ONE OF THE THREE CAN'T TAKE PART, THE COMPANY HASN'T STOOD STILL: the growth has failed, and says by what. One that couldn't be told is
// told again, for as long as it takes, and one that went down has a few minutes to wait for the data.
//
// Mutations: fail for one that couldn't be told, or go on telling one that refuses; give one that is down no time, or all of it; count the
// time of one from when the other went.
func TestAGrowthFailsBeforeTheCompanyStandsStill(t *testing.T) {
	t.Parallel()
	start := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	both := func() map[string]whereabouts {
		return map[string]whereabouts{"node-b": works("node-b"), "node-c": works("node-c")}
	}
	for name, tc := range map[string]struct {
		hands fakeGrowing
		step  coord.FleetGrowthStep // that it is at
		after time.Duration         // since the first look
		want  coord.FleetGrowthStep
		says  string // why it failed, or what it waits for
	}{
		"one refuses": {hands: fakeGrowing{at: both(), refuses: map[string]error{"node-c": &SettingsRefusal{Code: SettingsByHand, Detail: "Ansible writes it"}}},
			step: coord.FleetGrowthPrepares, want: coord.FleetGrowthFailed, says: "node-c can't take part"},
		"one has no place": {hands: fakeGrowing{at: both(), refuses: map[string]error{"node-b": errFleetGrowthUnfit}}, step: coord.FleetGrowthPrepares,
			want: coord.FleetGrowthFailed, says: "node-b can't take part"},
		"one wouldn't start": {hands: fakeGrowing{at: both(), refuses: map[string]error{"node-b": &WouldNotStart{Node: "node-b", Reason: "no key"}}},
			step: coord.FleetGrowthPrepares, want: coord.FleetGrowthFailed, says: "node-b can't take part: node-b wouldn't start again: no key"},
		"one couldn't be told": {hands: fakeGrowing{at: both(), refuses: map[string]error{"node-b": ErrNodeUnanswered}}, step: coord.FleetGrowthPrepares,
			after: time.Hour, want: coord.FleetGrowthPrepares, says: "node-b wasn't told yet"},
		"one is down for a moment": {hands: fakeGrowing{at: map[string]whereabouts{"node-c": finishesWork("node-c")}}, step: coord.FleetGrowthPrepares,
			after: growReady - time.Second, want: coord.FleetGrowthPrepares, says: "node-b gets ready"},
		"one doesn't get ready": {hands: fakeGrowing{at: map[string]whereabouts{"node-c": finishesWork("node-c")}}, step: coord.FleetGrowthPrepares,
			after: growReady, want: coord.FleetGrowthFailed, says: "node-b isn't ready to take the data 5 minutes after it went down for that: its log says why"},
		"nobody can be asked": {hands: fakeGrowing{at: map[string]whereabouts{"node-c": finishesWork("node-c")}, unasked: errors.New("port 6222 is taken")},
			step: coord.FleetGrowthPrepares, after: growReady, want: coord.FleetGrowthFailed, says: "it couldn't be asked: port 6222 is taken"},
		"the last one refuses": {hands: fakeGrowing{refuses: map[string]error{"node-a": errFleetGrowthUnfit}}, step: coord.FleetGrowthMoves, want: coord.FleetGrowthFailed,
			says: "node-a can't take part"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now, hands := start, tc.hands
			d, is := seesTo(t, "node-a", &hands, aFleetGrowth(tc.step), &now)
			for _, now = range []time.Time{start, start.Add(tc.after)} {
				if _, err := d.look(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if g := is(); g.Step != tc.want || !strings.Contains(g.Why+g.Waits, tc.says) {
				t.Errorf("it is %s: %q%q, want %s and %q", g.Step, g.Why, g.Waits, tc.want, tc.says)
			}
			if tc.want == coord.FleetGrowthPrepares {
				return
			}
			hands.since()
			if _, err := d.look(t.Context()); err != nil || hands.since() != "" {
				t.Errorf("a growth that failed goes on (%v)", err)
			}
		})
	}

	now := start
	hands := &fakeGrowing{at: map[string]whereabouts{"node-c": finishesWork("node-c")}}
	d, is := seesTo(t, "node-a", hands, aFleetGrowth(coord.FleetGrowthPrepares), &now)
	for _, at := range []time.Duration{0, growReady - time.Second, growReady + time.Minute} {
		now = start.Add(at)
		if at > 0 { // node-b has been ready since, and node-c has just gone.
			hands.ready, hands.at = []string{"node-b"}, nil
		}
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if g := is(); g.Step != coord.FleetGrowthPrepares {
		t.Errorf("one that went down a minute ago has no time left: %q", g.Why)
	}
}

// WHAT BECAME OF THE MOVE IS SAID BY WHICHEVER OF ITS TWO FILES THE SERVER WENT ON WITH, over what the record says: as one of three it is done,
// though somebody called it off meanwhile, and by its old file it failed.
//
// Mutations: believe the record; say that it is done by the note of another growth; leave the note of one that failed, and move again at the
// next start; forget it before the company was told.
func TestTheServerSaysWhatBecameOfTheMove(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	over := func(id string) *growNote {
		return &growNote{ID: id, Keeper: "node-a", Step: growOver, Since: now}
	}
	fails := &growNote{ID: growID, Keeper: "node-a", Step: growFails, Why: "the disk is full"}
	for name, tc := range map[string]struct {
		node  string
		hands fakeGrowing
		step  coord.FleetGrowthStep
		want  coord.FleetGrowthStep
		why   string
		did   string
	}{
		"it has moved":              {"node-a", fakeGrowing{mid: over(growID), cluster: true}, coord.FleetGrowthMoves, coord.FleetGrowthDone, "", ""},
		"and was called off":        {"node-a", fakeGrowing{mid: over(growID), cluster: true}, coord.FleetGrowthFailed, coord.FleetGrowthDone, "", ""},
		"its note is gone":          {"node-a", fakeGrowing{cluster: true}, coord.FleetGrowthMoves, coord.FleetGrowthDone, "", ""},
		"another growth's note":     {"node-a", fakeGrowing{mid: over("another")}, coord.FleetGrowthFailed, coord.FleetGrowthFailed, "called off", ""},
		"one of the two":            {"node-b", fakeGrowing{mid: over(growID), cluster: true}, coord.FleetGrowthMoves, coord.FleetGrowthMoves, "", ""},
		"it has failed":             {"node-a", fakeGrowing{mid: fails}, coord.FleetGrowthMoves, coord.FleetGrowthFailed, "the disk is full", "forget"},
		"it has failed, called off": {"node-a", fakeGrowing{mid: fails}, coord.FleetGrowthFailed, coord.FleetGrowthFailed, "called off", "forget"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now, g, hands := now, aFleetGrowth(tc.step), tc.hands
			if tc.step == coord.FleetGrowthFailed {
				g.Why = "called off"
			}
			d, is := seesTo(t, tc.node, &hands, g, &now)
			_, err := d.look(t.Context())
			if g := is(); err != nil || g.Step != tc.want || g.Why != tc.why || hands.since() != tc.did {
				t.Errorf("it is %s: %q (%v), want %s: %q, and done %q", g.Step, g.Why, err, tc.want, tc.why, tc.did)
			}
		})
	}
}

// ONE THAT WAS TOLD TO TAKE PART STOPS DOING SO AS SOON AS THE GROWTH IS CALLED OFF, or there is none, and not before: its agents may be
// finishing their work for an hour.
//
// Mutations: forget it on a server that isn't the one with the data; keep it once nothing comes of the growth.
func TestACallOffReachesAServerThatIsOnItsWayDown(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	other := aFleetGrowth(coord.FleetGrowthPrepares)
	other.ID = "another"
	failed := aFleetGrowth(coord.FleetGrowthFailed)
	failed.Why = "called off"
	for name, tc := range map[string]struct {
		g   coord.FleetGrowth
		did string
	}{
		"it goes on":    {aFleetGrowth(coord.FleetGrowthPrepares), ""},
		"it moves":      {aFleetGrowth(coord.FleetGrowthMoves), ""},
		"called off":    {failed, "forget"},
		"another began": {other, "forget"},
		"there is none": {coord.FleetGrowth{}, "forget"},
	} {
		hands := &fakeGrowing{mid: &growNote{ID: growID, Keeper: "node-a", Step: growWaits}}
		d, _ := seesTo(t, "node-b", hands, tc.g, &now)
		if _, err := d.look(t.Context()); err != nil || hands.since() != tc.did {
			t.Errorf("%s: it is in the middle of %+v (%v), want done %q", name, hands.mid, err, tc.did)
		}
	}
}

// THE OLD PLACES ARE KEPT FOR A WEEK, on each of the three, and go then. What can't be removed is tried again.
//
// Mutations: remove them at once, or never; forget them where they are still there.
func TestTheOldPlacesGoInTime(t *testing.T) {
	t.Parallel()
	moved := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	now := moved.Add(growKeepsOld - time.Second)
	hands := &fakeGrowing{mid: &growNote{ID: growID, Keeper: "node-a", Step: growOver, Since: moved, growPlaces: growPlaces{Old: []string{"/data/node.db", "/data/stream"}}},
		cluster: true, clearing: errors.New("busy")}
	d, _ := seesTo(t, "node-b", hands, aFleetGrowth(coord.FleetGrowthDone), &now)
	if _, err := d.look(t.Context()); err != nil || hands.since() != "" {
		t.Errorf("they go before the week is over (%v)", err)
	}
	now = moved.Add(growKeepsOld)
	if _, err := d.look(t.Context()); err == nil || hands.since() != "clear /data/node.db /data/stream" || hands.mid == nil {
		t.Errorf("one that couldn't be removed is forgotten (%v)", err)
	}
	hands.clearing = nil
	if _, err := d.look(t.Context()); err != nil || hands.since() != "clear /data/node.db /data/stream, forget" {
		t.Errorf("they don't go once the week is over (%v)", err)
	}
}

// A SERVER THAT IS TOLD TO TAKE PART WRITES DOWN WHAT IT IS IN THE MIDDLE OF AND GOES DOWN TO COME BACK, whichever server passes that on, and
// whoever else is away. Told again it goes on as it does, and is hurried where it wasn't. One that somebody stops takes no part.
//
// Mutations: refuse it while another is away; leave out the note, or write it where the server wouldn't start; write it again with each word;
// don't hurry; have one that is stopped come back.
func TestAServerTakesPartInAGrowth(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b, c := f.started(t, "node-a", nil), f.started(t, "node-b", nil), f.started(t, "node-c", nil)
		for _, e := range []*Engine{a, b, c} {
			dir := t.TempDir()
			e.settingsFile = ownFile(t, dir, "node: {id: "+e.id+"}\nstore: {path: "+strconv.Quote(filepath.Join(dir, "node.db"))+"}\n")
			e.boot = bootOf(t, e.settingsFile)
		}
		by, hands := iam.Actor{Name: "ada", Kind: iam.ActorHuman}, growByEngine{a}
		g := aFleetGrowth(coord.FleetGrowthPrepares)

		checkedBy(t, b, func(context.Context, string) error { return errors.New("out of memory") })
		if err := hands.grow(t.Context(), "node-b", g); err == nil || b.orders.down.is() {
			t.Fatalf("one whose next start couldn't be looked at takes part: %v", err)
		}
		if note, err := growNoteOf(b.settingsFile, "node-b"); note != nil || err != nil {
			t.Fatalf("and is in the middle of %+v (%v)", note, err)
		}
		checkedBy(t, b, func(context.Context, string) error { return nil })

		if _, err := c.orderSelf(t.Context(), NodeOrder{Op: NodeDrain, By: by}, "node-c"); err != nil {
			t.Fatal(err)
		}
		if err := hands.grow(t.Context(), "node-b", g); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		note, err := growNoteOf(b.settingsFile, "node-b")
		if err != nil || note == nil || note.ID != growID || note.Keeper != "node-a" || note.Step != growWaits || note.Backup != "" {
			t.Fatalf("node-b is in the middle of %+v (%v)", note, err)
		}
		if stays, told := f.goes("node-b"); !told || stays != nil {
			t.Errorf("node-b goes down: %v, and stays down for %+v; want it back", told, stays)
		}
		if says, on := f.says(t, "node-b"); !on || says.Reason != coord.AwayRestart {
			t.Errorf("the record says %+v of node-b, want a restart", says)
		}

		note.Why = "as it was"
		if err = note.keep(b.settingsFile, "node-b"); err != nil {
			t.Fatal(err)
		}
		if err = hands.grow(t.Context(), "node-b", g); err != nil || b.orders.hurry.is() {
			t.Errorf("told again it hurries: %v (%v)", b.orders.hurry.is(), err)
		}
		g.Now = true
		if err = hands.grow(t.Context(), "node-b", g); err != nil || !b.orders.hurry.is() {
			t.Errorf("one that is to hurry doesn't (%v)", err)
		}
		if again, err := growNoteOf(b.settingsFile, "node-b"); err != nil || again == nil || again.Why != "as it was" {
			t.Errorf("each word writes the note anew: %+v (%v)", again, err)
		}

		if _, err = c.orderSelf(t.Context(), NodeOrder{Op: NodeStop, Force: true, By: by}, "node-c"); err != nil {
			t.Fatal(err)
		}
		if err = hands.grow(t.Context(), "node-c", g); !errors.Is(err, ErrNodeStopping) {
			t.Errorf("one that somebody stops takes part: %v", err)
		}

		if err = hands.grow(t.Context(), "node-a", g); err != nil {
			t.Fatal(err)
		}
		if note, err = growNoteOf(a.settingsFile, "node-a"); err != nil || note == nil || filepath.Base(note.Backup) != "last-backup-3f9a2c1e" {
			t.Errorf("the one with the data is in the middle of %+v (%v), want its last backup named", note, err)
		}
	})
}

// A GROWTH IS ASKED FOR ONCE. Asked for again it can be hurried and nothing else, it can be called off until it is over, and then another can begin.
//
// Mutations: take the two in another order for others; begin a second beside the first; forget that somebody hurried it; call off one that is over.
func TestAGrowthUnderWayIsHurriedOrCalledOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a := f.started(t, "node-a", nil)
		grows, by := a.FleetGrowing(), iam.Actor{Name: "ada", Kind: iam.ActorHuman}
		if last, err := grows.Last(t.Context()); last != nil || err != nil {
			t.Fatalf("a company that never grew: %+v (%v)", last, err)
		}
		if _, err := grows.Stop(t.Context(), by); !errors.Is(err, ErrFleetNotGrowing) {
			t.Fatalf("call off none: %v", err)
		}
		g := aFleetGrowth(coord.FleetGrowthPrepares)
		g.At, g.Since, g.Waits = time.Now().UTC(), a.FleetTime().Started(), "node-b finishes its agents' work"
		if _, taken, err := f.record.SetFleetGrowth(t.Context(), g); !taken || err != nil {
			t.Fatal(taken, err)
		}
		ask := func(now bool, with ...string) (FleetGrowthStarted, error) {
			return grows.Start(t.Context(), FleetGrowthOrder{FleetGrowthAsk: FleetGrowthAsk{With: with}, Now: now, By: by})
		}
		if _, err := ask(false, "node-b", "node-d"); !errors.Is(err, ErrFleetGrows) || !strings.Contains(err.Error(), "node-b and node-c") {
			t.Errorf("another beside it: %v, want the two of that one named", err)
		}
		for _, now := range []bool{false, true, false} {
			said, err := ask(now, "node-c", "node-b")
			last, unread := grows.Last(t.Context())
			if err != nil || unread != nil || !said.Again || said.Growth.ID != growID || last.Waits != g.Waits {
				t.Fatalf("asked for again it is %+v (%v, %v), and %+v is kept", said, err, unread, last)
			}
			g.Now = g.Now || now
			if last.Now != g.Now {
				t.Errorf("hurried: %v, want %v", last.Now, g.Now)
			}
		}
		if off, err := grows.Stop(t.Context(), by); err != nil || off.Step != coord.FleetGrowthFailed || off.Why != "called off by ada" || off.Waits != "" {
			t.Errorf("called off it is %+v (%v)", off, err)
		}
		if _, err := grows.Stop(t.Context(), by); !errors.Is(err, ErrFleetNotGrowing) {
			t.Errorf("call off one that is over: %v", err)
		}
		// WHERE NONE IS UNDER WAY THE SERVERS ARE LOOKED AT FIRST, and nothing begins that something speaks against.
		if _, err := grows.Start(t.Context(), FleetGrowthOrder{FleetGrowthAsk: FleetGrowthAsk{With: []string{"node-b"}}, By: by}); !errors.Is(err, ErrInvalidFleetGrowing) {
			t.Errorf("one with a single other server: %v", err)
		}
	})
}
