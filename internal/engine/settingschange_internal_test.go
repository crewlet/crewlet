package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// changes is a change of a node's settings by ada, who may make any, to what patch gives.
func changes(patch string) SettingsChange {
	return SettingsChange{Patch: json.RawMessage(patch), Trusted: true, By: ada}
}

// goesBy has e go by a settings file of its own that holds more besides ([ownFile]).
func goesBy(t *testing.T, e *Engine, more string) *SettingsFile {
	t.Helper()
	e.settingsFile = ownFile(t, t.TempDir(), more)
	return e.settingsFile
}

// holdsNow is what the settings file that s is of holds now.
func holdsNow(t *testing.T, s *SettingsFile) string {
	t.Helper()
	text, err := os.ReadFile(s.File.Path())
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// brokerWith is a node's queue whose embedded broker has reserved as much as budget says.
type brokerWith struct {
	hearsAll
	budgetReader
}

// reserved has e's broker have reserved as much as budget says.
func reserved(e *Engine, budget budgetReader) {
	e.backends.Queue = brokerWith{e.backends.Queue.(hearsAll), budget}
}

// whyNot is what err refuses a change for, and which settings, nodes or roles it names.
func whyNot(err error) string {
	if err == nil {
		return ""
	}
	r := nodeReplyFor(err)
	said := []string{string(r.Code)}
	if r.Unchanged != nil {
		said = append(said, string(r.Unchanged.Code))
	}
	for _, move := range r.Moves {
		said = append(said, move.Path)
	}
	for _, problem := range r.Problems {
		said = append(said, problem.Path)
	}
	for _, other := range r.Others {
		said = append(said, other.Node)
	}
	if r.Roles != nil {
		for _, role := range r.Roles.Roles {
			said = append(said, string(role))
		}
	}
	if r.Fails != nil {
		said = append(said, r.Fails.Reason)
	}
	return strings.Join(said, " ")
}

// trace is all that a change leaves behind it: in the settings file and beside it, on the fleet's record, for the node's
// next start and with whoever runs its engine.
type trace struct {
	Holds  string
	Beside []string
	Says   coord.NodeAway
	Stands bool
	Mode   statelog.MaintenanceMode
	Told   bool
}

func (f *toldFleet) trace(t *testing.T, e *Engine) trace {
	t.Helper()
	out := f.traceBeside(t, e.id, e.settingsFile, e.starts)
	_, out.Told = f.goes(e.id)
	return out
}

// downTrace is the same of a node that n answers for, which ends as somebody has the engine started.
func (f *toldFleet) downTrace(t *testing.T, n *DownNode) trace {
	t.Helper()
	out := f.traceBeside(t, n.id, n.settings, n.starts)
	out.Told = n.asked.is()
	return out
}

func (f *toldFleet) traceBeside(t *testing.T, id string, s *SettingsFile, starts nodestart.Files) trace {
	t.Helper()
	synctest.Wait()
	out := trace{Holds: holdsNow(t, s)}
	lies, err := os.ReadDir(filepath.Dir(s.File.Path()))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range lies {
		out.Beside = append(out.Beside, entry.Name())
	}
	out.Says, out.Stands = f.says(t, id)
	if out.Mode, err = starts.AskedMode(); err != nil {
		t.Fatal(err)
	}
	return out
}

// WHAT IS WRONG WITH A CHANGE IS SAID IN ONE ORDER, whatever else is wrong with it: first that the node isn't one to take
// it now; then what whoever edited the file would have to put right; then who may ask for it, and what keeps the engine
// from writing it, so that a person who has to write it is handed one that the node would start with; and last what the
// fleet needs the node for. WHATEVER REFUSES IT, nothing was done.
//
// Mutations: put any of the steps before the one it follows, or leave it out; tell the node, write the file, or ask for the
// next start's mode before all is judged.
func TestWhatIsWrongWithAChangeIsSaidInOneOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		f.started(t, "node-b", nil).DrainAtOnce(t.Context(), ada)
		e := f.node(t, "node-a", "1", nil)
		e.askedMode = statelog.ModeMaintenance
		reserved(e, budgetOf{Committed: 9 * gib, Limit: 90 * gib, Source: jetstream.BudgetServerStore})
		// file has the node go by one that holds more, whose command line wouldn't go with four turns at once, and which it
		// wouldn't start with.
		file := func(more string) func() {
			return func() {
				goesBy(t, e, more).CheckStart = wouldFail("no such key")
				e.settingsFile.Over = func(b *config.Bootstrap) error {
					if b.Node.MaxConcurrent != 4 {
						return nil
					}
					return &config.Fault{Path: config.Path{"node", "max_concurrent"}, Kind: config.ErrConflict, Detail: "beside a flag"}
				}
			}
		}
		const (
			roles    = "node: {roles: [data, seats], max_concurrent: 2"
			plain    = roles + "}\n"
			repeated = "node: {roles: [data, seats], max_concurrent: &two 2}\nstore: {max_open_conns: *two}\n"
			managed  = roles + ", managed_by: ansible}\n"
		)
		c := changes(`[]`)
		c.Base, c.Trusted = "what it said an hour ago", false
		asks := func(patch string) func() { return func() { c.Patch = json.RawMessage(patch) } }
		const fits = `"node": {"max_concurrent": 5, "roles": ["data"]}, "api": {"host": "0.0.0.0"}`

		file(managed)()
		well := holdsNow(t, e.settingsFile)
		writeSettings(t, e.settingsFile.File.Path(), "node: [")
		for _, step := range []struct {
			why string
			// right puts that right.
			right func()
		}{
			{"starting", func() { e.takeOrders(t.Context()) }},
			{"settings_kept unreadable", func() { writeSettings(t, e.settingsFile.File.Path(), well) }},
			{"settings_moved", func() { c.Base = "" }},
			{"invalid", asks(`{"store": {"path": "/srv/b.db"}, "node": {"max_concurrent": -1, "roles": ["data"]},
				"logging": {"level": "info"}, "api": {"host": "${NOBODY}"}, "stream": {"replicas": 3, "store_max_bytes": 8589934592}}`)},
			{"settings_procedure store.path", asks(`{"node": {"max_concurrent": -1, "roles": ["data"]},
				"logging": {"level": "info"}, "api": {"host": "${NOBODY}"}, "stream": {"replicas": 3, "store_max_bytes": 8589934592}}`)},
			{"settings_fleet stream.replicas", asks(`{"node": {"max_concurrent": -1, "roles": ["data"]},
				"logging": {"level": "info"}, "api": {"host": "${NOBODY}"}, "stream": {"store_max_bytes": 8589934592}}`)},
			// Which nothing on this node answers for.
			{"settings_invalid api.host", asks(`{"node": {"max_concurrent": -1, "roles": ["data"]},
				"logging": {"level": "info"}, "api": {"host": "0.0.0.0"}, "stream": {"store_max_bytes": 8589934592}}`)},
			{"settings_invalid node.max_concurrent", asks(`{"node": {"max_concurrent": 4, "roles": ["data"]},
				"logging": {"level": "info"}, "api": {"host": "0.0.0.0"}, "stream": {"store_max_bytes": 8589934592}}`)},
			// Which a flag gives.
			{"settings_invalid logging.level", asks(`{"node": {"max_concurrent": 4, "roles": ["data"]},
				"api": {"host": "0.0.0.0"}, "stream": {"store_max_bytes": 8589934592}}`)},
			{"settings_person api.host", func() { c.Trusted = true }},
			{"settings_invalid node.max_concurrent", asks(`{` + fits + `, "stream": {"store_max_bytes": 8589934592}}`)},
			{"settings_kept managed", file(repeated)},
			{"settings_kept by_hand", file(plain)},
			{"settings_invalid stream.store_max_bytes", asks(`{` + fits + `}`)},
			{"needed seats", func() { f.started(t, "node-c", nil) }},
			{"would_not_start no such key", func() { e.settingsFile.CheckStart = nil }},
			{"others_away node-b", func() { c.Force = true }},
		} {
			before := f.trace(t, e)
			for _, c.Check = range []bool{true, false} {
				out, err := e.changeSettings(t.Context(), c, "node-b")
				if got := whyNot(err); got != step.why {
					t.Fatalf("with all that comes after it wrong too, it is refused for %q (%v), want %q", got, err, step.why)
				}
				if out.entry != nil || len(out.Moves) > 0 || len(out.Warnings) > 0 {
					t.Errorf("refused for %q, it says that it does %+v", step.why, out)
				}
			}
			if after := f.trace(t, e); !reflect.DeepEqual(after, before) {
				t.Errorf("refused for %q, it leaves %+v, want %+v", step.why, after, before)
			}
			step.right()
			synctest.Wait()
		}
		if out, err := e.changeSettings(t.Context(), c, "node-b"); err != nil || out.entry == nil {
			t.Errorf("with all of that put right it does %+v (%v)", out, err)
		}
	})
}

