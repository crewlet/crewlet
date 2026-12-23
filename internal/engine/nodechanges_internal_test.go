package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/version"
)

// saidQueue keeps the summary of each event published to it, or refuses it with err.
type saidQueue struct {
	queue.EventQueue
	mu   sync.Mutex
	said []string
	err  error
}

func (q *saidQueue) Publish(_ context.Context, _ string, ev *events.Event) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	q.said = append(q.said, ev.Summary())
	return nil
}

// taken is what was said since the last time it was asked.
func (q *saidQueue) taken() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	said := q.said
	q.said = nil
	return said
}

// changingNode is a node called node-a on a database of its own, and the queue it says
// what changed on.
func changingNode(t *testing.T) (*Engine, *saidQueue) {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	q := &saidQueue{}
	return &Engine{testNode: "node-a", backends: &Backends{Store: db, Queue: q}}, q
}

// starts is what e says as it starts on a file amended from b's.
func starts(t *testing.T, e *Engine, q *saidQueue, b config.Bootstrap, amend func(*config.Bootstrap)) []string {
	t.Helper()
	b.Secrets.Keys = slices.Clone(b.Secrets.Keys)
	if amend != nil {
		amend(&b)
	}
	e.boot = &b
	e.sayWhatChanged(t.Context())
	return q.taken()
}

