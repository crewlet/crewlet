package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// refsAlarm is code_refs_near_limit among alarms, and whether it fires.
func refsAlarm(alarms []statelog.Alarm) (statelog.Alarm, bool) {
	for _, a := range alarms {
		if a.Kind == statelog.KindCodeRefsNearLimit {
			return a, true
		}
	}
	return statelog.Alarm{}, false
}

// THE REFS ALARM IS MEASURED ON THE TRIM'S TICK, never on a report: ten
// evaluations between two ticks read the rows once, at the tick, and each
// carries its figure with the bound and window it was judged at. A tick whose
// read fails leaves no figure to judge, nor the last one, and logs once: the
// alarm is unjudged, so it stands as it stood, and so it is before the first tick.
//
// Mutation: read the rows in retention.reading rather than on the tick — ten
// reads, red; keep the last figure when a read fails — the alarm stands, red;
// don't say that the read failed — the alarm is judged by nothing, red;
// leave the bound or the window out of the reading — the detail names no
// bound, red.
func TestTheRefsAlarmIsMeasuredOnTheTrimTick(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var (
		reads int
		fail  error
		logs  bytes.Buffer
	)
	r := onDutysClock(&retention{
		logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		refs: func(context.Context, time.Time) (gitlet.RefsNear, bool, error) {
			reads++
			if fail != nil {
				return gitlet.RefsNear{}, false, fail
			}
			return gitlet.RefsNear{Repos: 1, Worst: "web", Live: 60_000, Recent: 45_000}, true, nil
		},
	})
	now := time.Now().UTC()
	evaluate := func() (alarm statelog.Alarm, firing bool) {
		for range 10 {
			alarm, firing = refsAlarm(statelog.Evaluate(r.reading(ctx, now, 0, false, nodesRead{})))
		}
		return alarm, firing
	}
	unjudged := func() bool {
		return slices.Contains(statelog.Unjudged(r.reading(ctx, now, 0, false, nodesRead{})),
			statelog.AlarmRef{Kind: statelog.KindCodeRefsNearLimit})
	}

	if _, firing := evaluate(); firing || reads != 0 {
		t.Fatalf("before the trim's first tick the alarm fires %v after %d read(s), want silent after none",
			firing, reads)
	}
	if !unjudged() {
		t.Error("before the trim's first tick the alarm is judged, by nothing")
	}
	r.measureRefs(ctx) // the tick
	if unjudged() {
		t.Error("after a tick that read the rows the alarm is unjudged")
	}
	alarm, firing := evaluate()
	if !firing || reads != 1 {
		t.Fatalf("after one tick and ten evaluations the alarm fires %v after %d read(s), want it firing "+
			"after the tick's one", firing, reads)
	}
	want := fmt.Sprintf("1 repository(ies) set refs so fast that they reach the %d-ref bound within 14 days "+
		"unless refs are deleted (the most: web, 60000 live and 45000 set in the last 14 days)",
		gitlet.MaxRefsPerRepo)
	if !strings.HasPrefix(alarm.Detail, want) {
		t.Errorf("the alarm says %q, want it to begin %q: the bound and the window it was judged at", alarm.Detail,
			want)
	}

	fail = errors.New("the estate could not be read")
	r.measureRefs(ctx)
	if _, firing := evaluate(); firing || reads != 2 {
		t.Fatalf("after a tick whose read failed the alarm fires %v after %d read(s), want silent after the "+
			"tick's one more", firing, reads)
	}
	if !unjudged() {
		t.Error("after a tick whose read failed the alarm is judged, by nothing")
	}
	if got := strings.Count(logs.String(), `"msg":"code_refs_near_limit_unread"`); got != 1 {
		t.Errorf("a tick whose read failed, and ten evaluations after it, logged code_refs_near_limit_unread "+
			"%d time(s), want once: %s", got, logs.String())
	}
}

// THE REFS ALARM FIRES ON A RUNNING NODE (alarmwiring_internal_test.go's
// rule): a data node whose repository holds more than half the ref bound live,
// all set within the lifecycle's window, raises code_refs_near_limit through
// the retention loop the engine built — the trim tick measures, the report
// carries it. The rows are seeded directly: no push could make that bulk in
// reasonable time.
//
// Mutation: drop the measurement from retention.evaluate — silent, red; drop
// the refs field from startRetention's literal — silent, red; drop
// retention.reading's copy — silent, red.
func TestTheRefsNearLimitAlarmFiresOnARunningNode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := newSandboxNode(t, parseCompany(t, codeReposDoc(webRepo(""), "")))
	servesCodeReads(t, e)
	reconciled(t, e)
	web := mustRepo(t, e, "web").ID
	r := quietRetention(t, e)

	past := gitlet.MaxRefsPerRepo/2 + 1
	if err := e.backends.Store.Replicated().Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `WITH RECURSIVE k(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM k
			WHERE i + 1 < ?) INSERT INTO code_refs (repo_id, ref, target, position, at)
			SELECT ?, printf('refs/heads/b%06d', i), ?, 1, ? FROM k`, past, web, strings.Repeat("1", 40),
			store.EncodeTime(time.Now().Add(-time.Hour))); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE code_repos SET refs = refs + ? WHERE id = ?`, past, web)
		return err
	}); err != nil {
		t.Fatalf("seed web's refs: %v", err)
	}
	if _, firing := refsAlarm(r.Report(ctx).Alarms); firing {
		t.Fatal("the alarm fires before the trim's tick measured the seeded refs: a report read the rows")
	}

	r.evaluate(ctx)
	alarm, firing := refsAlarm(r.Report(ctx).Alarms)
	if !firing {
		t.Fatalf("after the trim's tick the node's report carries no %s for web, %d live refs every one "+
			"set within %s", statelog.KindCodeRefsNearLimit, past, gitlet.RefExpiry)
	}
	if want := fmt.Sprintf("(the most: web, %d live and %d set", past, past); !strings.Contains(alarm.Detail,
		want) {
		t.Errorf("the alarm says %q, want web's figures %q", alarm.Detail, want)
	}
}
