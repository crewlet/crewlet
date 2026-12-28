package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// reachable is a settings file of its own that has a node take requests, and holds more besides ([ownFile]).
func reachable(t *testing.T, more string) *SettingsFile {
	t.Helper()
	s := ownFile(t, t.TempDir(), more)
	writeSettings(t, s.File.Path(), strings.Replace(holdsNow(t, s), listensNowhere, atItsAddress, 1))
	file, err := settingsfile.Read(s.File.Path())
	if err != nil {
		t.Fatal(err)
	}
	s.File = file
	return s
}

// onTrial has e run as the engine that a change of settings was started with, which its process settles once it is told to.
func onTrial(t *testing.T, e *Engine, settings ...string) *SettingsFile {
	t.Helper()
	s := reachable(t, "")
	if err := s.File.Make(e.id, s.File.Text(), append(slices.Clone(s.File.Text()), "# Changed.\n"...), settingsfile.Asked{
		By: ada.Name, ByKind: ada.Kind, OperatorID: ada.OperatorID, At: time.Now().UTC(), Settings: settings,
		NeedsKeeping: true}); err != nil {
		t.Fatal(err)
	}
	s.File = triesIt(t, s, e.id)
	s.Keep = func() error { return s.File.Kept(e.id) }
	e.settingsFile = s
	return s
}

// becameOf is what became of the last change of the file that s is of.
func becameOf(t *testing.T, s *SettingsFile, node string) *settingsfile.Change {
	t.Helper()
	last, err := s.File.Change(node)
	if err != nil || last == nil {
		t.Fatalf("its last change reads as %+v (%v)", last, err)
	}
	return last
}

