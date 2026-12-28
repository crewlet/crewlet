package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/statelog"
)

// goesDownBy has n go by a settings file of its own that has a node take requests and holds more besides ([reachable]).
func goesDownBy(t *testing.T, n *DownNode, more string) *SettingsFile {
	t.Helper()
	n.settings = reachable(t, more)
	b, err := config.ParseBootstrap(n.settings.File.Text(), config.EnvOnly())
	if err != nil {
		t.Fatal(err)
	}
	n.profile = b.Profile(n.id)
	return n.settings
}

// changesDown is n, which stands in for the engine of a node of f, asked for a change: through another node, or at its own
// address.
func (f *toldFleet) changesDown(t *testing.T, n *DownNode, through bool) func(SettingsChange) (SettingsChanged, error) {
	t.Helper()
	if !through {
		return func(c SettingsChange) (SettingsChanged, error) { return n.Change(t.Context(), c) }
	}
	b := f.started(t, "node-b", nil)
	return func(c SettingsChange) (SettingsChanged, error) { return b.FleetNodes().Change(t.Context(), n.id, c) }
}

// A NODE WHOSE ENGINE CAN'T RUN IS PUT RIGHT FROM ANY OTHER, or at its own address: its file holds the change, and its engine is
// started with that at once, as its last start was asked to run. Its next start is checked with what the file comes to
// hold. The answer comes once the record says the same, and nothing of what the last engine failed at.
//
// Mutations: change the file and leave the engine to its next try; start it and leave the file; check the file as it was;
// answer before the last word is said; forget the mode; say that it restarts, or what it failed at.
func TestAFailedNodeIsStartedWithTheChangeAtOnce(t *testing.T) {
	t.Parallel()
	for door, through := range map[string]bool{"through another node": true, "at its own address": false} {
		t.Run(door, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				w := into(f)
				n := w.failing(t, "stand-in")
				s := goesDownBy(t, n, "node: {max_concurrent: 2} # The rack by the door.\n")
				var checked []string
				s.CheckStart = func(_ context.Context, file string) error {
					staged, err := settingsfile.Read(file)
					if err == nil {
						checked = append(checked, string(staged.Text()))
					}
					return err
				}
				if err := n.starts.AskMode(statelog.ModeMaintenance); err != nil {
					t.Fatal(err)
				}
				ask, let := f.changesDown(t, n, through), w.holdsTheStart()
				n.Start(t.Context())
				synctest.Wait()
				before := f.downTrace(t, n)
				c := changes(`{"node": {"max_concurrent": 4}}`)
				c.Check = true
				would, err := ask(c)
				if after := f.downTrace(t, n); err != nil || would.TriedBy != TriedByStart || would.Away != nil || !reflect.DeepEqual(after, before) {
					t.Fatalf("a check says %+v (%v), and leaves %+v, want %+v", would, err, after, before)
				}

				startsWhenAsked(t, n)
				var made SettingsChanged
				c.Check = false
				answeredOnceSaid(t, let, func() (AwayNode, error) {
					var err error
					made, err = ask(c)
					return AwayNode{}, err
				})
				is := f.downTrace(t, n)
				if !strings.Contains(is.Holds, "max_concurrent: 4} # The rack by the door.") ||
					!slices.Equal(checked, []string{is.Holds, is.Holds}) {
					t.Errorf("the file holds:\n%s\nand the next start was checked with:\n%q", is.Holds, checked)
				}
				if !is.Stands || is.Says.State != coord.AwayGone || is.Says.Reason != coord.AwayRestart || is.Says.Failed != nil ||
					is.Says.By != ada.Name || is.Mode != statelog.ModeMaintenance || is.Says.Mode != string(statelog.ModeMaintenance) || !is.Told || n.Stays() != nil {
					t.Errorf("it leaves %+v, want the engine started for ada, in the mode it was asked to run in", is)
				}
				if want := awayNode(is.Says, clockHere()); made.Away == nil || *made.Away != want || made.Node != "node-a" ||
					made.TriedBy != TriedByStart || !reflect.DeepEqual(asJSON(t, made.Moves), asJSON(t, would.Moves)) || len(made.Moves) != 1 {
					t.Errorf("it answers %+v, want one setting that moves, and that the node says %+v", made, want)
				}
				if last := becameOf(t, s, "node-a"); last.State != settingsfile.ChangeUntried || last.By != ada.Name {
					t.Errorf("beside the file lies %+v, want what the next start is to try", last)
				}
			})
		})
	}
}