// A CHANGE IS THAT, AND THE RESTART IT TAKES: the file holds it, and beside it who asked for what; the record says that
// the node restarts for them, and whoever runs its engine starts another, as this one was asked to run. What the next
// start is checked with is what the file comes to hold, and nothing of that check stays there.
//
// Mutations: restart without the mode that this start was asked for; check the next start with the file as it is; ask it
// of a text and write another; say nothing of who; leave the checked one there.
func TestAChangeOfItsSettingsRestartsTheNode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		s := goesBy(t, e, "node: {max_concurrent: 2} # The rack by the door.\n")
		var checked []string
		e.askedMode, s.CheckStart = statelog.ModeMaintenance, func(_ context.Context, file string) error {
			text, err := os.ReadFile(file)
			checked = append(checked, string(text))
			return err
		}
		was := holdsNow(t, s)
		c := changes(`{"node": {"max_concurrent": 4, "labels": {"zone": "eu"}}}`)
		out, err := e.changeSettings(t.Context(), c, "node-b")
		if err != nil {
			t.Fatal(err)
		}
		open := config.SettingRule{Class: config.SettingOpen}
		if want := []config.SettingMove{{Path: "node.labels", SettingRule: open, After: map[string]any{"zone": "eu"}},
			{Path: "node.max_concurrent", SettingRule: open, Before: int64(2), After: int64(4)}}; !reflect.DeepEqual(out.Moves, want) {
			t.Errorf("it moves %+v, want %+v", out.Moves, want)
		}
		is := f.trace(t, e)
		if !is.Stands || is.Says.Reason != coord.AwayRestart || is.Says.By != ada.Name || out.entry == nil ||
			!is.Says.Since.Equal(out.entry.Since) || is.Mode != statelog.ModeMaintenance || !is.Told || !e.orders.down.is() {
			t.Errorf("the node, which says %+v, is %+v, want it to restart for ada as it was asked to run", out.entry, is)
		}
		if stays, _ := f.goes("node-a"); stays != nil {
			t.Errorf("whoever runs its engine is told that it stays down for %+v", stays)
		}
		if is.Holds == was || !strings.Contains(is.Holds, "# The rack by the door.") || !slices.Equal(checked, []string{is.Holds}) {
			t.Errorf("the file holds:\n%s\nand the next start was checked with:\n%q", is.Holds, checked)
		}
		const file = ".crewlet.yaml@node-a"
		if want := []string{file + ".before", file + ".change", "crewlet.yaml"}; !slices.Equal(is.Beside, want) {
			t.Errorf("beside the file lie %q, want %q", is.Beside, want)
		}
		made, err := s.File.Change("node-a")
		if err != nil {
			t.Fatal(err)
		}
		if made.State != settingsfile.ChangeUntried || made.By != ada.Name || made.ByKind != ada.Kind ||
			made.OperatorID != ada.OperatorID || !slices.Equal(made.Settings, []string{"node.labels", "node.max_concurrent"}) {
			t.Errorf("the change is known as %+v", made)
		}

		// What it holds already is no change, and no reason to restart.
		again, err := e.changeSettings(t.Context(), c, "node-b")
		if after := f.trace(t, e); err != nil || again.entry != nil || len(again.Moves) > 0 || again.Moves == nil ||
			again.Warnings == nil || !reflect.DeepEqual(after, is) {
			t.Errorf("asked again it does %+v (%v), and leaves %+v, want %+v", again, err, after, is)
		}
	})
}

