package jetstreamtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/brokerleave"
	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// WHAT IS READ GOES ON PAST A COPY THAT STANDS STILL WHERE THE LIST OF STREAMS STOPPED TOO,
// whichever stopped first. That member's server can't say any more which copies it writes, refuses
// every request, its own member's too, and says so to everybody else before a leader answers. Its
// raft groups still say it, and its reader is given up in process.
//
// Here the letters get read, each other member is told which to restart first, and every one can
// tell how the copies of its streams stand. The leader of the list is heard past the refusal, and
// those of the streams that member doesn't lead. A reader moved there later, as the server's own
// placement may, is given up each time. Not parallel, as TestAMemberWhoseCopyIsShortGivesUpTheLead isn't.
//
// Mutation: wait for the word of a server whose list stopped; ask it to hand its reader over, or
// once only; have the copies listed; or take the first answer to a question of a leader.
func TestWhatIsReadGoesOnPastAMemberWhoseListStopped(t *testing.T) {
	for name, listFirst := range map[string]bool{"its list first": true, "its copy first": false} {
		t.Run(name, func(t *testing.T) { readsPastAStoppedList(t, listFirst) })
	}
}

// aboutToGo has a member's node about to go, for as long as the test runs, so that one whose list of
// streams stopped doesn't step aside ([TestAMemberStaysWhileAnotherNodeGoes]).
func aboutToGo(t *testing.T, client *js.Queue) {
	t.Helper()
	if _, err := client.LeaveCluster(t.Context(), brokerleave.Spared); err != nil {
		t.Fatalf("a member of a fleet that is well is kept: %v", err)
	}
}

// stopsList has member still write its list of streams no more, though its disk is well again: the
// member that leads the list is stopped for a moment, so that the others vote. It answers with
// a client of that one, started again.
func stopsList(t *testing.T, c *Cluster, still, leads int, client *js.Queue) *js.Queue {
	t.Helper()
	mend := brokertest.UnwritableVote(t, c.Configs[still].StoreDir)
	c.StopMember(leads)
	eventually(t, time.Minute, c.Configs[still].ServerName+" writing its list no more", func() bool {
		return slices.ContainsFunc(client.StoppedWrites(), func(s stoppedwrites.Stop) bool { return s.Scope == stoppedwrites.Metadata })
	})
	mend()
	return c.RestartMember(t, leads)
}

