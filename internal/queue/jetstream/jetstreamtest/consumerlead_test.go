package jetstreamtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A MAILBOX'S CONSUMER IS NOT LEFT TO A SHORT COPY. Its leader hands out from its own copy
// and steps over what that lacks, and a letter its consumer was past is deleted from the
// whole copies too. Here the member that lost a block of letters is given each consumer on
// purpose, twice, with nobody asking for letters: it gives them up by itself each time, and
// every letter is handed out once. A consumer that never handed any out is no case here: the
// server places it by the short copy in the very step that elects it.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead isn't.
//
// Mutation: give no consumer up in shortcopy's record, and the short member keeps them.
func TestAConsumerIsNotLeftToAShortCopy(t *testing.T) {
	const mail, letters, taken, short = "SHORT_MAIL", 300, 5, 1
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, 0)
	readers := []string{"one", "two"}
	mailboxOf(t, api, mail, readers, letters)
	had := map[string]map[uint64]bool{}
	for _, reader := range readers {
		had[reader] = map[uint64]bool{}
		lettersFor(t, api, mail, reader, had[reader], taken)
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
	restartShort(t, c, api, short, mail)

	name := c.Configs[short].ServerName
	// wins is how often the short member was given each consumer, and led by whom it is.
	wins, led := map[string]int{}, map[string]string{}
	back := func() bool {
		for _, reader := range readers {
			if wins[reader] < 2 || led[reader] == name {
				return false
			}
		}
		return true
	}
	deadline := time.After(time.Minute)           //fixedwait:liveness
	ask := time.NewTicker(500 * time.Millisecond) //fixedwait:liveness
	defer ask.Stop()
	for !back() {
		select {
		case adv := <-elected:
			led[adv.Consumer] = adv.Leader
			if adv.Leader == name {
				wins[adv.Consumer]++
			}
		case <-ask.C:
			for _, reader := range readers {
				if wins[reader] < 2 && led[reader] != name {
					askConsumerToMove(t, conn, mail, reader, name)
				}
			}
		case <-deadline:
			t.Fatalf("a minute later the short %s has won the consumers %v times, and they are led by %v", name, wins, led)
		}
	}
	for _, reader := range readers {
		lettersFor(t, api, mail, reader, had[reader], letters/len(readers))
	}
}

// ackWait is how long a reader has for a letter of a mailbox: a batch of a hundred takes it
// a second or two on a busy machine.
const ackWait = time.Minute

// mailboxOf is a stream of three copies that drops a letter once its reader has
// acknowledged it, with letters of 64 KiB, the readers' in turn: a few blocks of 8 MiB.
func mailboxOf(t *testing.T, api jetstream.JetStream, name string, readers []string, letters int) {
	t.Helper()
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"}, Replicas: 3,
		Retention: jetstream.WorkQueuePolicy}); err != nil {
		t.Fatalf("make the mailbox: %v", err)
	}
	for _, reader := range readers {
		if _, err := api.CreateConsumer(t.Context(), name, jetstream.ConsumerConfig{Durable: reader, FilterSubject: name + "." + reader,
			AckPolicy: jetstream.AckExplicitPolicy, AckWait: ackWait, MaxAckPending: 10000}); err != nil {
			t.Fatalf("make reader %s: %v", reader, err)
		}
	}
	letter := make([]byte, 64<<10)
	for i := range letters {
		if _, err := api.Publish(t.Context(), name+"."+readers[i%len(readers)], letter); err != nil {
			t.Fatalf("letter %d: %v", i, err)
		}
	}
}

// lettersFor takes letters for reader until it was handed want of them or none comes any more.
// had holds each letter it was handed, true once the acknowledgement was confirmed: one that
// comes again after that fails the test. The consumer may move at any moment, which whole
// copies' counts can cause too: with nobody leading it a fetch fails at once, a letter lost on
// its way to the reader comes again only after ackWait, and one whose acknowledgement was
// taken and the confirmation lost never does.
func lettersFor(t *testing.T, api jetstream.JetStream, mailbox, reader string, had map[uint64]bool, want int) {
	t.Helper()
	consumer, err := onceLed(func() (jetstream.Consumer, error) { return api.Consumer(t.Context(), mailbox, reader) })
	if err != nil {
		t.Fatalf("open reader %s: %v", reader, err)
	}
	pace := time.NewTicker(50 * time.Millisecond) //fixedwait:liveness
	defer pace.Stop()
	quiet := time.NewTimer(ackWait + 15*time.Second) //fixedwait:liveness
	defer quiet.Stop()
	for more := true; more && len(had) < want; {
		batch, err := consumer.Fetch(min(100, want-len(had)), jetstream.FetchMaxWait(5*time.Second))
		if err != nil {
			t.Fatalf("take letters for %s: %v", reader, err)
		}
		for m := range batch.Messages() {
			at, err := m.Metadata()
			if err != nil {
				t.Fatal(err)
			}
			if had[at.Sequence.Stream] {
				t.Errorf("reader %s was handed letter %d again after its acknowledgement", reader, at.Sequence.Stream)
			}
			err = m.DoubleAck(t.Context())
			if err != nil {
				t.Logf("acknowledge letter %d: %v", at.Sequence.Stream, err)
			}
			had[at.Sequence.Stream] = err == nil
			quiet.Reset(ackWait + 15*time.Second)
		}
		select {
		case <-pace.C:
		case <-quiet.C:
			more = false
		}
	}
	if len(had) != want {
		t.Errorf("reader %s was handed %d letters, want %d", reader, len(had), want)
	}
}

// onceLed asks until the answer isn't that nobody leads, for a minute at most, and answers the last one. A stream or a reader
// whose lead has just moved has one that names itself, and beside it a member that lost the old one and hasn't heard of the new:
// that member says so at once (nats-server v2.15.4, jetstream_cluster.go isGroupLeaderless), and the first answer counts.
func onceLed[T any](ask func() (T, error)) (got T, err error) {
	for deadline := time.Now().Add(time.Minute); ; {
		got, err = ask()
		if refused, is := errors.AsType[*jetstream.APIError](err); !is || refused.ErrorCode != clusterNotAvailable ||
			time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			return got, err
		}
		time.Sleep(50 * time.Millisecond) //fixedwait:liveness
	}
}

// ONLY THE ANSWER THAT NOBODY LEADS IS ASKED AGAIN. Any other, and that one a minute later, is the test's to fail on.
//
// Mutations: take the first answer; ask again over any error; ask without end.
func TestWhatNobodyLeadsIsAskedForAgain(t *testing.T) {
	t.Parallel()
	unled := &jetstream.APIError{Code: 503, ErrorCode: clusterNotAvailable}
	for name, c := range map[string]struct {
		first []error // what is answered before then, which stays
		then  error
		asked time.Duration
	}{
		"led at once":             {},
		"led at the third answer": {first: []error{unled, fmt.Errorf("ask: %w", unled)}, asked: 100 * time.Millisecond},
		"no such reader":          {then: jetstream.ErrConsumerNotFound},
		"gone by the time it led": {first: []error{unled}, then: jetstream.ErrConsumerNotFound, asked: 50 * time.Millisecond},
		"never led":               {then: unled, asked: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began, asks := time.Now(), 0
				_, err := onceLed(func() (int, error) {
					if asks++; asks <= len(c.first) {
						return 0, c.first[asks-1]
					}
					return asks, c.then
				})
				if took := time.Since(began); !errors.Is(err, c.then) || took != c.asked {
					t.Errorf("it's answered %v after %s, want %v after %s", err, took, c.then, c.asked)
				}
			})
		})
	}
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