// A CHECK SAYS WHAT THE CHANGE WOULD COME TO, AND DOES NONE OF IT.
//
// Mutations: check nothing; do what was only to be checked; say less than the change itself does.
func TestAChangeThatIsOnlyCheckedLeavesNoTrace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		f.started(t, "node-b", nil)
		goesBy(t, e, "")
		e.askedMode = statelog.ModeMaintenance
		c := changes(`{"api": {"external_url": "https://crewlet.example.com"}, "node": {"max_concurrent": 4}}`)
		c.Check = true
		before := f.trace(t, e)
		checked, err := e.changeSettings(t.Context(), c, "node-b")
		if after := f.trace(t, e); err != nil || checked.entry != nil || !reflect.DeepEqual(after, before) {
			t.Fatalf("a check does %+v (%v), and leaves %+v, want %+v", checked, err, after, before)
		}
		c.Check = false
		made, err := e.changeSettings(t.Context(), c, "node-b")
		if err != nil || made.entry == nil {
			t.Fatalf("the change does %+v (%v)", made, err)
		}
		if len(checked.Moves) != 2 || len(checked.Warnings) == 0 || !reflect.DeepEqual(checked.Moves, made.Moves) ||
			!reflect.DeepEqual(checked.Warnings, made.Warnings) {
			t.Errorf("a check says %+v, and the change %+v", checked, made)
		}
	})
}

