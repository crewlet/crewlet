package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// checkpointReads stands between a node and the leader of one log, for what it is told of the record at its checkpoint.
type checkpointReads struct {
	led     atomic.Bool   // whether the log's info names a leader
	unread  atomic.Uint64 // the record whose file the leader can't read, or none
	another atomic.Uint64 // the record in whose place the leader has one of another instant, or none
	remade  atomic.Bool   // whether the log was deleted and made again under its name, an hour later
	loses   atomic.Int32  // from which question about a message on, counted down, the log has no leader, or none

	before func(*Engine) // what the node does once more before it is stopped, or nil
}

// standsIn has every question about stream answered by c from now on.
func (c *checkpointReads) standsIn(t *testing.T, srv *externaltest.Server, stream string) {
	t.Helper()
	jsapitest.AnswerAll(t, srv.NATS(), jsapitest.StreamInfo(stream), func(r *jsapitest.Read) error {
		if !c.led.Load() {
			return r.Unled()
		}
		if c.remade.Load() {
			return r.Changed(func(info *server.StreamInfo) { // as the engine stamps the log that it makes then
				info.Config.Metadata = statelog.StampCreatedAt(info.Config.Metadata, info.Created.Add(time.Hour))
			})
		}
		return r.Pass()
	}, nats.Token(externaltest.Token))
	jsapitest.AnswerAll(t, srv.NATS(), jsapitest.MsgGet(stream), func(r *jsapitest.Read) error {
		if c.loses.Load() > 0 && c.loses.Add(-1) == 0 {
			c.led.Store(false)
		}
		if !c.led.Load() {
			return r.Leaderless()
		}
		var asked server.JSApiMsgGetRequest
		if err := json.Unmarshal(r.Request(), &asked); err != nil {
			return err
		}
		if at := c.unread.Load(); at != 0 && asked.Seq == at {
			return r.Refuse(server.NewJSNoMessageFoundError()) // as a server says whose store failed it
		}
		if at := c.another.Load(); at != 0 && asked.Seq == at {
			return anotherInstant(r)
		}
		return r.Pass()
	}, nats.Token(externaltest.Token))
}

// anotherInstant answers a read of one record with the one there, stored an hour later, as a log built anew holds it.
func anotherInstant(r *jsapitest.Read) error {
	reply, err := r.Truth()
	if err != nil {
		return err
	}
	var held server.JSApiMsgGetResponse
	if err := json.Unmarshal(reply, &held); err != nil || held.Message == nil {
		return fmt.Errorf("decode the record %q: %w", reply, err)
	}
	held.Message.Time = held.Message.Time.Add(time.Hour)
	body, err := json.Marshal(held)
	if err != nil {
		return err
	}
	return r.Say(body)
}

// startsBesideAStandIn starts a node again that has project ENG, with c between it and its tracker log's leader, and answers
// the log as the node runs it and the record at its checkpoint. first is what happens to the stopped node before that.
func startsBesideAStandIn(t *testing.T, c *checkpointReads, unread bool, first ...func(b *config.Bootstrap, at uint64)) (next *Engine, running *runningLog, at uint64) {
	t.Helper()
	e, srv, again := engineWithRecords(t)
	// Known before: a first write to an object reads the checkpoint's record itself.
	if res, err := writesProject(t, e, "before", "ENG"); err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("write a project: %+v, %v", res, err)
	}
	if c.before != nil {
		c.before(e)
	}
	tracker := worklet.Domain{}
	if at = e.core.Load().log.Domain(tracker.Name()).runner.Stance().At.Seq; at == 0 {
		t.Fatal("premise: a node with a project stands at a record")
	}
	if unread {
		c.unread.Store(at)
	}
	next = again(func(b *config.Bootstrap) {
		for _, do := range first {
			do(b, at)
		}
		c.standsIn(t, srv, tracker.Stream().Name)
	})
	return next, next.core.Load().log.Domain(tracker.Name()), at
}

