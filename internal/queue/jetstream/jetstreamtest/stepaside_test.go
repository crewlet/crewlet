package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// stepping bounds how long a member takes to step aside, or to be told that it can't: two looks at
// its list, one asking, and a loaded machine.
const stepping = 2 * time.Minute

// steppingFleet is a cluster of n members with one stream that each has a copy of,
// whose list the first in order leads; and a client of each member.
type steppingFleet struct {
	*Cluster
	t       *testing.T
	order   []int
	clients map[int]*js.Queue
}

const keptStream = "KEPT"

func newSteppingFleet(t *testing.T, n int) *steppingFleet {
	t.Helper()
	f := &steppingFleet{Cluster: StartCluster(t, n, js.Config{SyncAlways: true}), t: t, clients: map[int]*js.Queue{}}
	leads := leaderOf(t, f.Cluster)
	for i := range n {
		f.order = append(f.order, (leads+i)%n)
		f.clients[i] = f.Client(t, i)
	}
	_, api := memberAPI(t, f.Cluster, leads)
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: keptStream, Subjects: []string{keptStream + ".>"},
		Replicas: n, MaxBytes: 64 << 20}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	for i := range 20 {
		if _, err := api.Publish(t.Context(), fmt.Sprint(keptStream, ".", i), []byte("x")); err != nil {
			t.Fatalf("write to the stream: %v", err)
		}
	}
	return f
}

func (f *steppingFleet) name(i int) string { return f.Configs[i].ServerName }

// stopLists has members write their list of streams no more, though their disks are well again: the
// one that leads it stops for a moment, so that the others vote.
func (f *steppingFleet) stopLists(members ...int) {
	f.t.Helper()
	leads := f.order[0]
	var mends []func()
	for _, i := range members {
		mends = append(mends, brokertest.UnwritableVote(f.t, f.Configs[i].StoreDir))
	}
	f.StopMember(leads)
	for _, i := range members {
		eventually(f.t, stepping, f.name(i)+" writing its list no more", func() bool {
			return slices.ContainsFunc(f.clients[i].StoppedWrites(), func(s stoppedwrites.Stop) bool {
				return s.Scope == stoppedwrites.Metadata || s.Scope == stoppedwrites.Broker
			})
		})
	}
	for _, mend := range mends {
		mend()
	}
	if len(f.Servers)-len(members) <= len(f.Servers)/2 {
		f.restartServer(f.t, leads) // Too few still write the list for any member to report ready.
		delete(f.clients, leads)
		return
	}
	f.clients[leads] = f.RestartMember(f.t, leads)
}

func (f *steppingFleet) stepsAside(i int) {
	f.t.Helper()
	eventually(f.t, stepping, f.name(i)+" aside", func() bool { return f.clients[i].SteppedAside().Off })
}

// serves holds that every request is answered at once, from each member's own connection.
func (f *steppingFleet) serves() {
	f.t.Helper()
	for i := range f.Servers {
		_, api := memberAPI(f.t, f.Cluster, i)
		for n := range 10 {
			s, err := api.Stream(f.t.Context(), keptStream)
			if err != nil {
				f.t.Fatalf("read %d of the stream through %s: %v", n, f.name(i), err)
			}
			if _, err = s.GetMsg(f.t.Context(), 1); err != nil {
				f.t.Fatalf("read %d of a message through %s: %v", n, f.name(i), err)
			}
			if _, err = api.Publish(f.t.Context(), keptStream+".more", nil); err != nil {
				f.t.Fatalf("write %d through %s: %v", n, f.name(i), err)
			}
		}
	}
}

// goesAlone has member i leave for its own start, once no other one asks or goes.
func (f *steppingFleet) goesAlone(i int) (back func()) {
	f.t.Helper()
	eventually(f.t, stepping, f.name(i)+" let go for its own start", func() (goes bool) {
		var err error
		back, err = f.clients[i].LeaveCluster(f.t.Context(), brokerleave.Alone)
		return err == nil
	})
	return back
}