// FORCE GETS PAST WHAT THE FLEET NEEDS THE NODE FOR, and past what couldn't be told. NOTHING GETS PAST A FILE THE NODE
// WOULDN'T START WITH, or a broker that wouldn't: it would come back with the one it had, and somebody would have waited
// for nothing.
//
// Mutations: have force get past any of them, or none; take what couldn't be told for a yes without it.
func TestNothingForcesAFileThatTheNodeWouldNotStartWith(t *testing.T) {
	t.Parallel()
	const less = `{"stream": {"store_max_bytes": 8589934592}}`
	takesRequests := func(_ *testing.T, _ *toldFleet, e *Engine) {
		e.profile.Roles = placement.Roles(placement.RoleSeats, placement.RoleIngress)
	}
	for name, tc := range map[string]struct {
		first func(*testing.T, *toldFleet, *Engine)
		patch string
		why   string
		// past is whether force gets past it.
		past bool
	}{
		"another node is away": {func(t *testing.T, f *toldFleet, _ *Engine) {
			f.started(t, "node-b", nil).DrainAtOnce(t.Context(), ada)
		}, `{"node": {"max_concurrent": 4}}`, "others_away node-b", true},
		"no other node runs agents":                                 {nil, `{"node": {"roles": ["data"]}}`, "needed seats", true},
		"no other node takes requests, and it would listen nowhere": {takesRequests, `{"api": {"port": 0}}`, "needed ingress", true},
		"the fleet can't be read": {func(_ *testing.T, f *toldFleet, _ *Engine) {
			f.unreadWhile(func() bool {
				time.Sleep(time.Minute) //fixedwait:simulated a store that is slow to say that it can't be read, on the bubble's clock
				return true
			})
		}, `{"node": {"max_concurrent": 4}}`, "undecided", true},
		"the roles of the others can't be read": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			e.backends.Coord = unlistedLeases{e.backends.Coord}
		}, `{"node": {"roles": ["data"]}}`, "undecided", true},
		"the next start can't be checked": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			e.settingsFile.CheckStart = func(context.Context, string) error { return errStoreDown }
		}, `{"node": {"max_concurrent": 4}}`, "undecided", true},
		"the next start would fail": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			e.settingsFile.CheckStart = wouldFail("no such key")
		}, `{"node": {"max_concurrent": 4}}`, "would_not_start no such key", false},
		"the broker has reserved more": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			reserved(e, budgetOf{Committed: 8*gib + 1, Limit: 16 * gib, Source: jetstream.BudgetServerStore})
		}, less, "settings_invalid stream.store_max_bytes", false},
		"what the broker has reserved can't be read": {func(_ *testing.T, _ *toldFleet, e *Engine) { reserved(e, unreadBudget{}) },
			less, "undecided", true},
		// None of which keeps the broker from starting again.
		"the broker has reserved as much": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			reserved(e, budgetOf{Committed: 8 * gib, Limit: 16 * gib, Source: jetstream.BudgetServerStore})
		}, less, "", true},
		"an account has reserved more": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			reserved(e, budgetOf{Committed: 9 * gib, Limit: 16 * gib, Source: jetstream.BudgetAccount})
		}, less, "", true},
		"the broker works its limit out": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			reserved(e, budgetOf{Committed: 9 * gib, Limit: 16 * gib, Source: jetstream.BudgetServerStore})
		}, `{"stream": {"store_max_bytes": null}}`, "", true},
		"another setting of a broker that has reserved more": {func(_ *testing.T, _ *toldFleet, e *Engine) {
			reserved(e, budgetOf{Committed: 17 * gib, Limit: 16 * gib, Source: jetstream.BudgetServerStore})
		}, `{"node": {"max_concurrent": 4}}`, "", true},
		"another node runs agents": {func(t *testing.T, f *toldFleet, _ *Engine) { f.started(t, "node-b", nil) },
			`{"node": {"roles": ["data"]}}`, "", true},
		"a role that nobody needs":          {nil, `{"node": {"roles": ["seats", "data"]}}`, "", true},
		"it takes requests at another port": {takesRequests, `{"api": {"port": 8001}}`, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-a", nil)
				goesBy(t, e, "node: {roles: [data, ingress, seats, workers]}\n")
				s := e.settingsFile
				writeSettings(t, s.File.Path(), strings.NewReplacer("stream: {", "stream: {store_max_bytes: 17179869184, ",
					listensNowhere, atItsAddress).Replace(holdsNow(t, s)))
				file, err := settingsfile.Read(s.File.Path())
				if err != nil {
					t.Fatal(err)
				}
				s.File = file
				if tc.first != nil {
					tc.first(t, f, e)
				}
				synctest.Wait()
				c := changes(tc.patch)
				out, err := e.changeSettings(t.Context(), c, "node-a")
				if got := whyNot(err); got != tc.why || (out.entry == nil) != (tc.why != "") {
					t.Fatalf("it does %+v, refused for %q (%v), want %q", out, got, err, tc.why)
				}
				if tc.why == "" {
					return
				}
				c.Force = true
				began := time.Now()
				out, err = e.changeSettings(t.Context(), c, "node-a")
				if (err == nil) != tc.past || (out.entry != nil) != tc.past || !tc.past && whyNot(err) != tc.why {
					t.Errorf("forced, it does %+v (%v), want force to get past it: %v", out, err, tc.past)
				}
				if waited := time.Since(began); waited > 0 {
					t.Errorf("forced, it waits %s for what it gets past", waited)
				}
			})
		})
	}
}