// A NODE SERVES THE ROWS IT HAS BESIDE A RECORD AT ITS CHECKPOINT THAT THE LOG'S LEADER CAN'T READ, whether the log had a
// leader only since it started, or the record became unreadable as it ran: a coherent read is served, a write of what it
// knows is decided, AND NOTHING PAST THE CHECKPOINT IS APPLIED until that record reads, which the node says by the record
// (`log_stopped`) and not as a broker it can't reach. A LEADER THAT GOES IN THE MIDDLE OF THE QUESTION answered nothing, so
// the rows stay unserved, at its first word and once it had said that it finds no record there.
//
// Mutations: release the rows only by a record that was read; release them for any error; let the applier go on beside it.
func TestANodeServesItsRowsBesideACheckpointThatCantBeRead(t *testing.T) {
	t.Parallel()
	c := &checkpointReads{}
	next, running, at := startsBesideAStandIn(t, c, false)
	s := next.core.Load().log
	if !running.unverified.Load() {
		t.Fatal("premise: the rows of a node that started with no leader wait to be held")
	}
	writes := func() error { return s.identityFor(running.domain, running.runner).Truncated() }

	c.unread.Store(at)
	for name, question := range map[string]int32{"at the first question": 1, "once it found no record there": 2} {
		func() {
			s.publishing.Lock() // Between two beats: this one is made here.
			defer s.publishing.Unlock()
			running.unjudged.Store(false) // What the node had read was judged, which the checkpoint doesn't follow from.
			c.led.Store(true)
			c.loses.Store(question)
			beat, cancel := context.WithTimeout(t.Context(), beatTerm)
			defer cancel()
			look := looksAt(beat, []*runningLog{running}, nil)[0]
			if look.err != nil {
				t.Fatalf("premise: %s, the beat finds a leader: %v", name, look.err)
			}
			s.beatOn(beat, running, look, beatReading{at: time.Now(), rowsErr: errors.New("not asked for here")})
			if c.led.Load() {
				t.Fatalf("premise: the leader went %s", name)
			}
			if !running.unverified.Load() {
				t.Errorf("a beat whose leader went %s releases rows that nobody held against the log", name)
			}
		}()
	}
	if err := writes(); !errors.Is(err, errUnverified) {
		t.Errorf("a write then is refused over %v, want it to wait as the reads do", err)
	}

	c.led.Store(true)
	waitUntil(t, 60*time.Second, "the rows to be served beside a record that can't be read", func() bool { return readOfLog(t, running) == nil })
	if _, _, _, _, err := running.log.At(t.Context(), at); !errors.Is(err, jsapi.ErrUnread) {
		t.Fatalf("premise: the record at %d is answered with %v, want %v", at, err, jsapi.ErrUnread)
	}
	if err := writes(); err != nil {
		t.Errorf("a write beside it is refused over %v", err)
	}
	waitUntil(t, 60*time.Second, "the applier to be held by the record it can't read, and to say so", func() bool {
		said, held := running.runner.Retrying(time.Now().Add(statelog.ApplyRetryBudget)) // as it says once that is over
		return held && said.At.Seq == at && strings.Contains(said.Why, jsapi.ErrUnread.Error())
	})
	if res, err := writesProject(t, next, "beside", "ENG"); err != nil || res.Outcome != statelog.OutcomePending {
		t.Errorf("a write beside it ends with %+v, %v, want it on the log and not applied", res, err)
	}
	if now := running.runner.Stance().At.Seq; now != at {
		t.Errorf("the applier stands at %d beside it, want it still at %d", now, at)
	}

	c.unread.Store(0)
	waitUntil(t, 60*time.Second, "the node to apply it and to admit seats once the record reads", func() bool {
		return running.runner.Stance().At.Seq > at && hydrated(t, next)()
	})
	c.unread.Store(running.runner.Stance().At.Seq)
	func() {
		s.publishing.Lock()
		defer s.publishing.Unlock()
		if err := s.verifyCheckpoint(t.Context(), running.domain.Name(), running.runner); !errors.Is(err, jsapi.ErrUnread) {
			t.Fatalf("premise: a running node's checkpoint is verified with %v, want %v", err, jsapi.ErrUnread)
		}
	}()
	s.publishPositions(t.Context())
	if err := errors.Join(readOfLog(t, running), writes()); err != nil {
		t.Errorf("a node whose checkpoint's record became unreadable as it ran refuses what it served before: %v", err)
	}
}