func notSpared(t *testing.T, q *js.Queue, terms brokerleave.Terms) *brokerleave.NotSpared {
	t.Helper()
	back, err := q.LeaveCluster(t.Context(), terms)
	no, ok := errors.AsType[*brokerleave.NotSpared](err)
	if !ok {
		if err == nil {
			back()
		}
		t.Fatalf("leaving: %v, want who keeps the member", err)
	}
	return no
}

// A MEMBER WHOSE LIST OF STREAMS STOPPED SWITCHES ITS STREAMS OFF, and from then on every request
// is answered at once, through each of the three, its own node's too. While it is aside, for however
// long, nobody else is let go, nobody takes its copies for lost, and a restart of another
// member after all changes nothing about them. Its own restart brings it back with all it lacked.
//
// Mutations: no switch-off; a node that goes without asking; a leave taken back once the member is
// off; the list of its files written anew as its server stops.
func TestAMemberWhoseListStoppedStepsAside(t *testing.T) {
	f := newSteppingFleet(t, 3)
	leads, still, well := f.order[0], f.order[1], f.order[2]
	for i := range f.Servers {
		f.clients[i].RefillShortCopies(t.Context())
	}
	f.stopLists(still)
	f.stepsAside(still)
	eventually(t, stepping, "the stream led again", func() bool {
		return f.Servers[leads].LeadsStream(keptStream) || f.Servers[well].LeadsStream(keptStream)
	})
	f.serves()

	if no := notSpared(t, f.clients[well], brokerleave.Spared); !slices.Equal(no.Off, []string{f.name(still)}) || len(no.Leaving) > 0 {
		t.Errorf("another member is kept by %+v, want %s, whose streams are off", no, f.name(still))
	}

	// It goes on hearing the others, by which its node's own restart is judged.
	if others, err := f.clients[still].OthersLack(t.Context()); err != nil || len(others.Heard) != 2 {
		t.Errorf("the member that is aside hears %+v (%v), want both others", others, err)
	}

	// A restart in spite of that, as with force: the fleet stands still for as long as it takes.
	f.StopMember(well)
	f.clients[well] = f.RestartMember(t, well)
	eventually(t, stepping, "the stream written again", func() bool {
		_, api := memberAPI(t, f.Cluster, leads)
		_, err := api.Publish(t.Context(), keptStream+".after", nil)
		return err == nil
	})
	f.serves()
	_, api := memberAPI(t, f.Cluster, leads)
	s, err := onceLed(func() (jetstream.Stream, error) { return api.Stream(t.Context(), keptStream) })
	if err != nil {
		t.Fatal(err)
	}
	held := []string{s.CachedInfo().Cluster.Leader}
	for _, r := range s.CachedInfo().Cluster.Replicas {
		held = append(held, r.Name)
	}
	if !slices.Contains(held, f.name(still)) || len(held) != 3 {
		t.Errorf("the stream's copies are on %v, want all three where they were", held)
	}

	want := s.CachedInfo().State.LastSeq
	f.StopMember(still)
	// What its next start tells missing files by was written as it stepped aside, and stands.
	if left, err := os.ReadFile(filepath.Join(f.Configs[still].StoreDir, "stream-blocks.json")); err != nil || !strings.Contains(string(left), keptStream) {
		t.Errorf("the member left the list %q (%v), want its copy of %s in it", left, err, keptStream)
	}
	f.clients[still] = f.RestartMember(t, still)
	eventually(t, stepping, "the member back with all it lacked", func() bool {
		at, err := f.Servers[still].StoredThrough(keptStream)
		return err == nil && at >= want && f.clients[still].SteppedAside() == js.StepAside{} && len(f.clients[still].StoppedWrites()) == 0
	})
	back, err := f.clients[well].LeaveCluster(t.Context(), brokerleave.Spared)
	for deadline := time.Now().Add(stepping); err != nil && time.Now().Before(deadline); { //fixedwait:measure a poll's own deadline
		time.Sleep(200 * time.Millisecond) //fixedwait:liveness
		back, err = f.clients[well].LeaveCluster(t.Context(), brokerleave.Spared)
	}
	if err != nil {
		t.Fatalf("with everybody back a member is still kept: %v", err)
	}
	back()
}

