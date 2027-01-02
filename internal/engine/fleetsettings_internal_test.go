package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fleetOfStreams is a fleet of three, node-a to node-c, whose streams a case has as it says: a write is kept, and its copies are
// on their way until the case has them there.
type fleetOfStreams struct {
	queue.EventQueue
	t       *testing.T
	writes  sync.Mutex // holds a change of the streams apart from who else reads them
	streams map[string]*servedStream
	// down is the servers that don't run, gone those that the broker counts no more, silent those that don't say what they hold, room
	// the most that one may store, where a case gives it a limit, and promised what its streams may take together.
	down, gone, silent []string
	room, promised     map[string]int64
	// needs is by how many copies of each stream a node goes, and needless why nobody can tell.
	needs    copiesNeeded
	needless error
	audited  []types.FleetSettingsChanged
	askedFor int                       // how many copies the servers were last asked about
	unlisted error                     // why the broker doesn't say which streams there are
	unsaid   error                     // why none of its servers can be asked
	refuses  func(stream string) error // nil refuses nothing
	wrote    []string

	records *coordmemory.Fleet
	now     time.Time
	held    bool

	unclaimed error // why nobody can tell whose the duty is
}

// servers are those that the broker counts.
func (w *fleetOfStreams) servers() []string {
	return slices.DeleteFunc(slices.Clone(fleetServers), func(server string) bool { return slices.Contains(w.gone, server) })
}

// servedStream is a stream as it is, whose leader knows of its copies what its raft log says.
type servedStream struct {
	jetstream.FleetStream
	on    []string          // its servers, its leader first
	holds map[string]uint64 // the newest message that each one's copy holds
	// stopped is those that no longer write their copy, unsure those whose copy nobody knows to hold all that another does, and
	// believed what the leader takes one to hold where that isn't what it does.
	stopped, unsure []string
	believed        map[string]uint64
	// closed is those that haven't opened their copy, ages how long each keeps its own that has refused another age, and sizes how
	// much each lets its own take that has refused another size.
	closed []string
	ages   map[string]time.Duration
	sizes  map[string]uint64
}

// streamsOf is a fleet of streams of one copy each, by what each holds, whose duty this node has. One whose name begins
// with "E" keeps the company's events, for a day.
func streamsOf(t *testing.T, bytes map[string]uint64) *fleetOfStreams {
	w := &fleetOfStreams{t: t, streams: map[string]*servedStream{}, promised: map[string]int64{}, records: coordmemory.NewFleet(), held: true,
		now: time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)}
	for name, holds := range bytes {
		s := &servedStream{FleetStream: jetstream.FleetStream{Name: name, Copies: 1, Sure: 1, Placed: 1, Has: 1, Last: 100, Bytes: holds,
			Events: strings.HasPrefix(name, "E")}, on: []string{"node-a"}, holds: map[string]uint64{"node-a": 100},
			ages: map[string]time.Duration{}, sizes: map[string]uint64{}}
		if s.Events {
			s.Age = 24 * time.Hour
		}
		w.streams[name] = s
	}
	return w
}

// toldQueue is one node's own queue over the fleet, with how many copies it was last told are set and what it published.
type toldQueue struct {
	*fleetOfStreams
	copies    atomic.Int64
	published []*events.Event
}

func (q *toldQueue) CopiesSet(copies int) { q.copies.Store(int64(copies)) }

func (q *toldQueue) Publish(_ context.Context, _ string, ev *events.Event) error {
	q.published = append(q.published, ev)
	return nil
}

func (w *fleetOfStreams) CopiesSet(int) {}

func (w *fleetOfStreams) FleetStreams(context.Context) ([]jetstream.FleetStream, error) {
	if w.unlisted != nil {
		return nil, w.unlisted
	}
	w.writes.Lock()
	defer w.writes.Unlock()
	var out []jetstream.FleetStream
	for _, name := range slices.Sorted(maps.Keys(w.streams)) {
		out = append(out, w.led(name))
	}
	return out, nil
}

// led is the stream called name as its leader has it.
func (w *fleetOfStreams) led(name string) jetstream.FleetStream {
	is := w.streams[name]
	s := is.FleetStream
	for _, server := range is.on {
		s.On = append(s.On, raftpeer.IDOf(server))
		has, told := is.believed[server]
		if !told {
			has = is.holds[server]
		}
		switch {
		case slices.Contains(w.down, server):
			s.Away = append(s.Away, server)
		case has < s.Last:
			s.Behind, s.Lacks = append(s.Behind, server), s.Lacks+s.Last-has
		default:
			s.Full++
		}
	}
	return s
}

// members is what the servers say of what they hold.
func (w *fleetOfStreams) members(_ context.Context, streams []jetstream.FleetStream, copies int) (*brokerMembers, error) {
	w.askedFor = copies
	if w.unsaid != nil {
		return nil, w.unsaid
	}
	group := groupOf(w.servers()...)
	var stores []shortcopy.Member
	for i, server := range w.servers() {
		if group.Peers[i].Offline = slices.Contains(w.down, server); group.Peers[i].Offline || slices.Contains(w.silent, server) {
			continue
		}
		m := shortcopy.Member{Node: server, Limit: -1, Reserved: w.promised[server], Copies: map[string]shortcopy.Copy{}}
		if room, limited := w.room[server]; limited {
			m.Limit = room
		}
		for name, s := range w.streams {
			if last, has := s.holds[server]; has && !slices.Contains(s.closed, server) {
				age, refused := s.ages[server]
				if !refused {
					age = s.Age
				}
				bytes := s.Bytes * last / s.Last
				m.Copies[name] = shortcopy.Copy{Last: last, Bytes: bytes, MaxAge: age, MaxBytes: int64(s.size(server)), Stopped: slices.Contains(s.stopped, server),
					Whole: last == s.Last && !slices.Contains(s.stopped, server) && !slices.Contains(s.unsure, server)}
				m.Stored += int64(bytes)
			}
		}
		stores = append(stores, m)
	}
	return membersOf(group.Peers, stores, streams), nil
}

func (w *fleetOfStreams) write(name string, left bool, what string, set func(*servedStream)) error {
	if w.streams[name].Refilling && !left {
		return fmt.Errorf("jetstream: write %s: %w", name, jetstream.ErrCopyTakenAnew)
	}
	if w.refuses != nil {
		if err := w.refuses(name); err != nil {
			return fmt.Errorf("jetstream: write %s: %w", name, err)
		}
	}
	w.writes.Lock()
	defer w.writes.Unlock()
	set(w.streams[name])
	w.wrote = append(w.wrote, name+what)
	return nil
}