// A NODE WHOSE OWN DATABASE FAILS BEFORE THE LOG IS ASKED SERVES NO ROWS OF IT, however it started and however healthy the
// log's leader is: nobody held them against the log, which here is another one. Once the database answers, the log is asked,
// and the reads are refused over what it says.
//
// Mutation: take the database's failure for an answer of the log.
func TestANodeThatCouldNotAskTheLogServesNoneOfItsRows(t *testing.T) {
	t.Parallel()
	for name, led := range map[string]bool{"started with a leader": true, "started without one": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rename := func(db *store.DB, from, to string) {
				if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
					_, err := tx.ExecContext(t.Context(), "ALTER TABLE "+from+" RENAME TO "+to)
					return err
				}); err != nil {
					t.Fatalf("rename %s to %s: %v", from, to, err)
				}
			}
			c := &checkpointReads{}
			c.led.Store(led)
			next, running, _ := startsBesideAStandIn(t, c, false, func(b *config.Bootstrap, at uint64) {
				c.another.Store(at)
				db, err := store.OpenNode(t.Context(), b.Store.Path, storeOptions(b, 0))
				if err != nil {
					t.Fatal(err)
				}
				rename(db, "statelog_diverged", "out_of_reach")
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			})
			s := next.core.Load().log
			c.led.Store(true)
			for range 2 {
				func() {
					s.publishing.Lock() // Between two beats: this one is made here.
					defer s.publishing.Unlock()
					running.unjudged.Store(false) // What the node had read was judged, which the checkpoint doesn't follow from.
					beat, cancel := context.WithTimeout(t.Context(), beatTerm)
					defer cancel()
					look := looksAt(beat, []*runningLog{running}, nil)[0]
					if look.err != nil {
						t.Fatalf("premise: the beat finds a leader: %v", look.err)
					}
					if err := s.verifyCheckpoint(beat, running.domain.Name(), running.runner); !errors.Is(err, statelog.ErrUncompared) {
						t.Fatalf("premise: the checkpoint is verified with %v, want %v", err, statelog.ErrUncompared)
					}
					s.beatOn(beat, running, look, beatReading{at: time.Now(), rowsErr: errors.New("not asked for here")})
				}()
				if err := readOfLog(t, running); err == nil {
					t.Fatal("a beat that never asked the log has its rows served")
				}
				if err := s.identityFor(running.domain, running.runner).Truncated(); !errors.Is(err, errUnverified) {
					t.Errorf("a write then is refused over %v, want it to wait as the reads do", err)
				}
			}

			rename(s.db, "out_of_reach", "statelog_diverged")
			waitUntil(t, 60*time.Second, "the log to be asked, and its reads to be refused over the record it holds", func() bool {
				var refused *statelog.Refused
				return errors.As(readOfLog(t, running), &refused) && refused.Code == statelog.RefuseWrongStream
			})
		})
	}
}