// TWO WHOSE LISTS STOPPED AT ONCE: of three neither goes, and each is told by the other's name; of
// five both do, since the other three go on. Of the three one is let go for its own start all the same, and
// the other one only once the first is back; of the five a third one is, past the two that are aside. AND THE ONE LET GO
// SO KEEPS ITS STREAMS ON: its broker asks the others for itself meanwhile, and its node may stay after all.
//
// Mutations: whoever answers counted as staying; a majority asked for by one that goes for its own start, or
// nothing at all; one that is aside taken for one that is about to go; the node's leave taken for the broker's.
func TestTwoWhoseListsStoppedAtOnce(t *testing.T) {
	t.Run("of three", func(t *testing.T) {
		f := newSteppingFleet(t, 3)
		one, other := f.order[1], f.order[2]
		f.stopLists(one, other)
		for i, by := range map[int]int{one: other, other: one} {
			eventually(t, stepping, f.name(i)+" told why it stays", func() bool {
				is := f.clients[i].SteppedAside()
				if is.Off {
					t.Fatalf("%s went, and left one of three", f.name(i))
				}
				return strings.Contains(is.Kept, strconv.Quote(f.name(by))+"'s broker no longer writes the list of streams")
			})
			// The third one is well, and isn't named as one more to mend.
			if is := f.clients[i].SteppedAside(); strings.Contains(is.Kept, "'s brokers no longer write") {
				t.Errorf("%s stays because %s, want only %s named so", f.name(i), is.Kept, f.name(by))
			}
		}
		back := f.goesAlone(one)
		if no := notSpared(t, f.clients[other], brokerleave.Alone); !slices.Equal(no.Leaving, []string{f.name(one)}) || len(no.Stopped) > 0 {
			t.Errorf("the other goes for its own start as well, and is kept by %+v, want %s alone", no, f.name(one))
		}
		back()
		f.goesAlone(other)()

		held, err := f.Servers[one].StoredThrough(keptStream)
		if err != nil || held == 0 {
			t.Fatalf("premise: %s holds the stream through %d: %v", f.name(one), held, err)
		}
		back = f.goesAlone(one)
		f.StopMember(other) // So that what keeps it is news, which only an asking since then tells.
		eventually(t, stepping, f.name(one)+" told anew why it stays", func() bool {
			is := f.clients[one].SteppedAside()
			if is.Off {
				t.Fatalf("%s switched its streams off on the word that its node may start again", f.name(one))
			}
			return strings.Contains(is.Kept, strconv.Quote(f.name(other))+"'s broker gave no answer")
		})
		back()
		if at, err := f.Servers[one].StoredThrough(keptStream); err != nil || at < held {
			t.Errorf("%s, which stayed after all, holds the stream through %d (%v), want %d as before", f.name(one), at, err, held)
		}
	})
	t.Run("of five", func(t *testing.T) {
		f := newSteppingFleet(t, 5)
		f.stopLists(f.order[1], f.order[2])
		f.stepsAside(f.order[1])
		f.stepsAside(f.order[2])
		eventually(t, stepping, "the stream led again", func() bool {
			return slices.ContainsFunc(f.Servers, func(s *js.Server) bool { return s.LeadsStream(keptStream) })
		})
		f.serves()
		if no := notSpared(t, f.clients[f.order[3]], brokerleave.Spared); len(no.Off) != 2 || len(no.Leaving) > 0 {
			t.Errorf("a third of five is kept by %+v, want the two that are aside", no)
		}
		f.goesAlone(f.order[3])() // They have nothing left to take away.
	})
}

// A MEMBER THAT GOES WITH ITS NODE AND ONE WHOSE LIST STOPS NEVER BOTH GO of three: here the node was
// let go first, and the other one stays, by that name, until the node stayed after all.
//
// Mutation: a leave that can't be taken back.
func TestAMemberStaysWhileAnotherNodeGoes(t *testing.T) {
	f := newSteppingFleet(t, 3)
	still, goes := f.order[1], f.order[2]
	back, err := f.clients[goes].LeaveCluster(t.Context(), brokerleave.Spared)
	if err != nil {
		t.Fatalf("a member of a fleet that is well is kept: %v", err)
	}
	f.stopLists(still)
	eventually(t, stepping, f.name(still)+" told why it stays", func() bool {
		is := f.clients[still].SteppedAside()
		if is.Off {
			t.Fatal("both went, and left one of three")
		}
		return strings.Contains(is.Kept, f.name(goes))
	})
	back()
	f.stepsAside(still)
}

