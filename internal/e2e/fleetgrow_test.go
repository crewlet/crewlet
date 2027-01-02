package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// tended is a server with what runs its engine: its settings file says what it is, and an engine that was told to go down and come back is
// followed by the next one, which goes by what the file says then. As on a machine of its own, it has an address that the others have not.
type tended struct {
	id, host, file string
	company        *config.Company
	model          *scriptedModel
	// fails, when set, is what its last backup fails by.
	fails error
	// heard, when set, is told each line that it says while it is in the middle of a growth.
	heard func(line string)

	mu       sync.Mutex
	runs     *node
	boot     *config.Bootstrap
	backends *engine.Backends
	said     []string
	gaveUp   error
	reboot   context.CancelFunc

	stop  context.CancelFunc
	ended chan struct{}
}

// starts begins to tend s, until the test ends or [tended.stop].
func (s *tended) starts(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	s.stop, s.ended = stop, make(chan struct{})
	t.Cleanup(func() { stop(); <-s.ended })
	go func() {
		defer close(s.ended)
		for failed := 0; ctx.Err() == nil; {
			until, reboot := context.WithCancel(ctx)
			s.set(func() { s.reboot = reboot })
			err := s.once(until)
			rebooted := until.Err() != nil
			reboot()
			if err == nil || rebooted {
				failed = 0
				continue
			}
			s.says("a start failed: " + err.Error())
			if failed++; failed == clusterStartAttempts {
				s.set(func() { s.gaveUp = err })
				return
			}
		}
	}()
}

// once is one start, until the engine goes down.
func (s *tended) once(ctx context.Context) error {
	file, err := settingsfile.Read(s.file)
	if err != nil {
		return err
	}
	boot, err := s.reads(s.file)
	if err != nil {
		return err
	}
	settings := &engine.SettingsFile{File: file, Over: s.over, Keep: func() error { return nil }, CheckStart: func(_ context.Context, file string) error {
		if file == "" {
			file = s.file
		}
		_, err := s.reads(file)
		return err
	}}
	moved, err := engine.FleetGrowthPart{Node: s.id, Settings: settings, Boot: boot, At: s.says, Says: s.says, Backup: func(ctx context.Context, dir string) error {
		if s.fails != nil {
			return s.fails
		}
		e, err := engine.OpenForLastBackup(brokertest.GitletMemoryIn(ctx), nodeOptions(boot, s.company, nil, ""))
		if err != nil {
			return err
		}
		defer e.Stop(context.WithoutCancel(ctx))
		_, err = e.Backups().Take(ctx, dir)
		return err
	}}.Carry(ctx)
	if moved || err != nil {
		return err
	}

	process := incarnation.New(s.id)
	backends, err := engine.OpenBackends(ctx, boot, nil, queue.WithProcess(process))
	if err != nil {
		return fmt.Errorf("open backends: %w", err)
	}
	defer backends.Close(context.WithoutCancel(ctx))
	opts := nodeOptions(boot, s.company, nil, "")
	opts.Backends, opts.Process, opts.SettingsFile, opts.HasParent = backends, process, settings, true
	e, chat, stops, err := newEngine(ctx, opts)
	defer stopInReverse(stops)
	if err != nil {
		return fmt.Errorf("engine.New: %w", err)
	}
	if err = e.Start(ctx); err != nil {
		return fmt.Errorf("engine.Start: %w", err)
	}
	s.set(func() {
		s.runs, s.boot, s.backends = &node{engine: e, model: s.model, id: s.id, chat: chat}, boot, backends
	})
	defer s.set(func() { s.runs, s.boot, s.backends = nil, nil, nil })
	select {
	case <-e.DownAsked():
	case <-ctx.Done():
	}
	return nil
}

// reads is what the server goes by with the settings file at path, and over what stands in for its flags.
func (s *tended) reads(path string) (*config.Bootstrap, error) {
	boot, err := config.LoadBootstrap(path, nil)
	if err != nil {
		return nil, err
	}
	return boot, s.over(boot)
}