// A NODE THAT SERVES ITS ROWS BESIDE A RECORD THAT NOBODY COULD READ STOPS ONCE IT READS AS ANOTHER ONE, as of a log built
// anew, however it started: serving them unverified ends with the first answer that they are of another log. AND THEY GO NO
// FURTHER THAN THIS NODE MEANWHILE: it takes no snapshot of them, one that stands at that record is taken by nobody, neither
// while it can't be read nor afterwards, and nothing is reanchored on them.
//
// Mutations: take a record of another instant at the checkpoint for the one the rows consumed; take a snapshot whose record
// can't be read for one that follows the log.
func TestANodeThatServedBesideAnUnreadRecordStopsAtAnother(t *testing.T) {
	t.Parallel()
	for name, led := range map[string]bool{"started with a leader": true, "started without one": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &checkpointReads{}
			c.led.Store(led)
			var copied statelog.Manifest
			c.before = func(e *Engine) {
				snap := donatesTo(t, e.core.Load().log, t.TempDir())
				waitUntil(t, 60*time.Second, "the node to take a snapshot before it stops", func() (taken bool) {
					var err error
					copied, err = snap.Take(t.Context())
					return err == nil
				})
			}
			next, running, at := startsBesideAStandIn(t, c, true)
			if running.unverified.Load() == led {
				t.Fatalf("premise: the rows wait to be held: %v", !led)
			}
			c.led.Store(true)
			waitUntil(t, 60*time.Second, "the rows to be served beside a record that can't be read", func() bool { return readOfLog(t, running) == nil })

			s := next.core.Load().log
			snap := donatesTo(t, s, t.TempDir())
			waitUntil(t, 60*time.Second, "a snapshot to be skipped, since the log goes on past the record nobody can read", func() bool {
				_, err := snap.Take(t.Context())
				why, skipped := statelog.Skipped(err)
				return skipped && (why == statelog.SkipUnhydrated || why == statelog.SkipLagging)
			})
			if _, refused, unread := s.weighCopy(t.Context(), s.openLogs(), copied); refused != nil || !errors.Is(unread, jsapi.ErrUnread) {
				t.Errorf("a snapshot at that record is weighed as %v (%v), want it taken by nobody while the record can't be read", refused, unread)
			}
			reanchors := func() error {
				_, err := next.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator})
				return err
			}
			if said, told := statelog.Tell(reanchors()); !told || !strings.Contains(said, "holds the record at this node's checkpoint couldn't be read") {
				t.Errorf("a reanchor of them is answered %q, want it refused until the record reads", said)
			}

			c.another.Store(at)
			c.unread.Store(0)
			waitUntil(t, 60*time.Second, "its reads to be refused once the record is another one", func() bool {
				var refused *statelog.Refused
				return errors.As(readOfLog(t, running), &refused) && refused.Code == statelog.RefuseWrongStream
			})
			if res, err := writesProject(t, next, "beside another", "ENG"); !errors.Is(err, statelog.ErrLogDiverged) {
				t.Errorf("a write then ends with %+v, %v, want it refused over %v", res, err, statelog.ErrLogDiverged)
			}
			if now := running.runner.Stance().At.Seq; now != at {
				t.Errorf("the applier stands at %d then, want it still at %d", now, at)
			}
			if _, refused, unread := s.weighCopy(t.Context(), s.openLogs(), copied); unread != nil || refused == nil ||
				!strings.Contains(refused.Error(), "holds another record") {
				t.Errorf("the snapshot taken before is weighed as %v (%v), want it refused over that record", refused, unread)
			}
			_, err := snap.Take(t.Context())
			if _, skipped := statelog.Skipped(err); !skipped {
				t.Errorf("a snapshot then ends with %v, want none taken", err)
			}
		})
	}
}

// A RECORD THAT CAN'T BE READ RELEASES NO ROWS OF ANOTHER LOG: where the log was deleted and made again under its name, its
// leader says so by the instant it was made, which is judged before the record is asked for, however the node started. The
// reads stay refused, as another log's, and no write is taken.
//
// Mutation: don't compare the instant the log was made, as the node starts and on a beat.
func TestANodeServesNoneOfItsRowsBesideAnUnreadRecordOfALogMadeAnew(t *testing.T) {
	t.Parallel()
	for name, led := range map[string]bool{"started with a leader": true, "started without one": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &checkpointReads{}
			c.led.Store(led)
			c.remade.Store(true)
			next, running, at := startsBesideAStandIn(t, c, true)
			c.led.Store(true)
			waitUntil(t, 60*time.Second, "the reads to be refused as of another log", func() bool {
				err := readOfLog(t, running)
				if err == nil {
					t.Fatal("rows of a log that was made anew since are served")
				}
				var refused *statelog.Refused
				return errors.As(err, &refused) && refused.Code == statelog.RefuseWrongStream
			})
			if _, _, _, _, err := running.log.At(t.Context(), at); !errors.Is(err, jsapi.ErrUnread) {
				t.Fatalf("premise: the record at %d is answered with %v, want %v", at, err, jsapi.ErrUnread)
			}
			next.core.Load().log.publishPositions(t.Context()) // A beat that has heard all of it.
			if err := readOfLog(t, running); err == nil {
				t.Error("a beat beside the unread record has the rows served")
			}
			if res, err := writesProject(t, next, "onto another", "ENG"); !errors.Is(err, statelog.ErrStreamRecreated) {
				t.Errorf("a write ends with %+v, %v, want it refused over %v", res, err, statelog.ErrStreamRecreated)
			}
			if now := running.runner.Stance().At.Seq; now != at {
				t.Errorf("the applier stands at %d, want it still at %d", now, at)
			}
		})
	}
}