// lastRan has e's last start have been of another release.
func lastRan(t *testing.T, e *Engine, release string) {
	t.Helper()
	if err := e.backends.Store.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE node_last_start SET shown = ? WHERE what = 'release'`, release)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A START SAYS WHAT ITS NODE RUNS ON THAT THE LAST ONE DID NOT, each thing once: its
// release, and each setting of its file that was given, changed or taken out, with the
// default it had or fell back to. The first start has nothing to compare with, and one
// that moved nothing says nothing.
//
// Mutations: compare with nothing kept as with an empty file; keep nothing; keep what
// the first start found for good; leave out what is no longer given.
func TestAStartSaysWhatItsNodeRunsOnThatTheLastDidNot(t *testing.T) {
	t.Parallel()
	e, q := changingNode(t)
	b := testBootstrap(t)
	b.Store.Path, b.API.Port, b.Node.ID = "/srv/a/crewlet.db", 8443, "node-a"
	moved := func(b *config.Bootstrap) {
		b.Store.Path, b.API.Port, b.API.Host = config.DefaultStorePath, 0, "10.0.0.7"
		b.API.ExternalURL = "https://crewlet.example.com"
	}
	for i, start := range []struct {
		amend func(*config.Bootstrap)
		want  []string
	}{
		{nil, nil},
		{nil, nil},
		{moved, []string{"`api.external_url` was set to https://crewlet.example.com",
			"`api.host` went from " + config.DefaultAPIHost + " to 10.0.0.7", "`api.port` was removed, from 8443",
			"`store.path` went from /srv/a/crewlet.db to " + config.DefaultStorePath}},
		{moved, nil},
	} {
		if got := starts(t, e, q, b, start.amend); !slices.Equal(got, start.want) {
			t.Errorf("start %d says %q, want %q", i+1, got, start.want)
		}
	}
	lastRan(t, e, "v0.0.1")
	if got, want := starts(t, e, q, b, moved), []string{"Crewlet went from v0.0.1 to " + version.String()}; !slices.Equal(got, want) {
		t.Errorf("a start of another release says %q, want %q", got, want)
	}
}

// A DEFAULT ANOTHER BUILD MOVED IS THAT BUILD'S CHANGE, which its release says: the file
// was not touched, whether it leaves the setting out or gives what is now, or no longer,
// the default.
//
// Mutation: compare two starts' values with no word on who gave them.
func TestADefaultANewBuildMovesIsNotTheFilesChange(t *testing.T) {
	t.Parallel()
	is := func(shown string, given bool) ranOn {
		return ranOn{what: types.NodeSetting, name: "stream.replicas", shown: shown, given: given}
	}
	for name, tc := range map[string]struct {
		was, now []ranOn
		said     string
	}{
		"left to both builds":              {[]ranOn{is("1", false)}, []ranOn{is("3", false)}, ""},
		"a setting the new build adds":     {nil, []ranOn{is("3", false)}, ""},
		"one it no longer has":             {[]ranOn{is("1", false)}, nil, ""},
		"given, and now the default":       {[]ranOn{is("3", true)}, []ranOn{is("3", false)}, ""},
		"given, and no longer the default": {[]ranOn{is("1", false)}, []ranOn{is("1", true)}, ""},
		"given for the first time":         {[]ranOn{is("1", false)}, []ranOn{is("5", true)}, "`stream.replicas` went from 1 to 5"},
		"left to the build again":          {[]ranOn{is("5", true)}, []ranOn{is("3", false)}, "`stream.replicas` went from 5 to 3"},
	} {
		var said []string
		for _, change := range changedSince(tc.was, tc.now) {
			said = append(said, change.Summary())
		}
		if got := strings.Join(said, "; "); got != tc.said {
			t.Errorf("%s says %q, want %q", name, got, tc.said)
		}
	}
}

// A CREDENTIAL THAT MOVED IS SAID TO HAVE, and neither it nor anything of the keyring
// but its ids is in what the node keeps. A rotation of the keyring is that alone: every
// digest is under another key, which is no credential moving.
//
// Mutations: keep the value itself; compare digests of two keys; keep none, and a new
// token is not told; leave the key's id out.
func TestACredentialThatMovedIsSaidAndNeverKept(t *testing.T) {
	t.Parallel()
	e, q := changingNode(t)
	b := testBootstrap(t)
	next, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	token := func(value string) func(*config.Bootstrap) {
		return func(b *config.Bootstrap) { b.API.Auth.Tokens = []config.APIToken{{ID: "ops", Token: value}} }
	}
	rotated := func(value string) func(*config.Bootstrap) {
		return func(b *config.Bootstrap) {
			token(value)(b)
			b.Secrets.ActiveKeyID = "next"
			b.Secrets.Keys = append(b.Secrets.Keys, config.SecretKey{ID: "next", Material: secrets.EncodeKey(next)})
		}
	}
	for _, start := range []struct {
		name  string
		amend func(*config.Bootstrap)
		want  []string
	}{
		{"the first", token("ops-token-one-3f9a"), nil},
		{"one with another token", token("ops-token-two-71cd"), []string{"`api.auth.tokens[0].token` was changed"}},
		{"one with another key", rotated("ops-token-two-71cd"), []string{
			"`secrets.active_key_id` went from test to next", "`secrets.keys[1].id` was set to next"}},
		{"one with a third token", rotated("ops-token-three-c08e"), []string{"`api.auth.tokens[0].token` was changed"}},
	} {
		if got := starts(t, e, q, b, start.amend); !slices.Equal(got, start.want) {
			t.Errorf("%s says %q, want %q", start.name, got, start.want)
		}
		kept, err := e.lastStart(t.Context())
		if err != nil || len(kept) == 0 {
			t.Fatalf("%s keeps %v, %v", start.name, kept, err)
		}
		for _, on := range kept {
			row := fmt.Sprintf("%+v", on)
			for _, secret := range []string{"ops-token", b.Secrets.Keys[0].Material, secrets.EncodeKey(next)} {
				if strings.Contains(row, secret) {
					t.Errorf("%s keeps a credential, or a key: %s", start.name, row)
				}
			}
			if masked := on.name == "api.auth.tokens[0].token"; masked != (on.digest != "") || masked != (on.keyID != "") {
				t.Errorf("%s keeps %s, want a digest under its key's id of a credential alone", start.name, row)
			}
		}
	}
}

// WHAT COULD NOT BE SAID IS SAID AT THE NEXT START, which compares with the one before
// again: a stream that was not up costs no change.
//
// Mutation: keep what a start found before it is said, or whether it was or not.
func TestAChangeThatCouldNotBeSaidIsSaidAtTheNextStart(t *testing.T) {
	t.Parallel()
	e, q := changingNode(t)
	b := testBootstrap(t)
	starts(t, e, q, b, nil)
	moved := func(b *config.Bootstrap) { b.API.Port = 9000 }
	q.err = errors.New("the stream has no quorum")
	if got := starts(t, e, q, b, moved); len(got) != 0 {
		t.Fatalf("a refused publish says %q", got)
	}
	q.err = nil
	for i, want := range [][]string{{"`api.port` was set to 9000"}, nil} {
		if got := starts(t, e, q, b, moved); !slices.Equal(got, want) {
			t.Errorf("start %d after it says %q, want %q", i+1, got, want)
		}
	}
}

// A FILE REWRITTEN WHOLE IS A FEW LINES AND A COUNT, so it pushes nothing else that
// changed off a page; its node's release is said before them and is none of them.
//
// Mutations: say each; count the release as one of the settings.
func TestAFileRewrittenWholeIsAFewLinesAndACount(t *testing.T) {
	t.Parallel()
	e, q := changingNode(t)
	b := testBootstrap(t)
	starts(t, e, q, b, nil)
	lastRan(t, e, "v0.0.1")
	got := starts(t, e, q, b, func(b *config.Bootstrap) {
		for i := range maxSettingsSaid + 5 {
			b.API.Auth.Tokens = append(b.API.Auth.Tokens, config.APIToken{ID: fmt.Sprintf("token-%02d", i)})
		}
	})
	if len(got) != maxSettingsSaid+2 || !strings.HasPrefix(got[0], "Crewlet went from v0.0.1") ||
		got[maxSettingsSaid+1] != "5 more settings of its own file changed" {
		t.Errorf("a start says %q; want its release, %d settings and that 5 more changed", got, maxSettingsSaid)
	}
}

// A NODE IN A MAINTENANCE MODE PUBLISHES NOTHING, and keeps nothing either: the next
// normal start says what changed since the last one.
func TestAMaintenanceStartSaysNothingOfWhatChanged(t *testing.T) {
	t.Parallel()
	e, q := changingNode(t)
	b := testBootstrap(t)
	starts(t, e, q, b, nil)
	moved := func(b *config.Bootstrap) { b.API.Port = 9000 }
	e.mode = statelog.ModeMaintenance
	if got := starts(t, e, q, b, moved); len(got) != 0 {
		t.Errorf("a maintenance start says %q", got)
	}
	e.mode = statelog.ModeNormal
	if got := starts(t, e, q, b, moved); !slices.Equal(got, []string{"`api.port` was set to 9000"}) {
		t.Errorf("the next start says %q, want the port that moved", got)
	}
}

// A HARNESS'S NEW RELEASE IS SAID ON ITS FIRST RUN, and once: a box kept from before
// that still runs the old one, beside new ones on the new, is no change at every run;
// a run that began earlier and ended later is older evidence, of its own release too;
// and neither another kind of box, another harness nor a box on another node says
// anything of this one. An old release that comes back after a day out of use has
// changed again.
//
// Mutations: compare with the newest run alone; take a run by when it ended; date a
// release by the last run to end on it; leave out the node, the kind of box or the
// harness; keep each release for good.
func TestAHarnesssNewReleaseIsSaidOnItsFirstRun(t *testing.T) {
	t.Parallel()
	e, q := changingNode(t)
	from := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	const claude, container = "claude-code", "container"
	for i, run := range []struct {
		harness, runIn, release, node string
		at                            time.Duration
		want                          string
	}{
		{claude, container, "2.1.309", "node-a", 0, ""},
		{claude, container, "2.1.309", "node-a", time.Hour, ""},
		{claude, container, "2.1.310", "node-a", 2 * time.Hour, "claude-code (container) went from 2.1.309 to 2.1.310"},
		{claude, container, "2.1.309", "node-a", 3 * time.Hour, ""},
		{claude, container, "2.1.310", "", 4 * time.Hour, ""},
		{claude, container, "2.1.308", "node-a", 90 * time.Minute, ""},
		{claude, "direct", "2.1.305", "node-a", 5 * time.Hour, ""},
		{"codex", container, "0.171.0", "node-a", 5 * time.Hour, ""},
		{claude, container, "2.1.400", "node-b", 5 * time.Hour, ""},
		{claude, container, "2.1.310", "node-a", 6 * time.Hour, ""},
		{claude, container, "2.1.309", "node-a", 40 * time.Hour, "claude-code (container) went from 2.1.310 to 2.1.309"},
		{claude, container, "2.1.309", "node-a", 20 * time.Hour, ""},
		{claude, container, "2.1.308", "node-a", 30 * time.Hour, ""},
	} {
		harnessReleases{engine: e}.Ran(t.Context(), sandbox.HarnessRan{Harness: run.harness, RunIn: run.runIn,
			Release: run.release, Node: run.node, Began: from.Add(run.at)})
		if got := strings.Join(q.taken(), "; "); got != run.want {
			t.Errorf("run %d, of %s %s, says %q, want %q", i+1, run.harness, run.release, got, run.want)
		}
	}
	seen, err := e.releasesSeen(t.Context(), claude, container)
	if got := slices.Sorted(maps.Keys(seen)); err != nil || !slices.Equal(got, []string{"2.1.308", "2.1.309"}) {
		t.Errorf("it keeps %v, %v; want the two releases in use within the day", got, err)
	}
}

// TWO RUNS THAT END TOGETHER SAY A NEW RELEASE ONCE, and one that could not be said is
// said by the next run.
//
// Mutations: read and keep with no lock held over both; keep a release before it is
// said.
func TestANewReleaseIsSaidOnce(t *testing.T) {
	t.Parallel()
	e, q := changingNode(t)
	from := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	ran := func(release string, at time.Duration) {
		harnessReleases{engine: e}.Ran(t.Context(), sandbox.HarnessRan{Harness: "codex", RunIn: "direct",
			Release: release, Node: "node-a", Began: from.Add(at)})
	}
	ran("0.171.0", 0)
	q.err = errors.New("the stream has no quorum")
	ran("0.172.0", time.Hour)
	q.err = nil
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() { ran("0.172.0", 2*time.Hour+time.Duration(i)*time.Second) })
	}
	wg.Wait()
	if got, want := q.taken(), []string{"codex (direct) went from 0.171.0 to 0.172.0"}; !slices.Equal(got, want) {
		t.Errorf("eight runs together say %q, want %q", got, want)
	}
}

// THE RECORD IS THE NODE'S OWN, in its own name, whatever kind of change it is.
func TestAChangeIsSaidInItsNodesName(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	if err := e.publishNodeChange(t.Context(), types.NodeChanged{What: types.NodeRelease, Before: "v0.1.0", After: "v0.2.0"}); err != nil {
		t.Fatal(err)
	}
	var rows []store.EventRecord
	eventually(t, "the change in the event log", func() bool {
		var err error
		rows, err = e.Backends().Store.Events().List(t.Context(), store.ListQuery{FloorAt: time.Now(),
			Type: types.NodeChanged{}.EventType(), Limit: 10})
		return err == nil && len(rows) == 1
	})
	if row := rows[0]; row.Source != coverageNodeID || row.Tags["node"] != coverageNodeID ||
		row.Summary != "Crewlet went from v0.1.0 to v0.2.0" || row.Category != "lifecycle" {
		t.Errorf("its row is %+v, want it from %s", row, coverageNodeID)
	}
}