// A MEMBER WHOSE SERVER SWITCHED ITS STREAMS OFF BY ITSELF, on a full disk, goes with its node at once:
// no copy that anybody reads goes with it, and its restart is what brings its own back. It never
// stepped aside, the others count it as gone from then on, and it comes back as any other does.
//
// Mutation: only a member that stepped aside goes without asking.
func TestAMemberTurnedOffByItsServerGoesWithItsNode(t *testing.T) {
	f := newSteppingFleet(t, 3)
	off, well := f.order[1], f.order[2]
	conn, _ := memberAPI(t, f.Cluster, well)
	mend := brokertest.FillDisk(t, f.Configs[off].StoreDir)
	looks := 0
	eventually(t, stepping, f.name(off)+" off", func() bool {
		if looks++; looks%100 == 1 { // Every two seconds: one asked during an election is lost.
			// Never the one that leads already: that is refused, nobody votes, and no disk is found full.
			to := off
			if f.Servers[off].LeadsStream(keptStream) {
				to = well
			}
			askToLead(t, conn, keptStream, f.name(to))
		}
		return slices.ContainsFunc(f.clients[off].StoppedWrites(), func(s stoppedwrites.Stop) bool { return s.Scope == stoppedwrites.Broker })
	})
	if no := notSpared(t, f.clients[well], brokerleave.Spared); !slices.Equal(no.Off, []string{f.name(off)}) {
		t.Errorf("another member is kept by %+v, want %s, whose streams are off", no, f.name(off))
	}

	if _, err := f.clients[off].LeaveCluster(t.Context(), brokerleave.Spared); err != nil {
		t.Fatalf("a member with its streams off is kept from its restart: %v", err)
	}
	if is := f.clients[off].SteppedAside(); is != (js.StepAside{}) {
		t.Errorf("it says %+v of itself, though it never stepped aside", is)
	}
	if no := notSpared(t, f.clients[well], brokerleave.Spared); !slices.Equal(no.Off, []string{f.name(off)}) || len(no.Leaving) > 0 {
		t.Errorf("another member is kept by %+v, want %s still, as its node goes", no, f.name(off))
	}

	f.StopMember(off)
	mend()
	f.clients[off] = f.RestartMember(t, off)
	eventually(t, stepping, "the member back", func() bool {
		_, err := f.Servers[off].StoredThrough(keptStream)
		return err == nil && len(f.clients[off].StoppedWrites()) == 0
	})
}

// A MEMBER CUT OFF FROM ITS PEERS ACKNOWLEDGES WHAT IS WRITTEN TO A STREAM THAT IT ALONE KEEPS, for as long
// as it is cut off, so that proves nothing of its data path: a node that went on by it would keep
// its agents on a side of the cluster that serves nobody.
//
// Mutation: a stream of one copy proves too.
func TestAnAcknowledgementOfOneCopyProvesNothingOfACutOffMember(t *testing.T) {
	c := StartPartitionableCluster(t, 3, js.Config{})
	conn, api := memberAPI(t, c, 0)
	alone := ""
	for n := 0; alone == ""; n++ {
		if n == 30 {
			t.Fatal("none of 30 streams of one copy is on member 0")
		}
		name := fmt.Sprint("ALONE", n)
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name}, Replicas: 1, MaxBytes: 1 << 20}); err != nil {
			t.Fatalf("make a stream: %v", err)
		}
		eventually(t, stepping, name+" led", func() bool {
			return slices.ContainsFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(name) })
		})
		if c.Servers[0].LeadsStream(name) {
			alone = name
		}
	}
	q := c.Client(t, 0)
	path, writes := q.ProveDataPath(), q.DataWrites(api)
	write := func() {
		if _, err := writes.Publish(t.Context(), alone, nil); err != nil {
			t.Fatalf("premise: a write to a stream on the member itself: %v", err)
		}
	}
	asked, err := conn.SubscribeSync("$JS.>")
	if err != nil {
		t.Fatalf("listen to what the client asks: %v", err)
	}
	write()
	// UNTIL IT KNOWS THE STREAM'S COPIES: before that no write to it counts, one copy or three. One goroutine asks
	// for them and probes, so its next probe goes out once it has read the answer.
	for _, request := range []string{".STREAM.INFO." + alone, ".API.INFO"} {
		eventually(t, stepping, "the client asking "+request, func() bool {
			msg, err := asked.NextMsg(time.Second)
			return err == nil && strings.HasSuffix(msg.Subject, request)
		})
	}
	if err := path(); err != nil {
		t.Fatalf("premise: a whole cluster's member reads its data path as %v", err)
	}
	c.Partition(t, 0)
	eventually(t, stepping, "the data path refused though every write is acknowledged", func() bool {
		write()
		return errors.Is(path(), js.ErrDataPathUnproven)
	})
}