// SetStreamCopies has the servers that run take the copies that are to come before the others do, as the broker does, which refuses more
// of them than it has servers.
func (w *fleetOfStreams) SetStreamCopies(_ context.Context, name string, copies int, left bool) error {
	if copies > len(w.servers()) {
		return fmt.Errorf("jetstream: write %s: %w", name, &natsjs.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement"})
	}
	return w.write(name, left, fmt.Sprintf("=%d", copies), func(s *servedStream) {
		s.Copies, s.Sure, s.Placed, s.Moving, s.Refilling = copies, min(s.Sure, s.Has, copies), copies, true, false
		free := slices.DeleteFunc(w.servers(), func(server string) bool { return slices.Contains(s.on, server) })
		slices.SortStableFunc(free, func(a, b string) int { return slices.Index(w.down, a) - slices.Index(w.down, b) })
		s.on = append(s.on, free[:max(copies-len(s.on), 0)]...)
	})
}

func (w *fleetOfStreams) SetStreamSure(_ context.Context, name string, copies int, left bool) error {
	if w.led(name).Full < copies {
		return fmt.Errorf("jetstream: count %d copies of %s: %w", copies, name, jetstream.ErrNotFull)
	}
	return w.write(name, left, fmt.Sprintf("~%d", copies), func(s *servedStream) { s.Sure = copies })
}

// SetStreamAge has each server with a copy take the age for itself, as the broker does: one that has promised more than it may store
// keeps the one that it had, and says so.
func (w *fleetOfStreams) SetStreamAge(_ context.Context, name string, age time.Duration, left bool) error {
	var refused error
	err := w.write(name, left, "="+age.String(), func(s *servedStream) {
		for _, server := range s.on {
			if room, limited := w.room[server]; !limited || w.promised[server] <= room {
				delete(s.ages, server)
				continue
			}
			if _, before := s.ages[server]; !before {
				s.ages[server] = s.Age
			}
			refused = fmt.Errorf("jetstream: write %s: %w: %w", name, jetstream.ErrInsufficientStorage,
				&natsjs.APIError{Code: 500, ErrorCode: 10047, Description: "insufficient storage resources available"})
		}
		s.Age = age
	})
	return cmp.Or(err, refused)
}

// size is how much server lets its own copy take.
func (s *servedStream) size(server string) uint64 {
	if own, refused := s.sizes[server]; refused {
		return own
	}
	return s.MaxBytes
}

// SetStreamSize has each server with a copy take the size for itself, as the broker does: one that lacks the room keeps the one that it
// had, and says so.
func (w *fleetOfStreams) SetStreamSize(_ context.Context, name string, bytes uint64, left bool) error {
	var refused error
	err := w.write(name, left, fmt.Sprintf("=%d", bytes), func(s *servedStream) {
		for _, server := range s.on {
			room, limited := w.room[server]
			own := s.size(server)
			more := int64(bytes) - int64(own)
			if limited && w.promised[server]+max(more, 0) > room {
				s.sizes[server] = own
				refused = fmt.Errorf("jetstream: write %s: %w: %w", name, jetstream.ErrInsufficientStorage,
					&natsjs.APIError{Code: 500, ErrorCode: 10047, Description: "insufficient storage resources available"})
				continue
			}
			if delete(s.sizes, server); limited {
				w.promised[server] += more
			}
		}
		s.MaxBytes = bytes
	})
	return cmp.Or(err, refused)
}

// made has the broker done with the copies of the stream called name. Those of behind have joined and still lack some of it, as
// does one whose server doesn't run.
func (w *fleetOfStreams) made(name string, behind ...string) {
	s := w.streams[name]
	s.Moving, s.Placed, s.Has, s.on = false, s.Copies, s.Copies, s.on[:s.Copies]
	for _, server := range s.on {
		if slices.Contains(behind, server) {
			s.holds[server] = 10
		} else if !slices.Contains(w.down, server) {
			s.holds[server] = s.Last
		}
	}
}

// has has the stream called name kept in so many copies, all of them whole.
func (w *fleetOfStreams) has(name string, copies int) {
	s := w.streams[name]
	s.Copies, s.Sure, s.on = copies, copies, slices.Clone(fleetServers)
	w.made(name)
}

// loses has server gone for good: the broker counts it no more, and each stream that had a copy on it goes on with the others.
func (w *fleetOfStreams) loses(server string) {
	w.gone = append(w.gone, server)
	for _, s := range w.streams {
		s.on = slices.DeleteFunc(slices.Clone(s.on), func(on string) bool { return on == server })
		s.Placed, s.Has = len(s.on), len(s.on)
		delete(s.holds, server)
	}
}

// set is what the fleet is set to, as "" where nobody ever did, and by whom.
func (w *fleetOfStreams) set() (settings, by string) {
	w.t.Helper()
	is, _, err := w.records.FleetSettings(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	return string(is.Settings), is.By
}

// wants has the fleet set to settings, a node's file in JSON.
func (w *fleetOfStreams) wants(settings string) {
	w.t.Helper()
	was, _, err := w.records.FleetSettings(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	if _, ok, err := w.records.SetFleetSettings(w.t.Context(), coord.FleetSettings{Settings: json.RawMessage(settings),
		By: "alice", ByKind: iam.ActorHuman, At: w.now, Version: was.Version}); err != nil || !ok {
		w.t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
	}
}

// holder is a node over the fleet.
func (w *fleetOfStreams) holder(node string) *fleetSettingsDuty {
	return &fleetSettingsDuty{claimedDuty: claimedDuty{every: fleetSettingsLook, claim: func(context.Context) (bool, error) { return w.held, w.unclaimed }},
		records: w.records, streams: w, ask: w.members,
		rests: func(_ context.Context, copies int) (*CopiesRestedOn, []string, error) {
			who, unsaid := w.needs.over(copies, nil)
			return who, unsaid, w.needless
		},
		audit: func(_ context.Context, change types.FleetSettingsChanged) { w.audited = append(w.audited, change) },
		node:  node, now: func() time.Time { return w.now }, raises: &fleetSettingsRaises{}}
}

// looks has f look once, a second after the last look, and fails where it didn't write what is said, or tell of path as is
// said: "1 of 3 have 3", with what it waits for behind a colon. A write is a stream with the copies or the age that it is to
// have, "A=3", or with how many of its copies count from then on, "A~2".
func (w *fleetOfStreams) looks(f *fleetSettingsDuty, path, stands string, writes ...string) time.Duration {
	w.t.Helper()
	w.wrote = nil
	w.now = w.now.Add(time.Second)
	next, err := f.look(w.t.Context())
	if err != nil {
		w.t.Fatalf("the look fails: %v", err)
	}
	if !slices.Equal(w.wrote, writes) {
		w.t.Errorf("it writes %q, want %q", w.wrote, writes)
	}
	if got := w.stands(path); got != stands {
		w.t.Errorf("%s stands at %q, want %q", path, got, stands)
	}
	return next
}

// state is how far the settings have come, as the fleet's record has it.
func (w *fleetOfStreams) state() coord.FleetSettingsState {
	w.t.Helper()
	state, _, err := w.records.FleetSettingsState(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	return state
}

// stands is how far path has.
func (w *fleetOfStreams) stands(path string) string {
	w.t.Helper()
	at := w.state().Settings[path]
	said := fmt.Sprintf("%d of %d have %s", at.Done, at.Streams, at.Is)
	if at.Waits != "" {
		said += ": " + at.Waits
	}
	return said
}

const copiesPath, agePath = "stream.replicas", "stream.event_retention_hours"

// ONE STREAM'S COPIES ARE MADE AT A TIME, the smallest's first, and the next one's once every member that runs has all of the
// one before: so the streams go on taking writes, and none waits for a large one that it could have gone before. A COPY COUNTS ONCE IT
// HOLDS EVERYTHING, each as it comes to, and one on a member that is away doesn't until it is back.
//
// Mutations: write the next while copies are made or still lack something; take the streams by name; count a stream as done
// once it is written, or without its copy on the member that is away; let that one hold up the rest; have the copies count only
// once all of them are there, or as soon as they are asked for.
func TestCopiesAreMadeOneStreamAtATime(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 300, "B": 10, "C": 20})
	f := w.holder("node-a")
	w.wants(`{"stream":{"replicas":3}}`)
	if next := w.looks(f, copiesPath, "0 of 3 have 1", "B=3"); next != fleetSettingsStep {
		t.Errorf("it looks again after %s while a copy is made, want %s", next, fleetSettingsStep)
	}
	w.looks(f, copiesPath, "0 of 3 have 1")
	w.made("B", "node-b")
	w.looks(f, copiesPath, "0 of 3 have 1", "B~2")
	w.made("B")
	w.looks(f, copiesPath, "1 of 3 have 1", "B~3", "C=3")
	w.down = []string{"node-c"}
	w.made("C", "node-b")
	w.looks(f, copiesPath, "1 of 3 have 1")
	w.made("C")
	w.looks(f, copiesPath, "1 of 3 have 1", "C~2", "A=3")
	w.made("A")
	if next := w.looks(f, copiesPath, "1 of 3 have 2: node-c is away, and gets its 2 copies once it is back", "A~2"); next != fleetSettingsLook {
		t.Errorf("it looks again after %s with nothing on its way, want %s", next, fleetSettingsLook)
	}
	w.down = nil
	w.made("A")
	w.made("C")
	w.looks(f, copiesPath, "3 of 3 have 3", "A~3", "C~3")
	w.down = []string{"node-b"}
	w.looks(f, copiesPath, "3 of 3 have 3")
}

// WHAT SOMEBODY TAKES BACK ISN'T MADE FIRST: the stream whose copies are on their way, or lack something yet, is told at once,
// and no other is touched meanwhile.
//
// Mutations: wait for the copies that nobody wants any more; have every stream written to while one is on its way.
func TestCopiesThatNobodyWantsAnyMoreAreNotMade(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		come   func(*fleetOfStreams)
		writes []string
	}{
		"on their way":      {func(*fleetOfStreams) {}, []string{"A=1"}},
		"that aren't whole": {func(w *fleetOfStreams) { w.made("A", "node-b") }, []string{"A~2", "A=1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
			w.has("B", 2)
			f := w.holder("node-a")
			w.wants(`{"stream":{"replicas":3}}`)
			w.looks(f, copiesPath, "0 of 2 have 1", "A=3")
			tc.come(w)
			w.wants(`{"stream":{"replicas":1}}`)
			w.looks(f, copiesPath, "0 of 2 have 2", tc.writes...)
			w.made("A")
			w.looks(f, copiesPath, "1 of 2 have 2", "B=1")
		})
	}
}

// COPIES THAT COME TO BE WHOLE COUNT WHOEVER ASKED FOR THEM: somebody may have the fleet say nothing of its copies any more while
// the last are made, and a stream that went on counting for fewer would keep a node from starting that goes by it.
//
// Mutations: have them count only while the fleet is set to a number of them; go by the leader alone then.
func TestCopiesCountWhoeverAskedForThem(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10})
	f, a := w.holder("node-a"), w.streams["A"]
	w.wants(`{"stream":{"replicas":3}}`)
	w.looks(f, copiesPath, "0 of 1 have 1", "A=3")
	w.wants(`{}`)
	w.looks(f, copiesPath, "0 of 1 have 1")
	a.believed = map[string]uint64{"node-c": a.Last}
	w.made("A", "node-c")
	w.looks(f, copiesPath, "0 of 1 have 2", "A~2")
	w.made("A")
	w.looks(f, copiesPath, "1 of 1 have 3", "A~3")
}