// A CHANGE IS JUDGED AS A RESTART IS, and so is one that is only checked: refused for the same, in the same words, beside
// what this node's copies hold that others lack; and past whom a restart goes past, as the change is claimed too. One that is
// forced is held by a start that would fail though nobody can say who else runs.
//
// Mutations: claim a change past nobody; leave out what the copies hold, as the fleet is asked or as the roles are; wait
// for who the other nodes are for as long as the change may take, as they are named or as a role is given up.
func TestAChangeIsJudgedAsARestartIs(t *testing.T) {
	t.Parallel()
	lack := map[string][]string{"A": {"node-c"}}
	away := func(state coord.AwayState) *coord.NodeAway {
		says := ordered("node-b", "1", coord.AwayRestart)
		says.State = state
		return &says
	}
	alone := []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}
	for name, tc := range map[string]struct {
		queue comparedQueue
		// says is what node-b says of itself, nil for nothing.
		says *coord.NodeAway
		// unread is that no lease is read before whoever asks gives up.
		unread bool
		// why is what a restart is refused for, "" for one that goes, and lacking whose copies it names besides.
		why     string
		lacking []string
	}{
		"another's copy lacks messages": {queue: comparedQueue{lacking: lack}, why: `on "node-c" lack`, lacking: []string{"node-c"}},
		"another is to be restarted first": {queue: comparedQueue{unlisted: []string{"node-b"}},
			why: "no longer writes its list of streams and has to be restarted first"},
		"the copies can't be compared":               {queue: comparedQueue{fail: errStoreDown}, why: errStoreDown.Error()},
		"its own stopped copy is the last whole one": {queue: comparedQueue{stopped: unwrittenOnA, last: lastKnown}, why: "and it is the last whole one"},
		"its own stopped copy may be that":           {queue: comparedQueue{stopped: unwrittenOnA, last: lastUntold}, why: "and it may be the last whole one"},
		"another goes, and a copy lacks messages": {queue: comparedQueue{lacking: lack}, says: away(coord.AwayDraining),
			why: "node-b is restarting", lacking: []string{"node-c"}},
		"another crashed a moment ago": {queue: comparedQueue{uncompared: map[string][]string{"A": {"node-b"}},
			settling: []shortcopy.Settling{{Member: "node-b", Starts: 1}}}, says: away(coord.AwayStarting), why: "yet of [node-b]"},
		"another only waits":                         {says: away(coord.AwayWaiting), why: "node-b is restarting"},
		"another waits, and this one's list stopped": {queue: comparedQueue{stopped: alone}, says: away(coord.AwayWaiting)},
		"no lease is read":                           {unread: true, why: errStoreDown.Error()},
		"no lease is read, and its list stopped":     {queue: comparedQueue{stopped: alone}, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// of is what a fleet as it is says to ask, and whose copies it names.
				of := func(ask func(context.Context, *Engine) error) (said string, lacking []string) {
					f := newToldFleet()
					group := groupOf("node-a", "node-b", "node-c")
					group.Peers[0].Self = true
					e, other := f.started(t, "node-a", &fakeMember{group: group}), f.started(t, "node-b", nil)
					f.started(t, "node-c", nil)
					e.settingsFile = reachable(t, "") // Whose change of who gets in asks who else takes requests.
					queue := tc.queue
					queue.EventQueue, queue.heard = e.backends.Queue, heardFrom(group)
					e.backends.Queue = &queue
					if tc.says != nil {
						other.away.put(*tc.says)
						synctest.Wait()
					}
					if tc.unread {
						e.backends.Coord = slowLeases{e.backends.Coord}
					}
					ctx, done := context.WithTimeout(t.Context(), nodeJudgeWait)
					defer done()
					err := ask(ctx, e)
					more, is := errors.AsType[*HoldsMore](err)
					if !is {
						return fmt.Sprint(err), nil
					}
					return fmt.Sprintf("%v (its copies may be the only ones, which can't be told yet of %v)", err, more.FirstStart), more.Lacking
				}
				restarts, lacking := of(func(ctx context.Context, e *Engine) error {
					_, err := e.orderSelf(ctx, restart, "node-a")
					return err
				})
				if goes := strings.HasPrefix(restarts, "<nil>"); goes != (tc.why == "") || !strings.Contains(restarts, tc.why) ||
					!slices.Equal(lacking, tc.lacking) {
					t.Fatalf("a restart says %s, beside the copies of %v; want %q beside those of %v", restarts, lacking, tc.why, tc.lacking)
				}
				for _, check := range []bool{true, false} {
					c := changes(`{"api": {"external_url": "https://crewlet.example.com"}}`) // Which every node has alike.
					c.Check = check
					said, beside := of(func(ctx context.Context, e *Engine) error {
						_, err := e.changeSettings(ctx, c, "node-a")
						return err
					})
					if said != restarts || !slices.Equal(beside, lacking) {
						t.Errorf("a change (a check: %t) says %s, beside the copies of %v; a restart says %s, beside those of %v",
							check, said, beside, restarts, lacking)
					}
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		group := groupOf("node-a", "node-b", "node-c")
		group.Peers[0].Self = true
		e := f.started(t, "node-a", &fakeMember{group: group})
		goesBy(t, e, "node: {roles: [data, seats, workers]}\n")
		e.backends.Queue = &comparedQueue{EventQueue: e.backends.Queue, lacking: lack, heard: heardFrom(group)}
		_, err := e.changeSettings(t.Context(), changes(`{"node": {"roles": ["data"]}}`), "node-a")
		more, is := errors.AsType[*HoldsMore](err)
		if whyNot(err) != "needed seats" || !is || !slices.Equal(more.Lacking, []string{"node-c"}) {
			t.Errorf("a role that no other node has is refused with %v (%+v), want it beside the copy on node-c", err, more)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		e.settingsFile = reachable(t, "")
		e.backends.Coord = slowLeases{e.backends.Coord}
		checkedBy(t, e, func(ctx context.Context, file string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return wouldFail("no such key")(ctx, file)
		})
		c := changes(`{"api": {"port": 8001}}`)
		c.Force = true
		ctx, done := context.WithTimeout(t.Context(), nodeJudgeWait)
		defer done()
		_, err := e.changeSettings(ctx, c, "node-a")
		if _, fails := errors.AsType[*WouldNotStart](err); !fails {
			t.Errorf("a forced change that the node wouldn't start with is refused with %v, want for that", err)
		}
	})
}

// ONE THAT WAITS TO RESTART FOR COPIES OF ITS OWN THAT MAY BE THE LAST WHOLE ONES TAKES NO CHANGE ALONG: it stays, and
// changed settings that nobody tries are worse than none. Forced, it takes the change and goes, and warns of the copies.
//
// Mutation: take the change of a node that waits to restart without a look at its copies, or go by force without a word.
func TestANodeThatStaysForItsLastCopiesChangesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e, _ := f.working(t, "node-a")
		s := goesBy(t, e, "node: {max_concurrent: 2}\n")
		queue := besideOthers(t, f, e, nil)
		queue.stopped = nil
		mustTake(t, e, restart)
		queue.stopped, queue.last = unwrittenOnA, lastKnown
		before, c := holdsNow(t, s), changes(`{"node": {"max_concurrent": 3}}`)
		for _, check := range []bool{true, false} {
			c.Check = check
			out, err := e.changeSettings(t.Context(), c, "node-a")
			if last, is := errors.AsType[*LastCopies](err); !is || !last.Known() || out.entry != nil || holdsNow(t, s) != before {
				t.Errorf("while it waits for its copies a change (a check: %t) does %+v (%v), and its file holds %q", check, out, err, holdsNow(t, s))
			}
		}
		c.Force = true
		out, err := e.changeSettings(t.Context(), c, "node-a")
		if err != nil || out.entry == nil || out.entry.LastCopies != (coord.LastCopies{Streams: 1, Known: true}) || holdsNow(t, s) == before {
			t.Errorf("forced, the change does %+v (%v), want it made, and what it can cost said", out, err)
		}
	})
}

