package jetstream

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// fleetStream is what [Queue.FleetStreams] has of the stream called name.
func fleetStream(t *testing.T, q *Queue, name string) FleetStream {
	t.Helper()
	all, err := q.FleetStreams(t.Context())
	if err != nil {
		t.Fatalf("read the fleet's streams: %v", err)
	}
	i := slices.IndexFunc(all, func(s FleetStream) bool { return s.Name == name })
	if i < 0 {
		t.Fatalf("%s isn't among the fleet's streams: %+v", name, all)
	}
	return all[i]
}

// configOf is the configuration that the stream called name has.
func configOf(t *testing.T, q *Queue, name string) jetstream.StreamConfig {
	t.Helper()
	info, err := jsprovision.LookupStream(t.Context(), q.js, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return info.Config
}

// THE FLEET'S STREAMS ARE THE ENGINE'S OWN, each as it is and in the order of their names: what somebody else keeps on the
// same broker is none of them, and those that keep the company's events are told from the rest.
//
// Mutations: list every stream there is; take the events' streams by a list of names that lacks one; leave the order to
// the broker.
func TestTheFleetsStreamsAreItsOwn(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	for _, name := range []string{"OTHERS", "KV_others", "CREWLETS"} {
		if _, err := q.js.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, MaxBytes: 1 << 20,
			Subjects: []string{"others." + name}}); err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
	}
	if _, err := q.js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "crewlet_probe", MaxBytes: 1 << 20}); err != nil {
		t.Fatalf("make a bucket: %v", err)
	}
	all, err := q.FleetStreams(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var names, events []string
	for _, s := range all {
		names = append(names, s.Name)
		if s.Events {
			events = append(events, s.Name)
		}
		if s.Unread != nil || s.Copies != 1 || s.Sure != 1 || s.Placed != 1 || s.Has != 1 || s.Full != 1 || s.Moving || s.Filling() ||
			len(s.On) > 1 || len(s.Behind)+len(s.Away) > 0 || s.MaxBytes != uint64(max(configOf(t, q, s.Name).MaxBytes, 0)) {
			t.Errorf("one server's only copy of %s is told as %+v", s.Name, s)
		}
		if want := configOf(t, q, s.Name).MaxAge; s.Age != want {
			t.Errorf("%s keeps what it holds for %s, told as %s", s.Name, want, s.Age)
		}
	}
	if !slices.IsSorted(names) || !slices.Contains(names, "KV_crewlet_probe") || slices.ContainsFunc(names, func(name string) bool {
		return !OwnStream(name)
	}) {
		t.Errorf("the fleet's streams are %q", names)
	}
	if want := []string{"CREWLET_CUSTODY", "CREWLET_DLQ", "CREWLET_EVENTS", "CREWLET_FAILED"}; !slices.Equal(events, want) {
		t.Errorf("the company's events are kept in %q, want %q", events, want)
	}
}

// AN AGE CHANGES ON ITS OWN: everything else that the stream has stays, whoever set it, and what this node's own settings
// say of the stream isn't asked.
//
// Mutations: write the stream's configuration as this node would make it; leave the metadata out.
func TestAStreamsAgeChangesAlone(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	const name = "CREWLET_DLQ"
	cfg := configOf(t, q, name)
	cfg.MaxBytes, cfg.Metadata = 12<<20, map[string]string{"crewlet.said": "by somebody"}
	if _, err := q.js.UpdateStream(t.Context(), cfg); err != nil { // What a stream may have that no node's settings say.
		t.Fatalf("stage what somebody else set: %v", err)
	}
	want := configOf(t, q, name)
	if err := q.SetStreamAge(t.Context(), name, 3*time.Hour); err != nil {
		t.Fatal(err)
	}
	want.MaxAge = 3 * time.Hour
	if got := configOf(t, q, name); !reflect.DeepEqual(got, want) {
		t.Errorf("the stream came to have %+v, want %+v", got, want)
	}
	if s := fleetStream(t, q, name); s.Age != 3*time.Hour || !s.Events {
		t.Errorf("the stream is told as %+v", s)
	}
}