// A COPY COUNTS BY ITS OWN SERVER'S WORD AND BY THE LEADER'S: a leader takes one that has joined for whole until that asks for what it
// lacks, and a server may not know yet that it lost something. A server that doesn't say what it holds has nothing counted.
//
// Mutations: go by the leader alone; go by the servers alone, or take the leader's refusal for a broker that doesn't answer; count
// what nobody said; leave out who doesn't say.
func TestACopyCountsByBothWords(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10})
	f, a := w.holder("node-a"), w.streams["A"]
	w.wants(`{"stream":{"replicas":3}}`)
	w.looks(f, copiesPath, "0 of 1 have 1", "A=3")
	a.believed = map[string]uint64{"node-b": a.Last, "node-c": a.Last}
	w.made("A", "node-b", "node-c")
	w.looks(f, copiesPath, "0 of 1 have 1")
	a.believed = map[string]uint64{"node-b": 10, "node-c": 10}
	w.made("A")
	w.looks(f, copiesPath, "0 of 1 have 1")
	w.now = w.now.Add(fleetSettingsQuiet)
	w.looks(f, copiesPath, `0 of 1 have 1: node-b isn't catching up with "A"`)
	a.believed = nil
	w.silent = []string{"node-b", "node-c"}
	w.looks(f, copiesPath, `0 of 1 have 1: node-b doesn't say what it has of "A"`)
	w.unsaid = errors.New("no member answers")
	w.looks(f, copiesPath, "0 of 1 have 1: the broker's servers don't say what they hold: no member answers")
	w.unsaid, w.silent = nil, nil
	w.looks(f, copiesPath, "1 of 1 have 3", "A~3")
}

// A STREAM ASKS FOR NO MORE COPIES THAN IT HAS SERVERS: one that does takes no new reader. After a server is gone for good each goes on with as
// many as it has others, which it isn't done with, and says what it waits for. Once the broker counts another server it gets its copy back, one
// stream after the other. One whose copy only goes to another server has them all along, and so has one whose server is only down.
//
// Mutations: leave the streams as they are; have one that is being moved, or whose server is only down, ask for fewer; count one as done by what
// it is asked for; ask the broker for more copies than it has servers; leave out what they wait for.
func TestAStreamAsksForNoMoreCopiesThanItHasServers(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
	for name := range w.streams {
		w.has(name, 3)
	}
	f := w.holder("node-a")
	w.wants(`{"stream":{"replicas":3}}`)
	w.looks(f, copiesPath, "2 of 2 have 3")
	a := w.streams["A"]
	a.Moving, a.Placed = true, 2
	w.looks(f, copiesPath, "2 of 2 have 3")
	a.Moving, a.Placed = false, 3
	w.down = []string{"node-c"}
	w.looks(f, copiesPath, "2 of 2 have 3")

	w.loses("node-c")
	const waits = `0 of 2 have 2: "A" and 1 more can't keep 3 copies: the broker has 2 servers, and each copy takes one of its own`
	if next := w.looks(f, copiesPath, waits, "A=2", "B=2"); next != fleetSettingsStep {
		t.Errorf("it looks again after %s once it has asked for fewer, want %s", next, fleetSettingsStep)
	}
	w.made("A")
	w.made("B")
	if next := w.looks(f, copiesPath, waits); next != fleetSettingsLook {
		t.Errorf("it looks again after %s with nothing on its way, want %s", next, fleetSettingsLook)
	}
	w.now = w.now.Add(2 * fleetSettingsQuiet)
	w.looks(f, copiesPath, waits)
	w.gone, w.down = nil, nil
	w.looks(f, copiesPath, "0 of 2 have 2", "A=3")
	w.made("A")
	w.looks(f, copiesPath, "1 of 2 have 2", "A~3", "B=3")
	w.made("B")
	w.looks(f, copiesPath, "2 of 2 have 3", "B~3")
}

// HOW MANY COPIES THE STREAMS HAD IS ON RECORD BEFORE ANY OF THEM ASKS FOR FEWER, where nobody ever said how many there are to be: as Crewlet's
// own change, once, beside what is set already. So they come back to that by themselves. What somebody said meanwhile goes before it.
//
// Mutations: ask for fewer in the look that keeps it, or where it couldn't be kept; keep the fewest that any has; leave out what is set already,
// or who set this; audit a change that somebody else came before; write it again at every look; go on without it once there are servers again.
func TestHowManyCopiesThereWereIsKeptBeforeAnyIsGivenUp(t *testing.T) {
	t.Parallel()
	const before, after = `{"stream":{"event_retention_hours":48}}`, `{"stream":{"event_retention_hours":48,"replicas":3}}`
	fleet := func() (*fleetOfStreams, *fleetSettingsDuty) {
		w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
		w.has("A", 2)
		w.has("B", 3)
		w.wants(before)
		w.loses("node-c")
		return w, w.holder("node-a")
	}
	w, f := fleet()
	if next := w.looks(f, copiesPath, "0 of 0 have null"); next != fleetSettingsStep {
		t.Errorf("it looks again after %s once that is kept, want %s", next, fleetSettingsStep)
	}
	if set, by := w.set(); set != after || by != "Crewlet" {
		t.Errorf("the fleet is set to %s by %s, want %s", set, by, after)
	}
	const waits = " can't keep 3 copies: the broker has 2 servers, and each copy takes one of its own"
	w.looks(f, copiesPath, `0 of 2 have 2: "B"`+waits, "B=2")
	w.made("B")
	w.looks(f, copiesPath, `0 of 2 have 2: "A" and 1 more`+waits)
	w.gone = nil
	w.looks(f, copiesPath, "0 of 2 have 2", "A=3")
	if want := []types.FleetSettingsChanged{{ActorName: "Crewlet", ActorKind: string(iam.ActorSystem), Outcome: types.AuditApplied,
		Settings: []types.FleetSettingMove{{Name: copiesPath, After: "3"}}}}; !reflect.DeepEqual(w.audited, want) {
		t.Errorf("the audit record says %+v, want %+v", w.audited, want)
	}

	w, f = fleet()
	f.records = &hurriedSettings{FleetSettingsRecords: w.records, before: func() { w.wants(`{"stream":{"replicas":2}}`) }}
	w.looks(f, copiesPath, "0 of 0 have null")
	w.looks(f, copiesPath, "2 of 2 have 2", "B=2")
	if set, by := w.set(); set != `{"stream":{"replicas":2}}` || by != "alice" || len(w.audited) > 0 {
		t.Errorf("with two set meanwhile the fleet is set to %s by %s, and the audit record says %+v", set, by, w.audited)
	}

	w, f = fleet()
	lost := errors.New("coordination timed out")
	f.records = &hurriedSettings{FleetSettingsRecords: w.records, fails: lost}
	w.now = w.now.Add(time.Second)
	if _, err := f.look(t.Context()); !errors.Is(err, lost) || len(w.wrote) > 0 || len(w.audited) > 0 {
		t.Errorf("where that can't be kept it writes %q, audits %+v and ends with %v", w.wrote, w.audited, err)
	}
}

// hurriedSettings is the fleet's record where somebody else writes it first, or that takes no write.
type hurriedSettings struct {
	coord.FleetSettingsRecords
	before func()
	fails  error
}

func (h *hurriedSettings) SetFleetSettings(ctx context.Context, s coord.FleetSettings) (coord.FleetSettings, bool, error) {
	if h.fails != nil {
		return coord.FleetSettings{}, false, h.fails
	}
	h.before()
	return h.FleetSettingsRecords.SetFleetSettings(ctx, s)
}

// NO STREAM ASKS FOR FEWER COPIES THAN A NODE THAT RUNS GOES BY, which couldn't start again: it is said which node that is, and once it goes by
// fewer they do.
//
// Mutations: ask for fewer all the same, or where nobody could tell; leave out who goes by more.
func TestNoStreamAsksForFewerCopiesThanANodeGoesBy(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
	for name := range w.streams {
		w.has(name, 3)
	}
	w.wants(`{"stream":{"replicas":3}}`)
	w.loses("node-c")
	f := w.holder("node-a")
	w.needs = copiesNeeded{"node-a": 0, "node-b": 3}
	w.looks(f, copiesPath, `0 of 2 have 2: the broker has found no server for every copy of "A" and 1 more, and nothing new can read them `+
		`meanwhile: "node-b" goes by 3 copies `+"(`stream.sync`)")
	w.needs, w.needless = nil, errors.New("no word of any node")
	w.now = w.now.Add(time.Second)
	if _, err := f.look(t.Context()); !errors.Is(err, w.needless) || len(w.wrote) > 0 {
		t.Errorf("where nobody can tell it writes %q and ends with %v", w.wrote, err)
	}
	w.needless = nil
	w.looks(f, copiesPath, `0 of 2 have 2: "A" and 1 more can't keep 3 copies: the broker has 2 servers, and each copy takes one of its own`, "A=2", "B=2")
}