// A NODE ON ITS WAY DOWN FOR A CHANGE TAKES ANOTHER AND GOES ON, in the mode it was told last and with nobody asked a second
// time to do without it; what is known of the change is then both. One that restarts for a reason of its own takes the
// change along. One that is to stay down takes none, which would have it come back.
//
// Mutations: refuse the second; forget the first; ask the fleet again; have it go in another mode; start the way down anew;
// change the settings of a node that is told to stop.
func TestANodeThatRestartsTakesAChangeAlong(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e, turn := f.working(t, "node-a")
		s := goesBy(t, e, "node: {max_concurrent: 2, labels: {zone: eu}}\n")
		e.askedMode = statelog.ModeMaintenance
		take := func(patch string, more func(*SettingsChange)) coord.NodeAway {
			t.Helper()
			c := changes(patch)
			if more != nil {
				more(&c)
			}
			out, err := e.changeSettings(t.Context(), c, "node-a")
			if err != nil || out.entry == nil {
				t.Fatalf("%s does %+v (%v)", patch, out, err)
			}
			synctest.Wait()
			return *out.entry
		}
		known := func() []string {
			t.Helper()
			made, err := s.File.Change("node-a")
			if err != nil || made == nil {
				t.Fatal(made, err)
			}
			return made.Settings
		}
		mustTake(t, e, NodeOrder{Op: NodeRestart, Mode: statelog.ModeMaintenance, By: ada})
		told, _ := f.says(t, "node-a")
		time.Sleep(time.Second)
		f.started(t, "node-b", nil).DrainAtOnce(t.Context(), ada) // Which would have to be waited for.
		first := take(`{"node": {"max_concurrent": 4}}`, nil)
		second := take(`{"node": {"labels": {"zone": "us"}}}`, func(c *SettingsChange) { c.By = iam.Actor{Name: "bob", Kind: iam.ActorHuman} })
		for _, entry := range []coord.NodeAway{first, second} {
			if !entry.Since.Equal(told.Since) || entry.Mode != string(statelog.ModeMaintenance) || entry.Reason != coord.AwayRestart {
				t.Errorf("told %+v, it goes on as %+v", told, entry)
			}
		}
		if mode, err := e.starts.AskedMode(); err != nil || mode != statelog.ModeMaintenance {
			t.Errorf("its next start runs in %q (%v), want in what it was told last", mode, err)
		}
		if got := known(); !slices.Equal(got, []string{"node.labels", "node.max_concurrent"}) {
			t.Errorf("the change is known for %q, want both", got)
		}
		select {
		case <-turn.Done():
			t.Fatal("a change that said nothing of it cuts the turn that runs")
		default:
		}
		// Back to what it was: the whole of it comes to less than this one moves.
		take(`{"node": {"max_concurrent": 2}}`, func(c *SettingsChange) { c.Now = true })
		if got := known(); !slices.Equal(got, []string{"node.labels"}) {
			t.Errorf("the change is known for %q, want what isn't as the node had it", got)
		}
		if synctest.Wait(); !e.orders.hurry.is() {
			t.Error("a change that isn't to wait has the node wait")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		f.started(t, "node-b", nil)
		goesBy(t, e, "")
		mustTake(t, e, stop)
		before := f.trace(t, e)
		_, err := e.changeSettings(t.Context(), changes(`{"node": {"max_concurrent": 4}}`), "node-a")
		if after := f.trace(t, e); !errors.Is(err, ErrNodeStopping) || !reflect.DeepEqual(after, before) {
			t.Errorf("a node that is to stay down answers a change with %v, and leaves %+v, want %+v", err, after, before)
		}
		drained := f.started(t, "node-c", nil)
		goesBy(t, drained, "")
		c := changes(`{"node": {"max_concurrent": 4}}`)
		c.Force = true // node-a goes.
		mustTake(t, drained, NodeOrder{Op: NodeDrain, Force: true, By: ada})
		if out, err := drained.changeSettings(t.Context(), c, "node-a"); err != nil || out.entry.Reason != coord.AwayRestart {
			t.Errorf("a drained node does %+v (%v), want it to restart", out, err)
		}
	})
}

