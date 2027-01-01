package engine

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// unledReaders has srv say of every reader of stream that nobody leads it.
func unledReaders(t *testing.T, srv *externaltest.Server, stream string) *jsapitest.Held {
	t.Helper()
	return jsapitest.AnswerAll(t, srv.NATS(), jsapitest.ConsumerInfo(stream, ">"), (*jsapitest.Read).Leaderless,
		nats.Token(externaltest.Token))
}

// onBrokerOf runs change on srv's own streams, as whoever runs that broker may.
func onBrokerOf(t *testing.T, srv *externaltest.Server, change func(natsjs.JetStream) error) {
	t.Helper()
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := natsjs.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if err := change(js); err != nil {
		t.Fatal(err)
	}
}

// A NODE STARTS BESIDE A LOG THAT IS LED AND WHOSE READER ISN'T, as after a whole fleet restarted, when each
// reader still elects. It waits [jetstream]'s bound for it and no lookup's half minute, says so ONCE for the
// whole start and warns of nothing, and serves the log once its reader has a leader. NOT PARALLEL: it reads the
// process's log.
//
// UNTIL THEN IT SERVES ITS ROWS, which were held against the log's leader, and no read that needs a record they lack:
// as a running node does that lost its reader's leader.
//
// Mutations: end the start on a reader without a leader, as before; never place a reader that was left to the
// loop, and the record is never read; begin its loop's failures at a warning.
func TestANodeStartsBesideAReaderWithoutALeader(t *testing.T) { //nolint:paralleltest // it reads the process's log
	e, srv, again := engineWithRecords(t)
	tracker := worklet.Domain{}
	waitApplied(t, e.core.Load().log.Domain(tracker.Name())) // its rows lack nothing of the log
	var held *jsapitest.Held
	logs := captureLogs(t)
	began := time.Now()
	next := again(func(*config.Bootstrap) { held = unledReaders(t, srv, tracker.Stream().Name) })
	if took := time.Since(began); took > jsprovision.LookupBudget { //fixedwait:measure a start waits three seconds for the reader, and a lookup's budget is thirty
		t.Errorf("the node started after %s, want it not to wait a lookup's budget for its reader", took)
	}
	running := next.core.Load().log.Domain(tracker.Name())
	if running.consumer.Placed() {
		t.Fatal("premise: a reader that nobody leads is placed")
	}
	waitUntil(t, 60*time.Second, "its loop to ask for the reader too", func() bool {
		_, failing := running.runner.Fault(time.Now().Add(statelog.ApplyRetryBudget))
		return failing
	})
	latest := func() error {
		_, err := running.reader.Read(t.Context(), statelog.Query{Level: statelog.ReadLinearizable}, func(*sql.Tx) error { return nil })
		return err
	}
	waitUntil(t, 60*time.Second, "the node to admit seats by the rows it has", hydrated(t, next))
	if err := latest(); err != nil {
		t.Errorf("rows that lack nothing of the log are refused: %v", err)
	}
	wrote := writesOne(t, running)
	if err := latest(); err == nil {
		t.Error("a log is read as it is now from rows that lack its last record")
	}
	if running.consumer.Placed() {
		t.Error("premise: a reader that nobody leads is placed")
	}
	held.Release()
	waitUntil(t, 60*time.Second, "the record to be read once the reader has a leader", func() bool {
		return running.runner.Committed().Seq >= wrote && latest() == nil
	})
	var later [][]any
	for _, line := range logs.records(t) {
		msg, _ := line["msg"].(string)
		switch {
		case msg == "statelog_readers_later":
			domains, _ := line["domains"].([]any)
			later = append(later, domains)
		case line["level"] == "WARN" && (strings.HasPrefix(msg, "statelog_") || strings.HasPrefix(msg, "jetstream_")):
			t.Errorf("a reader that elects for some seconds is a warning: %v", line)
		}
	}
	if len(later) != 1 || !slices.Equal(later[0], []any{tracker.Name()}) {
		t.Errorf("the start names the logs whose reader comes later as %v, want one line with %s alone", later, tracker.Name())
	}
}