// A CHANGE THAT MAY SHUT EVERYBODY OUT STAYS ONLY ONCE SOMEBODY SAYS SO: one of who gets in to the only node that takes
// requests, or where, in however many steps it came. Nobody is asked for any other, or where nobody could ever say it.
//
// Mutations: want it of every change, or of none; count a node that takes no requests, or one that goes; take a fleet that
// can't be read for one that has another; look at the last step alone; want it of a node that takes no requests any more.
func TestAChangeThatMayShutEverybodyOutNeedsKeeping(t *testing.T) {
	t.Parallel()
	const (
		moved = `{"api": {"external_url": "https://crewlet.example.com"}}`
		turns = `{"node": {"max_concurrent": 4}}`
	)
	another := func(roles ...placement.NodeRole) []placement.NodeProfile {
		return []placement.NodeProfile{{ID: "node-b", Roles: placement.Roles(roles...)}}
	}
	takesThem := another(placement.RoleData, placement.RoleIngress)
	drained := isAway("node-b", coord.AwayDrained)
	drained.Reason = coord.AwayDrain
	for name, tc := range map[string]struct {
		// first is a change that no engine was started with yet.
		first, patch string
		others       []placement.NodeProfile
		away         []coord.NodeAway
		unread       bool
		needs        bool
	}{
		"there is no other node":             {patch: moved, needs: true},
		"another takes requests":             {patch: moved, others: takesThem},
		"another takes none":                 {patch: moved, others: another(placement.RoleData, placement.RoleSeats), needs: true},
		"another that takes them is drained": {patch: moved, others: takesThem, away: []coord.NodeAway{drained}, needs: true},
		"who else there is can't be told":    {patch: moved, others: takesThem, unread: true, needs: true},
		"it moves where they come in":        {patch: `{"api": {"port": 8001}}`, needs: true},
		"nobody gets in by it":               {patch: turns},
		"it joins one that does":             {first: moved, patch: turns, needs: true},
		"it takes that back":                 {first: moved, patch: `{"api": {"external_url": "http://localhost:8000"}, "node": {"max_concurrent": 4}}`},
		"it has the node listen nowhere":     {patch: `{"api": {"external_url": "https://crewlet.example.com", "port": 0}}`},
		"it has the node lose the role": {patch: `{"api": {"external_url": "https://crewlet.example.com"},
			"node": {"roles": ["data", "seats"]}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := besideNodeA(t, placement.Roles(placement.RoleData, placement.RoleIngress), tc.others, tc.away...)
			if tc.unread {
				e.backends.Coord = unlistedLeases{e.backends.Coord}
			}
			s := reachable(t, "")
			judged := func(patch string) settingsJudged {
				t.Helper()
				out, err := s.judge(settingsReader{node: "node-a", runs: true}, changes(patch))
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			if tc.first != "" {
				if err := s.make("node-a", judged(tc.first), ada, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			change := judged(tc.patch)
			if got := mayShutOut("node-a", change.since, change.is, readOnce(t.Context(), e.whereAll)); got != tc.needs {
				t.Errorf("as it is made, whether it has to be kept is %v, want %v", got, tc.needs)
			}
			// And as the node is at work with it.
			e.boot = change.is
			if got := e.MayShutOut(t.Context(), change.since); got != tc.needs {
				t.Errorf("at work with it, whether it has to be kept is %v, want %v", got, tc.needs)
			}
		})
	}
}

// WHETHER A CHANGE HAS TO BE KEPT IS SAID AS IT IS ASKED FOR, checked or made, and lies beside the file for the process that
// tries it. One that joins another is tried with that.
//
// Mutations: leave it out of the answer, of a check, or of what lies there; look at the last step alone.
func TestANodeSaysWhichChangeHasToBeKept(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
		const moved, turns = `{"api": {"port": 8001}}`, `{"node": {"max_concurrent": 4}}`
		for _, steps := range [][]string{{moved, turns}, {turns}} {
			a.settingsFile = reachable(t, "")
			needs := steps[0] == moved
			for _, patch := range steps {
				for _, check := range []bool{true, false} {
					c := changes(patch)
					c.Check = check
					said, err := b.FleetNodes().Change(t.Context(), "node-a", c)
					if err != nil || said.NeedsKeeping != needs {
						t.Errorf("%s (only checked: %v) is answered %+v (%v), want that it has to be kept: %v", patch, check, said, err, needs)
					}
				}
				if last := becameOf(t, a.settingsFile, "node-a"); last.NeedsKeeping != needs {
					t.Errorf("%s lies there as %+v, want that it has to be kept: %v", patch, last, needs)
				}
			}
		}
	})
}

// A NODE KEEPS A CHANGE FOR WHOEVER MAY MAKE IT, once it is at work with it and for as long as it stays up, whichever node they
// ask; asked again, it says that it keeps it.
//
// Mutations: keep it before the node is at work, or on its way down; keep for anybody what only a person changes, or for a
// person alone what isn't; keep one that was taken back, or that nothing was started with; say that it is kept where it
// isn't, or that it isn't where it is; refuse it the second time.
func TestANodeKeepsAChangeForWhoeverMayMakeIt(t *testing.T) {
	t.Parallel()
	told := func(order NodeOrder) func(*testing.T, *toldFleet, *Engine) {
		return func(t *testing.T, _ *toldFleet, e *Engine) { mustTake(t, e, order) }
	}
	for name, tc := range map[string]struct {
		settings  []string
		first     func(*testing.T, *toldFleet, *Engine)
		untrusted bool
		// why is what it is refused for, empty where the node keeps it.
		why string
	}{
		"a person's": {settings: []string{"api.auth.oidc"}},
		"a person's, for one who isn't": {settings: []string{"api.host", "api.port", "node.managed_by"}, untrusted: true,
			why: "settings_person api.host node.managed_by"},
		"anybody's, for one who isn't": {settings: []string{"api.port", "node.max_concurrent"}, untrusted: true},
		"the node was drained since":   {first: told(drain)},
		"it was told to restart since": {first: told(restart), why: "restarting"},
		"it was told to stop since":    {first: told(stop), why: "stopping"},
		"it hasn't got its presence yet": {first: func(_ *testing.T, _ *toldFleet, e *Engine) {
			e.orders.atWork = newSaid()
		}, why: "starting"},
		"its start isn't over": {first: func(_ *testing.T, _ *toldFleet, e *Engine) {
			e.orders.started = newSaid()
		}, why: "starting"},
		"nobody ever changed anything": {first: func(t *testing.T, _ *toldFleet, e *Engine) {
			e.settingsFile = reachable(t, "")
		}, why: "nothing_to_keep"},
		"nothing was started with it yet": {first: func(t *testing.T, _ *toldFleet, e *Engine) {
			e.settingsFile = reachable(t, "")
			changesIt(t, e.settingsFile, "node-a", "# Changed.\n")
		}, why: "nothing_to_keep"},
		"it was taken back": {first: func(t *testing.T, _ *toldFleet, e *Engine) {
			if err := e.settingsFile.File.Failed("node-a", "a taken port"); err != nil {
				t.Fatal(err)
			}
			triesIt(t, e.settingsFile, "node-a")
		}, why: "nothing_to_keep"},
		"somebody wrote over it": {first: func(t *testing.T, _ *toldFleet, e *Engine) {
			writeSettings(t, e.settingsFile.File.Path(), holdsNow(t, e.settingsFile)+"# Edited.\n")
		}, why: "nothing_to_keep"},
		"the process can't settle it": {first: func(_ *testing.T, _ *toldFleet, e *Engine) {
			e.settingsFile.Keep = func() error { return errStoreDown }
		}, why: "failed"},
		"it is settled, and not all of that is written down": {first: func(_ *testing.T, _ *toldFleet, e *Engine) {
			keep := e.settingsFile.Keep
			e.settingsFile.Keep = func() error { return errors.Join(keep(), errStoreDown) }
		}},
		"the node has no file": {first: func(_ *testing.T, _ *toldFleet, e *Engine) { e.settingsFile = nil }, why: "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
				settings := tc.settings
				if settings == nil {
					settings = []string{"api.external_url"}
				}
				onTrial(t, a, settings...)
				if tc.first != nil {
					tc.first(t, f, a)
				}
				synctest.Wait()
				lies := func() (*settingsfile.Change, error) {
					if a.settingsFile == nil {
						return nil, nil
					}
					return a.settingsFile.File.Change("node-a")
				}
				before, err := lies()
				if err != nil {
					t.Fatal(err)
				}
				for _, asked := range []*Engine{b, a, b} {
					kept, err := asked.FleetNodes().KeepSettings(t.Context(), "node-a", SettingsKeep{Trusted: !tc.untrusted, By: ada})
					now, unread := lies()
					if unread != nil {
						t.Fatal(unread)
					}
					if tc.why != "" {
						if got := whyNot(err); got != tc.why || kept != nil || !reflect.DeepEqual(now, before) {
							t.Errorf("asked through %s, it keeps %+v, refused for %q (%v), want %q, and leaves %+v, want %+v", asked.id,
								kept, got, err, tc.why, now, before)
						}
						continue
					}
					if err != nil || kept == nil || kept.State != settingsfile.ChangeKept || !reflect.DeepEqual(asJSON(t, kept), asJSON(t, now)) {
						t.Errorf("asked through %s, it keeps %+v (%v), and there lies %+v", asked.id, kept, err, now)
					}
				}
			})
		})
	}
}

// A NODE WHOSE ENGINE IS DOWN TRIES NOTHING, so there is nothing for it to keep.
//
// Mutation: say that it keeps it.
func TestANodeThatIsDownHasNothingToKeep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		b := f.started(t, "node-b", nil)
		into(f).stopped(t, "stand-in").Start(t.Context())
		synctest.Wait()
		if kept, err := b.FleetNodes().KeepSettings(t.Context(), "node-a", SettingsKeep{Trusted: true, By: ada}); kept != nil ||
			!errors.Is(err, ErrNothingToKeep) {
			t.Errorf("it keeps %+v (%v)", kept, err)
		}
	})
}

// goingBack is a node that goes back from a change that nobody had it keep.
type goingBack struct {
	*toldFleet
	e *Engine
	// broken is that its next start would fail.
	broken atomic.Bool
}

// A NODE GOES BACK BY ITSELF FROM A CHANGE THAT NOBODY HAD IT KEEP, to run as it was asked to, and waits for none of the work
// it runs. The rest of the fleet holds it for so long and no longer, where nobody may get in to end that; a start that would
// fail holds it for good. What somebody has it keep meanwhile it keeps, and what they wrote over the file stays.
//
// Mutations: never go, or before the rest of the fleet is back; wait for that for good; have it go though its next start would
// fail; go on once the change is kept or was written over; stay up for a drain; wait for what it runs; start again at work
// where it was to seal; ask once.
func TestANodeGoesBackFromAChangeThatNobodyKeeps(t *testing.T) {
	t.Parallel()
	const never, pause = -time.Second, 5 * time.Second
	away := func(t *testing.T, f *goingBack) { f.started(t, "node-b", nil).DrainAtOnce(t.Context(), ada) }
	for name, tc := range map[string]struct {
		first func(*testing.T, *goingBack)
		// then comes to be a minute later.
		then func(*testing.T, *goingBack)
		// goes is when the node is on its way, and ends that it tries no more though it stays.
		goes time.Duration
		ends bool
	}{
		"nothing holds it":        {},
		"it was drained":          {first: func(t *testing.T, f *goingBack) { mustTake(t, f.e, drain) }},
		"another node stays away": {first: away, goes: returnWithin},
		"another node is back soon": {first: away, then: func(_ *testing.T, f *goingBack) {
			f.engines["node-b"].away.set(func(*coord.NodeAway) *coord.NodeAway { return nil })
		}, goes: time.Minute},
		"its next start would fail": {first: func(_ *testing.T, f *goingBack) { f.broken.Store(true) }, goes: never},
		"its next start would fail, until somebody puts that right": {
			first: func(_ *testing.T, f *goingBack) { f.broken.Store(true) },
			then:  func(_ *testing.T, f *goingBack) { f.broken.Store(false) }, goes: time.Minute},
		"its next start would fail, beside another that stays away": {first: func(t *testing.T, f *goingBack) {
			away(t, f)
			f.broken.Store(true)
		}, goes: never},
		"somebody has it kept after all": {first: away, then: func(t *testing.T, f *goingBack) {
			if _, err := f.e.FleetNodes().KeepSettings(t.Context(), "node-a", SettingsKeep{Trusted: true, By: ada}); err != nil {
				t.Error(err)
			}
		}, goes: never, ends: true},
		"somebody writes over the file": {first: away, then: func(t *testing.T, f *goingBack) {
			writeSettings(t, f.e.settingsFile.File.Path(), holdsNow(t, f.e.settingsFile)+"# Edited.\n")
		}, goes: never, ends: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &goingBack{toldFleet: newToldFleet()}
				e, _ := f.working(t, "node-a")
				f.e, e.askedMode, e.orders.pause = e, statelog.ModeMaintenance, func() time.Duration { return pause }
				s := onTrial(t, e, "api.port")
				checkedBy(t, e, func(ctx context.Context, file string) error {
					if f.broken.Load() {
						return wouldFail("no such key")(ctx, file)
					}
					return nil
				})
				if tc.first != nil {
					tc.first(t, f)
				}
				synctest.Wait()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				began, over := time.Now(), newSaid()
				go func() {
					e.GoBack(ctx)
					over.say()
				}()
				at := func(after time.Duration) {
					time.Sleep(time.Until(began.Add(after)))
					synctest.Wait()
				}
				if at(max(tc.goes-time.Second, 0)); (e.orders.down.is() || over.is()) != (tc.goes == 0) {
					t.Fatalf("before %v it goes: %v, and tries no more: %v", tc.goes, e.orders.down.is(), over.is())
				}
				if tc.then != nil {
					at(time.Minute)
					tc.then(t, f)
				}
				at(max(tc.goes, time.Minute) + pause + time.Second)
				if tc.goes != never {
					says, on := f.says(t, "node-a")
					stays, told := f.goes("node-a")
					if !over.is() || !e.orders.down.is() || !on || says.Reason != coord.AwayRestart || says.By != "engine" ||
						says.ByKind != iam.ActorSystem || says.Mode != string(statelog.ModeMaintenance) || !told || stays != nil {
						t.Errorf("it tries no more: %v, and says %+v; whoever runs it was told: %v, that it stays down for %+v",
							over.is(), says, told, stays)
					}
					if !e.orders.hurry.is() {
						t.Error("it waits for the work it runs")
					}
					if last := becameOf(t, s, "node-a"); last.State != settingsfile.ChangeTrying {
						t.Errorf("the change is %+v, want it left to the next start, which puts the file back", last)
					}
					return
				}
				if over.is() != tc.ends {
					t.Errorf("it tries no more: %v, want %v", over.is(), tc.ends)
				}
				at(3 * returnWithin)
				if e.orders.down.is() || e.orders.hurry.is() {
					t.Error("it goes all the same in the end")
				}
				cancel()
				if synctest.Wait(); !over.is() {
					t.Error("it goes on trying once its run is over")
				}
			})
		})
	}
}

// A NODE THAT GOES BACK DOESN'T GO PAST A COPY THAT IS KNOWN TO LACK WHAT ITS OWN HOLD, however long another node stays away:
// nobody was asked whether that may be lost. Where no look can tell, it goes once it has waited as long as it does since the
// last one that could, and says what that may lose. ONE THAT CRASHED A MOMENT AGO it waits for too, whatever it did before,
// since that may still turn out to lack some, BUT FOR FOUR MINUTES MORE AT MOST: two others may crash in turn. NOT PARALLEL,
// for the process's log.
//
// Mutations: go past a copy that is found to lack messages as the time is up, or past one that just crashed, or did so for
// the second time in a row; wait for good for those that crash in turn, or begin the time anew for them, or go after one such
// wait; wait for good for one that can't be compared; count the time from before the last look that found one lacking; don't
// say whose copy holds the node, or how long at most; say nothing of what may be lost, or say it where every copy was compared.
func TestANodeThatGoesBackKeepsWhatItsCopiesAloneHold(t *testing.T) {
	const never, pause, lacked = -time.Second, 5 * time.Second, 3 * time.Minute
	lacks, untold := map[string][]string{"A": {"node-c"}}, map[string][]string{"A": {"node-c"}}
	for name, tc := range map[string]struct {
		queue comparedQueue
		// then is what the copies are found as once after has passed, nil for what they were.
		then  *comparedQueue
		after time.Duration
		// crashed is when node-c came back from a crash, inTurn with node-b. Nothing can be told of their copies before told,
		// or at all.
		crashed []time.Duration
		inTurn  bool
		told    time.Duration
		// goes is when the node does, and loses whether that may lose anything.
		goes  time.Duration
		loses bool
	}{
		"every copy is whole":                       {goes: returnWithin},
		"a copy lacks messages":                     {queue: comparedQueue{lacking: lacks}, goes: never},
		"a copy can't be compared":                  {queue: comparedQueue{uncompared: untold}, goes: returnWithin, loses: true},
		"no copy can be":                            {queue: comparedQueue{fail: errStoreDown}, goes: returnWithin, loses: true},
		"one lacks messages, another isn't told of": {queue: comparedQueue{lacking: lacks, uncompared: untold}, goes: never},
		"a copy lacked messages, and is whole":      {queue: comparedQueue{lacking: lacks}, then: &comparedQueue{}, after: lacked, goes: lacked + returnWithin},
		"a copy lacked messages, and isn't told of any more": {queue: comparedQueue{lacking: lacks},
			then: &comparedQueue{uncompared: untold}, after: lacked, goes: lacked + returnWithin, loses: true},
		"a copy lacks messages first as the time is up": {then: &comparedQueue{lacking: lacks}, after: returnWithin - time.Second, goes: never},
		"another crashed as the time is nearly up":      {crashed: []time.Duration{returnWithin - time.Minute}, goes: returnWithin + time.Minute, loses: true},
		"another crashed twice within five minutes": {crashed: []time.Duration{returnWithin - 5*time.Minute, returnWithin - 30*time.Second},
			told: returnWithin + 45*time.Second, goes: returnWithin + 45*time.Second},
		"another crashed twice, and isn't told of": {crashed: []time.Duration{returnWithin - 5*time.Minute, returnWithin - 30*time.Second},
			goes: returnWithin + 90*time.Second, loses: true},
		"two others crash in turn": {inTurn: true, crashed: []time.Duration{returnWithin - 3*time.Minute, returnWithin - 90*time.Second, returnWithin, returnWithin + 90*time.Second,
			returnWithin + 3*time.Minute, returnWithin + 270*time.Second, returnWithin + 6*time.Minute}, goes: returnWithin + 4*time.Minute, loses: true},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				group := groupOf("node-a", "node-b", "node-c")
				group.Peers[0].Self = true
				e := f.started(t, "node-a", &fakeMember{group: group})
				f.started(t, "node-b", nil).DrainAtOnce(t.Context(), ada)
				f.started(t, "node-c", nil)
				e.orders.pause = func() time.Duration { return pause }
				onTrial(t, e, "api.port")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				began, queue := time.Now(), tc.queue
				queue.EventQueue, queue.heard = e.backends.Queue, heardFrom(group)
				queue.during = func() {
					if tc.then != nil && time.Since(began) >= tc.after {
						queue.lacking, queue.uncompared = tc.then.lacking, tc.then.uncompared
					}
					for i, at := range tc.crashed {
						if up := time.Since(began) - at; up >= 0 {
							queue.uncompared, queue.settling = untold, nil
							is := shortcopy.Settling{Member: "node-c", Starts: i + 1}
							if tc.inTurn {
								is = shortcopy.Settling{Member: []string{"node-c", "node-b"}[i%2], Starts: i/2 + 1}
							}
							if is.Until = began.Add(at + shortcopy.SettlesWithin()); up < shortcopy.SettlesWithin() {
								queue.settling = []shortcopy.Settling{is}
							}
						}
					}
					if tc.told > 0 && time.Since(began) >= tc.told {
						queue.uncompared, queue.settling = nil, nil
					}
				}
				e.backends.Queue = &queue
				go e.GoBack(ctx)
				at := func(after time.Duration) {
					time.Sleep(time.Until(began.Add(after)))
					synctest.Wait()
				}
				if tc.goes == never {
					if at(3 * returnWithin); e.orders.down.is() {
						t.Error("it goes")
					}
				} else {
					if at(tc.goes - 2*pause); e.orders.down.is() {
						t.Errorf("it goes before %v", tc.goes)
					}
					if at(tc.goes + 2*pause); !e.orders.down.is() {
						t.Errorf("it still waits after %v", tc.goes)
					}
				}
				var said []string
				waitsForCopy, last := false, ""
				for _, line := range logs.records(t) {
					detail, _ := line["detail"].(string)
					switch line["msg"] {
					case "settings_change_taken_back_unspared":
						said = append(said, detail)
					case "settings_change_not_taken_back":
						waitsForCopy = waitsForCopy || strings.Contains(detail, `"node-c"`)
						last = detail
					}
				}
				if by := began.Add(tc.goes).UTC().Format(time.TimeOnly); len(tc.crashed) > 0 && tc.loses && !strings.Contains(last, "It goes back at "+by+" UTC at the latest, "+MayLose) {
					t.Errorf("it says %q before it goes, want that it does at %s", last, by)
				}
				short := len(tc.queue.lacking) > 0 || tc.then != nil && len(tc.then.lacking) > 0 || len(tc.crashed) > 0
				if waitsForCopy != short {
					t.Errorf("it says that it waits for the copy on node-c: %v", waitsForCopy)
				}
				if len(said) > 1 || (len(said) == 1) != (tc.goes != never) || len(said) == 1 && strings.Contains(said[0], MayLose) != tc.loses {
					t.Errorf("it says that it goes all the same with %q, want that it may lose messages: %v", said, tc.loses)
				}
			})
		})
	}
}

// WHAT KEEPS A NODE FROM GOING BACK IS SAID ONCE: for how long another has been up, whose copies aren't told of yet, is no
// news. NOT PARALLEL, for the process's log.
//
// Mutation: say it anew at each try.
func TestANodeThatGoesBackSaysOnceWhatItWaitsFor(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		f, group := newToldFleet(), groupOf("node-a", "node-b", "node-c")
		group.Peers[0].Self = true
		e := f.started(t, "node-a", &fakeMember{group: group})
		f.started(t, "node-b", nil)
		f.started(t, "node-c", nil)
		e.orders.pause = func() time.Duration { return 5 * time.Second }
		onTrial(t, e, "api.port")
		queue := comparedQueue{EventQueue: e.backends.Queue, heard: heardFrom(group), uncompared: map[string][]string{"A": {"node-c"}},
			settling: []shortcopy.Settling{{Member: "node-c", Up: time.Second, Starts: 1}}}
		queue.during = func() { queue.settling[0].Up += 5 * time.Second }
		e.backends.Queue = &queue
		ctx, cancel := context.WithCancel(t.Context())
		go e.GoBack(ctx)
		time.Sleep(time.Minute)
		cancel()
		synctest.Wait()
		if e.orders.down.is() {
			t.Error("it goes")
		}
	})
	var said []any
	for _, line := range logs.records(t) {
		if line["msg"] == "settings_change_not_taken_back" {
			said = append(said, line["detail"])
		}
	}
	if len(said) != 1 {
		t.Errorf("it says %d times what it waits for: %q", len(said), said)
	}
}

// WHAT SOMEBODY TOLD THE NODE STANDS as the change they didn't keep runs out: it goes back as it comes up again.
//
// Mutation: tell it to restart all the same.
func TestANodeThatWasToldToGoIsLeftToThat(t *testing.T) {
	t.Parallel()
	for _, order := range []NodeOrder{{Op: NodeRestart, Mode: statelog.ModeMaintenance, By: ada}, stop} {
		synctest.Test(t, func(t *testing.T) {
			f := newToldFleet()
			e, _ := f.working(t, "node-a")
			f.started(t, "node-b", nil)
			onTrial(t, e, "api.port")
			mustTake(t, e, order)
			before := f.trace(t, e)
			e.GoBack(t.Context())
			if after := f.trace(t, e); !reflect.DeepEqual(after, before) || e.orders.hurry.is() {
				t.Errorf("told to %s, it leaves %+v, want %+v; it waits for nothing any more: %v", order.Op, after, before,
					e.orders.hurry.is())
			}
		})
	}
}
