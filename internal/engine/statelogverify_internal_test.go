package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// answeredVerification is a runner whose checkpoint verification answers
// established and err.
type answeredVerification struct{ established, err error }

func (a answeredVerification) VerifyCheckpoint(context.Context) (established, err error) {
	return a.established, a.err
}

// A DIVERGENCE WHOSE RECORD FAILED IS STILL NAMED. One verification can
// establish a divergence and fail to record it in the node's database. The
// verdict is held all the same and no later verification establishes it
// again, so a check that names it only on a clean answer never names it:
// boot's did. The failure is its own line, and a clean answer names nothing.
//
// NOT PARALLEL: it swaps the process-wide logger.
//
// Mutation: name the divergence only when the verification answered no
// error, or drop the warning, and a case goes red.
func TestADivergenceWhoseRecordFailedIsStillNamed(t *testing.T) {
	logs := captureLogs(t)
	s := &stateLog{nodeID: "node-a"}
	diverged := fmt.Errorf("%w: this node's checkpoint is at sequence 3", statelog.ErrLogDiverged)
	unrecorded := errors.New("statelog: record that the log diverged: the node's database refused the write")

	if err := s.verifyCheckpoint(t.Context(), "tracker", answeredVerification{established: diverged, err: unrecorded}); !errors.Is(err, unrecorded) {
		t.Errorf("a divergence whose record failed ends with %v, want %v", err, unrecorded)
	}
	lines := map[string]map[string]any{}
	for _, record := range logs.records(t) {
		if msg, _ := record["msg"].(string); msg != "" {
			lines[msg] = record
		}
	}
	if line := lines["statelog_log_diverged"]; line == nil || line["error"] != diverged.Error() ||
		line["domain"] != "tracker" {
		t.Errorf("a divergence whose record failed logged %v, want statelog_log_diverged "+
			"naming %q on tracker", line, diverged)
	}
	if line := lines["statelog_checkpoint_unverified"]; line == nil || line["error"] != unrecorded.Error() {
		t.Errorf("the failed record logged %v, want statelog_checkpoint_unverified naming %q",
			line, unrecorded)
	}

	before := len(logs.records(t))
	if err := s.verifyCheckpoint(t.Context(), "tracker", answeredVerification{}); err != nil {
		t.Errorf("a verification that found and failed nothing ends with %v", err)
	}
	for _, record := range logs.records(t)[before:] {
		if msg := record["msg"]; msg == "statelog_log_diverged" || msg == "statelog_checkpoint_unverified" {
			t.Errorf("a verification that found and failed nothing logged %v", record)
		}
	}
}

// verifies is a runner whose checkpoint verification is the function.
type verifies func(context.Context) error

func (v verifies) VerifyCheckpoint(ctx context.Context) (established, err error) { return nil, v(ctx) }

// says is a log whose members say stats of it, or nothing but err.
type says struct {
	stats jetstream.LogStats
	err   error
}

func (s says) AnyStats(context.Context) (jetstream.LogStats, error) { return s.stats, s.err }

// passesLost is how [jsapi.Leader.Passes] ends with ended where every pass was lost, the last one by why.
func passesLost(ended, why error) error {
	return fmt.Errorf("%w after 3 passes, the last: %w: %w", ended, jsapi.ErrPassLost, why)
}

// refusedPass is a log's leader refusing the reader of a pass.
var refusedPass = server.NewJSConsumerCreateError(errors.New("no space left on device"))