func (s *tended) over(b *config.Bootstrap) error {
	if b.Stream.StoreDir != "" {
		brokertest.StoreIn(&b.Stream, b.Stream.StoreDir)
	}
	brokertest.GitletCacheIn(&b.Gitlet)
	if b.Stream.Cluster.Name != "" {
		b.Stream.Cluster.Host = s.host
	}
	return nil
}

func (s *tended) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *tended) says(line string) {
	s.set(func() { s.said = append(s.said, line) })
	if s.heard != nil {
		s.heard(line)
	}
}

// now is its engine, and what that goes by, nil while none runs.
func (s *tended) now() (*node, *config.Bootstrap, *engine.Backends) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs, s.boot, s.backends
}

func (s *tended) state() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("%s runs: %v, gave up: %v, and said %q", s.id, s.runs != nil, s.gaveUp, s.said)
}

// growingRig is a company on one server, node-0, with two more that only run agents.
type growingRig struct {
	servers []*tended
	port    int
	written string // a task of it
}

// growMoves is far past what the move of this small company takes, on a machine that runs others beside it too.
const growMoves = 8 * time.Minute

func newGrowingRig(t *testing.T) *growingRig {
	t.Helper()
	logs.attribute(t)
	model := newScriptedModel(t)
	company, err := config.ParseCompany([]byte(goldenCompany(model)))
	if err != nil {
		t.Fatal(err)
	}
	ring, leaf := fleetRing(t), leafPort(t)
	r := &growingRig{port: leafPort(t)}
	for i := range fleetSize {
		dir := brokertest.TempDir(t)
		s := &tended{id: fmt.Sprintf("node-%d", i), host: fmt.Sprintf("127.0.0.%d", i+1), file: filepath.Join(dir, "crewlet.yaml"), company: company, model: model}
		own := fmt.Sprintf("node: {id: %s}\nstore: {path: %q}\nstream: {store_dir: %q, leaf: {host: 127.0.0.1, port: %d}}\n", s.id, filepath.Join(dir, "node.db"),
			filepath.Join(dir, "stream"), leaf)
		if i > 0 {
			own = fmt.Sprintf("node: {id: %s, roles: [seats]}\nstore: {path: %q, scratch: true}\nstream: {leaf: {urls: [\"nats-leaf://127.0.0.1:%d\"]}}\n", s.id,
				filepath.Join(dir, "node.db"), leaf)
		}
		text := own + fmt.Sprintf("secrets: {active_key_id: %s, keys: [{id: %s, material: %q}]}\n", ring.id, ring.id, ring.material) +
			"api: {auth: {admin: refuse, limits: {second_factor: optional}}}\n"
		if err = os.WriteFile(s.file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		boot, err := s.reads(s.file)
		if err != nil {
			t.Fatal(err)
		}
		seedStore(t, boot)
		r.servers = append(r.servers, s)
	}
	return r
}

// run starts all of them, and has the company begin with a task of it.
func (r *growingRig) run(t *testing.T) {
	t.Helper()
	for i, s := range r.servers {
		s.starts(t)
		if i == 0 { // The others need one that has the data.
			r.until(t, "the one server to run", func() bool { is, _, _ := s.now(); return is != nil })
		}
	}
	r.until(t, "the two others to run", func() bool { return len(r.running()) == fleetSize })
	r.written = r.writes(t, 0, "written on one server")
}

// running is which of them have an engine now.
func (r *growingRig) running() (nodes []*node) {
	for _, s := range r.servers {
		if is, _, _ := s.now(); is != nil {
			nodes = append(nodes, is)
		}
	}
	return nodes
}

// until waits for cond, and ends the test at once where a server gave up.
func (r *growingRig) until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	states := func() string {
		var all []string
		for _, s := range r.servers {
			all = append(all, s.state())
		}
		return strings.Join(all, "\n")
	}
	late := time.NewTimer(growMoves)
	defer late.Stop()
	for !cond() {
		for _, s := range r.servers {
			s.mu.Lock()
			gaveUp := s.gaveUp
			s.mu.Unlock()
			if gaveUp != nil {
				t.Fatalf("waiting for %s, %s gave up: %v\n%s", what, s.id, gaveUp, states())
			}
		}
		select {
		case <-late.C: //fixedwait:liveness ends a hung case, decides none
			t.Fatalf("waited %s for %s:\n%s", growMoves, what, states())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// writes has server i take a task with that title, and says which.
func (r *growingRig) writes(t *testing.T, i int, title string) (key string) {
	t.Helper()
	r.until(t, fmt.Sprintf("server %d to take %q", i, title), func() bool {
		n, _, _ := r.servers[i].now()
		if n == nil {
			return false
		}
		is, err := operator(t, n).CreateTask(t.Context(), title, newTask("ENG", title), nil)
		key = is.Key
		return err == nil
	})
	return key
}

// has waits until server i has the task called key, by its own copy of the company.
func (r *growingRig) has(t *testing.T, i int, key, title string) {
	t.Helper()
	r.until(t, fmt.Sprintf("server %d to have %q", i, title), func() bool {
		n, _, _ := r.servers[i].now()
		if n == nil || !n.engine.StateLogHydrated(t.Context()) {
			return false
		}
		is, err := n.engine.Tracker().Task(t.Context(), key, worklet.DetailWants{}, statelog.Freshness{Level: statelog.ReadSession})
		return err == nil && is.Task.Title == title
	})
}

// grows writes down that the company grows onto all of them, as [engine.FleetGrowing.Start] does once it has looked at them. WHAT IT LOOKS AT CAN'T
// BE ON ONE MACHINE: each server listens at the same port, and is reached at an address that isn't loopback.
func (r *growingRig) grows(t *testing.T) {
	t.Helper()
	n, _, backends := r.servers[0].now()
	g := coord.FleetGrowth{ID: uuid.NewString(), Keeper: r.servers[0].id, Port: r.port, By: "ada", ByKind: iam.ActorHuman, At: time.Now().UTC(),
		Since: n.engine.FleetTime().Started(), Step: coord.FleetGrowthPrepares}
	for _, s := range r.servers {
		g.Servers = append(g.Servers, coord.FleetGrowthServer{Node: s.id, Address: s.host})
	}
	if _, taken, err := backends.Fleet.SetFleetGrowth(t.Context(), g); err != nil || !taken {
		t.Fatalf("write the growth down: %v, %v", taken, err)
	}
}

// says is what the company says of its last growth, as server i reads it.
func (r *growingRig) says(t *testing.T, i int) *engine.FleetGrowthView {
	t.Helper()
	n, _, _ := r.servers[i].now()
	if n == nil {
		return nil
	}
	last, err := n.engine.FleetGrowing().Last(t.Context())
	if err != nil {
		return nil
	}
	return last
}

// A COMPANY GROWS FROM ONE SERVER TO THREE, AND GOES ON WITHOUT ANY ONE OF THEM from there, the first included. It has everything it had, on each of
// the three. Each keeps the place that its data was in, and the last backup is gone.
//
// A SERVER THAT IS STARTED AGAIN ON THE WAY, as by a reboot, goes on where it was: one while it waits for the data, and the first while it takes the
// last backup.
//
// AND THE FIRST HAS WRITTEN DOWN THAT THERE IS NO WAY BACK before the cluster is told that it has the company: a start after that goes forward.
//
// Mutations: move while either of the two isn't there; leave the two linked to the first; keep one copy; move the data before its last writes are in;
// start the two by their old files; begin again with each start; tell the cluster first.
func TestACompanyGrowsFromOneServerToThree(t *testing.T) {
	noParallel(t)
	r := newGrowingRig(t)
	for i, line := range map[int]string{0: "taking a last backup of the company's data", 1: "waiting for the company's data"} {
		s := r.servers[i]
		s.heard = func(said string) {
			if i == 0 && strings.HasPrefix(said, isOver) {
				notes, err := filepath.Glob(filepath.Join(filepath.Dir(s.file), ".*.moving"))
				var note []byte
				if err == nil && len(notes) == 1 {
					note, err = os.ReadFile(notes[0])
				}
				if err != nil || !strings.Contains(string(note), `"ends"`) {
					t.Errorf("the cluster has the company, and beside the first server's settings stands %q: %s (%v)", notes, note, err)
				}
			}
			if !strings.HasPrefix(said, line) {
				return
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if before := slices.IndexFunc(s.said, func(said string) bool { return strings.HasPrefix(said, line) }); before == len(s.said)-1 {
				s.reboot()
			}
		}
	}
	r.run(t)
	old := make([]*config.Bootstrap, fleetSize)
	for i, s := range r.servers {
		_, old[i], _ = s.now()
	}
	r.grows(t)
	last := r.writes(t, 0, "written as it grows")
	r.until(t, "the company to have grown", func() bool {
		is := r.says(t, 0)
		if is != nil && is.Step == coord.FleetGrowthFailed {
			t.Fatalf("it failed: %s", is.Why)
		}
		return is != nil && is.Step == coord.FleetGrowthDone && len(r.running()) == fleetSize
	})
	for i, s := range r.servers {
		r.has(t, i, r.written, "written on one server")
		r.has(t, i, last, "written as it grows")
		_, boot, _ := s.now()
		if boot.Stream.Replicas != fleetSize || boot.Stream.Cluster.OtherMembers() != fleetSize-1 || len(boot.Stream.Leaf.URLs) != 0 || !engine.HoldsEstate(boot) {
			t.Errorf("%s goes by %+v, want a member that keeps the data in %d copies", s.id, boot.Stream, fleetSize)
		}
		if _, err := os.Stat(old[i].Store.Path); err != nil || boot.Store.Path == old[i].Store.Path {
			t.Errorf("%s goes by %s, and of its old place: %v", s.id, boot.Store.Path, err)
		}
	}
	if left, err := filepath.Glob(filepath.Join(filepath.Dir(r.servers[0].file), "last-backup-*")); err != nil || len(left) != 0 {
		t.Errorf("its last backup is left: %q (%v)", left, err)
	}

	r.servers[0].stop()
	<-r.servers[0].ended
	without := r.writes(t, 1, "written without the first")
	r.has(t, 2, without, "written without the first")
}

// WHERE THE MOVE FAILS BEFORE THE DATA HAS MOVED, THE COMPANY GOES ON AS IT WAS, on one server, with the two others running agents for it again. It
// says what the move failed by, nothing of the new places is left, and no settings file was changed.
//
// Mutations: keep the two waiting; have the first stay down; lose why it failed; leave what was made for the move.
func TestACompanyThatCouldNotGrowGoesOnAsItWas(t *testing.T) {
	noParallel(t)
	r := newGrowingRig(t)
	r.servers[0].fails = errors.New("no space left on device")
	r.run(t)
	files := func() (all []string) {
		for _, s := range r.servers {
			text, err := os.ReadFile(s.file)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, string(text))
		}
		return all
	}
	was, before := files(), make([]*node, fleetSize)
	copy(before, r.running())
	r.grows(t)
	r.until(t, "the company to say that it failed, and all three to run again", func() bool {
		is, run := r.says(t, 0), r.running()
		return is != nil && is.Step == coord.FleetGrowthFailed && len(run) == fleetSize && !slices.ContainsFunc(run, func(n *node) bool { return slices.Contains(before, n) })
	})
	if is := r.says(t, 0); is == nil || !strings.Contains(is.Why, "the last backup failed: no space left on device") {
		t.Errorf("it says %+v", is)
	}
	if now := files(); !slices.Equal(now, was) {
		t.Errorf("the settings files are\n%s\nwant them as they were", strings.Join(now, "\n"))
	}
	r.has(t, 0, r.written, "written on one server")
	r.writes(t, 0, "written afterwards")
	for _, s := range r.servers {
		r.until(t, s.id+" to be in the middle of nothing", func() bool {
			left, err := filepath.Glob(filepath.Join(filepath.Dir(s.file), "*"))
			moving, unread := filepath.Glob(filepath.Join(filepath.Dir(s.file), ".*.moving"))
			return err == nil && unread == nil && len(moving) == 0 &&
				!slices.ContainsFunc(left, func(path string) bool {
					return strings.Contains(path, "last-backup-") || strings.Contains(filepath.Base(path), "streams-")
				})
		})
	}
}