// A LOG WITHOUT A LEADER OVER A ROW THAT CAN'T BE READ IS SAID AS THE ROW'S, which somebody has to repair: a leader comes
// by itself. The loop reads the row first and asks for a reader only from there, and whichever comes back first, the log is
// served once both have.
//
// Mutation: ask for the reader before the row is read, and the log has one that nobody told where to begin.
func TestADamagedRowIsSaidBeforeAMissingLeader(t *testing.T) {
	t.Parallel()
	for name, rowFirst := range map[string]bool{"the row reads first": true, "a leader comes first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, srv, again := engineWithRecords(t)
			tracker := e.core.Load().log.Domain(worklet.Domain{}.Name())
			file := e.backends.Store.ReplicatedFile()
			unled := jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(tracker.spec.Name), nats.Token(externaltest.Token))
			next := again(func(*config.Bootstrap) { setGenerations(t, file, unreadablePlace, []*runningLog{tracker}) })
			out := next.core.Load().log.Domain(tracker.domain.Name())
			retention := quietRetention(t, next)
			namesTheRow := func(when string) {
				t.Helper()
				a, up := alarmOf(retention.Report(t.Context()), statelog.KindLogStopped)
				if said := out.runner.LostSaid(time.Now()); !up || !standsOn(a, out.domain.Name()) || said == "" ||
					!strings.Contains(a.Detail, said) || strings.Contains(a.Detail, "leader") {
					t.Errorf("%s log_stopped stands on %+v, want it to name the row that can't be read: %s", when, a, said)
				}
				if out.consumer.Placed() {
					t.Errorf("%s the log has a reader, want none before its row says from where", when)
				}
			}
			waitUntil(t, 30*time.Second, "the loop to ask for the row again", out.runner.StaysUnplaced)
			namesTheRow("without a leader")
			if rowFirst {
				execsOnRows(t, next.backends, placesRow(out.spec.Name))
				waitUntil(t, 60*time.Second, "the row to be read", func() bool { return out.runner.Lost() == nil })
				unled.Release()
			} else {
				unled.Release()
				waitUntil(t, 60*time.Second, "the log to answer as led", func() bool {
					stats, err := out.log.Stats(t.Context())
					return err == nil && stats.Led
				})
				namesTheRow("with a leader")
				execsOnRows(t, next.backends, placesRow(out.spec.Name))
			}
			waitUntil(t, 60*time.Second, "the log to be served", func() bool {
				return readOfLog(t, out) == nil && hydrated(t, next)()
			})
			if !out.consumer.Placed() {
				t.Error("the log is served with a reader that isn't placed")
			}
		})
	}
}

// A READER THAT THE BROKER REFUSES FOR GOOD IS SAID WITH WHAT TO CHANGE where only the loop asks for it, since
// nobody led its log as the node started: on the node's own status and in what `crewlet retention status` says
// stands, in the words that a start ends with. The loop asks on, and needs no restart once it is changed.
//
// Mutation: hand on the broker's own words alone, and neither says what to change.
func TestAReaderRefusedAfterTheStartSaysWhatToChange(t *testing.T) {
	t.Parallel()
	_, srv, again := engineWithRecords(t)
	tracker := worklet.Domain{}
	stream := tracker.Stream().Name
	var unled, refused *jsapitest.Held
	next := again(func(*config.Bootstrap) {
		onBrokerOf(t, srv, func(js natsjs.JetStream) error {
			var gone error
			s, err := js.Stream(t.Context(), stream)
			if err != nil {
				return err
			}
			for name := range s.ConsumerNames(t.Context()).Name() {
				if strings.HasPrefix(name, "statelog__") {
					gone = errors.Join(gone, s.DeleteConsumer(t.Context(), name))
				}
			}
			return gone
		})
		unled = jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(stream), nats.Token(externaltest.Token))
		refused = jsapitest.AnswerAll(t, srv.NATS(), jsapitest.ConsumerCreate(stream), func(r *jsapitest.Read) error {
			return r.Refuse(server.NewJSMaximumConsumersLimitError())
		}, nats.Token(externaltest.Token))
	})
	retention := quietRetention(t, next)
	unled.Release()
	words := strings.TrimSpace(jsprovision.ConsumerRefusal(stream,
		&natsjs.APIError{Code: 400, ErrorCode: natsjs.JSErrCodeMaximumConsumersLimit, Description: "maximum consumers limit reached"}))
	if words == "" {
		t.Fatal("premise: a server's limit of consumers says nothing of what to change")
	}
	waitUntil(t, 2*time.Minute, "the node's status to say what to change", func() bool {
		rows := next.StateLogStatus(t.Context())
		i := slices.IndexFunc(rows, func(row ReplicationStatus) bool { return row.Name == tracker.Name() })
		return i >= 0 && !rows[i].Ready && strings.Contains(rows[i].Detail, words)
	})
	if a, up := alarmOf(retention.Report(t.Context()), statelog.KindLogStopped); !up || !standsOn(a, tracker.Name()) ||
		!strings.Contains(a.Detail, words) {
		t.Errorf("log_stopped stands on %+v, want the tracker's log with what to change: %s", a, words)
	}
	asked := refused.Count()
	waitUntil(t, 30*time.Second, "the loop to ask on", func() bool { return refused.Count() > asked })
	refused.Release()
	waitUntil(t, 60*time.Second, "the node to admit seats once the broker makes its reader", hydrated(t, next))
}