// A NODE THAT SOMEBODY STOPPED STAYS SO, through however many changes of its settings: its next start tries them as one, and
// goes back to what the node was at work with last. It says of itself what it did, whoever changes it.
//
// Mutations: start it for a change; end what stands in for it; say that whoever changed it had it stopped; try the last
// change alone; refuse the second; say that it restarts.
func TestAStoppedNodeTriesItsChangesOnceItIsStarted(t *testing.T) {
	t.Parallel()
	for door, through := range map[string]bool{"through another node": true, "at its own address": false} {
		t.Run(door, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				w := into(f)
				n := w.stopped(t, "stand-in")
				s := goesDownBy(t, n, "node: {max_concurrent: 2}\n")
				was, ask := holdsNow(t, s), f.changesDown(t, n, through)
				n.Start(t.Context())
				synctest.Wait()
				before := f.downTrace(t, n)
				for patch, holds := range map[string]string{`{"node": {"max_concurrent": 4}}`: "max_concurrent: 4", `{"node": {"labels": {"disk": "fast"}}}`: "disk: fast"} {
					c := changes(patch)
					c.By = iam.Actor{Name: "bo", Kind: iam.ActorHuman}
					made, err := ask(c)
					is := f.downTrace(t, n)
					if err != nil || made.TriedBy != TriedByNextStart || made.Away == nil || *made.Away != awayNode(before.Says, clockHere()) ||
						!strings.Contains(is.Holds, holds) {
						t.Errorf("%s is answered %+v (%v), and the file holds:\n%s", patch, made, err, is.Holds)
					}
					if is.Told || !reflect.DeepEqual(is.Says, before.Says) {
						t.Errorf("after %s the node says %+v (its engine is started: %v), want what it said: %+v", patch, is.Says, is.Told, before.Says)
					}
				}
				last := becameOf(t, s, "node-a")
				if last.State != settingsfile.ChangeUntried || !slices.Equal(last.Settings, []string{"node.labels", "node.max_concurrent"}) {
					t.Errorf("beside the file lies %+v, want both to be tried", last)
				}
				if proven, err := s.File.Proven("node-a"); err != nil || string(proven.Text()) != was {
					t.Errorf("it would go back to %+v (%v), want what the node was at work with:\n%s", proven, err, was)
				}
				startsWhenAsked(t, n)
				if says, err := n.Order(t.Context(), start); err != nil || says.State != coord.AwayGone || !n.asked.is() {
					t.Errorf("a start is answered %+v (%v)", says, err)
				}
			})
		})
	}
}

// OF TWO CHANGES AT ONCE NEITHER IS LOST OR REFUSED: the second is made to the file that the first left.
//
// Mutation: judge both at once.
func TestADownNodeMakesOneChangeAfterTheOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := into(newToldFleet()).stopped(t, "stand-in")
		s := goesDownBy(t, n, "")
		var checks atomic.Bool
		s.CheckStart = func(context.Context, string) error {
			checks.Store(true)
			defer checks.Store(false)
			time.Sleep(time.Second)
			return nil
		}
		// ONE THAT IS JUDGED TOO EARLY is turned away here. It would wait for the first one's check, where the bubble can't
		// see that it does, and the test for ever.
		over := s.Over
		s.Over = func(b *config.Bootstrap) error {
			if checks.Load() {
				return errors.New("judged before the first change was made")
			}
			return over(b)
		}
		n.Start(t.Context())
		answered := make(chan error, 2)
		for _, patch := range []string{`{"node": {"max_concurrent": 4}}`, `{"node": {"labels": {"disk": "fast"}}}`} {
			synctest.Wait()
			go func() {
				_, err := n.Change(t.Context(), changes(patch))
				answered <- err
			}()
		}
		if one, other := <-answered, <-answered; one != nil || other != nil {
			t.Errorf("two at once are answered %v and %v", one, other)
		}
		if last := becameOf(t, s, "node-a"); !slices.Equal(last.Settings, []string{"node.labels", "node.max_concurrent"}) {
			t.Errorf("beside the file lies %+v, want both to be tried", last)
		}
	})
}