// WHAT A REMOVED SERVER LEAVES OF THE STREAMS IS SEEN TO AS ITS REMOVAL COMES ON, by whichever node does that: nothing new can read them before.
// It goes by what the nodes say of themselves, and Crewlet's own change is on the audit record.
//
// Mutations: leave the removals' word to the next look; go by nothing that a node says; leave the change off the audit record.
func TestWhatARemovedServerLeavesIsSeenToAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet, w := newBrokerFleet(t), streamsOf(t, map[string]uint64{"A": 10})
		w.records = fleet.record
		w.has("A", 3)
		fleet.present(t, member("node-b", everyRole...))
		fleet.restsOn(t, "node-b", 3)
		q := &toldQueue{fleetOfStreams: w}
		e := &Engine{id: "node-a", backends: &Backends{Queue: q, Coord: fleet.leases, Fleet: fleet.record}, boot: &config.Bootstrap{}}
		e.profile.Roles, e.profile.Broker = placement.DefaultRoles(), placement.BrokerClient // Somebody else's broker, whose servers nobody asks.
		e.startFleetSettings(t.Context())
		e.startNodeRemovals(t.Context())
		time.Sleep(fleetSettingsLook / 2) // Halfway to the next look.
		synctest.Wait()
		w.loses("node-c")
		asksFor(t, fleet.record, nil, "node-c")
		synctest.Wait()
		if set, _ := w.set(); set != `{"stream":{"replicas":3}}` || len(w.wrote) > 0 {
			t.Errorf("while node-b goes by 3 copies the fleet is set to %q, and it writes %q", set, w.wrote)
		}
		fleet.restsOn(t, "node-b", 0)
		cameTo(t, fleet.record, "node-c", coord.RemovalLeaves)
		synctest.Wait()
		if want := []string{"A=2"}; !slices.Equal(w.wrote, want) {
			t.Errorf("as the removal comes on it writes %q, want %q", w.wrote, want)
		}
		if len(q.published) != 1 || q.published[0].Type != "fleet_settings_changed" || q.published[0].Actor() != "Crewlet" {
			t.Errorf("the audit record got %+v, want Crewlet's own change", q.published)
		}
		e.stopNodeRemovals()
		e.stopFleetSettings()
	})
}

// NO SERVER IS FILLED BY A COPY: one that has stored the most it may writes nothing any more, and once most of them have, the
// company stands still and nobody can take the copies back. So a stream waits until each server that could be given it has the room, and
// says which hasn't; the smaller ones go on. Fewer copies need no room, and what somebody takes back needs nobody's word.
//
// Mutations: leave the room to the broker; let one stream that has none keep the others back; ask for more copies, or give up those that
// are there, where nobody could tell; hold a lower number against the room; have what is taken back wait for servers that don't say.
func TestNoServerIsFilledByACopy(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"SMALL": 1 << 30, "LARGE": 9 << 30, "OTHER": 1 << 30})
	w.has("OTHER", 2)
	w.room = map[string]int64{"node-c": 10 << 30}
	f := w.holder("node-a")
	w.wants(`{"stream":{"replicas":2}}`)
	w.looks(f, copiesPath, "1 of 3 have 1", "SMALL=2")
	w.streams["SMALL"].on = []string{"node-a", "node-c"}
	w.made("SMALL")
	const full = `2 of 3 have 1: "LARGE" can't keep 2 copies: node-c may store 10.0 GiB, and one more copy would leave less than a tenth ` +
		"of that free: give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"
	if next := w.looks(f, copiesPath, full, "SMALL~2"); next != fleetSettingsLook {
		t.Errorf("it asks again after %s for what has no room, want %s", next, fleetSettingsLook)
	}
	w.room["node-c"] = 20 << 30
	w.unsaid = errors.New("no member answers")
	w.looks(f, copiesPath, `2 of 3 have 1: "LARGE" can't keep 2 copies: the broker's servers don't say what they hold: no member answers`)
	w.unsaid = nil
	w.looks(f, copiesPath, "2 of 3 have 1", "LARGE=2")
	w.unsaid, w.room["node-c"] = errors.New("no member answers"), 1
	w.wants(`{"stream":{"replicas":1}}`)
	w.looks(f, copiesPath, "0 of 3 have 2", "LARGE=1")
	w.made("LARGE")
	w.looks(f, copiesPath, `1 of 3 have 2: "OTHER" and 1 more can't keep 1 copy: the broker's servers don't say what they hold: no member answers`)
	w.unsaid = nil
	w.looks(f, copiesPath, "1 of 3 have 2", "OTHER=1")

	w = streamsOf(t, map[string]uint64{"CAPPED": 1, "OPEN": 1 << 30})
	w.streams["CAPPED"].MaxBytes = 6 << 30
	w.room = map[string]int64{"node-b": 5 << 30, "node-c": 5 << 30}
	w.wants(`{"stream":{"replicas":2}}`)
	w.looks(w.holder("node-a"), copiesPath, "0 of 2 have 1", "OPEN=2")
}

// COPIES ARE GIVEN UP ONCE NONE OF THEM MAY BE THE LAST WHOLE ONE, one stream's after another's. One that has to wait for that keeps all
// of its own, says why, and holds no other up, and what nobody waits for goes at once.
//
// Mutations: give copies up unasked, or ask only where some are to be made; let one that waits keep the others back; look again every second
// for what may take hours.
func TestCopiesAreGivenUpOnceNoneMayBeTheLastWholeOne(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20, "C": 30})
	for name := range w.streams {
		w.has(name, 3)
	}
	f, a := w.holder("node-a"), w.streams["A"]
	a.unsure, w.down = fleetServers, []string{"node-c"}
	w.wants(`{"stream":{"replicas":1}}`)
	if next := w.looks(f, copiesPath, "0 of 3 have 3", "B=1"); next != fleetSettingsStep || w.askedFor != 1 {
		t.Errorf("it asks what goes with %d copies, and looks again after %s, want 1 and %s", w.askedFor, next, fleetSettingsStep)
	}
	w.made("B")
	w.looks(f, copiesPath, "1 of 3 have 3", "C=1")
	w.made("C")
	const waits = `2 of 3 have 3: "A" can't keep 1 copy: node-c is away, and may hold what the others lack: start it, or remove it for ` +
		"good with `crewlet fleet remove`"
	if next := w.looks(f, copiesPath, waits); next != fleetSettingsLook {
		t.Errorf("it looks again after %s with nothing on its way, want %s", next, fleetSettingsLook)
	}
	w.down, a.unsure = nil, []string{"node-a"}
	w.looks(f, copiesPath, `2 of 3 have 3: "A" can't keep 1 copy: node-a's copy isn't known to hold all that the others do, and could be the one that stays (if that goes on, let the work pause for a minute)`)
	a.unsure, w.unsaid = nil, errors.New("no member answers")
	w.looks(f, copiesPath, `2 of 3 have 3: "A" can't keep 1 copy: the broker's servers don't say what they hold: no member answers`)
	w.unsaid = nil
	w.looks(f, copiesPath, "2 of 3 have 3", "A=1")
	w.made("A")
	w.looks(f, copiesPath, "3 of 3 have 1")
}

// NOTHING IS WRITTEN TO A STREAM THAT ONE OF ITS SERVERS WOULD REFUSE, which would lose its copy by it at its next start: not an age, not a
// number of copies, nor that the ones that were made count by now. Each says which server and why, and goes on once that has the room,
// while the streams that have no part of it are changed. Where nobody says what the servers hold, nothing is changed either.
//
// Mutations: ask it of copies alone; write an age where nobody can tell; count copies that were made although a server of theirs would refuse
// the mark, or say nothing of why; let one stream that waits keep the others back; look again every second for what waits; take a mark that
// the broker refuses for one that it doesn't answer.
func TestNothingIsWrittenThatAServerWouldRefuse(t *testing.T) {
	t.Parallel()
	const short = "node-b may store 1.0 GiB, less than the 2.0 GiB that its streams may take together: give it a larger volume, or more " +
		"`stream.store_max_bytes` where that is set, and restart it"
	w := streamsOf(t, map[string]uint64{"E1": 10, "E2": 20, "OTHER": 30})
	w.has("E1", 2)
	w.promised, w.room = map[string]int64{"node-b": 2 << 30}, map[string]int64{"node-b": 1 << 30}
	f := w.holder("node-a")
	w.wants(`{"stream":{"event_retention_hours":1}}`)
	w.looks(f, agePath, `0 of 2 have 24: "E1" can't keep 1 hour of events: `+short, "E2=1h0m0s")
	if next := w.looks(f, agePath, `1 of 2 have 24: "E1" can't keep 1 hour of events: `+short); next != fleetSettingsLook {
		t.Errorf("it asks again after %s for what a server has no room for, want %s", next, fleetSettingsLook)
	}
	w.unsaid = errStoreDown
	w.looks(f, agePath, `1 of 2 have 24: "E1" can't keep 1 hour of events: the broker's servers don't say what they hold: `+errStoreDown.Error())
	w.unsaid, w.room["node-b"] = nil, 2<<30
	w.looks(f, agePath, "1 of 2 have 24", "E1=1h0m0s")
	w.looks(f, agePath, "2 of 2 have 1")

	w = streamsOf(t, map[string]uint64{"A": 10})
	w.promised = map[string]int64{"node-b": 2 << 30}
	f = w.holder("node-a")
	w.wants(`{"stream":{"replicas":2}}`)
	w.looks(f, copiesPath, "0 of 1 have 1", "A=2")
	w.made("A")
	w.room = map[string]int64{"node-b": 1 << 30}
	w.looks(f, copiesPath, "0 of 1 have 1")
	w.now = w.now.Add(fleetSettingsQuiet)
	w.looks(f, copiesPath, `0 of 1 have 1: "A" can't keep 2 copies: `+short)
	w.wants(`{"stream":{"replicas":1}}`)
	w.looks(f, copiesPath, `0 of 1 have 1: "A" can't keep 1 copy: `+short)
	w.wants(`{"stream":{"replicas":2}}`)
	w.room, w.refuses = nil, func(string) error {
		return &natsjs.APIError{Code: 500, ErrorCode: 10047, Description: "insufficient storage"}
	}
	w.looks(f, copiesPath, "0 of 1 have 1") // One lost its room since it was heard.
	w.refuses = nil
	w.looks(f, copiesPath, "1 of 1 have 2", "A~2")
}