// WHAT MOVES A LOG'S READER WORKS ON ONE THAT NAMES NO CONSUMER YET: an adoption's reset of all of them, the
// reset before a single loop starts again, and a reanchor. Each places it before its loop runs.
//
// Mutation: refuse a reset of a reader nobody opened, and the reanchor commits nothing.
func TestAReaderNotPlacedYetIsMovedByARecovery(t *testing.T) {
	t.Parallel()
	tracker := worklet.Domain{}
	stream := tracker.Stream().Name
	for name, tc := range map[string]struct {
		recreated bool
		moves     func(t *testing.T, e *Engine, running *runningLog)
	}{
		"an adoption resets every reader": {moves: func(t *testing.T, e *Engine, running *runningLog) {
			s := e.core.Load().log
			s.resetConsumers(t.Context(), func(name string) (time.Time, error) {
				stats, err := s.Domain(name).log.Stats(t.Context())
				return stats.CreatedAt.UTC(), err
			})
			if !running.consumer.Placed() {
				t.Error("the reset left the reader without a consumer")
			}
			s.launchApplier(running.domain.Name())
		}},
		"one loop starts again": {moves: func(t *testing.T, e *Engine, running *runningLog) {
			e.core.Load().log.resumeApplier(t.Context(), running.domain.Name())
			if !running.consumer.Placed() {
				t.Error("the loop started again over a reader without a consumer")
			}
		}},
		"a reanchor": {recreated: true, moves: func(t *testing.T, e *Engine, running *runningLog) {
			view, err := e.ReanchorStatus(t.Context(), stream)
			if err != nil || view.Case != statelog.ReanchorRecreated {
				t.Fatalf("premise: the status says case %q (%v), want %s", view.Case, err, statelog.ReanchorRecreated)
			}
			if _, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, By: reanchorOperator,
				Confirm: statelog.ConfirmationOf(view.CreatedAt), Discard: true}); err != nil {
				t.Fatalf("a reanchor over a reader without a consumer: %v", err)
			}
			if !running.consumer.Placed() {
				t.Error("the reanchor left the reader without a consumer")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, srv, again := engineWithRecords(t)
			var held *jsapitest.Held
			next := again(func(*config.Bootstrap) {
				if tc.recreated {
					onBrokerOf(t, srv, func(js natsjs.JetStream) error { return js.DeleteStream(t.Context(), stream) })
				}
				held = unledReaders(t, srv, stream)
			})
			running := next.core.Load().log.Domain(tracker.Name())
			next.core.Load().log.haltApplier(tracker.Name())
			if running.consumer.Placed() {
				t.Fatal("premise: a reader that nobody leads is placed")
			}
			held.Release()
			tc.moves(t, next, running)
			waitUntil(t, 60*time.Second, "the log's rows to follow it again", running.runner.Drained)
			if err := readOfLog(t, running); err != nil {
				t.Errorf("a read of the log ends with %v", err)
			}
		})
	}
}