// A FILE THAT CAN'T BE CHANGED AFTER ALL IS NO ORDER: the node goes on as it did before, whatever that was, and its next
// start runs as it was to.
//
// Mutations: leave the node on the record, or its next start the mode; take a drain or a restart it had been told back with
// it; tell whoever runs the engine first.
func TestAChangeThatCannotBeMadeAfterAllIsNoOrder(t *testing.T) {
	t.Parallel()
	for name, first := range map[string][]NodeOrder{
		"at work":               nil,
		"drained":               {drain},
		"restarting in a mode":  {{Op: NodeRestart, Mode: statelog.ModeMaintenance, By: ada}},
		"restarting without it": {restart},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e, _ := f.working(t, "node-a")
				s := goesBy(t, e, "")
				for _, order := range first {
					mustTake(t, e, order)
				}
				edited := holdsNow(t, s) + "# Edited as the next start was checked.\n"
				e.askedMode, s.CheckStart = statelog.ModeMaintenance, func(context.Context, string) error {
					writeSettings(t, s.File.Path(), edited)
					return nil
				}
				before := f.trace(t, e)
				_, err := e.changeSettings(t.Context(), changes(`{"node": {"max_concurrent": 4}}`), "node-a")
				after := f.trace(t, e)
				before.Holds = edited
				if whyNot(err) != "settings_moved" || !reflect.DeepEqual(after, before) {
					t.Errorf("refused for %q (%v), it leaves %+v, want %+v", whyNot(err), err, after, before)
				}
				if goes := e.orders.down.is(); goes != (len(first) > 0 && first[0].Op == NodeRestart) {
					t.Errorf("the node is to go down: %v", goes)
				}
			})
		})
	}
}

// ANY NODE HAS ANY OTHER CHANGE ITS SETTINGS, and hears of it what that one says itself.
//
// Mutations: change the settings of the node that was asked; leave out who asks, or that they may change what only a person
// does; answer with a restart alone.
func TestSettingsAreChangedThroughAnyOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		a, b := f.started(t, "node-a", nil), f.started(t, "node-b", nil)
		s := goesBy(t, a, "node: {max_concurrent: 2}\n")
		own := holdsNow(t, goesBy(t, b, "node: {max_concurrent: 2}\n"))
		c := changes(`{"api": {"host": "0.0.0.0"}, "node": {"max_concurrent": 4}}`)
		ask := func(node string, more func(*SettingsChange)) (SettingsChanged, error) {
			asked := c
			if more != nil {
				more(&asked)
			}
			return b.FleetNodes().Change(t.Context(), node, asked)
		}
		if _, err := ask("node-a", func(c *SettingsChange) { c.Trusted = false }); whyNot(err) != "settings_person api.host" {
			t.Errorf("for somebody who may not change all of it, it answers %v", err)
		}
		if _, err := ask("node-a", func(c *SettingsChange) { c.Base = "another" }); !errors.Is(err, ErrSettingsMoved) {
			t.Errorf("from what the node doesn't say any more, it answers %v", err)
		}
		checked, err := ask("node-a", func(c *SettingsChange) { c.Check = true })
		if _, on := f.says(t, "node-a"); err != nil || len(checked.Moves) != 2 || checked.Away != nil || on {
			t.Fatalf("a check answers %+v (%v), and the node restarts: %v", checked, err, on)
		}
		made, err := ask("node-a", func(c *SettingsChange) { c.Now = true })
		if err != nil {
			t.Fatal(err)
		}
		says, _ := f.says(t, "node-a")
		if made.Node != "node-a" || made.Away == nil || made.Away.Node != "node-a" || made.Away.By != ada.Name ||
			says.OperatorID != ada.OperatorID || !a.orders.hurry.is() || b.orders.down.is() ||
			!reflect.DeepEqual(asJSON(t, made.Moves), asJSON(t, checked.Moves)) ||
			!reflect.DeepEqual(asJSON(t, made.Warnings), asJSON(t, checked.Warnings)) {
			t.Errorf("it answers %+v, checked as %+v, and node-a says %+v", made, checked, says)
		}
		if !strings.Contains(holdsNow(t, s), "0.0.0.0") || holdsNow(t, b.settingsFile) != own {
			t.Errorf("node-a's file holds:\n%s\nand node-b's:\n%s", holdsNow(t, s), holdsNow(t, b.settingsFile))
		}
		if same, err := ask("node-b", func(c *SettingsChange) { c.Patch = json.RawMessage(`{}`) }); err != nil ||
			same.Node != "node-b" || same.Moves == nil || len(same.Moves) > 0 || same.Away != nil {
			t.Errorf("a change to nothing else answers %+v (%v)", same, err)
		}
	})
}

// A CHANGE CROSSES AS IT WAS ASKED, every part of it.
//
// Mutation: leave one out on either side.
func TestAChangeCrossesAsItWasAsked(t *testing.T) {
	t.Parallel()
	want := SettingsChange{Patch: json.RawMessage(`{"node":{"max_concurrent":18446744073709551615}}`), Base: "tag", Check: true,
		Trusted: true, Now: true, Force: true, By: ada}
	for i := range reflect.TypeFor[SettingsChange]().NumField() {
		if reflect.ValueOf(want).Field(i).IsZero() {
			t.Fatalf("the case says nothing of %s", reflect.TypeFor[SettingsChange]().Field(i).Name)
		}
	}
	raw, err := json.Marshal(changeRequest(want))
	if err != nil {
		t.Fatal(err)
	}
	var sent nodeRequest
	if err = json.Unmarshal(raw, &sent); err != nil {
		t.Fatal(err)
	}
	if got := sent.change(); !reflect.DeepEqual(got, want) || sent.Op != nodeChangesSettings || sent.Op.Valid() {
		t.Errorf("%+v crosses as %+v, under %q, want no order of any node's", want, got, sent.Op)
	}
}