// ROWS THAT NOBODY HELD AGAINST THE LOG AT THEIR CHECKPOINT ARE NOT SERVED by a start, whichever way it learns that nobody
// did: a member says that the log's leader is gone, the question ends with that answer although another leads by now, or in
// silence while no member says anything, or over a connection that is down. AN ERROR THAT WAS ANSWERED is not that: the same record is answered so at every
// beat, and a log with one damaged file would be served never again.
//
// Mutations: take silence, or a connection found down, for an answer; go by what the members say alone; hold the rows back for any error, or for the
// deadline that an unreadable record's answer carries.
func TestAStartServesNoRowsThatNobodyHeldAtTheirCheckpoint(t *testing.T) {
	t.Parallel()
	led, unled, silent := says{stats: jetstream.LogStats{Led: true}}, says{}, says{err: nats.ErrTimeout}
	answers := func(err error) verifies {
		return func(context.Context) error {
			if err == nil {
				return nil
			}
			return fmt.Errorf("statelog: read the record at the checkpoint to verify it: %w", err)
		}
	}
	for name, tc := range map[string]struct {
		members says
		asked   verifies
		unheld  bool
	}{
		"the record is the one":        {led, answers(nil), false},
		"its leader goes meanwhile":    {unled, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, true},
		"another leader came since":    {led, answers(&natsjs.APIError{Code: 503, ErrorCode: 10008}), true},
		"nobody answers, nor a member": {silent, answers(context.DeadlineExceeded), true},
		"a request that timed out":     {silent, answers(nats.ErrTimeout), true},
		"its connection is down":       {silent, answers(nats.ErrDisconnected), true},
		"every pass over it is silent": {led, answers(passesLost(context.DeadlineExceeded, nats.ErrTimeout)), true},
		"every pass is refused":        {led, answers(passesLost(context.DeadlineExceeded, refusedPass)), true},
		"its file can't be read":       {led, answers(jsapi.ErrUnread), false},
		"asked again until the end":    {led, answers(fmt.Errorf("%w (before it: %w)", context.DeadlineExceeded, jsapi.ErrUnread)), false},
		"the leader refuses it":        {led, answers(&natsjs.APIError{Code: 500, ErrorCode: 10049}), false},
		"this node's database does":    {led, answers(errors.New("the node's database refused the write")), false},
		"it fails before the question": {led, answers(fmt.Errorf("%w: the node's database is locked", statelog.ErrUncompared)), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := &stateLog{nodeID: "node-a"}
				if unheld, err := s.unheldAtCheckpoint(t.Context(), "tracker", tc.members, tc.asked); err != nil || unheld != tc.unheld {
					t.Errorf("the rows are held back: %v, %v, want %v", unheld, err, tc.unheld)
				}
				ended, end := context.WithCancel(t.Context())
				end()
				if _, err := s.unheldAtCheckpoint(ended, "tracker", tc.members, tc.asked); !errors.Is(err, context.Canceled) {
					t.Errorf("a start that was called off goes on with %v", err)
				}
			})
		})
	}
}

// WHAT A BEAT'S QUESTION ENDED WITH KEEPS THE ROWS BACK ONLY WHERE NO LEADER ANSWERED IT, the beat's own end included, which
// a start's caller sees first. A record that its leader can't read was answered, also where the beat ended as it was asked again.
//
// NOR DID ONE ANSWER WHERE NOBODY WAS ASKED, this node's database having failed before.
//
// Mutations: go by the error alone once the beat is over; take the deadline beside an unread record for silence, or a
// refused pass for an answer; take what failed before the question for an answer.
func TestABeatKeepsRowsBackOnlyWhereNoLeaderAnswered(t *testing.T) {
	t.Parallel()
	ended, end := context.WithCancel(t.Context())
	end()
	for name, tc := range map[string]struct {
		ctx        context.Context
		err        error
		unanswered bool
	}{
		"the record is the one":                       {t.Context(), nil, false},
		"the same as the beat ends":                   {ended, nil, false},
		"nobody leads the log":                        {t.Context(), &natsjs.APIError{Code: 503, ErrorCode: 10008}, true},
		"silence":                                     {t.Context(), context.DeadlineExceeded, true},
		"silence until the beat ends":                 {ended, context.Canceled, true},
		"a pass broke off as the beat ended":          {ended, passesLost(context.Canceled, nats.ErrTimeout), true},
		"its connection is down":                      {t.Context(), nats.ErrDisconnected, true},
		"its file can't be read":                      {t.Context(), jsapi.ErrUnread, false},
		"its file can't be read until the beat ends":  {ended, fmt.Errorf("%w (before it: %w)", context.Canceled, jsapi.ErrUnread), false},
		"every pass over it is silent":                {t.Context(), passesLost(context.DeadlineExceeded, nats.ErrTimeout), true},
		"every pass over it is refused":               {t.Context(), passesLost(context.DeadlineExceeded, refusedPass), true},
		"this node's database refused what was found": {t.Context(), errors.New("the node's database refused the write"), false},
		"the trim's row can't be read":                {t.Context(), fmt.Errorf("%w: %w", statelog.ErrUncompared, jsapi.ErrUnread), true},
		"this node's database failed first":           {t.Context(), fmt.Errorf("%w: the node's database is locked", statelog.ErrUncompared), true},
	} {
		err := tc.err
		if err != nil {
			err = fmt.Errorf("statelog: read the record at the checkpoint to verify it: %w", err)
		}
		if got := unansweredAtCheckpoint(tc.ctx, err); got != tc.unanswered {
			t.Errorf("%s: no leader answered: %v, want %v", name, got, tc.unanswered)
		}
	}
}