func readsPastAStoppedList(t *testing.T, listFirst bool) {
	const stream, reader = "STANDS", "one"
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	// Everything goes through the member that neither leads the list nor stops.
	leads := leaderOf(t, c)
	still, well := (leads+1)%3, (leads+2)%3
	name := c.Configs[still].ServerName
	conn, api := memberAPI(t, c, well)
	// Before the fault: a client opened on that member later has to wait for its start.
	clients := map[int]*js.Queue{still: c.Client(t, still), well: c.Client(t, well)}
	kept, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream + ".>"},
		Replicas: 3, MaxBytes: 256 << 20})
	if err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	write := func(subject string, data []byte) {
		t.Helper()
		eventually(t, time.Minute, subject+" written", func() bool {
			_, err := api.Publish(t.Context(), stream+"."+subject, data)
			return err == nil
		})
	}
	letters, err := api.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{Durable: reader, FilterSubject: stream + ".letter",
		AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("make the reader: %v", err)
	}
	var won atomic.Int64 // How often that member was elected to lead the reader.
	if _, err := conn.Subscribe(server.JSAdvisoryConsumerLeaderElectedPre+"."+stream+"."+reader, func(m *nats.Msg) {
		var adv server.JSConsumerLeaderElectedAdvisory
		if json.Unmarshal(m.Data, &adv) == nil && adv.Leader == name {
			won.Add(1)
		}
	}); err != nil {
		t.Fatalf("listen for elections: %v", err)
	}
	// readsThere has that member lead the reader, or have been elected to since it was asked: once its
	// copy stands still it gives the lead up at once, and no look at who leads need fall in between.
	readsThere := func() {
		t.Helper()
		var asked time.Time
		before := won.Load()
		eventually(t, time.Minute, name+" leading the reader", func() bool {
			reads := c.Servers[still].LeadsConsumer(stream, reader) || won.Load() > before
			if !reads && time.Since(asked) > time.Second { //fixedwait:measure how often it is asked again
				asked = time.Now()
				askConsumerToMove(t, conn, stream, reader, name)
			}
			return reads
		})
	}
	var asked time.Time
	eventually(t, time.Minute, name+" leading the stream no more", func() bool {
		stands := c.Servers[still].LeadsStream(stream)
		if stands && time.Since(asked) > time.Second { //fixedwait:measure how often it is asked again
			asked = time.Now()
			askToLead(t, conn, stream, c.Configs[well].ServerName)
		}
		return !stands
	})
	readsThere()

	aboutToGo(t, clients[well])
	if listFirst {
		clients[leads] = stopsList(t, c, still, leads, clients[still])
	}
	mend := brokertest.Unopenable(t, c.Configs[still].StoreDir, stream)
	for range 48 { // A new file is due every few MiB.
		write("big", make([]byte, 512<<10))
	}
	at, err := c.Servers[still].StoredThrough(stream)
	if err != nil {
		t.Fatalf("read %s's copy: %v", name, err)
	}
	write("big", nil)
	if now, err := c.Servers[still].StoredThrough(stream); err != nil || now != at {
		t.Fatalf("%s's copy went on from %d to %d (%v), want it to stand still", name, at, now, err)
	}
	if !listFirst {
		clients[leads] = stopsList(t, c, still, leads, clients[still]) // Before the others ask that member again, as a rule.
	}
	mend()

	for i := range 3 {
		if i > 0 {
			readsThere()
		}
		began, letter := time.Now(), fmt.Sprint("letter ", i)
		write("letter", []byte(letter))
		eventually(t, time.Minute, letter+" read", func() bool {
			batch, err := letters.Fetch(1, jetstream.FetchMaxWait(time.Second))
			if err != nil {
				return false // Nobody leads the reader while it moves.
			}
			for m := range batch.Messages() {
				return string(m.Data()) == letter && m.Ack() == nil
			}
			return false
		})
		t.Logf("%s was read after %v", letter, time.Since(began)) //fixedwait:measure said for whoever reads the log
	}

	for i, q := range clients {
		var stops, unlisted []string
		if i != still {
			stops, unlisted = []string{name}, []string{name}
		}
		eventually(t, time.Minute, "each member telling who to restart first", func() bool {
			got, err := q.OthersLack(t.Context())
			return err == nil && slices.Equal(got.Stopped[stream], stops) && slices.Equal(got.Unlisted, unlisted) &&
				len(got.Lacking)+len(got.Untold)+len(got.Fuller) == 0 && len(got.Heard) == 2
		})
		for range 10 {
			held, err := q.StreamCopies(t.Context())
			by := map[string]string{}
			for _, s := range held {
				if by[s.Name] = s.Leader; s.Leader == "" {
					t.Errorf("member %d can't tell how the copies of %s stand", i, s.Name)
				}
			}
			if at, told := by[stream]; err != nil || len(by) == 0 || at == name || told != (i != still) {
				t.Fatalf("member %d finds the streams led by %v (%v), want %s among them unless its own copy stopped, by one of the two that write it", i, by, err, stream)
			}
		}
	}

	for i, q := range clients {
		heardPastAStoppedList(t, i, q, stream, reader)
	}

	// Only its start brings the list and the copy back.
	c.StopMember(still)
	again := c.RestartMember(t, still)
	eventually(t, time.Minute, name+" writing everything again", func() bool {
		got, err := clients[well].OthersLack(t.Context())
		info, listed := kept.Info(t.Context())
		return err == nil && listed == nil && len(info.Cluster.Replicas) == 2 && len(again.StoppedWrites()) == 0 &&
			len(got.Lacking)+len(got.Stopped)+len(got.Untold)+len(got.Unlisted) == 0 && len(got.Heard) == 2
	})
}

// heardPastAStoppedList asks member i ten times over, each time within ten seconds, for what the leader
// of the list of streams and that of stream answer.
func heardPastAStoppedList(t *testing.T, i int, q *js.Queue, stream, reader string) {
	t.Helper()
	client, err := jsapi.Embedded().Client(q.Conn())
	if err != nil {
		t.Fatal(err)
	}
	meta, metaErr := jsapi.NewMeta(client)
	leader, err := jsapi.NewLeader(client, stream)
	if err = errors.Join(metaErr, err); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		var named, reads, listed bool
		err := errors.Join(
			meta.StreamNames(ctx, func(name string) error { named = named || name == stream; return nil }),
			meta.ConsumerNames(ctx, stream, func(name string) error { reads = reads || name == reader; return nil }),
			meta.Consumers(ctx, stream, func(c jsapi.Consumer) error { listed = listed || c.Name == reader; return nil }))
		_, lastErr := leader.Last(ctx, stream+".letter")
		cancel()
		if err != nil || !named || !reads || !listed || lastErr != nil {
			t.Fatalf("through member %d: the stream listed %t, its reader named %t and listed %t (%v), its newest letter read: %v",
				i, named, reads, listed, err, lastErr)
		}
	}
}

