package jetstreamtest

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// WHAT IS READ GOES ON PAST A COPY THAT STANDS STILL. Its member goes on leading the consumers it led
// and serving those that it holds alone, and hears of nothing new: without this the letters
// below waited for as long as anybody looked (measured, 270 s), and the watches heard nothing.
// Here every letter and every watch gets through with nobody restarted. And though the copy holds
// what the others have dropped since, none is told that they lack it: whoever would stop another
// member is told which one to restart first. That no lead goes to such a copy is [shortcopy]'s to
// hold, since the looks that would give it away can't be seen from here.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead isn't.
//
// Mutation: don't ask the servers what they still write, give up none of the copy's consumers, or
// leave the ones it holds alone.
func TestWhatIsReadGoesOnPastACopyThatStandsStill(t *testing.T) {
	const stream, reader, still = "STANDS", "one", 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	name := c.Configs[still].ServerName
	conn, api := memberAPI(t, c, 0)
	kept, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream + ".>"},
		Replicas: 3, MaxBytes: 256 << 20})
	if err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	write := func(subject string, data []byte) {
		t.Helper()
		if _, err := api.Publish(t.Context(), stream+"."+subject, data, jetstream.WithRetryAttempts(50)); err != nil {
			t.Fatalf("write %s: %v", subject, err)
		}
	}
	for range 100 {
		write("dropped", nil)
	}
	letters, err := api.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{Durable: reader, FilterSubject: stream + ".letter",
		AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("make the reader: %v", err)
	}
	// Watches as a node opens them, each kept by one member that the server draws.
	var mu sync.Mutex
	heard := map[int]string{}
	watches := 0
	watch := func() {
		t.Helper()
		id := watches
		watches++
		w, err := kept.OrderedConsumer(t.Context(), jetstream.OrderedConsumerConfig{FilterSubjects: []string{stream + ".watched"},
			DeliverPolicy: jetstream.DeliverNewPolicy})
		if err != nil {
			t.Fatalf("open watch %d: %v", id, err)
		}
		reads, err := w.Consume(func(m jetstream.Msg) {
			mu.Lock()
			defer mu.Unlock()
			heard[id] = string(m.Data())
		})
		if err != nil {
			t.Fatalf("read watch %d: %v", id, err)
		}
		t.Cleanup(reads.Stop)
	}
	watchesThere := func() (n int) {
		t.Helper()
		listed := kept.ListConsumers(t.Context())
		for info := range listed.Info() {
			if info.Name != reader && info.Cluster != nil && info.Cluster.Leader == name {
				n++
			}
		}
		if err := listed.Err(); err != nil {
			t.Fatalf("list the watches: %v", err)
		}
		return n
	}
	for watches < 6 || watchesThere() == 0 {
		if watches == 60 {
			t.Fatalf("%s got none of 60 watches", name)
		}
		watch()
	}
	var asked time.Time
	eventually(t, time.Minute, name+" leading the reader and not the stream", func() bool {
		leads := c.Servers[still].LeadsStream(stream)
		info, err := letters.Info(t.Context())
		reads := err == nil && info.Cluster != nil && info.Cluster.Leader == name
		if (leads || !reads) && time.Since(asked) > time.Second { //fixedwait:measure how often it is asked again
			asked = time.Now()
			if leads {
				askToLead(t, conn, stream, c.Configs[0].ServerName)
			}
			if !reads {
				askConsumerToMove(t, conn, stream, reader, name)
			}
		}
		return !leads && reads
	})

	broker := c.Client(t, still)
	mend := brokertest.Unopenable(t, c.Configs[still].StoreDir, stream)
	for range 48 { // A new file is due every few MiB.
		write("big", make([]byte, 512<<10))
	}
	eventually(t, time.Minute, name+" writing the stream no more", func() bool { return len(broker.StoppedWrites()) == 1 })
	mend()
	leader := slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(stream) })
	if leader < 0 || leader == still {
		t.Fatalf("member %d leads the stream, want one of the two that write it", leader)
	}
	// The others drop a hundred messages that the copy goes on holding.
	if err := kept.Purge(t.Context(), jetstream.WithPurgeSubject(stream+".dropped")); err != nil {
		t.Fatalf("drop the messages: %v", err)
	}

	began := time.Now()
	write("letter", []byte("new"))
	eventually(t, time.Minute, "the letter read", func() bool {
		batch, err := letters.Fetch(1, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			return false // Nobody leads the reader while it moves.
		}
		for m := range batch.Messages() {
			return string(m.Data()) == "new" && m.Ack() == nil
		}
		return false
	})
	t.Logf("the letter was read after %v", time.Since(began)) //fixedwait:measure said for whoever reads the log
	round := 0
	eventually(t, time.Minute, "every watch hearing what is new", func() bool {
		round++
		write("watched", fmt.Append(nil, round))
		mu.Lock()
		defer mu.Unlock()
		return len(heard) == watches
	})
	t.Logf("%d watches heard what is new after %v", watches, time.Since(began)) //fixedwait:measure said for whoever reads the log

	for i := range c.Servers {
		want := map[string][]string{stream: {name}}
		if i == still {
			want = nil
		}
		got, err := c.Client(t, i).OthersLack(t.Context())
		if err != nil || !maps.EqualFunc(got.Stopped, want, slices.Equal) || len(got.Lacking)+len(got.Untold) > 0 || len(got.Heard) != 2 {
			t.Errorf("member %d finds %+v (%v), want %v stopped alone, and both others heard", i, got, err, want)
		}
	}

	// Only its start brings the copy back.
	leads := c.Client(t, leader)
	c.StopMember(still)
	again := c.RestartMember(t, still)
	eventually(t, time.Minute, name+"'s copy written again", func() bool {
		got, err := leads.OthersLack(t.Context())
		return err == nil && len(got.Lacking)+len(got.Stopped)+len(got.Untold) == 0 && len(got.Heard) == 2 && len(again.StoppedWrites()) == 0
	})
}
