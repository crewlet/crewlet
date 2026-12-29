package statelog_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// interceptedQueue is a queue on a broker whose answers a case can stand in for
// ([jsapitest.Hold]).
func interceptedQueue(t *testing.T) (*externaltest.Server, *js.Queue) {
	t.Helper()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	q, err := js.Open(t.Context(), js.Config{URL: srv.URL(), Token: externaltest.Token})
	if err != nil {
		t.Fatalf("open the queue: %v", err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("stop the queue: %v", err)
		}
	})
	return srv, q
}

// cutOff is what a member of spec's log holds that hears from no other one from now on.
func cutOff(t *testing.T, srv *externaltest.Server, spec statelog.StreamSpec) *jsapitest.Copy {
	t.Helper()
	return jsapitest.CopyOf(t, srv.NATS(), spec.Name, nats.Token(externaltest.Token))
}

// refused has the broker refuse a write of log's, after which it goes by no word it has heard.
func refused(t *testing.T, log *js.DomainLog) {
	t.Helper()
	never := uint64(1 << 20)
	if _, _, err := log.Append(t.Context(), probePrefix+".object.refused", "refused", &never, []byte("{}")); err == nil {
		t.Fatal("premise: a write at a sequence that is no record's was taken")
	}
}

// ROWS COVER A SUBJECT BY THE WORD OF A LEADER THAT STILL LEADS: one that was replaced knows
// nothing of a peer's record since, and a write that finds nothing to publish would be answered
// from rows without it.
//
// Mutation: read the subject's last sequence from whoever takes itself for the leader.
func TestCoversHearsOfARecordPastAReplacedLeader(t *testing.T) {
	t.Parallel()
	srv, q := interceptedQueue(t)
	behind, peer := running(newWiredNode(t, q, "node-a")), running(newWiredNode(t, q, "node-b"))
	subject := statelog.Subject{Kind: "object", ID: "x"}
	first, err := peer.write(t.Context(), subject, statelog.Position{})
	if err != nil {
		t.Fatal(err)
	}
	if err = behind.runner.WaitReached(t.Context(), first.Position); err != nil {
		t.Fatal(err)
	}
	if err = behind.stop(); err != nil {
		t.Fatal(err)
	}
	old := cutOff(t, srv, behind.spec)
	second, err := peer.write(t.Context(), subject, first.Position)
	if err != nil {
		t.Fatal(err)
	}
	refused(t, behind.log)
	old.Leads(t)

	covered, err := behind.pub.Covers(t.Context(), subject, statelog.NewOpID(time.Now(), "covers"), behind.pub.Reached())
	var refusal *statelog.Unavailable
	if covered || !errors.As(err, &refusal) || refusal.Position != second.Position {
		t.Errorf("rows at %s, on a subject last written at %s = %v, %v; want them not to cover it",
			first.Position, second.Position, covered, err)
	}
}

// racedLog has a peer write between a decision and its append, and a leader that was replaced
// answer whoever asks why the append was refused.
type racedLog struct {
	statelog.Appender
	race func()
}

func (l *racedLog) Append(ctx context.Context, subject, msgID string, expect *uint64, body []byte) (uint64, bool, error) {
	if race := l.race; race != nil {
		l.race = nil
		race()
	}
	return l.Appender.Append(ctx, subject, msgID, expect, body)
}

// A WRITE REFUSED BECAUSE A PEER WAS FASTER IS DECIDED AGAIN, also where a leader that was
// replaced answers first: by its copy the subject ends before what the write's own rows hold of
// it, which on a healthy log means that a store and a stream were restored out of step.
//
// Mutation: read the subject's last sequence from whoever takes itself for the leader.
func TestALostRaceIsNoTornRestorePastAReplacedLeader(t *testing.T) {
	t.Parallel()
	srv, q := interceptedQueue(t)
	log := &racedLog{}
	node := running(newWiredNodeWith(t, q, "node-a", wiredOptions{appender: func(to statelog.Appender) statelog.Appender {
		log.Appender = to
		return log
	}}))
	peer := running(newWiredNode(t, q, "node-b"))
	subject := statelog.Subject{Kind: "object", ID: "x"}
	first, err := node.write(t.Context(), subject, statelog.Position{})
	if err != nil {
		t.Fatal(err)
	}
	old := cutOff(t, srv, node.spec)
	second, err := node.write(t.Context(), subject, first.Position)
	if err != nil {
		t.Fatal(err)
	}
	log.race = func() {
		if _, err := peer.write(t.Context(), subject, second.Position); err != nil {
			t.Errorf("the peer's write: %v", err)
		}
		old.Leads(t)
	}
	if third, err := node.write(t.Context(), subject, second.Position); err != nil || third.Position.Seq != second.Position.Seq+2 {
		t.Errorf("the write that lost its race to the peer's = %s, %v; want it applied right after the peer's, past %s",
			third.Position, err, second.Position)
	}
}

// A STATE LOG IS READ TO ITS END, not to where a leader that was replaced ends.
//
// Mutation: take whoever takes itself for the leader at its word.
func TestAStateLogIsReadToItsEndPastAReplacedLeader(t *testing.T) {
	t.Parallel()
	srv, q := interceptedQueue(t)
	spec := ensureWiredLog(t, q)
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	put := func(node string) {
		t.Helper()
		subject, opID := fencedProbe{}.EvictionSubject(node), newOp(0, node)
		payload := evictionRecord(statelog.Stamp{Writer: "node-b", Gen: 1}, subject,
			statelog.ScopeSet{Paths: []string{subject.String()}}, opID, "evict")
		if _, _, err := log.Append(t.Context(), probePrefix+"."+subject.String(), opID, nil,
			testSigner(t, fencedProbe{}).Seal(payload)); err != nil {
			t.Fatal(err)
		}
	}
	put("before")
	old := cutOff(t, srv, spec)
	put("since")
	refused(t, log)
	old.Leads(t)

	s, err := statelog.NewStandings(t.Context(), fencedProbe{}, spec,
		statelog.StandingOf(log, testVerifier(t, fencedProbe{})), store.ReplicatedReader{})
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"since", "before"} {
		if word, found, err := s.Evicted(t.Context(), node); err != nil || !found || !word {
			t.Errorf("the log's word on the node named %q = %v, %v, %v; want its record found", node, word, found, err)
		}
	}
}
