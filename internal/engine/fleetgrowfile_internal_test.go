package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
)

const growID = "3f9a2c1e-0000-4000-8000-000000000000"

// aFleetGrowth is one of node-a's company onto node-b and node-c.
func aFleetGrowth(step coord.FleetGrowthStep) coord.FleetGrowth {
	return coord.FleetGrowth{ID: growID, Keeper: "node-a", Port: 6222, Step: step, By: "ada", ByKind: "human", Servers: []coord.FleetGrowthServer{
		{Node: "node-a", Address: "10.0.0.1"}, {Node: "node-b", Address: "b.internal"}, {Node: "node-c", Address: "fd00::3"}}}
}

// keeperFile is the settings file of a server that keeps a company's data in dir, and joinedFile that of one that joined it to run agents.
func keeperFile(t *testing.T, dir, more string) *SettingsFile {
	t.Helper()
	return ownFile(t, dir, "node: {id: node-a}\nstore: {path: "+strconv.Quote(filepath.Join(dir, "node.db"))+"}\n"+more)
}

func joinedFile(t *testing.T, dir, node string) *SettingsFile {
	t.Helper()
	s := ownFile(t, dir, "node: {id: "+node+", roles: [seats]}\nstore: {path: "+strconv.Quote(filepath.Join(dir, "node.db"))+", scratch: true}\n")
	at := filepath.Join(dir, "crewlet.yaml")
	text, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	// IT HAS NO BROKER STORE, for its broker is a leaf of the other's.
	old := "stream: {store_dir: " + strconv.Quote(filepath.Join(dir, "stream")) + "}"
	writeSettings(t, at, strings.Replace(string(text), old, "stream: {leaf: {urls: [\"https://crewlet.example.com\"]}}", 1))
	if s.File, err = s.File.Now(); err != nil {
		t.Fatal(err)
	}
	return s
}