// WHAT HOLDS UP A CHANGE OF A NODE WHOSE ENGINE IS DOWN is what the change is, and what the company loses by it: each role
// counts, since only an engine knows which are needed. NOBODY WHO IS AWAY DOES, nor what the broker has reserved: this
// one is down already. Force gets past what it does past everywhere, and past what can't be told.
//
// Mutations: judge who is away; pass over a role, or name one that another node has; take a fleet that isn't reached for
// one with nobody in it, or a node with no fleet for one that can't be told; read the fleet for a change that asks nothing of it;
// have force get past a file the node wouldn't start with.
func TestWhatHoldsUpAChangeOfADownNode(t *testing.T) {
	t.Parallel()
	const turns, dataAlone = `{"node": {"max_concurrent": 4}}`, `{"node": {"roles": ["data", "ingress"]}}`
	for name, tc := range map[string]struct {
		first func(*testing.T, *toldFleet, *wayIn, *DownNode)
		patch string
		why   string
		// past is whether force gets past it.
		past bool
	}{
		"another node is away": {first: func(t *testing.T, f *toldFleet, _ *wayIn, _ *DownNode) {
			f.started(t, "node-b", nil).DrainAtOnce(t.Context(), ada)
		}, patch: turns},
		"the fleet can't be read, and nothing is asked of it": {first: func(_ *testing.T, _ *toldFleet, w *wayIn, _ *DownNode) {
			w.lost = errStoreDown
		}, patch: turns},
		"another node has the role": {first: func(t *testing.T, f *toldFleet, _ *wayIn, _ *DownNode) { f.started(t, "node-b", nil) },
			patch: `{"node": {"roles": ["data", "ingress", "workers", "gitlet"]}}`},
		"another node has one of two": {first: func(t *testing.T, f *toldFleet, _ *wayIn, _ *DownNode) { f.started(t, "node-b", nil) },
			patch: dataAlone, why: "needed gitlet workers", past: true},
		"no other node takes work": {patch: `{"node": {"roles": ["data", "ingress", "gitlet", "workers"]}}`, why: "needed seats", past: true},
		"it is a node on its own": {first: func(_ *testing.T, _ *toldFleet, w *wayIn, _ *DownNode) {
			w.blocked = fmt.Errorf("reach the fleet: %w", jetstream.ErrNoFleet)
		}, patch: `{"node": {"roles": ["data", "ingress", "gitlet", "workers"]}}`, why: "needed seats", past: true},
		"who has the role can't be read": {first: func(_ *testing.T, _ *toldFleet, w *wayIn, _ *DownNode) {
			w.lost = errStoreDown
		}, patch: dataAlone, why: "undecided", past: true},
		"the fleet isn't reached": {first: func(_ *testing.T, _ *toldFleet, w *wayIn, _ *DownNode) { w.blocked = errStoreDown },
			patch: dataAlone, why: "undecided", past: true},
		"the next start can't be checked": {first: func(_ *testing.T, _ *toldFleet, _ *wayIn, n *DownNode) {
			n.settings.CheckStart = func(context.Context, string) error { return errStoreDown }
		}, patch: turns, why: "undecided", past: true},
		"the next start would fail": {first: func(_ *testing.T, _ *toldFleet, _ *wayIn, n *DownNode) {
			n.settings.CheckStart = wouldFail("no such key")
		}, patch: turns, why: "would_not_start no such key"},
		"it breaks a rule": {patch: `{"node": {"max_concurrent": -1}}`, why: "settings_invalid node.max_concurrent"},
		"somebody else writes the file": {first: func(t *testing.T, _ *toldFleet, _ *wayIn, n *DownNode) {
			goesDownBy(t, n, "node: {managed_by: ansible}\n")
		}, patch: turns, why: "settings_kept managed"},
	} {
		for state, standsIn := range map[coord.AwayState]func(*wayIn, *testing.T, string) *DownNode{
			coord.AwayStopped: (*wayIn).stopped, coord.AwayFailed: (*wayIn).failing,
		} {
			t.Run(string(state)+", "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f := newToldFleet()
					w := into(f)
					n := standsIn(w, t, "stand-in")
					goesDownBy(t, n, "node: {roles: [data, gitlet, ingress, seats, workers]}\n")
					if tc.first != nil {
						tc.first(t, f, w, n)
					}
					n.Start(t.Context())
					startsWhenAsked(t, n)
					before := f.downTrace(t, n)
					c := changes(tc.patch)
					made, err := n.Change(t.Context(), c)
					if got := whyNot(err); got != tc.why || (made.Away == nil) != (tc.why != "") {
						t.Fatalf("it does %+v, refused for %q (%v), want %q", made, got, err, tc.why)
					}
					if tc.why == "" {
						return
					}
					if after := f.downTrace(t, n); !reflect.DeepEqual(after, before) {
						t.Errorf("refused for %q, it leaves %+v, want %+v", tc.why, after, before)
					}
					c.Force = true
					made, err = n.Change(t.Context(), c)
					if (err == nil) != tc.past || (made.Away != nil) != tc.past || !tc.past && whyNot(err) != tc.why {
						t.Errorf("forced, it does %+v (%v), want force to get past it: %v", made, err, tc.past)
					}
				})
			})
		}
	}
}