// WHAT THE STREAM'S LEADER HAS ISN'T WHAT EACH OF ITS SERVERS HAS: one that lost its room just then has refused it, and one that was away
// may once it is back. So a setting is there once each that runs has it, and is no longer where one hasn't, whoever says what is missing.
// What one refused is written again as it has the room, and no more than once a minute.
//
// Mutations: go by the leader alone; say the leader's word for what the streams have; write again at once, never, or at every look; take one
// that hasn't opened its copy for one that has it, or leave it among the copies there are; forget what it had when nobody says
// anything; have an age wait for a copy that is still being filled.
func TestASettingIsThereOnceEachServerHasIt(t *testing.T) {
	t.Parallel()
	const (
		cant  = `0 of 1 have 24: "E" can't keep 1 hour of events: `
		more  = "give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"
		short = " may store 1 B, less than the 2 B that its streams may take together: " + more
	)
	w := streamsOf(t, map[string]uint64{"E": 10})
	w.has("E", 3)
	f, e := w.holder("node-a"), w.streams["E"]
	w.wants(`{"stream":{"event_retention_hours":1}}`)
	w.promised, w.room = map[string]int64{"node-b": 2}, map[string]int64{"node-b": 2}
	w.refuses = func(string) error { w.room["node-b"] = 1; return nil } // It is back with less room just then.
	w.looks(f, agePath, cant+"the broker may store less than its streams could then take together: "+more, "E=1h0m0s")
	w.refuses = nil
	if next := w.looks(f, agePath, cant+"node-b"+short); next != fleetSettingsLook {
		t.Errorf("it looks again after %s for what a server refused, want %s", next, fleetSettingsLook)
	}
	w.silent = []string{"node-b"}
	w.looks(f, agePath, cant+"node-b hasn't said how much room it has")
	w.silent, w.promised["node-b"] = nil, 1
	w.looks(f, agePath, "0 of 1 have 24", "E=1h0m0s")
	w.looks(f, agePath, "1 of 1 have 1")
	e.ages["node-b"], e.holds["node-c"] = 24*time.Hour, 5
	w.looks(f, agePath, `0 of 1 have 24: node-b hasn't taken that yet for its copy of "E"`)
	w.unsaid, e.holds["node-c"] = errStoreDown, e.Last
	w.looks(f, agePath, "0 of 1 have 24: the broker's servers don't say what they hold: "+errStoreDown.Error())
	w.unsaid = nil
	w.now = w.now.Add(fleetSettingsQuiet)
	w.looks(f, agePath, "0 of 1 have 24", "E=1h0m0s")
	w.looks(f, agePath, "1 of 1 have 1")

	e.closed, w.promised["node-b"] = []string{"node-b"}, 2
	w.wants(`{"stream":{"event_retention_hours":1,"replicas":3}}`)
	w.looks(f, agePath, `0 of 1 have 1: node-b hasn't opened its copy of "E": it`+short)
	w.looks(f, copiesPath, `0 of 1 have 2: node-b hasn't opened its copy of "E": it`+short)
	w.promised["node-b"] = 1
	w.looks(f, copiesPath, "0 of 1 have 2: node-b hasn't opened its copy of \"E\": restart it with `crewlet fleet restart node-b`")
	e.closed = nil
	w.looks(f, copiesPath, "1 of 1 have 3")
	w.looks(f, agePath, "1 of 1 have 1")
}

// BOTH ALARM PASSES SAY WHAT THE FLEET'S SETTINGS WAIT FOR: a data node's on its retention heartbeat, and any other's on its own
// loop, or whether somebody hears of it would turn on which node has the duty.
//
// Mutation: leave the settings out of either node's measures.
func TestBothAlarmPassesReadTheFleetsSettings(t *testing.T) {
	t.Parallel()
	e := &Engine{backends: &Backends{}}
	if e.ownMeasures().settings == nil {
		t.Error("a node without data says nothing of the fleet's settings")
	}
	read := false
	r := onDutysClock(&retention{settings: func(time.Time, *statelog.Reading) { read = true }})
	r.measures().read(t.Context(), &statelog.Reading{}, time.Now(), nil)
	if !read {
		t.Error("a data node's measures say nothing of the fleet's settings")
	}
}

// WHAT THE BROKER REFUSES FOR ONE STREAM HOLDS NO OTHER UP, is said in words that stay the same while it stays refused, and is asked
// for again. A write that nobody answers ends the look: the next would wait as long. THAT IS SAID TOO, or whoever asked would be told
// that no node took it up.
//
// Mutations: stop at the first that is refused; say the one that happened to be asked for first; go on past a broker that
// doesn't answer; take that for a refusal, or keep it to this node's log; keep what it waited for once it is done.
func TestARefusedCopyHoldsNoOtherUp(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 30, "B": 20, "C": 10})
	f := w.holder("node-a")
	full := &natsjs.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, insufficient storage"}
	w.refuses = func(stream string) error {
		if stream == "B" {
			return nil
		}
		return full
	}
	w.wants(`{"stream":{"replicas":3}}`)
	w.looks(f, copiesPath, "0 of 3 have 1", "B=3")
	w.made("B")
	const refused = `1 of 3 have 1: "A" and 1 more can't keep 3 copies: too few of the broker's servers run or have the room ` +
		"(no suitable peers for placement, insufficient storage)"
	if next := w.looks(f, copiesPath, refused, "B~3"); next != fleetSettingsLook {
		t.Errorf("it asks again after %s for what was refused, want %s", next, fleetSettingsLook)
	}
	w.streams["A"].Bytes = 1 // The smallest now.
	w.looks(f, copiesPath, refused)

	asked := 0
	w.refuses = func(string) error {
		asked++
		return context.DeadlineExceeded
	}
	if next, err := f.look(t.Context()); !errors.Is(err, context.DeadlineExceeded) || asked != 1 || next != fleetSettingsLook {
		t.Errorf("a broker that doesn't answer is asked for %d streams, and the look ends with %v and the next after %s", asked, err, next)
	}
	if got, want := w.stands(copiesPath), "1 of 3 have 1: the broker gives no answer: jetstream: write A: context deadline exceeded"; got != want {
		t.Errorf("and it stands at %q, want %q", got, want)
	}
	w.refuses = nil
	w.looks(f, copiesPath, "1 of 3 have 1", "A=3")
	w.made("A")
	w.looks(f, copiesPath, "2 of 3 have 1", "A~3", "C=3")
	w.refuses = func(string) error { return context.DeadlineExceeded }
	w.made("C")
	if _, err := f.look(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a broker that doesn't take the copies for whole ends the look with %v", err)
	}
	w.refuses = nil
	w.looks(f, copiesPath, "3 of 3 have 3", "C~3")
}

// A STREAM WHOSE COPY IS TAKEN ANEW IS LEFT UNTIL IT IS THERE, which is no failure: the look goes on with the others, counts their copies,
// says of none that it can't be changed, and the next one writes what this one couldn't.
//
// Mutations: end the look with it, where copies are asked for or where they count; or take it for a refusal of the broker's.
func TestAStreamWhoseCopyIsTakenAnewIsLeftForNow(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
	f := w.holder("node-a")
	anew := func(marked string) func(string) error {
		return func(stream string) error {
			if stream == marked {
				return jetstream.ErrCopyTakenAnew
			}
			return nil
		}
	}
	w.wants(`{"stream":{"replicas":3}}`)
	w.refuses = anew("A")
	w.looks(f, copiesPath, "0 of 2 have 1", "B=3")
	w.refuses = nil
	w.made("B")
	w.looks(f, copiesPath, "1 of 2 have 1", "B~3", "A=3")
	w.made("A")
	w.refuses = anew("A")
	w.looks(f, copiesPath, "1 of 2 have 1")
	w.refuses = nil
	w.looks(f, copiesPath, "2 of 2 have 3", "A~3")
}

