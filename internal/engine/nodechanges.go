package engine

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tracing"
	"github.com/crewlet/crewlet/internal/version"
)

// maxSettingsSaid is how many settings one start says one by one, and of more, how
// many: a file rewritten whole would push everything else that changed off a page.
const maxSettingsSaid = 20

// ranOn is one thing a start found this node running on: its release (name "") or a
// setting of its file. digest is empty where shown is the value itself, and given is
// false for a setting the file leaves to the build. Its zero is what one start of two
// did not have.
type ranOn struct {
	what                 types.NodeChange
	name                 string
	shown, digest, keyID string
	given                bool
}

// moved reports whether is is not what was. WHERE NEITHER FILE GAVE IT, the two builds'
// defaults differ, which is the release's change and not the file's. Two digests under
// different keys can't be compared: a fleet that lost its store may go by another first one.
func (was ranOn) moved(is ranOn) bool {
	return (was.given || is.given) &&
		(was.shown != is.shown || (was.keyID == is.keyID && was.digest != is.digest))
}

// sayWhatChanged says what this node runs on that its last start did not, one record
// each, then keeps what it runs on now. IN THAT ORDER, so a start cut short between the
// two says it again rather than never. The first start has nothing to compare with, and
// says nothing.
func (e *Engine) sayWhatChanged(ctx context.Context) {
	if e.boot == nil || !e.remembersChanges() {
		return
	}
	settings, err := e.boot.Settings()
	if err != nil {
		log.WarnContext(ctx, "node_changes_unread", "error", err.Error(), "detail", nodeChangesUnsaid)
		return
	}
	now := e.runsOnNow(settings)
	was, err := e.lastStart(ctx)
	if err != nil {
		log.WarnContext(ctx, "node_changes_unread", "error", err.Error(), "detail", nodeChangesUnsaid)
		return
	}
	if len(was) > 0 {
		for _, change := range changedSince(was, now) {
			if err := e.publishNodeChange(ctx, change); err != nil {
				log.WarnContext(ctx, "node_changes_unsaid", "error", err.Error(), "detail", nodeChangesUnsaid)
				return
			}
		}
	}
	if err := e.keepStart(ctx, now); err != nil {
		log.WarnContext(ctx, "node_changes_unkept", "error", err.Error(),
			"detail", "the next start says again what this one said")
	}
}

// remembersChanges reports whether e has what saying a change takes: the event log to say
// it to, and its own file to keep what it said last.
func (e *Engine) remembersChanges() bool {
	return e.backends != nil && e.backends.Store != nil && e.backends.Queue != nil
}

const nodeChangesUnsaid = "what changed on this node since its last start is not in the " +
	"event log; the next start compares with that one again"

// runsOnNow is this build's release and settings, each credential by its digest under the
// fleet's keyring. WITHOUT ONE A CREDENTIAL THAT MOVED GOES UNSAID: a digest under no key
// is one to guess the credential from.
func (e *Engine) runsOnNow(settings []config.NodeSetting) []ranOn {
	var key []byte
	var keyID string
	if e.keys != nil {
		ring, _ := e.keys.Sealing().Ring()
		key, keyID = ring.Derive("crewlet node settings"), cmp.Or(ring.DerivesFrom, ring.ActiveID)
	}
	out := []ranOn{{what: types.NodeRelease, shown: version.String(), given: true}}
	for _, s := range settings {
		on := ranOn{what: types.NodeSetting, name: s.Path, shown: s.Shown, given: s.Given}
		if s.Shown != s.Held && key != nil {
			mac := hmac.New(sha256.New, key)
			mac.Write([]byte(s.Held))
			on.digest, on.keyID = hex.EncodeToString(mac.Sum(nil)), keyID
		}
		out = append(out, on)
	}
	return out
}

// changedSince is each thing that moved between two starts, by path after the release,
// the settings past [maxSettingsSaid] as one count.
func changedSince(was, now []ranOn) []types.NodeChanged {
	type key struct {
		what types.NodeChange
		name string
	}
	before, after, either := map[key]ranOn{}, map[key]ranOn{}, map[key]bool{}
	for _, on := range was {
		k := key{on.what, on.name}
		before[k], either[k] = on, true
	}
	for _, on := range now {
		k := key{on.what, on.name}
		after[k], either[k] = on, true
	}
	var out []types.NodeChanged
	for k := range either {
		if old, is := before[k], after[k]; old.moved(is) {
			out = append(out, types.NodeChanged{What: k.what, Name: k.name, Before: old.shown, After: is.shown})
		}
	}
	slices.SortFunc(out, func(a, b types.NodeChanged) int {
		return cmp.Or(cmp.Compare(a.What, b.What), cmp.Compare(a.Name, b.Name))
	})
	settings := slices.IndexFunc(out, func(c types.NodeChanged) bool { return c.What == types.NodeSetting })
	if settings < 0 || len(out)-settings <= maxSettingsSaid {
		return out
	}
	more := len(out) - settings - maxSettingsSaid
	return append(out[:settings+maxSettingsSaid], types.NodeChanged{What: types.NodeSetting, More: more})
}