// WHAT BECOMES OF THE NODE OR OF ITS FILE WHILE A CHANGE IS JUDGED HOLDS, and the change isn't made: a word to start the
// engine or to have it stay down, or an edit on its machine, which nobody's change writes over.
//
// Mutations: look whether it takes a change before it is judged alone, or whether the file is as it was.
func TestAChangeOfADownNodeGivesWayToWhatComesBetween(t *testing.T) {
	t.Parallel()
	told := func(order NodeOrder) func(*testing.T, *DownNode) {
		return func(t *testing.T, n *DownNode) {
			t.Helper()
			go func() { _, _ = n.Order(t.Context(), order) }()
			<-n.Asked()
		}
	}
	const edited = "# Edited as the next start was checked.\n"
	for name, tc := range map[string]struct {
		standsIn func(*wayIn, *testing.T, string) *DownNode
		between  func(*testing.T, *DownNode)
		why      string
		tells    bool
	}{
		"a failed one told to start":  {(*wayIn).failing, told(start), "starting", true},
		"a failed one told to stop":   {(*wayIn).failing, told(stop), "stopping", true},
		"a stopped one told to start": {(*wayIn).stopped, told(start), "starting", true},
		"a failed one's file edited": {(*wayIn).failing, func(t *testing.T, n *DownNode) {
			writeSettings(t, n.settings.File.Path(), holdsNow(t, n.settings)+edited)
		}, "settings_moved", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				n := tc.standsIn(into(f), t, "stand-in")
				s := goesDownBy(t, n, "")
				was := holdsNow(t, s)
				s.CheckStart = func(context.Context, string) error {
					tc.between(t, n)
					return nil
				}
				n.Start(t.Context())
				synctest.Wait()
				made, err := n.Change(t.Context(), changes(`{"node": {"max_concurrent": 4}}`))
				if got := whyNot(err); got != tc.why || made.Away != nil {
					t.Errorf("it does %+v, refused for %q (%v), want %q", made, got, err, tc.why)
				}
				if holds := holdsNow(t, s); strings.TrimSuffix(holds, edited) != was || n.asked.is() != tc.tells {
					t.Errorf("its engine is started or left alone for good: %v, and the file holds:\n%s", n.asked.is(), holds)
				}
				if last, err := s.File.Change("node-a"); err != nil || last != nil {
					t.Errorf("beside the file lies %+v (%v), want no change", last, err)
				}
			})
		})
	}
}

// THE MACHINE MAY STOP AS THE ENGINE IS TO BE STARTED, and the change is made all the same: the next start tries it, whenever
// that is.
//
// Mutation: say that nothing was done.
func TestAChangeStaysThoughTheMachineStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		n := into(f).failing(t, "stand-in")
		s := goesDownBy(t, n, "")
		n.Start(t.Context())
		synctest.Wait()
		answered := make(chan error, 1)
		var made SettingsChanged
		go func() {
			var err error
			made, err = n.Change(t.Context(), changes(`{"node": {"max_concurrent": 4}}`))
			answered <- err
		}()
		<-n.Asked()
		n.Leave(t.Context(), false)
		if err := <-answered; err != nil || len(made.Moves) != 1 || made.Away == nil {
			t.Errorf("it is answered %+v (%v)", made, err)
		}
		if last := becameOf(t, s, "node-a"); last.State != settingsfile.ChangeUntried {
			t.Errorf("beside the file lies %+v, want what the next start is to try", last)
		}
	})
}