// A CONSUMER THAT WAS MADE IN SPITE OF THE REFUSAL IS GIVEN UP. A member whose list stopped answers "no
// leader" to every request it hears, and the one that leads the list carries the same request out: so
// each ask of a listing or a watch would leave a consumer that nobody reads.
//
// Mutation: give up only the asks that nobody answered.
func TestAConsumerMadeInSpiteOfARefusalIsGivenUp(t *testing.T) {
	f := newSteppingFleet(t, 3)
	still, well := f.order[1], f.order[2]
	// ANOTHER ONE IS ABOUT TO GO, so the member stays, and goes on refusing.
	back, err := f.clients[well].LeaveCluster(t.Context(), brokerleave.Spared)
	if err != nil {
		t.Fatalf("another member leaves: %v", err)
	}
	defer back()
	f.stopLists(still)

	const own = "own_"
	watching, _ := memberAPI(t, f.Cluster, well)
	advised := map[string]map[string]bool{}
	var mu sync.Mutex
	for _, what := range []string{server.JSAdvisoryConsumerCreatedPre, server.JSAdvisoryConsumerDeletedPre} {
		advised[what] = map[string]bool{}
		if _, err := watching.Subscribe(what+"."+keptStream+".*", func(msg *nats.Msg) {
			if name := msg.Subject[strings.LastIndexByte(msg.Subject, '.')+1:]; strings.HasPrefix(name, own) {
				mu.Lock()
				defer mu.Unlock()
				advised[what][name] = true
			}
		}); err != nil {
			t.Fatalf("listen for consumers: %v", err)
		}
	}
	if err := watching.Flush(); err != nil {
		t.Fatal(err)
	}

	conn, client := memberAPI(t, f.Cluster, still)
	api, err := jsapi.Of(client)
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]bool{}
	asks := func() {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, _ = jsprovision.MakeOwn(ctx, jsprovision.Clustered(true).Timing(), func(ctx context.Context, id string) (jetstream.Consumer, error) {
			// AN HOUR, so that whatever goes was given up and not reaped.
			made, err := client.CreateConsumer(ctx, keptStream, jetstream.ConsumerConfig{Name: own + id,
				AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Hour, Replicas: 1, MemoryStorage: true})
			mu.Lock()
			defer mu.Unlock()
			refused[own+id] = jsprovision.Leaderless(err)
			return made, err
		}, func(id string, _ jetstream.Consumer) { api.DiscardNamed(conn, keptStream, own+id) })
	}

	of := func(what string) (names []string) {
		mu.Lock()
		defer mu.Unlock()
		for name := range advised[what] {
			if refused[name] {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return names
	}
	// ASKED UNTIL ONE IS BOTH: the member refuses only some seconds after its list stopped, and then the
	// leader's answer can still be the first.
	eventually(t, stepping, "a consumer made whose ask was refused", func() bool {
		asks()
		return len(of(server.JSAdvisoryConsumerCreatedPre)) > 0
	})
	eventually(t, stepping, "every consumer whose ask was refused given up", func() bool {
		return slices.Equal(of(server.JSAdvisoryConsumerDeletedPre), of(server.JSAdvisoryConsumerCreatedPre))
	})
}
