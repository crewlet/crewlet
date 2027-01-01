package engine

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
)

const twoRecordLog = "CREWLET_TWO_RECORDS"

// aLogOf is a state log on an external broker, and what adds a record to it.
func aLogOf(t *testing.T) (srv *externaltest.Server, log *jetstream.DomainLog, put func(id string)) {
	t.Helper()
	srv = externaltest.Start(t, queue.MaxPayloadBytes)
	q, err := jetstream.Open(t.Context(), jetstream.Config{URL: srv.URL(), Token: externaltest.Token})
	if err != nil {
		t.Fatalf("open the queue: %v", err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("stop the queue: %v", err)
		}
	})
	if err = q.EnsureDomainStream(t.Context(), jetstream.DomainStream{Name: twoRecordLog, Subjects: []string{"replaced.>"},
		MaxBytes: 1 << 20, Duplicates: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if log, err = q.DomainLog(t.Context(), twoRecordLog); err != nil {
		t.Fatal(err)
	}
	return srv, log, func(id string) {
		t.Helper()
		if _, _, err := log.Append(t.Context(), "replaced."+id, id, nil, []byte(id)); err != nil {
			t.Fatal(err)
		}
	}
}

// aReplacedLeadersLog is one of two records on which a leader answers first that was replaced before
// the second.
func aReplacedLeadersLog(t *testing.T) *runningLog {
	t.Helper()
	srv, log, put := aLogOf(t)
	put("before")
	old := jsapitest.CopyOf(t, srv.NATS(), twoRecordLog, nats.Token(externaltest.Token))
	put("since")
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

// A PEER FOUND BEFORE STAYS FOUND AS ITS DATABASE GOES BAD: its row then says what it last read, which is below the checkpoint
// it was found by. One whose row reads stands elsewhere since.
//
// Mutations: ask for the very place also of a damaged one; for no place of any.
func TestAPeerFoundBeforeStaysFoundOnceDamaged(t *testing.T) {
	t.Parallel()
	log, before := aReplacedLeadersLog(t), &statelog.Truncation{Peer: "node-b", Seq: 5, Last: 2}
	for name, tc := range map[string]struct {
		at    coord.DomainPosition
		found bool
	}{
		"where it was":                {coord.DomainPosition{Seq: 5}, true},
		"damaged, what it last read":  {coord.DomainPosition{Seq: 4, Unplaced: true}, true},
		"its row reads, and is lower": {coord.DomainPosition{Seq: 4}, false},
	} {
		got, settled, err := judgePeer(t.Context(), log, "node-b", tc.at, truncationReading{first: 1, last: 6, standing: before})
		if err != nil || (got != nil) != tc.found || settled {
			t.Errorf("%s: found %+v, settled %v, %v; want found: %v, and asked again", name, got, settled, err, tc.found)
		}
	}
}

// A FEED'S GROUP IS OPENED ON A LOG WITHOUT A LEADER, after the floor that the fleet recorded: any
// member's copy says that the log goes that far.
//
// Mutation: in [feedPosition.endsBefore] ask the leader for it.
func TestAMarkIsFollowedOnALogWithoutALeader(t *testing.T) {
	t.Parallel()
	srv, log, put := aLogOf(t)
	put("one")
	put("two")
	at := feedPosition{log: log, marks: memory.NewFleet(), stream: twoRecordLog, group: "readers",
		generation: func() (uint32, bool) { return 0, true }}
	if _, err := at.marks.RaiseFeedMark(t.Context(), coord.FeedMark{Stream: at.stream, Group: at.group, Floor: 1}); err != nil {
		t.Fatal(err)
	}
	jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(twoRecordLog), nats.Token(externaltest.Token))
	// HALF of what a lookup waits for a leader.
	opening, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if from := at.start(opening); from != 2 || opening.Err() != nil {
		t.Errorf("a group would start at %d (%v), want 2 before a lookup gives a leader up", from, opening.Err())
	}
}