// A STREAM THAT KEEPS ONE COPY FEWER FOR A MOMENT KEEPS ITS OWN NUMBER, and nobody else changes it: a member whose copy
// lacked something is joining its group anew, and another number set meanwhile would leave the mark behind and the
// stream short.
//
// Mutations: tell the lowered number for the stream's own, of the fleet's streams or of a member's; write the copies over
// it; drop the mark with another field.
func TestACopyThatIsTakenAnewIsLeftToItsMember(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	const name = "CREWLET_DLQ"
	cfg := configOf(t, q, name)
	if cfg.Metadata == nil {
		cfg.Metadata = map[string]string{}
	}
	cfg.Metadata[jsprovision.RefillCopies] = "3"
	if _, err := q.js.UpdateStream(t.Context(), cfg); err != nil {
		t.Fatalf("stage a copy taken anew: %v", err)
	}
	want := configOf(t, q, name)
	if s := fleetStream(t, q, name); s.Copies != 3 || !s.Moving {
		t.Errorf("a stream that goes back to three copies is told as %+v", s)
	}
	if held, err := (&Server{embedded: q.embedded}).HeldCopies(); err != nil || held[name] != 3 || held["CREWLET_EVENTS"] != 1 {
		t.Errorf("the member that has it tells its streams' copies as %v (%v), want 3 of it and 1 of the others", held, err)
	}
	if err := q.SetStreamCopies(t.Context(), name, 1); !errors.Is(err, ErrCopyTakenAnew) {
		t.Errorf("its copies are changed meanwhile: %v", err)
	}
	if got := configOf(t, q, name); !reflect.DeepEqual(got, want) {
		t.Errorf("the refused change made it %+v, want %+v", got, want)
	}
	if err := q.SetStreamAge(t.Context(), name, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	want.MaxAge = 2 * time.Hour
	if got := configOf(t, q, name); !reflect.DeepEqual(got, want) {
		t.Errorf("another field's change made it %+v, want %+v", got, want)
	}
}

// A COPY THAT IS STILL BEING MADE IS NONE YET, and one that is being given up proves nothing any more: what acknowledges a
// write is what counts, and the fleet is told how many copies there are, not how many there are to be. A member that is
// away is taken in all the same where enough others run, and has nothing yet. One that has joined holds everything only
// once its leader gives it nothing more, and who is to be given a copy is told from the moment that it was asked for.
//
// Mutations: count one that is pending, or lose it from those that have a member; go by those alone that joined already;
// count a member that is away as one that runs, or one that is behind as one that holds everything; have a write count for as
// many as were asked for, or for all that are still there; leave out who is to be given one, or name twice who has one already.
func TestACopyBeingMadeIsNoneYet(t *testing.T) {
	t.Parallel()
	peer := func(name string, change func(*jetstream.PeerInfo)) *jetstream.PeerInfo {
		p := &jetstream.PeerInfo{Name: name, Peer: raftpeer.IDOf(name)}
		change(p)
		return p
	}
	of := func(copies int, others ...*jetstream.PeerInfo) *jetstream.StreamInfo {
		return &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: "CREWLET_DLQ", Replicas: copies},
			Cluster: &jetstream.ClusterInfo{Leader: "a", Replicas: others}}
	}
	there := func(name string) *jetstream.PeerInfo {
		return peer(name, func(p *jetstream.PeerInfo) { p.Current = true })
	}
	made := func(name string) *jetstream.PeerInfo {
		return peer(name, func(p *jetstream.PeerInfo) { p.Pending, p.Lag = true, 7 })
	}
	filled := peer("c", func(p *jetstream.PeerInfo) { p.Lag = 5 })
	away := func(pending bool) *jetstream.PeerInfo {
		return peer("c", func(p *jetstream.PeerInfo) { p.Offline, p.Pending, p.Lag = true, pending, 9 })
	}
	asked := func(is *jetstream.StreamInfo, offline ...string) *jetstream.StreamInfo {
		is.Cluster.Desired = &jetstream.DesiredClusterInfo{}
		for _, name := range []string{"a", "b", "c"} {
			is.Cluster.Desired.Replicas = append(is.Cluster.Desired.Replicas,
				&jetstream.DesiredPeerInfo{Name: name, Peer: raftpeer.IDOf(name), Offline: slices.Contains(offline, name)})
		}
		return is
	}
	for name, tc := range map[string]struct {
		info                       *jetstream.StreamInfo
		placed, has, full, counted int
		behind, away               string
		lacks                      uint64
	}{
		"a server that has no peers":  {&jetstream.StreamInfo{Config: jetstream.StreamConfig{Replicas: 1}}, 1, 1, 1, 1, "", "", 0},
		"asked for a moment ago":      {asked(of(3)), 3, 1, 1, 1, "bc", "", 0},
		"asked for, and one is away":  {asked(of(3), "c"), 3, 1, 1, 1, "b", "c", 0},
		"asked for, and one has come": {asked(of(3, there("b"))), 3, 2, 2, 2, "c", "", 0},
		"two being made":              {of(3, made("b"), made("c")), 3, 1, 1, 1, "bc", "", 14},
		"one of them there":           {of(3, there("b"), made("c")), 3, 2, 2, 2, "c", "", 7},
		"one of them still filled":    {of(3, there("b"), filled), 3, 3, 2, 3, "c", "", 5},
		"all there, one away":         {of(3, there("b"), away(false)), 3, 3, 2, 3, "", "c", 0},
		"one away before its copy":    {of(3, there("b"), away(true)), 3, 2, 2, 2, "", "c", 0},
		"no member for the third":     {of(3, there("b")), 2, 2, 2, 2, "", "", 0},
		"two being given up":          {of(1, there("b"), there("c")), 3, 3, 3, 1, "", "", 0},
	} {
		got := fleetStreamOf(tc.info)
		if got.Placed != tc.placed || got.Has != tc.has || got.Full != tc.full || got.Lacks != tc.lacks ||
			strings.Join(got.Behind, "") != tc.behind || strings.Join(got.Away, "") != tc.away {
			t.Errorf("%s: it is told as %+v, want %d members, %d copies, %d of them full, %q behind by %d and %q away",
				name, got, tc.placed, tc.has, tc.full, tc.behind, tc.lacks, tc.away)
		}
		if members := slices.Compact(slices.Sorted(slices.Values(got.On))); len(members) != len(got.On) || tc.info.Cluster != nil && len(members) != tc.placed {
			t.Errorf("%s: it is on %q, want each of %d once", name, got.On, tc.placed)
		}
		if got := copiesSaidBy(tc.info).copies; got != tc.counted {
			t.Errorf("%s: a write counts for %d copies, want %d", name, got, tc.counted)
		}
	}
}

