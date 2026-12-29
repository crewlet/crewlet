package engine

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// aReplacedLeadersLog is a state log of two records on which a leader answers first that was
// replaced before the second.
func aReplacedLeadersLog(t *testing.T) *runningLog {
	t.Helper()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	q, err := jetstream.Open(t.Context(), jetstream.Config{URL: srv.URL(), Token: externaltest.Token})
	if err != nil {
		t.Fatalf("open the queue: %v", err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("stop the queue: %v", err)
		}
	})
	const stream = "CREWLET_REPLACED_LEADER"
	if err = q.EnsureDomainStream(t.Context(), jetstream.DomainStream{Name: stream, Subjects: []string{"replaced.>"},
		MaxBytes: 1 << 20, Duplicates: time.Minute}); err != nil {
		t.Fatal(err)
	}
	log, err := q.DomainLog(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	put := func(id string) {
		t.Helper()
		if _, _, err := log.Append(t.Context(), "replaced."+id, id, nil, []byte(id)); err != nil {
			t.Fatal(err)
		}
	}
	put("before")
	old := jsapitest.CopyOf(t, srv.NATS(), stream, nats.Token(externaltest.Token))
	put("since")
	// A REFUSED WRITE has the log go by no word it has heard from the leader.
	never := uint64(1 << 20)
	if _, _, err := log.Append(t.Context(), "replaced.refused", "refused", &never, []byte("refused")); err == nil {
		t.Fatal("premise: a write at a sequence that is no record's was taken")
	}
	old.Leads(t)
	return &runningLog{domain: iamdomain.Domain{}, log: log}
}

// A STATE LOG ENDS WHERE A LEADER THAT STILL LEADS SAYS.
//
// Mutation: take the end from whoever takes itself for the leader.
func TestALogsEndIsReadPastAReplacedLeader(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.core.Store(&core{log: &stateLog{logs: newLogSet([]*runningLog{aReplacedLeadersLog(t)})}})
	if end, err := e.IdentityLogEnd(t.Context()); err != nil || end != 2 {
		t.Errorf("the end = %d, %v; want 2, written since the leader that answered first was replaced", end, err)
	}
}

// A LOG IS NOT CUT SHORT WHERE A LEADER THAT WAS REPLACED ENDS: the record a peer stands at is
// there, and this node's writes go on.
//
// Mutation: take "no such record" from whoever takes itself for the leader.
func TestAPeerPastAReplacedLeaderIsNotPastTheLog(t *testing.T) {
	t.Parallel()
	found, settled, err := judgePeer(t.Context(), aReplacedLeadersLog(t), "node-b", coord.DomainPosition{Seq: 2},
		truncationReading{first: 1, last: 1})
	if err != nil || found != nil || !settled {
		t.Errorf("a peer at the log's second record = %+v, %v, %v; want nothing found, for good", found, settled, err)
	}
}