// WHAT A CHANGE BRINGS IS TOLD FROM WHAT WAS SO BEFORE IT, and each setting that the whole fleet is to have alike is said to
// be, with who else has to be changed: of nobody, where there is no other. One that says who gets in is to be tried here
// before it is on every node.
//
// Mutations: call each warning the change's own, or none; say it of a setting that is this node's alone, or to a node that
// has no other; leave out one that is stopped; have one of who gets in be changed everywhere at once, or every one tried.
func TestWhatAChangeBringsIsToldFromWhatWasSo(t *testing.T) {
	t.Parallel()
	const alike = "whichever node a request reaches goes by its own, so the whole fleet should have this alike. "
	for name, tc := range map[string]struct {
		others []string
		// stopped is that node-a is one more, which somebody stopped.
		stopped, lost bool
		who           string
	}{
		"there is no other":    {},
		"another is at work":   {others: []string{"node-b"}, who: `"node-b"`},
		"another is stopped":   {stopped: true, who: `"node-a"`},
		"two more":             {others: []string{"node-b"}, stopped: true, who: `"node-b" and "node-a"`},
		"who there is is lost": {others: []string{"node-b"}, lost: true, who: "every other node"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newToldFleet()
				e := f.started(t, "node-c", nil)
				for _, node := range tc.others {
					f.started(t, node, nil)
				}
				if tc.stopped {
					into(f).stopped(t, "stand-in").Start(t.Context())
					synctest.Wait()
				}
				if tc.lost {
					e.backends.Coord = unlistedLeases{e.backends.Coord}
				}
				goesBy(t, e, "backup: {enabled: false}\n") // Which nobody is named to make up for.
				judged, err := e.settingsFile.judge(e.settingsReader(), changes(`{"node": {"max_concurrent": 4},
					"api": {"external_url": "https://crewlet.example.com"}, "artifacts": {"limits": {"artifacts": 500}},
					"stream": {"store_max_bytes": 8589934592}}`))
				if err != nil {
					t.Fatal(err)
				}
				was := BootstrapWarnings(judged.was)
				var brings, held []string
				said := map[string]string{}
				for _, w := range judged.warnings("node-c", readOnce(t.Context(), e.whereAll)) {
					switch {
					case strings.HasPrefix(w.Message, alike):
						if !w.Introduced {
							t.Errorf("it says %+v, as if that had been so", w)
						}
						said[w.Path] = strings.TrimPrefix(w.Message, alike)
					case w.Introduced:
						brings = append(brings, w.Path)
					case !slices.ContainsFunc(was, func(so config.Warning) bool { return so.Message == w.Message }):
						t.Errorf("it says %+v, as if that had been so", w)
					default:
						held = append(held, w.Path)
					}
				}
				if want := []string{"retention.backup_owner"}; !slices.Equal(held, want) {
					t.Errorf("a warning about %q was so before, want about %q", held, want)
				}
				if want := []string{"stream.store_max_bytes"}; !slices.Equal(brings, want) {
					t.Errorf("the change brings a warning about %q, want about %q", brings, want)
				}
				want := map[string]string{}
				if others := tc.who + " as well, one after another"; tc.who != "" {
					want["artifacts.limits.artifacts"] = "Change it on " + others
					want["api.external_url"] = "Sign in at this one with it first, then change it on " + others
				}
				if !maps.Equal(said, want) {
					t.Errorf("of the others it says %q, want %q", said, want)
				}
			})
		})
	}
}

// THE TAG IS OF ALL THAT THE NODE SAYS, so that a change is refused which was made from anything else; and it is the same
// for as long as that is.
//
// Mutations: make it of what the file gives alone; of the moment; refuse a change that names it, or take one that names
// another.
func TestTheTagIsOfAllThatTheNodeSays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		e := f.started(t, "node-a", nil)
		s := goesBy(t, e, "node: {max_concurrent: 2}\n")
		tag := func() string {
			t.Helper()
			says, err := e.ownSettings(t.Context())
			if err != nil || says.Tag == "" {
				t.Fatalf("it says %+v (%v)", says, err)
			}
			return says.Tag
		}
		first := tag()
		time.Sleep(time.Hour)
		if again := tag(); again != first {
			t.Errorf("an hour later the same has the tag %s, and had %s", again, first)
		}
		from := func(base string) error {
			c := changes(`{"node": {"max_concurrent": 4}}`)
			c.Base, c.Check = base, true
			_, err := e.changeSettings(t.Context(), c, "node-a")
			return err
		}
		if err := from(first); err != nil {
			t.Errorf("a change from what it says is refused: %v", err)
		}
		seen := map[string]string{first: "at first"}
		is := func(when string) {
			t.Helper()
			now := tag()
			if before, same := seen[now]; same {
				t.Errorf("%s it has the tag it had %s", when, before)
			}
			if err := from(first); !errors.Is(err, ErrSettingsMoved) {
				t.Errorf("%s a change from what it said at first comes to %v", when, err)
			}
			seen[now] = when
		}
		s.Flags["logging.level"] = "-log-level" // No word of the file is another, and what gives a setting is.
		s.Over = func(b *config.Bootstrap) error { b.Logging.Level = "warn"; return nil }
		is("once a flag gives another value")
		writeSettings(t, s.File.Path(), holdsNow(t, s)+"# Edited.\n")
		is("once the file was edited, which gives the same")
	})
}