// COPIES THAT AREN'T THERE YET ARE MARKED as none until somebody has seen that they hold everything, whoever asks for them and
// however often: asked for more again, or for fewer than were being made, a stream has as many as it had. One that lost a copy for good
// has one fewer than it promises. One that has them all carries no mark, and another mark on it stays.
//
// Mutations: count them as soon as they are asked for, or as soon as their members have joined; go by what the stream promises alone; take
// back one that is there already; leave a mark of as many as there are to be; drop another's mark.
func TestCopiesAreMarkedUntilTheyAreThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		was          int
		marked       string
		joined, asks int
		want         string
	}{
		"more of them":                     {1, "", 1, 3, "1"},
		"more again, with all of them in":  {3, "1", 3, 5, "1"},
		"more again, with one more there":  {3, "2", 3, 5, "2"},
		"more, where one is lost for good": {3, "", 2, 5, "2"},
		"fewer than there are":             {3, "", 3, 1, ""},
		"fewer than are being made":        {3, "1", 1, 2, "1"},
		"as many as are there already":     {3, "2", 3, 2, ""},
	} {
		cfg := jetstream.StreamConfig{Replicas: tc.was, Metadata: map[string]string{"crewlet.said": "by somebody"}}
		if tc.marked != "" {
			cfg.Metadata[jsprovision.WholeCopies] = tc.marked
		}
		if err := askForCopies(&cfg, tc.joined, tc.asks); err != nil || cfg.Replicas != tc.asks {
			t.Errorf("%s: it asks for %d copies (%v), want %d", name, cfg.Replicas, err, tc.asks)
		}
		if got, marked := cfg.Metadata[jsprovision.WholeCopies]; got != tc.want || marked != (tc.want != "") || len(cfg.Metadata) != 1+len(tc.want) {
			t.Errorf("%s: it is marked %v, want %q", name, cfg.Metadata, tc.want)
		}
	}
	cfg := jetstream.StreamConfig{Replicas: 3, Metadata: map[string]string{jsprovision.WholeCopies: "1"}}
	for sure, want := range map[int]map[string]string{2: {jsprovision.WholeCopies: "2"}, 3: {}} {
		if markSure(&cfg, sure); !maps.Equal(cfg.Metadata, want) {
			t.Errorf("with %d copies seen it is marked %v, want %v", sure, cfg.Metadata, want)
		}
	}
}
