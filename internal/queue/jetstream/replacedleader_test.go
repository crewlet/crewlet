package jetstream

import (
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// cutOff is what a member of stream's group holds that hears from no other one from now on.
func cutOff(t *testing.T, ns *server.Server, stream string) *jsapitest.Copy {
	t.Helper()
	return jsapitest.CopyOf(t, ns, stream, nats.Token(leaderReadsToken))
}

// A DEAD LETTER KEPT SINCE A LEADER WAS REPLACED IS THERE, whoever answers first: a replay would
// leave it for the next start, and a drop say that there is none and leave it lying.
//
// Mutation: take "nothing at this sequence" from whoever takes itself for the leader.
func TestADeadLetterIsFoundPastAReplacedLeader(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	subject := topics.DeadLetter("replaced.letters", "grp")
	stream, err := q.streamFor(t.Context(), subject)
	if err != nil {
		t.Fatal(err)
	}
	old := cutOff(t, ns, stream)
	for _, id := range []string{"read", "dropped"} {
		if _, err := q.KeepDeadLetter(t.Context(), subject, id, []byte("{}"), []byte(id)); err != nil {
			t.Fatal(err)
		}
	}
	kept, err := q.DeadLettersOn(t.Context(), subject)
	if err != nil || len(kept) != 2 {
		t.Fatalf("premise: %d dead letters on %s, %v; want two", len(kept), subject, err)
	}

	t.Run("read", func(t *testing.T) {
		old.Leads(t)
		if frame, held, err := q.DeadLetterFrame(t.Context(), subject, kept[0].Seq); err != nil || !held || string(frame) != "read" {
			t.Errorf("the frame of a dead letter = %q, %v, %v; want it read", frame, held, err)
		}
	})
	t.Run("dropped", func(t *testing.T) {
		old.Leads(t)
		if err := q.DropDeadLetter(t.Context(), subject, kept[1].Seq); err != nil {
			t.Fatal(err)
		}
		if left, err := q.DeadLettersOn(t.Context(), subject); err != nil || len(left) != 1 || left[0].Seq != kept[0].Seq {
			t.Errorf("the dead letters once one was dropped = %+v, %v; want the other one alone", left, err)
		}
	})
}

// A LOG'S READS ARE THE WORD OF A LEADER THAT STILL LEADS: a subject's last sequence, a record,
// the next one, and where the log ends, each asked while one that was replaced answers first.
//
// Mutations: ask for the subject's last message alone; take "nothing there" from whoever takes
// itself for the leader; take an info from one that hears nobody.
func TestALogIsReadPastAReplacedLeader(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]func(t *testing.T, log *DomainLog) (seq uint64, err error){
		"a subject's last sequence": func(t *testing.T, log *DomainLog) (uint64, error) {
			seq, _, err := log.LastSeq(t.Context(), "crewlet.probe.log.object.x")
			return seq, err
		},
		"a record": func(t *testing.T, log *DomainLog) (uint64, error) {
			_, _, _, held, err := log.At(t.Context(), 2)
			if !held {
				return 0, err
			}
			return 2, err
		},
		"the next record": func(t *testing.T, log *DomainLog) (uint64, error) {
			seq, _, err := log.Next(t.Context(), "crewlet.probe.log.>", 2)
			return seq, err
		},
		"its end": func(t *testing.T, log *DomainLog) (uint64, error) { return log.End(t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ns, q := accountQueue(t, probeDomain())
			log, err := q.DomainLog(t.Context(), probeDomain().Name)
			if err != nil {
				t.Fatal(err)
			}
			put := func(id string) {
				t.Helper()
				if _, _, err := log.Append(t.Context(), "crewlet.probe.log.object.x", id, nil, []byte(id)); err != nil {
					t.Fatal(err)
				}
			}
			put("before")
			old := cutOff(t, ns, probeDomain().Name)
			put("since")
			log.proof.End() // what it heard from the leader as it was opened
			old.Leads(t)
			if got, err := read(t, log); err != nil || got != 2 {
				t.Errorf("%s = %d, %v; want 2, stored since the leader that answered first was replaced", name, got, err)
			}
		})
	}
}
