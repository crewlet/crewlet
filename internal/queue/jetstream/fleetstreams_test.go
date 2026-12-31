package jetstream

import (
	"context"
	"errors"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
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
	info, err := jsapi.LookupStream(t.Context(), q.js, name)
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
	if err := q.SetStreamAge(t.Context(), name, 3*time.Hour, false); err != nil {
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

// WHAT OTHERS SET MEANWHILE STAYS where a change has to be asked for again: the next request is made of what the stream has
// by then.
//
// Mutation: read what the stream has once, before all requests.
func TestAChangeAskedForAgainTakesNothingBack(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	name, err := q.streamFor(t.Context(), topics.DeadLetter("asked.again", "grp"))
	if err != nil {
		t.Fatal(err)
	}
	const mark = "crewlet.said"
	jsapitest.SetMeanwhile(t, ns, name, func() error {
		cfg := configOf(t, q, name)
		cfg.Metadata = map[string]string{mark: "by somebody"}
		_, err := q.js.UpdateStream(t.Context(), cfg)
		return err
	}, nats.Token(leaderReadsToken))
	if err := q.SetStreamAge(t.Context(), name, 3*time.Hour, false); err != nil {
		t.Fatal(err)
	}
	if got := configOf(t, q, name); got.MaxAge != 3*time.Hour || got.Metadata[mark] != "by somebody" {
		t.Errorf("the stream keeps what it holds for %v, with %v; want this change and the others'", got.MaxAge, got.Metadata)
	}
}

// A STREAM'S SIZE CHANGES ALONE, and nothing that it holds goes with it: made smaller than that it keeps it all and takes
// nothing more, and made larger it goes on. A size that the broker has no room for is refused, in a way the caller can tell,
// and changes nothing.
//
// Mutations: have a stream whose size changes give up its oldest; write another field with it; take a refusal for a success,
// or tell it as any other failure.
func TestAStreamsSizeChangesAlone(t *testing.T) {
	t.Parallel()
	q := sizedFileQueue(t)
	const name = "CREWLET_PROBE_LOG"
	spec := budgetLog(name, 1<<20)
	if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	log, err := q.DomainLog(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	record, body := strings.TrimSuffix(spec.Subjects[0], ">")+"a", make([]byte, 64<<10)
	for range 4 {
		if _, _, err := log.Append(t.Context(), record, "", nil, body); err != nil {
			t.Fatal(err)
		}
	}
	want := configOf(t, q, name)
	for _, to := range []struct {
		bytes uint64
		// takes is whether it takes one record more, and holds how many it has then.
		takes bool
		holds uint64
	}{{128 << 10, false, 4}, {2 << 20, true, 5}} {
		if err := q.SetStreamSize(t.Context(), name, to.bytes, false); err != nil {
			t.Fatal(err)
		}
		want.MaxBytes = int64(to.bytes)
		if got := configOf(t, q, name); !reflect.DeepEqual(got, want) {
			t.Errorf("the stream came to have %+v, want %+v", got, want)
		}
		if _, _, err := log.Append(t.Context(), record, "", nil, body); (err == nil) != to.takes || jsprovision.StreamFull(err) == to.takes {
			t.Errorf("with %d bytes one record more ends with %v, want it taken: %t", to.bytes, err, to.takes)
		}
		s, err := q.FleetStream(t.Context(), name)
		if err != nil || s.MaxBytes != to.bytes || s.Last != to.holds || s.Bytes < to.holds*uint64(len(body)) {
			t.Errorf("the stream is told as %+v (%v), want all %d records in at most %d bytes", s, err, to.holds, to.bytes)
		}
	}
	if err := q.SetStreamSize(t.Context(), name, 2*uint64(brokertest.StoreMaxBytes), false); !errors.Is(err, ErrInsufficientStorage) {
		t.Errorf("twice what the broker may store: %v, want %v", err, ErrInsufficientStorage)
	}
	if got := configOf(t, q, name); !reflect.DeepEqual(got, want) {
		t.Errorf("the refused size made it %+v, want %+v", got, want)
	}
	if _, err := q.FleetStream(t.Context(), "CREWLET_NOT_THERE"); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Errorf("a stream that isn't there: %v, want %v", err, jetstream.ErrStreamNotFound)
	}
}

// A STREAM IS EMPTIED AS FAR AS SOMEBODY SAYS, however late the request arrives: what it got after that stays. How far that is shows in the oldest message
// that it still holds, which is the next one to come where it holds none. One that was made anew and never got as many goes on behind them, so that nobody
// empties it for ever.
//
// Mutations: take away all there is; leave the last of what was meant; say that a stream which holds nothing begins where it began; ask for the message after
// the last that there can be, which reads as all of them; empty it where its settings can't say so; leave a broker full that takes none.
func TestAStreamIsEmptiedAsFarAsSomebodySays(t *testing.T) {
	t.Parallel()
	q := sizedFileQueue(t)
	const name = "CREWLET_PROBE_LOG"
	spec := budgetLog(name, 1<<20)
	if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	log, err := q.DomainLog(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	gets := func(messages int) {
		t.Helper()
		for range messages {
			if _, _, err := log.Append(t.Context(), strings.TrimSuffix(spec.Subjects[0], ">")+"a", "", nil, []byte("one more")); err != nil {
				t.Fatal(err)
			}
		}
	}
	holds := func(first, last uint64) {
		t.Helper()
		if s, err := q.FleetStream(t.Context(), name); err != nil || s.First != first || s.Last != last || (s.Bytes == 0) != (first > last) {
			t.Errorf("the stream is told as %+v (%v), want it to hold %d to %d", s, err, first, last)
		}
	}
	empties := func(through uint64) {
		t.Helper()
		if err := q.EmptyStream(t.Context(), name, through, false); err != nil {
			t.Fatal(err)
		}
	}
	holds(1, 0)
	gets(5)
	holds(1, 5)
	empties(0)
	holds(1, 5)
	empties(3)
	holds(4, 5)
	gets(1)
	empties(5)
	holds(6, 6)
	empties(6)
	holds(7, 6)
	gets(2)
	empties(6) // One that nobody answered, and that arrives once more.
	holds(7, 8)
	if err := q.EmptyStream(t.Context(), name, math.MaxUint64, false); err == nil {
		t.Error("it is emptied through a message that no stream ever gets")
	}
	holds(7, 8)
	empties(20)
	holds(21, 20)
	gets(1)
	holds(21, 21)

	// ITS SETTINGS SAY HOW FAR, and go on saying so whatever else is set.
	if err := errors.Join(q.EmptyStream(t.Context(), name, 3, false), q.SetStreamSize(t.Context(), name, 1<<19, false)); err != nil {
		t.Fatal(err)
	}
	if got := configOf(t, q, name); jsprovision.Emptied(got.Metadata) != 20 || got.MaxBytes != 1<<19 {
		t.Errorf("emptied through 20 and once more through 3, it is %+v, want it to say 20", got)
	}
	// A BROKER THAT TAKES NO SETTINGS FOR WANT OF ROOM is emptied all the same, which is how it gets some. Any other refusal keeps the messages.
	whole := q.js
	q.js = &unsettable{JetStream: whole, refuses: &jetstream.APIError{Code: 400, ErrorCode: jetstream.ErrorCode(server.JSStreamInvalidConfigF), Description: "refused"}}
	if err := q.EmptyStream(t.Context(), name, 21, false); err == nil {
		t.Error("it is emptied though nothing says so")
	}
	holds(21, 21)
	q.js = &unsettable{JetStream: whole, refuses: &jetstream.APIError{Code: 500, ErrorCode: jetstream.ErrorCode(server.JSStorageResourcesExceededErr)}}
	empties(21)
	holds(22, 21)
}

// unsettable is a broker that refuses every change of a stream's settings.
type unsettable struct {
	jetstream.JetStream
	refuses error
}

func (u *unsettable) API() (jsapi.API, error) { return jsapi.Of(u.JetStream) }

func (u *unsettable) UpdateStream(context.Context, jetstream.StreamConfig) (jetstream.Stream, error) {
	return nil, u.refuses
}

// WHAT THE BROKER HAS LEFT ONCE A STREAM HAS ANOTHER SIZE is less by what that adds, and no more than what the stream holds
// can come back by a smaller one. Of a stream that this node's broker has no copy of nothing is said.
//
// Mutations: leave the stream as it is; count what it may hold and not what it does; answer for one that isn't here.
func TestWhatABrokerHasLeftOnceAStreamHasAnotherSize(t *testing.T) {
	t.Parallel()
	q := sizedFileQueue(t)
	const name, has = "CREWLET_PROBE_LOG", int64(1 << 20)
	spec := budgetLog(name, has)
	if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	log, err := q.DomainLog(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := log.Append(t.Context(), strings.TrimSuffix(spec.Subjects[0], ">")+"a", "", nil, make([]byte, 256<<10)); err != nil {
		t.Fatal(err)
	}
	room, ok, err := q.CoordinationRoom()
	if err != nil || !ok {
		t.Fatalf("the broker's room: %d, %t, %v", room, ok, err)
	}
	for size, want := range map[int64]int64{has: room, 3 * has: room - 2*has, has / 2: room + has/2,
		has / 8: room + has - int64(fleetStream(t, q, name).Bytes)} {
		if got, ok, err := q.RoomOnce(name, size); err != nil || !ok || got != want {
			t.Errorf("with %d bytes it has %d left (%t, %v), want %d", size, got, ok, err, want)
		}
	}
	if left, ok, err := q.RoomOnce("CREWLET_NOT_THERE", has); ok || err != nil {
		t.Errorf("of a stream that isn't there it says %d (%t, %v), want nothing", left, ok, err)
	}
}

// A STREAM THAT KEEPS ONE COPY FEWER FOR A MOMENT KEEPS ITS OWN NUMBER, and nobody else changes anything about it: a member whose
// copy lacked something is joining its group anew. Another number set meanwhile would leave the mark behind and the stream short, and
// so would any other field: the whole configuration is written, and the count may be back by then.
//
// Mutations: tell the lowered number for the stream's own, of the fleet's streams or of a member's; refuse the copies alone; read the
// count and not the mark; refuse one that is left; take that off with every setting, or leave it with another number.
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
	if s := fleetStream(t, q, name); s.Copies != 3 || !s.Moving || !s.Refilling {
		t.Errorf("a stream that goes back to three copies is told as %+v", s)
	}
	if held, err := (&Server{embedded: q.embedded}).HeldCopies(); err != nil || held[name] != 3 || held["CREWLET_EVENTS"] != 1 {
		t.Errorf("the member that has it tells its streams' copies as %v (%v), want 3 of it and 1 of the others", held, err)
	}
	for _, mark := range []string{"3", "1"} { // The second is a mark that somebody's own number caught up with.
		cfg.Metadata[jsprovision.RefillCopies] = mark
		if _, err := q.js.UpdateStream(t.Context(), cfg); err != nil {
			t.Fatalf("mark it with %s: %v", mark, err)
		}
		want := configOf(t, q, name)
		for what, change := range map[string]func() error{
			"copies":            func() error { return q.SetStreamCopies(t.Context(), name, 1, false) },
			"copies that count": func() error { return q.SetStreamSure(t.Context(), name, 1, false) },
			"age":               func() error { return q.SetStreamAge(t.Context(), name, 2*time.Hour, false) },
			"size":              func() error { return q.SetStreamSize(t.Context(), name, 1<<20, false) },
			"messages":          func() error { return q.EmptyStream(t.Context(), name, 1, false) },
		} {
			if err := change(); !errors.Is(err, ErrCopyTakenAnew) {
				t.Errorf("marked with %s, its %s is changed meanwhile: %v", mark, what, err)
			}
			if got := configOf(t, q, name); !reflect.DeepEqual(got, want) {
				t.Errorf("marked with %s, the refused change of its %s made it %+v, want %+v", mark, what, got, want)
			}
		}
	}
	// ONE THAT NOBODY LIFTS KEEPS NOTHING OUT. What isn't about the copies leaves it, and another number of them takes it off.
	cfg.Metadata[jsprovision.RefillCopies] = "3"
	if _, err := q.js.UpdateStream(t.Context(), cfg); err != nil {
		t.Fatalf("mark it once more: %v", err)
	}
	if err := errors.Join(q.SetStreamAge(t.Context(), name, 3*time.Hour, true), q.SetStreamSize(t.Context(), name, 1<<20, true)); err != nil {
		t.Errorf("a mark that is left keeps its age or its size out: %v", err)
	}
	if got := configOf(t, q, name); got.MaxAge != 3*time.Hour || got.MaxBytes != 1<<20 || got.Metadata[jsprovision.RefillCopies] != "3" {
		t.Errorf("it is %+v, want both written and the mark as it was", got)
	}
	if err := q.SetStreamCopies(t.Context(), name, 1, true); err != nil {
		t.Errorf("a mark that is left keeps another number of copies out: %v", err)
	}
	if s := fleetStream(t, q, name); s.Copies != 1 || s.Moving || s.Refilling || s.Filling() {
		t.Errorf("asked for one copy it is told as %+v, want one and nothing to go back to", s)
	}
	delete(cfg.Metadata, jsprovision.RefillCopies)
	if _, err := q.js.UpdateStream(t.Context(), cfg); err != nil {
		t.Fatalf("put the count back: %v", err)
	}
	if err := q.SetStreamAge(t.Context(), name, 2*time.Hour, false); err != nil || configOf(t, q, name).MaxAge != 2*time.Hour {
		t.Errorf("once the count is back its age stays %s (%v)", configOf(t, q, name).MaxAge, err)
	}
}

// A COPY THAT IS STILL BEING MADE IS NONE YET, and one that is being given up proves nothing any more: what acknowledges a
// write is what counts, and the fleet is told how many copies there are, not how many there are to be. A member that is
// away is taken in all the same where enough others run, and has nothing yet. One that has joined holds everything only
// once its leader gives it nothing more, and who is to be given a copy is told from the moment that it was asked for. So is who gives
// one up, which still has it.
//
// Mutations: count one that is pending, or lose it from those that have a member; go by those alone that joined already;
// count a member that is away as one that runs, or one that is behind as one that holds everything; have a write count for as
// many as were asked for, or for all that are still there; leave out who is to be given one, or name twice who has one already; leave out
// who gives one up, or name them all while nobody was picked yet.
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
	to := func(is *jetstream.StreamInfo, peers string, offline ...string) *jetstream.StreamInfo {
		is.Cluster.Desired = &jetstream.DesiredClusterInfo{}
		for _, name := range strings.Split(peers, "") {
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
		leave                      string
	}{
		"a server that has no peers":  {&jetstream.StreamInfo{Config: jetstream.StreamConfig{Replicas: 1}}, 1, 1, 1, 1, "", "", 0, ""},
		"asked for a moment ago":      {to(of(3), "abc"), 3, 1, 1, 1, "bc", "", 0, ""},
		"asked for, and one is away":  {to(of(3), "abc", "c"), 3, 1, 1, 1, "b", "c", 0, ""},
		"asked for, and one has come": {to(of(3, there("b")), "abc"), 3, 2, 2, 2, "c", "", 0, ""},
		"two being made":              {of(3, made("b"), made("c")), 3, 1, 1, 1, "bc", "", 14, ""},
		"one of them there":           {of(3, there("b"), made("c")), 3, 2, 2, 2, "c", "", 7, ""},
		"one of them still filled":    {of(3, there("b"), filled), 3, 3, 2, 3, "c", "", 5, ""},
		"all there, one away":         {of(3, there("b"), away(false)), 3, 3, 2, 3, "", "c", 0, ""},
		"one away before its copy":    {of(3, there("b"), away(true)), 3, 2, 2, 2, "", "c", 0, ""},
		"no member for the third":     {of(3, there("b")), 2, 2, 2, 2, "", "", 0, ""},
		"two being given up":          {of(1, there("b"), there("c")), 3, 3, 3, 1, "", "", 0, ""},
		"one goes to another member":  {to(of(3, there("b"), there("c")), "abd"), 3, 3, 3, 3, "d", "", 0, "c"},
		"the only one does":           {to(of(1), "b"), 1, 1, 1, 1, "b", "", 0, "a"},
		"nobody picked for it yet":    {to(of(3, there("b"), there("c")), ""), 3, 3, 3, 3, "", "", 0, ""},
	} {
		var leave []string
		for _, name := range strings.Split(tc.leave, "") {
			leave = append(leave, raftpeer.IDOf(name))
		}
		got := fleetStreamOf(tc.info)
		if got.Placed != tc.placed || got.Has != tc.has || got.Full != tc.full || got.Lacks != tc.lacks ||
			strings.Join(got.Behind, "") != tc.behind || strings.Join(got.Away, "") != tc.away || !slices.Equal(got.Leave, leave) {
			t.Errorf("%s: it is told as %+v, want %d members, %d copies, %d of them full, %q behind by %d, %q away and %q to leave",
				name, got, tc.placed, tc.has, tc.full, tc.behind, tc.lacks, tc.away, leave)
		}
		if members := slices.Compact(slices.Sorted(slices.Values(got.On))); len(members) != len(got.On) || tc.info.Cluster != nil && len(members) != tc.placed+len(leave) {
			t.Errorf("%s: it is on %q, want each of %d once", name, got.On, tc.placed+len(leave))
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
		if askForCopies(&cfg, tc.joined, tc.asks); cfg.Replicas != tc.asks {
			t.Errorf("%s: it asks for %d copies, want %d", name, cfg.Replicas, tc.asks)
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
