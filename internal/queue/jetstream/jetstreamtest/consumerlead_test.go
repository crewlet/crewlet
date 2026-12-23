package jetstreamtest

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A MAILBOX'S CONSUMER IS NOT LEFT TO A SHORT COPY. Its leader hands out from its own copy
// and steps over what that lacks, and a letter every consumer was past is deleted from the
// whole copies too. Here the member that lost a block of letters is given each consumer on
// purpose, with nobody asking for letters: it gives them up by itself, and every letter is
// handed out. A consumer that never handed any out is no case here: the server places it by
// the short copy in the very step that elects it.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead isn't.
//
// Mutation: give no consumer up in shortcopy's record, and the short member keeps them.
func TestAConsumerIsNotLeftToAShortCopy(t *testing.T) {
	const mail, letters, taken, short = "SHORT_MAIL", 300, 5, 1
	c := StartCluster(t, 3, js.Config{})
	conn, api := memberAPI(t, c, 0)
	readers := []string{"one", "two"}
	mailboxOf(t, api, mail, readers, letters)
	for _, reader := range readers {
		if got := lettersFor(t, api, mail, reader, taken); got != taken {
			t.Fatalf("reader %s was handed %d letters, want %d", reader, got, taken)
		}
	}
	elected := make(chan server.JSConsumerLeaderElectedAdvisory, 64)
	if _, err := conn.Subscribe(server.JSAdvisoryConsumerLeaderElectedPre+"."+mail+".*", func(m *nats.Msg) {
		var adv server.JSConsumerLeaderElectedAdvisory
		if json.Unmarshal(m.Data, &adv) == nil {
			elected <- adv
		}
	}); err != nil {
		t.Fatalf("listen for elections: %v", err)
	}
	c.StopMember(short)
	loseFirstBlock(t, c, short, mail)
	c.restartServer(t, short)

	name := c.Configs[short].ServerName
	led, after := map[string]bool{}, map[string]bool{}
	deadline := time.After(time.Minute)           //fixedwait:liveness
	ask := time.NewTicker(500 * time.Millisecond) //fixedwait:liveness
	defer ask.Stop()
	for len(after) < len(readers) {
		select {
		case adv := <-elected:
			if adv.Leader == name {
				led[adv.Consumer] = true
				delete(after, adv.Consumer)
			} else if led[adv.Consumer] {
				after[adv.Consumer] = true
			}
		case <-ask.C:
			for _, reader := range readers {
				if !led[reader] {
					askConsumerToMove(t, conn, mail, reader, name)
				}
			}
		case <-deadline:
			t.Fatalf("%s led %v; a minute later another member has %v of them back", name, led, after)
		}
	}
	for _, reader := range readers {
		if got := lettersFor(t, api, mail, reader, letters-taken); got != letters-taken {
			t.Errorf("reader %s was handed %d of the other %d letters", reader, got, letters-taken)
		}
	}
}

// mailboxOf is a stream of three copies that drops a letter once every reader has
// acknowledged it, with letters of 64 KiB: a few blocks of 8 MiB, the first read last.
func mailboxOf(t *testing.T, api jetstream.JetStream, name string, readers []string, letters int) {
	t.Helper()
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"}, Replicas: 3,
		Retention: jetstream.InterestPolicy}); err != nil {
		t.Fatalf("make the mailbox: %v", err)
	}
	for _, reader := range readers {
		if _, err := api.CreateConsumer(t.Context(), name, jetstream.ConsumerConfig{Durable: reader,
			AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Minute, MaxAckPending: 10000}); err != nil {
			t.Fatalf("make reader %s: %v", reader, err)
		}
	}
	letter := make([]byte, 64<<10)
	for i := range letters {
		if _, err := api.Publish(t.Context(), name+".letter", letter); err != nil {
			t.Fatalf("letter %d: %v", i, err)
		}
	}
}

// lettersFor takes letters for reader until want of them came, or none comes any more, and
// answers how many different ones did.
func lettersFor(t *testing.T, api jetstream.JetStream, mailbox, reader string, want int) int {
	t.Helper()
	consumer, err := api.Consumer(t.Context(), mailbox, reader)
	if err != nil {
		t.Fatalf("open reader %s: %v", reader, err)
	}
	seen := map[uint64]bool{}
	for empty := 0; len(seen) < want && empty < 3; empty++ {
		batch, err := consumer.Fetch(min(100, want-len(seen)), jetstream.FetchMaxWait(5*time.Second))
		if err != nil {
			t.Fatalf("take letters for %s: %v", reader, err)
		}
		for m := range batch.Messages() {
			at, err := m.Metadata()
			if err != nil {
				t.Fatal(err)
			}
			if err := m.DoubleAck(t.Context()); err != nil {
				t.Logf("acknowledge letter %d: %v", at.Sequence.Stream, err)
			}
			seen[at.Sequence.Stream], empty = true, -1
		}
	}
	return len(seen)
}

// askConsumerToMove asks a consumer's leader to hand its lead to the member name.
func askConsumerToMove(t *testing.T, conn *nats.Conn, stream, consumer, name string) {
	t.Helper()
	body, err := json.Marshal(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: name}})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishRequest(fmt.Sprintf(server.JSApiConsumerLeaderStepDownT, stream, consumer), conn.NewInbox(), body); err != nil {
		t.Fatalf("ask for %s to lead consumer %s: %v", name, consumer, err)
	}
}