// A MARK THAT NOBODY LIFTS KEEPS A SETTING OUT FOR A MINUTE AND NO LONGER, counted from the first look that saw it, whatever was
// asked for then. After that all of them go through at once, and what isn't about the copies leaves the mark to the stream's leader.
// Another number of copies replaces it, and is written again where the leader has put the old one back meanwhile.
//
// Mutations: refuse for as long as the mark stands; count from when a setting is asked for, or from the last look; keep the time over
// a look without the mark; or have only one setting through.
func TestAMarkThatNobodyLiftsKeepsASettingOutForAMinute(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"E": 10})
	w.has("E", 3)
	f, e := w.holder("node-a"), w.streams["E"]
	mark := func(on bool) { e.Refilling, e.Moving = on, on }
	mark(true)
	w.looks(f, agePath, "1 of 1 have 24")
	w.wants(`{"stream":{"event_retention_hours":48}}`)
	w.now = w.now.Add(58 * time.Second)
	w.looks(f, agePath, "0 of 1 have 24")
	w.looks(f, agePath, "0 of 1 have 24", "E=48h0m0s")
	if !e.Refilling {
		t.Error("another age takes the mark off")
	}

	mark(false)
	w.looks(f, agePath, "1 of 1 have 48")
	mark(true) // Another refill's.
	w.wants(`{"stream":{"replicas":1,"event_retention_hours":72}}`)
	w.looks(f, agePath, "0 of 1 have 48")
	w.now = w.now.Add(58 * time.Second)
	w.looks(f, agePath, "0 of 1 have 48")
	w.looks(f, copiesPath, "0 of 1 have 3", "E=1", "E=72h0m0s")
	if e.Refilling {
		t.Error("another number of copies leaves the mark of the old one")
	}

	e.Copies, e.Sure = 3, 3 // The leader read it before that write, and puts the old number back.
	w.looks(f, copiesPath, "0 of 1 have 3", "E=1")
	w.made("E")
	w.looks(f, copiesPath, "1 of 1 have 1")
}

// A SMALLER SIZE AND A COPY THAT HOLDS ALL GET PAST SUCH A MARK TOO, a minute after it was first seen: that size may be just what makes
// the room which the mark waits for, and the copy counts whatever becomes of another one. Neither takes the mark off.
//
// Mutations: hold the size to the mark for good; hold there how many copies count.
func TestASmallerSizeGetsPastAMarkThatNobodyLifts(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	w := streamsOf(t, map[string]uint64{trackerLog: 100})
	w.has(trackerLog, 3)
	log := w.streams[trackerLog]
	log.MaxBytes, log.Sure, log.Refilling, log.Moving = 4*gib, 2, true, true
	f := w.holder("node-a")
	w.wants(sizeAt(trackerSize, 2*gib))
	waits := fmt.Sprintf("0 of 1 have %d", 4*gib)
	w.looks(f, trackerSize, waits)
	w.now = w.now.Add(58 * time.Second)
	w.looks(f, trackerSize, waits)
	w.looks(f, trackerSize, waits, trackerLog+"~3", fmt.Sprintf("%s=%d", trackerLog, 2*gib))
	w.looks(f, trackerSize, fmt.Sprintf("1 of 1 have %d", 2*gib))
	if !log.Refilling {
		t.Error("another size, or a copy that counts, takes the mark off")
	}
}

// WHAT CAN'T BE CARRIED OUT FOR WANT OF THE STREAMS IS TAKEN UP ALL THE SAME: a broker that nobody leads doesn't say which there are, and
// the record says so, with since when, or no alarm would ever go by it. What had been met before stays met.
//
// Mutations: keep it to this node's log; begin the time anew at each look; take back what the streams had; say that something waits
// where nobody set anything.
func TestAFleetWhoseStreamsNobodyListsIsSaid(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
	w.has("B", 2)
	f := w.holder("node-a")
	unlisted := func(stands string) {
		t.Helper()
		if next, err := f.look(t.Context()); !errors.Is(err, w.unlisted) || next != fleetSettingsLook {
			t.Errorf("the look ends with %v, and the next is after %s", err, next)
		}
		if got := w.stands(copiesPath); got != stands {
			t.Errorf("it stands at %q, want %q", got, stands)
		}
	}
	w.looks(f, copiesPath, "1 of 2 have 1")
	w.unlisted = errors.New("no metadata leader")
	unlisted("1 of 2 have 1")
	w.wants(`{"stream":{"replicas":3}}`)
	const unknown = "0 of 2 have 1: the broker doesn't say which streams there are: no metadata leader"
	unlisted(unknown)
	since := w.state()
	w.now = w.now.Add(time.Hour)
	unlisted(unknown)
	if again := w.state(); again.Of != since.Of || again.Version != since.Version || !again.Settings[copiesPath].Since.Equal(since.Settings[copiesPath].Since) {
		t.Errorf("an hour later the record is %+v, want it to stay %+v", again, since)
	}
	var raised statelog.Reading
	f.raises.read(&config.Bootstrap{}, nil, w.now, fixedAt(w.now), &raised)
	if len(raised.FleetSettingsWaiting) != 1 || raised.FleetSettingsWaiting[0].For != time.Hour {
		t.Errorf("the holder raises %+v, want what waited for an hour", raised.FleetSettingsWaiting)
	}
	w.unlisted = nil
	w.looks(f, copiesPath, "0 of 2 have 1", "A=3")
	w.made("A")
	w.looks(f, copiesPath, "1 of 2 have 2", "A~3", "B=3")
	w.made("B")
	w.looks(f, copiesPath, "2 of 2 have 3", "B~3")
	w.unlisted = errors.New("no metadata leader")
	unlisted("2 of 2 have 3")
}

// THE EVENTS' AGE IS WRITTEN TO ALL WHO GO BY IT AT ONCE, to nobody else, and again where somebody else changed it since.
//
// It waits for no stream that keeps something else, whether or not that can be read, nor for copies that are on their way.
//
// Mutations: write one stream a look; write every stream's age; go by what was written before in place of what the streams
// have; look again only half a minute later; name a stream among what it waits for that it isn't about; count one only once
// its copies are there.
func TestTheEventsAgeIsKept(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"E1": 30, "E2": 20, "OTHER": 10})
	f := w.holder("node-a")
	w.wants(`{"stream":{"event_retention_hours":0.7}}`)
	if next := w.looks(f, agePath, "0 of 2 have 24", "E1=42m0s", "E2=42m0s"); next != fleetSettingsStep {
		t.Errorf("it looks whether they have it after %s, want %s", next, fleetSettingsStep)
	}
	w.looks(f, agePath, "2 of 2 have 0.7")
	w.streams["E2"].Age = time.Hour
	w.looks(f, agePath, "1 of 2 have 1", "E2=42m0s")
	w.looks(f, agePath, "2 of 2 have 0.7")
	w.streams["E2"].Unread, w.streams["OTHER"].Unread = errors.New("no leader"), errors.New("no leader")
	w.streams["E1"].Moving = true
	w.wants(`{"stream":{"event_retention_hours":1}}`)
	w.looks(f, agePath, "0 of 2 have 0.7", "E1=1h0m0s")
	w.looks(f, agePath, `1 of 2 have 0.7: "E2" can't be read: its servers may be away`)
}

// WHERE NOBODY SET ANYTHING NOTHING IS WRITTEN, whatever the streams have, and the record says what that is: of copies the
// fewest that a stream has, and how many have no more.
//
// Mutations: write what this node's file says; tell the most that any has; count every stream as having it; set the fleet to what the streams
// have though each has its servers.
func TestWhatNobodySetIsOnlyTold(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 30, "B": 20, "E": 10})
	w.has("B", 3)
	w.down = []string{"node-c"}
	f := w.holder("node-a")
	if next := w.looks(f, copiesPath, "2 of 3 have 1"); next != fleetSettingsLook {
		t.Errorf("it looks again after %s, want %s", next, fleetSettingsLook)
	}
	w.looks(f, agePath, "1 of 1 have 24")
	if set, by := w.set(); set != "" || by != "" {
		t.Errorf("the fleet is set to %s by %s, want nothing", set, by)
	}
}

// A SERVER THAT RESTARTS TAKES NOTHING BACK of what the fleet has come to: a stream that doesn't answer is as it last was, and only
// one that wasn't there yet is said to be waited for.
//
// Mutations: count a stream that doesn't answer as one that hasn't got it; write to it; forget what it was, or that it was
// changing.
func TestAStreamThatDoesNotAnswerIsAsItLastWas(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
	f := w.holder("node-a")
	w.wants(`{"stream":{"replicas":3}}`)
	w.looks(f, copiesPath, "0 of 2 have 1", "A=3")
	silent := errors.New("no leader")
	w.streams["B"].Unread = silent
	w.looks(f, copiesPath, "0 of 2 have 1")
	w.made("A")
	w.streams["A"].Unread = silent
	w.looks(f, copiesPath, "0 of 2 have 1")
	w.now = w.now.Add(fleetSettingsQuiet)
	w.looks(f, copiesPath, `0 of 2 have 1: "A" and 1 more can't be read: their servers may be away`)
	w.streams["A"].Unread = nil
	w.looks(f, copiesPath, `1 of 2 have 1: "B" can't be read: its servers may be away`, "A~3")
	w.streams["B"].Unread = nil
	w.looks(f, copiesPath, "1 of 2 have 1", "B=3")
	w.made("B")
	w.looks(f, copiesPath, "2 of 2 have 3", "B~3")
	w.streams["B"].Unread = silent
	w.looks(f, copiesPath, "2 of 2 have 3")
}