// lastStart is what this node's last start kept, nil where there was none.
func (e *Engine) lastStart(ctx context.Context) ([]ranOn, error) {
	var out []ranOn
	err := e.backends.Store.Read(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT what, name, shown, digest, key_id, given FROM node_last_start`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var on ranOn
			if err := rows.Scan(&on.what, &on.name, &on.shown, &on.digest, &on.keyID, &on.given); err != nil {
				return err
			}
			out = append(out, on)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("engine: read what this node last started on: %w", err)
	}
	return out, nil
}

// keepStart replaces what the last start kept by now.
func (e *Engine) keepStart(ctx context.Context, now []ranOn) error {
	err := e.backends.Store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM node_last_start`); err != nil {
			return err
		}
		for _, on := range now {
			if _, err := tx.ExecContext(ctx, `INSERT INTO node_last_start (what, name, shown, digest, key_id, given)
				VALUES (?, ?, ?, ?, ?, ?)`, on.what, on.name, on.shown, on.digest, on.keyID, on.given); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("engine: keep what this node started on: %w", err)
	}
	return nil
}

// publishNodeChange puts one change into the company's event log.
func (e *Engine) publishNodeChange(ctx context.Context, change types.NodeChanged) error {
	return e.publishOwn(ctx, events.New(change, tracing.TraceOf(ctx)))
}

// besideFor is how long a release a harness's runs reported stays one of those in use
// here: two in turn within it are boxes begun on each, side by side, not a change at
// every run.
const besideFor = 24 * time.Hour

// harnessReleases says a harness's release as its first run on another one reports it
// ([sandbox.HarnessReleases]).
type harnessReleases struct{ engine *Engine }

func (h harnessReleases) Ran(ctx context.Context, run sandbox.HarnessRan) {
	e := h.engine
	// WHAT IS INSTALLED IS THE BOX'S HOST'S: a run whose box another node holds says
	// nothing of this one.
	if (run.Node != "" && run.Node != e.selfNode()) || !e.remembersChanges() {
		return
	}
	e.harnessSeen.Lock()
	defer e.harnessSeen.Unlock()
	seen, err := e.releasesSeen(ctx, run.Harness, run.RunIn)
	if err == nil {
		if before := releaseBefore(seen, run); before != "" {
			err = e.publishNodeChange(ctx, types.NodeChanged{What: types.NodeHarnessRelease,
				Name: run.Harness, RunIn: run.RunIn, Before: before, After: run.Release})
		}
	}
	if err == nil {
		err = e.keepRelease(ctx, run)
	}
	if err != nil {
		log.WarnContext(ctx, "harness_release_unsaid", "harness", run.Harness, "run_in", run.RunIn,
			"release", run.Release, "error", err.Error(),
			"detail", "whether the harness's release changed here is not in the event log; its next run asks again")
	}
}

// releaseBefore is the release run's harness ran at before this one, "" where run says
// no change: it is the first known, the newest run's own, or in use beside it; or run
// began before the newest, and is older evidence.
func releaseBefore(seen map[string]time.Time, run sandbox.HarnessRan) string {
	newest := ""
	for release, began := range seen {
		if newest == "" || began.After(seen[newest]) {
			newest = release
		}
	}
	began, known := seen[run.Release]
	switch {
	case newest == run.Release, !run.Began.After(seen[newest]), known && run.Began.Sub(began) < besideFor:
		return ""
	}
	return newest
}

// releasesSeen is each release harness's runs in runIn reported here, with when the
// newest on it began.
func (e *Engine) releasesSeen(ctx context.Context, harness, runIn string) (map[string]time.Time, error) {
	seen := map[string]time.Time{}
	err := e.backends.Store.Read(ctx, func(tx *sql.Tx) error {
		clear(seen)
		rows, err := tx.QueryContext(ctx, `SELECT release, began FROM harness_release_seen
			WHERE harness = ? AND run_in = ?`, harness, runIn)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var release string
			var began int64
			if err := rows.Scan(&release, &began); err != nil {
				return err
			}
			seen[release] = store.DecodeTime(began)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("engine: read the releases %s ran at here: %w", harness, err)
	}
	return seen, nil
}

// keepRelease keeps run's release as in use, and forgets each that no longer is.
func (e *Engine) keepRelease(ctx context.Context, run sandbox.HarnessRan) error {
	began := store.EncodeTime(run.Began)
	err := e.backends.Store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO harness_release_seen (harness, run_in, release, began)
			VALUES (?, ?, ?, ?) ON CONFLICT (harness, run_in, release)
			DO UPDATE SET began = MAX(began, excluded.began)`,
			run.Harness, run.RunIn, run.Release, began); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM harness_release_seen
			WHERE harness = ? AND run_in = ? AND release <> ? AND began < ?`,
			run.Harness, run.RunIn, run.Release, store.EncodeTime(run.Began.Add(-besideFor)))
		return err
	})
	if err != nil {
		return fmt.Errorf("engine: keep the release %s ran at here: %w", run.Harness, err)
	}
	return nil
}
