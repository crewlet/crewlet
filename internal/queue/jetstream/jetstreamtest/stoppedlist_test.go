package jetstreamtest

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// WHAT IS READ GOES ON PAST A MEMBER WHOSE LIST OF STREAMS STOPPED TOO, whichever stopped first. Its
// server can't say any more which copies it writes, refuses its member's every request, and says so
// to everybody else before a leader answers. Waiting for its word, 143 of 144 letters were never
// read, and every node was told that no other could be spared (measured).
//
// Here the letters get read, each other member is told which to restart first, and that one can ask
// how the streams it holds stand, though nobody can have them listed.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead isn't.
//
// Mutation: wait for the word of a server whose list stopped, or ask it to hand its reader over;
// have it list the streams; or don't say whose list stopped.
func TestWhatIsReadGoesOnPastAMemberWhoseListStopped(t *testing.T) {
	for name, listFirst := range map[string]bool{"its list first": true, "its copy first": false} {
		t.Run(name, func(t *testing.T) { readsPastAStoppedList(t, listFirst) })
	}
}

func readsPastAStoppedList(t *testing.T, listFirst bool) {
	const stream, reader = "STANDS", "one"
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	// The member that leads the list is stopped for a moment, so that the others vote. Everything
	// goes through the third one.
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
	var asked time.Time
	eventually(t, time.Minute, name+" leading the reader and not the stream", func() bool {
		stands := c.Servers[still].LeadsStream(stream)
		info, err := letters.Info(t.Context())
		reads := err == nil && info.Cluster != nil && info.Cluster.Leader == name
		if (stands || !reads) && time.Since(asked) > time.Second { //fixedwait:measure how often it is asked again
			asked = time.Now()
			if stands {
				askToLead(t, conn, stream, c.Configs[well].ServerName)
			}
			if !reads {
				askConsumerToMove(t, conn, stream, reader, name)
			}
		}
		return !stands && reads
	})

	stopsList := func() {
		t.Helper()
		mend := brokertest.UnwritableVote(t, c.Configs[still].StoreDir)
		c.StopMember(leads)
		eventually(t, time.Minute, name+" writing its list no more", func() bool {
			return slices.ContainsFunc(clients[still].StoppedWrites(), func(s stoppedwrites.Stop) bool { return s.Scope == stoppedwrites.Metadata })
		})
		mend()
		clients[leads] = c.RestartMember(t, leads)
	}
	if listFirst {
		stopsList()
	}
	mend := brokertest.Unopenable(t, c.Configs[still].StoreDir, stream)
	for range 48 { // A new file is due every few MiB.
		write("big", make([]byte, 512<<10))
	}
	// Nobody can say of a copy that it stopped where the list did before, so the copy itself is read.
	at, err := c.Servers[still].StoredThrough(stream)
	if err != nil {
		t.Fatalf("read %s's copy: %v", name, err)
	}
	write("big", nil)
	if now, err := c.Servers[still].StoredThrough(stream); err != nil || now != at {
		t.Fatalf("%s's copy went on from %d to %d (%v), want it to stand still", name, at, now, err)
	}
	if !listFirst {
		stopsList() // Before the others ask that member again, as a rule.
	}
	mend()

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

	for i, q := range clients {
		var stops, unlisted []string
		if i != still {
			stops, unlisted = []string{name}, []string{name}
		}
		var got shortcopy.Others
		eventually(t, time.Minute, "each member telling who to restart first", func() bool {
			var err error
			got, err = q.OthersLack(t.Context())
			return err == nil && slices.Equal(got.Stopped[stream], stops) && slices.Equal(got.Unlisted, unlisted) && len(got.Lacking)+len(got.Silent) == 0
		})
		if i != still {
			continue
		}
		// That member itself is judged by the streams it holds, which it can't have listed.
		meta, err := jsapi.NewMeta(q.JetStream())
		if err != nil {
			t.Fatal(err)
		}
		held := slices.Sorted(maps.Keys(got.Copies))
		for range 10 {
			var led []string
			err := meta.StreamsNamed(t.Context(), held, func(s jsapi.Stream) error {
				if s.Leader != "" && (s.Name != stream || s.Leader != name) {
					led = append(led, s.Name)
				}
				return nil
			})
			if err != nil || !slices.Contains(held, stream) || !slices.Equal(led, held) {
				t.Fatalf("%s holds %q and finds %q led (%v), want all, and %s by another member", name, held, led, err, stream)
			}
		}
	}

	// Only its start brings the list and the copy back.
	c.StopMember(still)
	again := c.RestartMember(t, still)
	eventually(t, time.Minute, name+" writing everything again", func() bool {
		got, err := clients[well].OthersLack(t.Context())
		info, listed := kept.Info(t.Context())
		return err == nil && listed == nil && len(info.Cluster.Replicas) == 2 && len(again.StoppedWrites()) == 0 &&
			len(got.Lacking)+len(got.Stopped)+len(got.Silent)+len(got.Unlisted) == 0
	})
}