// NO STREAM WAITS FOR ONE THAT CAN'T GO ON, and it is said why that one can't. Copies on a member that went away while they were made
// come once it is back: the others get theirs meanwhile. So do they once one has come no nearer for a minute, as where its server no longer
// writes its copy, and not before: a stream that has only just begun to say nothing may be holding an election.
//
// Mutations: hold the others up for as long as the broker is at it, or as one says nothing; go on past one at the first look
// that it doesn't answer, or that its copy comes no nearer; say of a copy that nobody writes that it is on its way.
func TestNoStreamWaitsForOneThatCannotGoOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stops func(*fleetOfStreams)
		holds bool
		waits string
	}{
		"its server went away": {func(w *fleetOfStreams) { w.down = []string{"node-b"} }, false,
			"node-b is away, and gets its 1 copy once it is back"},
		"it says nothing": {func(w *fleetOfStreams) { w.streams["A"].Unread = errors.New("no leader") }, true,
			`"A" can't be read: its servers may be away`},
		"its server no longer writes its copy": {func(w *fleetOfStreams) {
			w.made("A", "node-b")
			w.streams["A"].stopped, w.streams["A"].believed = []string{"node-b"}, map[string]uint64{"node-b": 100}
		}, true, "node-b no longer writes its copy of \"A\": restart it with `crewlet fleet restart node-b`"},
		"its copy comes no nearer": {func(w *fleetOfStreams) { w.streams["A"].holds["node-b"] = 10 }, true, `node-b isn't catching up with "A"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
			f := w.holder("node-a")
			w.wants(`{"stream":{"replicas":2}}`)
			w.looks(f, copiesPath, "0 of 2 have 1", "A=2")
			tc.stops(w)
			if tc.holds {
				if next := w.looks(f, copiesPath, "0 of 2 have 1"); next != fleetSettingsStep {
					t.Errorf("it looks again after %s, want %s", next, fleetSettingsStep)
				}
				w.now = w.now.Add(fleetSettingsQuiet)
			}
			w.looks(f, copiesPath, "0 of 2 have 1", "B=2")
			w.streams["B"].on = []string{"node-a", "node-c"}
			w.made("B")
			if next := w.looks(f, copiesPath, "1 of 2 have 1: "+tc.waits, "B~2"); next != fleetSettingsLook {
				t.Errorf("it looks again after %s with nothing on its way, want %s", next, fleetSettingsLook)
			}
			w.streams["A"].Unread, w.streams["A"].stopped, w.down = nil, nil, nil
			w.made("A")
			w.looks(f, copiesPath, "2 of 2 have 2", "A~2")
		})
	}
}

// A COPY THAT TAKES LONG IS NOT STUCK: while it comes nearer, though by a little at a time, the others wait for it, nobody is told that anything
// is wanting, and no alarm goes by how long it has taken. One that keeps up with a stream in use comes no nearer by that.
//
// Mutations: go by when it was begun; take every change of what it lacks for progress; have the record move at every look.
func TestASlowCopyIsNotAStuckOne(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
	f := w.holder("node-a")
	w.wants(`{"stream":{"replicas":2}}`)
	w.looks(f, copiesPath, "0 of 2 have 1", "A=2")
	a, first := w.streams["A"], w.state().Version
	const looks = 90
	for range looks {
		w.now = w.now.Add(fleetSettingsQuiet/2 - time.Second)
		a.holds["node-b"]++
		if next := w.looks(f, copiesPath, "0 of 2 have 1"); next != fleetSettingsStep {
			t.Fatalf("it looks again after %s, want %s", next, fleetSettingsStep)
		}
	}
	s := w.state()
	late := s.Settings[copiesPath].Since.Before(w.now.Add(-fleetSettingsQuiet)) //fixedwait:stated The case sets the holder's clock.
	if late || s.Version > first+looks/2+1 {
		t.Errorf("after %d looks the record was written %d times and counts from %s, now %s", looks, s.Version-first, s.Settings[copiesPath].Since, w.now)
	}
	for i, writes := range [][]string{nil, nil, {"B=2"}} { // It lacks ten as before, then twelve, then ten again.
		w.now = w.now.Add(fleetSettingsQuiet/3 - time.Second)
		a.holds["node-b"] = a.Last - 10 - uint64(i%2)*2
		w.looks(f, copiesPath, "0 of 2 have 1", writes...)
	}
}

// ANOTHER NODE GOES ON WHERE THE ONE BEFORE IT ENDED, with nothing but what the streams and the record say, and counts no copy as
// there that isn't whole: not one that it sees lacking, and not one whose member is away and so says nothing. That it is another who
// looks brings nothing nearer. One that no longer holds the duty writes nothing.
//
// Mutations: start with a stream while the last one's copy lacks something; count that one as done, or the one that is away;
// take the first look for progress; write without the duty.
func TestAnotherHolderGoesOnFromWhatTheStreamsSay(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
	w.wants(`{"stream":{"replicas":3}}`)
	before := w.holder("node-a")
	w.looks(before, copiesPath, "0 of 2 have 1", "A=3")
	w.made("A", "node-c")
	w.held = false
	before.claimed = time.Time{} // Its claim is as old as a look.
	w.looks(before, copiesPath, "0 of 2 have 1")
	w.held = true
	next := w.holder("node-b")
	w.looks(next, copiesPath, "0 of 2 have 1", "A~2")
	w.made("A")
	w.looks(next, copiesPath, "1 of 2 have 1", "A~3", "B=3")
	w.down = []string{"node-c"}
	w.made("B")
	const away = "1 of 2 have 2: node-c is away, and gets its 1 copy once it is back"
	w.looks(next, copiesPath, away, "B~2")
	since := w.state().Settings[copiesPath].Since
	for range 3 {
		w.now = w.now.Add(2 * fleetSettingsQuiet)
		w.looks(w.holder("node-a"), copiesPath, away)
	}
	if again := w.state().Settings[copiesPath].Since; !again.Equal(since) {
		t.Errorf("three others looked, and it counts from %s, want when it last came nearer, %s", again, since)
	}
}

// THE RECORD IS WRITTEN WHERE IT WOULD SAY SOMETHING ELSE, and since when nothing has come nearer is what an alarm goes by: another
// stream that has it begins that anew, and so does another setting, but not another look.
//
// Mutations: write at each look; take the clock back at each look; keep it past a stream that came to have it; have it stand
// once all of them have it.
func TestSinceIsWhenItLastCameNearer(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10, "B": 20})
	f := w.holder("node-a")
	w.wants(`{"stream":{"replicas":3}}`)
	w.looks(f, copiesPath, "0 of 2 have 1", "A=3")
	asked := w.state()
	if since := asked.Settings[copiesPath].Since; !since.Equal(w.now) {
		t.Errorf("it counts from %s, want when it was asked for, %s", since, w.now)
	}
	w.looks(f, copiesPath, "0 of 2 have 1")
	if again := w.state(); again.Version != asked.Version {
		t.Errorf("a look that found nothing else wrote %+v over %+v", again, asked)
	}
	w.made("A")
	w.looks(f, copiesPath, "1 of 2 have 1", "A~3", "B=3")
	if since := w.state().Settings[copiesPath].Since; !since.Equal(w.now) {
		t.Errorf("with another stream there it counts from %s, want %s", since, w.now)
	}
	nearer := w.now
	w.looks(f, copiesPath, "1 of 2 have 1")
	w.wants(`{"stream":{"replicas":3,"event_retention_hours":48}}`)
	w.looks(f, copiesPath, "1 of 2 have 1")
	if since := w.state().Settings[copiesPath].Since; !since.After(nearer) { //fixedwait:stated The case sets both.
		t.Errorf("after another change it counts from %s, before it", since)
	}
	w.made("B")
	w.looks(f, copiesPath, "2 of 2 have 3", "B~3")
	if since := w.state().Settings[copiesPath].Since; !since.IsZero() {
		t.Errorf("with nothing left to come it counts from %s", since)
	}
}

// WHAT A NODE RAISES OF THEM: the one that brings them about, what some streams don't come to have; every node, what its own
// file asks for and nobody set for the fleet, unless the streams have it, or more copies than that. Nothing is raised of a log
// that is made smaller once it holds less: that needs nobody.
//
// Mutations: have every node raise what the fleet waits for; raise for a file that says nothing, for one that the fleet's
// setting has overruled, or for more copies than it asks for; raise nothing for another age, or another size; raise what comes
// by itself.
func TestWhatANodeRaisesOfTheFleetsSettings(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	at := func(copies, age string) coord.FleetSettingsState {
		return coord.FleetSettingsState{Settings: map[string]coord.FleetSettingState{
			copiesPath: {Is: json.RawMessage(copies), Streams: 48, Done: 12, Since: now.Add(-time.Hour), Waits: "node-c is away"},
			agePath:    {Is: json.RawMessage(age), Streams: 4, Done: 4}}}
	}
	file := func(copies int, hours float64) *config.Bootstrap {
		return &config.Bootstrap{Stream: config.Stream{Replicas: copies, EventRetentionHours: hours}}
	}
	waits := []statelog.FleetSettingWaits{{Path: copiesPath, Want: "3 copies", Streams: 48, Done: 12, For: time.Hour,
		Waits: "node-c is away"}}
	for name, tc := range map[string]struct {
		own, want *config.Bootstrap
		is        coord.FleetSettingsState
		held      bool
		waits     []statelog.FleetSettingWaits
		notSet    []statelog.FleetSettingNotSet
	}{
		"the holder of one that waits":   {own: file(3, 0), want: file(3, 0), is: at("1", "24"), held: true, waits: waits},
		"another node":                   {own: file(5, 0), want: file(3, 0), is: at("1", "24")},
		"a file that says nothing":       {own: file(0, 0), want: file(0, 0), is: at("1", "24"), held: true},
		"a file that says what is there": {own: file(1, 24), want: file(0, 0), is: at("1", "24")},
		"a file with fewer copies":       {own: file(1, 0), want: file(0, 0), is: at("3", "24")},
		"a file that asks for more": {own: file(3, 0.7), want: file(0, 0), is: at("1", "24"), notSet: []statelog.FleetSettingNotSet{
			{Path: copiesPath, File: "3 copies", Has: "1 copy", With: 12, Streams: 48, Set: copiesPath + "=3"},
			{Path: agePath, File: "0.7 hours of events", Has: "24 hours of events", With: 4, Streams: 4, Set: agePath + "=0.7"}}},
		"a file with another size": {own: &config.Bootstrap{Stream: config.Stream{TrackerLogMaxBytes: 2 * gib}}, want: file(0, 0),
			is: coord.FleetSettingsState{Settings: map[string]coord.FleetSettingState{
				trackerSize: {Is: json.RawMessage("4294967296"), Streams: 1, Done: 1}}},
			notSet: []statelog.FleetSettingNotSet{{Path: trackerSize, File: "2 GiB", Has: "4 GiB", With: 1, Streams: 1,
				Set: trackerSize + "=2GiB"}}},
		"a file with a size to the byte": {own: &config.Bootstrap{Stream: config.Stream{TrackerLogMaxBytes: 2*gib + 1}}, want: file(0, 0),
			is: coord.FleetSettingsState{Settings: map[string]coord.FleetSettingState{
				trackerSize: {Is: json.RawMessage("4294967296"), Streams: 1, Done: 1}}},
			notSet: []statelog.FleetSettingNotSet{{Path: trackerSize, File: "2.0 GiB", Has: "4 GiB", With: 1, Streams: 1,
				Set: trackerSize + "=2147483649"}}},
		"a log that holds too much": {own: file(0, 0), held: true,
			want: &config.Bootstrap{Stream: config.Stream{TrackerLogMaxBytes: 2 * gib}},
			is: coord.FleetSettingsState{Settings: map[string]coord.FleetSettingState{
				trackerSize: {Is: json.RawMessage("4294967296"), Streams: 1, Since: now.Add(-time.Hour), HoldsMore: true}}}},
		"nobody has looked yet": {own: file(3, 0), want: file(0, 0)},
		"before the first look": {own: file(3, 0), is: at("1", "24")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var r fleetSettingsRaises
			r.saw(fleetWanted{over: tc.want}, tc.is, tc.held)
			var out statelog.Reading
			r.read(tc.own, nil, now, fixedAt(now), &out)
			if !slices.Equal(out.FleetSettingsWaiting, tc.waits) || !slices.Equal(out.FleetSettingsNotSet, tc.notSet) {
				t.Errorf("it raises %+v and %+v, want %+v and %+v", out.FleetSettingsWaiting, out.FleetSettingsNotSet, tc.waits, tc.notSet)
			}
		})
	}
	e := &Engine{backends: &Backends{}, boot: file(3, 0)}
	e.fleetSettingsRaised.saw(fleetWanted{over: file(0, 0)}, at("1", "24"), false)
	var out statelog.Reading
	e.ownMeasures().read(t.Context(), &out, now, nil)
	if len(out.FleetSettingsNotSet) != 1 {
		t.Errorf("a node without data raises %+v of its own file", out.FleetSettingsNotSet)
	}
}

// A SETTING STILL WAITS WHILE NOBODY CAN TELL WHOSE THE DUTY IS: its holder raises it until it hears that the duty is another's.
//
// Mutation: take a claim that failed for one that somebody else has.
func TestASettingWaitsWhileTheDutyCannotBeClaimed(t *testing.T) {
	t.Parallel()
	w := streamsOf(t, map[string]uint64{"A": 10})
	w.wants(`{"stream":{"replicas":3}}`)
	f := w.holder("node-a")
	for _, step := range []struct {
		name      string
		held      bool
		unclaimed error
		waits     bool
	}{
		{"its holder", true, nil, true},
		{"the leases are silent", false, errStoreDown, true},
		{"another has it", false, nil, false},
		{"another had it, and the leases are silent", false, errStoreDown, false},
	} {
		w.held, w.unclaimed, f.claimed = step.held, step.unclaimed, time.Time{}
		if _, err := f.look(t.Context()); !errors.Is(err, step.unclaimed) {
			t.Fatalf("%s: the look answers %v, want %v", step.name, err, step.unclaimed)
		}
		var out statelog.Reading
		f.raises.read(&config.Bootstrap{}, nil, w.now, fixedAt(w.now), &out)
		if got := len(out.FleetSettingsWaiting) > 0; got != step.waits {
			t.Errorf("%s: a setting waits %v, want %v", step.name, got, step.waits)
		}
	}
}

// EVERY SETTING THAT THE WHOLE FLEET HAS ONE VALUE OF IS BROUGHT ABOUT, and nothing else is: one that a person could set and no
// node carried out would be a promise. Those that say where the files are another duty goes by
// ([TestEverySettingOfWhereTheFilesAreIsGoneBy]).
//
// Mutations: take a row out of the table, or a setting out of config's list; leave a change of one unjudged.
func TestEverySettingOfTheFleetIsBroughtAbout(t *testing.T) {
	t.Parallel()
	var want, got []string
	for _, s := range config.Settings() {
		if config.RuleOf(s.Path).Class == config.SettingFleet && !config.OfFiles(s.Path) {
			want = append(want, s.Path)
		}
	}
	for _, s := range fleetSettingTable() {
		got = append(got, s.path)
		if s.judge == nil {
			t.Errorf("nobody judges a change of %s", s.path)
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("the duty brings %q about, want %q", got, want)
	}
}

// A CHANGE IS CARRIED OUT AS IT IS MADE, by a node that runs workers, until it is stopped: nobody waits for the next look. A node
// that runs none writes nothing, and knows all the same what the fleet has set, its queue as well.
//
// Mutations: leave the watch out; look on nodes that run workers alone; tell the queue of the duty's holder alone, or none; go on
// after the stop.
func TestAChangeOfTheFleetsSettingsIsCarriedOutAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := streamsOf(t, map[string]uint64{"E": 10})
		told := func(copies int64, nodes ...*Engine) {
			t.Helper()
			for _, e := range nodes {
				if got := e.backends.Queue.(*toldQueue).copies.Load(); got != copies {
					t.Errorf("a node's queue was told of %d copies, want %d", got, copies)
				}
			}
		}
		start := func(roles placement.RoleSet) *Engine {
			q := &toldQueue{fleetOfStreams: w}
			q.copies.Store(-1)
			e := &Engine{id: "node-a", backends: &Backends{Queue: q, Fleet: w.records},
				boot: &config.Bootstrap{Stream: config.Stream{Replicas: 3}}}
			e.profile.Roles, e.profile.Broker = roles, placement.BrokerClient // Somebody else's broker, whose servers nobody asks.
			e.startFleetSettings(t.Context())
			synctest.Wait()
			return e
		}
		seats := start(placement.Roles(placement.RoleSeats))
		w.wants(`{"stream":{"event_retention_hours":48}}`)
		time.Sleep(2 * fleetSettingsLook)
		synctest.Wait()
		if len(w.wrote) > 0 {
			t.Fatalf("a node that runs no workers wrote %q", w.wrote)
		}
		workers := start(placement.DefaultRoles())
		if want := []string{"E=48h0m0s"}; !slices.Equal(w.wrote, want) {
			t.Fatalf("as it starts it writes %q, want %q", w.wrote, want)
		}
		time.Sleep(fleetSettingsLook + fleetSettingsLook/2) // Halfway to the next look.
		w.wants(`{"stream":{"event_retention_hours":72}}`)
		synctest.Wait()
		if want := []string{"E=48h0m0s", "E=72h0m0s"}; !slices.Equal(w.wrote, want) {
			t.Errorf("a change has it write %q, want %q at once", w.wrote, want)
		}
		told(0, seats, workers)
		var raised statelog.Reading
		seats.fleetSettingsReading(time.Now(), &raised)
		if len(raised.FleetSettingsNotSet) != 1 {
			t.Errorf("a node that runs no workers raises %+v of its file, which asks for 3 copies", raised.FleetSettingsNotSet)
		}
		w.wants(`{"stream":{"replicas":1}}`)
		synctest.Wait()
		told(1, seats, workers)
		raised = statelog.Reading{}
		seats.fleetSettingsReading(time.Now(), &raised)
		if len(raised.FleetSettingsNotSet) > 0 {
			t.Errorf("it raises %+v once somebody set it for the fleet", raised.FleetSettingsNotSet)
		}
		for _, e := range []*Engine{seats, workers} {
			e.stopFleetSettings()
		}
		wrote := len(w.wrote)
		w.wants(`{"stream":{"event_retention_hours":24}}`)
		time.Sleep(2 * fleetSettingsLook)
		if len(w.wrote) > wrote {
			t.Errorf("after the stop it writes %q", w.wrote[wrote:])
		}
	})
}