// WHETHER A CHANGE THAT MOVES WHO GETS IN HAS TO BE KEPT IS ASKED OF THE SAME FLEET, over the one way there that the node has
// already, and of all that the node's next start tries. Where nothing reaches the fleet, or nothing is there, the node can't
// count on another.
//
// Mutations: ask nobody, or count one that takes no requests; make a way of its own; take a fleet that isn't reached for one
// that has another; look at the last change alone.
func TestAChangeOfADownNodeIsKeptByWhoeverElseGetsIn(t *testing.T) {
	t.Parallel()
	holds := func(roles ...placement.NodeRole) func(*testing.T, *wayIn) {
		return func(t *testing.T, w *wayIn) {
			t.Helper()
			other := placement.NodeProfile{ID: "node-b", Roles: placement.Roles(roles...)}
			if _, _, err := w.leases.TryAcquire(t.Context(), coord.NodeResource(other.ID),
				coord.AcquireOptions{Owner: other.ID + ":1", TTL: time.Hour, Meta: other.Meta()}); err != nil {
				t.Fatal(err)
			}
		}
	}
	const (
		moved = `{"api": {"external_url": "https://crewlet.example.com"}}`
		turns = `{"node": {"max_concurrent": 4}}`
	)
	for name, tc := range map[string]struct {
		first   func(*testing.T, *wayIn)
		patches []string
		needs   bool
	}{
		"another takes requests": {holds(placement.RoleData, placement.RoleIngress), []string{moved}, false},
		"another takes none":     {holds(placement.RoleData, placement.RoleSeats), []string{moved}, true},
		"there is no other":      {func(*testing.T, *wayIn) {}, []string{moved}, true},
		"it has no fleet":        {func(_ *testing.T, w *wayIn) { w.blocked = jetstream.ErrNoFleet }, []string{moved}, true},
		"the fleet isn't reached": {func(t *testing.T, w *wayIn) {
			holds(placement.RoleData, placement.RoleIngress)(t, w)
			w.blocked = errStoreDown
		}, []string{moved}, true},
		"nobody gets in by it":   {func(*testing.T, *wayIn) {}, []string{turns}, false},
		"it joins one that does": {func(*testing.T, *wayIn) {}, []string{moved, turns}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				w := into(f)
				n := w.stopped(t, "stand-in")
				s := goesDownBy(t, n, "")
				tc.first(t, w)
				n.Start(t.Context())
				synctest.Wait()
				for _, patch := range tc.patches {
					made, err := n.Change(t.Context(), changes(patch))
					if err != nil || made.NeedsKeeping != tc.needs || becameOf(t, s, "node-a").NeedsKeeping != tc.needs {
						t.Errorf("%s is answered %+v (%v), and there lies %+v, want that it has to be kept: %v", patch, made, err, becameOf(t, s, "node-a"), tc.needs)
					}
				}
				if w.blocked == nil && w.made != 1 {
					t.Errorf("it made %d ways to the fleet, want the one it has", w.made)
				}
			})
		})
	}
}

// WHAT CAN'T BE DECIDED SAYS WHY, though the way to the fleet was only lost since: whoever asked hears what is wrong with it.
//
// Mutation: say that it isn't reached yet of one that was, or keep an old reason for one that is.
func TestADownNodeSaysWhyItCannotTellWhereTheOthersAre(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := into(newToldFleet())
		n := w.failing(t, "stand-in")
		goesDownBy(t, n, "")
		where := func() error {
			_, err := n.whereAll(t.Context())
			return err
		}
		if err := where(); err == nil || !strings.Contains(err.Error(), "it isn't reached yet") {
			t.Errorf("before it looked for the fleet it says %v", err)
		}
		n.Start(t.Context())
		synctest.Wait()
		if err := where(); err != nil {
			t.Errorf("with a way there it says %v", err)
		}
		w.is(func() { w.lost = errStoreDown })
		time.Sleep(awayTTL)
		synctest.Wait()
		w.is(func() { w.lost, w.blocked = nil, errors.New("connection refused") })
		time.Sleep(awayTTL)
		synctest.Wait()
		if err := where(); err == nil || !strings.Contains(err.Error(), "connection refused") {
			t.Errorf("with nothing to reach it by it says %v", err)
		}
		w.is(func() { w.blocked = nil })
		time.Sleep(awayTTL)
		synctest.Wait()
		if err := where(); err != nil {
			t.Errorf("with a new way there it says %v", err)
		}
	})
}