// THE ONLY WHOLE COPY IS READ AND KEPT WHERE THE LIST OF STREAMS STOPPED. Its raft group runs, so it
// is written. Taken for one that stands still, it lost its lead and its reader to a short copy, and
// none of 800 letters was read (measured).
//
// The short ones can't be refilled while that member refuses every change of a group, and it can't be
// restarted while they lack what it holds, nor steps aside. So each says that it is to be restarted
// itself, need not wait for that member, and is filled as it starts. Then that one steps aside.
//
// NOT PARALLEL, as the case above. Mutation: take every copy of a member whose list stopped for one
// that stands still; have a short one wait for its restart, or tell anybody to; leave nobody told that
// the others are short; or have that member step aside whatever they lack.
func TestTheOnlyWholeCopyIsKeptWhereTheListStopped(t *testing.T) {
	const stream, reader, all = "MAIL", "one", 800
	c := StartCluster(t, 3, js.Config{SyncAlways: true, RefillSettled: time.Second})
	leads := leaderOf(t, c)
	whole := (leads + 1) % 3
	others := []int{leads, (leads + 2) % 3}
	names := func(members ...int) (out []string) {
		for _, member := range members {
			out = append(out, c.Configs[member].ServerName)
		}
		slices.Sort(out)
		return out
	}
	name := names(whole)[0]
	conn, api := memberAPI(t, c, whole)
	queues := map[int]*js.Queue{whole: c.Client(t, whole)}
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream}, Replicas: 3, MaxBytes: 1 << 20}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	for i := range all {
		if _, err := api.Publish(t.Context(), stream, append(bytes.Repeat([]byte("m"), 90), fmt.Sprint(i)...), jetstream.WithRetryAttempts(50)); err != nil {
			t.Fatalf("write letter %d: %v", i, err)
		}
	}
	letters, err := api.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{Durable: reader, AckPolicy: jetstream.AckExplicitPolicy, MaxAckPending: all})
	if err != nil {
		t.Fatalf("make the reader: %v", err)
	}
	var asked time.Time
	eventually(t, time.Minute, name+" leading the stream and the reader", func() bool {
		stands, reads := c.Servers[whole].LeadsStream(stream), c.Servers[whole].LeadsConsumer(stream, reader)
		if (!stands || !reads) && time.Since(asked) > time.Second { //fixedwait:measure how often it is asked again
			asked = time.Now()
			if !stands {
				askToLead(t, conn, stream, name)
			}
			if !reads {
				askConsumerToMove(t, conn, stream, reader, name)
			}
		}
		return stands && reads
	})
	aboutToGo(t, c.Client(t, others[1])) // Until its copy is short: with every copy whole that member would step aside.
	stopsList(t, c, whole, leads, queues[whole])
	for _, member := range others {
		restartShort(t, c, api, member, stream)
	}
	opens := func(member int) {
		queues[member] = c.Client(t, member)
		queues[member].RefillShortCopies(t.Context())
	}
	for _, member := range others {
		opens(member)
	}
	// Which each says once it found it for a minute: many looks, any of which would give the lead away.
	says := func(member int, what string) {
		t.Helper()
		eventually(t, 3*time.Minute, fmt.Sprintf("member %d's alarm to say %q", member, what), func() bool {
			short := queues[member].ShortCopies()
			return len(short) == 1 && short[0].Member == name && strings.Contains(short[0].Refill, what)
		})
	}
	for _, member := range others {
		says(member, "have short copies: restart member "+names(others...)[0])
	}
	got := map[string]bool{}
	eventually(t, time.Minute, "every letter read", func() bool {
		batch, err := letters.Fetch(all, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			return false
		}
		for m := range batch.Messages() {
			got[string(m.Data())] = m.Ack() == nil
		}
		return len(got) == all
	})
	finds := func(member int, want shortcopy.Others) {
		t.Helper()
		found, err := queues[member].OthersLack(t.Context())
		if err != nil || !maps.EqualFunc(found.Lacking, want.Lacking, slices.Equal) || !slices.Equal(found.Unlisted, want.Unlisted) ||
			!slices.Equal(found.Fuller, want.Fuller) || len(found.Aside) != len(want.Aside) || len(found.Stopped)+len(found.Untold)+len(found.CopyFirst) > 0 || len(found.Heard) != 2 {
			t.Errorf("member %d finds of the others %+v (%v), want %+v", member, found, err, want)
		}
	}
	short := map[string][]string{stream: names(others...)}
	finds(whole, shortcopy.Others{Lacking: short})
	slices.SortFunc(others, func(a, b int) int { return strings.Compare(names(a)[0], names(b)[0]) })
	fuller := []int{whole}
	for i, member := range others {
		if i > 0 {
			says(member, "restart this member, which is then filled at its start")
		}
		finds(member, shortcopy.Others{Unlisted: []string{name}, Fuller: names(fuller...)})
		c.StopMember(member)
		c.restartServer(t, member)
		opens(member)
		eventually(t, time.Minute, fmt.Sprintf("member %d's copy whole", member), func() bool { return len(queues[member].ShortCopies()) == 0 })
		// A silent alarm isn't enough: a start that was told of no short copy fills none, and the alarm takes a minute to find it.
		dir := filepath.Join(c.Configs[member].StoreDir, "jetstream", "$G", "streams", stream)
		if got := sequencesIn(t, stream, dir); len(got) != all {
			t.Errorf("member %d holds %d of the %d letters after its restart", member, len(got), all)
		}
		fuller = append(fuller, member)
	}
	eventually(t, stepping, name+" aside once the others' copies are whole", func() bool { return queues[whole].SteppedAside().Off })
	for _, member := range others {
		finds(member, shortcopy.Others{Aside: []string{name}})
	}
	finds(whole, shortcopy.Others{})
}