// bootOf is what a server goes by with s.
func bootOf(t *testing.T, s *SettingsFile) *config.Bootstrap {
	t.Helper()
	b, err := config.LoadBootstrap(s.File.Path(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// grownBy is what plan makes of the file of node, and the places that it names.
func grownBy(t *testing.T, s *SettingsFile, node string, plan growPlan) (*config.Bootstrap, growPlaces) {
	t.Helper()
	var places growPlaces
	_, text, is, err := s.become(settingsReader{node: node}, func(b *config.Bootstrap) (patch map[string]any, err error) {
		patch, places, err = plan.patch(node, b)
		return patch, err
	})
	if err != nil {
		t.Fatalf("the settings of %s: %v", node, err)
	}
	if _, err = config.ParseNodeFile(text); err != nil {
		t.Fatalf("what %s is to start with can't be read: %v\n%s", node, err, text)
	}
	return is, places
}

// EACH OF THE THREE BECOMES A MEMBER OF ONE CLUSTER, WITH NEW PLACES FOR THE DATA AND NOTHING ELSE CHANGED: it names the two others where
// they are reached, keeps three copies, and the two that only ran agents have the data and the fleet's duties too, and trim the logs as the one
// did. Each new place is beside an old one and is none of them.
//
// Mutations: name a server among its own peers, or one without the port; leave out the copies, or the keeper's retention; have the two be
// leaves, or scratch, still; take the keeper's roles; take a duty along that the keeper alone can do; write into an old place.
func TestWhatTheSettingsOfTheThreeBecome(t *testing.T) {
	t.Parallel()
	dir, other := t.TempDir(), t.TempDir()
	keeper := keeperFile(t, dir, "")
	plan := growPlanOf(aFleetGrowth(coord.FleetGrowthPrepares), &config.Bootstrap{}, map[string]any{"stream": map[string]any{
		"tracker_retention": map[string]any{"backup_max_age": "48h"}}})

	is, places := grownBy(t, keeper, "node-a", plan)
	want := config.StreamCluster{Name: growCluster, Port: 6222, Advertise: "10.0.0.1:6222", Peers: []string{"nats://b.internal:6222", "nats://[fd00::3]:6222"}}
	if !reflect.DeepEqual(is.Stream.Cluster, want) || is.Stream.Replicas != 3 {
		t.Errorf("the keeper is %+v with %d copies, want %+v with 3", is.Stream.Cluster, is.Stream.Replicas, want)
	}
	if len(is.Node.Roles) != 0 {
		t.Errorf("the keeper has the roles %q now, want all of them as before", is.Node.Roles)
	}
	at := func(dir, name string) string { return filepath.Join(dir, name) }
	wantPlaces := growPlaces{New: []string{at(dir, "node-3f9a2c1e.db"), at(dir, "crewlet-replicated-3f9a2c1e.db"), at(dir, "stream-3f9a2c1e")},
		Old: []string{at(dir, "node.db"), at(dir, "crewlet-replicated.db"), at(dir, "stream")}}
	if !reflect.DeepEqual(places, wantPlaces) || is.Store.Path != places.New[0] || is.Store.ReplicatedPath != places.New[1] || is.Stream.StoreDir != places.New[2] {
		t.Errorf("the keeper's places are %+v, and it goes by %q, %q and %q; want %+v", places, is.Store.Path, is.Store.ReplicatedPath,
			is.Stream.StoreDir, wantPlaces)
	}

	joined := joinedFile(t, other, "node-b")
	is, places = grownBy(t, joined, "node-b", plan)
	want = config.StreamCluster{Name: growCluster, Port: 6222, Advertise: "b.internal:6222", Peers: []string{"nats://10.0.0.1:6222", "nats://[fd00::3]:6222"}}
	if !reflect.DeepEqual(is.Stream.Cluster, want) || is.Stream.Replicas != 3 || len(is.Stream.Leaf.URLs) != 0 || is.Store.Scratch {
		t.Errorf("node-b is %+v with %d copies, linked to %q and scratch %v; want %+v with 3, a member that keeps what it has", is.Stream.Cluster,
			is.Stream.Replicas, is.Stream.Leaf.URLs, is.Store.Scratch, want)
	}
	if roles := is.Node.Roles; !slices.Equal(roles, []string{"data", "seats", "workers"}) {
		t.Errorf("node-b has the roles %q, want the data and the duties beside its agents", roles)
	}
	if is.Stream.TrackerRetention.BackupMaxAgeRaw != "48h" {
		t.Error("node-b trims the logs by its own rule and not by the keeper's")
	}
	wantPlaces = growPlaces{New: []string{at(other, "node-3f9a2c1e.db"), at(other, "crewlet-replicated-3f9a2c1e.db"), at(other, "streams-3f9a2c1e")},
		Old: []string{at(other, "node.db"), at(other, "crewlet-replicated.db")}}
	if !reflect.DeepEqual(places, wantPlaces) {
		t.Errorf("the places of node-b are %+v, want %+v", places, wantPlaces)
	}

	mailing := growPlanOf(aFleetGrowth(coord.FleetGrowthPrepares), &config.Bootstrap{PlatformMail: config.PlatformMail{URL: "https://mail.example.com"}}, nil)
	if is, _ = grownBy(t, joined, "node-b", mailing); slices.Contains(is.Node.Roles, "workers") {
		t.Errorf("node-b has the roles %q where only the keeper can send mail, which is a duty's", is.Node.Roles)
	}
}

// A SECOND GROWTH TAKES ITS OWN NAMES IN PLACE OF THE FIRST'S, so that no name grows each time.
//
// Mutation: put one id behind the other.
func TestPlacesAreNamedByTheLastFleetGrowthAlone(t *testing.T) {
	t.Parallel()
	plan := growPlan{ID: growID}
	for from, want := range map[string]string{
		"/data/node.db":             "/data/node-3f9a2c1e.db",
		"/data/node-0123abcd.db":    "/data/node-3f9a2c1e.db",
		"/data/streams-0123abcd/":   "/data/streams-3f9a2c1e",
		"/data/node-production.db":  "/data/node-production-3f9a2c1e.db",
		"node.db":                   "node-3f9a2c1e.db",
		"/data.old/streams":         "/data.old/streams-3f9a2c1e",
		"/data/a.b-0123abcd/stream": "/data/a.b-0123abcd/stream-3f9a2c1e",
	} {
		if got := plan.beside(from); got != want {
			t.Errorf("beside %s is %s, want %s", from, got, want)
		}
	}
}

// A SERVER THAT HAS NO PLACE FOR THE DATA SAYS SO BEFORE ANYTHING GOES DOWN.
//
// Mutations: take a store in memory for a place; leave out a folder that can't be written to.
func TestAServerWithoutAPlaceTakesNoPart(t *testing.T) {
	t.Parallel()
	plan := growPlanOf(aFleetGrowth(coord.FleetGrowthPrepares), &config.Bootstrap{}, nil)
	for name, b := range map[string]*config.Bootstrap{
		"its store in memory":  {Store: config.Store{Path: ":memory:"}, Stream: config.Stream{StoreDir: "/data/stream"}},
		"its broker in memory": {Store: config.Store{Path: "/data/node.db"}},
	} {
		if patch, _, err := plan.patch("node-a", b); err == nil {
			t.Errorf("%s: it becomes %v, want why it can't", name, patch)
		}
	}
	if patch, _, err := plan.patch("node-z", &config.Bootstrap{Store: config.Store{Path: "/data/node.db"}}); err == nil {
		t.Errorf("a server of no growth becomes %v", patch)
	}
	if os.Geteuid() == 0 {
		return // Who writes anywhere.
	}
	shut := filepath.Join(t.TempDir(), "shut")
	if err := os.Mkdir(shut, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := (growPlaces{New: []string{filepath.Join(shut, "node-3f9a2c1e.db")}}).canBeMade(); err == nil || !strings.Contains(err.Error(), shut) {
		t.Errorf("a folder that can't be written to: %v, want it named", err)
	}
}

// WHAT A SERVER IS IN THE MIDDLE OF IS FOUND BY ITS NEXT PROCESS AS IT WAS LEFT, the numbers of its settings too, and nothing is once it is
// forgotten.
//
// Mutations: read a number as another kind; keep the note under another node's name.
func TestTheNextProcessFindsWhatTheServerIsInTheMiddleOf(t *testing.T) {
	t.Parallel()
	s := keeperFile(t, t.TempDir(), "")
	if note, err := growNoteOf(s, "node-a"); note != nil || err != nil {
		t.Fatalf("a server in the middle of nothing: %+v (%v)", note, err)
	}
	want := &growNote{ID: growID, Keeper: "node-a", Step: growWaits, Patch: map[string]any{"stream": map[string]any{"replicas": json.Number("3")}},
		growPlaces: growPlaces{New: []string{"/data/node-3f9a2c1e.db"}, Old: []string{"/data/node.db"}}, Backup: "/data/last-backup-3f9a2c1e"}
	if err := want.keep(s, "node-a"); err != nil {
		t.Fatal(err)
	}
	if got, err := growNoteOf(s, "node-a"); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the next process finds %+v (%v), want %+v", got, err, want)
	}
	if got, err := growNoteOf(s, "node-b"); err != nil || got != nil {
		t.Errorf("another node finds %+v (%v)", got, err)
	}
	if err := s.File.SetMoving("node-a", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := growNoteOf(s, "node-a"); err != nil || got != nil {
		t.Errorf("once it is forgotten it finds %+v (%v)", got, err)
	}
}

// OLD PLACES GO WHOLE, a database with everything beside it, and nothing else of their folder does. One that is gone already is no failure.
//
// Mutations: leave a journal or a mark; remove the folder; fail where a place isn't there.
func TestPlacesGoWithAllThatIsBesideThem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base, streams := filepath.Join(dir, "node.db"), filepath.Join(dir, "stream")
	of := &config.Bootstrap{Store: config.Store{Path: base}}
	for _, at := range []string{base, base + "-wal", base + ".lock", base + ".start", RestoreMarker(of), RestoredNote(of), filepath.Join(streams, "jetstream", "a"), filepath.Join(dir, "node.db.engine-id"),
		filepath.Join(dir, "workspaces", "b")} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, []byte("x"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := clearPlaces([]string{base, streams, filepath.Join(dir, "never")}); err != nil {
			t.Fatal(err)
		}
	}
	left, err := filepath.Glob(filepath.Join(dir, "*"))
	if want := []string{filepath.Join(dir, "node.db.engine-id"), filepath.Join(dir, "workspaces")}; err != nil || !slices.Equal(left, want) {
		t.Errorf("what is left is %q (%v), want %q", left, err, want)
	}
}
